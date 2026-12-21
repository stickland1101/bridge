package credbroker_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

func unifiedKeyInput(name, secret string) credbroker.KeyInput {
	return credbroker.KeyInput{
		Name: name, Kind: credbroker.KindGit, Username: "x-access-token",
		Upstream: "https://github.com",
		Policy: credbroker.KeyPolicy{
			Ops:   []string{credbroker.OpFetch, credbroker.OpPush},
			Repos: []string{"acme/demo"}, Refs: []string{"refs/heads/fix/*"},
		},
		Secret: secret,
	}
}

func dbFamilyBytes(t *testing.T, dbPath string) []byte {
	t.Helper()
	matches, err := filepath.Glob(dbPath + "*")
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for _, p := range matches {
		raw, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		out = append(out, raw...)
	}
	return out
}

func TestUnifiedDBKeystoreEndToEndAndNoPlaintext(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	spoolPath := filepath.Join(dir, "cred-events-spool.jsonl")
	keyPath := filepath.Join(dir, "keys.json")
	auditPath := filepath.Join(dir, "audit.jsonl")
	masterPath := filepath.Join(dir, "master.key")
	if err := credbroker.GenerateKeyMaster(masterPath); err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(masterPath)
	if err != nil {
		t.Fatal(err)
	}
	secret := "ghs_unifiedfake_0123456789abcdef"
	sink := credevents.OpenSink(credevents.Options{Path: dbPath, Spool: spoolPath})
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	audit.SetSink(credevents.NewBrokerAuditSink(sink))
	db := credevents.NewBrokerSecretStore(sink)
	ks, err := credbroker.OpenKeyStoreWithOptions(keyPath, master, audit, credbroker.KeyStoreOptions{
		DB: db, Source: "db",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.Put("admin", unifiedKeyInput("git/unified", secret), false); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := ks.Verify("git/unified"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got, err := ks.ResolveEntrySecret("git/unified"); err != nil || got != secret {
		t.Fatalf("resolve: ok=%v err=%v", got == secret, err)
	}
	// Metadata response surface contains neither value nor ciphertext.
	var rowData string
	err = func() error {
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			return err
		}
		defer rawDB.Close()
		return rawDB.QueryRow(`SELECT ciphertext FROM cred_secrets WHERE name=?`, "git/unified").Scan(&rowData)
	}()
	if err != nil {
		t.Fatalf("query ciphertext: %v", err)
	}
	listRaw, _ := json.Marshal(ks.List())
	if bytes.Contains(listRaw, []byte(secret)) || bytes.Contains(listRaw, []byte(rowData)) {
		t.Fatal("List leaked value or ciphertext")
	}
	if _, err := ks.Rotate("admin", "git/unified", "ghs_unifiedrotated_0123456789ab"); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if err := ks.Delete("admin", "git/unified"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	// DB/WAL/SHM family, keys.json mirror and JSONL audit contain no plaintext.
	for name, blob := range map[string][]byte{
		"db_family": dbFamilyBytes(t, dbPath),
		"keys.json": func() []byte { b, _ := os.ReadFile(keyPath); return b }(),
		"audit":     func() []byte { b, _ := os.ReadFile(auditPath); return b }(),
	} {
		if bytes.Contains(blob, []byte(secret)) || bytes.Contains(blob, []byte("ghs_unifiedrotated_0123456789ab")) {
			t.Fatalf("%s contains a plaintext credential", name)
		}
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	var secretsCount, eventCount int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM cred_secrets`).Scan(&secretsCount); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM cred_events WHERE event IN ('key.import','key.rotate','key.delete')`).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if secretsCount != 0 || eventCount < 3 {
		t.Fatalf("post-delete counts secrets=%d mutationEvents=%d", secretsCount, eventCount)
	}
}

func TestUnifiedDBSecretAndAuditShareTransaction(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	spoolPath := filepath.Join(dir, "cred-events-spool.jsonl")
	keyPath := filepath.Join(dir, "keys.json")
	masterPath := filepath.Join(dir, "master.key")
	if err := credbroker.GenerateKeyMaster(masterPath); err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(masterPath)
	if err != nil {
		t.Fatal(err)
	}
	// Create schema then force the cred_events insert to fail.
	st, err := credevents.Open(context.Background(), credevents.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`CREATE TRIGGER fail_cred_events BEFORE INSERT ON cred_events BEGIN SELECT RAISE(ABORT, 'forced audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}
	sink := credevents.OpenSink(credevents.Options{Path: dbPath, Spool: spoolPath})
	defer sink.Close()
	ks, err := credbroker.OpenKeyStoreWithOptions(keyPath, master, nil, credbroker.KeyStoreOptions{
		DB: credevents.NewBrokerSecretStore(sink), Source: "db",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.Put("admin", unifiedKeyInput("git/atomic", "ghs_atomicfake_0123456789abcdef"), false); err == nil {
		t.Fatal("Put succeeded although audit insert failed")
	}
	if len(ks.List()) != 0 {
		t.Fatal("rollback left entry in memory")
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("failed Put mirrored keys.json: %v", err)
	}
	if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
		t.Fatalf("failed Put spooled secret/event: %v", err)
	}
	check, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var n int
	if err := check.QueryRow(`SELECT COUNT(*) FROM cred_secrets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rolled-back Put left %d cred_secrets row(s)", n)
	}
	var events int
	if err := check.QueryRow(`SELECT COUNT(*) FROM cred_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("rolled-back Put left %d cred_events row(s)", events)
	}
	_ = time.Now()
}

func TestUnifiedDBImportLegacyOneTime(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	keyPath := filepath.Join(dir, "keys.json")
	masterPath := filepath.Join(dir, "master.key")
	if err := credbroker.GenerateKeyMaster(masterPath); err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(masterPath)
	if err != nil {
		t.Fatal(err)
	}
	// Legacy keys.json already holds an entry (no re-recording needed).
	legacy, err := credbroker.OpenKeyStore(keyPath, master, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Put("admin", unifiedKeyInput("git/legacy", "ghs_legacyimport_0123456789abc"), false); err != nil {
		t.Fatal(err)
	}
	sink := credevents.OpenSink(credevents.Options{Path: dbPath, Spool: filepath.Join(dir, "spool.jsonl")})
	defer sink.Close()
	ks, err := credbroker.OpenKeyStoreWithOptions(keyPath, master, nil, credbroker.KeyStoreOptions{
		DB: credevents.NewBrokerSecretStore(sink), Source: "db",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ks.ImportLegacy(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || res.Imported != 1 || res.Existing != 0 {
		t.Fatalf("import result = %+v", res)
	}
	if got, err := ks.ResolveEntrySecret("git/legacy"); err != nil || got != "ghs_legacyimport_0123456789abc" {
		t.Fatalf("resolve imported: ok=%v err=%v", got == "ghs_legacyimport_0123456789abc", err)
	}
	res2, err := ks.ImportLegacy(context.Background())
	if err != nil || res2.Imported != 0 || res2.Existing != 1 {
		t.Fatalf("second import = %+v err=%v", res2, err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	var rows, events int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM cred_secrets WHERE name='git/legacy'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM cred_events WHERE event='key.import.legacy'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || events != 1 {
		t.Fatalf("import persisted rows=%d events=%d, want 1/1", rows, events)
	}
	if bytes.Contains(dbFamilyBytes(t, dbPath), []byte("ghs_legacyimport_0123456789abc")) {
		t.Fatal("DB bytes contain imported plaintext")
	}
}
