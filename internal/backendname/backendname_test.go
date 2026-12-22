package backendname

import (
	"reflect"
	"testing"
)

func TestCanonicalAndEqual(t *testing.T) {
	cases := map[string]string{
		" agent ":      Unicom,
		"AGENT":        Unicom,
		"unicom-win":   Unicom,
		" Unicom-Win ": Unicom,
		"unicom":       Unicom,
		"colab-a":      "colab-a",
		"":             "",
	}
	for in, want := range cases {
		if got := Canonical(in); got != want {
			t.Fatalf("Canonical(%q) = %q, want %q", in, got, want)
		}
	}
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"agent", "unicom-win", true},
		{"unicom", "agent", true},
		{"UNICOM-WIN", "unicom", true},
		{"agent", "colab", false},
		{"", "", true},
	} {
		if got := Equal(tc.a, tc.b); got != tc.want {
			t.Fatalf("Equal(%q,%q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCanonicalListAndConflicts(t *testing.T) {
	got := CanonicalList([]string{"agent", "unicom-win", "colab", "unicom", "colab", ""})
	want := []string{Unicom, "colab"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CanonicalList = %v, want %v", got, want)
	}
	cs := Conflicts([]string{"agent", "unicom-win", "unicom", "colab", "colab-a"})
	if len(cs) != 1 {
		t.Fatalf("Conflicts = %+v, want exactly one canonical conflict", cs)
	}
	if cs[0].Canonical != Unicom {
		t.Fatalf("conflict canonical = %q, want %q", cs[0].Canonical, Unicom)
	}
	for _, n := range []string{"unicom", "agent", "unicom-win"} {
		found := false
		for _, got := range cs[0].Names {
			if got == n {
				found = true
			}
		}
		if !found {
			t.Fatalf("conflict names %v missing %q", cs[0].Names, n)
		}
	}
	if got := Conflicts([]string{"colab-a", "colab-b"}); len(got) != 0 {
		t.Fatalf("distinct backends must not conflict: %+v", got)
	}
}

func TestAliasesCarryExitDate(t *testing.T) {
	as := Aliases()
	if len(as) == 0 {
		t.Fatal("no aliases registered")
	}
	for _, a := range as {
		if a.Owner == "" || a.Exit == "" || a.Evidence == "" {
			t.Fatalf("alias %q lacks owner/exit/evidence: %+v", a.Name, a)
		}
		if !Equal(a.Name, a.Canonical) {
			t.Fatalf("alias %q does not map to %q", a.Name, a.Canonical)
		}
	}
}
