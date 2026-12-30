// Package sandboxgate 是沙箱 harness 同源校验 + capability 扩权再问的
// 单一判定点（reuse-6 重落：f4e0296 合入后曾从 main 丢失）。
package sandboxgate

import "slices"

// SameSource 是同源 harness 的唯一合法来源标记。
const SameSource = "same-source"

// Check: harness 非同源一律 DENY_SOURCE；requested 超出 declared 且
// 未批准扩权返回 REASK_ESCALATION:<首个超限 cap>；否则 ALLOW。
func Check(harnessSrc string, declared, requested []string, approved bool) string {
	if harnessSrc != SameSource {
		return "DENY_SOURCE"
	}
	if cap := firstEscalation(declared, requested); cap != "" && !approved {
		return "REASK_ESCALATION:" + cap
	}
	return "ALLOW"
}

func firstEscalation(declared, requested []string) string {
	for _, c := range requested {
		if !slices.Contains(declared, c) {
			return c
		}
	}
	return ""
}
