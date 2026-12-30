package deploymanifest

import "testing"

const (
	g7Img  = "ghcr.io/stickland1101/bridge@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	g7Prev = "ghcr.io/stickland1101/bridge@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func g7Spec() DeclarativeSpec {
	return DeclarativeSpec{Method: "compose", ComposeFile: "deploy/docker/compose.control.yml", Image: g7Img, PreviousImage: g7Prev}
}

func TestDeclarativeSpecValidate(t *testing.T) {
	if err := ValidateDeclarativeSpec(g7Spec()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []DeclarativeSpec{
		{Method: "inspect-clone-docker-run", ComposeFile: "x.yml", Image: g7Img, PreviousImage: g7Prev},
		{Method: "compose", ComposeFile: "x.yml", Image: "ghcr.io/stickland1101/bridge:latest", PreviousImage: g7Prev},
		{Method: "compose", ComposeFile: "x.yml", Image: g7Img},
		{Method: "compose", Image: g7Img, PreviousImage: g7Prev},
		{Method: "compose", ComposeFile: "x.yml", Image: g7Img, PreviousImage: g7Img},
	} {
		if err := ValidateDeclarativeSpec(bad); err == nil {
			t.Fatalf("want error for %+v", bad)
		}
	}
}

func TestRollbackPlanIsSpecDigestReapply(t *testing.T) {
	p, err := RollbackPlan(g7Spec())
	if err != nil {
		t.Fatal(err)
	}
	if p.Method != "compose" || p.Image != g7Prev || p.ComposeFile != "deploy/docker/compose.control.yml" {
		t.Fatalf("plan=%+v", p)
	}
}

func TestGate7EvidenceOnlyOnObservedMatch(t *testing.T) {
	ev := Gate7Evidence(g7Spec(), g7Img, g7Prev)
	if !ev.ComposePinUsed || ev.DeployMethod != "compose" || !ev.ImageDigestPinned || ev.RollbackDrillRow == "" {
		t.Fatalf("evidence=%+v", ev)
	}
	// Observed mismatch / rollback not observed: no fake green.
	ev = Gate7Evidence(g7Spec(), g7Prev, "")
	if ev.ComposePinUsed || ev.ImageDigestPinned || ev.RollbackDrillRow != "" {
		t.Fatalf("mismatch evidence=%+v", ev)
	}
}

func TestRollbackTargetMustBeSameRepository(t *testing.T) {
	s := g7Spec()
	s.PreviousImage = "ghcr.io/stickland1101/other@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := ValidateDeclarativeSpec(s); err == nil {
		t.Fatalf("want error for cross-repository previous_image %+v", s)
	}
	if _, err := RollbackPlan(s); err == nil {
		t.Fatal("want RollbackPlan error for cross-repository previous_image")
	}
	ev := Gate7Evidence(s, g7Img, s.PreviousImage)
	if ev.ComposePinUsed || ev.ImageDigestPinned || ev.RollbackDrillRow != "" {
		t.Fatalf("cross-repository evidence must not be green: %+v", ev)
	}
}
