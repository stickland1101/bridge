package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/tempkeygate"
)

func addPooledTempKey(t *testing.T, c *Collector, h http.Handler, upstream string) {
	t.Helper()
	w := doReq(h, "POST", "/api/temp-keys", "admin", "apw", tempKeyAddBody(t, "good", tempKeyGoodSecret, upstream))
	if w.Code != http.StatusOK {
		t.Fatalf("add status=%d body=%s", w.Code, w.Body.String())
	}
}

func mutateTempKeyRow(t *testing.T, c *Collector, name string, mut func(*bridgedb.TempKeyPoolEntry)) {
	t.Helper()
	st, err := c.openTempKeyDBWrite()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.ListTempKeyPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Name != name {
			continue
		}
		mut(&row)
		if _, err := st.UpsertTempKeyPool(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("temp key %q not found", name)
}

func pooledTempKey(t *testing.T, c *Collector, name string) (bridgedb.TempKeyPoolEntry, bool) {
	t.Helper()
	rows, _, err := c.listTempKeyPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Name == name {
			return row, true
		}
	}
	return bridgedb.TempKeyPoolEntry{}, false
}

func postTempKeyGate(t *testing.T, h http.Handler, body string) map[string]any {
	t.Helper()
	w := doReq(h, "POST", "/api/temp-keys/gate", "admin", "apw", body)
	if w.Code != http.StatusOK {
		t.Fatalf("gate status=%d body=%s", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("gate response invalid: %v: %s", err, w.Body.String())
	}
	return out
}

func gateDecisions(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	raw, _ := json.Marshal(out["decisions"])
	var ds []map[string]any
	if err := json.Unmarshal(raw, &ds); err != nil {
		t.Fatalf("decisions invalid: %v", err)
	}
	return ds
}

// TestTempKeyGateShadowWritesCutoverAndDoesNotRemove proves shadow mode logs a
// <=24h cutover exit and mutates nothing, even with apply=true in the request.
func TestTempKeyGateShadowWritesCutoverAndDoesNotRemove(t *testing.T) {
	c, _, _, modelsPath := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	addPooledTempKey(t, c, h, srv.URL+"/v1")
	mutateTempKeyRow(t, c, "good", func(row *bridgedb.TempKeyPoolEntry) {
		row.CreatedAtMS = time.Now().Add(-25 * time.Hour).UnixMilli()
		row.ExpiresAtMS = time.Now().Add(-time.Hour).UnixMilli()
	})

	out := postTempKeyGate(t, h, `{"apply":true}`)
	if out["shadow"] != true || out["applied"] != false {
		t.Fatalf("shadow response = %+v, want shadow=true applied=false", out)
	}
	exit := int64(out["cutover_exit_at_ms"].(float64))
	now := time.Now().UTC().UnixMilli()
	if exit <= now || exit-now > (24*time.Hour).Milliseconds() {
		t.Fatalf("cutover exit delta = %dms, want 0 < delta <= 24h", exit-now)
	}
	if _, ok := pooledTempKey(t, c, "good"); !ok {
		t.Fatal("shadow removed the DB row")
	}
	if _, ok := readTempKeyModels(t, modelsPath)["temp-key-good"]; !ok {
		t.Fatal("shadow removed the models provider")
	}
	ks, err := c.openCreds()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.Get("ai/good"); err != nil {
		t.Fatalf("shadow removed the keystore entry: %v", err)
	}

	raw, err := os.ReadFile(c.tempKeyShadowLogPath())
	if err != nil {
		t.Fatal(err)
	}
	var rec tempkeygate.ShadowRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &rec); err != nil {
		t.Fatalf("shadow log invalid: %v: %s", err, raw)
	}
	if !rec.Shadow || rec.Applied {
		t.Fatalf("shadow log invariants lost: %+v", rec)
	}
	if rec.CutoverExitAtMS-rec.GeneratedAtMS > (24 * time.Hour).Milliseconds() {
		t.Fatalf("shadow log exit exceeds 24h: %+v", rec)
	}
}

// TestTempKeyGateTTLApplyRemovesAll covers DB + models + keystore cleanup.
func TestTempKeyGateTTLApplyRemovesAll(t *testing.T) {
	c, _, _, modelsPath := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	addPooledTempKey(t, c, h, srv.URL+"/v1")
	mutateTempKeyRow(t, c, "good", func(row *bridgedb.TempKeyPoolEntry) {
		row.CreatedAtMS = time.Now().Add(-25 * time.Hour).UnixMilli()
		row.ExpiresAtMS = time.Now().Add(-time.Hour).UnixMilli()
	})

	out := postTempKeyGate(t, h, `{"apply":true,"shadow":false}`)
	if out["ok"] != true || out["applied"] != true {
		t.Fatalf("apply response = %+v", out)
	}
	if _, ok := pooledTempKey(t, c, "good"); ok {
		t.Fatal("DB row survived apply")
	}
	if _, ok := readTempKeyModels(t, modelsPath)["temp-key-good"]; ok {
		t.Fatal("models provider survived apply")
	}
	ks, err := c.openCreds()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.Get("ai/good"); !errorsIsNotFound(err) {
		t.Fatalf("keystore entry after apply err=%v, want not found", err)
	}
}

func errorsIsNotFound(err error) bool {
	return err == credbroker.ErrKeyNotFound || (err != nil && strings.Contains(strings.ToLower(err.Error()), "not found"))
}

// TestTempKeyGateInFlightRetiresNotRemoves is the S3 in-flight safety check:
// retire keeps the secret, DELETE returns 409, and only release makes removal
// possible.
func TestTempKeyGateInFlightRetiresNotRemoves(t *testing.T) {
	c, _, _, modelsPath := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	addPooledTempKey(t, c, h, srv.URL+"/v1")
	mutateTempKeyRow(t, c, "good", func(row *bridgedb.TempKeyPoolEntry) {
		row.CreatedAtMS = time.Now().Add(-25 * time.Hour).UnixMilli()
		row.ExpiresAtMS = time.Now().Add(-time.Hour).UnixMilli()
	})

	lease := c.tempKeyGate().Acquire("good")
	out := postTempKeyGate(t, h, `{"apply":true,"shadow":false}`)
	ds := gateDecisions(t, out)
	if len(ds) != 1 || ds[0]["action"] != string(tempkeygate.ActionRetire) || ds[0]["deferred"] != true {
		t.Fatalf("in-flight decisions = %+v, want retire/deferred", ds)
	}
	row, ok := pooledTempKey(t, c, "good")
	if !ok || row.State != bridgedb.TempKeyPoolStateRetiring {
		t.Fatalf("row after in-flight apply = %+v ok=%v, want retiring", row, ok)
	}
	if _, ok := readTempKeyModels(t, modelsPath)["temp-key-good"]; ok {
		t.Fatal("retiring key still in models.json")
	}
	ks, err := c.openCreds()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.Get("ai/good"); err != nil {
		t.Fatalf("in-flight secret was deleted: %v", err)
	}

	if w := doTempKeyDelete(h, "/api/temp-keys?name=good", "admin", "apw", ""); w.Code != http.StatusConflict {
		t.Fatalf("DELETE while in flight = %d body=%s, want 409", w.Code, w.Body.String())
	}
	lease.Release()
	out = postTempKeyGate(t, h, `{"apply":true,"shadow":false}`)
	if out["ok"] != true {
		t.Fatalf("post-release gate = %+v", out)
	}
	if _, ok := pooledTempKey(t, c, "good"); ok {
		t.Fatal("DB row survived post-release removal")
	}
	ksAfter, err := c.openCreds()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ksAfter.Get("ai/good"); !errorsIsNotFound(err) {
		t.Fatalf("keystore after release err=%v, want not found", err)
	}
}

// TestTempKeyGateAuthQuotaQualityIsolation covers the three isolation inputs.
func TestTempKeyGateAuthQuotaQualityIsolation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*bridgedb.TempKeyPoolEntry)
		reason string
	}{
		{"auth", func(row *bridgedb.TempKeyPoolEntry) {
			row.ProbeStatus, row.ConsecutiveFailures = "auth_disabled", 1
		}, tempkeygate.ReasonAuthDisabled},
		{"quota", func(row *bridgedb.TempKeyPoolEntry) {
			row.ProbeStatus, row.ConsecutiveFailures = "quota_exhausted", 2
		}, tempkeygate.ReasonQuotaExhausted},
		{"quality", func(row *bridgedb.TempKeyPoolEntry) {
			row.ProbeStatus, row.QualityFailures = "malformed", 2
		}, tempkeygate.ReasonQualityIsolated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _, modelsPath := setupTempKeysDash(t)
			srv, _ := newTempKeyMockUpstream(t)
			h := c.Handler("")
			addPooledTempKey(t, c, h, srv.URL+"/v1")
			mutateTempKeyRow(t, c, "good", tc.mutate)

			out := postTempKeyGate(t, h, `{"apply":true,"shadow":false}`)
			ds := gateDecisions(t, out)
			if len(ds) != 1 || ds[0]["action"] != string(tempkeygate.ActionIsolate) {
				t.Fatalf("decisions = %+v, want isolate", ds)
			}
			row, ok := pooledTempKey(t, c, "good")
			if !ok || row.State != bridgedb.TempKeyPoolStateIsolated || row.IsolateReason != tc.reason {
				t.Fatalf("row = %+v ok=%v, want isolated/%s", row, ok, tc.reason)
			}
			if _, ok := readTempKeyModels(t, modelsPath)["temp-key-good"]; ok {
				t.Fatal("isolated key still in models.json")
			}
			ks, err := c.openCreds()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ks.Get("ai/good"); err != nil {
				t.Fatalf("isolation deleted the secret: %v", err)
			}
		})
	}
}

// TestTempKeyGateProbeFailuresRemove covers the probe-failure removal path.
func TestTempKeyGateProbeFailuresRemove(t *testing.T) {
	c, _, _, _ := setupTempKeysDash(t)
	srv, _ := newTempKeyMockUpstream(t)
	h := c.Handler("")
	addPooledTempKey(t, c, h, srv.URL+"/v1")
	mutateTempKeyRow(t, c, "good", func(row *bridgedb.TempKeyPoolEntry) {
		row.ProbeStatus, row.ConsecutiveFailures = "upstream_down", tempkeygate.DefaultProbeFailureLimit
	})
	out := postTempKeyGate(t, h, `{"apply":true,"shadow":false}`)
	if out["ok"] != true {
		t.Fatalf("probe-failure gate = %+v", out)
	}
	if _, ok := pooledTempKey(t, c, "good"); ok {
		t.Fatal("probe-failed key survived removal")
	}
}

// TestTempKeyGateKillSwitch pins the fail-closed escape.
func TestTempKeyGateKillSwitch(t *testing.T) {
	c, _, _, _ := setupTempKeysDash(t)
	t.Setenv("BRIDGE_TEMP_KEY_GATE_DISABLED", "1")
	h := c.Handler("")
	w := doReq(h, "POST", "/api/temp-keys/gate", "admin", "apw", `{"apply":true,"shadow":false}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "gate_disabled") {
		t.Fatalf("disabled gate = %d body=%s, want 503 gate_disabled", w.Code, w.Body.String())
	}
}
