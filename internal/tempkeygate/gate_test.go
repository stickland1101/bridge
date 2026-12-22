package tempkeygate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/channelhealth"
)

func testNow() time.Time {
	return time.Date(2026, 12, 23, 7, 0, 0, 0, time.UTC)
}

func testEntry(now time.Time) Entry {
	return Entry{
		Name: "smoke", EntryRef: "ai/smoke", Provider: "temp-key-smoke",
		CreatedAtMS: now.Add(-time.Hour).UnixMilli(),
		UpdatedAtMS: now.Add(-time.Minute).UnixMilli(),
		State:       "pooled", Classification: channelhealth.ClassOK,
	}
}

// TestTTLExpiresPoolEntry is the fail-first TTL fixture: a row older than the
// policy TTL must be removed even when every probe field still says ok.
func TestTTLExpiresPoolEntry(t *testing.T) {
	now := testNow()
	e := testEntry(now)
	e.CreatedAtMS = now.Add(-25 * time.Hour).UnixMilli()
	d := Evaluate(e, DefaultPolicy(), now)
	if d.Action != ActionRemove || d.Reason != ReasonTTLExpired {
		t.Fatalf("decision = %+v, want remove/%s", d, ReasonTTLExpired)
	}
	if d.Applied {
		t.Fatalf("pure evaluation must not claim applied: %+v", d)
	}
}

// TestAuthQuotaIsolation pins the auth/quota isolation thresholds: auth needs
// one confirmed failure, quota needs two, and a single quota hit still holds.
func TestAuthQuotaIsolation(t *testing.T) {
	now := testNow()
	p := DefaultPolicy()

	auth := testEntry(now)
	auth.Classification = channelhealth.ClassAuthDisabled
	auth.ConsecutiveFailures = 1
	if d := Evaluate(auth, p, now); d.Action != ActionIsolate || d.Reason != ReasonAuthDisabled {
		t.Fatalf("auth decision = %+v, want isolate/%s", d, ReasonAuthDisabled)
	}

	quota := testEntry(now)
	quota.Classification = channelhealth.ClassRateLimited
	quota.ConsecutiveFailures = 2
	if d := Evaluate(quota, p, now); d.Action != ActionIsolate || d.Reason != ReasonQuotaExhausted {
		t.Fatalf("quota decision = %+v, want isolate/%s", d, ReasonQuotaExhausted)
	}

	quota.ConsecutiveFailures = 1
	if d := Evaluate(quota, p, now); d.Action != ActionHold {
		t.Fatalf("below-threshold quota decision = %+v, want hold", d)
	}
}

// TestProbeConsecutiveFailuresRemove covers the probe-failure removal trigger.
func TestProbeConsecutiveFailuresRemove(t *testing.T) {
	now := testNow()
	e := testEntry(now)
	e.Classification = channelhealth.ClassUpstreamDown
	e.ConsecutiveFailures = DefaultProbeFailureLimit
	d := Evaluate(e, DefaultPolicy(), now)
	if d.Action != ActionRemove || d.Reason != ReasonProbeFailures {
		t.Fatalf("decision = %+v, want remove/%s", d, ReasonProbeFailures)
	}
	e.ConsecutiveFailures--
	if d := Evaluate(e, DefaultPolicy(), now); d.Action != ActionHold {
		t.Fatalf("below-threshold decision = %+v, want hold", d)
	}
}

// TestQualityIsolation covers malformed/forbidden quality evidence.
func TestQualityIsolation(t *testing.T) {
	now := testNow()
	e := testEntry(now)
	e.Classification = channelhealth.ClassMalformed
	e.QualityFailures = DefaultQualityFailureLimit
	d := Evaluate(e, DefaultPolicy(), now)
	if d.Action != ActionIsolate || d.Reason != ReasonQualityIsolated {
		t.Fatalf("decision = %+v, want isolate/%s", d, ReasonQualityIsolated)
	}
}

// TestIsolationGraceThenRemove proves an isolated key is not deleted
// immediately: it stays for the grace window, then becomes removable.
func TestIsolationGraceThenRemove(t *testing.T) {
	now := testNow()
	e := testEntry(now)
	e.State = "isolated"
	e.IsolatedAtMS = now.Add(-30 * time.Minute).UnixMilli()
	e.IsolateReason = ReasonAuthDisabled
	if d := Evaluate(e, DefaultPolicy(), now); d.Action != ActionHold ||
		!strings.Contains(d.Reason, ReasonAuthDisabled) {
		t.Fatalf("inside grace decision = %+v, want isolated hold", d)
	}
	e.IsolatedAtMS = now.Add(-2 * time.Hour).UnixMilli()
	if d := Evaluate(e, DefaultPolicy(), now); d.Action != ActionRemove ||
		d.Reason != ReasonIsolationGrace {
		t.Fatalf("after grace decision = %+v, want remove/%s", d, ReasonIsolationGrace)
	}
}

// TestInFlightIsNotKilled is the safety fixture: a remove decision with a live
// lease is downgraded to retire/deferred, and only the last release makes it
// removable.
func TestInFlightIsNotKilled(t *testing.T) {
	now := testNow()
	g := NewGate(DefaultPolicy())
	g.now = func() time.Time { return now }
	e := testEntry(now)
	e.CreatedAtMS = now.Add(-25 * time.Hour).UnixMilli()

	lease := g.Acquire(e.Name)
	d := g.PlanAt([]Entry{e}, now)[0]
	if d.Action != ActionRetire || !d.Deferred || d.InFlight != 1 {
		t.Fatalf("in-flight decision = %+v, want retire/deferred inflight=1", d)
	}
	lease.Release()
	d = g.PlanAt([]Entry{e}, now)[0]
	if d.Action != ActionRemove || d.Deferred {
		t.Fatalf("after release decision = %+v, want remove", d)
	}
}

// TestShadowWritesCutoverExitWithin24h pins the shadow contract: the record is
// shadow=true/applied=false and the written cutover exit is never more than
// 24h away, even if the policy asks for a longer window.
func TestShadowWritesCutoverExitWithin24h(t *testing.T) {
	now := testNow()
	p := DefaultPolicy()
	p.Shadow = true
	p.MaxShadow = 48 * time.Hour // must be clamped to 24h
	g := NewGate(p)
	g.now = func() time.Time { return now }
	g.NoteShadowStart(now.Add(-6 * time.Hour).UnixMilli())

	d := g.PlanAt([]Entry{testEntry(now)}, now)[0]
	if !d.Shadow || d.Applied {
		t.Fatalf("shadow decision = %+v, want shadow=true applied=false", d)
	}
	if delta := d.CutoverExitAtMS - d.GeneratedAtMS; delta <= 0 || delta > (24*time.Hour).Milliseconds() {
		t.Fatalf("cutover exit delta = %dms, want 0 < delta <= 24h", delta)
	}

	logPath := filepath.Join(t.TempDir(), "nested", "gate-shadow.jsonl")
	rec := g.ShadowRecord([]Decision{d}, now)
	if err := AppendShadowLog(logPath, rec); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var got ShadowRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &got); err != nil {
		t.Fatalf("shadow log is not valid JSON: %v: %s", err, raw)
	}
	if !got.Shadow || got.Applied {
		t.Fatalf("shadow log lost invariants: %+v", got)
	}
	if got.CutoverExitAtMS-got.GeneratedAtMS > (24 * time.Hour).Milliseconds() {
		t.Fatalf("written cutover exit exceeds 24h: %+v", got)
	}
	if fi, err := os.Stat(logPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("shadow log mode = %v err=%v, want 0600", fi.Mode().Perm(), err)
	}

	// The first shadow timestamp is the anchor: after 24h the exit is
	// overdue and shadow may no longer silently extend.
	late := now.Add(19 * time.Hour) // 25h after the first shadow record
	if !ShadowOverdue(g.FirstShadowAtMS(), late.UnixMilli(), p.MaxShadow) {
		t.Fatalf("shadow at %s must be overdue after 24h", late)
	}
	lateRec := g.ShadowRecord([]Decision{d}, late)
	if !lateRec.CutoverOverdue {
		t.Fatalf("late shadow record = %+v, want cutover_overdue=true", lateRec)
	}
}
