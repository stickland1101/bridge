package backtest

import "testing"

func TestTypeSemanticsAndTaskClasses(t *testing.T) {
	cases := []struct {
		typ       Type
		taskClass string
		stage     int
		phase     string
		blocks    bool
		merged    bool
		advisory  bool
		feedsGate bool
	}{
		{TypeCheck, TaskClassCheck, 1, "pre-merge", false, false, true, true},
		{TypeGate, TaskClassGate, 2, "merge-gate", true, false, false, false},
		{TypePost, TaskClassPost, 3, "post-merge", false, true, false, false},
	}
	seenClasses := map[string]bool{}
	for _, tc := range cases {
		sem, err := tc.typ.Semantics()
		if err != nil {
			t.Fatalf("Semantics(%s): %v", tc.typ, err)
		}
		if sem.Type != tc.typ || sem.TaskClass != tc.taskClass || sem.Stage != tc.stage || sem.Phase != tc.phase ||
			sem.BlocksMerge != tc.blocks || sem.RequiresMergedTree != tc.merged ||
			sem.Advisory != tc.advisory || sem.FeedsGate != tc.feedsGate {
			t.Fatalf("Semantics(%s) = %+v", tc.typ, sem)
		}
		if got := tc.typ.TaskClass(); got != tc.taskClass {
			t.Fatalf("TaskClass(%s) = %q, want %q", tc.typ, got, tc.taskClass)
		}
		if seenClasses[tc.taskClass] {
			t.Fatalf("duplicate task class %q", tc.taskClass)
		}
		seenClasses[tc.taskClass] = true
		got, ok := TaskClassType(tc.taskClass)
		if !ok || got != tc.typ {
			t.Fatalf("TaskClassType(%q) = %q, %v", tc.taskClass, got, ok)
		}
		if got, err := ParseType("  " + string(tc.typ) + "  "); err != nil || got != tc.typ {
			t.Fatalf("ParseType(%q) = %q, %v", tc.typ, got, err)
		}
	}
	if got, err := ParseType("CHECK"); err != nil || got != TypeCheck {
		t.Fatalf("ParseType uppercase = %q, %v", got, err)
	}
	for _, bad := range []Type{"", "merge", "Check", "post "} {
		if bad.Valid() {
			t.Fatalf("Type(%q).Valid() = true", bad)
		}
		if _, err := bad.Semantics(); err == nil {
			t.Fatalf("Semantics(%q) succeeded", bad)
		}
		if bad.TaskClass() != "" || bad.Stage() != 0 {
			t.Fatalf("invalid type %q has class/stage", bad)
		}
	}
	if _, err := ParseType("unknown"); err == nil {
		t.Fatal("ParseType(unknown) succeeded")
	}
	if _, ok := TaskClassType("backtest.unknown"); ok {
		t.Fatal("TaskClassType(unknown) succeeded")
	}
}
