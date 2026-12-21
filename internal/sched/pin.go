package sched

// PIN-1 lease pin（会话落点指定，2026-12-04）。
//
// pin 与 affinity 是两件不同的事，刻意不混：
//   - pin 是「成本函数前的候选过滤」：strict 模式把池候选集缩到指定租约，
//     硬门（健康/剩余时长/draining/mem/load）照常；prefer 模式不缩候选，只给
//     目标租约加一笔亲和奖励成本项（见 costdispatch 的 PinAffinityBonus）。
//   - 代次校验：pin 必须带 generation（代次必填）；租约当前代次与 pin 不符时
//     pin 失效——strict 直接失败、prefer 降级为普通池选并记日志。
//
// 本文件只放 pin 的纯函数与类型：不发网络请求、不写文件，便于单测。

import (
	"fmt"
	"strconv"
	"strings"
)

// pin 模式。
const (
	// PinModeStrict 严格模式：候选集过滤为指定租约，门不过排队、超时失败，
	// 等待/失败原因都带 pin 原因。
	PinModeStrict = "strict"
	// PinModePrefer 偏好模式：目标租约在广义成本里加亲和奖励（成本项），
	// 其余候选照常参与竞争。
	PinModePrefer = "prefer"
	// PinModeProbe 观测模式（通道核实用）：只记录 pin 判定日志，不改变任何
	// 过滤/打分结果。产品化 probe 通道的落点，不参与 strict/prefer 语义。
	PinModeProbe = "probe"
)

// DefaultPinAffinity 是 prefer 模式亲和奖励的默认量级（分钟等价，保守值）。
// 可由调用方（Options.PinAffinity / BRIDGE_PIN_AFFINITY）覆盖。
const DefaultPinAffinity = 2.0

// PinLease 是一次 pin 的目标租约描述。代次（Generation）必填：<=0 视为
// 非法 pin（strict 下整单失败报 pin 原因，prefer 下 pin 失效降级池选）。
type PinLease struct {
	Backend    string // 租约 backend 名（如 colab-d）
	RuntimeID  string // 租约 runtime id（lease 文件的 id 字段）
	Generation int64  // 租约代次（lease 文件的 generation 字段，缺省回退 updated）
}

// Valid 报告 pin 描述是否合法（backend 非空且代次必填）。
func (p PinLease) Valid() bool {
	return strings.TrimSpace(p.Backend) != "" && p.Generation > 0
}

// String 把 pin 序列化成 "backend:runtime_id:generation" 复合串（env/flag 口径）。
func (p PinLease) String() string {
	return fmt.Sprintf("%s:%s:%d", p.Backend, p.RuntimeID, p.Generation)
}

// ParsePinLease 解析 "backend:runtime_id:generation" 复合串。
// backend 取第一段，generation 取最后一段（必须是正整数），中间整体是
// runtime_id（runtime id 本身可能含冒号）。任一段非法都返回 error。
func ParsePinLease(s string) (PinLease, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return PinLease{}, nil
	}
	first := strings.IndexByte(s, ':')
	last := strings.LastIndexByte(s, ':')
	// 至少两个冒号且三段都非空：backend:runtime_id:generation。
	if first <= 0 || last <= first || last == len(s)-1 {
		return PinLease{}, fmt.Errorf("pin lease 格式应为 backend:runtime_id:generation，得到 %q", s)
	}
	backend := strings.TrimSpace(s[:first])
	runtimeID := strings.TrimSpace(s[first+1 : last])
	gen, err := strconv.ParseInt(strings.TrimSpace(s[last+1:]), 10, 64)
	if err != nil || gen <= 0 {
		return PinLease{}, fmt.Errorf("pin 代次必须是正整数，得到 %q", s[last+1:])
	}
	return PinLease{Backend: backend, RuntimeID: runtimeID, Generation: gen}, nil
}

// EffectiveGeneration 返回租约的当前代次：优先用文件显式的 generation；
// 旧文件没有该字段时回退到 updated（每次发布都会刷新，可当代次用）；
// 两者都没有时退 1（单代次租约，pin 只校验 backend/runtime_id）。
func EffectiveGeneration(l ColabLease) int64 {
	if l.Generation > 0 {
		return l.Generation
	}
	if l.Updated > 0 {
		return l.Updated
	}
	return 1
}

// pinLeaseMatch 判定一条租约是否命中 pin。命中要求：
//   - backend 名一致（大小写不敏感，去空白）；
//   - pin 带了 runtime_id 时与租约 id 一致；
//   - 代次一致：pin.Generation == EffectiveGeneration(lease)。
//
// 返回 (ok, mismatchReason)：不命中时 reason 说明是哪一项不符，供 strict
// 拒绝 / prefer 降级日志使用。
func pinLeaseMatch(p PinLease, l ColabLease) (bool, string) {
	if !strings.EqualFold(strings.TrimSpace(l.Backend), strings.TrimSpace(p.Backend)) {
		return false, fmt.Sprintf("backend %q != pin %q", l.Backend, p.Backend)
	}
	if rid := strings.TrimSpace(p.RuntimeID); rid != "" && rid != strings.TrimSpace(l.ID) {
		return false, fmt.Sprintf("runtime_id %q != pin %q", l.ID, rid)
	}
	if p.Generation != EffectiveGeneration(l) {
		return false, fmt.Sprintf("generation %d != pin %d（代次不符，pin 失效）",
			EffectiveGeneration(l), p.Generation)
	}
	return true, ""
}

// PinMatchesLease 是 pinLeaseMatch 的公开形式（preflight 单租约老路径用）。
func PinMatchesLease(p PinLease, l ColabLease) (bool, string) { return pinLeaseMatch(p, l) }

// FilterLeasesForPinStrict 按 strict pin 过滤池租约候选：只留命中 pin 的租约。
// 返回 (过滤后租约, 未命中明细, 原因码)。全部未命中时过滤结果为空，调用方
// 据此给出带 pin 原因的拒绝（排队等待或超时失败都走这个原因）。
func FilterLeasesForPinStrict(leases []ColabLease, p PinLease) ([]ColabLease, []string, string) {
	out := make([]ColabLease, 0, 1)
	var dropped []string
	code := WaitReasonPinMismatch
	for _, l := range leases {
		ok, why := pinLeaseMatch(p, l)
		if ok {
			out = append(out, l)
			continue
		}
		dropped = append(dropped, fmt.Sprintf("%s: pin 未命中（%s）", l.Backend, why))
		if strings.Contains(why, "generation") {
			code = WaitReasonPinGeneration
		}
	}
	return out, dropped, code
}

// PinAffinityOf 返回某租约相对 pin 的亲和奖励（prefer 模式成本项）。
// 命中且代次相符返回 bonus；不命中（含代次不符，即 pin 失效）返回 0，
// 调用方据此记降级日志。
func PinAffinityOf(l ColabLease, p PinLease, bonus float64) (float64, bool) {
	ok, _ := pinLeaseMatch(p, l)
	if !ok {
		return 0, false
	}
	return bonus, true
}
