package credbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSecretStore is an in-memory SecretStore used to exercise the dual-read,
// import, escape and failure semantics without importing credevents (which
// would create an import cycle: credevents adapts credbroker).
type fakeSecretStore struct {
	mu       sync.Mutex
	rows     map[string]SecretRecord
	events   []Event
	loadErr  error
	writeErr error
}

func newFakeSecretStore() *fakeSecretStore {
	return &fakeSecretStore{rows: map[string]SecretRecord{}}
}

func (f *fakeSecretStore) LoadSecrets(ctx context.Context) ([]SecretRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	out := make([]SecretRecord, 0, len(f.rows))
	for _, r := range f.rows {
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeSecretStore) UpsertSecretWithEvent(ctx context.Context, rec SecretRecord, ev Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	f.rows[rec.Name] = rec
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeSecretStore) ImportSecretsWithEvent(ctx context.Context, recs []SecretRecord, ev Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	for _, r := range recs {
		f.rows[r.Name] = r
	}
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeSecretStore) DeleteSecretWithEvent(ctx context.Context, name string, ev Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	delete(f.rows, name)
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeSecretStore) snapshot() (map[string]SecretRecord, []Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := make(map[string]SecretRecord, len(f.rows))
	for k, v := range f.rows {
		rows[k] = v
	}
	return rows, append([]Event(nil), f.events...)
}

func testMasterRaw(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "master.key")
	if err := GenerateKeyMaster(path); err != nil {
		t.Fatalf("GenerateKeyMaster: %v", err)
	}
	raw, err := LoadKeyMaster(path)
	if err != nil {
		t.Fatalf("LoadKeyMaster: %v", err)
	}
	return path, raw
}

// sealedRecord seals an entry in memory using a throwaway path-less KeyStore.
func sealedRecord(t *testing.T, raw []byte, name, secret string) SecretRecord {
	t.Helper()
	ks, err := OpenKeyStore("", raw, nil)
	if err != nil {
		t.Fatalf("memory keystore: %v", err)
	}
	if _, err := ks.Put("admin", gitKeyInput(name, secret), false); err != nil {
		t.Fatalf("seal record: %v", err)
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	return *ks.recs[name]
}

func writeLegacyKeys(t *testing.T, raw []byte, entries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, KeystoreFile)
	ks, err := OpenKeyStore(path, raw, nil)
	if err != nil {
		t.Fatalf("legacy keystore: %v", err)
	}
	for name, secret := range entries {
		if _, err := ks.Put("admin", gitKeyInput(name, secret), false); err != nil {
			t.Fatalf("legacy put %s: %v", name, err)
		}
	}
	return path
}

func TestKeyStoreDBModePutResolveCacheDelete(t *testing.T) {
	_, raw := testMasterRaw(t)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, KeystoreFile)
	db := newFakeSecretStore()
	secret := "ghs_dbmodesfake_0123456789abcdef"
	ks, err := OpenKeyStoreWithOptions(keyPath, raw, nil, KeyStoreOptions{DB: db, Source: "db"})
	if err != nil {
		t.Fatalf("open db mode: %v", err)
	}
	if ks.KeySource() != "db" {
		t.Fatalf("source = %q", ks.KeySource())
	}
	if _, err := ks.Put("admin", gitKeyInput("git/db", secret), false); err != nil {
		t.Fatalf("put: %v", err)
	}
	rows, events := db.snapshot()
	if len(rows) != 1 || rows["git/db"].Name != "git/db" {
		t.Fatalf("db rows = %d", len(rows))
	}
	if len(events) != 1 || events[0].Event != "key.import" {
		t.Fatalf("db events = %+v", events)
	}
	rawRow, _ := json.Marshal(rows["git/db"])
	if bytes.Contains(rawRow, []byte(secret)) {
		t.Fatal("secret row leaked plaintext")
	}
	// Observation mirror writes keys.json (0600) without plaintext.
	blob, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("mirror keys.json: %v", err)
	}
	if bytes.Contains(blob, []byte(secret)) {
		t.Fatal("keys.json mirror contains plaintext")
	}
	if fi, err := os.Stat(keyPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("keys.json mode = %v err=%v", fi, err)
	}
	// List metadata only.
	listRaw, _ := json.Marshal(ks.List())
	if bytes.Contains(listRaw, []byte(secret)) || bytes.Contains(listRaw, []byte(rows["git/db"].Data)) {
		t.Fatal("List leaks value or ciphertext")
	}
	got, err := ks.ResolveEntrySecret("git/db")
	if err != nil || got != secret {
		t.Fatalf("resolve: ok=%v err=%v", got == secret, err)
	}
	// Memory cache: corrupt the in-memory record bytes without bumping
	// version; same-version resolve must keep serving the last-known-good
	// decrypted value without touching the DB.
	ks.mu.Lock()
	ks.recs["git/db"].Data = "not-valid-ciphertext"
	ks.mu.Unlock()
	if got2, err := ks.ResolveEntrySecret("git/db"); err != nil || got2 != secret {
		t.Fatalf("cached resolve after blip: ok=%v err=%v", got2 == secret, err)
	}
	// Update invalidates the cache and version bumps; resolve returns v2.
	if _, err := ks.Put("admin", gitKeyInput("git/db", secret+"v2"), true); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got3, err := ks.ResolveEntrySecret("git/db"); err != nil || got3 != secret+"v2" {
		t.Fatalf("resolve after replace: ok=%v err=%v", got3 == secret+"v2", err)
	}
	if err := ks.Delete("admin", "git/db"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	rows, _ = db.snapshot()
	if len(rows) != 0 {
		t.Fatalf("row survived delete: %d", len(rows))
	}
	if _, err := ks.ResolveEntrySecret("git/db"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("resolve deleted err = %v", err)
	}
	if _, err := ks.Put("admin", gitKeyInput("git/fail", "ghs_failwrite_fake_0123456789"), false); err != nil {
		// placeholder replaced below by write failure check
		t.Fatal(err)
	}
	db.writeErr = errors.New("db down")
	if _, err := ks.Put("admin", gitKeyInput("git/shouldfail", "ghs_shouldfail_fake_0123456789"), false); err == nil {
		t.Fatal("Put succeeded with DB write error")
	}
	rows, _ = db.snapshot()
	if _, exists := rows["git/shouldfail"]; exists {
		t.Fatal("failed Put left a DB row")
	}
	if _, ok := ks.recs["git/shouldfail"]; ok {
		t.Fatal("failed Put left an in-memory record")
	}
}

func TestKeyStoreDBModeDualReadImportEscapeSwitch(t *testing.T) {
	_, raw := testMasterRaw(t)
	legacySecret := "ghs_legacyfake_0123456789abcdef"
	dbSecret := "ghs_dbfake_0123456789abcdef"
	legacyPath := writeLegacyKeys(t, raw, map[string]string{"legacy/only": legacySecret})

	db := newFakeSecretStore()
	db.rows["db/only"] = sealedRecord(t, raw, "db/only", dbSecret)

	ks, err := OpenKeyStoreWithOptions(legacyPath, raw, nil, KeyStoreOptions{DB: db, Source: "auto"})
	if err != nil {
		t.Fatalf("open auto: %v", err)
	}
	if ks.KeySource() != "db" {
		t.Fatalf("auto source = %q", ks.KeySource())
	}
	if got, err := ks.ResolveEntrySecret("db/only"); err != nil || got != dbSecret {
		t.Fatalf("dual-read DB row: ok=%v err=%v", got == dbSecret, err)
	}
	if got, err := ks.ResolveEntrySecret("legacy/only"); err != nil || got != legacySecret {
		t.Fatalf("dual-read keys.json fallback: ok=%v err=%v", got == legacySecret, err)
	}
	// Import legacy-only entries; DB-existing entries stay untouched.
	res, err := ks.ImportLegacy(context.Background())
	if err != nil {
		t.Fatalf("ImportLegacy: %v", err)
	}
	if res.Total != 1 || res.Imported != 1 || res.Existing != 0 || len(res.Names) != 1 || res.Names[0] != "legacy/only" {
		t.Fatalf("import result = %+v", res)
	}
	rows, events := db.snapshot()
	if len(rows) != 2 || rows["legacy/only"].Name != "legacy/only" {
		t.Fatalf("db rows after import = %d", len(rows))
	}
	foundImport := false
	for _, ev := range events {
		if ev.Event == "key.import.legacy" {
			foundImport = true
			if strings.Contains(ev.Detail, legacySecret) {
				t.Fatal("import audit leaked secret")
			}
		}
	}
	if !foundImport {
		t.Fatal("missing import audit event")
	}
	// Idempotent second run: existing wins, no duplicate rows/events.
	before := len(events)
	res2, err := ks.ImportLegacy(context.Background())
	if err != nil {
		t.Fatalf("ImportLegacy rerun: %v", err)
	}
	if res2.Imported != 0 || res2.Existing != 1 || res2.Total != 1 {
		t.Fatalf("rerun result = %+v", res2)
	}
	rows, events = db.snapshot()
	if len(rows) != 2 || len(events) != before {
		t.Fatalf("rerun changed state: rows=%d events=%d", len(rows), len(events))
	}

	// Escape switch: keys_json source ignores DB rows and writes only keys.json.
	esc, err := OpenKeyStoreWithOptions(legacyPath, raw, nil, KeyStoreOptions{DB: db, Source: "keys_json"})
	if err != nil {
		t.Fatalf("open escape: %v", err)
	}
	if esc.KeySource() != "keys_json" {
		t.Fatalf("escape source = %q", esc.KeySource())
	}
	if _, err := esc.Put("admin", gitKeyInput("esc/only", "ghs_escapefake_0123456789abcdef"), false); err != nil {
		t.Fatalf("escape put: %v", err)
	}
	rows, _ = db.snapshot()
	if _, ok := rows["esc/only"]; ok {
		t.Fatal("escape mode wrote to DB")
	}
	escList := esc.List()
	foundEsc := false
	for _, e := range escList {
		if e.Name == "esc/only" {
			foundEsc = true
		}
	}
	if !foundEsc {
		t.Fatal("escape mode did not write keys.json")
	}
}

func TestKeyStoreDBWinsAndMirrorOff(t *testing.T) {
	_, raw := testMasterRaw(t)
	legacyPath := writeLegacyKeys(t, raw, map[string]string{"same/name": "ghs_legacywins_0123456789abcd"})
	db := newFakeSecretStore()
	// DB row and keys.json share a name, but with different ciphertext/values.
	db.rows["same/name"] = sealedRecord(t, raw, "same/name", "ghs_dbwins_0123456789abcdef")

	ks, err := OpenKeyStoreWithOptions(legacyPath, raw, nil, KeyStoreOptions{DB: db, Source: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ks.ResolveEntrySecret("same/name"); err != nil || got != "ghs_dbwins_0123456789abcdef" {
		t.Fatalf("DB did not win: ok=%v err=%v", got == "ghs_dbwins_0123456789abcdef", err)
	}
	before, _ := os.ReadFile(legacyPath)
	res, err := ks.ImportLegacy(context.Background())
	if err != nil || res.Existing != 1 || res.Imported != 0 {
		t.Fatalf("existing import = %+v err=%v", res, err)
	}
	after, _ := os.ReadFile(legacyPath)
	if !bytes.Equal(before, after) {
		t.Fatal("import changed keys.json")
	}

	// Mirror off: DB-only writes do not touch keys.json.
	noMirror, err := OpenKeyStoreWithOptions(legacyPath, raw, nil, KeyStoreOptions{
		DB: db, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noMirror.Put("admin", gitKeyInput("nomirror/x", "ghs_nomirrorfake_0123456789abc"), false); err != nil {
		t.Fatal(err)
	}
	rawKeys, _ := os.ReadFile(legacyPath)
	if bytes.Contains(rawKeys, []byte("nomirror/x")) {
		t.Fatal("mirror-off write still reached keys.json")
	}
	rows, _ := db.snapshot()
	if _, ok := rows["nomirror/x"]; !ok {
		t.Fatal("mirror-off write missing from DB")
	}
}

func TestKeyStoreColdStartDBFailureAndFailStale(t *testing.T) {
	_, raw := testMasterRaw(t)
	secret := "ghs_fallbackfake_0123456789abcd"
	legacyPath := writeLegacyKeys(t, raw, map[string]string{"legacy/fallback": secret})
	db := newFakeSecretStore()
	db.loadErr = errors.New("database is locked/unavailable")
	ks, err := OpenKeyStoreWithOptions(legacyPath, raw, nil, KeyStoreOptions{DB: db, Source: "db"})
	if err != nil {
		t.Fatalf("open with DB load error must fall back, got %v", err)
	}
	if ks.DBError() == "" {
		t.Fatal("cold-start DB error not recorded")
	}
	if got, err := ks.ResolveEntrySecret("legacy/fallback"); err != nil || got != secret {
		t.Fatalf("fallback resolve: ok=%v err=%v", got == secret, err)
	}
	// Writes fail closed when DB write fails; no keys.json mutation.
	before, _ := os.ReadFile(legacyPath)
	db.writeErr = errors.New("db unavailable")
	if _, err := ks.Put("admin", gitKeyInput("git/writefail", "ghs_wfail_0123456789abcdefgh"), false); err == nil {
		t.Fatal("put succeeded while DB unavailable")
	}
	after, _ := os.ReadFile(legacyPath)
	if !bytes.Equal(before, after) {
		t.Fatal("failed DB put modified keys.json")
	}

	// Cold-start DB unavailable with no keys.json must still open empty (not panic).
	emptyPath := filepath.Join(t.TempDir(), KeystoreFile)
	ksEmpty, err := OpenKeyStoreWithOptions(emptyPath, raw, nil, KeyStoreOptions{DB: db, Source: "db"})
	if err != nil || len(ksEmpty.List()) != 0 || ksEmpty.DBError() == "" {
		t.Fatalf("empty fallback: err=%v entries=%d dbErrSet=%v", err, len(ksEmpty.List()), ksEmpty.DBError() != "")
	}

	// DB loaded then later fails: cached value remains last-known-good.
	db2 := newFakeSecretStore()
	db2.rows["db/cache"] = sealedRecord(t, raw, "db/cache", "ghs_cachedfake_0123456789abcd")
	ks2, err := OpenKeyStoreWithOptions(filepath.Join(t.TempDir(), KeystoreFile), raw, nil, KeyStoreOptions{DB: db2, Source: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks2.ResolveEntrySecret("db/cache"); err != nil {
		t.Fatal(err)
	}
	db2.mu.Lock()
	db2.loadErr = errors.New("db down")
	db2.writeErr = errors.New("db down")
	db2.mu.Unlock()
	if got, err := ks2.ResolveEntrySecret("db/cache"); err != nil || got != "ghs_cachedfake_0123456789abcd" {
		t.Fatalf("fail-stale cached resolve: ok=%v err=%v", got == "ghs_cachedfake_0123456789abcd", err)
	}
}

func TestKeyStoreImportLegacyRejectsCorruptBeforeWriting(t *testing.T) {
	_, raw := testMasterRaw(t)
	legacyPath := writeLegacyKeys(t, raw, map[string]string{
		"good/one": "ghs_goodimport_0123456789abcdef",
		"bad/one":  "ghs_badimport_0123456789abcdef",
	})
	// Corrupt one keys.json ciphertext in place (pre-import verification must abort).
	var kf keyFile
	blob, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(blob, &kf); err != nil {
		t.Fatal(err)
	}
	for _, rec := range kf.Entries {
		if rec.Name == "bad/one" {
			rec.Data = "AAAA" + rec.Data
		}
	}
	blob, _ = json.Marshal(&kf)
	if err := os.WriteFile(legacyPath, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	db := newFakeSecretStore()
	ks, err := OpenKeyStoreWithOptions(legacyPath, raw, nil, KeyStoreOptions{DB: db, Source: "db"})
	if err != nil {
		// Open validates key_check only; record decrypt happens at import/resolve.
		t.Fatalf("open corrupt legacy: %v", err)
	}
	if _, err := ks.ImportLegacy(context.Background()); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("import corrupt err = %v, want ErrKeyLocked", err)
	}
	rows, events := db.snapshot()
	if len(rows) != 0 || len(events) != 0 {
		t.Fatalf("corrupt import partially wrote: rows=%d events=%d", len(rows), len(events))
	}
}

func TestKeyStoreSourceValidationAndEmptyDB(t *testing.T) {
	_, raw := testMasterRaw(t)
	db := newFakeSecretStore()
	ks, err := OpenKeyStoreWithOptions(filepath.Join(t.TempDir(), KeystoreFile), raw, nil, KeyStoreOptions{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	if ks.KeySource() != "db" || len(ks.List()) != 0 {
		t.Fatalf("empty db open: source=%q entries=%d", ks.KeySource(), len(ks.List()))
	}
	if _, err := ks.ResolveEntrySecret("missing"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("missing resolve err = %v", err)
	}
	if err := ks.Delete("admin", "missing"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("missing delete err = %v", err)
	}
	_ = time.Now() // keep time import meaningful if assertions change
}
