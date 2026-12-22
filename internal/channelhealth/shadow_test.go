package channelhealth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// shadowTestConfig builds an isolated three-member transfer chain:
// TEMP_MODEL -> subq -> STABLE_MODEL. It deliberately does not touch the
// default chain or any live binding.
func shadowTestConfig() *Config {
	cfg := DefaultConfig()
	cfg.StatePath = ""
	cfg.InboxRoot = ""
	cfg.Channels = []Channel{
		{
			ID: TempModelID, Provider: "temp_model",
			BaseURL: "https://temp.invalid/v1", Model: "temp-model",
			APIKeyRef: "$SHADOW_TEST_KEY", Placeholder: true,
		},
		{
			ID: "subq", Provider: "subq",
			BaseURL: "https://subq.invalid/v1", Model: "subq-model",
			APIKeyRef: "$SHADOW_TEST_KEY",
		},
		{
			ID: StableModelID, Provider: DefaultStableProvider,
			BaseURL: "https://stable.invalid/v1", Model: DefaultStableModel,
			APIKeyRef: "$SHADOW_TEST_KEY", Paid: true,
		},
	}
	return &cfg
}

func shadowLookup(string) (string, bool) { return "shadow-test-secret", true }

func shadowState(now time.Time) *StateFile {
	st := newState()
	st.Channels[TempModelID] = &ChannelState{
		ID: TempModelID, State: CircuitOpen, Classification: ClassRateLimited,
		ConsecutiveFailures: 2, LastProbeAtMS: nowMS(now), ObservedPass: true, Quota: 1,
	}
	st.Channels["subq"] = &ChannelState{
		ID: "subq", State: CircuitOpen, Classification: ClassAuthDisabled,
		ConsecutiveFailures: 1, LastProbeAtMS: nowMS(now),
	}
	st.Channels[StableModelID] = &ChannelState{
		ID: StableModelID, State: CircuitClosed, Classification: ClassOK,
		LastProbeAtMS: nowMS(now),
	}
	return st
}

// TestShadowChainIsTempSubqStable pins the diagnostic chain named by the
// S2 checkpoint: the temporary member, then subq, then STABLE.
func TestShadowChainIsTempSubqStable(t *testing.T) {
	want := []string{TempModelID, "subq", StableModelID}
	if got := ShadowChainIDs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ShadowChainIDs() = %v, want %v", got, want)
	}
}

// TestShadowClassificationTransfers is the fail-first fixture for the S2
// checkpoint. Before the shadow API exists this file does not compile; after
// the minimal implementation it must report the classification-driven transfer
// from TEMP_MODEL to subq and from subq to STABLE_MODEL, and select STABLE.
func TestShadowClassificationTransfers(t *testing.T) {
	now := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	cfg := shadowTestConfig()
	st := shadowState(now)

	d := BuildShadowDecision(cfg, st, TaskNormal, now, shadowLookup)
	if !d.Shadow || d.Applied {
		t.Fatalf("shadow decision must be shadow=true applied=false: %+v", d)
	}
	if d.Selected != StableModelID {
		t.Fatalf("selected = %q, want %s", d.Selected, StableModelID)
	}
	if got, want := d.Chain, []string{TempModelID, "subq", StableModelID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("chain = %v, want %v", got, want)
	}
	if len(d.Members) != 3 || len(d.Transfers) != 2 {
		t.Fatalf("members/transfers = %d/%d, want 3/2: %+v", len(d.Members), len(d.Transfers), d)
	}
	if m := d.Members[0]; m.ID != TempModelID || m.Healthy || m.TransferAfter != 2 {
		t.Fatalf("temp member = %+v, want unhealthy rate_limited transfer_after=2", m)
	}
	if tr := d.Transfers[0]; tr.From != TempModelID || tr.To != "subq" || !tr.WouldTransfer ||
		tr.FromClassification != ClassRateLimited || !strings.Contains(tr.Reason, "rate_limited") {
		t.Fatalf("temp->subq transfer = %+v", tr)
	}
	if tr := d.Transfers[1]; tr.From != "subq" || tr.To != StableModelID || !tr.WouldTransfer ||
		tr.FromClassification != ClassAuthDisabled || !strings.Contains(tr.Reason, "auth_disabled") {
		t.Fatalf("subq->STABLE transfer = %+v", tr)
	}
}

// TestShadowBelowThresholdHolds pins that a transient classification below its
// consecutive-failure threshold is still usable, so the shadow log records a
// hold instead of a transfer.
func TestShadowBelowThresholdHolds(t *testing.T) {
	now := time.Date(2026, 12, 23, 6, 5, 0, 0, time.UTC)
	cfg := shadowTestConfig()
	st := newState()
	st.Channels[TempModelID] = &ChannelState{
		ID: TempModelID, State: CircuitClosed, Classification: ClassRateLimited,
		ConsecutiveFailures: 1, LastProbeAtMS: nowMS(now), ObservedPass: true, Quota: 1,
	}
	st.Channels["subq"] = &ChannelState{
		ID: "subq", State: CircuitClosed, Classification: ClassOK, LastProbeAtMS: nowMS(now),
	}
	st.Channels[StableModelID] = &ChannelState{
		ID: StableModelID, State: CircuitClosed, Classification: ClassOK, LastProbeAtMS: nowMS(now),
	}

	d := BuildShadowDecision(cfg, st, TaskP0, now, shadowLookup)
	if !d.Members[0].Healthy || d.Selected != TempModelID {
		t.Fatalf("below-threshold temp must stay selected: %+v", d)
	}
	if d.Transfers[0].WouldTransfer {
		t.Fatalf("below-threshold temp must not transfer: %+v", d.Transfers[0])
	}
	if d.Transfers[0].Reason != "healthy_hold" {
		t.Fatalf("hold reason = %q", d.Transfers[0].Reason)
	}
}

// TestShadowNeverMutatesStateOrStableBinding is the safety contract: the
// shadow view and its log are observational only.
func TestShadowNeverMutatesStateOrStableBinding(t *testing.T) {
	now := time.Date(2026, 12, 23, 6, 10, 0, 0, time.UTC)
	cfg := shadowTestConfig()
	st := shadowState(now)
	stateBefore, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	bindingBefore := cfg.Channels[2]
	logPath := filepath.Join(t.TempDir(), "shadow.jsonl")

	d := BuildShadowDecision(cfg, st, TaskNormal, now, shadowLookup)
	if err := AppendShadowDecisionLog(logPath, d); err != nil {
		t.Fatal(err)
	}

	stateAfter, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if string(stateBefore) != string(stateAfter) {
		t.Fatalf("shadow mutated state:\nbefore=%s\nafter=%s", stateBefore, stateAfter)
	}
	if cfg.Channels[2] != bindingBefore {
		t.Fatalf("shadow mutated STABLE binding: before=%+v after=%+v", bindingBefore, cfg.Channels[2])
	}
	if d.StableModelBinding != DefaultStableModelRef {
		t.Fatalf("stable binding in log = %q, want %q", d.StableModelBinding, DefaultStableModelRef)
	}
}

// TestShadowDecisionLogAppend verifies the JSONL log is append-only, parses
// back, is private, and stays intact under concurrent appends.
func TestShadowDecisionLogAppend(t *testing.T) {
	now := time.Date(2026, 12, 23, 6, 15, 0, 0, time.UTC)
	cfg := shadowTestConfig()
	st := shadowState(now)
	logPath := filepath.Join(t.TempDir(), "nested", "shadow.jsonl")

	const writers, each = 4, 3
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < each; j++ {
				d := BuildShadowDecision(cfg, st, TaskNormal, now, shadowLookup)
				if err := AppendShadowDecisionLog(logPath, d); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("log mode = %o, want 600", fi.Mode().Perm())
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != writers*each {
		t.Fatalf("log lines = %d, want %d", len(lines), writers*each)
	}
	for i, line := range lines {
		var got ShadowDecision
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d is not valid JSON: %v: %q", i, err, line)
		}
		if !got.Shadow || got.Applied || got.Chain[0] != TempModelID {
			t.Fatalf("line %d lost shadow invariants: %+v", i, got)
		}
	}
	if strings.Contains(string(raw), "shadow-test-secret") {
		t.Fatalf("shadow log leaked the resolved secret value")
	}
}

// TestShadowCutoverExitWithin24h pins the S3 cutover-exit contract on the S2
// shadow record: the exit is written, is in the future, and is never more than
// 24h away even when the caller passes an oversized value.
func TestShadowCutoverExitWithin24h(t *testing.T) {
	now := time.Date(2026, 12, 23, 6, 20, 0, 0, time.UTC)
	cfg := shadowTestConfig()
	st := shadowState(now)

	d := BuildShadowDecision(cfg, st, TaskNormal, now, shadowLookup)
	if d.CutoverExitAtMS <= d.GeneratedAtMS {
		t.Fatalf("cutover exit not written: %+v", d)
	}
	if delta := d.CutoverExitAtMS - d.GeneratedAtMS; delta > ShadowCutoverMax.Milliseconds() {
		t.Fatalf("cutover exit delta = %dms, want <= 24h", delta)
	}
	if d.CutoverMaxMS != ShadowCutoverMax.Milliseconds() {
		t.Fatalf("cutover max = %d, want %d", d.CutoverMaxMS, ShadowCutoverMax.Milliseconds())
	}

	// An anchor 30h in the past may not push the exit beyond now+24h.
	if got := ShadowCutoverExit(now.Add(-30*time.Hour), now); got.After(now.Add(ShadowCutoverMax)) {
		t.Fatalf("late anchor exit = %s, want <= %s", got, now.Add(ShadowCutoverMax))
	}

	logPath := filepath.Join(t.TempDir(), "shadow-cutover.jsonl")
	d.CutoverExitAtMS = d.GeneratedAtMS + (48 * time.Hour).Milliseconds()
	if err := AppendShadowDecisionLog(logPath, d); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var got ShadowDecision
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &got); err != nil {
		t.Fatalf("shadow log invalid: %v: %s", err, raw)
	}
	if delta := got.CutoverExitAtMS - got.GeneratedAtMS; delta > ShadowCutoverMax.Milliseconds() {
		t.Fatalf("written cutover exit delta = %dms, want <= 24h", delta)
	}
	if !got.Shadow || got.Applied {
		t.Fatalf("shadow invariants lost: %+v", got)
	}
}
