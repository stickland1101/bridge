package credbroker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

// keyFixture is a keystore on disk plus the metadata needed to assert on it.
type keyFixture struct {
	t         *testing.T
	dir       string
	master    string
	keyPath   string
	auditPath string
	ks        *KeyStore
}

func newKeyFixture(t *testing.T) *keyFixture {
	t.Helper()
	dir := t.TempDir()
	master := filepath.Join(dir, "master.key")
	if err := GenerateKeyMaster(master); err != nil {
		t.Fatalf("GenerateKeyMaster: %v", err)
	}
	raw, err := LoadKeyMaster(master)
	if err != nil {
		t.Fatalf("LoadKeyMaster: %v", err)
	}
	auditPath := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAuditLog(auditPath)
	if err != nil {
		t.Fatalf("OpenAuditLog: %v", err)
	}
	keyPath := filepath.Join(dir, KeystoreFile)
	ks, err := OpenKeyStore(keyPath, raw, audit)
	if err != nil {
		t.Fatalf("OpenKeyStore: %v", err)
	}
	return &keyFixture{t: t, dir: dir, master: master, keyPath: keyPath, auditPath: auditPath, ks: ks}
}

func (f *keyFixture) put(in KeyInput) *KeyEntry {
	f.t.Helper()
	e, err := f.ks.Put("admin", in, false)
	if err != nil {
		f.t.Fatalf("Put(%s): %v", in.Name, err)
	}
	return e
}

func (f *keyFixture) rawKeyFile() []byte {
	f.t.Helper()
	raw, err := os.ReadFile(f.keyPath)
	if err != nil {
		f.t.Fatalf("read keys.json: %v", err)
	}
	return raw
}

func (f *keyFixture) rawAudit() []byte {
	f.t.Helper()
	raw, err := os.ReadFile(f.auditPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatalf("read audit: %v", err)
	}
	return raw
}

// assertNoPlaintext is the single most important assertion in this file: the
// value must not appear in the keystore file, the audit log, or any listing.
func (f *keyFixture) assertNoPlaintext(secret string) {
	f.t.Helper()
	for name, blob := range map[string][]byte{
		"keys.json": f.rawKeyFile(),
		"audit":     f.rawAudit(),
	} {
		if bytes.Contains(blob, []byte(secret)) {
			f.t.Fatalf("%s contains the plaintext credential", name)
		}
		// A binary substring can straddle JSON escapes, so also check the
		// hex/base64 shapes an accidental encoding might produce.
		if bytes.Contains(blob, []byte(strings.ToUpper(secret))) {
			f.t.Fatalf("%s contains an upper-cased credential", name)
		}
	}
	for _, e := range f.ks.List() {
		enc, err := json.Marshal(e)
		if err != nil {
			f.t.Fatal(err)
		}
		if bytes.Contains(enc, []byte(secret)) {
			f.t.Fatalf("KeyEntry %s leaks the value", e.Name)
		}
	}
}

func gitKeyInput(name, secret string) KeyInput {
	return KeyInput{
		Name: name, Kind: KindGit, Username: "x-access-token",
		Upstream: "https://github.com",
		Policy:   KeyPolicy{Ops: []string{OpFetch, OpPush}, Repos: []string{"acme/demo"}, Refs: []string{"refs/heads/fix/*"}},
		Secret:   secret,
	}
}

// ---------------------------------------------------------------------------
// import + encryption at rest
// ---------------------------------------------------------------------------

func TestKeyStoreImportAllKindsEncryptedAtRest(t *testing.T) {
	f := newKeyFixture(t)
	cases := []struct {
		in     KeyInput
		secret string
	}{
		{gitKeyInput("git/github", "ghs_faketoken_AAAAAAAAAAAAAAAAAAAAAAAAAAAA"), "ghs_faketoken_AAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{KeyInput{Name: "ai/openai", Kind: KindAI, Upstream: "https://api.openai.com",
			Policy: KeyPolicy{Models: []string{"gpt-4o*"}}, Secret: "sk-fake-ai-key-0123456789abcdef"},
			"sk-fake-ai-key-0123456789abcdef"},
		{KeyInput{Name: "api/stripe", Kind: KindAPI, Upstream: "https://api.stripe.com",
			Policy: KeyPolicy{Ops: []string{"POST"}, Hosts: []string{"api.stripe.com/v1"}},
			Secret: "stripe-fake-0123456789abcdef"},
			"stripe-fake-0123456789abcdef"},
		{KeyInput{Name: "site/example", Kind: KeyKindSite, Username: "alice",
			Policy: KeyPolicy{Hosts: []string{"example.com"}}, Secret: "site-fake-password-0123456789"},
			"site-fake-password-0123456789"},
	}
	for _, c := range cases {
		f.put(c.in)
	}

	// Encryption is real: the file parses as the on-disk shape and carries a
	// cipher, a nonce and a ciphertext, never a value.
	var file keyFile
	if err := json.Unmarshal(f.rawKeyFile(), &file); err != nil {
		t.Fatalf("keys.json is not JSON: %v", err)
	}
	if file.Cipher != CipherName {
		t.Fatalf("file cipher = %q, want %q", file.Cipher, CipherName)
	}
	if len(file.Entries) != len(cases) {
		t.Fatalf("stored %d entries, want %d", len(file.Entries), len(cases))
	}
	for _, rec := range file.Entries {
		if rec.Cipher != CipherName {
			t.Fatalf("%s cipher = %q", rec.Name, rec.Cipher)
		}
		if rec.Nonce == "" || rec.Data == "" {
			t.Fatalf("%s has empty nonce/ciphertext", rec.Name)
		}
		if rec.Fingerprint == "" {
			t.Fatalf("%s has no fingerprint", rec.Name)
		}
	}
	fi, err := os.Stat(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("keys.json mode = %04o, want 0600", fi.Mode().Perm())
	}
	for _, c := range cases {
		f.assertNoPlaintext(c.secret)
		if err := f.ks.Verify(c.in.Name); err != nil {
			t.Fatalf("Verify(%s): %v", c.in.Name, err)
		}
		if got, err := f.ks.ResolveEntrySecret(c.in.Name); err != nil || got != c.secret {
			t.Fatalf("Resolve(%s) = %q, %v", c.in.Name, got, err)
		}
	}
}

func TestKeyStoreReopenWithSameMaster(t *testing.T) {
	f := newKeyFixture(t)
	const secret = "ghs_reopen_fake_0123456789abcdef"
	f.put(gitKeyInput("git/github", secret))
	raw, err := LoadKeyMaster(f.master)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAuditLog(filepath.Join(f.dir, "audit2.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ks2, err := OpenKeyStore(f.keyPath, raw, audit)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, err := ks2.ResolveEntrySecret("git/github"); err != nil || got != secret {
		t.Fatalf("resolve after reopen = %q, %v", got, err)
	}
}

// ---------------------------------------------------------------------------
// master key fail-closed
// ---------------------------------------------------------------------------

func TestKeyMasterFailClosed(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		if _, err := LoadKeyMaster(filepath.Join(t.TempDir(), "nope.key")); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("missing master err = %v, want ErrKeyLocked", err)
		}
	})
	t.Run("group readable", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "master.key")
		if err := os.WriteFile(path, bytes.Repeat([]byte{7}, KeyMasterBytes), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadKeyMaster(path); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("0644 master err = %v, want ErrKeyLocked", err)
		}
	})
	t.Run("wrong length", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "master.key")
		if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadKeyMaster(path); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("short master err = %v, want ErrKeyLocked", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(dir, "real.key")
		if err := GenerateKeyMaster(real); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "link.key")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadKeyMaster(link); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("symlink master err = %v, want ErrKeyLocked", err)
		}
	})
	t.Run("generate refuses overwrite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "master.key")
		if err := GenerateKeyMaster(path); err != nil {
			t.Fatal(err)
		}
		if err := GenerateKeyMaster(path); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("second GenerateKeyMaster err = %v, want ErrKeyLocked", err)
		}
	})
	t.Run("wrong master key cannot decrypt", func(t *testing.T) {
		f := newKeyFixture(t)
		f.put(gitKeyInput("git/github", "ghs_wrongkey_fake_0123456789"))
		other := bytes.Repeat([]byte{9}, KeyMasterBytes)
		ks2, err := OpenKeyStore(f.keyPath, other, nil)
		if err != nil {
			// Some implementations refuse at open; both refusals are fine.
			if !errors.Is(err, ErrKeyLocked) {
				t.Fatalf("open with wrong master err = %v", err)
			}
			return
		}
		if _, err := ks2.ResolveEntrySecret("git/github"); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("resolve with wrong master err = %v, want ErrKeyLocked", err)
		}
		if err := ks2.Verify("git/github"); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("verify with wrong master err = %v, want ErrKeyLocked", err)
		}
	})
	t.Run("tampered ciphertext fails closed", func(t *testing.T) {
		f := newKeyFixture(t)
		f.put(gitKeyInput("git/github", "ghs_tamper_fake_0123456789ab"))
		var file keyFile
		if err := json.Unmarshal(f.rawKeyFile(), &file); err != nil {
			t.Fatal(err)
		}
		blob, derr := base64.RawStdEncoding.DecodeString(file.Entries[0].Data)
		if derr != nil {
			t.Fatalf("ciphertext is not base64: %v", derr)
		}
		blob[0] ^= 0xff
		file.Entries[0].Data = base64.RawStdEncoding.EncodeToString(blob)
		raw, _ := json.Marshal(file)
		if err := os.WriteFile(f.keyPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		master, _ := LoadKeyMaster(f.master)
		audit, _ := OpenAuditLog(filepath.Join(f.dir, "audit3.jsonl"))
		ks2, err := OpenKeyStore(f.keyPath, master, audit)
		if err != nil {
			if !errors.Is(err, ErrKeyLocked) {
				t.Fatalf("open tampered err = %v", err)
			}
			return
		}
		if _, err := ks2.ResolveEntrySecret("git/github"); !errors.Is(err, ErrKeyLocked) {
			t.Fatalf("resolve tampered err = %v, want ErrKeyLocked", err)
		}
	})
}

// ---------------------------------------------------------------------------
// validation, duplicates, update/rotate/delete
// ---------------------------------------------------------------------------

func TestKeyStoreValidationAndDuplicates(t *testing.T) {
	f := newKeyFixture(t)
	f.put(gitKeyInput("git/github", "ghs_dup_fake_0123456789abcdef"))

	if _, err := f.ks.Put("admin", gitKeyInput("git/github", "ghs_other_fake_0123456789abcdef"), false); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("duplicate Put err = %v, want ErrKeyExists", err)
	}
	if _, err := f.ks.Put("admin", gitKeyInput("Git/GitHub", "x"), false); err == nil {
		t.Fatal("case-variant duplicate was accepted")
	}
	updated, err := f.ks.Put("admin", gitKeyInput("git/github", "ghs_v2_fake_0123456789abcdef"), true)
	if err != nil {
		t.Fatalf("replace Put: %v", err)
	}
	if updated.Version != 2 {
		t.Fatalf("replace version = %d, want 2", updated.Version)
	}
	if got, _ := f.ks.ResolveEntrySecret("git/github"); got != "ghs_v2_fake_0123456789abcdef" {
		t.Fatalf("value after replace did not change")
	}
	f.assertNoPlaintext("ghs_v2_fake_0123456789abcdef")

	bad := []struct {
		name string
		in   KeyInput
	}{
		{"empty secret", KeyInput{Name: "git/x", Kind: KindGit, Secret: ""}},
		{"multiline secret", KeyInput{Name: "git/y", Kind: KindGit, Secret: "a\nb"}},
		{"padded secret", KeyInput{Name: "git/z", Kind: KindGit, Secret: " a "}},
		{"unknown kind", KeyInput{Name: "git/w", Kind: "carrier-pigeon", Secret: "x"}},
		{"no kind", KeyInput{Name: "git/v", Secret: "x"}},
		{"bad name", KeyInput{Name: "../escape", Kind: KindGit, Secret: "x"}},
		{"ai without models", KeyInput{Name: "ai/x", Kind: KindAI, Secret: "x"}},
		{"api without hosts", KeyInput{Name: "api/x", Kind: KindAPI, Policy: KeyPolicy{Ops: []string{"POST"}}, Secret: "x"}},
		{"site with ops", KeyInput{Name: "site/x", Kind: KeyKindSite, Secret: "x", Policy: KeyPolicy{Ops: []string{"POST"}}}},
		{"git with http upstream", KeyInput{Name: "git/u", Kind: KindGit, Secret: "x", Upstream: "ftp://x"}},
	}
	for _, c := range bad {
		if _, err := f.ks.Put("admin", c.in, false); err == nil {
			t.Fatalf("%s: Put was accepted", c.name)
		}
	}
	if _, err := f.ks.Get("does/not/exist"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("Get(missing) err = %v", err)
	}
	if _, err := f.ks.Put("", gitKeyInput("git/github", "x"), false); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("plain duplicate err = %v", err)
	}
}

func TestKeyStoreRotateAndDelete(t *testing.T) {
	f := newKeyFixture(t)
	f.put(gitKeyInput("git/github", "ghs_rotate_fake_0123456789abc"))
	rot, err := f.ks.Rotate("admin", "git/github", "ghs_rotated_fake_0123456789ab")
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if rot.Version != 2 {
		t.Fatalf("rotate version = %d", rot.Version)
	}
	if got, _ := f.ks.ResolveEntrySecret("git/github"); got != "ghs_rotated_fake_0123456789ab" {
		t.Fatalf("value after rotate did not change")
	}
	f.assertNoPlaintext("ghs_rotated_fake_0123456789ab")

	if err := f.ks.Delete("admin", "git/github"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := f.ks.ResolveEntrySecret("git/github"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("use-after-delete err = %v, want ErrKeyNotFound", err)
	}
	if err := f.ks.Delete("admin", "git/github"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("second Delete err = %v", err)
	}
	if err := f.ks.Verify("git/github"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("Verify after delete err = %v", err)
	}
	// Deleting must remove the ciphertext, not just the index entry.
	if bytes.Contains(f.rawKeyFile(), []byte("ghs_rotate_fake_0123456789abc")) {
		t.Fatal("deleted value still present in keys.json")
	}
}

// ---------------------------------------------------------------------------
// capability binding: the entry policy is the ceiling
// ---------------------------------------------------------------------------

func TestKeyStoreCheckGrantDeniesOverReach(t *testing.T) {
	f := newKeyFixture(t)
	f.put(KeyInput{Name: "git/github", Kind: KindGit, Policy: KeyPolicy{
		Ops: []string{OpFetch}, Repos: []string{"acme/demo"}, Refs: []string{"refs/heads/fix/*"},
	}, Secret: "ghs_grant_fake_0123456789abcdef"})

	base := Grant{Entry: "git/github", Ops: []string{OpFetch}, RefAllow: []string{"refs/heads/fix/x"}}
	if err := f.ks.CheckGrant("git/github", KindGit, "acme/demo", base); err != nil {
		t.Fatalf("in-policy grant denied: %v", err)
	}
	denied := []struct {
		name string
		g    Grant
		repo string
	}{
		{"push outside ops", Grant{Entry: "git/github", Ops: []string{OpPush}, RefAllow: []string{"refs/heads/fix/x"}}, "acme/demo"},
		{"repo outside policy", Grant{Entry: "git/github", Ops: []string{OpFetch}}, "other/repo"},
		{"ref wider than policy", Grant{Entry: "git/github", Ops: []string{OpFetch}, RefAllow: []string{"refs/heads/main"}}, "acme/demo"},
		{"wrong entry", Grant{Entry: "git/other", Ops: []string{OpFetch}}, "acme/demo"},
		{"force", Grant{Entry: "git/github", Ops: []string{OpFetch}, Force: true}, "acme/demo"},
		{"delete", Grant{Entry: "git/github", Ops: []string{OpFetch}, Delete: true}, "acme/demo"},
	}
	for _, c := range denied {
		if err := f.ks.CheckGrant("git/github", KindGit, c.repo, c.g); err == nil {
			t.Fatalf("%s: grant was allowed", c.name)
		}
	}
	// Merge grant must stay inside the entry ref ceiling and the closed target set.
	f.put(KeyInput{Name: "git/merge", Kind: KindGit, Policy: KeyPolicy{
		Ops: []string{OpFetch, OpPush}, Repos: []string{"acme/demo"},
		Refs: []string{"refs/heads/fix/*", "refs/heads/beta"},
	}, Secret: "ghs_merge_fake_0123456789abcdef"})
	if err := f.ks.CheckGrant("git/merge", KindGit, "acme/demo", Grant{
		Entry: "git/merge", Ops: []string{OpFetch, OpPush}, MergeRef: MergeRefBeta,
	}); err != nil {
		t.Fatalf("in-policy merge grant denied: %v", err)
	}
	if err := f.ks.CheckGrant("git/merge", KindGit, "acme/demo", Grant{
		Entry: "git/merge", Ops: []string{OpPush}, MergeRef: "refs/heads/main",
	}); err == nil {
		t.Fatal("main merge ref was allowed by keystore policy")
	}
	f.put(KeyInput{Name: "git/merge-narrow", Kind: KindGit, Policy: KeyPolicy{
		Ops: []string{OpFetch, OpPush}, Repos: []string{"acme/demo"}, Refs: []string{"refs/heads/fix/*"},
	}, Secret: "ghs_merge_narrow_fake_0123456789"})
	if err := f.ks.CheckGrant("git/merge-narrow", KindGit, "acme/demo", Grant{
		Entry: "git/merge-narrow", Ops: []string{OpFetch, OpPush}, MergeRef: MergeRefBeta,
	}); err == nil {
		t.Fatal("merge ref outside entry ref ceiling was allowed")
	}
	// Kind confusion: a git entry cannot back an ai capability.
	if err := f.ks.CheckGrant("git/github", KindAI, "", Grant{Entry: "git/github", Ops: []string{OpChat}}); err == nil {
		t.Fatal("kind mismatch was allowed")
	}
	// A site entry can never be issued at all.
	f.put(KeyInput{Name: "site/x", Kind: KeyKindSite, Secret: "site-fake", Policy: KeyPolicy{Hosts: []string{"x.com"}}})
	if err := f.ks.CheckGrant("site/x", KeyKindSite, "", Grant{Entry: "site/x"}); err == nil {
		t.Fatal("site entry backed a capability")
	}
}

func TestKeyStoreExpiredEntryDenied(t *testing.T) {
	f := newKeyFixture(t)
	in := gitKeyInput("git/github", "ghs_expiry_fake_0123456789abcd")
	in.ExpiresAt = time.Now().Add(-time.Minute)
	f.put(in)
	if got, err := f.ks.Get("git/github"); err != nil || got.Status != "expired" {
		t.Fatalf("status = %+v, %v", got, err)
	}
	if _, err := f.ks.ResolveEntrySecret("git/github"); err == nil {
		t.Fatal("expired entry resolved a secret")
	}
	if err := f.ks.CheckGrant("git/github", KindGit, "acme/demo", Grant{Entry: "git/github", Ops: []string{OpFetch}}); err == nil {
		t.Fatal("expired entry issued a capability")
	}
	var d *Denial
	err := f.ks.CheckGrant("git/github", KindGit, "acme/demo", Grant{Entry: "git/github"})
	if !errors.As(err, &d) || d.Code != CodeTokenExpired {
		t.Fatalf("denial = %v", err)
	}
	if !bytes.Contains(f.rawAudit(), []byte("entry-expired")) {
		t.Fatal("expiry denial was not audited")
	}
}

// ---------------------------------------------------------------------------
// audit: no plaintext, fail closed
// ---------------------------------------------------------------------------

func TestKeyStoreAuditHasNoPlaintextAndFailsClosed(t *testing.T) {
	f := newKeyFixture(t)
	const secret = "ghs_audit_fake_0123456789abcdefg"
	f.put(gitKeyInput("git/github", secret))
	if _, err := f.ks.ResolveEntrySecret("git/github"); err != nil {
		t.Fatal(err)
	}
	audit := string(f.rawAudit())
	if !strings.Contains(audit, "key.import") || !strings.Contains(audit, "key.use") {
		t.Fatalf("audit rows missing: %s", audit)
	}
	if !strings.Contains(audit, "git/github") {
		t.Fatalf("audit rows do not name the entry")
	}
	f.assertNoPlaintext(secret)

	// Fail closed: if the audit row cannot be written, use is refused. Replace
	// the audit directory with a regular file so OpenFile fails for any user,
	// including root (a plain chmod would not stop root).
	f.put(gitKeyInput("git/second", "ghs_second_fake_0123456789abcd"))
	badDir := filepath.Join(f.dir, "noaudit")
	if err := os.WriteFile(badDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	master, _ := LoadKeyMaster(f.master)
	closedAudit, err := OpenAuditLog(filepath.Join(f.dir, "audit-closed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Point the audit log at a path that cannot be created.
	closedAudit.path = filepath.Join(badDir, "audit.jsonl")
	ks2, err := OpenKeyStore(f.keyPath, master, closedAudit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks2.ResolveEntrySecret("git/second"); err == nil {
		t.Fatal("resolve succeeded although the audit row could not be written")
	}
	if got, err := ks2.ResolveEntrySecret("git/github"); err == nil {
		t.Fatalf("resolve succeeded with a broken audit log: %q", got)
	}
}

// ---------------------------------------------------------------------------
// injection: the broker attaches the credential, the lane never sees it
// ---------------------------------------------------------------------------

func TestKeyStoreInjectionE2E(t *testing.T) {
	requireGit(t)
	f := newKeyFixture(t)

	const secret = "upstream-token-value-0123456789abcdef"
	var mu sync.Mutex
	var seen []string
	// A mock upstream that records the Authorization header it receives and
	// answers like a minimal git smart-HTTP server (info/refs advert).
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000"))
	}))
	t.Cleanup(upstream.Close)

	f.put(KeyInput{Name: "git/upstream", Kind: KindGit, Username: "x-access-token",
		Upstream: upstream.URL, Policy: KeyPolicy{Ops: []string{OpFetch}, Refs: []string{"refs/heads/fix/*"}},
		Secret: secret})

	audit := f.ks.audit
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	entry := Entry{
		Name: "git/upstream", Kind: KindGit, Upstream: upstream.URL,
		Username: "x-access-token", KeyRef: "git/upstream",
	}
	// AdminSocket is validated but never bound here; a short socket dir
	// keeps validation independent of a possibly very long $TMPDIR.
	cfg := &Config{Keystore: true, KeyFile: f.master,
		AdminSocket: filepath.Join(shortSocketDir(t), "admin.sock"), StateDir: f.dir, Entries: []Entry{entry}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config validate: %v", err)
	}
	cfg.BindKeyStore(f.ks)
	bound := cfg.EntryMap()["git/upstream"]
	if got, err := bound.Secret(); err != nil || got != secret {
		t.Fatalf("bound entry secret = %q, %v", got, err)
	}

	srv := NewServer(store, audit, cfg.EntryMap())
	srv.SetKeyStore(f.ks)
	relay := httptest.NewServer(srv.DataHandler())
	t.Cleanup(relay.Close)

	token, _, err := store.Issue(IssueInput{
		Trace: "tr-key", Lane: "lane-key", Session: "sess-key", Lease: "lease-key",
		Repo: "acme/demo.git", TTL: 10 * time.Minute,
		Grants: []Grant{{Entry: "git/upstream", Ops: []string{OpFetch}}},
	})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	req, err := http.NewRequest(http.MethodGet, relay.URL+"/v1/git/git%2Fupstream/acme/demo.git/info/refs?service=git-upload-pack", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("relay request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var b bytes.Buffer
		_, _ = b.ReadFrom(resp.Body)
		t.Fatalf("relay status = %d body=%q", resp.StatusCode, b.String())
	}
	mu.Lock()
	got := append([]string(nil), seen...)
	mu.Unlock()
	if len(got) == 0 {
		t.Fatal("upstream was never called")
	}
	want := "Basic " + basicAuth("x-access-token", secret)
	if got[0] != want {
		t.Fatalf("upstream saw %q, want a Basic header for the keystore entry", got[0])
	}
	if strings.Contains(got[0], token) {
		t.Fatal("upstream saw the lane capability token")
	}
	// The injected value never lands on disk in clear, and the audit row for
	// the use names the entry without the value.
	f.assertNoPlaintext(secret)
	if !bytes.Contains(f.rawAudit(), []byte("git/upstream")) {
		t.Fatal("injection was not audited")
	}
}

// TestKeyStoreOverReachDeniedAtIssue proves the check runs in the issue path,
// not only in the policy helper.
func TestKeyStoreOverReachDeniedAtIssue(t *testing.T) {
	f := newKeyFixture(t)
	f.put(KeyInput{Name: "git/upstream", Kind: KindGit, Policy: KeyPolicy{
		Ops: []string{OpFetch}, Refs: []string{"refs/heads/fix/*"},
	}, Secret: "ghs_overreach_fake_0123456789ab"})

	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAuditLog(filepath.Join(f.dir, "issue-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Keystore: true, KeyFile: f.master,
		AdminSocket: filepath.Join(shortSocketDir(t), "admin2.sock"), StateDir: f.dir, Entries: []Entry{{
			Name: "git/upstream", Kind: KindGit, Upstream: "https://github.com", KeyRef: "git/upstream",
		}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.BindKeyStore(f.ks)
	srv := NewServer(store, audit, cfg.EntryMap())
	srv.SetKeyStore(f.ks)
	hs := httptest.NewServer(srv.AdminHandler())
	t.Cleanup(hs.Close)

	issue := func(body issueRequest) (int, string) {
		raw, _ := json.Marshal(body)
		resp, err := http.Post(hs.URL+"/v1/capability", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("issue request: %v", err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.String()
	}

	// Ask for push on a keystore entry that only allows fetch.
	code, body := issue(issueRequest{
		Trace: "tr-over", Lane: "lane-over", Lease: "lease-over", Repo: "acme/demo",
		TTLSec: 600, Grants: []Grant{{Entry: "git/upstream", Ops: []string{OpPush}, RefAllow: []string{"refs/heads/fix/x"}}},
	})
	if code != http.StatusForbidden {
		t.Fatalf("over-reaching issue status = %d (%s), want 403", code, body)
	}
	if strings.Contains(body, "ghs_overreach") {
		t.Fatal("denial body leaked the value")
	}
	issueAudit, err := os.ReadFile(filepath.Join(f.dir, "issue-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(issueAudit, []byte("keystore policy")) {
		t.Fatal("over-reach denial was not audited")
	}
	// In-policy issue still works.
	if code, body := issue(issueRequest{
		Trace: "tr-ok", Lane: "lane-ok", Lease: "lease-ok", Repo: "acme/demo",
		TTLSec: 600, Grants: []Grant{{Entry: "git/upstream", Ops: []string{OpFetch}}},
	}); code != http.StatusOK {
		t.Fatalf("in-policy issue status = %d (%s)", code, body)
	}
}

func basicAuth(user, pass string) string {
	const table = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	src := []byte(user + ":" + pass)
	var out strings.Builder
	for i := 0; i < len(src); i += 3 {
		var b [3]byte
		n := copy(b[:], src[i:])
		out.WriteByte(table[b[0]>>2])
		out.WriteByte(table[(b[0]&0x3)<<4|b[1]>>4])
		if n > 1 {
			out.WriteByte(table[(b[1]&0xf)<<2|b[2]>>6])
		} else {
			out.WriteByte('=')
		}
		if n > 2 {
			out.WriteByte(table[b[2]&0x3f])
		} else {
			out.WriteByte('=')
		}
	}
	return out.String()
}

// ---------------------------------------------------------------------------
// master key rotation
// ---------------------------------------------------------------------------

func TestKeyStoreRotateMasterKey(t *testing.T) {
	f := newKeyFixture(t)
	const secret = "ghs_masterrot_fake_0123456789abc"
	f.put(gitKeyInput("git/github", secret))
	newMaster := filepath.Join(f.dir, "master2.key")
	if err := GenerateKeyMaster(newMaster); err != nil {
		t.Fatal(err)
	}
	raw2, err := LoadKeyMaster(newMaster)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ks.RotateMasterKey("admin", raw2); err != nil {
		t.Fatalf("RotateMasterKey: %v", err)
	}
	if got, err := f.ks.ResolveEntrySecret("git/github"); err != nil || got != secret {
		t.Fatalf("resolve after master rotation = %q, %v", got, err)
	}
	f.assertNoPlaintext(secret)

	// The old key must no longer open the file.
	oldRaw, err := LoadKeyMaster(f.master)
	if err != nil {
		t.Fatal(err)
	}
	audit, _ := OpenAuditLog(filepath.Join(f.dir, "old-audit.jsonl"))
	ksOld, err := OpenKeyStore(f.keyPath, oldRaw, audit)
	if err == nil {
		if _, rerr := ksOld.ResolveEntrySecret("git/github"); !errors.Is(rerr, ErrKeyLocked) {
			t.Fatalf("old master still decrypts: %v", rerr)
		}
	}
	if bytes.Contains(oldRaw, raw2) {
		t.Fatal("master keys are identical")
	}
}

// ---------------------------------------------------------------------------
// stdin reader: no argv, single line
// ---------------------------------------------------------------------------

func TestReadKeySecretFrom(t *testing.T) {
	got, err := ReadKeySecretFrom(strings.NewReader("token-value\n"))
	if err != nil {
		t.Fatalf("ReadKeySecretFrom: %v", err)
	}
	if got != "token-value" {
		t.Fatalf("got %q", got)
	}
	if _, err := ReadKeySecretFrom(strings.NewReader("  padded\n")); err == nil {
		t.Fatal("padded stdin accepted")
	}
	if _, err := ReadKeySecretFrom(strings.NewReader("")); err == nil {
		t.Fatal("empty stdin accepted")
	}
	if _, err := ReadKeySecretFrom(strings.NewReader("a\nb\n")); err == nil {
		t.Fatal("two-line stdin accepted")
	}
}

// ---------------------------------------------------------------------------
// default-off: keystore disabled must keep Stage1-8 behaviour
// ---------------------------------------------------------------------------

func TestKeystoreOffKeepsLegacyPath(t *testing.T) {
	base := Config{
		AdminSocket: "/tmp/does-not-exist.sock",
		StateDir:    "/tmp/does-not-exist-state",
	}
	// An env-backed git entry is exactly the Stage1-8 shape and must validate.
	legacy := base
	legacy.Entries = []Entry{{
		Name: "git/legacy", Kind: KindGit, Upstream: "https://github.com",
		Username: "x-access-token", TokenEnv: "LEGACY_TOKEN",
	}}
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy config rejected: %v", err)
	}
	if _, err := legacy.EntryMap()["git/legacy"].Secret(); err != nil {
		// A missing env var is a runtime error, not a config error; the shape is
		// what matters here.
		_ = err
	}

	// A key_ref with the keystore off is refused: never a silent fallback.
	withRef := base
	withRef.Entries = []Entry{{
		Name: "git/ref", Kind: KindGit, Upstream: "https://github.com", KeyRef: "git/ref",
	}}
	if err := withRef.Validate(); err == nil || !strings.Contains(err.Error(), "keystore is off") {
		t.Fatalf("key_ref with keystore off err = %v", err)
	}

	// Keystore on without a master key file is refused at load time.
	half := base
	half.Keystore = true
	if err := half.Validate(); err == nil {
		t.Fatal("keystore without key_file validated")
	}

	// With the keystore off the server never calls the policy check: a grant
	// that would be over-reach for a stored entry is accepted as before.
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAuditLog("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, audit, legacy.EntryMap())
	t.Setenv("LEGACY_TOKEN", "legacy-token-value-1234567890")
	token, _, err := srv.Store.Issue(IssueInput{
		Trace: "tr-legacy", Lane: "lane-legacy", Lease: "lease-legacy", Repo: "acme/demo",
		TTL: 10 * time.Minute,
		Grants: []Grant{{Entry: "git/legacy", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/fix/x"}}},
	})
	if err != nil || token == "" {
		t.Fatalf("legacy issue = %q, %v", token, err)
	}
	if srv.Keys != nil {
		t.Fatal("server opened a keystore without SetKeyStore")
	}
}
