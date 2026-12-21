package dash

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// CRED-BROKER-HEALTHZ: the dashboard SPA catch-all must not answer healthz
// paths with HTML 200; liveness is a small JSON object.
func TestDashHealthzIsJSONNotSPA(t *testing.T) {
	h := New(nil, Config{}).Handler("")
	for _, path := range []string{"/healthz", "/healthz/", "/dash/healthz", "/dash/healthz/"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = HTTP %d %q, want 200", path, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("%s Content-Type = %q, want application/json", path, ct)
		}
		var body struct {
			OK bool `json:"ok"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s body %q is not JSON: %v", path, rec.Body.String(), err)
		}
		if !body.OK {
			t.Fatalf("%s body = %q, want ok=true", path, rec.Body.String())
		}
	}
	// The root page remains the SPA HTML document.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<!doctype html>") {
		t.Fatalf("/ = HTTP %d, want SPA HTML", rec.Code)
	}
}
