package laneqsink

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthExposesModeAndPaused(t *testing.T) {
	e := newTestEnv(t)
	for _, paused := range []bool{false, true} {
		cfg := e.config("shadow")
		cfg.Paused = paused
		svc, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(svc)
		resp, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		var got struct {
			Detail string `json:"detail"`
			Mode   string `json:"mode"`
			Paused *bool  `json:"paused"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			resp.Body.Close()
			srv.Close()
			t.Fatal(err)
		}
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != http.StatusOK || got.Detail != "ok mode=shadow" || got.Mode != "shadow" {
			t.Fatalf("paused=%v status=%d body=%+v", paused, resp.StatusCode, got)
		}
		if got.Paused == nil || *got.Paused != paused {
			t.Fatalf("paused=%v health paused=%v (must be explicit bool)", paused, got.Paused)
		}
	}
}
