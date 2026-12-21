// Command cred-api-mock is a test-only generic API upstream used by the Stage3
// backtest. It plays the role of a third-party API (Stripe-like): it holds the
// "real" upstream credentials (passed by flags, placeholders in every test),
// refuses any request that does not present all of them, and reports what it
// actually received — booleans only, never a header value — so the evidence
// files can prove that the broker injected the upstream credential and that the
// lane's capability never arrived.
//
// It is not a production component and is never wired into a deployment: the
// real upstream stays whatever the operator configures, and the real credential
// is injected by the broker from a broker-side entry only.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

type report struct {
	Hits            int64  `json:"hits"`
	Denied          int64  `json:"denied"`
	LastMethod      string `json:"last_method"`
	LastPath        string `json:"last_path"`
	LastQuery       string `json:"last_query"`
	SawAuth         bool   `json:"saw_expected_authorization"`
	SawAPIKey       bool   `json:"saw_expected_api_key"`
	SawCookie       bool   `json:"saw_expected_cookie"`
	SawBearerCap    bool   `json:"saw_capability_shaped_bearer"`
	SawLaneCookie   bool   `json:"saw_lane_cookie"`
	SawLaneHeader   bool   `json:"saw_bridge_lane_header"`
	LastContentType string `json:"last_content_type"`
	LastBodyBytes   int    `json:"last_body_bytes"`
}

type server struct {
	auth   string // expected Authorization header value ("Bearer <placeholder>")
	apiKey string // expected X-Api-Key header value (placeholder)
	cookie string // expected Cookie header value ("session=<placeholder>")

	mu   sync.Mutex
	last report
	hits int64
	den  int64
}

func main() {
	addr := flag.String("addr", "127.0.0.1:18898", "listen address (loopback only)")
	auth := flag.String("auth", "", "expected Authorization value, e.g. 'Bearer placeholder' (required)")
	apiKey := flag.String("api-key", "", "expected X-Api-Key value (optional placeholder)")
	cookie := flag.String("cookie", "", "expected Cookie value (optional placeholder)")
	flag.Parse()

	if strings.TrimSpace(*auth) == "" {
		fmt.Fprintln(os.Stderr, "cred-api-mock: -auth is required (use a test placeholder, never a real credential)")
		os.Exit(2)
	}
	if !strings.HasPrefix(*addr, "127.0.0.1:") && !strings.HasPrefix(*addr, "localhost:") {
		fmt.Fprintln(os.Stderr, "cred-api-mock: -addr must be loopback")
		os.Exit(2)
	}

	s := &server{auth: *auth, apiKey: *apiKey, cookie: *cookie}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	})
	mux.HandleFunc("/__report", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		rep := s.last
		s.mu.Unlock()
		rep.Hits = atomic.LoadInt64(&s.hits)
		rep.Denied = atomic.LoadInt64(&s.den)
		writeJSON(w, http.StatusOK, rep)
	})
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&s.hits, 1)
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))

		authOK := r.Header.Get("Authorization") == s.auth
		keyOK := s.apiKey == "" || r.Header.Get("X-Api-Key") == s.apiKey
		cookieOK := s.cookie == "" || r.Header.Get("Cookie") == s.cookie

		s.mu.Lock()
		s.last = report{
			LastMethod:      r.Method,
			LastPath:        r.URL.Path,
			LastQuery:       r.URL.RawQuery,
			SawAuth:         authOK,
			SawAPIKey:       keyOK,
			SawCookie:       cookieOK,
			SawBearerCap:    strings.HasPrefix(r.Header.Get("Authorization"), "Bearer cba_"),
			SawLaneCookie:   strings.Contains(r.Header.Get("Cookie"), "lane_session"),
			SawLaneHeader:   r.Header.Get("X-Bridge-Lane") != "",
			LastContentType: r.Header.Get("Content-Type"),
			LastBodyBytes:   len(body),
		}
		s.mu.Unlock()

		if !authOK || !keyOK || !cookieOK {
			atomic.AddInt64(&s.den, 1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad-upstream-credentials"}`))
			return
		}
		if r.URL.Path == "/v1/redirect" {
			// Used by the backtest to prove the broker does not walk off the
			// whitelist: -to is only ever a test URL.
			if to := r.URL.Query().Get("to"); to != "" {
				w.Header().Set("Location", to)
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		w.Header().Set("Set-Cookie", "upstream_session=must-not-reach-lane")
		w.Header().Set("WWW-Authenticate", `Basic realm="upstream"`)
		w.Header().Set("X-Upstream-Id", "cred-api-mock")
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "method": r.Method, "path": r.URL.Path,
			"query": r.URL.RawQuery, "body_bytes": len(body),
			"authenticated": true,
		})
	})
	if err := http.ListenAndServe(*addr, mux); err != nil {
		log.Fatalf("cred-api-mock: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
