package sched

import (
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// 连续溢出降级（PLAN §5）与通用连续失败共用同一套实例级健康账本、
// 阈值/指数冷却与半开探测语义，不新增后台进程。
const (
	OverflowStateNone      = "none"
	OverflowStateObserving = "observing"
	OverflowStateOpen      = "open"
	OverflowStateHalfOpen  = "half-open"
)

// OverflowEvidence 是一次溢出判定的可脱敏证据。Text() 只输出单行
// key=value token，供 DISPATCH-DECISION 一行日志稳定检索。
type OverflowEvidence struct {
	ExitCode       int
	ErrorCode      string
	Reason         string
	Stderr         string
	MemOOMKills    uint64
	MemAvailMB     int64
	MemTotalMB     int64
	PressureFull10 float64
}

func sanitizeEvidenceToken(s string) string {
	s = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ", "\"", "", "'", "").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	const max = 160
	if len(s) > max {
		s = strings.TrimSpace(s[:max])
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (e OverflowEvidence) Text() string {
	parts := make([]string, 0, 8)
	if e.ExitCode != 0 {
		parts = append(parts, fmt.Sprintf("exit_code=%d", e.ExitCode))
	}
	if ec := strings.TrimSpace(e.ErrorCode); ec != "" && !strings.EqualFold(ec, "memory_overflow") {
		parts = append(parts, "error_code="+sanitizeEvidenceToken(ec))
	}
	if e.MemOOMKills > 0 {
		parts = append(parts, fmt.Sprintf("oom_kills=%d", e.MemOOMKills))
	}
	if e.MemAvailMB > 0 {
		parts = append(parts, fmt.Sprintf("mem_avail_mb=%d", e.MemAvailMB))
	}
	if e.MemTotalMB > 0 {
		parts = append(parts, fmt.Sprintf("mem_total_mb=%d", e.MemTotalMB))
	}
	if e.PressureFull10 > 0 {
		parts = append(parts, fmt.Sprintf("pressure_full10=%.0f", e.PressureFull10))
	}
	if r := strings.TrimSpace(firstNonEmpty(e.Reason, e.Stderr)); r != "" {
		parts = append(parts, "reason="+sanitizeEvidenceToken(r))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

func OverflowEvidenceFromHealth(kills uint64, availMB, totalMB int64, pressure float64, reason string) OverflowEvidence {
	return OverflowEvidence{
		Reason:         reason,
		MemOOMKills:    kills,
		MemAvailMB:     availMB,
		MemTotalMB:     totalMB,
		PressureFull10: pressure,
	}
}

// IsOverflowFailure 判断一次失败/退出是否属于内存溢出类。137 统一按
// memory_overflow 归类（Linux OOM kill 的常见 SIGKILL 退出码）。
func IsOverflowFailure(detail string, code int, stderr, errorCode string) bool {
	if strings.EqualFold(strings.TrimSpace(errorCode), "memory_overflow") {
		return true
	}
	if code == 137 {
		return true
	}
	s := strings.ToLower(detail + " " + stderr)
	for _, pat := range []string{
		"memory_overflow", "out of memory", "oom_killed", "oom-killed", "oom killed",
		"oom-kill", "oomkilled", "killed process", "cannot allocate memory",
		"exit code 137", "exit=137", "exit 137", "exit_137",
	} {
		if strings.Contains(s, pat) {
			return true
		}
	}
	return strings.Contains(s, "oom") && (strings.Contains(s, "kill") || strings.Contains(s, "memory"))
}

// OverflowStatus 是给准入/决策日志消费的只读溢出状态。
type OverflowStatus struct {
	State         string
	Failures      int
	Threshold     int
	CooldownUntil int64
	Evidence      string
}

func OverflowStatusForHealth(h ColabHealth, threshold int, now time.Time) OverflowStatus {
	if threshold <= 0 {
		threshold = 2
	}
	st := OverflowStatus{
		State:     OverflowStateNone,
		Failures:  h.OverflowFailures,
		Threshold: threshold,
		Evidence:  strings.TrimSpace(h.OverflowEvidence),
	}
	if st.Evidence == "" && strings.TrimSpace(h.OverflowLastError) != "" {
		st.Evidence = sanitizeEvidenceToken(h.OverflowLastError)
	}
	if h.OverflowFailures <= 0 {
		return st
	}
	if h.OverflowFailures < threshold {
		st.State = OverflowStateObserving
		return st
	}
	until := max(h.OverflowCooldownUntil, h.CooldownUntil)
	st.CooldownUntil = until
	if until > now.Unix() {
		st.State = OverflowStateOpen
	} else {
		st.State = OverflowStateHalfOpen
	}
	return st
}

// OverflowStateRank 越大越差：open > half-open > observing/none。
func OverflowStateRank(state string) int {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case OverflowStateOpen:
		return 2
	case OverflowStateHalfOpen:
		return 1
	default:
		return 0
	}
}

func overflowEvidenceOrDash(ev string) string {
	if strings.TrimSpace(ev) == "" {
		return "-"
	}
	return ev
}

func overflowDegradeReason(label string, st OverflowStatus) string {
	state := st.State
	if state == "" {
		state = OverflowStateNone
	}
	threshold := st.Threshold
	if threshold <= 0 {
		threshold = 2
	}
	reason := fmt.Sprintf("%s overflow: state=%s failures=%d/%d evidence=%s",
		label, state, st.Failures, threshold, overflowEvidenceOrDash(st.Evidence))
	if st.State == OverflowStateOpen && st.CooldownUntil > 0 {
		reason += fmt.Sprintf(" cooldown_until=%d", st.CooldownUntil)
	}
	return reason
}

// OverflowDegradeReason 供 preflight/cmd 层复用同一结构化拒绝文案。
func OverflowDegradeReason(label string, st OverflowStatus) string {
	return overflowDegradeReason(label, st)
}

func clearOverflowFailure(h *ColabHealth, resetKills bool) {
	h.OverflowFailures = 0
	h.OverflowCooldownUntil = 0
	h.OverflowLastError = ""
	h.OverflowEvidence = ""
	h.OverflowUpdatedAt = 0
	if resetKills {
		h.OverflowHealthKills = 0
	}
}

func applyOverflowFailure(h *ColabHealth, ev OverflowEvidence, count, threshold, baseCooldownS int, now time.Time) {
	if h == nil || count <= 0 {
		return
	}
	if threshold <= 0 {
		threshold = 2
	}
	if baseCooldownS <= 0 {
		baseCooldownS = 300
	}
	h.OverflowFailures += count
	h.OverflowLastError = sanitizeEvidenceToken(firstNonEmpty(ev.Reason, ev.Stderr, ev.Text()))
	h.OverflowEvidence = ev.Text()
	h.OverflowUpdatedAt = now.Unix()
	if h.OverflowFailures >= threshold {
		cooldown := int64(baseCooldownS) << uint(minInt(h.OverflowFailures-threshold, 6))
		if cooldown > 3600 {
			cooldown = 3600
		}
		until := now.Unix() + cooldown
		if until > h.OverflowCooldownUntil {
			h.OverflowCooldownUntil = until
		}
		if h.OverflowCooldownUntil > h.CooldownUntil {
			h.CooldownUntil = h.OverflowCooldownUntil
		}
	}
}

func (m *Manager) overflowPolicyFor(backend string) ColabPolicy {
	kind := LeaseKindColab
	if m != nil && m.Colab != nil {
		if l, ok := m.Colab.Leases[backend]; ok && l.Kind != "" {
			kind = l.LeaseKind()
		}
	}
	pol := m.Policy.LeasedRuntime(kind)
	if pol.FailureThreshold <= 0 {
		pol.FailureThreshold = 2
	}
	if pol.FailureCooldownS <= 0 {
		pol.FailureCooldownS = 300
	}
	return pol
}

// OverflowStatusFor 返回某后端/实例的溢出状态；实例不匹配的旧记录按空处理。
func (m *Manager) OverflowStatusFor(backend, instanceID string, now time.Time) OverflowStatus {
	if m == nil || m.Colab == nil {
		return OverflowStatus{State: OverflowStateNone, Threshold: 2}
	}
	pol := m.overflowPolicyFor(backend)
	h := filterHealthForInstance(m.Colab.Health[backend], strings.TrimSpace(instanceID))
	return OverflowStatusForHealth(h, pol.FailureThreshold, now)
}

// ObserveOverflowHealth 合并一次健康快照并推进连续溢出计数。只有出现
// 新 OOM kill、pressure_full10>=85 或可用内存<=10% 才视为活跃溢出；
// 累计 kill 水位不漏算，成功后保留水位避免同一 kill 重复计数。
func (m *Manager) ObserveOverflowHealth(backend, instanceID string, hh client.Health, now time.Time) OverflowStatus {
	if m == nil || m.Colab == nil {
		return OverflowStatus{State: OverflowStateNone, Threshold: 2}
	}
	backend = strings.TrimSpace(backend)
	if backend == "" {
		return OverflowStatus{State: OverflowStateNone, Threshold: 2}
	}
	// 读取其他进程（probe/cooldown 过期/半开成功）刚写入的账本，避免旧快照
	// 把已到期 cooldown 仍看成了 open。
	m.Colab.Reload()
	instanceID = strings.TrimSpace(instanceID)
	pol := m.overflowPolicyFor(backend)
	threshold, baseCooldown := pol.FailureThreshold, pol.FailureCooldownS
	if threshold <= 0 {
		threshold = 2
	}
	if baseCooldown <= 0 {
		baseCooldown = 300
	}
	out := OverflowStatus{State: OverflowStateNone, Threshold: threshold}
	update := func(h *ColabHealth) bool {
		if instanceID != "" && !HealthMatchesInstance(h.InstanceID, instanceID) {
			clearOverflowFailure(h, true)
			h.ConsecutiveFailures = 0
			h.CooldownUntil = 0
			h.LastError = ""
		}
		if instanceID != "" {
			h.InstanceID = instanceID
			h.HealthKeyVer = healthKeyVersionCurrent
		}
		var kills uint64
		if hh.MemOOMKills > h.OverflowHealthKills {
			kills = hh.MemOOMKills - h.OverflowHealthKills
		}
		pressureActive := hh.PressureFull10 >= 85
		memLow := hh.MemTotalMB > 0 && hh.MemAvailMB > 0 &&
			hh.MemAvailMB*100/hh.MemTotalMB <= 10
		active := kills > 0 || pressureActive || memLow
		st := OverflowStatusForHealth(*h, threshold, now)
		if !active {
			out = st
			return false
		}
		if kills > 0 {
			h.OverflowHealthKills = hh.MemOOMKills
		}
		if (st.State == OverflowStateOpen || st.State == OverflowStateHalfOpen) && kills == 0 {
			// 已处于 open/半开：合成健康轮询不是一次真实探测，不叠加失败计数，
			// 也不延长 cooldown；只刷新证据，等待真实派发结果清除或续期。
			h.OverflowEvidence = OverflowEvidenceFromHealth(hh.MemOOMKills, hh.MemAvailMB,
				hh.MemTotalMB, hh.PressureFull10, "health_poll").Text()
			h.OverflowUpdatedAt = now.Unix()
			out = OverflowStatusForHealth(*h, threshold, now)
			return true
		}
		count := int(kills)
		if count <= 0 {
			count = 1
		}
		ev := OverflowEvidenceFromHealth(hh.MemOOMKills, hh.MemAvailMB, hh.MemTotalMB,
			hh.PressureFull10, "health_poll")
		applyOverflowFailure(h, ev, count, threshold, baseCooldown, now)
		out = OverflowStatusForHealth(*h, threshold, now)
		return true
	}
	if m.Colab.HealthPath == "" {
		h := m.Colab.Health[backend]
		if update(&h) {
			if m.Colab.Health == nil {
				m.Colab.Health = map[string]ColabHealth{}
			}
			m.Colab.Health[backend] = h
		}
		return out
	}
	err := updateJSON(m.Colab.HealthPath, &colabHealthFile{Version: 1, Backends: map[string]ColabHealth{}},
		func(v any) error {
			f := v.(*colabHealthFile)
			if f.Backends == nil {
				f.Backends = map[string]ColabHealth{}
			}
			sanitizeColabHealthBackends(f.Backends)
			h := f.Backends[backend]
			changed := update(&h)
			if !changed {
				return errNoWrite
			}
			f.Backends[backend] = h
			return nil
		})
	if err != nil {
		// 写失败时至少返回重载后的快照状态，不阻塞派发。
		m.Colab.Reload()
		return m.OverflowStatusFor(backend, instanceID, now)
	}
	m.Colab.Reload()
	if out.Threshold <= 0 {
		out = m.OverflowStatusFor(backend, instanceID, now)
	}
	return out
}

// NoteOverflowFailureFor 显式记录一次连续溢出失败（保留实例隔离）。
func (m *Manager) NoteOverflowFailureFor(backend, instanceID, reason string) error {
	if m == nil || m.Colab == nil || backend == "" {
		return nil
	}
	pol := m.overflowPolicyFor(backend)
	if !IsOverflowFailure(reason, 0, "", "") {
		reason = "memory_overflow: " + reason
	}
	return m.Colab.noteFailureFor(backend, instanceID, reason, time.Now(),
		pol.FailureThreshold, pol.FailureCooldownS, true)
}

// ObserveCandidateOverflow 用候选当前资源快照推进实例级溢出状态。
func (m *Manager) ObserveCandidateOverflow(c Candidate, now time.Time) OverflowStatus {
	if m == nil || m.Colab == nil {
		return OverflowStatus{State: OverflowStateNone, Threshold: 2}
	}
	return m.ObserveOverflowHealth(c.Name, c.RuntimeID, client.Health{
		MemTotalMB:     c.MemTotalMB,
		MemAvailMB:     c.MemAvailMB,
		MemOOMKills:    c.MemOOMKills,
		PressureFull10: c.PressureFull10,
	}, now)
}
