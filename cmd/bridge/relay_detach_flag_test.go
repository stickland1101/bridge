package main

import "testing"

func TestNormalizeRelayDetachDrainFlag(t *testing.T) {
	got := normalizeBoolFlags([]string{"-relay-detach-drain", "false", "-listen", "127.0.0.1:0"})
	want := []string{"-relay-detach-drain=false", "-listen", "127.0.0.1:0"}
	if len(got) != len(want) {
		t.Fatalf("normalizeBoolFlags = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("arg[%d]=%q want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}
