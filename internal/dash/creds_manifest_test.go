package dash

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

func testManifestDashPEM(t *testing.T) string {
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

func setupManifestBrokerDash(t *testing.T, upstreamURL string) (c *Collector, sock, brokerDir, dashDir string, ks *credbroker.KeyStore, cleanup func()) {
	t.Helper()
	brokerDir = t.TempDir()
	dbPath := filepath.Join(brokerDir, "bridge.db")
	keyPath := filepath.Join(brokerDir, "keys.json")
	masterPath := filepath.Join(brokerDir, "master.key")
	if err := credbroker.GenerateKeyMaster(masterPath); err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(masterPath)
	if err != nil {
		t.Fatal(err)
	}
	sink := credevents.OpenSink(credevents.Options{Path: dbPath, Spool: filepath.Join(brokerDir, "spool.jsonl")})
	ks, err = credbroker.OpenKeyStoreWithOptions(keyPath, master, nil, credbroker.KeyStoreOptions{
		DB: credevents.NewBrokerSecretStore(sink), Source: "db",
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := credbroker.OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := credbroker.OpenAuditLog(filepath.Join(brokerDir, "broker-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(credevents.NewBrokerAuditSink(sink))
	srv := credbroker.NewServer(store, audit, map[string]credbroker.Entry{})
	srv.SetKeyStore(ks)
	if upstreamURL != "" {
		if err := srv.EnableManifestWindow(upstreamURL); err != nil {
			t.Fatal(err)
		}
	}
	sock = filepath.Join(testSocketDir(t, "b-dash-manifest-"), "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.AdminHandler()}
	go func() { _ = hs.Serve(ln) }()

	dashDir = t.TempDir()
	st, err := NewAdminStore(filepath.Join(dashDir, "admins.json"), filepath.Join(dashDir, "dash-audit.jsonl"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUser("admin", "apw", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUser("view", "vpw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	rt := loadRouter(t, "")
	c = New(rt, Config{AdminStore: st, CredsBrokerSocket: sock, CredsDBPath: dbPath})
	cleanup = func() {
		_ = hs.Close()
		_ = ln.Close()
		_ = sink.Close()
	}
	return c, sock, brokerDir, dashDir, ks, cleanup
}

func TestCredsManifestWindowDisabledByDefault(t *testing.T) {
	c, _, _, _, _, _ := setupBrokerDash(t)
	h := c.Handler("")
	w := doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("creds list status=%d body=%s", w.Code, w.Body.String())
	}
	var view credsView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.ManifestWindow {
		t.Fatal("manifest_window defaulted to true")
	}
	w = doReq(h, "POST", "/api/creds/manifest/start", "admin", "apw", "{}")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("start with feature off status=%d body=%s, want 503", w.Code, w.Body.String())
	}
	if !strings.Contains(Page, `id="credManifestBtn"`) {
		t.Fatal("page missing single manifest button")
	}
}

func TestCredsManifestWindowSingleButtonTwoClicks(t *testing.T) {
	pemText := testManifestDashPEM(t)
	var hits int32
	var sawAuth atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/mock-code/conversions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 654321, "slug": "bridge-dash-app", "name": "bridge-dash-app",
			"pem": pemText, "html_url": "https://github.com/apps/bridge-dash-app",
		})
	}))
	defer upstream.Close()

	c, _, brokerDir, dashDir, ks, cleanup := setupManifestBrokerDash(t, upstream.URL)
	t.Cleanup(cleanup)
	h := c.Handler("")

	// Viewer cannot list or start.
	if w := doReq(h, "GET", "/api/creds", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer list status=%d, want 403", w.Code)
	}
	if w := doReq(h, "POST", "/api/creds/manifest/start", "view", "vpw", "{}"); w.Code != http.StatusForbidden {
		t.Fatalf("viewer start status=%d, want 403", w.Code)
	}
	// Start requires the dash CSRF header.
	req := httptest.NewRequest(http.MethodPost, "/api/creds/manifest/start", strings.NewReader("{}"))
	req.SetBasicAuth("admin", "apw")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("start without X-Bridge-Dash status=%d, want 403", rr.Code)
	}

	w := doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("admin list status=%d body=%s", w.Code, w.Body.String())
	}
	var view credsView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.ManifestWindow {
		t.Fatalf("manifest_window=false, body=%s", w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(pemText)) || bytes.Contains(w.Body.Bytes(), []byte("PRIVATE KEY")) {
		t.Fatal("creds list leaked private key")
	}

	// Click 1: dash button asks the broker-enabled wizard for the manifest and
	// the browser form action. Nothing is converted yet.
	w = doReq(h, "POST", "/api/creds/manifest/start", "admin", "apw", "{}")
	if w.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", w.Code, w.Body.String())
	}
	var start struct {
		OK       bool   `json:"ok"`
		Action   string `json:"action"`
		State    string `json:"state"`
		Manifest struct {
			Name               string            `json:"name"`
			URL                string            `json:"url"`
			RedirectURL        string            `json:"redirect_url"`
			Public             bool              `json:"public"`
			DefaultPermissions map[string]string `json:"default_permissions"`
			DefaultEvents      []string          `json:"default_events"`
		} `json:"manifest"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &start); err != nil || !start.OK {
		t.Fatalf("start response bad: %s err=%v", w.Body.String(), err)
	}
	if start.State == "" || !strings.Contains(start.Action, "https://github.com/settings/apps/new?state="+url.QueryEscape(start.State)) {
		t.Fatalf("start action/state = %q / %q", start.Action, start.State)
	}
	if start.Manifest.Name == "" || !strings.HasSuffix(start.Manifest.RedirectURL, "/api/creds/manifest/callback") {
		t.Fatalf("manifest payload = %+v", start.Manifest)
	}
	if hits != 0 {
		t.Fatalf("conversion ran before callback: hits=%d", hits)
	}

	// Viewer cannot redeem the state.
	w = doReq(h, "GET", "/api/creds/manifest/callback?code=mock-code&state="+url.QueryEscape(start.State)+"&format=json", "view", "vpw", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("viewer callback status=%d body=%s, want 403", w.Code, w.Body.String())
	}
	if hits != 0 {
		t.Fatalf("viewer callback triggered conversion: hits=%d", hits)
	}

	// Click 2: GitHub redirects back with code+state; dash asks the broker to
	// convert and store, then returns the browser to the same dash window.
	w = doReq(h, "GET", "/api/creds/manifest/callback?code=mock-code&state="+url.QueryEscape(start.State), "admin", "apw", "")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("callback status=%d body=%s, want 303", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	decodedLoc, _ := url.QueryUnescape(loc)
	if !strings.Contains(loc, "creds_manifest=ok") || !strings.Contains(decodedLoc, "git_app/bridge-dash-app") {
		t.Fatalf("callback Location=%q", loc)
	}
	if bytes.Contains(w.Body.Bytes(), []byte(pemText)) || bytes.Contains(w.Body.Bytes(), []byte("PRIVATE KEY")) {
		t.Fatal("callback leaked private key")
	}
	if hits != 1 || sawAuth.Load() {
		t.Fatalf("upstream hits=%d sawAuth=%v, want 1/false", hits, sawAuth.Load())
	}
	entry, err := ks.Get("git_app/bridge-dash-app")
	if err != nil {
		t.Fatalf("stored entry missing: %v", err)
	}
	if entry.Kind != credbroker.KindGitApp || entry.AppID != 654321 || entry.Username != "654321" {
		t.Fatalf("stored entry metadata = %+v", entry)
	}
	got, err := ks.ResolveEntrySecret("git_app/bridge-dash-app")
	if err != nil || got != pemText {
		t.Fatalf("resolve stored secret: match=%v err=%v", got == pemText, err)
	}

	// Replay is refused and does not call upstream again.
	w = doReq(h, "GET", "/api/creds/manifest/callback?code=mock-code&state="+url.QueryEscape(start.State)+"&format=json", "admin", "apw", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("replayed callback status=%d body=%s, want 400", w.Code, w.Body.String())
	}
	if hits != 1 {
		t.Fatalf("replayed callback called upstream: hits=%d", hits)
	}

	// Dash list shows metadata only, no private key material.
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte("git_app/bridge-dash-app")) ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"app_id":654321`)) {
		t.Fatalf("post-conversion list = %s", w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(pemText)) || bytes.Contains(w.Body.Bytes(), []byte("PRIVATE KEY")) {
		t.Fatal("post-conversion list leaked private key")
	}

	// No plaintext key in either process's files.
	for _, root := range []string{brokerDir, dashDir} {
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil
			}
			if bytes.Contains(raw, []byte(pemText)) || bytes.Contains(raw, []byte("BEGIN RSA PRIVATE KEY")) {
				t.Fatalf("plaintext private key found in %s", path)
			}
			return nil
		})
	}

	// Page wires the single button to the start endpoint and posts the
	// manifest form in the same window.
	for _, needle := range []string{
		`id="credManifestBtn"`,
		`api/creds/manifest/start`,
		`inp.name='manifest'`,
		`f.submit()`,
	} {
		if !strings.Contains(Page, needle) {
			t.Fatalf("page missing manifest wiring %q", needle)
		}
	}
}
