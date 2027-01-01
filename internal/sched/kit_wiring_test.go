package sched

import (
	"reflect"
	"testing"
)

func TestMergeSameMachineAliasesExact(t *testing.T) {
	keep := Candidate{Name: "a", Aliases: []string{"b"}}
	dup := Candidate{Name: "b", Aliases: []string{"c", "a", "c"}}
	got := mergeSameMachine(keep, dup)
	// dup.Name already an alias: not appended again; new alias c once;
	// keep.Name itself never added as alias.
	if !reflect.DeepEqual(got.Aliases, []string{"b", "c"}) {
		t.Fatalf("aliases=%v want [b c]", got.Aliases)
	}
	got = mergeSameMachine(Candidate{Name: "a"}, Candidate{Name: "b", Aliases: []string{"d"}})
	if !reflect.DeepEqual(got.Aliases, []string{"b", "d"}) {
		t.Fatalf("aliases=%v want [b d]", got.Aliases)
	}
}
