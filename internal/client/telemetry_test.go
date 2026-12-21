package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stickland1101/bridge/internal/telemetry"
)

func TestHealthParsesNewTelemetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"name":"exec-a","sessions":2,"telemetry_ts":1797500000000,
			"telemetry":{"source":"measured","captured_at_ms":1797500000000,
			"mem_total_mb":4096,"mem_avail_mb":2048,"load1":0.5,"acp_sessions":2}}`))
	}))
	defer srv.Close()
	h := New(Backend{Name: "exec-a", URL: srv.URL, Token: "x"}).Health(context.Background())
	if h.ErrText != "" || !h.OK {
		t.Fatalf("health failed: %+v", h)
	}
	if h.Telemetry == nil {
		t.Fatal("telemetry snapshot missing")
	}
	s := *h.Telemetry
	if s.Source != telemetry.SourceMeasured || s.MemTotalMB == nil || *s.MemTotalMB != 4096 ||
		s.MemAvailMB == nil || *s.MemAvailMB != 2048 || s.Load1 == nil || *s.Load1 != 0.5 ||
		s.ACPSessions == nil || *s.ACPSessions != 2 {
		t.Fatalf("bad telemetry: %+v", s)
	}
}

func TestHealthLegacyBackendStillParksAsStaleTelemetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"name":"old","sessions":3,"mem_total_mb":0,"mem_avail_mb":null,"load1":0.7}`))
	}))
	defer srv.Close()
	h := New(Backend{Name: "old", URL: srv.URL, Token: "x"}).Health(context.Background())
	if h.ErrText != "" || !h.OK || h.Telemetry == nil {
		t.Fatalf("legacy health compatibility broken: %+v", h)
	}
	if h.Telemetry.Source != telemetry.SourceLegacy {
		t.Fatalf("source=%q want legacy", h.Telemetry.Source)
	}
	if h.Telemetry.MemTotalMB != nil || h.Telemetry.MemAvailMB != nil {
		t.Fatalf("legacy missing memory must be nil: %+v", h.Telemetry)
	}
}
