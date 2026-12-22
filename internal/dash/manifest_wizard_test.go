package dash

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

func TestCredsManifestStartSingleButtonFlow(t *testing.T) {
	c, _, _, _, _, _ := setupBrokerDash(t)
	h := c.Handler("")
	w := doReq(h, "GET", "/api/creds/manifest/start", "admin", "apw", "")
	if w.Code == http.StatusOK {
		t.Fatalf("manifest start accepted GET: %s", w.Body.String())
	}
	w = doReq(h, "POST", "/api/creds/manifest/start", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("manifest start status=%d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		OK       bool           `json:"ok"`
		Action   string         `json:"action"`
		State    string         `json:"state"`
		Manifest map[string]any `json:"manifest"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || !out.OK {
		t.Fatalf("manifest start response=%s err=%v", w.Body.String(), err)
	}
	if !strings.HasPrefix(out.Action, "https://github.com/settings/apps/new") || out.State == "" || out.Manifest == nil {
		t.Fatalf("manifest start fields action=%q state=%q manifest=%v", out.Action, out.State, out.Manifest)
	}
	if _, ok := out.Manifest["redirect_url"]; !ok {
		t.Fatalf("manifest missing redirect_url: %v", out.Manifest)
	}
}

func TestCredsManifestCallbackRejectsUnknownState(t *testing.T) {
	c, _, _, _, _, _ := setupBrokerDash(t)
	h := c.Handler("")
	w := doReq(h, "GET", "/api/creds/manifest/callback?code=abc&state=unknown-state", "admin", "apw", "")
	if w.Code == http.StatusOK {
		t.Fatalf("unknown manifest state accepted: %s", w.Body.String())
	}
}

func manifestDashTestPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der := x509.MarshalPKCS1PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))
}

func TestCredsManifestDashboardFullFlow(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	keyPath := filepath.Join(dir, "keys.json")
	auditPath := filepath.Join(dir, "broker-audit.jsonl")
	masterPath := filepath.Join(dir, "master.key")
	if err := credbroker.GenerateKeyMaster(masterPath); err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(masterPath)
	if err != nil {
		t.Fatal(err)
	}
	sink := credevents.OpenSink(credevents.Options{Path: dbPath, Spool: filepath.Join(dir, "spool.jsonl")})
	t.Cleanup(func() { _ = sink.Close() })
	ks, err := credbroker.OpenKeyStoreWithOptions(keyPath, master, nil, credbroker.KeyStoreOptions{
		DB: credevents.NewBrokerSecretStore(sink), Source: "db",
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := credbroker.OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(credevents.NewBrokerAuditSink(sink))
	brokerSrv := credbroker.NewServer(store, audit, map[string]credbroker.Entry{})
	brokerSrv.SetKeyStore(ks)

	pemKey := manifestDashTestPEM(t)
	var hits atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/code-123/conversions" {
			t.Errorf("mock conversion got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("mock conversion got Authorization header")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 424242, "pem": pemKey})
	}))
	defer mock.Close()
	if err := brokerSrv.EnableManifestWizard(mock.URL, ""); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(testSocketDir(t, "b-manifest-dash-"), "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: brokerSrv.AdminHandler()}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close(); _ = ln.Close() })

	adminStore, err := NewAdminStore(filepath.Join(dir, "admins.json"), filepath.Join(dir, "dash-audit.jsonl"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := adminStore.UpsertUser("admin", "apw", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := adminStore.UpsertUser("view", "vpw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	c := New(loadRouter(t, ""), Config{AdminStore: adminStore, CredsBrokerSocket: sock, CredsDBPath: dbPath})
	h := c.Handler("")

	// One button: a single POST allocates state and returns the manifest form.
	w := doReq(h, "POST", "/api/creds/manifest/start", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("manifest start status=%d body=%s", w.Code, w.Body.String())
	}
	var start struct {
		OK    bool   `json:"ok"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &start); err != nil || !start.OK || start.State == "" {
		t.Fatalf("manifest start body=%s err=%v", w.Body.String(), err)
	}

	// GitHub redirects back with GET code+state; no CSRF header is available
	// on a cross-site redirect, so the admin role check alone guards it.
	req := httptest.NewRequest(http.MethodGet, "/api/creds/manifest/callback?code=code-123&state="+start.State, nil)
	req.SetBasicAuth("admin", "apw")
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/#creds" {
		t.Fatalf("manifest callback status=%d location=%q body=%s", rr.Code, rr.Header().Get("Location"), rr.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("mock conversion hits=%d want 1", hits.Load())
	}
	if strings.Contains(rr.Body.String(), "BEGIN RSA PRIVATE KEY") {
		t.Fatal("callback response leaked private key")
	}
	got, err := ks.ResolveEntrySecret(credbroker.DefaultManifestEntryName)
	if err != nil || got != pemKey {
		t.Fatalf("stored secret mismatch err=%v same=%v", err, got == pemKey)
	}
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"app_id":424242`) || !strings.Contains(w.Body.String(), `"kind":"git_app"`) {
		t.Fatalf("creds list missing converted entry status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "BEGIN RSA PRIVATE KEY") || strings.Contains(w.Body.String(), pemKey) {
		t.Fatal("creds list leaked private key")
	}

	// State is single-use: replaying the callback fails without another mint.
	req2 := httptest.NewRequest(http.MethodGet, "/api/creds/manifest/callback?code=code-123&state="+start.State, nil)
	req2.SetBasicAuth("admin", "apw")
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusBadRequest || hits.Load() != 1 {
		t.Fatalf("replayed callback status=%d hits=%d", rr2.Code, hits.Load())
	}

	// Viewer cannot start or complete the wizard.
	if w := doReq(h, "POST", "/api/creds/manifest/start", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer start status=%d want 403", w.Code)
	}

	for _, path := range []string{keyPath, auditPath} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "BEGIN RSA PRIVATE KEY") || strings.Contains(string(raw), base64.StdEncoding.EncodeToString([]byte(pemKey))) {
			t.Fatalf("%s persisted plaintext private key", filepath.Base(path))
		}
	}
}
