package sched

import (
	"strings"
	"time"
)

// CheckoutProbe 是对目标工作区结账（checkout）的一次只读探测结果。
//
// 2026-12-16 P0：workspace_sync 只推会话 HOME（/tmp），/work 下的仓库目录
// 从未被推过，放置时也不校验目标目录是不是一个可用 checkout，导致 11 个
// lane 共 23 次 blocked。这里把“目录在、是 git 仓库、HEAD 有效、有 origin、
// origin 可达”收敛成一个可判定的快照：任一项不满足都不能把会话绑上去。
type CheckoutProbe struct {
	Exists bool
	GitDir bool
	// HeadOK 表示 `git rev-parse --verify HEAD` 成功：空仓库（只有
	// .git 没有任何提交）或损坏仓库都是 false。
	HeadOK bool
	// Origin 是 remote.origin.url 的本地配置值；空表示没配远端。
	Origin string
	// OriginReachable 表示一次短超时的 `git ls-remote --heads origin`
	// 成功。网络/凭据问题都按不可达处理（保守：宁可换租约，不静默落空仓）。
	OriginReachable bool
	// Detail 是探测过程中的诊断信息（脚本错误、git 输出等），只用于日志。
	Detail string
}

// Ready 报告该 checkout 是否可以直接承接会话。
func (p CheckoutProbe) Ready() bool {
	return p.Exists && p.GitDir && p.HeadOK &&
		strings.TrimSpace(p.Origin) != "" && p.OriginReachable
}

// NotReadyReason 返回第一条不满足项的中文原因（Ready 时为 ""）。
func (p CheckoutProbe) NotReadyReason() string {
	switch {
	case !p.Exists:
		return "工作区目录不存在"
	case !p.GitDir:
		return "缺 .git（不是 git checkout）"
	case !p.HeadOK:
		return "HEAD 无效（空仓库或损坏）"
	case strings.TrimSpace(p.Origin) == "":
		return "缺 remote.origin"
	case !p.OriginReachable:
		return "origin 不可达"
	}
	return ""
}

// CheckoutAction 是放置前对一条租约 checkout 的处置决定。
type CheckoutAction int

const (
	// CheckoutAllow：checkout 就绪，可以绑定。
	CheckoutAllow CheckoutAction = iota
	// CheckoutRepair：未就绪，但还没重跑过 workspace_sync；先修复一次。
	CheckoutRepair
	// CheckoutQuarantine：修复后仍未就绪，隔离该租约（不绑定）。
	CheckoutQuarantine
)

func (a CheckoutAction) String() string {
	switch a {
	case CheckoutAllow:
		return "allow"
	case CheckoutRepair:
		return "repair"
	case CheckoutQuarantine:
		return "quarantine"
	default:
		return "unknown"
	}
}

// DecideCheckoutRepair 是就绪门的纯决策：就绪直接放行；未就绪时只给一次
// 修复机会（重跑 workspace_sync），修复后仍坏才隔离。repairTried 由调用方
// 在真正重推之后置 true 再判一次。
func DecideCheckoutRepair(p CheckoutProbe, repairTried bool) CheckoutAction {
	if p.Ready() {
		return CheckoutAllow
	}
	if !repairTried {
		return CheckoutRepair
	}
	return CheckoutQuarantine
}

// mergeCheckoutQuarantine 把真实租约名下的隔离字段合并到候选名的健康账本上。
// 只合并隔离字段：冷却/连续失败计数仍以候选名为准，不能让另一个名字的
// 冷却拖累候选，也不能让候选的冷却被隔离覆盖。
func mergeCheckoutQuarantine(dst *ColabHealth, src ColabHealth) {
	if dst == nil || !src.CheckoutQuarantined || dst.CheckoutQuarantined {
		return
	}
	dst.CheckoutQuarantined = true
	dst.CheckoutPath = src.CheckoutPath
	dst.CheckoutReason = src.CheckoutReason
	dst.CheckoutSince = src.CheckoutSince
}

// QuarantineCheckout 把一条租约标记为“checkout 未就绪”，写进
// colab-health.json。隔离没有到期时间：只能由一次就绪探测后的
// ClearCheckoutQuarantine 清除（见 PENDING_EDITS 的设计）。
func (s *ColabRuntimeState) QuarantineCheckout(backend, path, reason string, now time.Time) error {
	if s == nil || backend == "" || s.HealthPath == "" {
		return nil
	}
	err := updateJSON(s.HealthPath, &colabHealthFile{Version: 1, Backends: map[string]ColabHealth{}},
		func(v any) error {
			f := v.(*colabHealthFile)
			if f.Backends == nil {
				f.Backends = map[string]ColabHealth{}
			}
			h := f.Backends[backend]
			h.CheckoutQuarantined = true
			h.CheckoutPath = strings.TrimSpace(path)
			h.CheckoutReason = strings.TrimSpace(reason)
			if len(h.CheckoutReason) > 300 {
				h.CheckoutReason = h.CheckoutReason[:300]
			}
			if h.CheckoutSince == 0 {
				h.CheckoutSince = now.Unix()
			}
			h.UpdatedAt = now.Unix()
			f.Backends[backend] = h
			return nil
		})
	if err == nil {
		s.Reload()
	}
	return err
}

// ClearCheckoutQuarantine 清除隔离标记。只应在一次就绪探测之后调用：
// 隔离不会因为时间过去或一次无关的成功而自动消失。
func (s *ColabRuntimeState) ClearCheckoutQuarantine(backend string) error {
	if s == nil || backend == "" || s.HealthPath == "" {
		return nil
	}
	err := updateJSON(s.HealthPath, &colabHealthFile{Version: 1, Backends: map[string]ColabHealth{}},
		func(v any) error {
			f := v.(*colabHealthFile)
			h, ok := f.Backends[backend]
			if !ok || !h.CheckoutQuarantined {
				return errNoWrite
			}
			h.CheckoutQuarantined = false
			h.CheckoutPath = ""
			h.CheckoutReason = ""
			h.CheckoutSince = 0
			if h.ConsecutiveFailures == 0 && h.CooldownUntil == 0 &&
				h.LastError == "" && h.UpdatedAt == 0 {
				delete(f.Backends, backend)
			} else {
				f.Backends[backend] = h
			}
			return nil
		})
	if err == nil {
		s.Reload()
	}
	return err
}
