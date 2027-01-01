package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/accesskey"
)

// accesskeyProbeReport is the production caller for internal/accesskey
// (reuse-5-accesskey): generation -> validate -> masked link -> limit
// (active+waiting) -> drain -> release, emitting true-row literals.
// The raw key is never printed; only its masked link form leaves here.
func accesskeyProbeReport() (string, error) {
	pool := accesskey.NewKeyPool(2, "sk-probe-", 0, false)
	key, ok := pool.Acquire(0)
	if !ok {
		return "", fmt.Errorf("accesskey probe: acquire failed")
	}
	masked := accesskey.MaskLink("https://example.invalid/v1?key=" + key)
	if strings.Contains(masked, key) {
		return "", fmt.Errorf("accesskey probe: masked_link leaked key")
	}
	pool.Drain()
	_, issuedAfterDrain := pool.Acquire(0)
	fields := []struct {
		name string
		ok   bool
	}{
		{"validate", pool.Validate(key)},
		{"keypool_drain", !issuedAfterDrain},
		{"limit_rejected", !accesskey.CheckLimit(1, 1, 2)},
		{"limit_allowed_below", accesskey.CheckLimit(0, 1, 2)},
		{"released", pool.Release(key)},
	}
	parts := []string{"accesskey", "ok=true", "masked_link=" + masked}
	for _, f := range fields {
		if !f.ok {
			return "", fmt.Errorf("accesskey probe: %s=false", f.name)
		}
		parts = append(parts, fmt.Sprintf("%s=%v", f.name, f.ok))
	}
	return strings.Join(parts, " "), nil
}

func cmdAccesskeyProbe(args []string) {
	line, err := accesskeyProbeReport()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(line)
}
