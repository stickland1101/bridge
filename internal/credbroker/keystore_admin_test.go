package credbroker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestKeystoreProbeAIModels(t *testing.T) {
	f := newKeyFixture(t)
	const secret = "sk-probe-placeholder-0001"
	var gotPath, gotAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
			map[string]any{"id": "gpt-4o"},
			map[string]any{"id": "gpt-4o-mini"},
			map[string]any{"id": "text-embedding-3-small"},
		}})
	}))
	t.Cleanup(up.Close)
	if _, err := f.ks.Put("admin", KeyInput{
		Name: "cloud/instabox", Kind: KindAI, Upstream: up.URL, Secret: secret,
		Policy: KeyPolicy{Models: []string{"gpt-4o*"}},
	}, false); err != nil {
		t.Fatalf("put: %v", err)
	}
	srv := NewServer(nil, nil, nil)
	srv.SetKeyStore(f.ks)
	w := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(w, httptest.NewRequest(http.MethodPost,
		"/v1/keystore/probe", strings.NewReader(`{"name":"cloud/instabox"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("probe status=%d body=%s", w.Code, w.Body.String())
	}
	var out keystoreProbeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK || out.UpstreamStatus != http.StatusOK {
		t.Fatalf("probe result = %+v", out)
	}
	if got := strings.Join(out.Models, ","); got != "gpt-4o,gpt-4o-mini" {
		t.Fatalf("models = %q, want policy-filtered gpt-4o,gpt-4o-mini", got)
	}
	if gotPath != "/v1/models" || gotAuth != "Bearer "+secret {
		t.Fatalf("upstream got path=%q auth=%q", gotPath, gotAuth)
	}
	if strings.Contains(w.Body.String(), secret) {
		t.Fatal("probe response leaked the credential value")
	}
}

func TestKeystoreProbeRefusesNonAIEntry(t *testing.T) {
	f := newKeyFixture(t)
	if _, err := f.ks.Put("admin", KeyInput{
		Name: "git/x", Kind: KindGit, Upstream: "https://github.com", Secret: "ghs_probe_placeholder",
	}, false); err != nil {
		t.Fatalf("put: %v", err)
	}
	srv := NewServer(nil, nil, nil)
	srv.SetKeyStore(f.ks)
	w := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(w, httptest.NewRequest(http.MethodPost,
		"/v1/keystore/probe", strings.NewReader(`{"name":"git/x"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("non-ai probe status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "ghs_probe_placeholder") {
		t.Fatal("probe response leaked the credential value")
	}
}
