package dash

// 本文件是控制面状态文件的对账（DASH-IDENTITY-A）与新鲜度（B）。
//
// 对账对象是三个「只增不减」的残留容器：
//
//	executors.json        apply 摘要：条目按策略名累积，策略删了也不删条目
//	relay-control.json    期望状态：group 报废后控制项留在文件里
//	executor-dead.json    relay 的死亡标记：只写不删
//
// 清理一律走代码路径（每个包自己持锁改自己的文件），面板只负责调用 + 记
// 审计；运维不需要、也不允许手删控制面文件。
//
// 新鲜度：executors.json 的 updated 超龄即标 expired（面板显示 degraded），
// 避免把「12-09 的旧摘要」当成当前事实。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/execstate"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relayctl"
)

const (
	// registryStaleAfter 是 executors.json 摘要超龄阈值：超过就标过期。
	// apply 是「改配置时跑一次」的命令，一天没更新只是说明今天没人改配置，
	// 但摘要里一旦出现与 executors/ 不一致的条目就已经不可信了——所以
	// 24h 之后一律标 expired，让面板显示降级而不是把旧值当真。
	registryStaleAfter = 24 * time.Hour
	// relayControlStaleAfter 是「group 已不在 relay-status 里」的控制项要停留
	// 多久才算残留。刚写完控制项、relay 还没回报的窗口必须放过。
	relayControlStaleAfter = 10 * time.Minute
)

// PruneAction 是一条对账删除记录（写入审计日志）。
type PruneAction struct {
	At     int64  `json:"at"`
	File   string `json:"file"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// RegistryState 是对账/新鲜度视图，随快照下发（只读）。
type RegistryState struct {
	Path      string        `json:"path,omitempty"`
	Updated   int64         `json:"updated,omitempty"`
	AgeS      int64         `json:"age_s,omitempty"`
	Stale     bool          `json:"stale,omitempty"`
	LastPrune int64         `json:"last_prune,omitempty"`
	Pruned    []PruneAction `json:"pruned,omitempty"`
	Err       string        `json:"err,omitempty"`
}

// registrySources 返回对账保留集：executors/ 策略名、backends.json 后端名、
// relay 明确回报的成员名。任一来源有这个名字，相关条目就不算残留。
//
// trusted=false 表示策略目录这次读不出来（权限/挂载问题）：此时不能按名字
// 判残留，否则一次目录读失败就会把有效条目全部清空。relay-status 过期时
// 其成员同样不进保留集——过期的上报正是残留的来源之一。
func (c *Collector) registrySources(relay *RelayState) (known map[string]bool, trusted bool) {
	known = map[string]bool{}
	trusted = true
	if dir := strings.TrimSpace(c.policyDir()); dir != "" {
		if _, err := os.ReadDir(dir); err != nil && !os.IsNotExist(err) {
			trusted = false
		}
	}
	if cards, _ := loadPolicyCards(c.policyDir()); len(cards) > 0 {
		for name := range cards {
			if n := strings.ToLower(strings.TrimSpace(name)); n != "" {
				known[n] = true
			}
		}
	}
	if c.rt != nil {
		for _, b := range c.rt.Config().Backends {
			if n := strings.ToLower(strings.TrimSpace(b.Name)); n != "" {
				known[n] = true
			}
		}
	}
	if relay != nil && relay.Reported && !relay.Stale {
		for _, g := range relay.Groups {
			for _, list := range [][]string{g.Members, g.Backends} {
				for _, m := range list {
					if n := strings.ToLower(strings.TrimSpace(m)); n != "" {
						known[n] = true
					}
				}
			}
		}
	}
	return known, trusted
}

// reconcileState 跑一轮对账清理，返回注册表新鲜度视图（可能为 nil：未配置）。
//
// 幂等：没有残留时三个文件都不会被写。调用方（Refresh）每轮都调，删除动作
// 只在本轮真的删了东西时产生，随后进审计日志。
func (c *Collector) reconcileState(relay *RelayState, now time.Time) *RegistryState {
	path := strings.TrimSpace(c.cfg.ExecutorsPath)
	deadPath := strings.TrimSpace(c.cfg.ExecutorDeadPath)
	if path == "" && deadPath == "" && strings.TrimSpace(c.cfg.RelayControlPath) == "" {
		return nil
	}
	known, trusted := c.registrySources(relay)
	keep := func(name string) bool {
		n := strings.ToLower(strings.TrimSpace(name))
		return n != "" && known[n]
	}

	st := &RegistryState{Path: path, LastPrune: now.Unix()}
	var actions []PruneAction
	if path != "" {
		// 策略目录读不出来时传 nil keep：只按「policy_path 指向的文件已消失」
		// 删，不按名字猜残留。
		var nameKeep func(string) bool
		if trusted {
			nameKeep = keep
		}
		if pruned, err := executor.PruneState(path, nameKeep, now); err != nil {
			st.Err = err.Error()
		} else {
			for _, p := range pruned {
				actions = append(actions, PruneAction{At: now.Unix(), File: filepath.Base(path), Name: p.Name, Reason: p.Reason})
			}
		}
		if upd, err := executorsStateUpdated(path); err == nil && upd > 0 {
			st.Updated = upd
			st.AgeS = int64(now.Sub(time.Unix(upd, 0)).Seconds())
			st.Stale = st.AgeS > int64(registryStaleAfter.Seconds())
		}
	}
	// relay-control 只在 relay 明确回报过（且状态不算过期）时按 group 存在性
	// 清理：relay 没回报时我们不知道 18883 是「残留」还是「刚建好」。
	if rcPath := strings.TrimSpace(c.cfg.RelayControlPath); rcPath != "" {
		var live func(string) bool
		if relay != nil && relay.Reported && !relay.Stale {
			ids := map[string]bool{}
			for _, g := range relay.Groups {
				ids[g.ID] = true
			}
			live = func(id string) bool { return ids[id] }
		}
		if pruned, err := relayctl.PruneStale(rcPath, live, relayControlStaleAfter, now); err != nil {
			if st.Err == "" {
				st.Err = err.Error()
			}
		} else {
			for _, g := range pruned {
				actions = append(actions, PruneAction{At: now.Unix(), File: filepath.Base(rcPath), Name: g.ID, Reason: g.Reason})
			}
		}
	}
	// executor-dead 只在 relay 回报过时按名字判残留；否则只按年龄清理。
	if deadPath != "" {
		var keepDead func(string) bool
		if relay != nil && relay.Reported && !relay.Stale {
			keepDead = keep
		}
		if pruned, err := execstate.PruneStale(deadPath, keepDead, execstate.StaleAfter, now); err != nil {
			if st.Err == "" {
				st.Err = err.Error()
			}
		} else {
			for _, m := range pruned {
				actions = append(actions, PruneAction{At: now.Unix(), File: filepath.Base(deadPath), Name: m.Name, Reason: m.Reason})
			}
		}
	}
	if len(actions) > 0 {
		sort.Slice(actions, func(i, j int) bool {
			if actions[i].File != actions[j].File {
				return actions[i].File < actions[j].File
			}
			return actions[i].Name < actions[j].Name
		})
		st.Pruned = actions
		// 审计：删除是控制面写操作，必须留痕（谁删的、为什么）。
		// 没有 http 请求上下文，principal 记为 dash 自身。
		for _, a := range actions {
			c.auditRemote("dash", "collector", "registry_prune", a.File+":"+a.Name, true, a.Reason)
		}
		pruned := make([]string, 0, len(actions))
		for _, a := range actions {
			pruned = append(pruned, fmt.Sprintf("%s:%s（%s）", a.File, a.Name, a.Reason))
		}
		fmt.Fprintf(os.Stderr, "dash: 注册表对账删除 %d 条：%s\n", len(actions), strings.Join(pruned, "；"))
	}
	return st
}

// registryView describes the registry without creating locks, pruning state or
// emitting an audit entry. The maintenance owner is separate from observers.
func (c *Collector) registryView(now time.Time) *RegistryState {
	path := strings.TrimSpace(c.cfg.ExecutorsPath)
	if path == "" {
		return nil
	}
	st := &RegistryState{Path: path}
	updated, err := executorsStateUpdated(path)
	if err != nil {
		st.Err = err.Error()
	} else if updated > 0 {
		st.Updated = updated
		st.AgeS = max(0, now.Unix()-updated)
		st.Stale = st.AgeS > int64(registryStaleAfter.Seconds())
	}
	return st
}

// executorsStateUpdated 只读 executors.json 的 updated 字段（新鲜度）。
func executorsStateUpdated(path string) (int64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	var f struct {
		Updated int64 `json:"updated"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, err
	}
	return f.Updated, nil
}
