package dash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
)

const tempKeyGoodSecret = "sk-temp-secret-good-0123456789"
const tempKeyToolFailSecret = "sk-tool-fail-0123456789"

type tempKeyUpstreamStats struct {
	hits     atomic.Int32
	chatHits atomic.Int32
	toolHits atomic.Int32
}

func newTempKeyMockUpstream(t *testing.T) (*httptest.Server, *tempKeyUpstreamStats) {
	t.Helper()
	stats := &tempKeyUpstreamStats{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stats.hits.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model string `json:"model"`
			Tools []any  `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(body.Tools) > 0 {
			stats.toolHits.Add(1)
		} else {
			stats.chatHits.Add(1)
		}
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if auth != tempKeyGoodSecret && auth != tempKeyToolFailSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
			return
		}
		if len(body.Tools) > 0 {
			if auth == tempKeyToolFailSecret {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":{"message":"tool unauthorized"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"bridge_health_probe","arguments":"{\"ping\":\"ok\"}"}}]}}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, stats
}

func setupTempKeysDash(t *testing.T) (*Collector, string, string, string) {
	t.Helper()
	c, storeDir, keyFile := setupCredsDash(t, true)
	modelsPath := filepath.Join(t.TempDir(), "agent", "models.json")
	if err := os.MkdirAll(filepath.Dir(modelsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	base := `{"providers":{"keep":{"api":"openai-completions","baseUrl":"https://keep.example/v1","apiKey":"$KEEP_KEY","models":[{"id":"keep-model"}]}}}`
	if err := os.WriteFile(modelsPath, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	c.cfg.TempKeysModelsPath = modelsPath
	t.Setenv("BRIDGE_DB_WRITE", "1")
	t.Setenv("BRIDGE_PI_CRED_STORE", storeDir)
	t.Setenv("BRIDGE_PI_CRED_KEY_FILE", keyFile)
	return c, storeDir, keyFile, modelsPath
}

func tempKeyAddBody(t *testing.T, name, secret, baseURL string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"name": name, "secret": secret, "base_url": baseURL,
		"model": "m1", "api": "openai-completions",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func doTempKeyDelete(h http.Handler, path, user, pass, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(body))
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	req.Header.Set("X-Bridge-Dash", "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func readTempKeyModels(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Providers map[string]map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("models.json invalid: %v", err)
	}
	return doc.Providers
}

func assertTempKeyAbsent(t *testing.T, c *Collector, storeDir, name string, modelsPath string, upstreamOriginal []byte) {
	t.Helper()
	ks, err := c.openCreds()
	if err != nil {
		t.Fatalf("openCreds: %v", err)
	}
	if _, err := ks.Get("ai/" + name); !errors.Is(err, credbroker.ErrKeyNotFound) {
		t.Fatalf("keystore Get(ai/%s) err=%v, want not found", name, err)
	}
	list, _, err := c.listTempKeyPool(context.Background())
	if err != nil {
		t.Fatalf("listTempKeyPool: %v", err)
	}
	for _, e := range list {
		if e.Name == name || e.Entry == "ai/"+name {
			t.Fatalf("temp key persisted in DB after refusal: %+v", e)
		}
	}
	if upstreamOriginal != nil {
		got, err := os.ReadFile(modelsPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, upstreamOriginal) {
			t.Fatalf("models.json changed on refusal:\n%s", got)
		}
	}
	raw, err := os.ReadFile(modelsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("temp-key-"+name)) || bytes.Contains(raw, []byte("cred://ai/"+name)) {
		t.Fatalf("models.json contains refused temp key %s:\n%s", name, raw)
	}
}

func TestTempKeyProvider401NotPooledOrPersisted(t *testing.T) {
	c, storeDir, _, modelsPath := setupTempKeysDash(t)
	orig, _ := os.ReadFile(modelsPath)
	srv, stats := newTempKeyMockUpstream(t)
	h := c.Handler("")

	body := tempKeyAddBody(t, "bad", "sk-wrong-key-never-pool", srv.URL+"/v1")
	w := doReq(h, "POST", "/api/temp-keys", "admin", "apw", body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"probe_failed"`) {
		t.Fatalf("missing probe_failed: %s", w.Body.String())
	}
	if stats.chatHits.Load() != 1 || stats.toolHits.Load() != 0 || stats.hits.Load() != 1 {
		t.Fatalf("probe hits chat=%d tool=%d total=%d, want 401 stop after chat",
			stats.chatHits.Load(), stats.toolHits.Load(), stats.hits.Load())
	}
	assertTempKeyAbsent(t, c, storeDir, "bad", modelsPath, orig)
	if bytes.Contains(w.Body.Bytes(), []byte("sk-wrong-key-never-pool")) {
		t.Fatal("probe failure response echoed secret")
	}
	if raw, err := os.ReadFile(filepath.Join(storeDir, credbroker.KeystoreFile)); err == nil &&
		bytes.Contains(raw, []byte("sk-wrong-key-never-pool")) {
		t.Fatal("keystore contains refused plaintext")
	}
}

func TestTempKeyUnwiredRefusesPoolWithoutProbe(t *testing.T) {
	srv, stats := newTempKeyMockUpstream(t)
	baseURL := srv.URL + "/v1"

	for _, tc := range []struct {
		name     string
		unsetKey bool
	}{
		{name: "missing-store-env", unsetKey: false},
		{name: "missing-key-env", unsetKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, storeDir, keyFile, modelsPath := setupTempKeysDash(t)
			orig, _ := os.ReadFile(modelsPath)
			if tc.unsetKey {
				t.Setenv("BRIDGE_PI_CRED_KEY_FILE", "")
			} else {
				t.Setenv("BRIDGE_PI_CRED_STORE", "")
			}
			_ = keyFile
			before := stats.hits.Load()
			h := c.Handler("")
			w := doReq(h, "POST", "/api/temp-keys", "admin", "apw",
				tempKeyAddBody(t, "unwired", tempKeyGoodSecret, baseURL))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d body=%s, want 503", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), `"code":"wiring_unavailable"`) {
				t.Fatalf("missing wiring_unavailable: %s", w.Body.String())
			}
			if stats.hits.Load() != before {
				t.Fatalf("unwired pool attempt probed upstream: hits %d -> %d", before, stats.hits.Load())
			}
			assertTempKeyAbsent(t, c, storeDir, "unwired", modelsPath, orig)
		})
	}
}

func TestTempKeyToolProbeMustAlso200(t *testing.T) {
	c, storeDir, _, modelsPath := setupTempKeysDash(t)
	orig, _ := os.ReadFile(modelsPath)
	srv, stats := newTempKeyMockUpstream(t)
	h := c.Handler("")

	w := doReq(h, "POST", "/api/temp-keys", "admin", "apw",
		tempKeyAddBody(t, "toolbad", tempKeyToolFailSecret, srv.URL+"/v1"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if stats.chatHits.Load() != 1 || stats.toolHits.Load() != 1 || stats.hits.Load() != 2 {
		t.Fatalf("probe hits chat=%d tool=%d total=%d, want both stages",
			stats.chatHits.Load(), stats.toolHits.Load(), stats.hits.Load())
	}
	assertTempKeyAbsent(t, c, storeDir, "toolbad", modelsPath, orig)
}

func TestTempKeyAdminAddListDeleteAndViewerForbidden(t *testing.T) {
	c, storeDir, _, modelsPath := setupTempKeysDash(t)
	orig, _ := os.ReadFile(modelsPath)
	srv, stats := newTempKeyMockUpstream(t)
	h := c.Handler("")

	// Viewer is forbidden for all three verbs.
	if w := doReq(h, "GET", "/api/temp-keys", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer GET status=%d, want 403", w.Code)
	}
	addBody := tempKeyAddBody(t, "good", tempKeyGoodSecret, srv.URL+"/v1")
	if w := doReq(h, "POST", "/api/temp-keys", "view", "vpw", addBody); w.Code != http.StatusForbidden {
		t.Fatalf("viewer POST status=%d, want 403", w.Code)
	}
	if w := doTempKeyDelete(h, "/api/temp-keys?name=good", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer DELETE status=%d, want 403", w.Code)
	}
	if stats.hits.Load() != 0 {
		t.Fatalf("viewer POST reached upstream: %d", stats.hits.Load())
	}
	if got, _ := os.ReadFile(modelsPath); !bytes.Equal(got, orig) {
		t.Fatal("viewer forbidden requests mutated models.json")
	}

	// Admin add: probes chat+tool, puts ai/good, persists pool row, generates refs.
	w := doReq(h, "POST", "/api/temp-keys", "admin", "apw", addBody)
	if w.Code != http.StatusOK {
		t.Fatalf("add status=%d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(tempKeyGoodSecret)) {
		t.Fatal("add response echoed secret")
	}
	if !strings.Contains(w.Body.String(), `"cred_ref":"cred://ai/good"`) {
		t.Fatalf("add response missing cred ref: %s", w.Body.String())
	}
	if stats.chatHits.Load() != 1 || stats.toolHits.Load() != 1 || stats.hits.Load() != 2 {
		t.Fatalf("probe hits chat=%d tool=%d total=%d", stats.chatHits.Load(), stats.toolHits.Load(), stats.hits.Load())
	}

	ks, err := c.openCreds()
	if err != nil {
		t.Fatal(err)
	}
	entry, err := ks.Get("ai/good")
	if err != nil || entry.Kind != credbroker.KindAI {
		t.Fatalf("keystore entry=%+v err=%v", entry, err)
	}
	secret, err := ks.ResolveEntrySecret("ai/good")
	if err != nil || string(secret) != tempKeyGoodSecret {
		t.Fatalf("resolve secret err=%v", err)
	}
	keyRaw, err := os.ReadFile(filepath.Join(storeDir, credbroker.KeystoreFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(keyRaw, []byte(tempKeyGoodSecret)) {
		t.Fatal("keys.json contains plaintext secret")
	}
	if auditRaw, _ := os.ReadFile(filepath.Join(storeDir, "audit.jsonl")); bytes.Contains(auditRaw, []byte(tempKeyGoodSecret)) {
		t.Fatal("keystore audit contains plaintext secret")
	}

	list, _, err := c.listTempKeyPool(context.Background())
	if err != nil || len(list) != 1 || list[0].Name != "good" ||
		list[0].Entry != "ai/good" || list[0].CredRef != "cred://ai/good" ||
		list[0].ProbeChatHTTP != 200 || list[0].ProbeToolHTTP != 200 {
		t.Fatalf("DB pool list=%+v err=%v", list, err)
	}
	dbRaw, _ := os.ReadFile(c.tempKeyDBPath())
	if bytes.Contains(dbRaw, []byte(tempKeyGoodSecret)) {
		t.Fatal("unified DB contains plaintext secret")
	}

	providers := readTempKeyModels(t, modelsPath)
	if _, ok := providers["keep"]; !ok {
		t.Fatal("models.json dropped unrelated provider")
	}
	tp, ok := providers["temp-key-good"]
	if !ok {
		t.Fatalf("models.json missing temp provider: %+v", providers)
	}
	if tp["apiKey"] != "cred://ai/good" || tp["baseUrl"] != srv.URL+"/v1" || tp["api"] != "openai-completions" {
		t.Fatalf("generated provider = %+v", tp)
	}
	modelsRaw, _ := os.ReadFile(modelsPath)
	if bytes.Contains(modelsRaw, []byte(tempKeyGoodSecret)) {
		t.Fatal("models.json contains plaintext secret")
	}

	// Admin GET lists metadata only.
	w = doReq(h, "GET", "/api/temp-keys", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(tempKeyGoodSecret)) {
		t.Fatal("GET response contains secret")
	}
	if !strings.Contains(w.Body.String(), `"entry":"ai/good"`) ||
		!strings.Contains(w.Body.String(), `"wiring_ready":true`) {
		t.Fatalf("GET response = %s", w.Body.String())
	}

	// Admin DELETE removes keystore entry, DB row, and generated provider.
	w = doTempKeyDelete(h, "/api/temp-keys?name=good", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE status=%d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(tempKeyGoodSecret)) {
		t.Fatal("DELETE response contains secret")
	}
	ksAfter, err := c.openCreds()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ksAfter.Get("ai/good"); !errors.Is(err, credbroker.ErrKeyNotFound) {
		t.Fatalf("keystore Get after delete err=%v", err)
	}
	if _, err := ksAfter.ResolveEntrySecret("ai/good"); err == nil {
		t.Fatal("deleted key still resolves")
	}
	if list, _, err := c.listTempKeyPool(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("DB pool after delete=%+v err=%v", list, err)
	}
	providers = readTempKeyModels(t, modelsPath)
	if _, ok := providers["temp-key-good"]; ok {
		t.Fatal("models.json kept deleted temp provider")
	}
	if _, ok := providers["keep"]; !ok {
		t.Fatal("models.json dropped unrelated provider on delete")
	}

	// Admin audit log never contains the plaintext.
	adminAudit, _ := os.ReadFile(filepath.Join(filepath.Dir(storeDir), "dash-audit.jsonl"))
	if bytes.Contains(adminAudit, []byte(tempKeyGoodSecret)) {
		t.Fatal("dash admin audit contains plaintext secret")
	}
}

func TestTempKeyModelsWriteFailureRollsBack(t *testing.T) {
	c, storeDir, _, _ := setupTempKeysDash(t)
	// /proc is readable but cannot accept a new file (even as root), so the
	// generation write fails after the keystore put and DB upsert.
	c.cfg.TempKeysModelsPath = "/proc/tempkeys-models-rollback.json"
	srv, stats := newTempKeyMockUpstream(t)
	h := c.Handler("")

	w := doReq(h, "POST", "/api/temp-keys", "admin", "apw",
		tempKeyAddBody(t, "rollback", tempKeyGoodSecret, srv.URL+"/v1"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s, want 500", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"models_generate_failed"`) {
		t.Fatalf("missing models_generate_failed: %s", w.Body.String())
	}
	if stats.hits.Load() != 2 {
		t.Fatalf("probe hits=%d, want 2", stats.hits.Load())
	}
	assertTempKeyAbsent(t, c, storeDir, "rollback", c.cfg.TempKeysModelsPath, nil)
	if _, err := os.Stat(c.cfg.TempKeysModelsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed models write left a file: err=%v", err)
	}
}
