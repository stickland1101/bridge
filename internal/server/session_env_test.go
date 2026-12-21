package server

import (
	"strings"
	"testing"
)

func TestSanitizeSessionEnv(t *testing.T) {
	env := sanitizeSessionEnv(map[string]string{
		"GOOD":      "value",
		"BAD-NAME":  "x",
		"WITH=V":    "x",
		"":          "x",
		"BAD_VALUE": "a\x00b",
	})
	if len(env) != 1 || env["GOOD"] != "value" {
		t.Fatalf("sanitized env = %+v", env)
	}
	big := sanitizeSessionEnv(map[string]string{"BIG": strings.Repeat("x", 40<<10)})
	if len(big) != 0 {
		t.Fatalf("oversized env should be dropped: %d", len(big))
	}
}

func TestMergeSessionEnvReservedTmpWins(t *testing.T) {
	base := map[string]string{"TMPDIR": "/sess/tmp", "TMP": "/sess/tmp", "TEMP": "/sess/tmp"}
	got := mergeSessionEnv(base, map[string]string{
		"TMPDIR": "/caller/tmp", "FOO": "bar", "BAD-NAME": "x",
	})
	if got["TMPDIR"] != "/sess/tmp" || got["FOO"] != "bar" || got["BAD-NAME"] != "" {
		t.Fatalf("merge precedence = %+v", got)
	}
	got2 := mergeSessionEnv(nil, map[string]string{"FOO": "bar"})
	if got2["FOO"] != "bar" {
		t.Fatalf("nil base merge = %+v", got2)
	}
}
