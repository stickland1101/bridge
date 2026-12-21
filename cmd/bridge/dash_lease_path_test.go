package main

import "testing"

func TestModelScopeCNLeasePath(t *testing.T) {
	cases := []struct {
		name, explicit, legacy, want string
	}{
		{"explicit wins", "/x/cn.json", "/x/legacy.json", "/x/cn.json"},
		{"legacy fills default", "", "/x/legacy.json", "/x/legacy.json"},
		{"both empty stays empty", "", "", ""},
		{"blank explicit is not a path", "  ", "/x/legacy.json", "/x/legacy.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelScopeCNLeasePath(tc.explicit, tc.legacy); got != tc.want {
				t.Fatalf("modelScopeCNLeasePath(%q, %q)=%q want %q", tc.explicit, tc.legacy, got, tc.want)
			}
		})
	}
}
