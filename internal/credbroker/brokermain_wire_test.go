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
