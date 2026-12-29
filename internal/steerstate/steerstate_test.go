package steerstate

import (
	"errors"
	"testing"
	"time"
)

// 场景表冻结 then_hash=ec9091ce (super-3-steer-state, 规格 §3/§4/§6 R6-R12)
// change_kind=code 必需类: unit, regression

func newMachine() (*Machine, *time.Time) {
	now := time.Unix(1700000000, 0)
	m := NewMachine(30*time.Second, func() time.Time { return now })
	return m, &now
}

// R6: steer ack 超时 -> 标记疑似冻结 + p0 事件, 不假定已转向
func TestR6SteerAckTimeoutMarksFrozenP0(t *testing.T) {
	m, now := newMachine()
	m.RegisterSession("s1", "ec9091ce", "turn-1")
	if err := m.Steer("s1", SteerMsg{Text: "stop", Invalidates: []string{"out-a"}}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(31 * time.Second)
	evs := m.CheckTimeouts()
	s, _ := m.Session("s1")
	if !s.SuspectFrozen {
		t.Fatal("ack timeout must mark suspect frozen")
	}
	if s.Turned {
		t.Fatal("must not assume turned without ack")
	}
	found := false
	for _, e := range evs {
		if e.Priority == "p0" && e.Kind == KindStuck && e.SessionID == "s1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("p0 stuck event missing: %+v", evs)
	}
	// ack 在超时前到达则不冻结
	m2, now2 := newMachine()
	m2.RegisterSession("s2", "ec9091ce", "turn-1")
	_ = m2.Steer("s2", SteerMsg{Text: "x"})
	if _, err := m2.AckSteer("s2", "turn-2", "step-1", nil); err != nil {
		t.Fatal(err)
	}
	*now2 = now2.Add(time.Hour)
	if evs := m2.CheckTimeouts(); len(evs) != 0 {
		t.Fatalf("acked steer must not timeout: %+v", evs)
	}
}

// R7: invalidates 清单 -> receipt 声明丢弃, 旧产出不在交付内
func TestR7InvalidatesDiscardedInReceipt(t *testing.T) {
	m, _ := newMachine()
	m.RegisterSession("s1", "ec9091ce", "turn-1")
	m.RegisterOutput("s1", "out-a")
	m.RegisterOutput("s1", "out-b")
	_ = m.Steer("s1", SteerMsg{Text: "turn", Invalidates: []string{"out-a"}})
	r, err := m.AckSteer("s1", "turn-2", "step-1", []string{"out-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Discarded) != 1 || r.Discarded[0] != "out-a" {
		t.Fatalf("receipt must declare discarded: %+v", r)
	}
	for _, o := range m.Deliverable("s1") {
		if o == "out-a" {
			t.Fatal("invalidated output must not be deliverable")
		}
	}
	if len(m.Deliverable("s1")) != 1 {
		t.Fatalf("surviving output lost: %v", m.Deliverable("s1"))
	}
	// ack 未声明丢弃 invalidates -> 拒
	m.RegisterSession("s2", "ec9091ce", "turn-1")
	_ = m.Steer("s2", SteerMsg{Invalidates: []string{"out-x"}})
	if _, err := m.AckSteer("s2", "turn-2", "step", nil); !errors.Is(err, ErrDiscardUndeclared) {
		t.Fatalf("undeclared discard must reject, got %v", err)
	}
}

// R8: steer 夹带改判据被拒, then_hash 不变
func TestR8SteerCannotChangeThenHash(t *testing.T) {
	m, _ := newMachine()
	m.RegisterSession("s1", "ec9091ce", "turn-1")
	err := m.Steer("s1", SteerMsg{Text: "new criteria", NewThenHash: "deadbeef"})
	if !errors.Is(err, ErrThenChange) {
		t.Fatalf("then change via steer must reject, got %v", err)
	}
	s, _ := m.Session("s1")
	if s.ThenHash != "ec9091ce" {
		t.Fatalf("then_hash mutated: %s", s.ThenHash)
	}
	if s.PendingSteer {
		t.Fatal("rejected steer must not pend")
	}
}

// R9: queue 不打断当前步, consumed 回执带 turn_id
func TestR9QueueDoesNotInterrupt(t *testing.T) {
	m, _ := newMachine()
	m.RegisterSession("s1", "ec9091ce", "turn-1")
	m.Queue("s1", "extra info")
	if _, ok := m.ConsumeQueue("s1", "turn-2"); ok {
		t.Fatal("queue must not consume before current step completes")
	}
	s, _ := m.Session("s1")
	if s.CurrentTurn != "turn-1" {
		t.Fatalf("current step interrupted: %s", s.CurrentTurn)
	}
	m.CompleteStep("s1")
	r, ok := m.ConsumeQueue("s1", "turn-2")
	if !ok || r.TurnID != "turn-2" || r.Text != "extra info" {
		t.Fatalf("consumed receipt must carry turn_id: %+v ok=%v", r, ok)
	}
}

// R10: 无三类事件零推送; 投影 diff!=0 -> p0
func TestR10ZeroEventsZeroPush(t *testing.T) {
	m, _ := newMachine()
	m.RegisterSession("s1", "ec9091ce", "turn-1")
	if n := len(m.Pushes()); n != 0 {
		t.Fatalf("zero events must mean zero pushes, got %d", n)
	}
	m.Emit(Event{Kind: "progress", SessionID: "s1"}) // 过程事件不推送
	if n := len(m.Pushes()); n != 0 {
		t.Fatalf("non-decision/auth/stuck event pushed: %d", n)
	}
	for _, k := range []string{KindDecision, KindAuthorization, KindStuck} {
		m.Emit(Event{Kind: k, SessionID: "s1"})
	}
	if n := len(m.Pushes()); n != 3 {
		t.Fatalf("three push kinds must push, got %d", n)
	}
	if ev := m.CheckProjection("hash-a", "hash-a"); ev != nil {
		t.Fatalf("equal projection must not p0: %+v", ev)
	}
	ev := m.CheckProjection("hash-a", "hash-b")
	if ev == nil || ev.Priority != "p0" {
		t.Fatalf("projection diff must p0: %+v", ev)
	}
}

// R11: build 红只产候选不开行; 裁决后建行且同幂等键不重复
func TestR11CandidateOnlyUntilApproved(t *testing.T) {
	m, _ := newMachine()
	c := m.OnBuildFinished(false, "build-1")
	if c == nil || len(m.Tasks()) != 0 {
		t.Fatalf("red build must only candidate: %+v tasks=%v", c, m.Tasks())
	}
	if !m.ApproveCandidate(c.IdempotencyKey) || len(m.Tasks()) != 1 {
		t.Fatal("approval must create exactly one task")
	}
	if m.ApproveCandidate(c.IdempotencyKey) || len(m.Tasks()) != 1 {
		t.Fatal("same idempotency key must not duplicate")
	}
}

// R12: trust=external 不能建行/派发/凭据动作
func TestR12ExternalTrustBlocked(t *testing.T) {
	m, _ := newMachine()
	for _, a := range []string{"create_task", "dispatch", "credential"} {
		if err := m.AttemptAction("external", a); !errors.Is(err, ErrExternalTrust) {
			t.Fatalf("external %s must reject, got %v", a, err)
		}
	}
	if err := m.AttemptAction("internal", "dispatch"); err != nil {
		t.Fatal(err)
	}
}

// 频控: 未 ack steer 不叠加, 合并最新+计数
func TestSteerCoalesce(t *testing.T) {
	m, _ := newMachine()
	m.RegisterSession("s1", "ec9091ce", "turn-1")
	_ = m.Steer("s1", SteerMsg{Text: "first"})
	_ = m.Steer("s1", SteerMsg{Text: "second"})
	s, _ := m.Session("s1")
	if s.SteerCoalesced != 1 || s.PendingSteerText != "second" {
		t.Fatalf("coalesce failed: %+v", s)
	}
}
