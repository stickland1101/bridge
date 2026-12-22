package credtools

import (
	"strings"
	"testing"
	"time"
)

// Fail-first regression for the pre-MAX expiry alert. Before the fix doctor
// only failed after the capability was already expired and never warned as
// EXPIRES / MAX_EXPIRES approached; an operator could still see ready=true.
func TestDoctorExpiryAlertBeforeMax(t *testing.T) {
	now := time.Now()
	env := fullEnv(now)
	env["BRIDGE_CRED_EXPIRES"] = now.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	env["BRIDGE_CRED_MAX_EXPIRES"] = now.Add(10 * time.Minute).UTC().Format(time.RFC3339)
	rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	c, ok := checkByName(rep, "expiry-alert")
	if !ok {
		t.Fatalf("missing expiry-alert check; checks=%+v", rep.Checks)
	}
	if c.OK || !c.Fatal || !rep.OK || rep.Ready {
		t.Fatalf("near-expiry must alert fail-closed: check=%+v rep.ok=%v rep.ready=%v", c, rep.OK, rep.Ready)
	}
	if !strings.Contains(c.Detail, "expires-in") || !strings.Contains(c.Detail, "max-expires-in") {
		t.Fatalf("detail=%q, want remaining-time labels only", c.Detail)
	}
	if strings.Contains(c.Detail, env["BRIDGE_CRED_TOKEN"]) {
		t.Fatal("expiry check leaked the token")
	}

	// Healthy window: alert check present and green.
	healthy := fullEnv(now)
	href := Doctor(doctorFor(healthy, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	hc, ok := checkByName(href, "expiry-alert")
	if !ok || !hc.OK || !href.OK || !href.Ready {
		t.Fatalf("healthy window should pass: check=%+v rep.ok=%v rep.ready=%v", hc, href.OK, href.Ready)
	}

	// Escape hatch: explicit off disables the alert (skipped, still marked ok).
	env["BRIDGE_CRED_EXPIRY_ALERT"] = "off"
	esc := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	ec, ok := checkByName(esc, "expiry-alert")
	if !ok || !ec.OK || !ec.Skipped || !esc.OK {
		t.Fatalf("escape hatch should disable alert: check=%+v rep.ok=%v", ec, esc.OK)
	}
}
