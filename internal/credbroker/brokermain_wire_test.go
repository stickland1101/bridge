package credbroker

import (
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/brokermain"
)

func TestJudgeBrokerMainLandWiring(t *testing.T) {
	req := brokermain.Request{Actor: brokermain.ActorSession, Repo: "stickland1101/bridge", Ref: "main",
		CurrentMain: strings.Repeat("a", 40), Candidate: strings.Repeat("b", 40), ExpectedMain: strings.Repeat("a", 40),
		Green: true, FastForward: true, Allowlist: []string{"stickland1101/bridge"}}
	if v := JudgeBrokerMainLand(req); v.Allow || v.Reason != "session-main-forbidden" {
		t.Fatalf("session wiring got %+v", v)
	}
	req.Actor = brokermain.ActorBroker
	if v := JudgeBrokerMainLand(req); !v.Allow || v.State != "would-land" {
		t.Fatalf("broker wiring got %+v", v)
	}
}

type brokerMainCaptureSink struct{ events []Event }

func (s *brokerMainCaptureSink) WriteAuditEvent(ev Event) error {
	s.events = append(s.events, ev)
	return nil
}

// S4 wiring: the receive-pack path must emit one broker_main shadow audit
// row per non-delete push command (feat/fix allowed, session->main denied),
// so the production audit log carries the trunk-gate-6 true-row keyword.
func TestBrokerMainShadowAuditWiring(t *testing.T) {
	sink := &brokerMainCaptureSink{}
	g := &GitRelay{audit: &AuditLog{sink: sink}}
	rt := &gitRoute{entryName: "git/github", repo: "stickland1101/bridge.git", op: OpPush, tail: "git-receive-pack"}
	old, newOID := strings.Repeat("a", 40), strings.Repeat("b", 40)
	cmds := []pushCommand{
		{Old: old, New: newOID, Ref: "refs/heads/feat/x"},
		{Old: old, New: newOID, Ref: "refs/heads/fix/y"},
		{Old: old, New: newOID, Ref: "refs/heads/main"},
		{Old: old, New: strings.Repeat("0", 40), Ref: "refs/heads/feat/gone"},
	}
	g.auditBrokerMainPush(nil, rt, cmds)
	if len(sink.events) != 3 {
		t.Fatalf("want 3 broker_main rows (delete skipped), got %d: %+v", len(sink.events), sink.events)
	}
	want := []string{
		"broker_main state=allowed reason=ok repo=stickland1101/bridge ref=feat/x",
		"broker_main state=allowed reason=ok repo=stickland1101/bridge ref=fix/y",
		"broker_main state=denied reason=session-main-forbidden repo=stickland1101/bridge ref=main",
	}
	for i, w := range want {
		ev := sink.events[i]
		if ev.Event != "broker_main" || !strings.Contains(ev.Detail, w) {
			t.Fatalf("row %d = event=%q detail=%q, want detail containing %q", i, ev.Event, ev.Detail, w)
		}
	}
}
