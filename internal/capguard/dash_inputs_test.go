package capguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/sched"
)

// dashNumberInputs classifies every type="number" input in
// internal/dash/page.html (embedded; page.go pre-embed). List-based fail-closed: a new number input
// with no entry here is red, so a renamed/new capacity field cannot
// escape by keyword. "cap" entries must ship default 0 (unlimited),
// allow 0 (min absent or <= 0), carry no finite max, and use a 0 JS
// fallback. "noncap" entries carry the reason they are not an
// admission ceiling (timeout/byte/threshold/display classes, per
// capguard.go scope).
var dashNumberInputs = map[string]string{
	// Admission ceilings / truncation caps: default must be 0.
	"devConc":            "cap", // enroll max_concurrent
	"scLocalMaxCLI":      "cap", // local.max_local_cli
	"scLocalMaxAdapters": "cap", // local.max_local_adapters (deprecated, still written)
	"scLeasedReserveSlots": "cap", // colab.reserve_slots
	"scAffMaxEntries":    "cap", // affinity.max_entries truncation
	"scReapMaxKills":     "cap", // reap.max_kills truncation
	// Load gates: backend semantics are >0 only (0 = unlimited) in
	// router preflight and sched remote/leased admission, so the UI
	// must be able to express and save 0.
	"rtMaxLoad":       "cap", // backends.json max_load_per_cpu (preflight)
	"scRemoteMaxLoad": "cap", // sched remote.max_load_per_cpu
	"scLeasedMaxLoad": "cap", // sched colab.max_load_per_cpu

	// Non-capacity: timeouts/durations.
	"devTTL":                    "noncap: enroll code TTL minutes",
	"rtAffinityWait":            "noncap: affinity wait seconds",
	"scRemoteQueueWait":         "noncap: queue wait seconds",
	"scLeasedDrain":             "noncap: drain-before seconds",
	"scLeasedMinRemaining":      "noncap: min remaining lease seconds",
	"scLeasedCoolS":             "noncap: failure cooldown seconds",
	"scLeasedRotationLead":      "noncap: rotation lead seconds",
	"scAffTTL":                  "noncap: affinity TTL hours",
	"scAffWait":                 "noncap: affinity wait seconds",
	"scReapMinAge":              "noncap: reap min age seconds (anti-miskill floor)",
	"scReapGrace":               "noncap: reap grace seconds",
	"scReapZombieAge":           "noncap: zombie min age seconds",
	"scReapQueuedTimeout":       "noncap: queued timeout seconds (anti-miskill floor)",
	"scReapRemoteQueuedTimeout": "noncap: remote queued timeout seconds (anti-miskill floor)",
	// Non-capacity: byte/MB budgets and percentages.
	"scRemoteMemReserve":  "noncap: MB reserve budget",
	"scLocalMemReserve":   "noncap: MB reserve budget",
	"scLocalSafetyMB":     "noncap: MB safety budget",
	"scLocalResumeCost":   "noncap: MB cost estimate",
	"scLocalResumeSafety": "noncap: MB safety budget",
	"scLeasedMaxMem":      "noncap: memory-used percent gate",
	"scLocalPressure":     "noncap: memory pressure ratio",
	"scRemoteSafety":      "noncap: admission safety factor",
	// Non-capacity: thresholds / retention counts.
	"scLeasedFailThreshold": "noncap: failure count threshold (circuit breaker)",
	"scReapKeepNewest":      "noncap: retention count",
}

var (
	dashInputTagRe = regexp.MustCompile(`<input[^>]*>`)
	dashAttrRe     = func(name string) *regexp.Regexp {
		return regexp.MustCompile(`(?i)\b` + name + `\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	}
)

func dashAttr(tag, name string) (string, bool) {
	m := dashAttrRe(name).FindStringSubmatch(tag)
	if m == nil {
		return "", false
	}
	for _, g := range m[1:] {
		if g != "" {
			return g, true
		}
	}
	return "", true
}

// TestDashNumberInputsClassifiedZero is the UI injection-point guard
// beyond devConc: every number input is classified, and every cap
// input ships unlimited (0) with 0 reachable and savable.
func TestDashNumberInputsClassifiedZero(t *testing.T) {
	src := readDashPage(t)

	seen := map[string]bool{}
	for _, tag := range dashInputTagRe.FindAllString(src, -1) {
		typ, ok := dashAttr(tag, "type")
		if !ok || !strings.EqualFold(typ, "number") {
			continue
		}
		id, ok := dashAttr(tag, "id")
		if !ok || id == "" {
			t.Errorf("internal/dash/page.go: number input without id is unclassifiable: %s", tag)
			continue
		}
		class, ok := dashNumberInputs[id]
		if !ok {
			t.Errorf("internal/dash/page.go: number input %s unclassified in capguard dashNumberInputs; classify cap (default 0) or noncap with reason", id)
			continue
		}
		seen[id] = true
		if class != "cap" {
			continue
		}
		if v, ok := dashAttr(tag, "value"); ok {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f != 0 {
				t.Errorf("internal/dash/page.go: cap input %s value=%q, want 0 or absent (0 = unlimited)", id, v)
			}
		}
		if v, ok := dashAttr(tag, "min"); ok {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f > 0 {
				t.Errorf("internal/dash/page.go: cap input %s min=%q makes 0 unreachable, want min<=0 or absent", id, v)
			}
		}
		if v, ok := dashAttr(tag, "max"); ok {
			t.Errorf("internal/dash/page.go: cap input %s max=%q is a finite UI ceiling, want no max", id, v)
		}
	}
	for id := range dashNumberInputs {
		if !seen[id] {
			t.Errorf("internal/dash/page.go: classified input %s not found; if the form moved, update capguard to scan its new home", id)
		}
	}

	// JS fallbacks for cap inputs must be 0: a positive fallback
	// rewrites empty/0 back into a finite cap at save time.
	for id, class := range dashNumberInputs {
		if class != "cap" {
			continue
		}
		for _, fn := range []string{"scInt", "scNum"} {
			re := regexp.MustCompile(fn + `\('` + id + `',\s*([0-9.]+)\)`)
			if m := re.FindStringSubmatch(src); m != nil && m[1] != "0" {
				t.Errorf("internal/dash/page.go: cap input %s %s fallback=%s, want 0", id, fn, m[1])
			}
		}
		re := regexp.MustCompile(`\$\('#` + id + `'\)\.value\)\|\|([0-9.]+)`)
		if m := re.FindStringSubmatch(src); m != nil && m[1] != "0" {
			t.Errorf("internal/dash/page.go: cap input %s Number fallback=%s, want 0", id, m[1])
		}
	}
	// Load-gate refill/save must not force a finite value: disk 0
	// (unlimited) must display 0 and be savable.
	if strings.Contains(src, "j.max_load_per_cpu||1") {
		t.Errorf("internal/dash/page.go: rtMaxLoad refill j.max_load_per_cpu||1 rewrites unlimited 0 to 1")
	}
	if strings.Contains(src, "max_load_per_cpu 必须 > 0") ||
		strings.Contains(src, "max_load_per_cpu>0") {
		t.Errorf("internal/dash/page.go: load-gate save validation rejects 0; backend semantics are 0 = unlimited")
	}
}

// TestRegistryLoadGateDefaultsZero extends the semantic registry to
// the three max_load_per_cpu gates (floats, so not in the int64
// table): shipped defaults must be 0 = unlimited; only measured
// failure (circuit breaker) may pull admission back.
func TestRegistryLoadGateDefaultsZero(t *testing.T) {
	sp := sched.DefaultPolicy()
	for name, got := range map[string]float64{
		"sched.DefaultPolicy.Remote.MaxLoadPerCPU":    sp.Remote.MaxLoadPerCPU,
		"sched.DefaultPolicy.Colab.MaxLoadPerCPU":     sp.Colab.MaxLoadPerCPU,
		"sched.DefaultPolicy.Kaggle.MaxLoadPerCPU":    sp.Kaggle.MaxLoadPerCPU,
		"sched.DefaultPolicy.ModelScope.MaxLoadPerCPU": sp.ModelScope.MaxLoadPerCPU,
	} {
		if got != 0 {
			t.Errorf("%s = %v, want 0 (0 = unlimited)", name, got)
		}
	}
}

// readDashPage returns the dash page source across the embed move:
// page.html when present, plus page.go (pre-embed trees keep the form
// inline there). Concatenating both keeps the guard fail-closed on
// either layout and on merged trees.
func readDashPage(t *testing.T) string {
	t.Helper()
	root := repoRoot(t)
	var b strings.Builder
	found := false
	for _, name := range []string{"page.html", "page.go"} {
		data, err := os.ReadFile(filepath.Join(root, "internal", "dash", name))
		if err == nil {
			b.Write(data)
			b.WriteByte('\n')
			found = true
		}
	}
	if !found {
		t.Fatal("read internal/dash/page.html|page.go: neither found")
	}
	return b.String()
}
