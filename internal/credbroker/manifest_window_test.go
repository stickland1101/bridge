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
	"sync/atomic"
	"testing"
)

func testManifestKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
}

func TestManifestWindowDisabledByDefault(t *testing.T) {
	f := newKeyFixture(t)
	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, f.ks.audit, nil)
	srv.SetKeyStore(f.ks)

	for name, h := range map[string]http.Handler{"admin": srv.AdminHandler(), "data": srv.DataHandler()} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/app-manifests/code/conversions", strings.NewReader(`{}`))
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s plane manifest route status=%d, want 404 body=%s", name, rec.Code, rec.Body.String())
		}
	}
	// Keystore list advertises the feature as off; no route was registered.
	rec := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/keystore/list", nil))
	var list struct {
		OK             bool `json:"ok"`
		ManifestWindow bool `json:"manifest_window"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || !list.OK {
		t.Fatalf("list response bad: %s err=%v", rec.Body.String(), err)
	}
	if list.ManifestWindow {
		t.Fatal("manifest_window defaulted to true")
	}
}

func TestManifestWindowConfigValidation(t *testing.T) {
	base := func() *Config {
		return &Config{
			AdminSocket: filepath.Join(shortSocketDir(t), "admin.sock"),
			StateDir:    t.TempDir(),
		}
	}
	c := base()
	c.ManifestWindow = true
	if err := c.Validate(); err == nil {
		t.Fatal("manifest_window without keystore was accepted")
	}
	c = base()
	c.Keystore = true
	c.KeyFile = "/tmp/master.key"
	c.ManifestWindow = true
	c.GitHubAPIBase = "http://example.com"
	if err := c.Validate(); err == nil {
		t.Fatal("non-loopback plain-http github_api_base was accepted")
	}
	c = base()
	c.Keystore = true
	c.KeyFile = "/tmp/master.key"
	c.ManifestWindow = true
	c.GitHubAPIBase = "https://api.github.com"
	if err := c.Validate(); err != nil {
		t.Fatalf("valid manifest_window config rejected: %v", err)
	}
}

func TestManifestConversionStoresGitAppWithoutPlaintext(t *testing.T) {
	f := newKeyFixture(t)
	pemText := testManifestKeyPEM(t)
	var hits int32
	var sawAuth atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/one-time-code/conversions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 123456, "slug": "bridge-test-app", "name": "bridge-test-app",
			"pem": pemText, "html_url": "https://github.com/apps/bridge-test-app",
		})
	}))
	defer upstream.Close()

	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, f.ks.audit, nil)
	srv.SetKeyStore(f.ks)
	if err := srv.EnableManifestWindow(upstream.URL); err != nil {
		t.Fatalf("EnableManifestWindow: %v", err)
	}
	admin := srv.AdminHandler()
	data := srv.DataHandler()

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		admin.ServeHTTP(rec, req)
		return rec
	}
	rec := post("/app-manifests/one-time-code/conversions", `{"actor":"admin"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("conversion status=%d body=%s", rec.Code, rec.Body.String())
	}
	if hits != 1 || sawAuth.Load() {
		t.Fatalf("upstream hits=%d sawAuth=%v, want 1/false", hits, sawAuth.Load())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte(pemText)) ||
		bytes.Contains(rec.Body.Bytes(), []byte("PRIVATE KEY")) ||
		bytes.Contains(rec.Body.Bytes(), []byte(`"pem"`)) {
		t.Fatalf("conversion response echoed private key material: %s", rec.Body.String())
	}
	var out struct {
		OK    bool     `json:"ok"`
		AppID int64    `json:"app_id"`
		Entry KeyEntry `json:"entry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK {
		t.Fatalf("conversion response bad: %s err=%v", rec.Body.String(), err)
	}
	if out.AppID != 123456 || out.Entry.AppID != 123456 || out.Entry.Kind != KindGitApp ||
		out.Entry.Name != "git_app/bridge-test-app" || out.Entry.Username != "123456" {
		t.Fatalf("conversion metadata = %+v app_id=%d", out.Entry, out.AppID)
	}
	got, err := f.ks.ResolveEntrySecret("git_app/bridge-test-app")
	if err != nil || got != pemText {
		t.Fatalf("resolve stored git_app secret: match=%v err=%v", got == pemText, err)
	}
	f.assertNoPlaintext(pemText)
	// Scan every file in the fixture dir, not just keys.json/audit.
	_ = filepath.Walk(f.dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		if bytes.Contains(raw, []byte(pemText)) || bytes.Contains(raw, []byte("BEGIN RSA PRIVATE KEY")) {
			t.Fatalf("plaintext private key found on disk in %s", path)
		}
		return nil
	})
	if bytes.Contains(f.rawAudit(), []byte("one-time-code")) {
		t.Fatal("audit logged the one-time conversion code")
	}

	// Admin list exposes app_id metadata and advertises the enabled feature;
	// the data plane never mounts the route.
	lrec := httptest.NewRecorder()
	admin.ServeHTTP(lrec, httptest.NewRequest(http.MethodGet, "/v1/keystore/list", nil))
	if lrec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", lrec.Code, lrec.Body.String())
	}
	if !bytes.Contains(lrec.Body.Bytes(), []byte(`"app_id":123456`)) ||
		!bytes.Contains(lrec.Body.Bytes(), []byte(`"manifest_window":true`)) ||
		bytes.Contains(lrec.Body.Bytes(), []byte("PRIVATE KEY")) {
		t.Fatalf("list response = %s", lrec.Body.String())
	}
	drec := httptest.NewRecorder()
	dreq := httptest.NewRequest(http.MethodPost, "/app-manifests/one-time-code/conversions", strings.NewReader(`{}`))
	data.ServeHTTP(drec, dreq)
	if drec.Code != http.StatusNotFound {
		t.Fatalf("data plane exposed manifest route status=%d", drec.Code)
	}
}

func TestManifestConversionUpstreamFailureWritesNothing(t *testing.T) {
	f := newKeyFixture(t)
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&hits, 1)
		if n == 1 {
			http.Error(w, "upstream boom", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 7, "slug": "bad-key-app", "pem": "not a private key",
		})
	}))
	defer upstream.Close()

	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, f.ks.audit, nil)
	srv.SetKeyStore(f.ks)
	if err := srv.EnableManifestWindow(upstream.URL); err != nil {
		t.Fatal(err)
	}
	admin := srv.AdminHandler()
	for _, code := range []string{"bad-upstream", "bad-pem"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/app-manifests/"+code+"/conversions", strings.NewReader(`{"actor":"admin"}`))
		admin.ServeHTTP(rec, req)
		if rec.Code < 400 {
			t.Fatalf("%s conversion status=%d, want error body=%s", code, rec.Code, rec.Body.String())
		}
	}
	if hits != 2 {
		t.Fatalf("upstream hits=%d, want 2", hits)
	}
	if entries := f.ks.List(); len(entries) != 0 {
		t.Fatalf("failed conversions wrote entries: %+v", entries)
	}
}
