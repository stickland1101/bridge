package sched

import (
	"reflect"
	"testing"
)

// S4 wiring: mergeSameMachine alias dedup via kit.ContainsString —
// negation mutants (!ContainsString flipped) must fail here.
func TestMergeSameMachineAliasDedupMutation(t *testing.T) {
	keep := Candidate{Name: "host-a", Aliases: []string{"alias-1"}}
	dup := Candidate{Name: "host-b", Aliases: []string{"alias-1", "alias-2", "host-a", "alias-2"}}
	got := mergeSameMachine(keep, dup)
	// dup.Name appended once; existing alias-1 not duplicated; alias-2
	// appended once despite appearing twice; keep.Name never an alias.
	want := []string{"alias-1", "host-b", "alias-2"}
	if !reflect.DeepEqual(got.Aliases, want) {
		t.Fatalf("aliases=%v want %v", got.Aliases, want)
	}
	if got.Name != "host-a" {
		t.Fatalf("keep name=%q", got.Name)
	}
	// Same name: dup.Name must not be added as its own alias.
	got2 := mergeSameMachine(
		Candidate{Name: "same", Aliases: []string{"x"}},
		Candidate{Name: "same", Aliases: []string{"x", "y", "same"}},
	)
	if !reflect.DeepEqual(got2.Aliases, []string{"x", "y"}) {
		t.Fatalf("same-name aliases=%v want [x y]", got2.Aliases)
	}
	// No aliases anywhere: only dup.Name is recorded.
	got3 := mergeSameMachine(Candidate{Name: "a"}, Candidate{Name: "b"})
	if !reflect.DeepEqual(got3.Aliases, []string{"b"}) {
		t.Fatalf("bare aliases=%v want [b]", got3.Aliases)
	}
}
