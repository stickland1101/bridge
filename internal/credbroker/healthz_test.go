package credbroker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// CRED-BROKER-HEALTHZ: broker liveness is JSON on both planes, never SPA HTML.
func TestHealthzJSONLiveness(t *testing.T) {
	srv := &Server{}
	for _, tc := range []struct {
		name string
		h    http.Handler
		path string
	}{
		{"data bare", srv.DataHandler(), "/healthz"},
		{"data prefixed", srv.DataHandler(), DataPathPrefix + "/healthz"},
		{"admin bare", srv.AdminHandler(), "/healthz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = HTTP %d %q, want 200", tc.path, rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("%s Content-Type = %q, want application/json", tc.path, ct)
			}
			var body struct {
				OK bool `json:"ok"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.OK {
				t.Fatalf("%s body = %q (err=%v), want JSON ok=true", tc.path, rec.Body.String(), err)
			}
		})
	}
	// Trailing slash is not a health route and must not fall into any SPA.
	rec := httptest.NewRecorder()
	srv.DataHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/", nil))
	if rec.Code != http.StatusNotFound || strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
		t.Fatalf("/healthz/ = HTTP %d %q, want 404 non-HTML", rec.Code, rec.Body.String())
	}
}
