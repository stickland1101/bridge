package credbroker_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

// These tests are the fail-first backtest gate for the credential keystore
// unified-DB payload (lane 6307). They use the real bridge.db schema/transaction
// adapter (not a fake SecretStore) for the five release invariants:
//   1. ciphertext in cred_secrets + secret/audit rows in one transaction
//   2. plaintext secret and master key material never in DB/keys.json/audit
//   3. dual-read: DB wins per name; cold DB outage falls back to keys.json
//   4. legacy import reconciliation counts and idempotent rerun
//   5. escape switch keys_json ignores DB rows and writes keys.json only

func gateDB(t *testing.T, dbPath, spoolPath string) (*credevents.Sink, credbroker.SecretStore) {
	t.Helper()
	sink := credevents.OpenSink(credevents.Options{Path: dbPath, Spool: spoolPath})
	return sink, credevents.NewBrokerSecretStore(sink)
}

func gateMaster(t *testing.T, path string) ([]byte, []byte, string) {
	t.Helper()
	if err := credbroker.GenerateKeyMaster(path); err != nil {
		t.Fatal(err)
	}
	rawFile, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(path)
	if err != nil {
		t.Fatal(err)
	}
	hexRaw := strings.TrimSpace(string(rawFile))
	if len(master) != credbroker.KeyMasterBytes || len(hexRaw) != credbroker.KeyMasterBytes*2 {
		t.Fatalf("master key file shape unexpected: decoded=%d hex=%d", len(master), len(hexRaw))
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("master key mode = %04o err=%v, want 0600", fi.Mode().Perm(), err)
	}
	return master, master, hexRaw
}

func gateAssertNoSecret(t *testing.T, label string, blob []byte, needles ...string) {
	t.Helper()
	for _, s := range needles {
		if s != "" && bytes.Contains(blob, []byte(s)) {
			t.Fatalf("%s contains forbidden plaintext/master-key material", label)
		}
	}
}

func gateQueryInt(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	return n
}

func TestCredSecretsDBBacktestGateCiphertextInDBMasterKeyAbsent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	spoolPath := filepath.Join(dir, "cred-events-spool.jsonl")
	keyPath := filepath.Join(dir, "state", "keys.json")
	auditPath := filepath.Join(dir, "state", "audit.jsonl")
	masterPath := filepath.Join(dir, "master.key")
	master, _, masterHex := gateMaster(t, masterPath)
	secret := "ghs_gatefake_0123456789abcdef01"
	initial, err := credbroker.OpenKeyStoreWithOptions(keyPath, master, nil, credbroker.KeyStoreOptions{DisableKeysJSONMirror: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := initial.Put("admin", unifiedKeyInput("git/gate-cipher", secret), false); err != nil {
		t.Fatalf("put legacy: %v", err)
	}
	// Keep the legacy file to prove the DB path does not depend on plaintext
	// and to verify it is encrypted too.
	keyRaw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	gateAssertNoSecret(t, "keys.json", keyRaw, secret, string(master), masterHex)
	fi, err := os.Stat(keyPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("keys.json mode = %04o err=%v, want 0600", fi.Mode().Perm(), err)
	}

	sink, store := gateDB(t, dbPath, spoolPath)
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(credevents.NewBrokerAuditSink(sink))
	ks, err := credbroker.OpenKeyStoreWithOptions(keyPath, master, audit, credbroker.KeyStoreOptions{
		DB: store, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatalf("open db mode: %v", err)
	}
	res, err := ks.ImportLegacy(context.Background())
	if err != nil || res.Total != 1 || res.Existing != 0 || res.Imported != 1 {
		t.Fatalf("initial import = %+v err=%v", res, err)
	}
	if err := ks.Verify("git/gate-cipher"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	got, err := ks.ResolveEntrySecret("git/gate-cipher")
	if err != nil || got != secret {
		t.Fatalf("resolve ok=%v err=%v", got == secret, err)
	}
	var name, cipher, nonce, ciphertext string
	var encVersion int
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rawDB.QueryRow(`SELECT name, cipher, enc_version, nonce, ciphertext FROM cred_secrets WHERE name=?`, "git/gate-cipher").
		Scan(&name, &cipher, &encVersion, &nonce, &ciphertext); err != nil {
		t.Fatalf("query cred_secrets: %v", err)
	}
	if name != "git/gate-cipher" || cipher != credbroker.CipherName || encVersion != 1 {
		t.Fatalf("row shape name=%q cipher=%q enc=%d", name, cipher, encVersion)
	}
	nonceRaw, err := base64.RawStdEncoding.DecodeString(nonce)
	if err != nil || len(nonceRaw) != 12 {
		t.Fatalf("nonce decode len=%d err=%v", len(nonceRaw), err)
	}
	ctRaw, err := base64.RawStdEncoding.DecodeString(ciphertext)
	if err != nil || len(ctRaw) < 16 {
		t.Fatalf("ciphertext decode len=%d err=%v", len(ctRaw), err)
	}
	if bytes.Contains(ctRaw, []byte(secret)) || strings.Contains(ciphertext, secret) {
		t.Fatal("ciphertext field contains plaintext secret")
	}
	if got := gateQueryInt(t, rawDB, `SELECT COUNT(*) FROM cred_events WHERE event='key.import.legacy'`); got != 1 {
		t.Fatalf("legacy import event count = %d, want 1", got)
	}
	var detail string
	if err := rawDB.QueryRow(`SELECT detail FROM cred_events WHERE event='key.import.legacy'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	gateAssertNoSecret(t, "cred_events.detail", []byte(detail), secret, string(master), masterHex)
	// Import is atomic with one audit row and idempotent on rerun.
	res2, err := ks.ImportLegacy(context.Background())
	if err != nil || res2.Total != 1 || res2.Existing != 1 || res2.Imported != 0 || len(res2.Names) != 0 {
		t.Fatalf("rerun import = %+v err=%v", res2, err)
	}
	if got := gateQueryInt(t, rawDB, `SELECT COUNT(*) FROM cred_events WHERE event='key.import.legacy'`); got != 1 {
		t.Fatalf("rerun import event count = %d, want 1", got)
	}
	rawDB.Close()
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	auditRaw, _ := os.ReadFile(auditPath)
	gateAssertNoSecret(t, "db_family", dbFamilyBytes(t, dbPath), secret, string(master), masterHex)
	gateAssertNoSecret(t, "keys.json", keyRaw, secret, string(master), masterHex)
	gateAssertNoSecret(t, "audit.jsonl", auditRaw, secret, string(master), masterHex)
	// Metadata/list output must not return value or ciphertext.
	listRaw, _ := json.Marshal(ks.List())
	gateAssertNoSecret(t, "List()", listRaw, secret, ciphertext, string(master), masterHex)
}

type gateFailStore struct{ err error }

func (f gateFailStore) LoadSecrets(context.Context) ([]credbroker.SecretRecord, error) {
	return nil, f.err
}
func (f gateFailStore) UpsertSecretWithEvent(context.Context, credbroker.SecretRecord, credbroker.Event) error {
	return f.err
}
func (f gateFailStore) ImportSecretsWithEvent(context.Context, []credbroker.SecretRecord, credbroker.Event) error {
	return f.err
}
func (f gateFailStore) DeleteSecretWithEvent(context.Context, string, credbroker.Event) error {
	return f.err
}

func TestCredSecretsDBBacktestGateDualReadDBWinsAndFallback(t *testing.T) {
	dir := t.TempDir()
	masterPath := filepath.Join(dir, "master.key")
	master, _, _ := gateMaster(t, masterPath)
	legacyPath := filepath.Join(dir, "state", "keys.json")
	legacySecret := "ghs_gatelegacy_0123456789abcd"
	dbSecret := "ghs_gatedbwins_0123456789abcd"
	if _, err := os.Stat(filepath.Dir(legacyPath)); err != nil {
		if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	legacyKS, err := credbroker.OpenKeyStore(legacyPath, master, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyKS.Put("admin", unifiedKeyInput("legacy/only", legacySecret), false); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyKS.Put("admin", unifiedKeyInput("same/name", legacySecret), false); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "bridge.db")
	sink1, store1 := gateDB(t, dbPath, filepath.Join(dir, "spool1.jsonl"))
	seedKS, err := credbroker.OpenKeyStoreWithOptions(filepath.Join(dir, "seed-keys.json"), master, nil, credbroker.KeyStoreOptions{
		DB: store1, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedKS.Put("admin", unifiedKeyInput("same/name", dbSecret), false); err != nil {
		t.Fatal(err)
	}
	if err := sink1.Close(); err != nil {
		t.Fatal(err)
	}

	sink2, store2 := gateDB(t, dbPath, filepath.Join(dir, "spool2.jsonl"))
	defer sink2.Close()
	ks, err := credbroker.OpenKeyStoreWithOptions(legacyPath, master, nil, credbroker.KeyStoreOptions{
		DB: store2, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ks.ResolveEntrySecret("same/name"); err != nil || got != dbSecret {
		t.Fatalf("DB did not win same/name: ok=%v err=%v", got == dbSecret, err)
	}
	if got, err := ks.ResolveEntrySecret("legacy/only"); err != nil || got != legacySecret {
		t.Fatalf("dual-read legacy/only: ok=%v err=%v", got == legacySecret, err)
	}

	// Cold-start DB outage: keys.json is served as last-known-good, writes fail
	// closed and never mutate keys.json.
	before, _ := os.ReadFile(legacyPath)
	failKS, err := credbroker.OpenKeyStoreWithOptions(legacyPath, master, nil, credbroker.KeyStoreOptions{
		DB: gateFailStore{err: errors.New("database unavailable")}, Source: "db",
	})
	if err != nil {
		t.Fatalf("cold DB outage must fall back, got %v", err)
	}
	if failKS.DBError() == "" {
		t.Fatal("cold DB outage did not record DBError")
	}
	if got, err := failKS.ResolveEntrySecret("legacy/only"); err != nil || got != legacySecret {
		t.Fatalf("fallback resolve legacy/only: ok=%v err=%v", got == legacySecret, err)
	}
	if _, err := failKS.Put("admin", unifiedKeyInput("legacy/only", "ghs_gatewritefail_0123456789"), false); err == nil {
		t.Fatal("put succeeded while DB unavailable")
	}
	after, _ := os.ReadFile(legacyPath)
	if !bytes.Equal(before, after) {
		t.Fatal("failed DB write mutated fallback keys.json")
	}
}

func TestCredSecretsDBBacktestGateImportCountsAndCorruptAbort(t *testing.T) {
	dir := t.TempDir()
	masterPath := filepath.Join(dir, "master.key")
	master, _, _ := gateMaster(t, masterPath)
	legacyPath := filepath.Join(dir, "state", "keys.json")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	legacySecret := "ghs_gateimportlegacy_012345"
	dbSecret := "ghs_gateimportdb_0123456789"
	keysJSON, err := credbroker.OpenKeyStore(legacyPath, master, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keysJSON.Put("admin", unifiedKeyInput("legacy/existing", legacySecret), false); err != nil {
		t.Fatal(err)
	}
	if _, err := keysJSON.Put("admin", unifiedKeyInput("legacy/new", "ghs_gateimportnew_0123456789"), false); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "bridge.db")
	sink1, store1 := gateDB(t, dbPath, filepath.Join(dir, "spool1.jsonl"))
	seed, err := credbroker.OpenKeyStoreWithOptions(filepath.Join(dir, "seed-keys.json"), master, nil, credbroker.KeyStoreOptions{
		DB: store1, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Put("admin", unifiedKeyInput("legacy/existing", dbSecret), false); err != nil {
		t.Fatal(err)
	}
	if err := sink1.Close(); err != nil {
		t.Fatal(err)
	}

	sink2, store2 := gateDB(t, dbPath, filepath.Join(dir, "spool2.jsonl"))
	audit, err := credbroker.OpenAuditLog(filepath.Join(dir, "state", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(credevents.NewBrokerAuditSink(sink2))
	ks, err := credbroker.OpenKeyStoreWithOptions(legacyPath, master, audit, credbroker.KeyStoreOptions{
		DB: store2, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ks.ImportLegacy(context.Background())
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Total != 2 || res.Existing != 1 || res.Imported != 1 || len(res.Names) != 1 || res.Names[0] != "legacy/new" {
		t.Fatalf("import counts = total:%d existing:%d imported:%d names:%v",
			res.Total, res.Existing, res.Imported, res.Names)
	}
	if got, err := ks.ResolveEntrySecret("legacy/existing"); err != nil || got != dbSecret {
		t.Fatalf("existing entry overwritten: ok=%v err=%v", got == dbSecret, err)
	}
	if got, err := ks.ResolveEntrySecret("legacy/new"); err != nil || got != "ghs_gateimportnew_0123456789" {
		t.Fatalf("new entry import resolve: ok=%v err=%v", got == "ghs_gateimportnew_0123456789", err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := gateQueryInt(t, rawDB, `SELECT COUNT(*) FROM cred_secrets`); got != 2 {
		t.Fatalf("cred_secrets count = %d, want 2", got)
	}
	if got := gateQueryInt(t, rawDB, `SELECT COUNT(*) FROM cred_events WHERE event='key.import.legacy'`); got != 1 {
		t.Fatalf("legacy import event count = %d, want 1", got)
	}
	res2, err := ks.ImportLegacy(context.Background())
	if err != nil || res2.Total != 2 || res2.Existing != 2 || res2.Imported != 0 || len(res2.Names) != 0 {
		t.Fatalf("idempotent rerun = total:%d existing:%d imported:%d names:%v err=%v",
			res2.Total, res2.Existing, res2.Imported, res2.Names, err)
	}
	if got := gateQueryInt(t, rawDB, `SELECT COUNT(*) FROM cred_events WHERE event='key.import.legacy'`); got != 1 {
		t.Fatalf("rerun added import event rows: %d", got)
	}
	rawDB.Close()
	if err := sink2.Close(); err != nil {
		t.Fatal(err)
	}

	// Corrupt legacy ciphertext must abort before any secret or event write.
	corruptDir := t.TempDir()
	corruptPath := filepath.Join(corruptDir, "keys.json")
	corruptKS, err := credbroker.OpenKeyStore(corruptPath, master, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := corruptKS.Put("admin", unifiedKeyInput("good/one", "ghs_gategood_0123456789abcdef"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := corruptKS.Put("admin", unifiedKeyInput("bad/one", "ghs_gatebad_0123456789abcdef"), false); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(corruptPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(blob, &doc); err != nil {
		t.Fatal(err)
	}
	entries, _ := doc["entries"].([]any)
	mutated := false
	for _, e := range entries {
		m, _ := e.(map[string]any)
		if m["name"] == "bad/one" {
			m["ciphertext"] = "AAAA" + m["ciphertext"].(string)
			mutated = true
		}
	}
	if !mutated {
		t.Fatal("failed to locate bad/one entry in keys.json")
	}
	blob, _ = json.Marshal(doc)
	if err := os.WriteFile(corruptPath, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	cDB := filepath.Join(corruptDir, "bridge.db")
	cSink, cStore := gateDB(t, cDB, filepath.Join(corruptDir, "spool.jsonl"))
	defer cSink.Close()
	cKS, err := credbroker.OpenKeyStoreWithOptions(corruptPath, master, nil, credbroker.KeyStoreOptions{
		DB: cStore, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatalf("open corrupt store: %v", err)
	}
	if _, err := cKS.ImportLegacy(context.Background()); err == nil {
		t.Fatal("corrupt legacy import unexpectedly succeeded")
	}
	cRaw, err := sql.Open("sqlite", cDB)
	if err != nil {
		t.Fatal(err)
	}
	defer cRaw.Close()
	if got := gateQueryInt(t, cRaw, `SELECT COUNT(*) FROM cred_secrets`); got != 0 {
		t.Fatalf("corrupt import partially wrote secrets: %d", got)
	}
	if got := gateQueryInt(t, cRaw, `SELECT COUNT(*) FROM cred_events WHERE event='key.import.legacy'`); got != 0 {
		t.Fatalf("corrupt import wrote event rows: %d", got)
	}
}

func TestCredSecretsDBBacktestGateEscapeSwitch(t *testing.T) {
	dir := t.TempDir()
	masterPath := filepath.Join(dir, "master.key")
	master, _, masterHex := gateMaster(t, masterPath)
	dbSecret := "ghs_gateescape_db_0123456789"
	escapeSecret := "ghs_gateescape_file_012345"
	dbPath := filepath.Join(dir, "bridge.db")
	seedKeysPath := filepath.Join(dir, "seed", "keys.json")
	if err := os.MkdirAll(filepath.Dir(seedKeysPath), 0o700); err != nil {
		t.Fatal(err)
	}
	seedLegacy, err := credbroker.OpenKeyStore(seedKeysPath, master, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedLegacy.Put("admin", unifiedKeyInput("db/only", dbSecret), false); err != nil {
		t.Fatal(err)
	}
	sink, store := gateDB(t, dbPath, filepath.Join(dir, "spool.jsonl"))
	defer sink.Close()
	dbSeed, err := credbroker.OpenKeyStoreWithOptions(filepath.Join(dir, "seed-unused", "keys.json"), master, nil, credbroker.KeyStoreOptions{
		DB: store, Source: "db", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbSeed.Put("admin", unifiedKeyInput("db/only", dbSecret), false); err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var beforeCT string
	if err := rawDB.QueryRow(`SELECT ciphertext FROM cred_secrets WHERE name='db/only'`).Scan(&beforeCT); err != nil {
		t.Fatal(err)
	}
	if got := gateQueryInt(t, rawDB, `SELECT COUNT(*) FROM cred_secrets`); got != 1 {
		t.Fatalf("seed cred_secrets count = %d, want 1", got)
	}
	rawDB.Close()

	escapePath := filepath.Join(dir, "escape", "keys.json")
	if err := os.MkdirAll(filepath.Dir(escapePath), 0o700); err != nil {
		t.Fatal(err)
	}
	escapeKS, err := credbroker.OpenKeyStore(escapePath, master, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := escapeKS.Put("admin", unifiedKeyInput("db/only", escapeSecret), false); err != nil {
		t.Fatal(err)
	}
	if _, err := escapeKS.Put("admin", unifiedKeyInput("escape/only", escapeSecret), false); err != nil {
		t.Fatal(err)
	}
	ks, err := credbroker.OpenKeyStoreWithOptions(escapePath, master, nil, credbroker.KeyStoreOptions{
		DB: store, Source: "keys_json", DisableKeysJSONMirror: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ks.KeySource() != "keys_json" {
		t.Fatalf("escape source = %q, want keys_json", ks.KeySource())
	}
	if got, err := ks.ResolveEntrySecret("db/only"); err != nil || got != escapeSecret {
		t.Fatalf("escape switch did not read keys.json row: ok=%v err=%v", got == escapeSecret, err)
	}
	if got, err := ks.ResolveEntrySecret("escape/only"); err != nil || got != escapeSecret {
		t.Fatalf("escape/only resolve: ok=%v err=%v", got == escapeSecret, err)
	}
	if _, err := ks.Put("admin", unifiedKeyInput("escape/new", escapeSecret), false); err != nil {
		t.Fatal(err)
	}
	// Verify writes landed in keys.json, not cred_secrets.
	afterEscape, _ := os.ReadFile(escapePath)
	if !bytes.Contains(afterEscape, []byte("escape/new")) {
		t.Fatal("escape write missing from keys.json")
	}
	gateAssertNoSecret(t, "escape keys.json", afterEscape, escapeSecret, string(master), masterHex)
	rawDB2, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB2.Close()
	if got := gateQueryInt(t, rawDB2, `SELECT COUNT(*) FROM cred_secrets`); got != 1 {
		t.Fatalf("escape mode wrote cred_secrets rows: %d", got)
	}
	var afterCT string
	if err := rawDB2.QueryRow(`SELECT ciphertext FROM cred_secrets WHERE name='db/only'`).Scan(&afterCT); err != nil {
		t.Fatal(err)
	}
	if afterCT != beforeCT {
		t.Fatal("escape mode mutated DB row ciphertext")
	}
}
