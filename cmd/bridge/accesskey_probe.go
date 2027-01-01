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
	validate := pool.Validate(key)
	masked := accesskey.MaskLink("https://example.invalid/v1?key=" + key)
	if strings.Contains(masked, key) {
		return "", fmt.Errorf("accesskey probe: masked_link leaked key")
	}
	limitRejected := !accesskey.CheckLimit(1, 1, 2) && accesskey.CheckLimit(0, 1, 2)
	pool.Drain()
	_, issuedAfterDrain := pool.Acquire(0)
	released := pool.Release(key)
	if !validate || issuedAfterDrain || !released || !limitRejected {
		return "", fmt.Errorf("accesskey probe: validate=%v drain_issued=%v released=%v limit_rejected=%v",
			validate, issuedAfterDrain, released, limitRejected)
	}
	return fmt.Sprintf("accesskey ok=true validate=%v masked_link=%s keypool_drain=%v limit_rejected=%v released=%v",
		validate, masked, !issuedAfterDrain, limitRejected, released), nil
}

func cmdAccesskeyProbe(args []string) {
	line, err := accesskeyProbeReport()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(line)
}
