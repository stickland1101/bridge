package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/telemetry"
)

// loadSchedPolicy 读取 sched.json；读失败时返回默认策略（observe），绝不
// 因为策略文件坏了让会话起不来。
func loadSchedPolicy(logf *logger) (sched.Policy, *sched.Manager) {
	p, err := sched.LoadPolicy(sched.DefaultPath())
	if err != nil {
		logf.Printf("SCHED-POLICY-ERR %v（使用默认 observe）", err)
		p = sched.DefaultPolicy()
	}
	return p, sched.NewManager(p, sched.OpenStore(""))
}

// detectAgent 从 wrapper 环境或远端二进制名推断 agent 类型。
func detectAgent(remoteBin string) string {
	if a := strings.TrimSpace(envOr("BRIDGE_AGENT", "")); a != "" {
		return a
	}
	if strings.Contains(filepath.Base(remoteBin), "claude") {
		return "claude"
	}
	return "pi"
}

// schedSessionKey 生成稳定的会话键：优先 pi 会话 id / claude UUID，其次 cwd。
func schedSessionKey(expectedID string, args []string, cwd string) string {
	if expectedID != "" {
		return "sid:" + expectedID
	}
	if id := sessionIDFromArgs(args); id != "" {
		return "sid:" + id
	}
	return "cwd:" + filepath.Clean(cwd)
}

// sessionIDFromArgs 从 claude/pi 的 argv 里提取会话 UUID/ID。
// 只认 --session-id、--resume 的显式值；裸 --resume（pi 的恢复开关）跳过。
func sessionIDFromArgs(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		for _, flag := range []string{"--session-id", "--resume"} {
			if v, ok := strings.CutPrefix(a, flag+"="); ok {
				if validSessionValue(v) {
					return v
				}
				continue
			}
			if a == flag && i+1 < len(args) && validSessionValue(args[i+1]) {
				return args[i+1]
			}
		}
	}
	return ""
}

func validSessionValue(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && !strings.HasPrefix(v, "-") && len(v) <= 128
}

// buildSchedCandidates 把 router 的健康快照转成调度器候选。
// 用 rt.All 而不是 Candidates，是为了把“不健康/饱和”也带进去，
// 让调度器能解释为什么没选它。
// mgr 可为 nil；非 nil 时把租约文件里的 Draining 打到 Colab 候选上
// （执行端自报没有排空标志，见 sched.Candidate.Draining）。
func buildSchedCandidates(ctx context.Context, rt *router.Router, agent string, mgr *sched.Manager) []sched.Candidate {
	rows := rt.All(ctx)
	tiers, instances := executorMetaMaps()
	now := time.Now()
	out := make([]sched.Candidate, 0, len(rows))
	for _, row := range rows {
		if row.Backend.Local {
			continue
		}
		h := row.Health
		sat := h.MaxSessions > 0 && h.Sessions >= int64(h.MaxSessions)
		c := sched.Candidate{
			Name:              row.Backend.Name,
			Healthy:           row.OK,
			Saturated:         sat,
			Priority:          row.Backend.Priority,
			CanSession:        row.Backend.Session,
			CanAgent:          backendCanAgent(row.Backend, agent),
			MemTotalMB:        h.MemTotalMB,
			MemAvailMB:        h.MemAvailMB,
			MemWorkingMB:      h.MemWorkingMB,
			MemHighMB:         h.MemHighMB,
			MemMaxMB:          h.MemMaxMB,
			CgroupKnown:       backendCgroupKnown(row.OK, h),
			InstanceID:        firstNonEmptyStr(h.RuntimeID, instances[row.Backend.Name]),
			BootID:            h.BootID,
			MemSource:         h.MemSource,
			MemStale:          h.MemTelemetryStale(now, telemetry.DefaultStaleAfter),
			Load1:             h.Load1,
			CPU:               h.CPU,
			LoadPerCPU:        h.LoadPerCPU,
			Sessions:          h.Sessions,
			MaxSessions:       h.MaxSessions,
			PressureFull10:    h.PressureFull10,
			PressureSome10:    h.PressureSome10,
			PressureCPUSome10: h.PressureCPUSome10,
			PressureCPUFull10: h.PressureCPUFull10,
			MemOOMKills:       h.MemOOMKills,

			// 临时运行时元信息：Kind 来自 backends.json，其余由执行端自报。
			Kind:           row.Backend.Kind,
			Provider:       row.Backend.Provider,
			RuntimeKind:    h.RuntimeKind,
			RuntimeID:      h.RuntimeID,
			LeaseStatus:    h.LeaseStatus,
			LeaseExpiresAt: h.LeaseExpiresAt,
			Tier:           tiers[row.Backend.Name],
			RuntimeTier:    sched.RuntimeTierOfKind(row.Backend.Kind, h.RuntimeKind),
			Accelerator:    h.Accelerator,
		}
		// 热轮转排空标志只存在租约文件里，执行端自报没有：按 backend 名 +
		// runtime id 从文件里打上，供展示/排障（准入仍以 ColabAdmission 为准）。
		if mgr != nil && mgr.Colab != nil && c.IsLeasedRuntime() {
			if l, ok := mgr.Colab.LeaseForKind(c.LeaseKind(), c.Name, c.RuntimeID); ok {
				c.Draining = l.Draining
				// started 用于广义成本派发（影子）的存活年龄/危害判定；
				// 缺失为 0，costdispatch 按年龄 0 处理。
				c.LeaseStartedAt = l.Started
			}
		}
		// resident 排空开关在 colab-control（Control 按后端名键控）：打到
		// Draining 上供 why 展示；准入由 candidateAdmission 按 Control 判。
		if mgr != nil && mgr.Colab != nil && c.IsResidentRuntime() {
			if ctl, ok := mgr.Colab.Control[c.Name]; ok && ctl.DrainUntil > time.Now().Unix() {
				c.Draining = true
			}
		}
		out = append(out, c)
	}
	if dbPath := ibxShadowDBFromEnv(); dbPath != "" {
		observeIBXShadow(ctx, dbPath, out, now)
	}
	return out
}

// InstaBox scheduler shadow is opt-in and fail-open. With BRIDGE_IBX_SHADOW
// unset/0 the dispatch path is byte-for-byte unchanged; when enabled, rows are
// written with applied=false and no candidate is mutated.
const (
	ibxShadowEnv   = "BRIDGE_IBX_SHADOW"
	ibxShadowDBEnv = "BRIDGE_IBX_SHADOW_DB"
)

func ibxShadowDBFromEnv() string {
	v := strings.TrimSpace(os.Getenv(ibxShadowEnv))
	if v == "" || v == "0" || strings.EqualFold(v, "false") || strings.EqualFold(v, "off") {
		return ""
	}
	if db := strings.TrimSpace(os.Getenv(ibxShadowDBEnv)); db != "" {
		return db
	}
	return bridgedb.DefaultPath()
}

// observeIBXShadow registers InstaBox candidates and meters their usage in
// the shadow ledger. Any DB error is dropped on purpose: the shadow must
// never block or change a scheduling decision.
func observeIBXShadow(ctx context.Context, dbPath string, cands []sched.Candidate, now time.Time) {
	n := 0
	for _, c := range cands {
		if c.IsInstaBox() {
			n++
		}
	}
	if n == 0 {
		return
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "sched-ibx-shadow"})
	if err != nil {
		return
	}
	defer store.Close()
	for _, c := range cands {
		cand, usage, ok := sched.IBXShadowFromCandidate(c, now)
		if !ok || cand.Validate() != nil || usage.Validate() != nil {
			continue
		}
		if _, err := store.RegisterIBXShadowCandidate(ctx, bridgedb.IBXShadowCandidate{
			CandidateID: cand.CandidateID, Provider: cand.Provider, Backend: cand.Backend,
			Source: cand.Source, RuntimeKind: cand.RuntimeKind, LeaseID: cand.LeaseID,
			CredRef: cand.CredRef, RegisteredAtMS: now.UnixMilli(), ExitAtMS: sched.IBXExitAt().UnixMilli(),
		}); err != nil {
			continue
		}
		_ = store.RecordIBXShadowUsage(ctx, bridgedb.IBXShadowUsage{
			CandidateID: usage.CandidateID, ObservedAtMS: usage.ObservedAt.UnixMilli(),
			Sessions: usage.Sessions, MaxSessions: usage.MaxSessions, CPUCores: usage.CPUCores,
			MemTotalMB: usage.MemTotalMB, MemAvailMB: usage.MemAvailMB, Load1: usage.Load1,
			LeaseRemainingS: usage.LeaseRemainingS, Decision: usage.Decision,
		})
	}
}

// executorTierMap 从 executors/*.json 读执行端档位（name -> tier）。
//
// tier 是广义成本派发（P3-H2，影子）的档位输入。读目录失败一律返回空表：
// 调度不能因为一个可选字段/策略目录读不到就让会话起不来（缺失时权重=1.0）。
func executorMetaMaps() (tiers, instances map[string]string) {
	pols, err := executor.LoadDir(executor.DefaultDir())
	if err != nil {
		return nil, nil
	}
	tiers = make(map[string]string, len(pols))
	instances = make(map[string]string, len(pols))
	for _, p := range pols {
		if p.Tier != "" {
			tiers[p.Name] = p.Tier
		}
		id := strings.TrimSpace(p.Onboard.InstanceID)
		if id == "" {
			id = strings.TrimSpace(p.InstanceID)
		}
		if id != "" {
			instances[p.Name] = id
		}
	}
	return tiers, instances
}

// backendCgroupKnown 判断一个后端上报的 cgroup 数字是否可信。
//
// 三种"不可信"：
//   - 后端不健康（拉不到 health）：数字全是零值，不是"用了 0MB"；
//   - 新执行端显式报 cgroup_readable=false（容器里路径解析失败）；
//   - 旧执行端压根不报 cgroup 字段（working/high/max 全 0 且健康）。
//
// 只有"健康 + 没被显式否定 + 确实报了数字"才算已知。这样 sched why 里
// 离线的 agent 和读不到 cgroup 的 colab 都会显示 "-"，而不是骗人的 0MB。
func backendCgroupKnown(ok bool, h client.Health) bool {
	if !ok {
		return false
	}
	return sched.CgroupTrusted(h.CgroupReadable, h.MemWorkingMB, h.MemHighMB, h.MemMaxMB)
}

// configuredBackends 返回 backends.json 里配置的全部远端后端名。
// 调度器用它区分“后端被移除（退役）”和“后端暂时离线”：候选列表为空时
// 只看 Candidates 会把两者混为一谈。
func configuredBackends(rt *router.Router) []string {
	cfg := rt.Config()
	out := make([]string, 0, len(cfg.Backends))
	for _, b := range cfg.Backends {
		if !b.Local {
			out = append(out, b.Name)
		}
	}
	return out
}

// backendCanAgent 声明某个执行端是否能跑指定 agent。
// pi 是 bridge 的默认能力；claude 必须在 backends.json 的 agents 里显式声明。
func backendCanAgent(b client.Backend, agent string) bool {
	if !b.Session {
		return false
	}
	cls := sched.Class(agent)
	switch cls {
	case "pi":
		return true
	case "claude":
		return containsFold(b.Agents, "claude")
	}
	return containsFold(b.Agents, cls)
}

func containsFold(xs []string, want string) bool {
	for _, x := range xs {
		if strings.EqualFold(strings.TrimSpace(x), want) {
			return true
		}
	}
	return false
}

// remoteCapable 判断当前 agent 是否有至少一个可跑的执行端。
func remoteCapable(ctx context.Context, rt *router.Router, agent string) bool {
	if sched.Class(agent) == "pi" {
		return true
	}
	for _, b := range rt.Config().Backends {
		if backendCanAgent(b, agent) {
			return true
		}
	}
	return false
}

// reorderBackend 把选中的后端移到队首，保留其余候选做故障转移。
func reorderBackend(cands []client.Backend, name string) []client.Backend {
	out := make([]client.Backend, 0, len(cands))
	for _, b := range cands {
		if b.Name == name {
			out = append([]client.Backend{b}, out...)
		} else {
			out = append(out, b)
		}
	}
	return out
}

// onlyBackend 用于硬 pin：只保留目标后端。
func onlyBackend(cands []client.Backend, name string) []client.Backend {
	for _, b := range cands {
		if b.Name == name {
			return []client.Backend{b}
		}
	}
	return nil
}
