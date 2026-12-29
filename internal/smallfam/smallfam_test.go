package smallfam

import "testing"

func TestFamily(t *testing.T) {
	cases := map[string]string{
		"branchcleanup": "branch", "branchpolicy": "branch",
		"executor": "exec", "execstate": "exec",
		"sessiongit": "session", "relayzstd": "relay",
		"verdict": "other", "": "other",
	}
	for in, want := range cases {
		if got := Family(in); got != want {
			t.Errorf("Family(%q)=%q want %q", in, got, want)
		}
	}
	if len(Families()) != 4 {
		t.Fatal("Families len")
	}
}
