package bridgedb

import "testing"

// trunk-gate-12: the backpressure writer must be default-ON in code, not
// only in compose. Production deploy (keeper deploy_train) recreates
// relay/dash with `docker run` copying the OLD container env; compose is
// not involved, so the compose default BRIDGE_DB_ENABLE=backpressure
// (e11f9aec) never reached the deployed dash container and
// metrics_samples held zero source=backpressure rows. An explicit
// BRIDGE_DB_ENABLE list still wins (operator rollback =off), and other
// domains stay default-off.
func TestBackpressureWriterDefaultOn(t *testing.T) {
	clearDBEnv(t)
	if !EnabledFor("backpressure") || !WriteEnabledFor("backpressure") {
		t.Fatal("backpressure must be default-on with no env switches")
	}
	if got := WriteConfiguredPath("backpressure"); got == "" {
		t.Fatal("default WriteConfiguredPath(backpressure) must be non-empty")
	}
	for _, d := range []string{"lane_queue", "relay", "provider_status"} {
		if EnabledFor(d) {
			t.Fatalf("domain %s must stay default-off", d)
		}
	}

	t.Setenv(EnableEnv, "off")
	if EnabledFor("backpressure") || WriteConfiguredPath("backpressure") != "" {
		t.Fatal("BRIDGE_DB_ENABLE=off must roll back the backpressure writer")
	}

	t.Setenv(EnableEnv, "relay")
	if EnabledFor("backpressure") {
		t.Fatal("explicit BRIDGE_DB_ENABLE list without backpressure must win")
	}

	t.Setenv(EnableEnv, "backpressure")
	if !WriteEnabledFor("backpressure") {
		t.Fatal("explicit BRIDGE_DB_ENABLE=backpressure must enable writer")
	}

	t.Setenv(EnableEnv, "")
	t.Setenv(WriteEnv, "0")
	if WriteEnabledFor("backpressure") || WriteConfiguredPath("backpressure") != "" {
		t.Fatal("BRIDGE_DB_WRITE=0 must kill backpressure writes")
	}
	if !EnabledFor("backpressure") {
		t.Fatal("write kill switch should not erase domain enablement")
	}
}
