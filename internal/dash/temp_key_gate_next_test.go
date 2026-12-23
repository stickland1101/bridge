package dash

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/tempkeygate"
)

// TestTempKeyGateSweepRemovalMatrix is the fail-first matrix for the next S3
// slice: every removal trigger must clean the DB row, the generated
// models.json projection and the keystore secret; an isolation must keep the
// DB row and secret while dropping only the projection.
func TestTempKeyGateSweepRemovalMatrix(t *testing.T) {
	type want struct {
		state      string
		reason     string
		dbKept     bool
		modelsKept bool
		secretKept bool
	}
	cases := []struct {
		name   string
		mutate func(*bridgedb.TempKeyPoolEntry)
		want   want
	}{
		{
			name: "ttl-removes-all",
			mutate: func(row *bridgedb.TempKeyPoolEntry) {
				row.CreatedAtMS = time.Now().Add(-25 * time.Hour).UnixMilli()
				row.ExpiresAtMS = time.Now().Add(-time.Hour).UnixMilli()
			},
			want: want{reason: tempkeygate.ReasonTTLExpired},
		},
		{
			name: "auth-isolates-then-cleans",
			mutate: func(row *bridgedb.TempKeyPoolEntry) {
				row.ProbeStatus, row.ConsecutiveFailures = "auth_disabled", 1
			},
			want: want{
				state: bridgedb.TempKeyPoolStateIsolated, reason: tempkeygate.ReasonAuthDisabled,
				dbKept: true, secretKept: true,
			},
		},
		{
			name: "quota-isolates-then-cleans",
			mutate: func(row *bridgedb.TempKeyPoolEntry) {
				row.ProbeStatus, row.ConsecutiveFailures = "quota_exhausted", 2
			},
			want: want{
				state: bridgedb.TempKeyPoolStateIsolated, reason: tempkeygate.ReasonQuotaExhausted,
				dbKept: true, secretKept: true,
			},
		},
		{
			name: "quality-isolates-then-cleans",
			mutate: func(row *bridgedb.TempKeyPoolEntry) {
				row.ProbeStatus, row.QualityFailures = "malformed", tempkeygate.DefaultQualityFailureLimit
			},
			want: want{
				state: bridgedb.TempKeyPoolStateIsolated, reason: tempkeygate.ReasonQualityIsolated,
				dbKept: true, secretKept: true,
			},
		},
		{
			name: "probe-consecutive-failures-remove-all",
			mutate: func(row *bridgedb.TempKeyPoolEntry) {
				row.ProbeStatus, row.ConsecutiveFailures = "upstream_down", tempkeygate.DefaultProbeFailureLimit
			},
			want: want{reason: tempkeygate.ReasonProbeFailures},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tempKeyGateApplyEnv(t)
			c, _, _, modelsPath := setupTempKeysDash(t)
			srv, _ := newTempKeyMockUpstream(t)
			addPooledTempKey(t, c, c.Handler(""), srv.URL+"/v1")
			mutateTempKeyRow(t, c, "good", tc.mutate)

			if errs := c.tempKeyGateSweep(context.Background()); len(errs) != 0 {
				t.Fatalf("sweep errors = %v", errs)
			}

			row, ok := pooledTempKey(t, c, "good")
			if tc.want.dbKept {
				if !ok || row.State != tc.want.state || row.IsolateReason != tc.want.reason {
					t.Fatalf("row = %+v ok=%v, want state=%s reason=%s", row, ok, tc.want.state, tc.want.reason)
				}
			} else if ok {
				t.Fatalf("DB row survived removal: %+v", row)
			}

			_, modelsPresent := readTempKeyModels(t, modelsPath)["temp-key-good"]
			if modelsPresent != tc.want.modelsKept {
				t.Fatalf("models provider present=%v, want %v", modelsPresent, tc.want.modelsKept)
			}
			ks, err := c.openCreds()
			if err != nil {
				t.Fatal(err)
			}
			_, secretErr := ks.Get("ai/good")
			if gotKept := secretErr == nil; gotKept != tc.want.secretKept {
				t.Fatalf("secret kept=%v err=%v, want kept=%v", gotKept, secretErr, tc.want.secretKept)
			}

			// An isolated row is removed once the isolation grace expires.
			if tc.want.dbKept {
				mutateTempKeyRow(t, c, "good", func(row *bridgedb.TempKeyPoolEntry) {
					row.IsolatedAtMS = time.Now().Add(-2 * time.Hour).UnixMilli()
				})
				if errs := c.tempKeyGateSweep(context.Background()); len(errs) != 0 {
					t.Fatalf("grace sweep errors = %v", errs)
				}
				if row, ok := pooledTempKey(t, c, "good"); ok {
					t.Fatalf("DB row survived isolation grace: %+v", row)
				}
				if _, ok := readTempKeyModels(t, modelsPath)["temp-key-good"]; ok {
					t.Fatal("models provider survived isolation grace")
				}
				ksAfter, err := c.openCreds()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ksAfter.Get("ai/good"); !errorsIsNotFound(err) {
					t.Fatalf("keystore after grace err=%v, want not found", err)
				}
			}
		})
	}
}

// TestTempKeyGateInFlightDecisionCarriesLeaseEvidence pins the next slice's
// in-flight contract: the pure decision already says retire/deferred with the
// lease count, and the apply response keeps that evidence. Before the fix the
// entry carried no lease count, so the decision said remove and the response
// reported in_flight=0 even though the key was deferred.
func TestTempKeyGateInFlightDecisionCarriesLeaseEvidence(t *testing.T) {
	tempKeyGateApplyEnv(t)
	c, _, _, _ := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	addPooledTempKey(t, c, h, srv.URL+"/v1")
	mutateTempKeyRow(t, c, "good", func(row *bridgedb.TempKeyPoolEntry) {
		row.CreatedAtMS = time.Now().Add(-25 * time.Hour).UnixMilli()
		row.ExpiresAtMS = time.Now().Add(-time.Hour).UnixMilli()
	})
	lease := c.tempKeyGate().Acquire("good")
	defer lease.Release()

	entries, _, err := c.tempKeyGateSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	decisions := c.tempKeyGate().PlanAt(entries, time.Now().UTC())
	if len(decisions) != 1 {
		t.Fatalf("decisions = %+v, want 1", decisions)
	}
	d := decisions[0]
	if d.Action != tempkeygate.ActionRetire || !d.Deferred || d.InFlight != 1 {
		t.Fatalf("plan decision = %+v, want retire/deferred/in_flight=1", d)
	}

	out := postTempKeyGate(t, h, `{"apply":true,"shadow":false}`)
	ds := gateDecisions(t, out)
	if len(ds) != 1 || ds[0]["action"] != string(tempkeygate.ActionRetire) ||
		ds[0]["deferred"] != true || ds[0]["in_flight"] != float64(1) {
		t.Fatalf("apply decisions = %+v, want retire/deferred/in_flight=1", ds)
	}
}

// TestTempKeyGateApplyKeepsConcurrentlyAddedKey pins the stale-snapshot guard:
// a key added after the sweep snapshot but before the mutation must stay in the
// generated models.json projection. The apply path re-reads pool rows under the
// apply mutex instead of trusting the sweep's old snapshot.
func TestTempKeyGateApplyKeepsConcurrentlyAddedKey(t *testing.T) {
	tempKeyGateApplyEnv(t)
	c, _, _, modelsPath := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	addNamedTempKey := func(name string) {
		t.Helper()
		w := doReq(h, "POST", "/api/temp-keys", "admin", "apw", tempKeyAddBody(t, name, tempKeyGoodSecret, srv.URL+"/v1"))
		if w.Code != http.StatusOK {
			t.Fatalf("add %s status=%d body=%s", name, w.Code, w.Body.String())
		}
	}
	addNamedTempKey("good")
	mutateTempKeyRow(t, c, "good", func(row *bridgedb.TempKeyPoolEntry) {
		row.CreatedAtMS = time.Now().Add(-25 * time.Hour).UnixMilli()
		row.ExpiresAtMS = time.Now().Add(-time.Hour).UnixMilli()
	})
	// Snapshot is taken by the sweep before the second key is admitted.
	entries, rows, err := c.tempKeyGateSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	addNamedTempKey("good2")
	decisions := c.tempKeyGate().PlanAt(entries, time.Now().UTC())
	if _, errs := c.applyTempKeyGate(context.Background(), "test", rows, decisions); len(errs) != 0 {
		t.Fatalf("apply errors = %v", errs)
	}
	if _, ok := pooledTempKey(t, c, "good"); ok {
		t.Fatal("expired key survived apply")
	}
	if _, ok := pooledTempKey(t, c, "good2"); !ok {
		t.Fatal("concurrently added DB row was lost")
	}
	models := readTempKeyModels(t, modelsPath)
	if _, ok := models["temp-key-good"]; ok {
		t.Fatal("expired key still in models.json")
	}
	if _, ok := models["temp-key-good2"]; !ok {
		t.Fatalf("concurrently added key dropped from models.json: %+v", models)
	}
	if _, ok := models["keep"]; !ok {
		t.Fatal("unrelated base provider dropped from models.json")
	}
}
