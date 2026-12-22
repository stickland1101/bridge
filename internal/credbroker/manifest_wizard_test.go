package credbroker

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testAppPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func TestGitAppKeyStoredEncryptedAndResolved(t *testing.T) {
	f := newKeyFixture(t)
	pemKey := testAppPEM(t)
	e, err := f.ks.Put("admin", KeyInput{
		Name: "git/github-app", Kind: "git_app", Username: "x-access-token",
		Upstream: "https://github.com", AppID: 424242, Secret: pemKey,
	}, false)
	if err != nil {
		t.Fatalf("git_app Put: %v", err)
	}
	if e.Kind != "git_app" || e.AppID != 424242 {
		t.Fatalf("entry metadata kind=%q app_id=%d", e.Kind, e.AppID)
	}
	got, err := f.ks.ResolveEntrySecret("git/github-app")
	if err != nil || got != pemKey {
		t.Fatalf("resolve git_app failed err=%v same=%v", err, got == pemKey)
	}
	raw := f.rawKeyFile()
	if strings.Contains(string(raw), pemKey) || strings.Contains(string(raw), "BEGIN RSA PRIVATE KEY") {
		t.Fatal("git_app private key appeared in keys.json")
	}
	audit := f.rawAudit()
	if strings.Contains(string(audit), pemKey) || strings.Contains(string(audit), "BEGIN RSA PRIVATE KEY") {
		t.Fatal("git_app private key appeared in audit")
	}
}

func TestGitAppRejectsNonPEM(t *testing.T) {
	f := newKeyFixture(t)
	if _, err := f.ks.Put("admin", KeyInput{Name: "git/github-app", Kind: "git_app", Secret: "not-a-pem"}, false); err == nil {
		t.Fatal("git_app accepted non-PEM secret")
	}
}

func TestManifestWizardConfigDefaultOffAndValidation(t *testing.T) {
	base := map[string]any{
		"data_addr": "127.0.0.1:18996", "admin_socket": "/tmp/manifest-test-admin.sock",
		"state_dir": "/tmp/manifest-test-state",
	}
	write := func(t *testing.T, m map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(m)
		p := filepath.Join(t.TempDir(), "broker.json")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Flag omitted is off and keeps the base config valid.
	cfg, err := LoadConfig(write(t, base))
	if err != nil {
		t.Fatalf("default config: %v", err)
	}
	if cfg.ManifestWizard {
		t.Fatal("manifest_wizard must default off")
	}
	// Enabled without keystore must fail closed.
	m := map[string]any{"data_addr": base["data_addr"], "admin_socket": base["admin_socket"], "state_dir": base["state_dir"], "manifest_wizard": true}
	if _, err := LoadConfig(write(t, m)); err == nil || !strings.Contains(err.Error(), "manifest_wizard requires keystore") {
		t.Fatalf("manifest_wizard without keystore err=%v", err)
	}
	// Remote manifest API base must be HTTPS.
	m = map[string]any{
		"data_addr": base["data_addr"], "admin_socket": base["admin_socket"], "state_dir": base["state_dir"],
		"keystore": true, "key_file": "/tmp/manifest-test-master.key",
		"manifest_wizard": true, "manifest_api_base": "http://example.com",
	}
	if _, err := LoadConfig(write(t, m)); err == nil || !strings.Contains(err.Error(), "manifest_api_base") {
		t.Fatalf("insecure manifest_api_base err=%v", err)
	}
}

func TestManifestConversionRouteOptInAndSealsKey(t *testing.T) {
	f := newKeyFixture(t)
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, nil, map[string]Entry{})
	srv.SetKeyStore(f.ks)

	call := func(h http.Handler, code string) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"actor": "admin", "code": code})
		req := httptest.NewRequest(http.MethodPost, ManifestWizardPath, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	// Default off: route absent.
	if w := call(srv.AdminHandler(), "code-123"); w.Code != http.StatusNotFound {
		t.Fatalf("disabled manifest route status=%d want 404: %s", w.Code, w.Body.String())
	}

	pemKey := testAppPEM(t)
	var hits int
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/code-123/conversions" {
			t.Errorf("upstream req method=%s path=%s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("manifest conversion sent Authorization header")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 98765, "pem": pemKey, "client_secret": "should-not-be-kept"})
	}))
	defer mock.Close()

	if err := srv.EnableManifestWizard(mock.URL, ""); err != nil {
		t.Fatalf("EnableManifestWizard: %v", err)
	}
	w := call(srv.AdminHandler(), "code-123")
	if w.Code != http.StatusOK {
		t.Fatalf("convert status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), pemKey) || strings.Contains(w.Body.String(), "BEGIN RSA PRIVATE KEY") {
		t.Fatal("conversion HTTP response leaked private key")
	}
	if hits != 1 {
		t.Fatalf("upstream hits=%d want 1", hits)
	}
	got, err := f.ks.ResolveEntrySecret(DefaultManifestEntryName)
	if err != nil || got != pemKey {
		t.Fatalf("sealed key resolve failed err=%v same=%v", err, got == pemKey)
	}
	e, err := f.ks.Get(DefaultManifestEntryName)
	if err != nil || e.Kind != KindGitApp || e.AppID != 98765 {
		t.Fatalf("entry metadata=%+v err=%v", e, err)
	}
	if strings.Contains(string(f.rawKeyFile()), "BEGIN RSA PRIVATE KEY") || strings.Contains(string(f.rawAudit()), "BEGIN RSA PRIVATE KEY") {
		t.Fatal("private key appeared in keys.json or audit log")
	}

	// Data plane never exposes the conversion route (even with admin enabled).
	if w := call(srv.DataHandler(), "code-123"); w.Code != http.StatusNotFound {
		t.Fatalf("data plane manifest route status=%d want 404", w.Code)
	}
	// Arbitrary entry name is not accepted from the request body/query.
	if err := srv.EnableManifestWizard(mock.URL, "git/custom"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"actor": "admin", "code": "code-123", "entry_name": "git/attacker"})
	req := httptest.NewRequest(http.MethodPost, ManifestWizardPath, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("custom configured entry convert status=%d body=%s", rr.Code, rr.Body.String())
	}
	if _, err := f.ks.Get("git/attacker"); err == nil {
		t.Fatal("request-chosen entry_name was written")
	}
	if _, err := f.ks.Get("git/custom"); err != nil {
		t.Fatalf("configured entry git/custom missing: %v", err)
	}
}

func TestManifestConversionUpstreamFailureDoesNotStore(t *testing.T) {
	f := newKeyFixture(t)
	store, _ := OpenStore("")
	srv := NewServer(store, nil, map[string]Entry{})
	srv.SetKeyStore(f.ks)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnprocessableEntity)
	}))
	defer mock.Close()
	if err := srv.EnableManifestWizard(mock.URL, ""); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"actor": "admin", "code": "bad-code"})
	req := httptest.NewRequest(http.MethodPost, ManifestWizardPath, bytes.NewReader(raw))
	rr := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("upstream failure status=%d body=%s", rr.Code, rr.Body.String())
	}
	if len(f.ks.List()) != 0 {
		t.Fatalf("upstream failure stored entries: %+v", f.ks.List())
	}
}
