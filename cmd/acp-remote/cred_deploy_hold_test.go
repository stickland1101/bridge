package main

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
)

// Deploy-window acceptance: a spawn that is already queued (deferred
// handshake) must not be handed a lease while the credential broker is down.
// The broker comes back shortly after the deploy starts; admission must wait
// for it instead of burning every target on capability_unavailable and
// cancelling the spawn.
func TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_RECHECK", "40ms")
	sock := filepath.Join(shortSocketDir(t), "admin.sock")
	r := &acpRunner{
		ctx:          context.Background(),
		dh:           &deferredHandshake{},
		credDispatch: &credDispatchIssuer{cfg: credDispatchConfig{AdminSocket: sock}},
	}

	const brokerDowntime = 240 * time.Millisecond
	ready := make(chan net.Listener, 1)
	go func() {
		time.Sleep(brokerDowntime)
		l, err := net.Listen("unix", sock)
		if err != nil {
			ready <- nil
			return
		}
		ready <- l
	}()

	start := time.Now()
	_, targets, _ := r.awaitAdmission(time.Now().Add(3*time.Second), []preflight.Target{{}}, "deploy rebuild")
	elapsed := time.Since(start)
	l := <-ready
	if l != nil {
		defer l.Close()
	}
	if len(targets) == 0 {
		t.Fatalf("expected the queued spawn to resume after the broker returned; elapsed=%s", elapsed)
	}
	if elapsed < brokerDowntime {
		t.Fatalf("spawn was admitted before the broker returned: elapsed=%s < downtime=%s", elapsed, brokerDowntime)
	}
}

// A true outage must still end in a clear, bounded failure: no targets after
// the queue budget, never an infinite retry.
func TestAwaitAdmissionFailsAfterCredBrokerOutageBudget(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_RECHECK", "20ms")
	sock := filepath.Join(shortSocketDir(t), "admin.sock")
	r := &acpRunner{
		ctx:          context.Background(),
		dh:           &deferredHandshake{},
		credDispatch: &credDispatchIssuer{cfg: credDispatchConfig{AdminSocket: sock}},
	}

	start := time.Now()
	_, targets, _ := r.awaitAdmission(time.Now().Add(180*time.Millisecond), []preflight.Target{{}}, "broker down")
	elapsed := time.Since(start)
	if len(targets) != 0 {
		t.Fatalf("expected no targets after the outage budget, got %d", len(targets))
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("returned before the outage budget elapsed: %s", elapsed)
	}
}
