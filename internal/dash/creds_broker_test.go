package dash

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

func startBrokerAdminForDash(t *testing.T) (sock, dbPath, keyPath string, ks *credbroker.KeyStore, sink *credevents.Sink, cleanup func()) {
	t.Helper()
	dir := t.TempDir()
	dbPath = filepath.Join(dir, "bridge.db")
	keyPath = filepath.Join(dir, "keys.json")
	masterPath := filepath.Join(dir, "master.key")
	if err := credbroker.GenerateKeyMaster(masterPath); err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(masterPath)
	if err != nil {
		t.Fatal(err)
	}
	sink = credevents.OpenSink(credevents.Options{Path: dbPath, Spool: filepath.Join(dir, "spool.jsonl")})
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
	audit, err := credbroker.OpenAuditLog(filepath.Join(dir, "broker-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(credevents.NewBrokerAuditSink(sink))
	srv := credbroker.NewServer(store, audit, map[string]credbroker.Entry{})
	srv.SetKeyStore(ks)

	sock = filepath.Join(testSocketDir(t, "b-dash-sock-"), "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.AdminHandler()}
	go func() { _ = hs.Serve(ln) }()
	cleanup = func() {
		_ = hs.Close()
		_ = ln.Close()
		_ = sink.Close()
	}
	return sock, dbPath, keyPath, ks, sink, cleanup
}

func setupBrokerDash(t *testing.T) (*Collector, string, string, string, *credbroker.KeyStore, *credevents.Sink) {
	t.Helper()
	sock, dbPath, keyPath, ks, sink, cleanup := startBrokerAdminForDash(t)
	t.Cleanup(cleanup)
	dir := t.TempDir()
	st, err := NewAdminStore(filepath.Join(dir, "admins.json"), filepath.Join(dir, "dash-audit.jsonl"), "", "")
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
	// Deliberately no CredsKeyFile / CredsStorePath: dash must never hold master.key.
	c := New(rt, Config{AdminStore: st, CredsBrokerSocket: sock, CredsDBPath: dbPath})
	return c, sock, dbPath, keyPath, ks, sink
}

func TestCredsBrokerModeDashWithoutMasterKey(t *testing.T) {
	c, _, dbPath, keyPath, ks, _ := setupBrokerDash(t)
	h := c.Handler("")
	secret1 := "ghs_dashbroker_0123456789abcdef"
	secret2 := "ghs_dashbrokerv2_0123456789abcd"
	secret3 := "ghs_dashbrokerrot_0123456789ab"

	// UI/state flag still shows creds enabled, without exposing socket/path.
	w := doReq(h, "GET", "/api/state", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state status=%d", w.Code)
	}
	var st struct {
		Viewer map[string]any `json:"me"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Viewer["creds_on"] != true {
		t.Fatalf("creds_on = %v, want true", st.Viewer["creds_on"])
	}
	if bytes.Contains(w.Body.Bytes(), []byte(filepath.Dir(keyPath))) {
		t.Fatal("state leaked key path")
	}

	// Auth shape unchanged: viewer forbidden for list and mutation.
	if w := doReq(h, "GET", "/api/creds", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer GET status=%d, want 403", w.Code)
	}
	if w := doReq(h, "POST", "/api/creds", "view", "vpw", credsBody(t, map[string]any{
		"op": "import", "name": "git/x", "kind": "git", "secret": secret1,
	})); w.Code != http.StatusForbidden {
		t.Fatalf("viewer POST status=%d, want 403", w.Code)
	}

	// List initially empty metadata.
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK || bytes.Contains(w.Body.Bytes(), []byte(secret1)) {
		t.Fatalf("initial GET status=%d body=%s", w.Code, w.Body.String())
	}
	var view credsView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || !view.OK || !view.Enabled || len(view.Entries) != 0 {
		t.Fatalf("initial view = %+v err=%v body=%s", view, err, w.Body.String())
	}

	// Import through dash -> broker admin socket (DB write).
	body := credsBody(t, map[string]any{
		"op": "import", "name": "git/brokered", "kind": "git",
		"username": "x-access-token", "upstream": "https://github.com",
		"ops": []string{"fetch"}, "repos": []string{"acme/demo"}, "refs": []string{"refs/heads/fix/*"},
		"rotate_after_days": 90, "secret": secret1,
	})
	w = doReq(h, "POST", "/api/creds", "admin", "apw", body)
	if w.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(secret1)) {
		t.Fatal("import response echoed plaintext")
	}
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status=%d", w.Code)
	}
	if bytes.Contains(w.Body.Bytes(), []byte(secret1)) {
		t.Fatal("list response leaked plaintext")
	}
	lower := string(w.Body.Bytes())
	for _, forbidden := range []string{`"ciphertext"`, `"cipher"`, `"nonce"`, `"data"`} {
		if bytes.Contains([]byte(lower), []byte(forbidden)) {
			t.Fatalf("list response exposes ciphertext field %s: %s", forbidden, lower)
		}
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("git/brokered")) {
		t.Fatalf("list missing entry: %s", w.Body.String())
	}
	// Broker decrypt path holds the value (no export on any HTTP route).
	if got, err := ks.ResolveEntrySecret("git/brokered"); err != nil || got != secret1 {
		t.Fatalf("broker resolve: ok=%v err=%v", got == secret1, err)
	}

	// Duplicate refused; update bumps version and changes stored value.
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", body); w.Code != http.StatusBadRequest {
		t.Fatalf("duplicate import status=%d, want 400", w.Code)
	}
	upd := credsBody(t, map[string]any{
		"op": "update", "name": "git/brokered", "kind": "git",
		"username": "x-access-token", "upstream": "https://github.com",
		"ops": []string{"fetch"}, "repos": []string{"acme/demo"}, "refs": []string{"refs/heads/fix/*"},
		"secret": secret2,
	})
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", upd); w.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", w.Code, w.Body.String())
	}
	if got, err := ks.ResolveEntrySecret("git/brokered"); err != nil || got != secret2 {
		t.Fatalf("resolve after update: ok=%v err=%v", got == secret2, err)
	}
	// Rotate.
	rot := credsBody(t, map[string]any{"op": "rotate", "name": "git/brokered", "secret": secret3})
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", rot); w.Code != http.StatusOK {
		t.Fatalf("rotate status=%d body=%s", w.Code, w.Body.String())
	}
	if got, err := ks.ResolveEntrySecret("git/brokered"); err != nil || got != secret3 {
		t.Fatalf("resolve after rotate: ok=%v err=%v", got == secret3, err)
	}
	// Delete.
	del := credsBody(t, map[string]any{"op": "delete", "name": "git/brokered"})
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", del); w.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := ks.ResolveEntrySecret("git/brokered"); err == nil {
		t.Fatal("entry still resolvable after delete")
	}
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	_ = json.Unmarshal(w.Body.Bytes(), &view)
	if !view.OK || len(view.Entries) != 0 {
		t.Fatalf("list after delete = %s", w.Body.String())
	}

	// DB bytes (including WAL/SHM) contain none of the three fake values, and
	// the cred_secrets row is gone while mutation events remain.
	matches, _ := filepath.Glob(dbPath + "*")
	var blob []byte
	for _, p := range matches {
		b, _ := os.ReadFile(p)
		blob = append(blob, b...)
	}
	for _, sec := range []string{secret1, secret2, secret3} {
		if bytes.Contains(blob, []byte(sec)) {
			t.Fatal("db family bytes contain fake plaintext")
		}
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	var rows, events int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM cred_secrets`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM cred_events WHERE event LIKE 'key.%'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || events < 4 {
		t.Fatalf("post-delete rows=%d keyEvents=%d, want 0 and >=4", rows, events)
	}

	// CSRF guard still applies in broker mode.
	req, _ := http.NewRequest("POST", "/api/creds", bytes.NewReader([]byte(credsBody(t, map[string]any{
		"op": "import", "name": "git/csrf", "kind": "git", "secret": secret1,
	}))))
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("admin", "apw")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code == http.StatusOK {
		t.Fatal("POST without X-Bridge-Dash succeeded")
	}
	_ = context.Background()
	_ = time.Now()
}

func TestCredsBrokerProbeIsMetadataOnly(t *testing.T) {
	c, _, _, _, ks, _ := setupBrokerDash(t)
	const secret = "sk-dash-probe-placeholder-0002"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
			map[string]any{"id": "gpt-4o-mini"},
		}})
	}))
	t.Cleanup(up.Close)
	if _, err := ks.Put("admin", credbroker.KeyInput{
		Name: "cloud/instabox", Kind: credbroker.KindAI, Upstream: up.URL, Secret: secret,
		Policy: credbroker.KeyPolicy{Models: []string{"gpt-4o-mini"}},
	}, false); err != nil {
		t.Fatalf("put: %v", err)
	}
	h := c.Handler("")
	w := doReq(h, "POST", "/api/creds", "admin", "apw", credsBody(t, map[string]any{
		"op": "probe", "name": "cloud/instabox",
	}))
	if w.Code != http.StatusOK {
		t.Fatalf("probe status=%d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(secret)) {
		t.Fatal("dash probe response leaked the credential value")
	}
	var out struct {
		OK             bool     `json:"ok"`
		UpstreamStatus int      `json:"upstream_status"`
		Models         []string `json:"models"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK || out.UpstreamStatus != http.StatusOK || len(out.Models) != 1 || out.Models[0] != "gpt-4o-mini" {
		t.Fatalf("probe output = %+v body=%s", out, w.Body.String())
	}
}
