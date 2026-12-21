package dispatch

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func askFixture(t *testing.T) AskRecord {
	t.Helper()
	return AskRecord{
		AskID:        "ask-gugu-000001",
		DispatchID:   "dsp-gugu-ask-01",
		Requester:    "agent-gugu-c",
		WaitFor:      "capability sandbox.exec from backend relay",
		Source:       "taskbook://gugu-ask-sandbox-20261211",
		SourceKind:   "task",
		TimeoutMS:    900000,
		WithdrawPath: "dispatch ask close --via taskbook://gugu-ask-sandbox-20261211",
	}
}

func TestAskRecordFieldsCompleteAndPersisted(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "dispatches.jsonl")
	want := askFixture(t)

	if _, err := OpenAsk(ledger, want); err != nil {
		t.Fatalf("OpenAsk: %v", err)
	}
	events, err := ReadEvents(ledger, want.DispatchID)
	if err != nil || len(events) != 1 {
		t.Fatalf("ReadEvents: len=%d err=%v", len(events), err)
	}
	if events[0].Kind != KindAsk || events[0].Agent != want.Requester {
		t.Fatalf("ask event kind/agent = %q/%q", events[0].Kind, events[0].Agent)
	}
	got, action, reason, err := DecodeAskDetail(events[0].Detail)
	if err != nil {
		t.Fatalf("DecodeAskDetail: %v", err)
	}
	if action != "waiting" || reason != "" {
		t.Fatalf("action/reason = %q/%q", action, reason)
	}
	if got.AskID != want.AskID || got.Requester != want.Requester ||
		got.WaitFor != want.WaitFor || got.Source != want.Source ||
		got.SourceKind != want.SourceKind || got.TimeoutMS != want.TimeoutMS ||
		got.WithdrawPath != want.WithdrawPath || got.DispatchID != want.DispatchID {
		t.Fatalf("AskRecord round-trip mismatch: got=%+v want=%+v", got, want)
	}
	if got.CreatedAtMS <= 0 {
		t.Fatal("created_at_ms missing")
	}

	// 撤回路径不符：不写成功行。
	if _, err := CloseAsk(ledger, want.AskID, AskClose{
		Action: "withdrawn", Via: "side-channel", Reason: "wrong path",
	}); err == nil || !strings.Contains(err.Error(), "withdraw path mismatch") {
		t.Fatalf("CloseAsk with wrong path err=%v", err)
	}
	// 正确路径：追加关闭行，保留原 ask 行。
	if _, err := CloseAsk(ledger, want.AskID, AskClose{
		Action: "withdrawn", Via: want.WithdrawPath, Reason: "operator cancelled",
	}); err != nil {
		t.Fatalf("CloseAsk: %v", err)
	}
	views, err := ReadAsks(ledger)
	if err != nil || len(views) != 1 {
		t.Fatalf("ReadAsks: len=%d err=%v", len(views), err)
	}
	if views[0].Status != "withdrawn" || views[0].Reason != "operator cancelled" || views[0].ClosedMS <= 0 {
		t.Fatalf("closed view = %+v", views[0])
	}
	if views[0].Record.AskID != want.AskID || views[0].Record.WaitFor != want.WaitFor {
		t.Fatalf("session/ask record lost after close: %+v", views[0].Record)
	}
	events, _ = ReadEvents(ledger, want.DispatchID)
	if len(events) != 2 || events[0].Kind != KindAsk || events[1].Kind != KindAskClosed {
		t.Fatalf("append-only ask rows expected: %+v", events)
	}
}

func TestAskRecordIncompleteFailsClosed(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "dispatches.jsonl")
	want := askFixture(t)
	want.TimeoutMS = 0
	want.WithdrawPath = ""
	_, err := OpenAsk(ledger, want)
	if !errors.Is(err, ErrIncompleteAsk) {
		t.Fatalf("OpenAsk err=%v", err)
	}
	for _, field := range []string{"timeout_ms", "withdraw_path"} {
		if !strings.Contains(err.Error(), field) {
			t.Fatalf("error %q missing field %q", err, field)
		}
	}
}

func TestCapabilityMissingExplicitFailure(t *testing.T) {
	cases := []struct {
		name  string
		check CapabilityCheck
		want  error
		field string
	}{
		{
			name:  "credential-not-configured",
			check: CapabilityCheck{Backend: "relay", Capability: "sandbox.exec", Source: "rule://gate0", Returned: true, BudgetKnown: true},
			want:  ErrCapabilityUnauthorized, field: "credential",
		},
		{
			name:  "backend-did-not-return-capability",
			check: CapabilityCheck{Backend: "relay", Capability: "sandbox.exec", Source: "rule://gate0", CredentialConfigured: true, BudgetKnown: true},
			want:  ErrCapabilityUnknown, field: "capability",
		},
		{
			name:  "budget-unknown",
			check: CapabilityCheck{Backend: "relay", Capability: "sandbox.exec", Source: "rule://gate0", Returned: true, CredentialConfigured: true},
			want:  ErrCapabilityUnknown, field: "budget",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.check.Verify()
			if !errors.Is(err, tc.want) {
				t.Fatalf("Verify err=%v want %v", err, tc.want)
			}
			if err == nil || !strings.Contains(err.Error(), "field="+tc.field) {
				t.Fatalf("error %v missing field=%s", err, tc.field)
			}
			if strings.Contains(err.Error(), "no pending") || strings.Contains(err.Error(), "all pass") {
				t.Fatalf("missing capability was whitewashed: %v", err)
			}
			ask := tc.check.Ask("agent-gugu-c")
			if err := ask.Validate(); err != nil {
				t.Fatalf("capability ask incomplete: %v (%+v)", err, ask)
			}
		})
	}
	if err := (CapabilityCheck{Backend: "relay", Capability: "x", Returned: true, CredentialConfigured: true, BudgetKnown: true}).Verify(); err != nil {
		t.Fatalf("complete capability check failed: %v", err)
	}
}

func TestAuthorityEmptyAndStaleNeverBecomeSuccess(t *testing.T) {
	cases := []AuthorityCheck{
		{Authoritative: false, Source: "backend-a", Count: 3},
		{Authoritative: true, Source: "backend-a", Count: 0},
		{Authoritative: true, Source: "backend-a", Count: 3, Stale: true},
	}
	for _, c := range cases {
		err := c.Verify()
		if !errors.Is(err, ErrAuthorityMissing) {
			t.Fatalf("AuthorityCheck %+v err=%v", c, err)
		}
		if strings.Contains(err.Error(), "all pass") || strings.Contains(err.Error(), "no pending") {
			t.Fatalf("empty/stale result whitewashed: %v", err)
		}
	}
	if err := (AuthorityCheck{Authoritative: true, Source: "backend-a", Count: 0, EmptyVerified: true}).Verify(); err != nil {
		t.Fatalf("explicitly verified empty result rejected: %v", err)
	}
}
