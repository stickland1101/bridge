package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestDispatchRetriesDistinctLeaseGenerations(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		name := "initial"
		if deferred {
			name = "deferred"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("BRIDGE_DISPATCH_WAIT", "350ms")
			t.Setenv("BRIDGE_DISPATCH_RECHECK", "15ms")
			r, _ := testRunner(t, nil)
			r.ctx = context.Background()
			mgr := inflightTestManager(t)
			r.mgr = mgr
			r.inflight = newInflightHold(mgr)

			wrongRuntime := func(count *atomic.Int32) string {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.URL.Path != "/v1/health" || req.Header.Get("X-Bridge-Sticky") == "" {
						t.Error("rejected route received a non-placement request")
					}
					count.Add(1)
					_ = json.NewEncoder(w).Encode(client.Health{OK: true, RuntimeID: "wrong-runtime"})
				}))
				t.Cleanup(srv.Close)
				return srv.URL
			}
			var firstProbes, secondProbes, replacementProbes atomic.Int32
			lease := sched.ColabLease{ID: "id-a", Started: 1, Generation: 10, Status: "active", Role: "pool", ExpiresAt: time.Now().Add(3 * time.Hour).Unix()}
			first := migrateTargetFixture("colab-a", lease, wrongRuntime(&firstProbes))
			second := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active"}, wrongRuntime(&secondProbes))
			replacement := first
			replacement.Lease.Generation++ // Same backend/ID/Started, but a new generation.
			replacement.Backend.URL = wrongRuntime(&replacementProbes)

			mgr.Colab.Leases[first.Lease.Backend] = first.Lease
			now := time.Now()
			claim := func(mb int64) string {
				t.Helper()
				adm, id := mgr.ColabAdmissionForPoolClaimMB([]sched.Candidate{{
					Name: first.Lease.Backend, Kind: "colab", RuntimeID: lease.ID, Healthy: true,
					CanSession: true, MaxSessions: 5, MemTotalMB: 12000, MemAvailMB: 10000,
				}}, now, true, mb)
				if !adm.Admitted || id == "" {
					t.Fatalf("fixture claim failed: %s", adm.Reason)
				}
				return id
			}
			peer := claim(123)
			t.Cleanup(func() { mgr.ReleaseColabInflight(peer) })
			alias := first
			alias.Backend.Name = "colab-alias"
			alias.Inflight = claim(456)
			r.admitFn = func(opts preflight.Options) []preflight.Target {
				if got := mgr.Colab.InflightReservedMB(time.Now())[first.Lease.Backend]; got != 123 {
					t.Errorf("readmission must see only the peer's reservation, got %d MB", got)
				}
				for _, target := range []preflight.Target{first, alias, second, replacement} {
					if opts.SkipLease == nil || !opts.SkipLease(target.Lease) {
						return []preflight.Target{target}
					}
				}
				return nil
			}
			var code int
			var msg string
			initial := []preflight.Target{first, alias}
			if deferred {
				r.enableDeferredHandshake()
				r.dh.setSID("test-sid")
				code, msg = r.runQueuedDispatch(initial, "")
			} else {
				code, msg = r.runTargets(initial, "")
			}
			want := "placement health"
			if deferred {
				want = "排队预算耗尽"
			}
			if code == 0 || !strings.Contains(msg, want) {
				t.Fatalf("expected explicit failure %q, got code=%d msg=%q", want, code, msg)
			}
			if a, b, c := firstProbes.Load(), secondProbes.Load(), replacementProbes.Load(); a != 1 || b != 1 || c != 1 {
				t.Fatalf("placement probes original/alternate/replacement = %d/%d/%d, want 1/1/1", a, b, c)
			}
			if got := mgr.Colab.InflightReservedMB(time.Now())[first.Lease.Backend]; got != 123 {
				t.Fatalf("peer reservation lost or dispatch claim leaked: %d MB", got)
			}
		})
	}
}
