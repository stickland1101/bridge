package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

func TestValidateLaneqHealthListenLoopbackOnly(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1:8790",
		"127.0.0.2:8790",
		"localhost:8790",
		"[::1]:8790",
	} {
		if err := validateLaneqHealthListen(addr); err != nil {
			t.Errorf("validateLaneqHealthListen(%q) = %v, want nil", addr, err)
		}
	}
	for _, addr := range []string{
		"",
		":8790",
		"0.0.0.0:8790",
		"[::]:8790",
		"192.0.2.1:8790",
		"example.com:8790",
		"127.0.0.1",
	} {
		if err := validateLaneqHealthListen(addr); err == nil {
			t.Errorf("validateLaneqHealthListen(%q) = nil, want non-loopback error", addr)
		}
	}
}

func TestLaneqHealthHandlerLifecycle(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	h := newLaneqHealthState(3 * time.Second)
	h.started = now
	h.nowFn = func() time.Time { return now }
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()

	get := func() (int, map[string]any, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var payload map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			t.Fatalf("decode healthz: %v", err)
		}
		var raw strings.Builder
		if err := json.NewEncoder(&raw).Encode(payload); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, payload, raw.String()
	}

	// The health listener must not report ready before the serve loop starts.
	code, payload, _ := get()
	if code != http.StatusServiceUnavailable || payload["ok"] != false || payload["loop_started"] != false {
		t.Fatalf("pre-loop health = %d %v, want 503 loop_started=false", code, payload)
	}

	h.MarkLoopStarted()
	code, payload, _ = get()
	if code != http.StatusOK || payload["ok"] != true || payload["loop_started"] != true {
		t.Fatalf("loop-started health = %d %v, want 200 loop_started=true", code, payload)
	}
	if payload["role"] != "laneq-serve" || payload["pid"] == nil {
		t.Fatalf("health missing role/pid: %v", payload)
	}

	now = now.Add(time.Second)
	h.Observe(lanequeue.TickResult{Paused: true}, nil)
	code, payload, _ = get()
	if code != http.StatusOK || payload["ticks"] != float64(1) || payload["paused"] != true ||
		payload["last_tick_ms"] != float64(now.UnixMilli()) || payload["consecutive_errors"] != float64(0) {
		t.Fatalf("after successful tick = %d %v", code, payload)
	}

	// A failed tick keeps the loop healthy but marks it degraded; error text
	// (which may contain paths/details) must never be exposed on /healthz.
	now = now.Add(time.Second)
	h.Observe(lanequeue.TickResult{}, errors.New("sensitive internal error detail"))
	code, payload, raw := get()
	if code != http.StatusOK || payload["ok"] != true || payload["degraded"] != true ||
		payload["consecutive_errors"] != float64(1) || payload["ticks"] != float64(2) {
		t.Fatalf("after failed tick = %d %v", code, payload)
	}
	if strings.Contains(raw, "sensitive") {
		t.Fatalf("health leaked tick error detail: %s", raw)
	}

	// Stale loop: no completed tick for longer than the liveness window.
	now = now.Add(10 * time.Minute)
	code, payload, _ = get()
	if code != http.StatusServiceUnavailable || payload["ok"] != false || payload["degraded"] != true {
		t.Fatalf("stale health = %d %v, want 503", code, payload)
	}

	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodGet, "/", http.StatusNotFound},
		{http.MethodGet, "/dispatch", http.StatusNotFound},
	} {
		req, err := http.NewRequest(tc.method, srv.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}
}
