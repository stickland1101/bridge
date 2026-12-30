package brokermain

import "testing"

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaC = "cccccccccccccccccccccccccccccccccccccccc"
)

func good() Request {
	return Request{Actor: ActorBroker, Repo: "stickland1101/bridge", Ref: "main",
		CurrentMain: shaA, Candidate: shaB, ExpectedMain: shaA,
		Green: true, FastForward: true, Allowlist: []string{"stickland1101/bridge", "stickland1101/colab-lab"}}
}

func TestJudge(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Request)
		allow      bool
		state, why string
	}{
		{"S1 broker land", func(r *Request) {}, true, "would-land", "ok"},
		{"S1 full ref", func(r *Request) { r.Ref = "refs/heads/main" }, true, "would-land", "ok"},
		{"S1 second allowlist", func(r *Request) { r.Repo = "stickland1101/colab-lab" }, true, "would-land", "ok"},
		{"S3 session main probe", func(r *Request) { r.Actor = ActorSession }, false, "denied", "session-main-forbidden"},
		{"S3 session main even green ff", func(r *Request) { r.Actor = ActorSession; r.Green = true; r.FastForward = true }, false, "denied", "session-main-forbidden"},
		{"S3 session main priority over green", func(r *Request) { r.Actor = ActorSession; r.Green = false }, false, "denied", "session-main-forbidden"},
		{"S5 session feat no green", func(r *Request) { r.Actor = ActorSession; r.Ref = "feat/x-1"; r.Green = false; r.FastForward = false; r.ExpectedMain = shaC }, true, "allowed", "ok"},
		{"S5 session feat full ref", func(r *Request) { r.Actor = ActorSession; r.Ref = "refs/heads/feat/a/b" }, true, "allowed", "ok"},
		{"S3 broker feat", func(r *Request) { r.Ref = "feat/x" }, false, "denied", "broker-main-only"},
		{"S3 beta ref", func(r *Request) { r.Ref = "beta" }, false, "denied", "ref-not-allowed"},
		{"S3 tag ref", func(r *Request) { r.Ref = "refs/tags/v1" }, false, "denied", "ref-not-allowed"},
		{"S2 mainx", func(r *Request) { r.Ref = "mainx" }, false, "denied", "ref-not-allowed"},
		{"S2 main slash", func(r *Request) { r.Ref = "main/extra" }, false, "denied", "ref-not-allowed"},
		{"S2 feat empty", func(r *Request) { r.Actor = ActorSession; r.Ref = "feat/" }, false, "denied", "ref-not-allowed"},
		{"S3 non allowlist", func(r *Request) { r.Repo = "evil/bridge" }, false, "denied", "repo-not-allowlisted"},
		{"S3 allowlist prefix not match", func(r *Request) { r.Repo = "stickland1101/bridge-evil" }, false, "denied", "repo-not-allowlisted"},
		{"S3 allowlist empty", func(r *Request) { r.Allowlist = nil }, false, "denied", "repo-not-allowlisted"},
		{"S3 allowlist priority over green", func(r *Request) { r.Repo = "x/y"; r.Green = false }, false, "denied", "repo-not-allowlisted"},
		{"S3 not green", func(r *Request) { r.Green = false }, false, "denied", "not-green"},
		{"S3 non ff", func(r *Request) { r.FastForward = false }, false, "denied", "non-fast-forward"},
		{"S3 green priority over ff", func(r *Request) { r.Green = false; r.FastForward = false }, false, "denied", "not-green"},
		{"S3 stale base", func(r *Request) { r.ExpectedMain = shaC }, false, "denied", "stale-base"},
		{"S3 stale priority over green", func(r *Request) { r.ExpectedMain = shaC; r.Green = false }, false, "denied", "stale-base"},
		{"S3 force broker", func(r *Request) { r.Force = true }, false, "denied", "force-forbidden"},
		{"S3 force session feat", func(r *Request) { r.Actor = ActorSession; r.Ref = "feat/x"; r.Force = true }, false, "denied", "force-forbidden"},
		{"S3 force priority over stale", func(r *Request) { r.Force = true; r.ExpectedMain = shaC }, false, "denied", "force-forbidden"},
		{"S2 noop", func(r *Request) { r.Candidate = shaA }, false, "denied", "noop"},
		{"S2 noop priority over green", func(r *Request) { r.Candidate = shaA; r.Green = false }, false, "denied", "noop"},
		{"S2 candidate 39", func(r *Request) { r.Candidate = shaB[:39] }, false, "denied", "invalid-request"},
		{"S2 candidate 41", func(r *Request) { r.Candidate = shaB + "b" }, false, "denied", "invalid-request"},
		{"S2 candidate upper", func(r *Request) { r.Candidate = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB" }, false, "denied", "invalid-request"},
		{"S2 candidate nonhex", func(r *Request) { r.Candidate = "gggggggggggggggggggggggggggggggggggggggg" }, false, "denied", "invalid-request"},
		{"S2 current empty", func(r *Request) { r.CurrentMain = "" }, false, "denied", "invalid-request"},
		{"S2 expected empty", func(r *Request) { r.ExpectedMain = "" }, false, "denied", "invalid-request"},
		{"S3 repo empty", func(r *Request) { r.Repo = "" }, false, "denied", "invalid-request"},
		{"S3 ref empty", func(r *Request) { r.Ref = "" }, false, "denied", "invalid-request"},
		{"S3 actor unknown", func(r *Request) { r.Actor = "root" }, false, "denied", "invalid-request"},
		{"S3 actor empty", func(r *Request) { r.Actor = "" }, false, "denied", "invalid-request"},
		{"S2 digits sha ok", func(r *Request) { r.Candidate = "0123456789abcdef0123456789abcdef01234567" }, true, "would-land", "ok"},
	}
	for _, c := range cases {
		r := good()
		c.mutate(&r)
		v := Judge(r)
		if v.Allow != c.allow || v.State != c.state || v.Reason != c.why {
			t.Errorf("%s: got %+v want allow=%v state=%s reason=%s", c.name, v, c.allow, c.state, c.why)
		}
	}
}

func TestAuditLine(t *testing.T) {
	r := good()
	if got, want := AuditLine(r, Judge(r)), "broker_main state=would-land reason=ok repo=stickland1101/bridge ref=main candidate="+shaB; got != want {
		t.Errorf("audit got %q want %q", got, want)
	}
	r.Actor = ActorSession
	if got, want := AuditLine(r, Judge(r)), "broker_main state=denied reason=session-main-forbidden repo=stickland1101/bridge ref=main candidate="+shaB; got != want {
		t.Errorf("audit denied got %q want %q", got, want)
	}
	// property: session can never land main for any green/ff/force combo
	for _, green := range []bool{false, true} {
		for _, ff := range []bool{false, true} {
			for _, force := range []bool{false, true} {
				r := good()
				r.Actor, r.Green, r.FastForward, r.Force = ActorSession, green, ff, force
				if Judge(r).Allow {
					t.Errorf("session main allowed green=%v ff=%v force=%v", green, ff, force)
				}
			}
		}
	}
}
