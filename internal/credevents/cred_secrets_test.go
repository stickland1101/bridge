package credevents

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

// FAIL_TO_PASS: unified bridge.db must own the encrypted credential store in
// cred_secrets (schema migration), not only cred_events/cred_capabilities.
func TestCredSecretsTableExistsAfterOpen(t *testing.T) {
	st, _ := openTemp(t, time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC))
	ctx := context.Background()
	var name string
	err := st.db.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name='cred_secrets'`).Scan(&name)
	if err != nil || name != "cred_secrets" {
		t.Fatalf("cred_secrets table missing after Open: name=%q err=%v", name, err)
	}
}

func TestSecretRowsCiphertextOnlyAtomicAndImportDelete(t *testing.T) {
	st, path := openTemp(t, time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC))
	ctx := context.Background()
	plain := "ghs_never_in_db_0123456789abcdef"
	mk := func(name, ct string) SecretRow {
		return SecretRow{
			Name: name, Kind: "git", Cipher: "aes-256-gcm", EncVersion: 1,
			Nonce: "AAAAAAAAAAAAAAAA", Ciphertext: ct, Version: 1,
			Fingerprint: "fp-fake", Username: "x-access-token", Upstream: "https://github.com",
			PolicyJSON:  `{"ops":["fetch"],"repos":["acme/demo"]}`,
			CreatedAtMS: 1000, UpdatedAtMS: 2000,
		}
	}
	ct := "ZmFrZS1jaXBoZXJ0ZXh0LW5vdC1wbGFpbg"
	if err := st.UpsertSecretWithEvent(ctx, mk("git/one", ct), Event{
		Event: "key.import", Entry: "git/one", Kind: "git", Decision: "allow", Result: "ok",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	rows, err := st.LoadSecrets(ctx)
	if err != nil || len(rows) != 1 || rows[0].Ciphertext != ct || rows[0].Name != "git/one" {
		t.Fatalf("load secrets rows=%d err=%v", len(rows), err)
	}
	evs, err := st.QueryEvents(ctx, EventQuery{Event: "key.import"})
	if err != nil || len(evs) != 1 {
		t.Fatalf("key.import events=%d err=%v", len(evs), err)
	}
	// Secret plaintext and even raw cipher provided never appear as plain col;
	// this layer stores the ciphertext field verbatim and no plaintext value.
	if bytes.Contains(readDBFamily(t, path), []byte(plain)) {
		t.Fatal("db bytes contain fake plaintext")
	}

	// Invalid secret row: audit insert rolls back with row (no event).
	bad := mk("git/bad", "")
	err = st.UpsertSecretWithEvent(ctx, bad, Event{Event: "key.import.bad", Entry: "git/bad"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid secret err = %v, want ErrInvalid", err)
	}
	if evs, _ := st.QueryEvents(ctx, EventQuery{Event: "key.import.bad"}); len(evs) != 0 {
		t.Fatal("failed secret tx left its audit event")
	}

	// Import batch is all-or-nothing: one invalid row rolls back valid rows+event.
	err = st.ImportSecretsWithEvent(ctx, []SecretRow{
		mk("git/batch-a", ct), mk("git/batch-b", ""),
	}, Event{Event: "key.import.legacy", Detail: "source=keys.json"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid import err = %v, want ErrInvalid", err)
	}
	rows, _ = st.LoadSecrets(ctx)
	if len(rows) != 1 {
		t.Fatalf("failed import partially wrote: rows=%d", len(rows))
	}
	if evs, _ := st.QueryEvents(ctx, EventQuery{Event: "key.import.legacy"}); len(evs) != 0 {
		t.Fatal("failed import left audit event")
	}
	// Valid batch writes all rows + one event.
	if err := st.ImportSecretsWithEvent(ctx, []SecretRow{
		mk("git/batch-a", ct), mk("git/batch-b", ct),
	}, Event{Event: "key.import.legacy", Detail: "source=keys.json entries=2"}); err != nil {
		t.Fatalf("import: %v", err)
	}
	rows, _ = st.LoadSecrets(ctx)
	if len(rows) != 3 {
		t.Fatalf("after import rows=%d", len(rows))
	}

	// Audit insert failure rolls back the secret mutation (same transaction).
	if _, err := st.db.Exec(`CREATE TRIGGER test_fail_events BEFORE INSERT ON cred_events
		BEGIN SELECT RAISE(ABORT, 'forced audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	err = st.UpsertSecretWithEvent(ctx, mk("git/triggered", ct), Event{Event: "key.import.triggered"})
	if err == nil {
		t.Fatal("upsert succeeded despite trigger abort")
	}
	rows, _ = st.LoadSecrets(ctx)
	if len(rows) != 3 {
		t.Fatalf("triggered failure wrote secret row: rows=%d", len(rows))
	}
	err = st.DeleteSecretWithEvent(ctx, "git/one", Event{Event: "key.delete"})
	if err == nil {
		t.Fatal("delete succeeded despite audit trigger abort")
	}
	rows, _ = st.LoadSecrets(ctx)
	if len(rows) != 3 {
		t.Fatal("failed delete removed row")
	}
	if _, err := st.db.Exec(`DROP TRIGGER test_fail_events`); err != nil {
		t.Fatal(err)
	}

	// Delete removes row and writes audit atomically; missing is ErrNotFound.
	if err := st.DeleteSecretWithEvent(ctx, "git/one", Event{Event: "key.delete", Entry: "git/one"}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := st.DeleteSecretWithEvent(ctx, "git/one", Event{Event: "key.delete", Entry: "git/one"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing delete err = %v, want ErrNotFound", err)
	}
	rows, _ = st.LoadSecrets(ctx)
	if len(rows) != 2 {
		t.Fatalf("after delete rows=%d", len(rows))
	}
	if evs, _ := st.QueryEvents(ctx, EventQuery{Event: "key.delete"}); len(evs) != 1 {
		t.Fatalf("key.delete events=%d, want 1", len(evs))
	}
}
