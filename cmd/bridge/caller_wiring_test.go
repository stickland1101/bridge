package main

import (
	"strings"
	"testing"
	"time"
)

func TestWiringCheckCallsAllPackages(t *testing.T) {
	out := wiringCheck(time.Unix(1700000000, 0))
	for _, want := range []string{
		"caller_wiring=ok", "clamp=100", "name=bridge",
		"ledger_retry_green=true", "ledger_unregistered=false",
		"rigor=flaky", "sleep_lint=true", "redacted=token=[REDACTED]",
		"wip_push=true", "watchdog=true",
		"accesskey=ok", "masked_link=", "***",
		"keypool_drain=true", "accesskey_limit_blocked=true",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("wiringCheck missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "abc123") {
		t.Errorf("secret leaked: %q", out)
	}
}

func TestAccesskeyWiringFieldsExact(t *testing.T) {
	got := map[string]string{}
	for _, p := range accesskeyWiringFields() {
		got[p[0]] = p[1]
	}
	if got["accesskey"] != "ok" {
		t.Errorf("accesskey = %q, want ok", got["accesskey"])
	}
	if !strings.Contains(got["masked_link"], "***") || strings.Contains(got["masked_link"], "sk-wire-") && len(got["masked_link"]) > 60 {
		t.Errorf("masked_link not masked: %q", got["masked_link"])
	}
	if got["keypool_drain"] != "true" {
		t.Errorf("keypool_drain = %q, want true", got["keypool_drain"])
	}
	if got["accesskey_limit_blocked"] != "true" {
		t.Errorf("accesskey_limit_blocked = %q, want true", got["accesskey_limit_blocked"])
	}
}
