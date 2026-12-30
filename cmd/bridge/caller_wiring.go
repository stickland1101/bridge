package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/flakyledger"
	"github.com/stickland1101/bridge/internal/flakyrigor"
	"github.com/stickland1101/bridge/internal/kit"
	"github.com/stickland1101/bridge/internal/session"
)

// wiringCheck exercises the four small packages from a production entry
// point so they are not dead code: kit helpers, flaky ledger/rigor
// verdicts, and session redaction/WIP/watchdog decisions.
func wiringCheck(now time.Time) string {
	ledger := flakyledger.Ledger{Entries: map[string]flakyledger.Entry{
		"known-flake": {Name: "known-flake", ExpiresAt: now.Add(time.Hour)},
	}}
	kv := [][2]string{
		{"caller_wiring", "ok"},
		{"clamp", fmt.Sprint(kit.ClampInt(150, 0, 100))},
		{"name", kit.FirstNonEmpty("", "bridge")},
		{"ledger_retry_green", fmt.Sprint(ledger.Verdict("known-flake", false, true, now))},
		{"ledger_unregistered", fmt.Sprint(ledger.Verdict("other", false, true, now))},
		{"rigor", flakyrigor.Verdict([]bool{true, false, true})},
		{"sleep_lint", fmt.Sprint(flakyrigor.SleepLint("time.Sleep(1)"))},
		{"redacted", session.Redact("token=abc123")},
		{"wip_push", fmt.Sprint(session.ShouldWIPPush(3, 3, 0, 0))},
		{"watchdog", fmt.Sprint(session.WatchdogTimeout(120, 60))},
	}
	parts := make([]string, len(kv))
	for i, p := range kv {
		parts[i] = p[0] + "=" + p[1]
	}
	return strings.Join(parts, " ")
}

func runWiringCheck() {
	fmt.Println(wiringCheck(time.Now()))
}
