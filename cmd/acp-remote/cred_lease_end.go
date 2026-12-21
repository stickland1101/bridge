package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/preflight"
)

// Stage7b: lease-death hook.
//
// The lease host's `cred-lease watch` revokes the lease capability on a clean
// SIGTERM. When the lease dies uncleanly (host killed, relay lost, lease
// expired/stopped), nothing on the lease host runs, so the supervisor that saw
// the death has to end the lease's capabilities. Without this, the token
// survives until the lease's hard deadline (≤8h): bounded, but not
// lease-accurate.
//
// Default OFF: without BRIDGE_CRED_LEASE_END=on the runner creates no client
// and the migration loop makes no credential call, so the dispatch/scheduling
// path is byte-for-byte the previous one.
//
// Idempotent on two levels: this hook remembers leases it already ended (one
// call per lease per process), and the broker's /v1/lease/end is itself
// idempotent (a second end reports revoked=0, not an error).

const envCredLeaseEnd = "BRIDGE_CRED_LEASE_END"

// leaseEndCaller is the narrow slice of credbroker.LeaseClient the hook needs,
// so a test can substitute a counting fake without a socket.
type leaseEndCaller interface {
	EndLease(ctx context.Context, lease, lane, reason string) (int, error)
}

type leaseEndSupervisor struct {
	client leaseEndCaller
	logf   func(string, ...any)

	mu       sync.Mutex
	ended    map[string]bool // lease -> end confirmed
	inflight map[string]bool // lease -> end in progress
	wg       sync.WaitGroup
}

// newLeaseEndSupervisor returns nil (default off) unless BRIDGE_CRED_LEASE_END
// is explicitly on. A value that is neither on nor off is an error so a typo
// cannot silently leave a dead lease's capability alive.
func newLeaseEndSupervisor(getenv func(string) string, logf func(string, ...any)) (*leaseEndSupervisor, error) {
	raw := strings.TrimSpace(getenv(envCredLeaseEnd))
	if raw == "" {
		return nil, nil
	}
	on, err := parseOnOff(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envCredLeaseEnd, err)
	}
	if !on {
		return nil, nil
	}
	socket := strings.TrimSpace(getenv(envCredAdminSocket))
	if socket == "" {
		return nil, fmt.Errorf("%s=on but %s is empty", envCredLeaseEnd, envCredAdminSocket)
	}
	client, err := credbroker.NewLeaseClient(socket)
	if err != nil {
		return nil, err
	}
	return &leaseEndSupervisor{
		client: client, logf: logf,
		ended: map[string]bool{}, inflight: map[string]bool{},
	}, nil
}

// leaseDied is the supervisor hook: end every capability of a lease that has
// terminally died. It runs the broker call off the caller's goroutine (a
// stalled admin socket must never block scheduling) and deduplicates per lease.
func (s *leaseEndSupervisor) leaseDied(lease, lane, reason string) {
	if s == nil || s.client == nil {
		return
	}
	lease = strings.TrimSpace(lease)
	if lease == "" {
		return
	}
	s.mu.Lock()
	if s.ended[lease] || s.inflight[lease] {
		s.mu.Unlock()
		return
	}
	s.inflight[lease] = true
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		n, err := s.client.EndLease(ctx, lease, lane, reason)
		s.mu.Lock()
		delete(s.inflight, lease)
		if err == nil {
			s.ended[lease] = true
		}
		s.mu.Unlock()
		if s.logf == nil {
			return
		}
		if err != nil {
			s.logf("CRED-LEASE-END-ERR lease=%s err=%v", lease, err)
			return
		}
		s.logf("CRED-LEASE-END lease=%s revoked=%d reason=%s", lease, n, reason)
	}()
}

// waitEnds blocks until every in-flight end call finished. Tests use it; the
// runner never does.
func (s *leaseEndSupervisor) waitEnds() {
	if s == nil {
		return
	}
	s.wg.Wait()
}

// endedLease reports whether this process already confirmed the end of lease.
func (s *leaseEndSupervisor) endedLease(lease string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended[strings.TrimSpace(lease)]
}

// noteDeadLeaseCred is the call site: the migration loop classifies a lease as
// dead on every pass, so this is where a terminal death is turned into one end
// call. draining/degraded are deliberately excluded — they are recoverable and
// a live lane is still serving.
func (r *acpRunner) noteDeadLeaseCred(target preflight.Target, reason string) {
	if r == nil || r.leaseEnd == nil {
		return
	}
	if !leaseDeathTerminal(target, reason) {
		return
	}
	lease := strings.TrimSpace(target.Lease.ID)
	if lease == "" {
		lease = strings.TrimSpace(target.Lease.Backend)
	}
	if lease == "" {
		return
	}
	r.leaseEnd.leaseDied(lease, "", reason)
}

// leaseDeathTerminal decides whether a classified dead lease is a terminal
// death worth revoking. Everything the classifier reports is dead for admission
// purposes; the recoverable states (draining, degraded) must not revoke a
// capability that a still-serving lane may hold.
func leaseDeathTerminal(target preflight.Target, reason string) bool {
	if strings.TrimSpace(reason) == "" {
		return false
	}
	if target.Lease.Draining || target.Lease.Degraded {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(target.Lease.Status)) {
	case "draining", "degraded":
		return false
	}
	return true
}
