package main

import (
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
)

// A strict placement must migrate on lease death exactly like the legacy path;
// it must never fall through to the fatal branch just because a capability is
// bound to the destination.
func TestStrictPlacementMigratesOnLeaseDeath(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	r := &acpRunner{
		cfg:          &acpConfig{trace: "t-strict-migrate"},
		f:            &acpFlags{},
		mgr:          sched.NewManager(sched.DefaultPolicy(), sched.OpenStore("")),
		credDispatch: &credDispatchIssuer{cfg: credDispatchConfig{Placement: true}},
	}
	targets := []preflight.Target{{Backend: client.Backend{Name: "lease-a"}}}
	res := sessionclient.Result{Migratable: true, ErrorCode: "transport_abnormal_close", Reason: "1006"}
	if got := r.handleSessionResult(nil, res, 0, targets); got.action != stepMigrate {
		t.Fatalf("strict placement action = %v, want stepMigrate", got.action)
	}
}
