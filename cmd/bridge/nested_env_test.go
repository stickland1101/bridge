package main

import "testing"

func TestNestedEnvFromAllowlist(t *testing.T) {
	env := map[string]string{
		nestedEnvVar: "FOO, BAD-NAME, BAR,EMPTY",
		"FOO":        "v1",
		"BAR":        "v2",
		"EMPTY":      "",
		"OTHER":      "no",
	}
	out := nestedEnvFrom(func(k string) string { return env[k] })
	if len(out) != 2 || out["FOO"] != "v1" || out["BAR"] != "v2" {
		t.Fatalf("nested env allowlist = %+v", out)
	}
	if out := nestedEnvFrom(func(string) string { return "" }); out != nil {
		t.Fatalf("empty allowlist should yield nil: %+v", out)
	}
}
