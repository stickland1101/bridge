// Package preflight 在提交一次性任务或远端会话**之前**做统一选路与生命周期检查。
//
// 背景：shim 会话已经走 internal/sched（租约临期、排空、冷却、内存/负载），
// 但 `bridge exec -backend colab` 和 `acp-remote -backend colab` 过去只按名字
// 取配置里的后端，连一个健康探测都不做；relay 没有在线执行端时直接 503，
// 调用方看到的只有 “503 Service Unavailable”，既不知道是租约过期、正在排空，
// 还是执行端没挂上，也没有机会换后端。
//
// 本包把“能不能现在把活送上去”收敛成一次可解释的决策：
//
//	Plan.Ordered  按优先级排列的可用目标（第一个是首选）
//	Plan.Rejected 每个被拒后端的人类可读原因（运维最常问“为什么没去 Colab”）
//	Target.Reason 选中原因（含租约剩余时间）
//
// 它只做决策，不迁移/不杀进程，也不改变正在跑的会话。
package preflight

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/backendname"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/telemetry"
)

// Options 描述一次提交。
type Options struct {
	// Want 非空时只评估该后端（用户显式 -backend）。
	Want string
	// NeedSession 为 true 时按会话槽位/能力准入；否则按 exec 槽位。
	NeedSession bool
	// Agent 用于能力声明与内存估算（pi / claude）。
	Agent string
	// EstMB 是远端进程的预估常驻内存；0 表示不做内存准入。
	EstMB int64
	// Lane 是派发侧声明的 lane 类（audit/build-go/test-go/build-node/pytest/
	// crawl/merge，来自 BRIDGE_LANE）；准入用画像 p90，声明只选 lane 类、
	// 与 EstMB 取大防低估；未声明走 agent 类默认画像（MEM-1）。
	Lane string
	// LaneID 是 lane 身份（BRIDGE_LANE_ID 等），unicom 单 lane canary 窄门用。
	LaneID string
	// RemoteOnly 排除本机后端（acp-remote / sync 必须远端）。
	RemoteOnly bool
	// AdapterPath 是远端 adapter 路径；非空时走 router 的 allowed-roots 检查。
	AdapterPath string
	// Routing 是分流策略（sched.json 的 routing 段）；nil 等价于零值
	//（priority、无 Order，行为与改动前完全一致）。
	Routing *sched.RoutingPolicy
	// ExecutorsDir 是 executors/*.json 所在目录（P0-3 池内直探用：按租约名
	// 找直连端口）。空时取 executor.DefaultDir()。
	ExecutorsDir string
	// —— PIN-1 lease pin（会话落点指定）——
	// PinLease 非空（且 Valid）时启用 pin：Backend+runtime_id+generation，
	// 代次必填。PinMode 取 strict/prefer/probe（空串等价于不 pin）。
	// PinAffinity 是 prefer 模式亲和奖励量级（分钟等价），<=0 时用
	// sched.DefaultPinAffinity（保守默认）。
	PinLease    sched.PinLease
	PinMode     string
	PinAffinity float64
	// RejectTarget is an optional caller-specific filter (e.g. generations
	// already tried during migration). A non-empty reason excludes the
	// target from selection and cooldown hints, before any pool reservation.
	RejectTarget func(Target) string
	// ObserveTarget, if set, sees candidate identities and probe health
	// before selection or exclusion, including probed pool losers.
	ObserveTarget func(Target)
	// Now 便于测试注入。
	Now time.Time
}

// pinActive 报告本次提交是否带有效 pin。
func (o Options) pinActive() bool {
	return o.PinLease.Valid()
}

// pinAffinityOf 取亲和奖励量级：Options 显式给正值时用它，否则用保守默认。
func (o Options) pinAffinityOf() float64 {
	if o.PinAffinity > 0 {
		return o.PinAffinity
	}
	return sched.DefaultPinAffinity
}

func (o Options) now() time.Time {
	if o.Now.IsZero() {
		return time.Now()
	}
	return o.Now
}

// Target 是一个可用目标。
type Target struct {
	Backend client.Backend
	Health  client.Health
	Reason  string
	// RuntimeTier 是执行端分级（resident>colab>kaggle），与成本档位 Tier 正交。
	RuntimeTier string
	Lease       sched.ColabLease
	RemainingS  int64 // <0 表示没有到期时间
	// Inflight 是本次目标占用的池内在途预留对应的租约名（ROOTFIX-L3FIX2）。
	// 非空表示「这次 Choose 为该租约记了一笔 colab-inflight，调用方用完
	// 必须 sched.ReleaseColabInflight(Inflight)」；空表示没记账（非池路径、
	// 预留关闭或写失败）。一次 Choose 最多一个 Target 带这个句柄。
	Inflight string
	// 连续溢出降级证据（PLAN §5）：open 会被拒绝；half-open 允许探测，
	// DecisionLine 仍带状态/失败计数/证据 token。
	OverflowState     string
	OverflowFailures  int
	OverflowThreshold int
	OverflowEvidence  string
}

// Plan 是一次预检结论。
type Plan struct {
	// Target 是首选目标；Backend.Name == "" 表示没有可用目标。
	Target Target
	// Ordered 是按优先级排列的全部可用目标（含 Target）。
	Ordered []Target
	// Rejected 是后端名 -> 拒绝原因。
	Rejected map[string]string
	// RejectedCode 与 Rejected 并存：后端名 -> waitReason 码（sched 枚举）。
	// 只有码能确定的拒绝才填：内存/负载合查（ResourceFits）拆不开，不填；
	// Colab 准入的码直接取 ColabAdmission.Code。
	RejectedCode map[string]string
	// Cooldowns maps otherwise eligible rejected leases to their absolute
	// scheduler thaw times (Unix seconds). Never inferred from reason text.
	Cooldowns map[string]int64
	// Waited 是 Wait() 为等容量实际花的时间；TimedOut 表示等到超时仍没有目标。
	// 两者只在 Wait() 里设置，Choose() 保持零值。
	Waited   time.Duration
	TimedOut bool
	// PinReason 是 PIN-1 pin 的附加原因（候选过滤/硬门/代次/超时都会写入），
	// 与 Rejected 并存：Rejected 仍是每后端主因，PinReason 专门携带 pin 诊断，
	// 超时失败时由 Wait 追加 pin_timeout 说明。
	PinReason string
	// 本次评估见过的最严重连续溢出状态与证据，供无候选/降级决策日志展示。
	OverflowState     string
	OverflowFailures  int
	OverflowThreshold int
	OverflowEvidence  string
	// Dynamic 表示本次选路启用了动态候选/打分；DynamicDecisions 是逐台
	// 执行端的输入、分项与 UNKNOWN/降权原因，DynamicShadow 是旧逻辑对比行。
	Dynamic          bool
	DynamicDecisions []sched.DynamicDecision
	DynamicShadow    string
}

func (p *Plan) setOverflow(st sched.OverflowStatus) {
	if st.State == "" || st.State == sched.OverflowStateNone {
		return
	}
	cur := p.OverflowState
	if cur == "" || sched.OverflowStateRank(st.State) > sched.OverflowStateRank(cur) ||
		(st.State == cur && st.Failures > p.OverflowFailures) {
		p.OverflowState = st.State
		p.OverflowFailures = st.Failures
		p.OverflowThreshold = st.Threshold
		p.OverflowEvidence = st.Evidence
	}
}

// OK 报告是否有可用目标。
func (p Plan) OK() bool { return p.Target.Backend.Name != "" }

// RejectedText 把拒绝原因格式化成稳定、可排序的一行，供 CLI/日志使用。
func (p Plan) RejectedText() string {
	if len(p.Rejected) == 0 {
		return ""
	}
	names := make([]string, 0, len(p.Rejected))
	for name := range p.Rejected {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+": "+p.Rejected[name])
	}
	return strings.Join(parts, "; ")
}

// RejectedTextWithCodes 在拒绝原因后追加 code=<waitReason>，供 -why 输出用；
// RejectedText 保持原样（失败文案不进 codeg，不改）。
func (p Plan) RejectedTextWithCodes() string {
	if len(p.Rejected) == 0 {
		return ""
	}
	names := make([]string, 0, len(p.Rejected))
	for name := range p.Rejected {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		part := name + ": " + p.Rejected[name]
		if code := p.RejectedCode[name]; code != "" {
			part += " [code=" + code + "]"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// DecisionLine 输出稳定的单行派发决策日志（含候选分级、选中结果与拒绝原因码）。
// 每次 Choose/auto 派发都记一行，便于回放“为什么选了/为什么没候选”。
func (p Plan) DecisionLine(trace string) string {
	if strings.TrimSpace(trace) == "" {
		trace = "-"
	}
	decision, backend, tier, reason := "no_candidate", "-", "-", "no_admissible_candidate"
	overflowState, overflowFailures, overflowThreshold, overflowEvidence := p.OverflowState, p.OverflowFailures, p.OverflowThreshold, p.OverflowEvidence
	if p.OK() {
		decision = "selected"
		backend = p.Target.Backend.Name
		tier = p.Target.RuntimeTier
		if tier == "" {
			tier = "-"
		}
		reason = p.Target.Reason
		// 选中目标自身状态优先；但若本轮另一候选被更严重的溢出降级所拒，
		// 决策行仍带最严重证据，便于回放“为什么没去那台”。
		tState, tFailures, tThreshold, tEvidence := p.Target.OverflowState, p.Target.OverflowFailures, p.Target.OverflowThreshold, p.Target.OverflowEvidence
		if tState != "" && (overflowState == "" || sched.OverflowStateRank(tState) > sched.OverflowStateRank(overflowState) ||
			(tState == overflowState && tFailures > overflowFailures)) {
			overflowState, overflowFailures, overflowThreshold, overflowEvidence = tState, tFailures, tThreshold, tEvidence
		}
	}
	if overflowState == "" {
		overflowState = sched.OverflowStateNone
	}
	if overflowThreshold <= 0 {
		overflowThreshold = 2
	}
	if strings.TrimSpace(overflowEvidence) == "" {
		overflowEvidence = "-"
	}
	return fmt.Sprintf("DISPATCH-DECISION trace=%s decision=%s backend=%s tier=%s reason=%q rejected=%q overflow_state=%s overflow_failures=%d/%d overflow_evidence=%s",
		trace, decision, backend, tier, reason, p.RejectedTextWithCodes(),
		overflowState, overflowFailures, overflowThreshold, overflowEvidence)
}

// DynamicLines 输出动态模式的逐台决策行与 shadow 对比行；未启用时为空。
// 与 DecisionLine 分开：旧行格式逐字不变，新证据不挤进既有字段。
func (p Plan) DynamicLines() []string {
	if !p.Dynamic {
		return nil
	}
	lines := make([]string, 0, len(p.DynamicDecisions)+1)
	for _, d := range p.DynamicDecisions {
		lines = append(lines, d.Line())
	}
	if p.DynamicShadow != "" {
		lines = append(lines, p.DynamicShadow)
	}
	return lines
}

// Want 为空或 "auto" 时评估全部候选（auto 合并候选集并按执行端分级排序）；
// Want 为非空具体后端名时只评估该后端。返回 error 仅表示“配置里没有这个后端”，
// 后端存在但不可用时通过 Plan.Rejected 解释。
func Choose(ctx context.Context, rt *router.Router, mgr *sched.Manager, opts Options) (Plan, error) {
	plan := Plan{Rejected: map[string]string{}, RejectedCode: map[string]string{}}
	// reject 同时写自由文本与码；code 为空表示这个拒绝拆不出确定的码。
	reject := func(name, reason, code string) {
		plan.Rejected[name] = reason
		if code != "" {
			plan.RejectedCode[name] = code
		}
		if code == sched.WaitReasonMemoryOverflow && plan.OverflowState == "" {
			plan.OverflowState = sched.OverflowStateOpen
			if plan.OverflowThreshold <= 0 {
				plan.OverflowThreshold = 2
			}
		}
	}
	noteCooldown := func(name string, until int64) {
		if plan.Cooldowns == nil {
			plan.Cooldowns = make(map[string]int64)
		}
		plan.Cooldowns[name] = max(plan.Cooldowns[name], until)
	}
	if rt == nil {
		return plan, errors.New("router 未初始化")
	}
	rp := sched.RoutingPolicy{Mode: sched.RoutingModePriority, BalanceMetric: sched.BalanceMetricScore}
	if opts.Routing != nil {
		rp = *opts.Routing
	}
	dynamic := rp.DynamicEnabled()
	if opts.pinActive() {
		plan.PinReason = fmt.Sprintf("pin %s 模式=%s", opts.PinLease.String(), opts.PinMode)
	} else if opts.PinLease.Backend != "" && opts.PinMode == sched.PinModeStrict {
		plan.PinReason = fmt.Sprintf("pin 非法（代次必填）：%q", opts.PinLease.String())
	}
	want := strings.TrimSpace(opts.Want)
	autoMode := want == "" || strings.EqualFold(want, "auto")
	if strings.EqualFold(want, "auto") {
		want = ""
	}
	if want != "" {
		found := false
		for _, b := range rt.Config().Backends {
			if backendname.Equal(b.Name, want) {
				found = true
				break
			}
		}
		if !found {
			return plan, fmt.Errorf("未找到后端 %q", want)
		}
	}

	// All 会并发探测全部后端，并把不健康/饱和的也带回来，便于给出原因。
	rows := rt.All(ctx)
	// 饱和/失败的快照可能来自 health_ttl 缓存（默认 30s）。排队/重试时如果
	// 直接信这份旧快照，会白等到 TTL 过期；命中这两种情况就清缓存再探一次。
	refresh := false
	for _, row := range rows {
		if !row.OK || rt.Saturated(row.Health, opts.NeedSession) {
			refresh = true
			break
		}
	}
	if refresh {
		for _, row := range rows {
			rt.Invalidate(row.Backend.Name)
		}
		rows = rt.All(ctx)
	}
	req := router.Request{NeedSession: opts.NeedSession, Agent: opts.Agent, EstMB: opts.EstMB,
		NeedRemote: opts.RemoteOnly, Routing: opts.Routing, AdapterPath: opts.AdapterPath, LaneID: opts.LaneID}
	now := opts.now()
	// 一次 Choose 每类 leased-runtime 只做一次池准入（ROOTFIX-L3FIX2）：
	// backends.json 里可以有 7 行 colab kind，改动前每行都各算一次池准入、
	// 各记一笔在途预留。kaggle/modelscope 各自一份缓存，互不串用。
	pools := map[string]*poolCache{}

	for _, row := range rows {
		b, h := row.Backend, row.Health
		if want != "" && !backendname.Equal(b.Name, want) && !dynamic {
			continue
		}
		if autoMode && b.Local {
			reject(b.Name, "control plane excluded (local backend)", sched.WaitReasonControlPlane)
			continue
		}
		if reason, ok := capabilityReason(b, h, opts); !ok {
			reject(b.Name, reason, sched.WaitReasonAgentUnsupported)
			continue
		}
		kind := leasedRuntimeKind(b, h)
		tier := sched.RuntimeTierOfKind(kind, h.RuntimeKind)
		// ROOTFIX-L2：relay 已判死的执行端直接拒绝（所有 kind，不只 colab）：
		// 即使 health 缓存里还留着一个陈旧的 OK，也不该再往尸体上派活。
		// 通用类别行（colab/kaggle/modelscope）例外：热轮转后会接棒到具名
		// 租约（colab-i），旧名字上的死亡标记属于上一任，不能挡住整个池；
		// 池内逐台判死仍由 leasedPoolTarget 按真实租约名执行。
		rebound := false
		if kind != "" && mgr != nil && mgr.Colab != nil {
			if l, ok := mgr.Colab.LiveRebindLease(kind, b.Name, h.RuntimeID, now); ok && l.Backend != "" {
				rebound = true
			}
		}
		if !rebound {
			if mark, dead := mgr.ExecutorDead(b.Name, now); dead {
				reject(b.Name, sched.DeadReason(mark), sched.WaitReasonBackendUnhealthy)
				continue
			}
		}
		// P0-3：leased-runtime 先走池内多租约准入（逐台直探健康、算分取最优），
		// 不再只算 proxy 探活采样到的那一台。池路径一旦给出结论（选中或全部拒绝）
		// 即采用；池路径不可用（无租约状态、无 executors 目录、直探全败）
		// 时退回下面的单租约老路径，行为与改动前一致。
		if kind != "" {
			cache := pools[kind]
			if cache == nil {
				cache = &poolCache{}
				pools[kind] = cache
			}
			if pt, decided, rejReason, rejCode := leasedPoolTarget(ctx, rt, mgr, kind, b, h, req, now, opts, cache); decided {
				if pt != nil {
					pt.RuntimeTier = sched.RuntimeTierOfKind(kind, pt.Health.RuntimeKind)
					plan.Ordered = append(plan.Ordered, *pt)
				} else {
					plan.setOverflow(sched.OverflowStatus{
						State: cache.overflowState, Failures: cache.overflowFailures,
						Threshold: cache.overflowThreshold, Evidence: cache.overflowEvidence,
					})
					reject(b.Name, rejReason, rejCode)
					for name, until := range cache.cooldowns {
						noteCooldown(name, until)
					}
				}
				continue
			}
		}
		if opts.ObserveTarget != nil && !row.OK {
			t := Target{Backend: b, Health: h}
			if kind != "" && mgr != nil && mgr.Colab != nil {
				t.Lease, _ = mgr.Colab.LeaseForKind(kind, b.Name, h.RuntimeID)
			}
			opts.ObserveTarget(t)
		}
		// PIN-1 strict 单租约路径：候选过滤为指定租约——后端名不是 pin 目标
		// 直接拒（带 pin 原因码），不进入硬门评估。池感知例外（PIN-1 Kaggle
		// 池修复）：行名是池类别通用名（如 kaggle）而 pin.Backend 是该类别
		// 池内租约名（如 kaggle-balsercamps-5）时，该行也是 pin 的候选入口，
		// 放行后由下面的代次/采样租约校验决定准入；这不改变行名==pin.Backend
		// 的既有 Colab 语义。
		if opts.pinActive() && opts.PinMode == sched.PinModeStrict &&
			!strictPinAllowsBackendRow(mgr, kind, b.Name, opts.PinLease, now) {
			reject(b.Name, fmt.Sprintf("strict pin %s：仅允许租约 %s，当前后端 %s 被过滤",
				opts.PinLease.String(), opts.PinLease.Backend, b.Name), sched.WaitReasonPinMismatch)
			continue
		}
		if !row.OK {
			if kind == "" {
				// resident：relay 探活（backend url 即 relay 后端端口）的失败
				// 只报归一化结论，不裸露拨号细节；无租约门控。
				reject(b.Name, residentHealthReason(h), sched.WaitReasonBackendUnhealthy)
				continue
			}
			reason := strings.TrimSpace(h.ErrText)
			if reason == "" {
				reason = "health check failed"
			}
			reject(b.Name, reason, sched.WaitReasonBackendUnhealthy)
			continue
		}
		if rt.Saturated(h, opts.NeedSession) {
			if kind == "" {
				reject(b.Name, fmt.Sprintf("resident saturated: slots %s 已满", slotText(h, opts.NeedSession)), sched.WaitReasonExecutionSlot)
				continue
			}
			reject(b.Name, fmt.Sprintf("saturated %s", slotText(h, opts.NeedSession)), sched.WaitReasonExecutionSlot)
			continue
		}
		// 能力匹配：Windows 路径任务只能落能映射该路径的执行端。动态模式下
		// 把 adapter 路径准入明确放进候选过滤（旧逻辑保持不动）。
		if dynamic && opts.AdapterPath != "" && !rt.AdapterFitsFor(b, h, opts.AdapterPath) {
			reject(b.Name, fmt.Sprintf("adapter %s 不在允许根目录内（os=%q host=%q）", opts.AdapterPath, h.OS, h.Host), sched.WaitReasonAgentUnsupported)
			continue
		}
		if !rt.ResourceFits(h, req) {
			if kind == "" {
				reject(b.Name, fmt.Sprintf("resident insufficient memory/load: mem_avail=%dMB load1=%.2f est=%dMB", h.MemAvailMB, h.Load1, opts.EstMB), "")
				continue
			}
			reject(b.Name, "insufficient memory/load for EstMB="+fmt.Sprint(opts.EstMB), "")
			continue
		}
		// resident 排空（offboard 第一步）：停新会话，已有会话不受影响。
		if kind == "" && mgr != nil && mgr.Colab != nil {
			if ctl, ok := mgr.Colab.Control[b.Name]; ok && ctl.DrainUntil > now.Unix() {
				reason := strings.TrimSpace(ctl.Reason)
				if reason == "" {
					reason = "manual"
				}
				reject(b.Name, "resident drain: "+reason, sched.WaitReasonLeaseDraining)
				continue
			}
		}

		residentOverflow := sched.OverflowStatus{State: sched.OverflowStateNone, Threshold: 2}
		if kind == "" && mgr != nil && mgr.Colab != nil {
			residentOverflow = mgr.ObserveOverflowHealth(b.Name, h.RuntimeID, h, now)
			if residentOverflow.State == sched.OverflowStateOpen {
				plan.setOverflow(residentOverflow)
				reject(b.Name, sched.OverflowDegradeReason("resident overflow", residentOverflow), sched.WaitReasonMemoryOverflow)
				continue
			}
		}
		target := Target{Backend: b, Health: h, RemainingS: -1, Reason: "ready", RuntimeTier: tier}
		if kind == "" {
			target.Reason = fmt.Sprintf("resident ready: relay 健康探活通过，slots %s，load1 %.2f，mem_avail %dMB", slotText(h, opts.NeedSession), h.Load1, h.MemAvailMB)
			target.OverflowState = residentOverflow.State
			target.OverflowFailures = residentOverflow.Failures
			target.OverflowThreshold = residentOverflow.Threshold
			target.OverflowEvidence = residentOverflow.Evidence
			plan.setOverflow(residentOverflow)
		}
		if kind != "" {
			adm := leasedAdmission(mgr, kind, b, h, now, opts.NeedSession)
			target.Lease = adm.Lease
			target.RemainingS = adm.RemainingS
			target.OverflowState = adm.OverflowState
			target.OverflowFailures = adm.OverflowFailures
			target.OverflowThreshold = adm.OverflowThreshold
			target.OverflowEvidence = adm.OverflowEvidence
			plan.setOverflow(sched.OverflowStatus{
				State: adm.OverflowState, Failures: adm.OverflowFailures,
				Threshold: adm.OverflowThreshold, Evidence: adm.OverflowEvidence,
			})
			if !adm.Admitted {
				if opts.ObserveTarget != nil {
					opts.ObserveTarget(target)
				}
				reason, code := adm.Reason, adm.Code
				// PIN-1：硬门不过时等待/失败原因仍带 pin 原因，便于排队与超时诊断。
				if opts.pinActive() {
					reason = fmt.Sprintf("pin %s（%s）硬门未过：%s", opts.PinLease.String(), opts.PinMode, adm.Reason)
					if code == "" {
						code = sched.WaitReasonPinMismatch
					}
				}
				reject(b.Name, reason, code)
				if adm.CooldownUntil > 0 {
					if opts.pinActive() && opts.PinMode == sched.PinModeStrict {
						lease, ok, _ := pinLeaseForSampledRow(mgr, kind, b.Name, h, adm.Lease, opts.PinLease, now)
						// Don't advertise the sampled lease's cooldown for a
						// different, pinned lease that hasn't passed these gates.
						if !ok || lease != adm.Lease {
							continue
						}
					}
					if opts.RejectTarget == nil || opts.RejectTarget(target) == "" {
						noteCooldown(target.Lease.Backend, adm.CooldownUntil)
					}
				}
				continue
			}
			// PIN-1 代次校验（单租约路径）：pin 命中后端但租约代次已变，pin 失效。
			// 池感知解析见 pinLeaseForSampledRow：kaggle 等通用行（行名 != 租约名）
			// 按池内目标租约校验代次，并确认采样到的执行端与 pin 不矛盾后才放行；
			// 行名==租约名（Colab 既有形态）走原 PinMatchesLease，语义不变。
			if opts.pinActive() && (opts.PinMode == sched.PinModeStrict || opts.PinMode == sched.PinModePrefer) {
				lease, ok, why := pinLeaseForSampledRow(mgr, kind, b.Name, h, adm.Lease, opts.PinLease, now)
				if !ok {
					if opts.PinMode == sched.PinModeStrict {
						code := sched.WaitReasonPinMismatch
						if strings.Contains(why, "generation") {
							code = sched.WaitReasonPinGeneration
						}
						reject(b.Name, fmt.Sprintf("strict pin %s 失效：%s", opts.PinLease.String(), why), code)
						continue
					}
					// prefer：代次不符降级池选，目标本轮不得亲和（此路径无奖励可加，仅记录）
					target.Reason = fmt.Sprintf("prefer pin %s 失效（%s），降级普通选择", opts.PinLease.String(), why)
				} else {
					target.Lease = lease
					if lease.Backend != adm.Lease.Backend && lease.ExpiresAt > 0 {
						target.RemainingS = lease.ExpiresAt - now.Unix()
					}
				}
			}
			if adm.Reason != "" {
				target.Reason = adm.Reason
			}
		}
		if opts.ObserveTarget != nil {
			opts.ObserveTarget(target)
		}
		if opts.RejectTarget != nil {
			if reason := opts.RejectTarget(target); reason != "" {
				reject(b.Name, reason, "")
				continue
			}
		}
		plan.Ordered = append(plan.Ordered, target)
	}

	if dynamic && len(plan.Ordered) > 0 {
		original := append([]Target(nil), plan.Ordered...)
		nowUnix := now.Unix()
		inputs := make([]sched.DynamicInput, 0, len(original))
		for i, t := range original {
			failures, cooldown, _ := rt.FailureSnapshot(t.Backend.Name)
			cooldownUnix := int64(0)
			if !cooldown.IsZero() && cooldown.Unix() > nowUnix {
				cooldownUnix = cooldown.Unix()
			}
			inputs = append(inputs, sched.DynamicInput{
				Index:           i,
				Name:            t.Backend.Name,
				Source:          sched.DynamicSource(t.Backend.Kind, t.Health.RuntimeKind),
				Priority:        t.Backend.Priority,
				OrderIndex:      rp.OrderIndex(t.Backend.Name),
				Wanted:          wantMatches(want, t.Backend, t.Health),
				CPUCores:        t.Health.CPU,
				MemTotalMB:      t.Health.MemTotalMB,
				MemAvailMB:      t.Health.MemAvailMB,
				MemBudgetMB:     router.CgroupHeadroom(t.Health),
				Load1:           t.Health.Load1,
				Sessions:        t.Health.Sessions,
				MaxSessions:     t.Health.MaxSessions,
				FreeSessions:    t.Health.FreeSessions,
				EstMB:           opts.EstMB,
				UptimeS:         t.Health.UptimeS,
				LeaseRemainingS: t.RemainingS,
				LeaseStartedAt:  t.Lease.Started,
				Draining:        t.Lease.Draining,
				Failures:        failures,
				CooldownUntil:   cooldownUnix,
				SpawnSuccess:    -1,
				OS:              t.Health.OS,
				AdapterFits:     true,
			})
		}
		plan.Dynamic = true
		plan.DynamicDecisions = sched.RankDynamic(inputs, nowUnix)
		old := oldPreflightShadow(original, rt, rp, req, want, autoMode)
		reordered := make([]Target, 0, len(plan.DynamicDecisions))
		for _, d := range plan.DynamicDecisions {
			reordered = append(reordered, original[d.Input.Index])
		}
		plan.Ordered = reordered
		newNames := sched.DynamicNames(plan.DynamicDecisions)
		plan.DynamicShadow = fmt.Sprintf("DYN-SHADOW want=%q order=%v old=%v new=%v changed=%v",
			want, rp.Order, old, newNames, !sameDynamicNames(old, newNames))
	}

	// 排序与 router.CandidatesFor 保持一致，避免两处选端结果不同：
	// balance 模式按 BalanceMetric，priority+Order 时 Order 分层先于打分，
	// 无 Order 时 EstMB>0 才按余量/负载打分（EstMB==0 保持纯 priority 序，
	// 即 rt.All 的顺序）。
	if !dynamic && want == "" && len(plan.Ordered) > 1 {
		if rp.IsBalance() || len(rp.Order) > 0 || opts.EstMB > 0 {
			sort.SliceStable(plan.Ordered, func(i, j int) bool {
				ti := router.RoutingTier(rp.Order, plan.Ordered[i].Backend.Name)
				tj := router.RoutingTier(rp.Order, plan.Ordered[j].Backend.Name)
				if ti != tj {
					return ti < tj
				}
				if rp.IsBalance() {
					return rt.BalanceKey(plan.Ordered[i].Backend, plan.Ordered[i].Health, req) >
						rt.BalanceKey(plan.Ordered[j].Backend, plan.Ordered[j].Health, req)
				}
				if opts.EstMB > 0 {
					si := rt.ScoreFor(plan.Ordered[i].Backend, plan.Ordered[i].Health, req)
					sj := rt.ScoreFor(plan.Ordered[j].Backend, plan.Ordered[j].Health, req)
					return si > sj
				}
				return false
			})
		}
	}
	// 执行端分级：auto 模式严格按 resident > colab > kaggle 分层，层内保留
	// 上面的既有评分/优先级/路由顺序（稳定排序不改同层相对顺序）。
	if !dynamic && autoMode && len(plan.Ordered) > 1 {
		sort.SliceStable(plan.Ordered, func(i, j int) bool {
			return sched.RuntimeTierRank(plan.Ordered[i].RuntimeTier) < sched.RuntimeTierRank(plan.Ordered[j].RuntimeTier)
		})
	}
	if len(plan.Ordered) > 0 {
		plan.Target = plan.Ordered[0]
	}
	return plan, nil
}

// PreflightOne 是 Choose(Want=name) 的便捷形式。
func PreflightOne(ctx context.Context, rt *router.Router, mgr *sched.Manager,
	name string, opts Options) (Plan, error) {
	opts.Want = name
	return Choose(ctx, rt, mgr, opts)
}

// wantMatches 报告显式 -backend 是否命中这台执行端（名字、类别 kind、
// leased-runtime 类别或具名租约前缀）。动态模式下 want 只是权重输入，
// 不再是候选白名单。
func wantMatches(want string, b client.Backend, h client.Health) bool {
	want = strings.TrimSpace(want)
	if want == "" || strings.EqualFold(want, "auto") {
		return false
	}
	lw := strings.ToLower(want)
	if backendname.Equal(b.Name, want) {
		return true
	}
	if b.Kind != "" && strings.EqualFold(b.Kind, want) {
		return true
	}
	if kind := leasedRuntimeKind(b, h); kind != "" && strings.EqualFold(kind, want) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(b.Name), lw+"-")
}

// oldPreflightShadow 复现旧 Choose 的排序（want 白名单 + order 分层 + 旧打分
// + auto 分级），只用作动态模式的 shadow 对比，不参与真实决策。
func oldPreflightShadow(ts []Target, rt *router.Router, rp sched.RoutingPolicy,
	req router.Request, want string, autoMode bool) []string {
	kept := make([]Target, 0, len(ts))
	for _, t := range ts {
		if want != "" && !backendname.Equal(t.Backend.Name, want) {
			continue
		}
		kept = append(kept, t)
	}
	if want == "" && len(kept) > 1 && (rp.IsBalance() || len(rp.Order) > 0 || req.EstMB > 0) {
		sort.SliceStable(kept, func(i, j int) bool {
			ti := router.RoutingTier(rp.Order, kept[i].Backend.Name)
			tj := router.RoutingTier(rp.Order, kept[j].Backend.Name)
			if ti != tj {
				return ti < tj
			}
			if rp.IsBalance() {
				return rt.BalanceKey(kept[i].Backend, kept[i].Health, req) >
					rt.BalanceKey(kept[j].Backend, kept[j].Health, req)
			}
			if req.EstMB > 0 {
				return rt.ScoreFor(kept[i].Backend, kept[i].Health, req) >
					rt.ScoreFor(kept[j].Backend, kept[j].Health, req)
			}
			return false
		})
	}
	if autoMode && len(kept) > 1 {
		sort.SliceStable(kept, func(i, j int) bool {
			return sched.RuntimeTierRank(kept[i].RuntimeTier) < sched.RuntimeTierRank(kept[j].RuntimeTier)
		})
	}
	names := make([]string, 0, len(kept))
	for _, t := range kept {
		names = append(names, t.Backend.Name)
	}
	return names
}

func sameDynamicNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Wait 在容量不足时轮询，直到出现可用目标、超时或 ctx 取消。
//
// 这是“轻量队列”：没有中心队列进程，每个提交者自己等；执行端的
// max_jobs/max_sessions 仍是最终闸门。它的价值是把“现在没容量”从
// 立即 503 变成可控等待，并把最后一次 rejected 原因带回给调用方。
//
// timeout<=0 等价于只评估一次；interval<=0 时用 1s。
func Wait(ctx context.Context, rt *router.Router, mgr *sched.Manager,
	opts Options, timeout, interval time.Duration) (Plan, error) {
	start := time.Now()
	if interval <= 0 {
		interval = time.Second
	}
	for {
		plan, err := Choose(ctx, rt, mgr, opts)
		if err != nil {
			return plan, err
		}
		plan.Waited = time.Since(start)
		if plan.OK() {
			return plan, nil
		}
		if timeout <= 0 || plan.Waited >= timeout {
			plan.TimedOut = timeout > 0
			// PIN-1：strict pin 排队超时，失败原因显式带 pin_timeout。
			if plan.TimedOut && opts.pinActive() && opts.PinMode == sched.PinModeStrict {
				plan.PinReason += fmt.Sprintf("；strict pin 排队超时（code=%s，目标租约 %s 一直未通过硬门）",
					sched.WaitReasonPinTimeout, opts.PinLease.String())
			}
			return plan, nil
		}
		// 清掉健康缓存：槽位释放/租约续期后，下一轮必须是新快照。
		// 同时清失败冷却：Wait 是带超时的显式重试循环，每轮都是一次
		// 有意的重新探测，不应被通用失败冷却堵死（冷却只约束一次性决策）。
		for _, b := range rt.Config().Backends {
			rt.Invalidate(b.Name)
			rt.ResetFailures(b.Name)
		}
		d := interval
		if remaining := timeout - plan.Waited; d > remaining {
			d = remaining
		}
		select {
		case <-ctx.Done():
			plan.Waited = time.Since(start)
			return plan, ctx.Err()
		case <-time.After(d):
		}
	}
}

// capabilityReason 检查后端是否具备运行该请求的静态能力。
func capabilityReason(b client.Backend, h client.Health, opts Options) (string, bool) {
	if opts.RemoteOnly && b.Local {
		return "local backend (remote required)", false
	}
	if opts.NeedSession && !b.Session {
		return "session disabled on backend", false
	}
	if !opts.NeedSession && !b.Exec && !b.Local {
		return "exec disabled on backend", false
	}
	if !opts.NeedSession || strings.TrimSpace(opts.Agent) == "" {
		return "", true
	}
	cls := sched.Class(opts.Agent)
	switch cls {
	case "pi":
		return "", true
	case "claude":
		if containsFold(b.Agents, "claude") {
			return "", true
		}
		return "agent claude not declared in backend.agents", false
	default:
		if containsFold(b.Agents, cls) {
			return "", true
		}
		return "agent " + cls + " not declared in backend.agents", false
	}
}

// leasedRuntimeKind 返回后端的 leased-runtime 类别（colab/kaggle/modelscope），
// 常驻执行端返回 ""。kind 来自 backends.json，runtime_kind 来自执行端自报，
// 二者任一命中都算；Kind 优先（配置是权威）。
func leasedRuntimeKind(b client.Backend, h client.Health) string {
	for _, s := range []string{b.Kind, h.RuntimeKind} {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case sched.LeaseKindColab:
			return sched.LeaseKindColab
		case sched.LeaseKindKaggle:
			return sched.LeaseKindKaggle
		case sched.LeaseKindModelScope:
			return sched.LeaseKindModelScope
		case sched.LeaseKindLeased:
			switch strings.ToLower(strings.TrimSpace(b.Provider)) {
			case sched.LeaseKindColab, sched.LeaseKindKaggle, sched.LeaseKindModelScope:
				return strings.ToLower(strings.TrimSpace(b.Provider))
			}
			return sched.LeaseKindLeased
		}
	}
	return ""
}

// residentHealthReason 把 resident 的探活失败归一化成可读文案：只报失败类别
// 与状态码，绝不裸露 ErrText 里的拨号细节（IP/端口/系统报错）。
func residentHealthReason(h client.Health) string {
	switch h.Failure {
	case client.FailHTTP:
		if h.StatusCode > 0 {
			return fmt.Sprintf("resident unhealthy: relay 健康探活未通过 (http %d)", h.StatusCode)
		}
		return "resident unhealthy: relay 健康探活未通过"
	case client.FailTimeout:
		return "resident unhealthy: relay 健康探活超时"
	case client.FailRefused:
		return "resident unhealthy: relay 健康探活被拒（后端未挂载）"
	case client.FailDecode:
		return "resident unhealthy: relay 健康探活响应不可读"
	case client.FailUnreachable:
		return "resident unhealthy: relay 健康探活不可达"
	default:
		return "resident unhealthy: relay 健康探活未通过"
	}
}

// livePoolLeaseByBackend 在某类别的活租约池里按后端名（大小写不敏感）查租约。
// 活租约口径与池准入一致（LiveLeasesForPoolKind：active/starting、未过期、
// 未 degraded、未 draining）；查不到（无租约状态、该类别无此租约）返回 false。
func livePoolLeaseByBackend(mgr *sched.Manager, kind string, now time.Time, backend string) (sched.ColabLease, bool) {
	if mgr == nil || mgr.Colab == nil || strings.TrimSpace(kind) == "" {
		return sched.ColabLease{}, false
	}
	backend = strings.TrimSpace(backend)
	if backend == "" {
		return sched.ColabLease{}, false
	}
	for _, l := range mgr.Colab.LiveLeasesForPoolKind(kind, now) {
		if backendname.Equal(strings.TrimSpace(l.Backend), backend) {
			return l, true
		}
	}
	return sched.ColabLease{}, false
}

// strictPinAllowsBackendRow 是 strict pin 单租约路径的行级门：行名 == pin.Backend
// 是既有语义（Colab 行名即租约名）；池感知扩展是——行名 != pin.Backend、但
// pin.Backend 命名该行类别池内的一条活租约时，该行也是 pin 的候选入口
// （如 backends.json 的 kaggle 行对应租约 kaggle-balsercamps-5，行名与租约名
// 本就不相等），放行后由 pinLeaseForSampledRow 做代次与采样一致性校验。
// 常驻行（kind=="")与无租约状态时不扩展，行为与改动前逐字一致。
func strictPinAllowsBackendRow(mgr *sched.Manager, kind, rowName string, pin sched.PinLease, now time.Time) bool {
	if backendname.Equal(strings.TrimSpace(rowName), strings.TrimSpace(pin.Backend)) {
		return true
	}
	_, ok := livePoolLeaseByBackend(mgr, kind, now, pin.Backend)
	return ok
}

// pinLeaseForSampledRow 解析单租约路径上应与 pin 校验的租约，返回
// (校验租约, 是否命中, 不命中原因)；命中时调用方应把校验租约设为 Target.Lease。
//
//   - 采样租约本身命中（行名==租约名，或通用行健康自报的 runtime_id 已被
//     LeaseForKind 解析到目标租约）：原样返回，Colab 既有语义不变；
//   - 否则若 pin.Backend 命名该类别池内一条活租约：先用池内租约校验
//     runtime_id/代次（代次不符给出精确 generation 原因），再确认采样到的
//     执行端不与 pin 矛盾——采样 runtime_id 命中 pin、或采样是通用行且无
//     任何身份信息（准入用的合成租约，租约视图为权威，另查目标租约临期门）
//     时才认池内租约；采样到的是同池另一条具名租约时拒绝，strict 不落错租约。
func pinLeaseForSampledRow(mgr *sched.Manager, kind, rowName string, h client.Health,
	sampled sched.ColabLease, pin sched.PinLease, now time.Time) (sched.ColabLease, bool, string) {
	if ok, _ := sched.PinMatchesLease(pin, sampled); ok {
		return sampled, true, ""
	}
	_, sampledWhy := sched.PinMatchesLease(pin, sampled)
	pinned, found := livePoolLeaseByBackend(mgr, kind, now, pin.Backend)
	if !found {
		return sampled, false, sampledWhy
	}
	if ok, why := sched.PinMatchesLease(pin, pinned); !ok {
		return pinned, false, why
	}
	pinRID := strings.TrimSpace(pin.RuntimeID)
	sampledRID := strings.TrimSpace(sampled.ID)
	healthRID := strings.TrimSpace(h.RuntimeID)
	if pinRID != "" && (sampledRID == pinRID || healthRID == pinRID) {
		return pinned, true, ""
	}
	if backendname.Equal(strings.TrimSpace(sampled.Backend), strings.TrimSpace(rowName)) && sampledRID == "" && healthRID == "" {
		// 通用行无身份采样：池内目标租约的剩余时间门与准入硬门同口径补查
		// （采样合成租约的到期来自健康自报，可能缺失）。
		if mgr != nil && pinned.ExpiresAt > 0 {
			pol := mgr.Policy.LeasedRuntime(kind)
			remain := pinned.ExpiresAt - now.Unix()
			if pol.MinRemainingS > 0 && remain < int64(pol.MinRemainingS) {
				return pinned, false, fmt.Sprintf("pin 租约 %s expiring：剩余 %ds < min_remaining %ds", pinned.Backend, remain, pol.MinRemainingS)
			}
			if pol.DrainBeforeS > 0 && remain < int64(pol.DrainBeforeS) {
				return pinned, false, fmt.Sprintf("pin 租约 %s draining：剩余 %ds < drain_before %ds", pinned.Backend, remain, pol.DrainBeforeS)
			}
		}
		return pinned, true, ""
	}
	return sampled, false, fmt.Sprintf("backend %q != pin %q（采样租约与 pin 租约不一致）", sampled.Backend, pin.Backend)
}

func leasedAdmission(mgr *sched.Manager, kind string, b client.Backend, h client.Health,
	now time.Time, needSession bool) sched.ColabAdmission {
	c := sched.Candidate{
		Name:              b.Name,
		Healthy:           true,
		Saturated:         h.MaxSessions > 0 && h.Sessions >= int64(h.MaxSessions),
		Priority:          b.Priority,
		CanSession:        b.Session,
		MemTotalMB:        h.MemTotalMB,
		MemAvailMB:        h.MemAvailMB,
		MemWorkingMB:      h.MemWorkingMB,
		MemHighMB:         h.MemHighMB,
		MemMaxMB:          h.MemMaxMB,
		CgroupKnown:       sched.CgroupTrusted(h.CgroupReadable, h.MemWorkingMB, h.MemHighMB, h.MemMaxMB),
		InstanceID:        h.RuntimeID,
		BootID:            h.BootID,
		MemSource:         h.MemSource,
		MemStale:          h.MemTelemetryStale(now, telemetry.DefaultStaleAfter),
		Load1:             h.Load1,
		CPU:               h.CPU,
		LoadPerCPU:        h.LoadPerCPU,
		Sessions:          h.Sessions,
		MaxSessions:       h.MaxSessions,
		FreeSessions:      h.FreeSessions,
		PressureFull10:    h.PressureFull10,
		PressureSome10:    h.PressureSome10,
		PressureCPUSome10: h.PressureCPUSome10,
		PressureCPUFull10: h.PressureCPUFull10,
		MemOOMKills:       h.MemOOMKills,
		Kind:              b.Kind,
		RuntimeTier:       sched.RuntimeTierOfKind(kind, h.RuntimeKind),
		Provider:          b.Provider,
		RuntimeKind:       h.RuntimeKind,
		RuntimeID:         h.RuntimeID,
		LeaseStatus:       h.LeaseStatus,
		LeaseExpiresAt:    h.LeaseExpiresAt,
		Accelerator:       h.Accelerator,
	}
	if mgr == nil {
		return sched.ColabAdmission{Admitted: true, RemainingS: -1, Reason: kind + " ready", Code: sched.WaitReasonOK}
	}
	if needSession {
		return mgr.ColabAdmission(c, now)
	}
	return mgr.ColabExecAdmission(c, now)
}

// —— P0-3 池内多租约准入 ——
//
// poolCache 是一次 Choose 内某一类别 leased-runtime 的池准入缓存
// （ROOTFIX-L3FIX2）。
//
// backends.json 里可以有 7 行 colab kind（L2 按账号动态枚举写入，如 colab、
// colab-a…colab-f），每行都会走进 leasedPoolTarget。池决策只跟该类别的租约
// 视图 + 直探健康有关，与“哪一行”无关；所以第一次决策出来后，其余行直接
// 复用同一份结论：池准入只跑一次、在途预留只记一笔（一次派发 = 一笔预留，
// 而不是一个后端行一笔）。预留句柄只挂在创建这条决策的那个目标上，复用
// 行不重复认领。缓存按类别（colab/kaggle/modelscope）分开，互不串用。
type poolCache struct {
	done              bool
	target            *Target // nil 且 done 为 true 表示“全部拒绝”
	rejReason         string
	rejCode           string
	cooldowns         map[string]int64
	overflowState     string
	overflowFailures  int
	overflowThreshold int
	overflowEvidence  string
}

// leasedPoolTarget 对某类别 leased-runtime 后端做池内准入：把该类别的全部活
// 租约（active / warm / pool 角色）各直探一次健康（executors/<租约>.json 的
// 直连端口，GET /v1/health，免签名），逐台算准入并按
// free_sessions/(1+load_per_cpu) 取最优。返回 (target, decided,
// rejectReason, rejectCode)：
//   - decided=false：池路径不可用（无租约状态、无 executors 目录、直探全败），
//     调用方退回单租约老路径；
//   - decided=true 且 target 非空：选中最优租约（Target.Health 是该租约的
//     直探健康，Target.Lease 是该租约，调用方按它直连）；
//   - decided=true 且 target 为空：全部租约均被拒，rejectReason/Code 说明原因。
//
// 共享端口的租约不直探（relay 按端口分不清两个 executor，直探结果不可信，
// 如 19002 上的 colab 与 colab-a）；这类租约只走单租约老路径。
//
// cache 非空时表示本次 Choose 共享同类别的池决策：已决策过就直接复用
// （不再探活、不再记预留）。
func leasedPoolTarget(ctx context.Context, rt *router.Router, mgr *sched.Manager,
	kind string, b client.Backend, h client.Health, req router.Request, now time.Time,
	opts Options, cache *poolCache) (*Target, bool, string, string) {
	if cache != nil && cache.done {
		if cache.target == nil {
			return nil, true, cache.rejReason, cache.rejCode
		}
		// 复用同一份池决策：租约/健康/原因照搬，只把 Backend 换成当前行
		// （直连地址由调用方按 Lease 解析）；预留句柄不重复认领。
		t := *cache.target
		t.Backend = b
		t.Inflight = ""
		return &t, true, "", ""
	}
	if mgr == nil || mgr.Colab == nil {
		return nil, false, "", ""
	}
	leases := mgr.Colab.LiveLeasesForPoolKind(kind, now)
	if len(leases) == 0 {
		return nil, false, "", ""
	}
	// PIN-1 strict：成本函数前的候选过滤——池租约先按 pin 缩到指定租约，
	// 硬门（健康/剩余时长/draining/mem/load）仍由后面的准入逐台照常判定；
	// pin 目标不存在/代次不符时直接给出带 pin 原因的拒绝结论（调用方据此
	// 排队等待或超时失败，WaitReason 携带 pin 原因码）。
	pin := opts.PinLease
	if opts.pinActive() && opts.PinMode == sched.PinModeStrict {
		kept, dropped, code := sched.FilterLeasesForPinStrict(leases, pin)
		if len(kept) == 0 {
			reason := fmt.Sprintf("%s pool: strict pin %s 无命中租约：%s", kind, pin.String(), strings.Join(dropped, "; "))
			return nil, true, reason, code
		}
		leases = kept
	} else if opts.PinLease.Backend != "" && !opts.pinActive() && opts.PinMode == sched.PinModeStrict {
		// strict 但 pin 非法（缺 backend 或代次）：配置错误，整单拒绝报 pin 原因。
		return nil, true, fmt.Sprintf("%s pool: strict pin 非法（代次必填）：%q", kind, pin.String()), sched.WaitReasonPinGeneration
	}
	dir := strings.TrimSpace(opts.ExecutorsDir)
	if dir == "" {
		dir = executor.DefaultDir()
	}
	pols, err := executor.LoadDir(dir)
	if err != nil {
		return nil, false, "", ""
	}
	// 只认本类别的 executor 策略：colab 池兼容历史的无 kind（常驻写法）文件，
	// 那是池路径出现前的部署形态；kaggle/modelscope 必须显式写 kind。
	kindPols := make([]executor.Policy, 0, len(pols))
	for _, p := range pols {
		if p.Kind == kind || (p.Kind == "" && kind == sched.LeaseKindColab) {
			kindPols = append(kindPols, p)
		}
	}
	if len(kindPols) == 0 {
		return nil, false, "", ""
	}
	// 端口被多个 executor 共用时直探不可信（同 leaseDirectURL 的判定）。
	portCount := map[int]int{}
	portByLease := map[string]int{}
	urlByLease := map[string]string{}
	tierByLease := map[string]string{}
	for _, p := range kindPols {
		// tier 是广义成本派发（影子）的档位输入：executors/*.json 可选字段，
		// 缺失为空串，sched 侧按权重 1.0 处理（不报错）。
		if p.Tier != "" {
			tierByLease[p.Name] = p.Tier
		}
		if p.Listen.Backend <= 0 {
			continue
		}
		portCount[p.Listen.Backend]++
		portByLease[p.Name] = p.Listen.Backend
		urlByLease[p.Name] = p.BackendURL()
	}

	// 并发直探各活租约的健康（4 秒超时；失败的租约直接跳过，不拖垮整池）。
	//
	// 池候选完全由租约视图 + executors/*.json 动态枚举：每个活租约按名字
	// 在 executors 目录里找直连端口（L1 为每个账号写一条 executor 策略，
	// 如 colab-e/19006），不依赖 backends.json 里手写的 colab-* 条目。
	// 新增一个账号 = 一个新租约 + 一份 executor 文件，下一次派发即入池；
	// 同名时以租约/executor 文件为准（端口取自 executor 文件，租约元数据
	// 取自租约文件），backends.json 只提供“哪个后端行是 colab kind”的入口。
	type probe struct {
		lease sched.ColabLease
		h     client.Health
	}
	// ROOTFIX-L2：relay 已判死的执行端不探活（探活会等 4 秒超时，而死亡
	// 信号是秒级到的）。租约视图里仍能看到它，因为租约还没轮转掉。
	var rejects []string
	live := make([]sched.ColabLease, 0, len(leases))
	for _, l := range leases {
		if mark, dead := mgr.ExecutorDead(l.Backend, now); dead {
			rejects = append(rejects, fmt.Sprintf("%s: %s", l.Backend, sched.DeadReason(mark)))
			if opts.ObserveTarget != nil {
				opts.ObserveTarget(Target{Backend: b, Lease: l})
			}
			continue
		}
		live = append(live, l)
	}
	if len(live) == 0 {
		return nil, true, kind + " pool: " + strings.Join(rejects, "; "), sched.WaitReasonBackendUnhealthy
	}
	probes := make([]probe, len(live))
	var wg sync.WaitGroup
	for i, l := range live {
		wg.Add(1)
		go func(i int, l sched.ColabLease) {
			defer wg.Done()
			port, ok := portByLease[l.Backend]
			if !ok || portCount[port] > 1 {
				return
			}
			url := urlByLease[l.Backend]
			pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			hh := client.New(client.Backend{Name: l.Backend, URL: url}).Health(pctx)
			probes[i] = probe{lease: l, h: hh}
		}(i, l)
	}
	wg.Wait()

	var cands []sched.Candidate
	var excluded bool
	var healthByLease = map[string]client.Health{}
	for _, pr := range probes {
		if pr.lease.Backend == "" {
			continue
		}
		t := Target{Backend: b, Health: pr.h, Lease: pr.lease}
		if opts.ObserveTarget != nil {
			opts.ObserveTarget(t)
		}
		if !pr.h.OK {
			continue
		}
		if !rt.ResourceFits(pr.h, req) {
			rejects = append(rejects, fmt.Sprintf("%s: insufficient memory/load for EstMB=%d",
				pr.lease.Backend, opts.EstMB))
			continue
		}
		if opts.RejectTarget != nil {
			if reason := opts.RejectTarget(t); reason != "" {
				rejects = append(rejects, pr.lease.Backend+": "+reason)
				excluded = true
				continue
			}
		}
		cand := leaseCandidate(b, pr.h, pr.lease, tierByLease[pr.lease.Backend], now)
		// PIN-1 prefer：命中 pin 的候选带上亲和奖励（成本项，不改候选集）。
		if opts.pinActive() && opts.PinMode == sched.PinModePrefer {
			if bonus, ok := sched.PinAffinityOf(pr.lease, pin, opts.pinAffinityOf()); ok {
				cand.PinAffinity = bonus
			}
		}
		cands = append(cands, cand)
		healthByLease[pr.lease.Backend] = pr.h
	}
	if len(cands) == 0 {
		// 直探全败或全被 EstMB 挡住：池路径给不出结论，退回单租约老路径
		// （采样健康仍可能可用）。但如果是因为 EstMB 全被拒，明确拒绝
		// 更有用：老路径的 ResourceFits 同样会拒，没必要再探一次。
		// If the caller excluded the probed candidates, the sampled path
		// may still know about a different lease without a direct port.
		if len(rejects) > 0 && !excluded {
			return nil, true, kind + " pool: " + strings.Join(rejects, "; "), ""
		}
		return nil, false, "", ""
	}
	// ROOTFIX-L3FIX5：用原子 claim（读在途 + 打分 + 记预留同一把文件锁）——
	// 非原子的读-评-写会让一批同时到达的派发各自看到 0 在途，全落同一台。
	// MEM-1：est 取画像 p90 与 Options.EstMB 的较大值（声明只选 lane 类防低估，
	// 未声明走 agent 类默认画像），投影准入门与 MB 预留都用它。
	estMB := opts.EstMB
	if mgr != nil {
		estMB = mgr.Policy.ProfileEstMB(opts.Agent, opts.Lane, opts.EstMB)
	}
	// PIN+MEM 并集：pinPtr/PinMode/PinAffinity（PIN 落点与代次语义不回退）
	// 与 estMB 同时传入 ClaimPinMem，strict 过滤/prefer 亲和、投影门与
	// MB 预留记账在同一把文件锁内一并生效。
	var pinPtr *sched.PinLease
	if opts.pinActive() {
		pinPtr = &pin
	}
	adm, inflight := mgr.ColabAdmissionForPoolClaimPinMem(cands, now, opts.NeedSession, pinPtr, opts.PinMode, opts.pinAffinityOf(), estMB)
	if !adm.Admitted {
		// 拒绝不记账（ColabAdmissionForPoolClaim 返回值里的句柄必为空）。
		reason := adm.Reason
		if excluded {
			reason += "; " + strings.Join(rejects, "; ")
		}
		if cache != nil {
			*cache = poolCache{done: true, rejReason: reason, rejCode: adm.Code, cooldowns: adm.PoolCooldowns,
				overflowState: adm.OverflowState, overflowFailures: adm.OverflowFailures,
				overflowThreshold: adm.OverflowThreshold, overflowEvidence: adm.OverflowEvidence}
		}
		return nil, true, reason, adm.Code
	}
	winner := adm.Lease.Backend
	wh, ok := healthByLease[winner]
	if !ok {
		// 不应发生：胜出者必来自 cands，而 cands 都有直探健康。拿到句柄
		// 的这条路径不能带着预留退出，先交还再退回老路径。
		mgr.ReleaseColabInflight(inflight)
		return nil, false, "", ""
	}
	t := &Target{
		Backend:           b,
		Health:            wh,
		Reason:            adm.Reason,
		Lease:             adm.Lease,
		RemainingS:        adm.RemainingS,
		Inflight:          inflight,
		OverflowState:     adm.OverflowState,
		OverflowFailures:  adm.OverflowFailures,
		OverflowThreshold: adm.OverflowThreshold,
		OverflowEvidence:  adm.OverflowEvidence,
	}
	if cache != nil {
		clone := *t
		*cache = poolCache{done: true, target: &clone}
	}
	return t, true, "", ""
}

// leaseCandidate 把某租约的直探健康装成准入用的 Candidate：名字/租约元数据
// 以租约文件为准（健康自报的 runtime id 可能滞后），资源水位以直探健康为准。
// Kind 以租约来源为准：池候选来自某类别的 lease 文件，准入必须走同一类别
// 的 sched 段，不能靠 backends.json 的通用行名猜。
//
// tier 来自 executors/*.json 的可选 tier 字段（由 leasedPoolTarget 预先
// 从策略里按租约名映射好，缺失为空串，costdispatch 取权重 1.0）。
func leaseCandidate(b client.Backend, h client.Health, l sched.ColabLease, tier string, now time.Time) sched.Candidate {
	kind := b.Kind
	if l.Kind != "" {
		kind = l.Kind
	}
	return sched.Candidate{
		Name:              l.Backend,
		Healthy:           true,
		Saturated:         h.MaxSessions > 0 && h.Sessions >= int64(h.MaxSessions),
		Priority:          b.Priority,
		CanSession:        b.Session,
		MemTotalMB:        h.MemTotalMB,
		MemAvailMB:        h.MemAvailMB,
		MemWorkingMB:      h.MemWorkingMB,
		MemHighMB:         h.MemHighMB,
		MemMaxMB:          h.MemMaxMB,
		CgroupKnown:       sched.CgroupTrusted(h.CgroupReadable, h.MemWorkingMB, h.MemHighMB, h.MemMaxMB),
		InstanceID:        firstNonEmptyID(l.ID, h.RuntimeID),
		BootID:            h.BootID,
		MemSource:         h.MemSource,
		MemStale:          h.MemTelemetryStale(now, telemetry.DefaultStaleAfter),
		Load1:             h.Load1,
		CPU:               h.CPU,
		LoadPerCPU:        h.LoadPerCPU,
		Sessions:          h.Sessions,
		MaxSessions:       h.MaxSessions,
		FreeSessions:      h.FreeSessions,
		PressureFull10:    h.PressureFull10,
		PressureSome10:    h.PressureSome10,
		PressureCPUSome10: h.PressureCPUSome10,
		PressureCPUFull10: h.PressureCPUFull10,
		MemOOMKills:       h.MemOOMKills,
		Kind:              kind,
		Tier:              tier,
		RuntimeTier:       sched.RuntimeTierOfKind(kind, h.RuntimeKind),
		RuntimeKind:       h.RuntimeKind,
		RuntimeID:         l.ID,
		LeaseStatus:       l.Status,
		LeaseExpiresAt:    l.ExpiresAt,
		LeaseStartedAt:    l.Started,
		LeaseStarted:      l.Started,
		Accelerator:       l.Accelerator,
	}
}

func firstNonEmptyID(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func slotText(h client.Health, needSession bool) string {
	if needSession && h.MaxSessions > 0 {
		return fmt.Sprintf("%d/%d sessions", h.Sessions, h.MaxSessions)
	}
	return fmt.Sprintf("%d/%d jobs", h.Active, h.MaxJobs)
}

func containsFold(list []string, want string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

// Retryable 判断一个提交错误是否值得换后端重试。
//
// 只应对“连接尚未建立/请求被立即拒绝”的错误重试；调用方还必须确认
// 远端没有产生任何输出，否则重跑会重复副作用。
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	// 只重试“请求没有被执行端接住”的错误。超时/EOF 可能发生在进程已经
	// 启动之后，重跑会重复副作用；这类交给调用方报错。
	for _, frag := range []string{
		"503", "service unavailable", "no available backend",
		"connection refused", "no route to host", "dial tcp",
		"server busy", "empty backend",
	} {
		if strings.Contains(s, frag) {
			return true
		}
	}
	return false
}

// NewTraceID 生成短 trace id，写进 CLI 日志与错误信息，便于把控制面
// 的一次提交和远端/面板日志对上。没有可用的随机源时退回时间戳。
func NewTraceID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
}
