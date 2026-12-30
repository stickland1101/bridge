package relaygate

import (
	"strings"
	"testing"
)

// Scenario table (frozen Then, then_hash 85c2f619; change_kind=infra,
// required integration/acceptance/regression; authoritative gates from
// docs/unicom-g1g6-acceptance-checklist-20261224.md):
// S1 artifact set evidence complete (exe+sha256 match+version match+
//    install dry-run no-write) -> ArtifactPass.
// S2 any artifact evidence missing/wrong -> ArtifactPass=false, NO_GO.
// S3 artifact+G1+G2+G6 pass, G0 absent -> READY_FOR_G0, supply=false,
//    enabled=false (unicom stays disabled, never counted as supply).
// S4 any pre gate (G1/G2/G6) UNKNOWN/missing -> NO_GO_DISABLED naming it;
//    UNKNOWN is never treated as pass or zero.
// S5 any G1-G6 FAIL -> NO_GO even when G0 user order is present.
// S6 pre gates pass + G0, G3/G4/G5 not yet pass -> CANARY, supply=false.
// S7 artifact+G1-G6 pass + G0 + backends readback enabled ->
//    FULL_PASS and only then CountsAsSupply=true; judge never enables.
// S8 backends already enabled but gates incomplete -> NO_GO + violation,
//    supply=false.
// S9 status strings normalize case/space; invalid status -> UNKNOWN.

func goodEvidence() Evidence {
	return Evidence{
		ArtifactName:         "bridge-windows-amd64.exe",
		ArtifactSizeBytes:    12345678,
		ExpectedSHA256:       strings.Repeat("a", 64),
		ActualSHA256:         strings.Repeat("A", 64),
		ExpectedVersion:      "bdb10c2",
		ReportedVersion:      "bdb10c2",
		InstallDryRunOK:      true,
		InstallDryRunNoWrite: true,
		G1CapabilityStatus:   "pass",
		G2WrapperStatus:      "pass",
		G3TrueSessionStatus:  "pass",
		G4GitPushStatus:      "pass",
		G5McpTunnelStatus:    "pass",
		G6RollbackStatus:     "pass",
	}
}

func gateByID(t *testing.T, r Report, id string) Gate {
	t.Helper()
	for _, g := range r.Gates {
		if g.ID == id {
			return g
		}
	}
	t.Fatalf("gate %s missing in %+v", id, r.Gates)
	return Gate{}
}

func TestFullPassRequiresG0AndBackendsReadbackForSupply(t *testing.T) {
	r := Evaluate(goodEvidence())
	if len(r.Gates) != 7 || gateByID(t, r, "G0").Name != "user-order" {
		t.Fatalf("gates must be G0=user-order..G6: %+v", r.Gates)
	}
	if !r.ArtifactPass || !r.AllPass {
		t.Fatalf("artifact/all must pass: %+v", r)
	}
	if r.State != StateReadyForG0 || r.EnableAllowed || r.Enabled || r.CountsAsSupply {
		t.Fatalf("without G0 must wait, disabled, not supply: %+v", r)
	}
	if gateByID(t, r, "G0").Status != StatusUnknown {
		t.Fatalf("G0 absent = unknown awaiting order: %+v", gateByID(t, r, "G0"))
	}

	ev := goodEvidence()
	ev.UserAuthorizedEnable = true
	r = Evaluate(ev)
	if r.State != StateFullPass || !r.EnableAllowed || r.Enabled {
		t.Fatalf("G0+all pass: FULL_PASS, allowed, judge never enables: %+v", r)
	}
	if r.CountsAsSupply {
		t.Fatal("supply only after backends readback enabled")
	}
	ev.BackendsEnabled = true
	if r = Evaluate(ev); !r.CountsAsSupply || r.Enabled {
		t.Fatalf("readback enabled + all gates = supply, still not judge-enabled: %+v", r)
	}
}

func TestReadyForG0AndCanaryStages(t *testing.T) {
	ev := goodEvidence()
	ev.G3TrueSessionStatus = "unknown"
	ev.G4GitPushStatus = ""
	ev.G5McpTunnelStatus = "UNKNOWN"
	if r := Evaluate(ev); r.State != StateReadyForG0 || r.AllPass || r.CountsAsSupply {
		t.Fatalf("pre pass, canary gates unknown, no G0 = READY_FOR_G0: %+v", r)
	}
	ev.UserAuthorizedEnable = true
	if r := Evaluate(ev); r.State != StateCanary || r.EnableAllowed || r.CountsAsSupply {
		t.Fatalf("pre pass + G0, canary incomplete = CANARY not supply: %+v", r)
	}
}

func TestNoGoOnUnknownPreGateFailAndArtifact(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Evidence)
		gate   string
		status string
	}{
		{"g1 unknown", func(e *Evidence) { e.G1CapabilityStatus = "" }, "G1", StatusUnknown},
		{"g2 invalid", func(e *Evidence) { e.G2WrapperStatus = "maybe" }, "G2", StatusUnknown},
		{"g6 unknown", func(e *Evidence) { e.G6RollbackStatus = "unknown" }, "G6", StatusUnknown},
		{"g3 fail", func(e *Evidence) { e.G3TrueSessionStatus = "FAIL" }, "G3", StatusFail},
		{"g5 fail", func(e *Evidence) { e.G5McpTunnelStatus = " fail " }, "G5", StatusFail},
	}
	for _, tc := range cases {
		ev := goodEvidence()
		ev.UserAuthorizedEnable = true // G0 alone never overrides a gate
		tc.mutate(&ev)
		r := Evaluate(ev)
		if r.State != StateNoGo || r.EnableAllowed || r.CountsAsSupply {
			t.Fatalf("%s: want NO_GO disabled not supply: %+v", tc.name, r)
		}
		if g := gateByID(t, r, tc.gate); g.Status != tc.status || g.Pass {
			t.Fatalf("%s: gate = %+v want status %s", tc.name, g, tc.status)
		}
	}

	artifactCases := []func(*Evidence){
		func(e *Evidence) { e.ArtifactSizeBytes = 0 },
		func(e *Evidence) { e.ArtifactName = "bridge-windows-amd64" },
		func(e *Evidence) { e.ActualSHA256 = strings.Repeat("b", 64) },
		func(e *Evidence) { e.ExpectedSHA256 = "abc" },
		func(e *Evidence) { e.ReportedVersion = "deadbee" },
		func(e *Evidence) { e.ExpectedVersion = "" },
		func(e *Evidence) { e.InstallDryRunOK = false },
		func(e *Evidence) { e.InstallDryRunNoWrite = false },
	}
	for i, mutate := range artifactCases {
		ev := goodEvidence()
		ev.UserAuthorizedEnable = true
		mutate(&ev)
		if r := Evaluate(ev); r.ArtifactPass || r.State != StateNoGo || r.EnableAllowed {
			t.Fatalf("artifact case %d: want artifact fail + NO_GO: %+v", i, r)
		}
	}
}

func TestEnabledWithoutGatesIsViolation(t *testing.T) {
	ev := goodEvidence()
	ev.BackendsEnabled = true // flipped without G0
	r := Evaluate(ev)
	if r.State != StateNoGo || r.CountsAsSupply || r.Violation == "" {
		t.Fatalf("enabled without G0 = NO_GO + violation + not supply: %+v", r)
	}
}

func TestStatusNormalization(t *testing.T) {
	ev := goodEvidence()
	ev.G1CapabilityStatus = " Pass "
	ev.G2WrapperStatus = "PASS"
	if r := Evaluate(ev); !r.AllPass {
		t.Fatalf("case/space must normalize: %+v", r)
	}
}

func TestDecodeEvidenceStrict(t *testing.T) {
	ev, err := DecodeEvidence(strings.NewReader(
		`{"artifact_name":"bridge-windows-amd64.exe","g1_capability_status":"pass"}`))
	if err != nil || ev.G1CapabilityStatus != "pass" {
		t.Fatalf("decode: %+v err=%v", ev, err)
	}
	if _, err := DecodeEvidence(strings.NewReader(`{"bogus":1}`)); err == nil {
		t.Fatal("unknown field must be rejected")
	}
	if _, err := DecodeEvidence(strings.NewReader(`{} {}`)); err == nil {
		t.Fatal("trailing JSON must be rejected")
	}
}

func TestGateOrderNamesAndEachFail(t *testing.T) {
	r := Evaluate(goodEvidence())
	wantNames := []string{"user-order", "capability-health", "wrapper",
		"true-session", "git-push", "mcp-tunnel", "rollback"}
	for i, g := range r.Gates {
		if g.Name != wantNames[i] || g.Detail == "" {
			t.Fatalf("gate %d = %+v want name %s with detail", i, g, wantNames[i])
		}
		if i > 0 && (g.Status != StatusPass || !g.Pass) {
			t.Fatalf("gate %s should pass: %+v", g.ID, g)
		}
	}
	fails := []struct {
		gate   string
		mutate func(*Evidence)
	}{
		{"G1", func(e *Evidence) { e.G1CapabilityStatus = "fail" }},
		{"G2", func(e *Evidence) { e.G2WrapperStatus = "fail" }},
		{"G4", func(e *Evidence) { e.G4GitPushStatus = "fail" }},
		{"G6", func(e *Evidence) { e.G6RollbackStatus = "fail" }},
	}
	for _, tc := range fails {
		ev := goodEvidence()
		ev.UserAuthorizedEnable = true
		tc.mutate(&ev)
		r := Evaluate(ev)
		if r.State != StateNoGo || r.AllPass || r.EnableAllowed {
			t.Fatalf("%s fail must NO_GO: %+v", tc.gate, r)
		}
		for _, g := range r.Gates {
			if g.ID == tc.gate && (g.Status != StatusFail || g.Pass) {
				t.Fatalf("%s gate = %+v want fail", tc.gate, g)
			}
			if g.ID != tc.gate && g.ID != "G0" && !g.Pass {
				t.Fatalf("%s fail also broke %s", tc.gate, g.ID)
			}
		}
	}
}

func TestArtifactBoundaries(t *testing.T) {
	for _, bad := range []string{"/", ":", "@", "G", "`", "g", "-", " "} {
		ev := goodEvidence()
		ev.ActualSHA256 = strings.Repeat("a", 63) + bad
		ev.ExpectedSHA256 = ev.ActualSHA256
		if r := Evaluate(ev); r.ArtifactPass {
			t.Fatalf("sha with %q must not pass", bad)
		}
	}
	for _, sha := range []string{strings.Repeat("a", 63), strings.Repeat("a", 65), ""} {
		ev := goodEvidence()
		ev.ExpectedSHA256, ev.ActualSHA256 = sha, sha
		if r := Evaluate(ev); r.ArtifactPass {
			t.Fatalf("sha len %d must not pass", len(sha))
		}
	}
	ev := goodEvidence()
	ev.ArtifactSizeBytes = -1
	if r := Evaluate(ev); r.ArtifactPass {
		t.Fatal("negative size must not pass")
	}
	ev = goodEvidence()
	ev.ArtifactName = " bridge-windows-amd64.EXE "
	ev.ExpectedVersion, ev.ReportedVersion = " bdb10c2 ", "bdb10c2"
	if r := Evaluate(ev); !r.ArtifactPass {
		t.Fatalf("trim/case normalization must pass: %+v", r)
	}
	ev = goodEvidence()
	ev.ReportedVersion = " "
	if r := Evaluate(ev); r.ArtifactPass {
		t.Fatal("blank reported version must not pass")
	}
	if _, err := DecodeEvidence(strings.NewReader("")); err == nil {
		t.Fatal("empty evidence must error")
	}
	if _, err := DecodeEvidence(strings.NewReader("{}\n")); err != nil {
		t.Fatalf("trailing newline ok: %v", err)
	}
}
