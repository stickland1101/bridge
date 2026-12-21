package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sysprobe"
	"github.com/stickland1101/bridge/internal/telemetry"
)

func TestHealthReportsSanitizedExecutorTelemetry(t *testing.T) {
	const secret = "unit-secret-token-must-not-leak"
	srv := New(Config{Name: "exec-a", Token: secret, MaxJobs: 2, BridgeVersion: "vtest"})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("health leaked token: %s", raw)
	}
	var payload struct {
		Telemetry   telemetry.Snapshot `json:"telemetry"`
		TelemetryTS int64              `json:"telemetry_ts"`
		Sessions    int64              `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode health: %v: %s", err, raw)
	}
	snap := telemetry.Normalize(payload.Telemetry)
	if payload.TelemetryTS <= 0 || snap.CapturedAtMS == nil || *snap.CapturedAtMS != payload.TelemetryTS {
		t.Fatalf("timestamp missing/mismatch: ts=%d snap=%+v", payload.TelemetryTS, snap)
	}
	if d := time.Since(time.UnixMilli(payload.TelemetryTS)); d < -time.Second || d > 5*time.Second {
		t.Fatalf("timestamp not current: %v", d)
	}
	if snap.Source != telemetry.SourceMeasured || snap.Synthetic {
		t.Fatalf("source=%q synthetic=%v", snap.Source, snap.Synthetic)
	}
	if snap.ACPSessions == nil || *snap.ACPSessions != payload.Sessions {
		t.Fatalf("acp_sessions=%v want %d", snap.ACPSessions, payload.Sessions)
	}
	want := sysprobe.ReadExecutorTelemetry()
	if want.MemTotalOK != (snap.MemTotalMB != nil) {
		t.Fatalf("mem_total presence mismatch: wantOK=%v snap=%v", want.MemTotalOK, snap.MemTotalMB)
	}
	if want.MemAvailOK != (snap.MemAvailMB != nil) {
		t.Fatalf("mem_avail presence mismatch: wantOK=%v snap=%v", want.MemAvailOK, snap.MemAvailMB)
	}
	if want.Load1OK != (snap.Load1 != nil) {
		t.Fatalf("load presence mismatch: wantOK=%v snap=%v", want.Load1OK, snap.Load1)
	}
}
