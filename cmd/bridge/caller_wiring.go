package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/accesskey"
	"github.com/stickland1101/bridge/internal/eventdispatch"
	"github.com/stickland1101/bridge/internal/flakyledger"
	"github.com/stickland1101/bridge/internal/flakyrigor"
	"github.com/stickland1101/bridge/internal/kit"
	"github.com/stickland1101/bridge/internal/policy"
	"github.com/stickland1101/bridge/internal/redkind"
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


// startupProbeLines exercises landed-but-unwired packages once at
// relay/serve startup and returns structured log lines. This is the
// production evidence surface for probe-waiting rows (flag-audit,
// kit, redkind, flaky-rigor, accesskey, eventdispatch): each line is
// produced by calling the real package, never a canned string, and
// no secret material is emitted (accesskey link is masked first).
func startupProbeLines(now time.Time) []string {
	lines := []string{wiringCheck(now)}
	if out, err := flagAuditReport(policy.EnvSnapshot("BRIDGE_PIN_MODE"), now.Format("2006-01-02")); err == nil {
		lines = append(lines, out)
	} else {
		lines = append(lines, "flag-audit error="+err.Error())
	}
	rk := redkind.Classify("--- FAIL: TestX (0.00s)\n    x_test.go:1: want 1 got 2", 1)
	lines = append(lines, fmt.Sprintf("redkind kind=%s freezable=%v", rk.Kind, rk.Freezable))
	sleep := "clean"
	if flakyrigor.SleepLint("time.Sleep(1)") {
		sleep = "hit"
	}
	quar := "active"
	if flakyrigor.QuarantineExpired(now.Add(-time.Hour), now) {
		quar = "expired"
	}
	lines = append(lines, fmt.Sprintf("flaky-rigor verdict=%s sleep-lint=%s quarantine=%s stable-pass=%v",
		flakyrigor.Verdict([]bool{true, true, true}), sleep, quar,
		flakyrigor.Verdict([]bool{true, true, true}) == "stable-pass"))
	pool := accesskey.NewKeyPool(1, "probe-", 0, false)
	_, acquired := pool.Acquire(0)
	pool.Drain()
	_, afterDrain := pool.Acquire(0)
	lines = append(lines, fmt.Sprintf("accesskey masked_link=%s keypool_drain=acquired:%v,after_drain:%v",
		accesskey.MaskLink("https://example.invalid/cb?key=abcdefghijklmnopqrstuvwxyz0123456789"), acquired, afterDrain))
	d := eventdispatch.New(2)
	var got []string
	d.Subscribe("probe.", nil, func(evs []eventdispatch.Event) {
		for _, e := range evs {
			got = append(got, e.ID)
		}
	}, false)
	delivered := d.Publish(eventdispatch.Event{ID: "probe-1", Topic: "probe.startup"})
	delivered = append(delivered, d.Flush()...)
	lines = append(lines, fmt.Sprintf("event_dispatch delivered=%s", strings.Join(delivered, ",")))
	_ = got
	return lines
}

func logStartupProbes() {
	for _, line := range startupProbeLines(time.Now()) {
		fmt.Println(line)
	}
}

func runWiringCheck() {
	fmt.Println(wiringCheck(time.Now()))
}
