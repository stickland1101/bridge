package credtools

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func windowTestTime(h, m int) time.Time {
	return time.Date(2026, 12, 23, h, m, 1, 0, time.UTC)
}

func TestProjectWindowUnknownIsNotZero(t *testing.T) {
	now := windowTestTime(9, 0)
	truth := WindowFrom(now.Add(time.Hour), time.Time{}, 0, true)
	p := ProjectWindow(truth, nil)
	if p.Status != WindowUnknown {
		t.Fatalf("status=%q want unknown: %+v", p.Status, p)
	}
	if p.MaxExpiresAt != nil {
		t.Fatalf("unknown MAX must stay nil, got %v", p.MaxExpiresAt)
	}
	if !slices.Contains(p.Unknown, "max_expires_at") {
		t.Fatalf("unknown list does not name MAX: %+v", p.Unknown)
	}
	if p.RenewCount == nil || *p.RenewCount != 0 {
		t.Fatalf("known renew_count=0 must be preserved, got %v", p.RenewCount)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "0001-01-01") || strings.Contains(string(raw), `"max_expires_at":`) {
		t.Fatalf("unknown MAX leaked as a value: %s", raw)
	}
	if !strings.Contains(string(raw), `"renew_count":0`) {
		t.Fatalf("renew_count=0 missing: %s", raw)
	}
	if code := WindowExitCode(p.Status); code == 0 {
		t.Fatal("UNKNOWN must not map to exit 0")
	}
}

func TestProjectWindowStaleLedger(t *testing.T) {
	truthMax := windowTestTime(17, 17)
	ledgerMax := windowTestTime(12, 12)
	p := ProjectWindow(WindowFrom(windowTestTime(17, 0), truthMax, 15, true),
		&Window{MaxExpiresAt: KnownTime(ledgerMax), ExpiresAt: KnownTime(windowTestTime(17, 0)), RenewCount: KnownInt(14)})
	if p.Status != WindowStale {
		t.Fatalf("status=%q want stale: %+v", p.Status, p)
	}
	if !slices.Contains(p.Stale, "observed.max_expires_at_behind") {
		t.Fatalf("stale MAX not surfaced: %+v", p.Stale)
	}
	if !slices.Contains(p.Stale, "observed.renew_count_behind") {
		t.Fatalf("stale renew_count not surfaced: %+v", p.Stale)
	}
	if p.MaxExpiresAt == nil || !p.MaxExpiresAt.Equal(truthMax) {
		t.Fatalf("truth MAX was replaced by the ledger: %v", p.MaxExpiresAt)
	}
	if code := WindowExitCode(p.Status); code != 1 {
		t.Fatalf("stale exit=%d want 1", code)
	}
}

func TestProjectWindowObservedAheadIsInconsistent(t *testing.T) {
	truthMax := windowTestTime(12, 12)
	ledgerMax := windowTestTime(17, 17)
	p := ProjectWindow(WindowFrom(windowTestTime(12, 0), truthMax, 3, true),
		&Window{MaxExpiresAt: KnownTime(ledgerMax)})
	if p.Status != WindowInconsistent {
		t.Fatalf("status=%q want inconsistent: %+v", p.Status, p)
	}
	if !slices.Contains(p.Inconsistent, "observed.max_expires_at_ahead") {
		t.Fatalf("ahead MAX not surfaced: %+v", p.Inconsistent)
	}
}

func TestProjectWindowExpiresAfterMax(t *testing.T) {
	p := ProjectWindow(WindowFrom(windowTestTime(18, 0), windowTestTime(17, 0), 1, true), nil)
	if p.Status != WindowInconsistent {
		t.Fatalf("status=%q want inconsistent: %+v", p.Status, p)
	}
	if !slices.Contains(p.Inconsistent, "expires_at_after_max_expires_at") {
		t.Fatalf("reason missing: %+v", p.Inconsistent)
	}
}

func TestParseWindowSnapshotIgnoresSecrets(t *testing.T) {
	raw := []byte("export BRIDGE_CRED_EXPIRES='2026-12-23T09:00:00Z'\n" +
		"BRIDGE_CRED_MAX_EXPIRES=0001-01-01T00:00:00Z\n" +
		"BRIDGE_CRED_RENEW_COUNT=15\n" +
		"BRIDGE_CRED_TOKEN=cbt_supersecret\n")
	w, problems := ParseWindowSnapshot(raw)
	if w.MaxExpiresAt != nil {
		t.Fatalf("zero MAX must be UNKNOWN, got %v", w.MaxExpiresAt)
	}
	if w.ExpiresAt == nil || w.RenewCount == nil || *w.RenewCount != 15 {
		t.Fatalf("window=%+v problems=%v", w, problems)
	}
	b, _ := json.Marshal(w)
	if strings.Contains(string(b), "cbt_") || strings.Contains(string(b), "supersecret") {
		t.Fatalf("credential leaked into projection: %s", b)
	}
}

func TestParseWindowSnapshotJSONKeepsKnownZero(t *testing.T) {
	w, problems := ParseWindowSnapshot([]byte(`{"max_expires_at":"2026-12-23T17:17:54Z","renew_count":0,"token":"cbt_x"}`))
	if len(problems) != 0 {
		t.Fatalf("problems=%v", problems)
	}
	if w.MaxExpiresAt == nil || w.RenewCount == nil || *w.RenewCount != 0 {
		t.Fatalf("window=%+v", w)
	}
}

func TestWindowTruthEscape(t *testing.T) {
	get := func(v string) func(string) string {
		return func(k string) string {
			if k == EnvWindowTruth {
				return v
			}
			return ""
		}
	}
	for _, v := range []string{"off", "0", "false", "no", "OFF"} {
		if WindowTruthEnabled(get(v)) {
			t.Fatalf("%q must disable the projection", v)
		}
	}
	for _, v := range []string{"", "on", "1", "true", "yes"} {
		if !WindowTruthEnabled(get(v)) {
			t.Fatalf("%q must keep the projection on", v)
		}
	}
}
