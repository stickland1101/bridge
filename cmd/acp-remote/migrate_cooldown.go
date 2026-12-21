package main

// 迁移冷却的结构化视图（MIGRATION-COOLDOWN-5881）。
//
// 与 colab 侧 rotation.cooldown_info 同语义：
//   - open：cooldown_until 未到，按剩余时间分 short/medium/long；
//   - half-open：冷却已到期但连续失败未清零，允许一次探活；健康候选优先；
//   - none：没有冷却。
// reason 固定为 consecutive_failures=N（有失败记录）或 cooldown_until。
// 这里只做稳定分类与文案，不改变调度器的冷却判定本身。

import (
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

const (
	migrationCooldownCode      = "migration_cooldown"
	migrationCooldownShortMax  = 60 * time.Second
	migrationCooldownMediumMax = 300 * time.Second
)

type migrationCooldown struct {
	State    string // none|open|half-open
	Left     time.Duration
	Tier     string // none|short|medium|long
	Reason   string
	Failures int
	Until    int64
}

func migrationCooldownTier(left time.Duration) string {
	switch {
	case left <= 0:
		return "none"
	case left <= migrationCooldownShortMax:
		return "short"
	case left <= migrationCooldownMediumMax:
		return "medium"
	default:
		return "long"
	}
}

func migrationCooldownInfo(until int64, failures int, now time.Time) migrationCooldown {
	if failures < 0 {
		failures = 0
	}
	reason := "cooldown_until"
	if failures > 0 {
		reason = fmt.Sprintf("consecutive_failures=%d", failures)
	}
	if until > now.Unix() {
		left := time.Unix(until, 0).Sub(now)
		return migrationCooldown{
			State: "open", Left: left, Tier: migrationCooldownTier(left),
			Reason: reason, Failures: failures, Until: until,
		}
	}
	if until > 0 && failures > 0 {
		// 与 colab 一致：探活档位按失败次数对应的指数退避跨度，而不是 0。
		n := failures - 1
		if n > 6 {
			n = 6
		}
		span := time.Duration(60<<uint(n)) * time.Second
		if span > time.Hour {
			span = time.Hour
		}
		return migrationCooldown{
			State: "half-open", Tier: migrationCooldownTier(span),
			Reason: reason, Failures: failures, Until: until,
		}
	}
	return migrationCooldown{State: "none", Tier: "none", Reason: "none"}
}

// blocker 是候选表/耗尽原因里的单行结构化描述。
func (c migrationCooldown) blocker(name string) string {
	switch c.State {
	case "open":
		return fmt.Sprintf("%s: cooldown %s left (tier=%s state=%s reason=%s)",
			name, max(0, c.Left).Round(time.Millisecond), c.Tier, c.State, c.Reason)
	case "half-open":
		return fmt.Sprintf("%s: cooldown expired (half-open probe) tier=%s state=half-open reason=%s",
			name, c.Tier, c.Reason)
	default:
		return ""
	}
}

func (r *acpRunner) migrationCooldownFor(t preflight.Target, now time.Time) migrationCooldown {
	until, failures := int64(0), 0
	if r != nil && r.mgr != nil && r.mgr.Colab != nil {
		h := r.mgr.Colab.Health[migrationTargetName(t)]
		until, failures = h.CooldownUntil, h.ConsecutiveFailures
	}
	return migrationCooldownInfo(until, failures, now)
}

func (r *acpRunner) migrationCooldownByName(name string, until int64, now time.Time) migrationCooldown {
	failures := 0
	if r != nil && r.mgr != nil && r.mgr.Colab != nil {
		h := r.mgr.Colab.Health[name]
		until = max(until, h.CooldownUntil)
		failures = h.ConsecutiveFailures
	}
	return migrationCooldownInfo(until, failures, now)
}

// migrationOnlyCooldownRejects 表示预检的拒绝项全部是冷却：只有这时才把
// 耗尽原因归为 migration_cooldown，混合原因仍保留 no_alternative_lease。
func migrationOnlyCooldownRejects(p preflight.Plan) bool {
	for name := range p.Rejected {
		if p.RejectedCode[name] != sched.WaitReasonCooldown {
			return false
		}
	}
	return true
}

// exhaustedCode 把选路原因映射成 event/error_code。
func exhaustedCode(noAlt string) string {
	noAlt = strings.TrimSpace(noAlt)
	switch {
	case strings.HasPrefix(noAlt, migrationCooldownCode+":"):
		return migrationCooldownCode
	case noAlt == "repo_probe_transient":
		return "repo_probe_transient"
	case noAlt != "":
		return "no_alternative_lease"
	default:
		return "migration_exhausted"
	}
}
