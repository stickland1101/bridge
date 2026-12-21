package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBearerGuardRejectsMissingAndWrongToken(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	guard, err := newBearerGuard([][]byte{[]byte("right-token")}, next)
	if err != nil {
		t.Fatalf("newBearerGuard: %v", err)
	}
	for name, header := range map[string]string{
		"missing": "",
		"wrong":   "Bearer wrong-token",
		"schema":  "Basic right-token",
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			rec := httptest.NewRecorder()
			guard.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("status = %d, want 401", rec.Code)
			}
		})
	}

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer right-token")
	rec := httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Errorf("authorized status = %d, want 204", rec.Code)
	}
}

func TestBearerGuardHealthzIsUnauthenticated(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	guard, _ := newBearerGuard([][]byte{[]byte("t")}, next)
	rec := httptest.NewRecorder()
	guard.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Errorf("healthz = %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
}

func TestResolveBearerTokensFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bearer")
	if err := os.WriteFile(path, []byte("# comment\nfirst\nsecond\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	tokens, err := resolveBearerTokens("", path)
	if err != nil {
		t.Fatalf("resolveBearerTokens: %v", err)
	}
	if len(tokens) != 2 || string(tokens[0]) != "first" || string(tokens[1]) != "second" {
		t.Errorf("tokens = %q, want [first second]", tokens)
	}
	if _, err := resolveBearerTokens("", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing token file = nil error, want error")
	}
	if _, err := resolveBearerTokens("a", path); err == nil {
		t.Error("inline + file = nil error, want error")
	}
}
