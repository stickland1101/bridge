package dash

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

const dashFakeSecret = "ghs_dashfake_0123456789abcdefghij"

// setupCredsDash builds a collector whose keystore lives in a temp dir. When
// withKey is false the master key file is missing, which must surface as a
// hard error rather than a plaintext fallback.
func setupCredsDash(t *testing.T, withKey bool) (*Collector, string, string) {
	t.Helper()
	dir := t.TempDir()
	af := filepath.Join(dir, "admins.json")
	ap := filepath.Join(dir, "dash-audit.jsonl")
	st, err := NewAdminStore(af, ap, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUser("admin", "apw", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUser("view", "vpw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(dir, "keystore")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "master.key")
	if withKey {
		if err := credbroker.GenerateKeyMaster(keyFile); err != nil {
			t.Fatal(err)
		}
	}
	rt := loadRouter(t, "")
	c := New(rt, Config{
		AdminStore:     st,
		CredsStorePath: storeDir,
		CredsKeyFile:   keyFile,
		CredsDBPath:    filepath.Join(dir, "bridge.db"),
	})
	return c, storeDir, keyFile
}

func credsBody(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestCredsViewerForbidden(t *testing.T) {
	c, _, _ := setupCredsDash(t, true)
	h := c.Handler("")

	// viewer cannot even list: entry names are sensitive.
	if w := doReq(h, "GET", "/api/creds", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer GET status = %d, want 403", w.Code)
	}
	body := credsBody(t, map[string]any{"op": "import", "name": "git/x", "kind": "git", "secret": dashFakeSecret})
	if w := doReq(h, "POST", "/api/creds", "view", "vpw", body); w.Code != http.StatusForbidden {
		t.Fatalf("viewer POST status = %d, want 403", w.Code)
	}
	// Nothing was written.
	if _, err := os.Stat(filepath.Join(c.cfg.CredsStorePath, credbroker.KeystoreFile)); !os.IsNotExist(err) {
		t.Fatalf("viewer import created the keystore: %v", err)
	}
}

func TestCredsMeExposesFlagNotStore(t *testing.T) {
	c, storeDir, _ := setupCredsDash(t, true)
	h := c.Handler("")
	w := doReq(h, "GET", "/api/state", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state status = %d", w.Code)
	}
	var st struct {
		Viewer map[string]any `json:"me"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Viewer["creds_on"] != true {
		t.Fatalf("creds_on = %v", st.Viewer["creds_on"])
	}
	if bytes.Contains(w.Body.Bytes(), []byte(storeDir)) {
		t.Fatal("/api/me leaked the keystore path")
	}
}

func TestCredsAdminImportListRotateDelete(t *testing.T) {
	c, storeDir, _ := setupCredsDash(t, true)
	h := c.Handler("")

	body := credsBody(t, map[string]any{
		"op": "import", "name": "git/github", "kind": "git",
		"username": "x-access-token", "upstream": "https://github.com",
		"ops": []string{"fetch"}, "repos": []string{"acme/demo"}, "refs": []string{"refs/heads/fix/*"},
		"rotate_after_days": 90, "secret": dashFakeSecret,
	})
	w := doReq(h, "POST", "/api/creds", "admin", "apw", body)
	if w.Code != http.StatusOK {
		t.Fatalf("import status = %d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(dashFakeSecret)) {
		t.Fatal("import response echoed the value")
	}
	var resp struct {
		OK      bool             `json:"ok"`
		Entries []credsEntryView `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || len(resp.Entries) != 1 || resp.Entries[0].Name != "git/github" {
		t.Fatalf("import response = %s", w.Body.String())
	}
	// On disk: encrypted, 0600, no value, no plaintext in the audit log.
	keyPath := filepath.Join(storeDir, credbroker.KeystoreFile)
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(dashFakeSecret)) {
		t.Fatal("keys.json contains the plaintext value")
	}
	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("keys.json mode = %04o", fi.Mode().Perm())
	}
	audit, _ := os.ReadFile(filepath.Join(storeDir, "audit.jsonl"))
	if bytes.Contains(audit, []byte(dashFakeSecret)) {
		t.Fatal("keystore audit contains the plaintext value")
	}

	// List returns metadata only.
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d", w.Code)
	}
	if bytes.Contains(w.Body.Bytes(), []byte(dashFakeSecret)) {
		t.Fatal("list response contains the value")
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("git/github")) {
		t.Fatalf("list response missing the entry: %s", w.Body.String())
	}

	// Duplicate import without op=update is refused.
	w = doReq(h, "POST", "/api/creds", "admin", "apw", body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("duplicate import status = %d, want 400", w.Code)
	}

	// Update bumps the version.
	upd := credsBody(t, map[string]any{
		"op": "update", "name": "git/github", "kind": "git", "username": "x-access-token",
		"upstream": "https://github.com", "ops": []string{"fetch"}, "repos": []string{"acme/demo"},
		"refs": []string{"refs/heads/fix/*"}, "secret": dashFakeSecret + "v2",
	})
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", upd); w.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", w.Code, w.Body.String())
	}

	// Rotate accepts a new value; the old one is gone from disk.
	rot := credsBody(t, map[string]any{"op": "rotate", "name": "git/github", "secret": "ghs_rotated_0123456789abcdefgh"})
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", rot); w.Code != http.StatusOK {
		t.Fatalf("rotate status = %d body=%s", w.Code, w.Body.String())
	}
	raw, _ = os.ReadFile(keyPath)
	if bytes.Contains(raw, []byte(dashFakeSecret)) {
		t.Fatal("keys.json still contains the pre-rotation value")
	}

	// Delete removes the entry.
	del := credsBody(t, map[string]any{"op": "delete", "name": "git/github"})
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", del); w.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	var after struct {
		Entries []credsEntryView `json:"entries"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &after)
	if len(after.Entries) != 0 {
		t.Fatalf("entry survived delete: %s", w.Body.String())
	}
	// The admin audit trail records every action, without a value.
	dashAudit, _ := os.ReadFile(filepath.Join(filepath.Dir(storeDir), "dash-audit.jsonl"))
	for _, want := range []string{"creds.import", "creds.rotate", "creds.delete"} {
		if !bytes.Contains(dashAudit, []byte(want)) {
			t.Fatalf("dash audit missing %s: %s", want, dashAudit)
		}
	}
	if bytes.Contains(dashAudit, []byte(dashFakeSecret)) {
		t.Fatal("dash audit contains the value")
	}
}

func TestCredsMissingMasterKeyFailsClosed(t *testing.T) {
	c, storeDir, _ := setupCredsDash(t, false)
	h := c.Handler("")

	// The view reports the failure instead of pretending to be empty.
	w := doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d", w.Code)
	}
	var v credsView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.OK || v.Error == "" {
		t.Fatalf("view with a missing master key = %s", w.Body.String())
	}
	// Import is refused and writes nothing.
	body := credsBody(t, map[string]any{"op": "import", "name": "git/x", "kind": "git", "secret": dashFakeSecret})
	if w := doReq(h, "POST", "/api/creds", "admin", "apw", body); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("import without master key status = %d, want 503", w.Code)
	}
	if _, err := os.Stat(filepath.Join(storeDir, credbroker.KeystoreFile)); !os.IsNotExist(err) {
		t.Fatalf("failed import created keys.json: %v", err)
	}
}

func TestCredsDisabledServiceUnavailable(t *testing.T) {
	rt := loadRouter(t, "")
	st, _ := NewAdminStore("", "", "admin", "pw")
	c := New(rt, Config{AdminStore: st})
	h := c.Handler("")
	if w := doReq(h, "GET", "/api/creds", "admin", "pw", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled GET status = %d, want 503", w.Code)
	}
	body := credsBody(t, map[string]any{"op": "import", "name": "git/x", "kind": "git", "secret": "x"})
	if w := doReq(h, "POST", "/api/creds", "admin", "pw", body); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled POST status = %d, want 503", w.Code)
	}
}

// TestCredsRequiresCSRFHeader proves the write route keeps the dash CSRF guard
// even for an admin.
func TestCredsRequiresCSRFHeader(t *testing.T) {
	c, storeDir, _ := setupCredsDash(t, true)
	h := c.Handler("")
	body := credsBody(t, map[string]any{"op": "import", "name": "git/x", "kind": "git", "secret": dashFakeSecret})
	req := httptest.NewRequest(http.MethodPost, "/api/creds", strings.NewReader(body))
	req.SetBasicAuth("admin", "apw")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code == http.StatusOK {
		t.Fatal("POST without X-Bridge-Dash succeeded")
	}
	if _, err := os.Stat(filepath.Join(storeDir, credbroker.KeystoreFile)); !os.IsNotExist(err) {
		t.Fatal("CSRF-less POST wrote the keystore")
	}
}

func TestCredsUnifiedAuditEndpoints(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	af := filepath.Join(dir, "admins.json")
	ap := filepath.Join(dir, "dash-audit.jsonl")
	st, err := NewAdminStore(af, ap, "", "")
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
	c := New(rt, Config{AdminStore: st, CredsDBPath: dbPath, LegacySQLiteReads: true})

	now := time.Now().UTC()
	db, err := credevents.Open(context.Background(), credevents.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	secret := "cbt" + "_UnifiedDash_0123456789"
	for _, e := range []credevents.Event{
		{TS: now.Add(-2 * time.Minute).UnixMilli(), Actor: "lane", Event: "use.git", Entry: "gh",
			Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/fix/x", Op: "push",
			Decision: "deny", Code: "ref-denied", Result: "denied", Detail: "token=" + secret},
		{TS: now.Add(-time.Minute).UnixMilli(), Actor: "lane", Event: "use.git", Entry: "gh",
			Lane: "lane-a", Repo: "acme/repo", Decision: "allow", Result: "ok"},
		{TS: now.Add(-time.Minute).UnixMilli(), Actor: "lease-host", Event: "cap.renew",
			Lane: "lane-a", Lease: "lease-a", Repo: "acme/repo", Decision: "deny",
			Code: "renew-too-soon", Result: "denied"},
	} {
		if _, err := db.AppendEvent(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.UpsertCapability(context.Background(), credevents.CapabilityRecord{
		ID: "aaaaaaaaaaaa", Status: "active", Kind: "git", Repo: "acme/repo", Lease: "lease-a",
		Lane: "lane-a", IssuedAtMS: now.Add(-time.Hour).UnixMilli(),
		ExpiresAtMS: now.Add(5 * time.Minute).UnixMilli(), RenewCount: 2, MaxRenews: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertCapability(context.Background(), credevents.CapabilityRecord{
		ID: "bbbbbbbbbbbb", Status: "revoked", Kind: "git", Repo: "acme/repo",
		IssuedAtMS: now.Add(-2 * time.Hour).UnixMilli(), ExpiresAtMS: now.Add(time.Hour).UnixMilli(),
		RevokedAtMS: now.Add(-time.Minute).UnixMilli(), RevokeReason: "lease-end",
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	h := c.Handler("")
	// Viewer cannot read the audit summary.
	if w := doReq(h, "GET", "/api/creds/audit", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer audit status = %d", w.Code)
	}
	// Unified overview endpoint.
	w := doReq(h, "GET", "/api/creds/audit?since_s=3600&window_s=600", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("audit status = %d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(secret)) {
		t.Fatal("audit endpoint leaked token")
	}
	var ov credevents.Overview
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatalf("parse overview: %v body=%s", err, w.Body.String())
	}
	if !ov.OK || ov.Denials.Denied != 2 || ov.Denials.Allowed != 1 {
		t.Fatalf("overview denials = %+v", ov.Denials)
	}
	if !bucketHas(ov.Denials.ByCode, "ref-denied", 1) || !bucketHas(ov.Denials.ByCode, "renew-too-soon", 1) {
		t.Fatalf("overview codes = %+v", ov.Denials.ByCode)
	}
	if ov.Renewals.Total != 2 || ov.Renewals.Active != 1 || ov.Renewals.Revoked != 1 ||
		ov.Renewals.ExpiringSoon != 1 || ov.Renewals.NearMaxRenews != 1 || ov.Renewals.FailedRenews != 1 {
		t.Fatalf("overview renewals = %+v", ov.Renewals)
	}
	if ov.Renewals.LastRenewAtMS != 0 {
		t.Fatalf("unexpected last renew: %+v", ov.Renewals)
	}

	// Dedicated denial distribution endpoint.
	w = doReq(h, "GET", "/api/creds/denials?since_s=3600", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("denials status = %d body=%s", w.Code, w.Body.String())
	}
	var dr struct {
		OK      bool                   `json:"ok"`
		DBPath  string                 `json:"db_path"`
		Denials credevents.DenialStats `json:"denials"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dr); err != nil || !dr.OK || dr.DBPath != dbPath || dr.Denials.Denied != 2 {
		t.Fatalf("denials response = %s err=%v", w.Body.String(), err)
	}
	if !bucketHas(dr.Denials.ByEntry, "gh", 1) || !bucketHas(dr.Denials.ByRepo, "acme/repo", 2) {
		t.Fatalf("denials buckets = %+v", dr.Denials)
	}

	// Dedicated renewal health endpoint with a 10-minute window.
	w = doReq(h, "GET", "/api/creds/renewals?window_s=600", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("renewals status = %d body=%s", w.Code, w.Body.String())
	}
	var rr struct {
		OK       bool                     `json:"ok"`
		Renewals credevents.RenewalHealth `json:"renewals"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rr); err != nil || !rr.OK {
		t.Fatalf("renewals response = %s err=%v", w.Body.String(), err)
	}
	if rr.Renewals.WindowMS != int64(600*time.Second/time.Millisecond) ||
		rr.Renewals.ExpiringSoon != 1 || rr.Renewals.NearMaxRenews != 1 {
		t.Fatalf("renewals health = %+v", rr.Renewals)
	}

	// Old since window excludes the seeded denial rows.
	w = doReq(h, "GET", "/api/creds/denials?since_s=1", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("recent denials status = %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dr); err != nil || dr.Denials.Denied != 0 {
		t.Fatalf("since window did not filter: %s", w.Body.String())
	}
}

func bucketHas(bs []credevents.Bucket, key string, count int64) bool {
	for _, b := range bs {
		if b.Key == key && b.Count == count {
			return true
		}
	}
	return false
}

func TestCredsCutoverStopsAuditJSONL(t *testing.T) {
	t.Setenv("BRIDGE_CRED_AUDIT_JSONL", "off")
	c, storeDir, _ := setupCredsDash(t, true)
	h := c.Handler("")
	body := credsBody(t, map[string]any{
		"op": "import", "name": "git/github", "kind": "git",
		"username": "x-access-token", "upstream": "https://github.com",
		"ops": []string{"fetch"}, "repos": []string{"acme/demo"},
		"secret": dashFakeSecret,
	})
	w := doReq(h, "POST", "/api/creds", "admin", "apw", body)
	if w.Code != http.StatusOK {
		t.Fatalf("import status = %d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(dashFakeSecret)) {
		t.Fatal("response leaked secret")
	}
	// Once cut over, audit.jsonl is not created or written.
	if _, err := os.Stat(filepath.Join(storeDir, "audit.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("audit.jsonl exists/was created after cutover: %v", err)
	}
	// Keystore audit events are in cred_events in the unified DB, sans secret.
	dbPath := filepath.Join(filepath.Dir(storeDir), "bridge.db")
	db, err := credevents.Open(context.Background(), credevents.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	evs, err := db.QueryEvents(context.Background(), credevents.EventQuery{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range evs {
		if ev.Event == "key.import" {
			found = true
		}
		if strings.Contains(ev.Detail, dashFakeSecret) || strings.Contains(ev.Reason, dashFakeSecret) {
			t.Fatalf("unified event leaked secret: %+v", ev)
		}
	}
	if !found {
		t.Fatalf("key.import event missing from unified DB: %+v", evs)
	}
	raw, _ := os.ReadFile(dbPath)
	if bytes.Contains(raw, []byte(dashFakeSecret)) {
		t.Fatal("bridge.db contains plaintext keystore secret")
	}
}

func TestCredProviderKeyImportNoEchoNoFingerprint(t *testing.T) {
	c, _, _ := setupCredsDash(t, true)
	h := c.Handler("")
	body := credsBody(t, map[string]any{
		"op": "import", "name": "ai/gptload", "kind": "ai",
		"upstream": "https://gptload.stickland.top/v1",
		"models":   []string{"*"}, "secret": dashFakeSecret,
	})
	w := doReq(h, "POST", "/api/creds", "admin", "apw", body)
	if w.Code != http.StatusOK {
		t.Fatalf("provider import status=%d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(dashFakeSecret)) {
		t.Fatal("provider import response echoed the value")
	}
	if bytes.Contains(w.Body.Bytes(), []byte(`"fingerprint"`)) {
		t.Fatalf("provider import response leaked fingerprint field: %s", w.Body.String())
	}
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status=%d", w.Code)
	}
	if bytes.Contains(w.Body.Bytes(), []byte(dashFakeSecret)) || bytes.Contains(w.Body.Bytes(), []byte(`"fingerprint"`)) {
		t.Fatalf("list response leaked value/fingerprint: %s", w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("ai/gptload")) {
		t.Fatalf("list missing ai/gptload: %s", w.Body.String())
	}
	if got := redactCredDetail("version=1 fingerprint=0123456789abcdef rotate=90"); got != "version=1 fingerprint=<redacted> rotate=90" {
		t.Fatalf("redactCredDetail = %q", got)
	}
}

func TestCredInstaBoxEntryWriteOnly(t *testing.T) {
	c, _, _ := setupCredsDash(t, true)
	h := c.Handler("")
	body := credsBody(t, map[string]any{
		"op": "import", "name": "cloud/instabox", "kind": "ai",
		"upstream": "https://instabox.invalid/v1",
		"models":   []string{"*"}, "secret": dashFakeSecret,
	})
	w := doReq(h, "POST", "/api/creds", "admin", "apw", body)
	if w.Code != http.StatusOK {
		t.Fatalf("instabox import status=%d body=%s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(dashFakeSecret)) || bytes.Contains(w.Body.Bytes(), []byte(`"fingerprint"`)) {
		t.Fatalf("import echoed value/fingerprint: %s", w.Body.String())
	}
	w = doReq(h, "GET", "/api/creds", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status=%d", w.Code)
	}
	if bytes.Contains(w.Body.Bytes(), []byte(dashFakeSecret)) || bytes.Contains(w.Body.Bytes(), []byte(`"fingerprint"`)) {
		t.Fatalf("list leaked value/fingerprint: %s", w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("cloud/instabox")) {
		t.Fatalf("list missing cloud/instabox: %s", w.Body.String())
	}
}
