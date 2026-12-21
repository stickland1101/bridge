// Package backtest 的关系模型一期（只读面）。
//
// 本文件把 lane、backtest 任务与租约（lease）之间的声明关系投影成一张
// 可查询的有向图，并在只读快照上计算依赖就绪、阻塞原因、代际不一致与依赖环。
// 它不写数据库、不改队列状态机，也不领取或续期租约；这些仍属于后续的
// 关系模型落库/调度阶段（见 docs/backtest-lane-lease-relations-20261216.md）。
package backtest

import (
	"fmt"
	"sort"
	"strings"
)

// RelationEntityKind 是关系图中的节点类型。
type RelationEntityKind string

const (
	// RelationLane 表示一个 lane（执行车道）。
	RelationLane RelationEntityKind = "lane"
	// RelationBacktest 表示一个回测任务（check/gate/post）。
	RelationBacktest RelationEntityKind = "backtest"
	// RelationLease 表示一条会话租约。
	RelationLease RelationEntityKind = "lease"
)

// Valid 报告节点类型是否是已定义的类型。
func (k RelationEntityKind) Valid() bool {
	switch k {
	case RelationLane, RelationBacktest, RelationLease:
		return true
	default:
		return false
	}
}

// RelationEdgeKind 是关系图中一条有向边的语义。
type RelationEdgeKind string

const (
	// RelationLaneOwnsLease 表示 lane 当前绑定/持有该租约。
	RelationLaneOwnsLease RelationEdgeKind = "lane_owns_lease"
	// RelationBacktestRunsInLane 表示回测任务归属该 lane。
	RelationBacktestRunsInLane RelationEdgeKind = "backtest_runs_in_lane"
	// RelationBacktestUsesLease 表示回测任务在该租约/代际下执行。
	RelationBacktestUsesLease RelationEdgeKind = "backtest_uses_lease"
	// RelationBacktestDependsOn 表示回测任务之间的依赖关系。
	RelationBacktestDependsOn RelationEdgeKind = "backtest_depends_on"
)

// RelationRef 是关系图中一个节点的稳定引用。
type RelationRef struct {
	Kind RelationEntityKind `json:"kind"`
	ID   string             `json:"id"`
}

// RelationEdge 是一条已排序、可序列化的关系边。
type RelationEdge struct {
	From RelationRef      `json:"from"`
	Kind RelationEdgeKind `json:"kind"`
	To   RelationRef      `json:"to"`
}

// TaskKind 是 backtest 任务的三种语义类型。
//
// 命名刻意与后续 check/gate/post 语义分支保持独立，避免在同一 package
// 合入时发生重复声明。
type TaskKind string

const (
	// TaskKindCheck 是合入前的咨询性检查。
	TaskKindCheck TaskKind = "check"
	// TaskKindGate 是阻塞合入的门禁。
	TaskKindGate TaskKind = "gate"
	// TaskKindPost 是合入后的验证。
	TaskKindPost TaskKind = "post"
)

// ParseTaskKind 解析 "check" / "backtest.check" 等写法，大小写不敏感。
func ParseTaskKind(raw string) (TaskKind, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "backtest.")
	switch TaskKind(s) {
	case TaskKindCheck, TaskKindGate, TaskKindPost:
		return TaskKind(s), nil
	default:
		return "", fmt.Errorf("backtest: 未知任务类型 %q（期望 check|gate|post）", raw)
	}
}

// TaskClass 返回该类型对应的 lane 队列 task_class。
func (k TaskKind) TaskClass() string {
	if !k.Valid() {
		return ""
	}
	return "backtest." + string(k)
}

// Stage 返回 1/2/3（check/gate/post），非法类型返回 0。
func (k TaskKind) Stage() int {
	switch k {
	case TaskKindCheck:
		return 1
	case TaskKindGate:
		return 2
	case TaskKindPost:
		return 3
	default:
		return 0
	}
}

// Valid 报告任务类型是否已定义。
func (k TaskKind) Valid() bool { return k.Stage() != 0 }

// LaneRelation 是 lane 节点的只读快照。
type LaneRelation struct {
	LaneID     string `json:"lane_id"`
	LeaseID    string `json:"lease_id,omitempty"`
	LeaseEpoch int64  `json:"lease_epoch,omitempty"`
	State      string `json:"state,omitempty"`
}

// LeaseRelation 是租约节点的只读快照。
//
// Epoch 是租约代际；ExpiresAtMS 为 0 表示不按时间过期；ReleasedAtMS 非 0
// 表示租约已被主动释放。
type LeaseRelation struct {
	LeaseID      string `json:"lease_id"`
	LaneID       string `json:"lane_id,omitempty"`
	Backend      string `json:"backend,omitempty"`
	Epoch        int64  `json:"epoch,omitempty"`
	ExpiresAtMS  int64  `json:"expires_at_ms,omitempty"`
	ReleasedAtMS int64  `json:"released_at_ms,omitempty"`
}

// Alive 报告在 nowMS 时刻租约是否仍然可用。
func (l LeaseRelation) Alive(nowMS int64) bool {
	if l.ReleasedAtMS > 0 {
		return false
	}
	if l.ExpiresAtMS > 0 && nowMS >= l.ExpiresAtMS {
		return false
	}
	return true
}

// BacktestRelation 是一个回测任务节点的只读快照。
type BacktestRelation struct {
	DispatchID string   `json:"dispatch_id"`
	TicketID   string   `json:"ticket_id,omitempty"`
	LaneID     string   `json:"lane_id"`
	TaskClass  string   `json:"task_class"`
	Kind       TaskKind `json:"kind"`
	Digest     string   `json:"digest,omitempty"`
	DependsOn  []string `json:"depends_on,omitempty"`
	LeaseID    string   `json:"lease_id,omitempty"`
	LeaseEpoch int64    `json:"lease_epoch,omitempty"`
	State      string   `json:"state"`
	Attempts   int      `json:"attempts,omitempty"`
	Epoch      int64    `json:"epoch,omitempty"`
}

// RelationSnapshot 是构建只读关系视图的完整输入。
//
// NowMS 为 0 时表示不按时间判断租约过期（只有显式 ReleasedAtMS 会判死）。
type RelationSnapshot struct {
	NowMS     int64              `json:"now_ms,omitempty"`
	Lanes     []LaneRelation     `json:"lanes,omitempty"`
	Leases    []LeaseRelation    `json:"leases,omitempty"`
	Backtests []BacktestRelation `json:"backtests,omitempty"`
}

// RelationOptions 控制只读视图的解释规则。
type RelationOptions struct {
	// NowMS 大于 0 时覆盖 RelationSnapshot.NowMS。
	NowMS int64
	// ImplicitStageBarrier 为 true 时，后阶段任务必须等待同 lane 所有更早阶段
	// 任务成功完成（check < gate < post），即使没有显式 depends_on。
	ImplicitStageBarrier bool
}

// RelationReadiness 是一个回测任务当前是否可运行的只读判断。
type RelationReadiness struct {
	DispatchID string            `json:"dispatch_id"`
	Ready      bool              `json:"ready"`
	State      string            `json:"state"`
	Blockers   []RelationBlocker `json:"blockers,omitempty"`
}

// RelationBlocker 是阻止任务运行的一条具体原因。
type RelationBlocker struct {
	Code    string      `json:"code"`
	Ref     RelationRef `json:"ref"`
	Message string      `json:"message"`
}

// RelationDiagnostic 是关系快照中的一致性问题。
type RelationDiagnostic struct {
	Severity string      `json:"severity"` // error | warning
	Code     string      `json:"code"`
	Entity   RelationRef `json:"entity"`
	Message  string      `json:"message"`
}

// RelationView 是只读关系图及其校验结果。构造后不可变，可并发读取。
type RelationView struct {
	nowMS int64

	lanes      map[string]LaneRelation
	leases     map[string]LeaseRelation
	backtests  map[string]BacktestRelation
	edges      []RelationEdge
	deps       map[string][]string
	dependents map[string][]string
	diags      []RelationDiagnostic
	cycles     [][]string
	opts       RelationOptions
}

const (
	relationSeverityError   = "error"
	relationSeverityWarning = "warning"

	relationStateUnknown = "unknown"
)

// BuildRelationView 校验快照并构建只读关系视图。
//
// 结构性错误（空 ID、重复 ID、非法任务类型/负代际）返回 error；跨引用缺失、
// 代际不一致、阶段倒置与依赖环则记录在 Diagnostics 中，由 Readiness 给出
// 阻塞原因。函数不修改输入切片。
func BuildRelationView(snapshot RelationSnapshot, opts RelationOptions) (*RelationView, error) {
	v := &RelationView{
		nowMS:      snapshot.NowMS,
		lanes:      map[string]LaneRelation{},
		leases:     map[string]LeaseRelation{},
		backtests:  map[string]BacktestRelation{},
		deps:       map[string][]string{},
		dependents: map[string][]string{},
		opts:       opts,
	}
	if opts.NowMS > 0 {
		v.nowMS = opts.NowMS
	}

	for _, lane := range snapshot.Lanes {
		lane.LaneID = strings.TrimSpace(lane.LaneID)
		lane.LeaseID = strings.TrimSpace(lane.LeaseID)
		lane.State = strings.TrimSpace(lane.State)
		if lane.LaneID == "" {
			return nil, fmt.Errorf("backtest: lane_id 不能为空")
		}
		if lane.LeaseEpoch < 0 {
			return nil, fmt.Errorf("backtest: lane %q lease_epoch 不能为负", lane.LaneID)
		}
		if _, exists := v.lanes[lane.LaneID]; exists {
			return nil, fmt.Errorf("backtest: 重复 lane_id %q", lane.LaneID)
		}
		v.lanes[lane.LaneID] = lane
	}

	for _, lease := range snapshot.Leases {
		lease.LeaseID = strings.TrimSpace(lease.LeaseID)
		lease.LaneID = strings.TrimSpace(lease.LaneID)
		lease.Backend = strings.TrimSpace(lease.Backend)
		if lease.LeaseID == "" {
			return nil, fmt.Errorf("backtest: lease_id 不能为空")
		}
		if lease.Epoch < 0 {
			return nil, fmt.Errorf("backtest: lease %q epoch 不能为负", lease.LeaseID)
		}
		if lease.ExpiresAtMS < 0 || lease.ReleasedAtMS < 0 {
			return nil, fmt.Errorf("backtest: lease %q 时间戳不能为负", lease.LeaseID)
		}
		if _, exists := v.leases[lease.LeaseID]; exists {
			return nil, fmt.Errorf("backtest: 重复 lease_id %q", lease.LeaseID)
		}
		v.leases[lease.LeaseID] = lease
	}

	for _, bt := range snapshot.Backtests {
		bt.DispatchID = strings.TrimSpace(bt.DispatchID)
		bt.TicketID = strings.TrimSpace(bt.TicketID)
		bt.LaneID = strings.TrimSpace(bt.LaneID)
		bt.TaskClass = strings.TrimSpace(bt.TaskClass)
		bt.LeaseID = strings.TrimSpace(bt.LeaseID)
		bt.State = strings.TrimSpace(bt.State)
		if bt.DispatchID == "" {
			return nil, fmt.Errorf("backtest: dispatch_id 不能为空")
		}
		if bt.LeaseEpoch < 0 {
			return nil, fmt.Errorf("backtest: %q lease_epoch 不能为负", bt.DispatchID)
		}
		if bt.Epoch < 0 {
			return nil, fmt.Errorf("backtest: %q epoch 不能为负", bt.DispatchID)
		}
		kind := bt.Kind
		if kind != "" {
			parsed, err := ParseTaskKind(string(kind))
			if err != nil {
				return nil, fmt.Errorf("backtest: %q: %w", bt.DispatchID, err)
			}
			kind = parsed
		}
		if kind == "" && bt.TaskClass != "" {
			parsed, err := ParseTaskKind(bt.TaskClass)
			if err != nil {
				return nil, fmt.Errorf("backtest: %q: %w", bt.DispatchID, err)
			}
			kind = parsed
			bt.TaskClass = kind.TaskClass()
		} else if kind != "" && bt.TaskClass == "" {
			if !kind.Valid() {
				return nil, fmt.Errorf("backtest: %q 非法任务类型 %q", bt.DispatchID, kind)
			}
			bt.TaskClass = kind.TaskClass()
		} else if kind != "" && bt.TaskClass != "" {
			parsed, err := ParseTaskKind(bt.TaskClass)
			if err != nil {
				return nil, fmt.Errorf("backtest: %q: %w", bt.DispatchID, err)
			}
			if parsed != kind {
				return nil, fmt.Errorf("backtest: %q task_class=%q 与 kind=%q 不一致",
					bt.DispatchID, bt.TaskClass, kind)
			}
			bt.TaskClass = kind.TaskClass()
		} else {
			return nil, fmt.Errorf("backtest: %q 缺少 task_class/kind", bt.DispatchID)
		}
		bt.Kind = kind
		if bt.State == "" {
			bt.State = relationStateUnknown
		}
		seen := map[string]bool{}
		deps := make([]string, 0, len(bt.DependsOn))
		for _, dep := range bt.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				return nil, fmt.Errorf("backtest: %q depends_on 含空 ID", bt.DispatchID)
			}
			if dep == bt.DispatchID {
				return nil, fmt.Errorf("backtest: %q 不能依赖自身", bt.DispatchID)
			}
			if seen[dep] {
				return nil, fmt.Errorf("backtest: %q depends_on 重复 %q", bt.DispatchID, dep)
			}
			seen[dep] = true
			deps = append(deps, dep)
		}
		bt.DependsOn = deps
		if _, exists := v.backtests[bt.DispatchID]; exists {
			return nil, fmt.Errorf("backtest: 重复 dispatch_id %q", bt.DispatchID)
		}
		v.backtests[bt.DispatchID] = bt
	}

	v.buildEdges()
	v.checkReferences()
	v.computeCycles()
	v.sortResults()
	return v, nil
}

func (v *RelationView) buildEdges() {
	for _, lane := range v.lanes {
		if lane.LeaseID != "" {
			v.edges = append(v.edges, RelationEdge{
				From: RelationRef{Kind: RelationLane, ID: lane.LaneID},
				Kind: RelationLaneOwnsLease,
				To:   RelationRef{Kind: RelationLease, ID: lane.LeaseID},
			})
		}
	}
	for _, bt := range v.backtests {
		if bt.LaneID != "" {
			v.edges = append(v.edges, RelationEdge{
				From: RelationRef{Kind: RelationBacktest, ID: bt.DispatchID},
				Kind: RelationBacktestRunsInLane,
				To:   RelationRef{Kind: RelationLane, ID: bt.LaneID},
			})
		}
		if bt.LeaseID != "" {
			v.edges = append(v.edges, RelationEdge{
				From: RelationRef{Kind: RelationBacktest, ID: bt.DispatchID},
				Kind: RelationBacktestUsesLease,
				To:   RelationRef{Kind: RelationLease, ID: bt.LeaseID},
			})
		}
		for _, dep := range bt.DependsOn {
			v.edges = append(v.edges, RelationEdge{
				From: RelationRef{Kind: RelationBacktest, ID: bt.DispatchID},
				Kind: RelationBacktestDependsOn,
				To:   RelationRef{Kind: RelationBacktest, ID: dep},
			})
			v.deps[bt.DispatchID] = append(v.deps[bt.DispatchID], dep)
			v.dependents[dep] = append(v.dependents[dep], bt.DispatchID)
		}
	}
	for id := range v.deps {
		sort.Strings(v.deps[id])
	}
	for id := range v.dependents {
		sort.Strings(v.dependents[id])
	}
}

func (v *RelationView) checkReferences() {
	for _, lane := range v.lanes {
		if lane.LeaseID == "" {
			continue
		}
		lease, ok := v.leases[lane.LeaseID]
		if !ok {
			v.addDiagnostic(relationSeverityError, "lane_lease_missing",
				RelationRef{Kind: RelationLane, ID: lane.LaneID},
				fmt.Sprintf("lane %q 绑定的租约 %q 不在快照中", lane.LaneID, lane.LeaseID))
			continue
		}
		if lease.LaneID != "" && lease.LaneID != lane.LaneID {
			v.addDiagnostic(relationSeverityError, "lane_lease_lane_mismatch",
				RelationRef{Kind: RelationLane, ID: lane.LaneID},
				fmt.Sprintf("lane %q 绑定租约 %q，但租约归属 lane %q", lane.LaneID, lease.LeaseID, lease.LaneID))
		}
		if lane.LeaseEpoch != 0 && lease.Epoch != 0 && lane.LeaseEpoch != lease.Epoch {
			v.addDiagnostic(relationSeverityError, "lane_lease_epoch_mismatch",
				RelationRef{Kind: RelationLane, ID: lane.LaneID},
				fmt.Sprintf("lane %q 记录 lease_epoch=%d，租约 %q 当前 epoch=%d",
					lane.LaneID, lane.LeaseEpoch, lease.LeaseID, lease.Epoch))
		}
	}

	for _, lease := range v.leases {
		if lease.LaneID != "" {
			if _, ok := v.lanes[lease.LaneID]; !ok {
				v.addDiagnostic(relationSeverityError, "lease_lane_missing",
					RelationRef{Kind: RelationLease, ID: lease.LeaseID},
					fmt.Sprintf("租约 %q 归属的 lane %q 不在快照中", lease.LeaseID, lease.LaneID))
			}
		}
		if !lease.Alive(v.nowMS) && lease.ReleasedAtMS == 0 {
			v.addDiagnostic(relationSeverityWarning, "lease_expired",
				RelationRef{Kind: RelationLease, ID: lease.LeaseID},
				fmt.Sprintf("租约 %q 在 now_ms=%d 已过期（expires_at_ms=%d）",
					lease.LeaseID, v.nowMS, lease.ExpiresAtMS))
		}
	}

	for _, bt := range v.backtests {
		ref := RelationRef{Kind: RelationBacktest, ID: bt.DispatchID}
		if bt.LaneID == "" {
			v.addDiagnostic(relationSeverityError, "backtest_lane_empty", ref,
				fmt.Sprintf("回测任务 %q 没有 lane_id", bt.DispatchID))
		} else if _, ok := v.lanes[bt.LaneID]; !ok {
			v.addDiagnostic(relationSeverityError, "backtest_lane_missing", ref,
				fmt.Sprintf("回测任务 %q 归属的 lane %q 不在快照中", bt.DispatchID, bt.LaneID))
		}
		if bt.LeaseID != "" {
			lease, ok := v.leases[bt.LeaseID]
			if !ok {
				v.addDiagnostic(relationSeverityError, "backtest_lease_missing", ref,
					fmt.Sprintf("回测任务 %q 使用的租约 %q 不在快照中", bt.DispatchID, bt.LeaseID))
			} else {
				if lease.LaneID != "" && bt.LaneID != "" && lease.LaneID != bt.LaneID {
					v.addDiagnostic(relationSeverityError, "backtest_lease_lane_mismatch", ref,
						fmt.Sprintf("回测任务 %q 在 lane %q，但租约 %q 归属 lane %q",
							bt.DispatchID, bt.LaneID, bt.LeaseID, lease.LaneID))
				}
				if bt.LeaseEpoch != 0 && lease.Epoch != 0 && bt.LeaseEpoch != lease.Epoch {
					v.addDiagnostic(relationSeverityError, "backtest_lease_epoch_mismatch", ref,
						fmt.Sprintf("回测任务 %q 记录 lease_epoch=%d，租约 %q 当前 epoch=%d",
							bt.DispatchID, bt.LeaseEpoch, bt.LeaseID, lease.Epoch))
				}
			}
		}
		for _, dep := range bt.DependsOn {
			target, ok := v.backtests[dep]
			if !ok {
				v.addDiagnostic(relationSeverityError, "dependency_missing", ref,
					fmt.Sprintf("回测任务 %q 依赖的 %q 不在快照中", bt.DispatchID, dep))
				continue
			}
			if target.Kind.Stage() > bt.Kind.Stage() {
				v.addDiagnostic(relationSeverityError, "dependency_stage_order", ref,
					fmt.Sprintf("回测任务 %q（%s）依赖了更晚阶段的 %q（%s）",
						bt.DispatchID, bt.Kind, dep, target.Kind))
			}
		}
	}
}

func (v *RelationView) addDiagnostic(severity, code string, entity RelationRef, message string) {
	v.diags = append(v.diags, RelationDiagnostic{
		Severity: severity,
		Code:     code,
		Entity:   entity,
		Message:  message,
	})
}

// computeCycles 用 Tarjan 强连通分量找出依赖环；每个分量内节点排序。
func (v *RelationView) computeCycles() {
	index := 0
	indices := map[string]int{}
	lowlink := map[string]int{}
	onStack := map[string]bool{}
	var stack []string
	var strong [][]string

	var connect func(string)
	connect = func(id string) {
		indices[id] = index
		lowlink[id] = index
		index++
		stack = append(stack, id)
		onStack[id] = true

		for _, dep := range v.deps[id] {
			if _, exists := v.backtests[dep]; !exists {
				continue
			}
			if _, seen := indices[dep]; !seen {
				connect(dep)
				if lowlink[dep] < lowlink[id] {
					lowlink[id] = lowlink[dep]
				}
			} else if onStack[dep] && indices[dep] < lowlink[id] {
				lowlink[id] = indices[dep]
			}
		}

		if lowlink[id] != indices[id] {
			return
		}
		var component []string
		for {
			last := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[last] = false
			component = append(component, last)
			if last == id {
				break
			}
		}
		if len(component) > 1 {
			strong = append(strong, component)
			return
		}
		// 单节点自环也是环；自依赖在构建时已被拒绝，这里保留防御。
		for _, dep := range v.deps[component[0]] {
			if dep == component[0] {
				strong = append(strong, component)
				break
			}
		}
	}

	ids := v.backtestIDs()
	for _, id := range ids {
		if _, seen := indices[id]; !seen {
			connect(id)
		}
	}
	for _, component := range strong {
		sort.Strings(component)
	}
	sort.Slice(strong, func(i, j int) bool { return strong[i][0] < strong[j][0] })
	v.cycles = strong
	for _, component := range strong {
		v.addDiagnostic(relationSeverityError, "dependency_cycle",
			RelationRef{Kind: RelationBacktest, ID: component[0]},
			fmt.Sprintf("回测依赖环：%s", strings.Join(component, " -> ")))
	}
}

func (v *RelationView) sortResults() {
	sort.Slice(v.edges, func(i, j int) bool {
		a, b := v.edges[i], v.edges[j]
		if a.From.Kind != b.From.Kind {
			return a.From.Kind < b.From.Kind
		}
		if a.From.ID != b.From.ID {
			return a.From.ID < b.From.ID
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.To.Kind != b.To.Kind {
			return a.To.Kind < b.To.Kind
		}
		return a.To.ID < b.To.ID
	})
	deduped := v.edges[:0]
	for _, edge := range v.edges {
		if len(deduped) > 0 && deduped[len(deduped)-1] == edge {
			continue
		}
		deduped = append(deduped, edge)
	}
	v.edges = deduped

	sort.Slice(v.diags, func(i, j int) bool {
		a, b := v.diags[i], v.diags[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Entity.Kind != b.Entity.Kind {
			return a.Entity.Kind < b.Entity.Kind
		}
		if a.Entity.ID != b.Entity.ID {
			return a.Entity.ID < b.Entity.ID
		}
		return a.Message < b.Message
	})
}

func (v *RelationView) backtestIDs() []string {
	ids := make([]string, 0, len(v.backtests))
	for id := range v.backtests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// NowMS 返回构建视图时使用的时钟（毫秒）。
func (v *RelationView) NowMS() int64 { return v.nowMS }

// Lane 按 ID 返回 lane 快照。
func (v *RelationView) Lane(id string) (LaneRelation, bool) {
	lane, ok := v.lanes[strings.TrimSpace(id)]
	return lane, ok
}

// Lease 按 ID 返回租约快照。
func (v *RelationView) Lease(id string) (LeaseRelation, bool) {
	lease, ok := v.leases[strings.TrimSpace(id)]
	return lease, ok
}

// Backtest 按 dispatch ID 返回回测任务快照；DependsOn 是副本。
func (v *RelationView) Backtest(id string) (BacktestRelation, bool) {
	bt, ok := v.backtests[strings.TrimSpace(id)]
	if !ok {
		return BacktestRelation{}, false
	}
	bt.DependsOn = append([]string(nil), bt.DependsOn...)
	return bt, true
}

// Lanes 返回按 lane_id 排序的副本。
func (v *RelationView) Lanes() []LaneRelation {
	out := make([]LaneRelation, 0, len(v.lanes))
	for _, lane := range v.lanes {
		out = append(out, lane)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LaneID < out[j].LaneID })
	return out
}

// Leases 返回按 lease_id 排序的副本。
func (v *RelationView) Leases() []LeaseRelation {
	out := make([]LeaseRelation, 0, len(v.leases))
	for _, lease := range v.leases {
		out = append(out, lease)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeaseID < out[j].LeaseID })
	return out
}

// Backtests 返回按 dispatch_id 排序的副本。
func (v *RelationView) Backtests() []BacktestRelation {
	out := make([]BacktestRelation, 0, len(v.backtests))
	for _, bt := range v.backtests {
		bt.DependsOn = append([]string(nil), bt.DependsOn...)
		out = append(out, bt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DispatchID < out[j].DispatchID })
	return out
}

// Edges 返回已排序去重的关系边副本。
func (v *RelationView) Edges() []RelationEdge {
	return append([]RelationEdge(nil), v.edges...)
}

// Diagnostics 返回已排序的一致性问题副本。
func (v *RelationView) Diagnostics() []RelationDiagnostic {
	return append([]RelationDiagnostic(nil), v.diags...)
}

// Cycles 返回依赖环（每个元素是一个强连通分量内的 dispatch ID，已排序）。
func (v *RelationView) Cycles() [][]string {
	out := make([][]string, len(v.cycles))
	for i, cycle := range v.cycles {
		out[i] = append([]string(nil), cycle...)
	}
	return out
}

// Dependencies 返回一个回测任务的直接依赖（排序副本）。
func (v *RelationView) Dependencies(dispatchID string) []string {
	return append([]string(nil), v.deps[strings.TrimSpace(dispatchID)]...)
}

// Dependents 返回直接依赖该任务的回测任务（排序副本）。
func (v *RelationView) Dependents(dispatchID string) []string {
	return append([]string(nil), v.dependents[strings.TrimSpace(dispatchID)]...)
}

// Snapshot 返回规范化、排序后的只读快照副本。
func (v *RelationView) Snapshot() RelationSnapshot {
	return RelationSnapshot{
		NowMS:     v.nowMS,
		Lanes:     v.Lanes(),
		Leases:    v.Leases(),
		Backtests: v.Backtests(),
	}
}

// Readiness 计算一个回测任务当前是否可运行，以及全部阻塞原因。
//
// 判定规则（fail-closed）：
//   - completed/failed/cancelled/expired 等终结态不再可运行；
//   - queued 允许尚未绑定租约；granted/dispatched 必须绑定有效租约；
//   - 绑定租约必须存在、未释放、未过期，且 lease_epoch 与任务记录一致；
//   - 显式依赖必须全部 completed；
//   - 开启 ImplicitStageBarrier 时，同 lane 更早阶段任务必须全部 completed。
func (v *RelationView) Readiness(dispatchID string) (RelationReadiness, error) {
	id := strings.TrimSpace(dispatchID)
	bt, ok := v.backtests[id]
	if !ok {
		return RelationReadiness{}, fmt.Errorf("backtest: 关系快照中没有 dispatch_id %q", id)
	}
	out := RelationReadiness{DispatchID: id, State: bt.State}
	add := func(code string, ref RelationRef, msg string) {
		out.Blockers = append(out.Blockers, RelationBlocker{Code: code, Ref: ref, Message: msg})
	}
	self := RelationRef{Kind: RelationBacktest, ID: id}

	if relationTerminal(bt.State) {
		add("task_terminal", self, "任务已处于终结态: "+bt.State)
		out.Blockers = dedupeBlockers(out.Blockers)
		return out, nil
	}
	if !relationRunnableState(bt.State) {
		add("task_state_unknown", self, "任务状态未知，不能自动判定可运行: "+bt.State)
	}

	if bt.LaneID == "" {
		add("lane_missing", RelationRef{Kind: RelationLane, ID: ""}, "任务没有 lane_id")
	} else if _, ok := v.lanes[bt.LaneID]; !ok {
		add("lane_missing", RelationRef{Kind: RelationLane, ID: bt.LaneID}, "任务归属的 lane 不在快照中")
	}

	needsLease := bt.State == "granted" || bt.State == "dispatched"
	if bt.LeaseID == "" {
		if needsLease {
			add("lease_missing", RelationRef{Kind: RelationLease, ID: ""}, "任务已领取/派发但未绑定租约")
		}
	} else {
		lease, ok := v.leases[bt.LeaseID]
		leaseRef := RelationRef{Kind: RelationLease, ID: bt.LeaseID}
		if !ok {
			add("lease_missing", leaseRef, "任务绑定的租约不在快照中")
		} else {
			if !lease.Alive(v.nowMS) {
				add("lease_expired", leaseRef, "任务绑定的租约已释放或过期")
			}
			if lease.LaneID != "" && bt.LaneID != "" && lease.LaneID != bt.LaneID {
				add("lease_lane_mismatch", leaseRef, "租约归属 lane 与任务 lane 不一致")
			}
			if bt.LeaseEpoch != 0 && lease.Epoch != 0 && bt.LeaseEpoch != lease.Epoch {
				add("lease_epoch_mismatch", leaseRef,
					fmt.Sprintf("任务 lease_epoch=%d，租约当前 epoch=%d", bt.LeaseEpoch, lease.Epoch))
			}
		}
	}

	for _, dep := range v.deps[id] {
		ref := RelationRef{Kind: RelationBacktest, ID: dep}
		target, ok := v.backtests[dep]
		if !ok {
			add("dependency_missing", ref, "依赖任务不在快照中")
			continue
		}
		switch relationStateClass(target.State) {
		case relationSuccess:
			// 已满足。
		case relationFailure:
			add("dependency_failed", ref, "依赖任务失败/取消/过期: "+target.State)
		case relationUnknown:
			add("dependency_unknown", ref, "依赖任务状态未知，需人工核对: "+target.State)
		default:
			add("dependency_pending", ref, "依赖任务尚未完成: "+target.State)
		}
	}

	if v.opts.ImplicitStageBarrier && bt.Kind.Valid() {
		for _, other := range v.backtests {
			if other.DispatchID == bt.DispatchID || other.LaneID != bt.LaneID {
				continue
			}
			if other.Kind.Stage() == 0 || other.Kind.Stage() >= bt.Kind.Stage() {
				continue
			}
			if relationStateClass(other.State) != relationSuccess {
				add("stage_barrier", RelationRef{Kind: RelationBacktest, ID: other.DispatchID},
					fmt.Sprintf("同 lane 更早阶段任务 %q（%s）尚未完成: %s", other.DispatchID, other.Kind, other.State))
			}
		}
	}

	out.Blockers = dedupeBlockers(out.Blockers)
	out.Ready = len(out.Blockers) == 0
	return out, nil
}

type relationStateCategory int

const (
	relationPending relationStateCategory = iota
	relationSuccess
	relationFailure
	relationUnknown
)

func relationStateClass(state string) relationStateCategory {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "completed":
		return relationSuccess
	case "failed", "cancelled", "canceled", "expired":
		return relationFailure
	case "unknown":
		return relationUnknown
	default:
		return relationPending
	}
}

func relationTerminal(state string) bool {
	class := relationStateClass(state)
	return class == relationSuccess || class == relationFailure
}

func relationRunnableState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "queued", "granted", "dispatched":
		return true
	default:
		return false
	}
}

func dedupeBlockers(in []RelationBlocker) []RelationBlocker {
	sort.Slice(in, func(i, j int) bool {
		a, b := in[i], in[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Ref.Kind != b.Ref.Kind {
			return a.Ref.Kind < b.Ref.Kind
		}
		if a.Ref.ID != b.Ref.ID {
			return a.Ref.ID < b.Ref.ID
		}
		return a.Message < b.Message
	})
	out := in[:0]
	for _, blocker := range in {
		if len(out) > 0 && out[len(out)-1] == blocker {
			continue
		}
		out = append(out, blocker)
	}
	return out
}
