package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestPlacementClientBindsPreparationAndSession(t *testing.T) {
	for _, direct := range []bool{true, false} {
		t.Run(fmt.Sprintf("direct=%t", direct), func(t *testing.T) {
			var mu sync.Mutex
			pins := map[string]bool{}
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				key := req.Header.Get("X-Bridge-Sticky")
				calls = append(calls, req.URL.Path)
				if req.URL.Path == "/v1/health" && key != "" {
					pins[key] = true
				}
				if !pins[key] {
					t.Error("request did not use the key from placement health")
					http.Error(w, "wrong lease", http.StatusServiceUnavailable)
					return
				}
				switch req.URL.Path {
				case "/v1/health":
					_ = json.NewEncoder(w).Encode(client.Health{OK: true, RuntimeID: "generation-a"})
				case "/v1/exec":
					_, _ = fmt.Fprintln(w, `{"t":"exit","code":0}`)
				case "/v1/fs/put":
					w.WriteHeader(http.StatusOK)
				case "/v1/session":
					upgrader := websocket.Upgrader{}
					if conn, err := upgrader.Upgrade(w, req, nil); err == nil {
						_ = conn.Close()
					}
				default:
					t.Errorf("unexpected request %s", req.URL.Path)
				}
			}))
			defer srv.Close()
			dir := t.TempDir()
			port := srv.Listener.Addr().(*net.TCPAddr).Port
			writePolicy(t, dir, "colab-a", port)
			proxyURL := "http://127.0.0.1:1"
			if !direct {
				writePolicy(t, dir, "colab-b", port) // no trustworthy direct route
				proxyURL = srv.URL
			}
			r := &acpRunner{f: &acpFlags{cfgPath: filepath.Join(dir, "backends.json")}}
			target := preflight.Target{
				Backend: client.Backend{Name: "colab", URL: proxyURL, FallbackURL: "http://127.0.0.1:2"},
				Lease:   sched.ColabLease{Backend: "colab-a", ID: "generation-a"},
			}
			ctx := context.Background()
			c, err := r.placementClient(ctx, &target)
			if err != nil || c.B.URL != srv.URL || c.B.FallbackURL != "" {
				t.Fatalf("placement: %v", err)
			}
			for range 2 { // checkout and credential refresh
				if code, err := c.Exec(ctx, client.ExecReq{Argv: []string{"true"}}, nil); err != nil || code != 0 {
					t.Fatalf("Exec: %d %v", code, err)
				}
			}
			for range 2 { // workspace and env file transfers use the same path
				if err := c.PutTar(ctx, "/tmp", bytes.NewReader([]byte("data"))); err != nil {
					t.Fatal(err)
				}
			}
			conn, err := c.SessionResumableTraced(ctx, "/tmp", []string{"true"}, "trace")
			if err != nil {
				t.Fatal(err)
			}
			_ = conn.Close()
			// A retry gets a new pin; a successful health on the wrong runtime
			// must not be treated as permission to prepare that runtime.
			target.Lease.ID = "generation-b"
			if c2, err := r.placementClient(ctx, &target); err == nil || c2.StickyTrace == c.StickyTrace {
				t.Fatalf("retry accepted wrong runtime or reused the old pin: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(pins) != 2 || len(calls) != 7 {
				t.Fatalf("unexpected requests: %v (%d pins)", calls, len(pins))
			}
		})
	}
}
