package sched

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// FAIL_TO_PASS fixture: 2026-12-18 stale quarantine。
// 隔离已过 TTL 且 origin 已恢复时，旧代码仍把 checkout_quarantined 当作
// 永久硬门，准入返回 checkout_not_ready；新代码应允许这类过期标记进入
// 只读复探（准入不再直接拒绝），由放置门探测 origin 后清除或续期。
func TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	st.Health["colab-a"] = ColabHealth{
		CheckoutQuarantined: true,
		CheckoutPath:        "/work/newapi",
		CheckoutReason:      "origin 不可达",
		CheckoutSince:       now.Add(-2 * time.Hour).Unix(),
		UpdatedAt:           now.Add(-2 * time.Hour).Unix(),
	}
	m := &Manager{Policy: testPolicy(), Colab: st}
	adm := m.ColabAdmission(checkoutTestCandidate("colab-a", now), now)
	if !adm.Admitted {
		t.Fatalf("过期 quarantine 不应继续硬拒，应放行到只读复探：admitted=%v code=%s reason=%s health=%+v",
			adm.Admitted, adm.Code, adm.Reason, adm.Health)
	}
}

// PASS_TO_PASS：未过 TTL 的隔离保持硬门，不做复探/不放行；过期边界按 TTL。
func TestCheckoutQuarantineUnexpiredStaysIsolated(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name   string
		age    time.Duration
		expire bool
	}{
		{"fresh", 0, false},
		{"just-before-ttl", DefaultCheckoutQuarantineTTL - time.Second, false},
		{"at-ttl", DefaultCheckoutQuarantineTTL, true},
		{"past-ttl", DefaultCheckoutQuarantineTTL + time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newCheckoutTestState(t)
			since := now.Add(-tc.age)
			h := ColabHealth{
				CheckoutQuarantined: true, CheckoutPath: "/work/bridge", CheckoutReason: "origin 不可达",
				CheckoutSince: since.Unix(), UpdatedAt: since.Unix(),
				CheckoutExpiresAt: since.Add(DefaultCheckoutQuarantineTTL).Unix(),
			}
			st.Health["colab-a"] = h
			if got := CheckoutQuarantineExpired(h, now); got != tc.expire {
				t.Fatalf("expired=%v want %v (h=%+v)", got, tc.expire, h)
			}
			m := &Manager{Policy: testPolicy(), Colab: st}
			adm := m.ColabAdmission(checkoutTestCandidate("colab-a", now), now)
			if tc.expire {
				if !adm.Admitted {
					t.Fatalf("过期隔离应放行到只读复探：code=%s reason=%s", adm.Code, adm.Reason)
				}
				return
			}
			if adm.Admitted || adm.Code != WaitReasonCheckoutNotReady {
				t.Fatalf("未过期隔离必须保持隔离：admitted=%v code=%s", adm.Admitted, adm.Code)
			}
		})
	}
}

// 兼容旧记录：没有 checkout_until 时按 checkout_since + TTL 推导过期。
func TestCheckoutQuarantineLegacyRecordExpiresBySince(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	old := now.Add(-DefaultCheckoutQuarantineTTL - time.Minute)
	h := ColabHealth{
		CheckoutQuarantined: true, CheckoutPath: "/work/newapi", CheckoutReason: "origin 不可达",
		CheckoutSince: old.Unix(), UpdatedAt: old.Unix(),
	}
	if !CheckoutQuarantineExpired(h, now) {
		t.Fatalf("旧隔离记录应能按 since+TTL 到期复探：%+v", h)
	}
	h.CheckoutSince = now.Add(-time.Minute).Unix()
	h.UpdatedAt = h.CheckoutSince
	if CheckoutQuarantineExpired(h, now) {
		t.Fatalf("未到期的旧记录不应过期：%+v", h)
	}
	h.CheckoutSince = 0
	h.UpdatedAt = 0
	if CheckoutQuarantineExpired(h, now) {
		t.Fatalf("缺少时间锚点时应保守维持隔离：%+v", h)
	}
}

// PASS_TO_PASS：续期只滚动 TTL/复探时间并保留 reason/since，绝不触碰 cooldown。
func TestRenewCheckoutQuarantinePreservesReasonSinceAndCooldown(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	since := now.Add(-2 * time.Hour)
	cooldown := now.Add(10 * time.Minute).Unix()
	raw, err := json.Marshal(colabHealthFile{Version: 1, Backends: map[string]ColabHealth{
		"colab-a": {
			ConsecutiveFailures: 2, CooldownUntil: cooldown, LastError: "dial failed",
			UpdatedAt: since.Unix(), CheckoutQuarantined: true,
			CheckoutPath: "/work/newapi", CheckoutReason: "origin 不可达",
			CheckoutSince: since.Unix(), CheckoutExpiresAt: since.Add(DefaultCheckoutQuarantineTTL).Unix(),
			CheckoutCheckedAt: since.Unix(),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.HealthPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st.Reload()
	if err := st.RenewCheckoutQuarantine("colab-a", now); err != nil {
		t.Fatal(err)
	}
	h := st.Health["colab-a"]
	if !h.CheckoutQuarantined || h.CheckoutPath != "/work/newapi" || h.CheckoutReason != "origin 不可达" {
		t.Fatalf("续期不应丢掉隔离信息：%+v", h)
	}
	if h.CheckoutSince != since.Unix() {
		t.Fatalf("续期应保留 since：got %d want %d", h.CheckoutSince, since.Unix())
	}
	if h.CheckoutExpiresAt != now.Add(DefaultCheckoutQuarantineTTL).Unix() || h.CheckoutCheckedAt != now.Unix() {
		t.Fatalf("续期应滚动 TTL/复探时间：%+v", h)
	}
	if h.CooldownUntil != cooldown || h.ConsecutiveFailures != 2 || h.LastError != "dial failed" {
		t.Fatalf("续期不得触碰 cooldown/失败账本：%+v", h)
	}
	m := &Manager{Policy: testPolicy(), Colab: st}
	adm := m.ColabAdmission(checkoutTestCandidate("colab-a", now), now)
	if adm.Admitted || adm.Code != WaitReasonCheckoutNotReady {
		t.Fatalf("续期后应继续隔离：admitted=%v code=%s", adm.Admitted, adm.Code)
	}
}

// PASS_TO_PASS：复探就绪清除隔离时也不得清 cooldown，不能拿清隔离冒充冷却修复。
func TestClearCheckoutQuarantineKeepsCooldownSemantics(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	cooldown := now.Add(10 * time.Minute).Unix()
	raw, err := json.Marshal(colabHealthFile{Version: 1, Backends: map[string]ColabHealth{
		"colab-a": {
			CheckoutQuarantined: true, CheckoutPath: "/work/bridge", CheckoutReason: "origin 不可达",
			CheckoutSince: now.Add(-2 * time.Hour).Unix(), CooldownUntil: cooldown, ConsecutiveFailures: 2,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.HealthPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st.Reload()
	m := &Manager{Policy: testPolicy(), Colab: st}
	if adm := m.ColabAdmission(checkoutTestCandidate("colab-a", now), now); adm.Admitted || adm.Code != WaitReasonCooldown {
		t.Fatalf("前置：过期隔离也应受 cooldown 约束：admitted=%v code=%s reason=%s", adm.Admitted, adm.Code, adm.Reason)
	}
	if err := st.ClearCheckoutQuarantine("colab-a"); err != nil {
		t.Fatal(err)
	}
	h := st.Health["colab-a"]
	if h.CheckoutQuarantined || h.CheckoutExpiresAt != 0 || h.CheckoutCheckedAt != 0 {
		t.Fatalf("就绪清除应清 quarantine 字段：%+v", h)
	}
	if h.CooldownUntil != cooldown || h.ConsecutiveFailures != 2 {
		t.Fatalf("清隔离不得清 cooldown/失败计数：%+v", h)
	}
	adm := m.ColabAdmission(checkoutTestCandidate("colab-a", now), now)
	if adm.Admitted || adm.Code != WaitReasonCooldown {
		t.Fatalf("cooldown 语义应保持不变：admitted=%v code=%s reason=%s", adm.Admitted, adm.Code, adm.Reason)
	}
}
