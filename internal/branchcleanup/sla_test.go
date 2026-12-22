package branchcleanup

import (
	"strings"
	"testing"
	"time"
)

const (
	testHour = time.Hour
	testDay  = 24 * time.Hour
)

func testNow() time.Time { return time.Unix(1_800_000_000, 0).UTC() }

func TestDefaultSLAPolicyCoversClosedSet(t *testing.T) {
	p := DefaultSLAPolicy()
	if err := p.Validate(); err != nil {
		t.Fatalf("DefaultSLAPolicy must validate: %v", err)
	}
	classes := NameClasses()
	if len(p) != len(classes) {
		t.Fatalf("policy has %d rules, closed set has %d classes: %v", len(p), len(classes), p)
	}
	for _, c := range classes {
		if _, ok := p[c]; !ok {
			t.Fatalf("policy misses closed-set class %q", c)
		}
	}
	// Pinned windows: changing one is a policy change and must update the
	// registry/documentation, not silently drift.
	want := map[NameClass]SLARule{
		NameClassIntegration: {Exempt: true},
		NameClassProtected:   {Exempt: true},
		NameClassCheckpoint:  {WarnAfter: 24 * testHour, MaxAge: 72 * testHour},
		NameClassFix:         {WarnAfter: 7 * testDay, MaxAge: 14 * testDay},
		NameClassFeat:        {WarnAfter: 7 * testDay, MaxAge: 14 * testDay},
		NameClassInvestigate: {WarnAfter: 72 * testHour, MaxAge: 7 * testDay},
		NameClassCrawl:       {WarnAfter: 7 * testDay, MaxAge: 14 * testDay},
		NameClassUnknown:     {WarnAfter: 7 * testDay, MaxAge: 14 * testDay},
	}
	for c, w := range want {
		if got := p[c]; got != w {
			t.Fatalf("policy[%s]=%+v want %+v", c, got, w)
		}
	}
}

func TestDefaultSLAPolicyReturnsIndependentCopy(t *testing.T) {
	a := DefaultSLAPolicy()
	a[NameClassFix] = SLARule{Exempt: true}
	if b := DefaultSLAPolicy(); b[NameClassFix].Exempt {
		t.Fatal("mutating one policy copy changed a later DefaultSLAPolicy()")
	}
}

func TestSLAPolicyValidateRejectsOpenOrMalformedSet(t *testing.T) {
	cases := map[string]SLAPolicy{
		"missing class": func() SLAPolicy {
			p := DefaultSLAPolicy()
			delete(p, NameClassFix)
			return p
		}(),
		"extra class": func() SLAPolicy {
			p := DefaultSLAPolicy()
			p["bogus"] = SLARule{WarnAfter: testHour, MaxAge: 2 * testHour}
			return p
		}(),
		"max before warn": func() SLAPolicy {
			p := DefaultSLAPolicy()
			p[NameClassFix] = SLARule{WarnAfter: 2 * testHour, MaxAge: testHour}
			return p
		}(),
		"zero max": func() SLAPolicy {
			p := DefaultSLAPolicy()
			p[NameClassFix] = SLARule{WarnAfter: testHour}
			return p
		}(),
		"negative warn": func() SLAPolicy {
			p := DefaultSLAPolicy()
			p[NameClassFix] = SLARule{WarnAfter: -testHour, MaxAge: testHour}
			return p
		}(),
	}
	for name, p := range cases {
		if err := p.Validate(); err == nil {
			t.Fatalf("%s: Validate() must fail closed", name)
		}
	}
}

func TestDetermineSLABoundaries(t *testing.T) {
	now := testNow()
	p := DefaultSLAPolicy()
	at := func(age time.Duration) SLAInput {
		return SLAInput{Branch: "fix/topic", LastCommit: now.Add(-age)}
	}
	cases := []struct {
		age  time.Duration
		want SLAState
	}{
		{0, SLAOK},
		{7*testDay - time.Second, SLAOK},
		{7 * testDay, SLAWarn}, // warn starts exactly at the boundary
		{14*testDay - time.Second, SLAWarn},
		{14 * testDay, SLABreach}, // breach starts exactly at max
		{400 * testDay, SLABreach},
	}
	for _, tc := range cases {
		got, err := DetermineSLA(at(tc.age), now, p)
		if err != nil {
			t.Fatalf("age=%s: %v", tc.age, err)
		}
		if got.Status != tc.want {
			t.Fatalf("age=%s status=%s want %s (%+v)", tc.age, got.Status, tc.want, got)
		}
		if !got.HasAge || got.AgeSeconds != int64(tc.age/time.Second) {
			t.Fatalf("age=%s age evidence wrong: %+v", tc.age, got)
		}
		if got.WarnAfterSeconds != int64(7*testDay/time.Second) || got.MaxAgeSeconds != int64(14*testDay/time.Second) {
			t.Fatalf("age=%s policy window not reported: %+v", tc.age, got)
		}
	}
	// Class-specific windows are applied, not one global window.
	ckpt, err := DetermineSLA(SLAInput{Branch: "wip/lane", LastCommit: now.Add(-48 * testHour)}, now, p)
	if err != nil {
		t.Fatal(err)
	}
	if ckpt.Status != SLAWarn {
		t.Fatalf("checkpoint 48h=%s want warn", ckpt.Status)
	}
	inv, err := DetermineSLA(SLAInput{Branch: "investigate/x", LastCommit: now.Add(-8 * testDay)}, now, p)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != SLABreach {
		t.Fatalf("investigate 8d=%s want breach", inv.Status)
	}
}

func TestDetermineSLAExemptClasses(t *testing.T) {
	now := testNow()
	p := DefaultSLAPolicy()
	for _, name := range []string{"main", "beta", "backup/20261216", "live/prod"} {
		got, err := DetermineSLA(SLAInput{Branch: name, LastCommit: now.Add(-999 * testDay)}, now, p)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != SLAExempt {
			t.Fatalf("%s status=%s want exempt", name, got.Status)
		}
		// Age is still reported as evidence when known.
		if !got.HasAge || got.AgeSeconds == 0 {
			t.Fatalf("%s exempt must still report known age: %+v", name, got)
		}
	}
}

func TestDetermineSLAUnknownIsNeverPass(t *testing.T) {
	now := testNow()
	p := DefaultSLAPolicy()
	for name, in := range map[string]SLAInput{
		"missing timestamp": {Branch: "fix/topic"},
		"future timestamp":  {Branch: "fix/topic", LastCommit: now.Add(testHour)},
	} {
		got, err := DetermineSLA(in, now, p)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != SLAUnknown {
			t.Fatalf("%s status=%s want unknown (UNKNOWN is not PASS): %+v", name, got.Status, got)
		}
		if got.Reason == "" {
			t.Fatalf("%s must explain why it is unknown: %+v", name, got)
		}
		if got.HasAge {
			t.Fatalf("%s must not invent an age: %+v", name, got)
		}
	}
}

func TestDetermineSLANamingViolationStillDetermined(t *testing.T) {
	now := testNow()
	got, err := DetermineSLA(SLAInput{Branch: "release/v1", LastCommit: now.Add(-20 * testDay)}, now, DefaultSLAPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if got.Class != NameClassUnknown || got.NamingOK {
		t.Fatalf("release/v1 must be a naming violation: %+v", got)
	}
	if got.Status != SLABreach {
		t.Fatalf("naming violation with old age must still breach SLA, got %s", got.Status)
	}
}

func TestDetermineSLARejectsInvalidBranchAndPolicy(t *testing.T) {
	now := testNow()
	if _, err := DetermineSLA(SLAInput{Branch: "bad..name"}, now, DefaultSLAPolicy()); err == nil {
		t.Fatal("invalid branch must error")
	}
	bad := DefaultSLAPolicy()
	delete(bad, NameClassFix)
	if _, err := DetermineSLA(SLAInput{Branch: "fix/x"}, now, bad); err == nil {
		t.Fatal("invalid policy must error")
	}
}

func TestDetermineAllPreservesOrderAndSummarizes(t *testing.T) {
	now := testNow()
	inputs := []SLAInput{
		{Branch: "beta"},
		{Branch: "fix/old", LastCommit: now.Add(-20 * testDay)},
		{Branch: "fix/new", LastCommit: now.Add(-testHour)},
		{Branch: "wip/lane", LastCommit: now.Add(-25 * testHour)},
		{Branch: "release/x", LastCommit: now.Add(-8 * testDay)},
	}
	dets, err := DetermineAll(inputs, now, DefaultSLAPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if len(dets) != len(inputs) {
		t.Fatalf("got %d determinations want %d", len(dets), len(inputs))
	}
	for i, in := range inputs {
		if dets[i].Branch != in.Branch {
			t.Fatalf("order changed at %d: got %q want %q", i, dets[i].Branch, in.Branch)
		}
	}
	sum := SummarizeSLA(dets)
	if sum.Total != 5 || sum.Exempt != 1 || sum.OK != 1 || sum.Warn != 2 || sum.Breach != 1 || sum.Unknown != 0 || sum.NamingViolations != 1 {
		t.Fatalf("summary=%+v", sum)
	}
}

func TestSLAPolicyEntriesDeterministic(t *testing.T) {
	entries := DefaultSLAPolicy().Entries()
	if len(entries) != len(NameClasses()) {
		t.Fatalf("entries=%d classes=%d", len(entries), len(NameClasses()))
	}
	for i, c := range NameClasses() {
		if entries[i].Class != c {
			t.Fatalf("entries[%d]=%s want %s (closed-set order)", i, entries[i].Class, c)
		}
	}
	if entries[0].WarnAfterSeconds != 0 || !entries[0].Exempt {
		t.Fatalf("integration entry=%+v", entries[0])
	}
	if entries[3].WarnAfterSeconds != int64(7*testDay/time.Second) || entries[3].Exempt {
		t.Fatalf("fix entry=%+v", entries[3])
	}
}

func TestSLAReasonDoesNotLeakCredentials(t *testing.T) {
	// Reasons are built from static text and git exit codes only; a token in a
	// branch name is already invalid, but the unknown reason must stay static.
	det, err := DetermineSLA(SLAInput{Branch: "fix/x", LastCommit: testNow().Add(-time.Hour)}, testNow(), DefaultSLAPolicy())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{det.Reason, det.Action} {
		if strings.Contains(s, "://") || strings.Contains(s, "@") {
			t.Fatalf("determination text looks like it may carry credentials: %q", s)
		}
	}
}
