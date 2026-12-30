package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// lease-params.json 生产者接线（dash 侧）。
//
// 生产者本体在 internal/sched（ComputeLeaseParams/LeaseParamsWriter）：
// 本文件只负责 dash 进程内的只读快照——从与 collectThreePool 相同的租约
// 文件读活租约，busy 的 Sessions 来自 sessionlog 中仍在运行（无 END）且
// 近期有活动的会话按 Backend 计数。不改 sched 打分/准入，不回写任何文件
// 之外的状态。
//
// busy 新鲜度窗口：无 END 的旧会话（shim 被杀等）不能永久把租约标 busy，
// 故只计 LastActive 在 5 分钟内的 running 会话。窗口内一个都没有记为
// 已知 0；events 文件不可读时 SessionsKnown=false（不写 busy、样本数 0）。

const leaseParamsBusyFreshWindow = 5 * time.Minute

// leaseParamProvider 把 dash 的 pool source key 映射为 params 文件里的
// provider（与 metricFor 的 providerMatches 口径一致）。
func leaseParamProvider(sourceKey string) string {
	switch strings.ToLower(strings.TrimSpace(sourceKey)) {
	case "colab":
		return "colab"
	case "kaggle":
		return "kaggle"
	case "modelscope-cn", "modelscope-ai", "modelscope":
		return "modelscope"
	default:
		return strings.ToLower(strings.TrimSpace(sourceKey))
	}
}

// runningSessionsByBackend 返回每个 backend 的运行中会话计数及是否已知。
func (c *Collector) runningSessionsByBackend(now time.Time) (map[string]int64, bool) {
	path := c.cfg.SessionEventsPath
	if path == "" {
		return nil, false
	}
	if _, err := os.Stat(path); err != nil {
		return nil, false
	}
	events := sessionlog.ReadTail(path, 2000)
	sessions := sessionlog.LiveSessionsAt(events, now, nil)
	counts := map[string]int64{}
	for _, s := range sessions {
		if s.State != "running" || s.Backend == "" {
			continue
		}
		if now.Unix()-s.LastActive > int64(leaseParamsBusyFreshWindow/time.Second) {
			continue
		}
		counts[s.Backend]++
	}
	return counts, true
}

// leaseParamInputs 只读构建当前租约快照。
func (c *Collector) leaseParamInputs(now time.Time) []sched.LeaseParamInput {
	counts, known := c.runningSessionsByBackend(now)
	var out []sched.LeaseParamInput
	for _, src := range cSources(c.cfg) {
		if src.path == "" {
			continue
		}
		raw, err := os.ReadFile(src.path)
		if err != nil {
			continue
		}
		var f struct {
			Leases []leaseRow `json:"leases"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			continue
		}
		for _, l := range f.Leases {
			out = append(out, sched.LeaseParamInput{
				Provider:      leaseParamProvider(src.key),
				Account:       l.Account,
				Backend:       l.Backend,
				ID:            l.ID,
				Status:        l.Status,
				Draining:      l.Draining,
				StartedAt:     l.Started,
				ExpiresAt:     l.ExpiresAt,
				SessionsKnown: known,
				Sessions:      counts[l.Backend],
			})
		}
	}
	return out
}

// StartLeaseParamsWriter 在 dash 进程内起 lease-params.json 周期生产者
// （30s 一轮，≤60s）。dash 进程即消费者本身，写到 LeaseParamsPath
// （缺省 BRIDGE_LEASE_PARAMS 或 ~/.config/bridge/lease-params.json，
// 与 collectThreePool 的读取路径一致）。
func (c *Collector) StartLeaseParamsWriter(ctx context.Context) {
	path := c.cfg.LeaseParamsPath
	if path == "" {
		path = defaultLeaseParamsPath()
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "dash: lease-params 生产者无可用路径（HOME 未知），跳过")
		return
	}
	w := &sched.LeaseParamsWriter{
		Path:     path,
		Interval: 30 * time.Second,
		Snapshot: c.leaseParamInputs,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "dash: lease-params 生产者 "+format+"\n", args...)
		},
	}
	go w.Run(ctx)
}
