package credbroker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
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
	"time"
)

func testRSAKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Validate(); err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	return k, string(p)
}

func testMasterKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, MasterKeyBytes)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

func writeTestKey(t *testing.T, path string, key []byte) {
	t.Helper()
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSecretStoreGitHubAppEncryptedJWTAndCache(t *testing.T) {
	dir := t.TempDir()
	key := testMasterKey(t)
	keyPath := filepath.Join(dir, "master.key")
	writeTestKey(t, keyPath, key)
	loaded, err := LoadMasterKey(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(loaded, key) {
		t.Fatal("master key did not round-trip")
	}

	rsaKey, pemText := testRSAKey(t)
	const appID int64 = 424242
	const installID int64 = 777777
	const installationToken = "ghs_abcdefghijklmnopqrstuvwxyz1234"
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)

	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/app/installations/777777/access_tokens" {
			t.Errorf("path = %s", r.URL.Path)
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			t.Errorf("missing bearer app jwt")
			http.Error(w, "no jwt", http.StatusUnauthorized)
			return
		}
		parts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
		if len(parts) != 3 {
			t.Errorf("jwt does not have three parts")
			http.Error(w, "bad jwt", http.StatusUnauthorized)
			return
		}
		head, err := base64.RawURLEncoding.DecodeString(parts[0])
		if err != nil || !bytes.Contains(head, []byte(`"RS256"`)) {
			t.Errorf("jwt header = %s", head)
			http.Error(w, "bad alg", http.StatusUnauthorized)
			return
		}
		var claims struct {
			Iss int64 `json:"iss"`
			Iat int64 `json:"iat"`
			Exp int64 `json:"exp"`
		}
		rawClaims, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil || json.Unmarshal(rawClaims, &claims) != nil {
			t.Errorf("bad claims")
			http.Error(w, "bad claims", http.StatusUnauthorized)
			return
		}
		if claims.Iss != appID || claims.Exp <= claims.Iat || claims.Exp-claims.Iat > 600 || claims.Exp <= time.Now().Unix() {
			t.Errorf("bad claim window: %+v", claims)
			http.Error(w, "bad claims", http.StatusUnauthorized)
			return
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			http.Error(w, "bad sig", http.StatusUnauthorized)
			return
		}
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&rsaKey.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
			t.Errorf("jwt signature did not verify: %v", err)
			http.Error(w, "bad sig", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      installationToken,
			"expires_at": expires.Format(time.RFC3339),
		})
	}))
	defer api.Close()

	state := filepath.Join(dir, "secrets.json")
	auditPath := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := OpenSecretStore(state, key, audit)
	if err != nil {
		t.Fatal(err)
	}
	if err := ss.SetGitHubAPIBase(api.URL); err != nil {
		t.Fatal(err)
	}
	info, err := ss.Put("cli", SecretInput{
		Name: "cred/github_app/test", Type: SecretKindGitHubApp,
		AppID: appID, InstallationID: installID, PrivateKeyPEM: pemText,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if info.Fingerprint == "" || info.Version != 1 || info.AppID != appID || info.InstallationID != installID {
		t.Fatalf("unexpected metadata: %+v", info)
	}

	// On-disk ciphertext must contain no PEM, no private key line, no token.
	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("PRIVATE KEY")) ||
		bytes.Contains(raw, []byte(strings.Split(strings.TrimSpace(pemText), "\n")[1])) ||
		bytes.Contains(raw, []byte(installationToken)) {
		t.Fatal("keyring file contains plaintext secret material")
	}
	fi, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("keyring mode = %o, want 0600", fi.Mode().Perm())
	}

	listJSON, _ := json.Marshal(ss.List())
	if bytes.Contains(listJSON, []byte("PRIVATE KEY")) || bytes.Contains(listJSON, []byte(installationToken)) {
		t.Fatal("metadata list leaked a secret")
	}

	got, err := ss.Resolve(context.Background(), "cred/github_app/test")
	if err != nil {
		t.Fatal(err)
	}
	if got != installationToken {
		t.Fatalf("resolve token mismatch")
	}
	got2, err := ss.Resolve(context.Background(), "cred/github_app/test")
	if err != nil {
		t.Fatal(err)
	}
	if got2 != installationToken {
		t.Fatal("cached token mismatch")
	}
	if calls.Load() != 1 {
		t.Fatalf("installation token was not cached: %d API calls", calls.Load())
	}

	auditRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(auditRaw, []byte("PRIVATE KEY")) ||
		bytes.Contains(auditRaw, []byte(installationToken)) ||
		bytes.Contains(auditRaw, []byte(strings.Split(strings.TrimSpace(pemText), "\n")[1])) {
		t.Fatal("audit log leaked secret material")
	}
	for _, want := range []string{"secret.import", "secret.use", info.Fingerprint} {
		if !bytes.Contains(auditRaw, []byte(want)) {
			t.Fatalf("audit log missing %q", want)
		}
	}

	// Delete invalidates both the entry and the cached installation token.
	if err := ss.Delete("cli", "cred/github_app/test"); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Resolve(context.Background(), "cred/github_app/test"); err == nil {
		t.Fatal("resolve after delete must fail")
	}
	if calls.Load() != 1 {
		t.Fatalf("delete must not mint another token; calls=%d", calls.Load())
	}
}

func TestSecretStoreValidationAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	key := testMasterKey(t)
	_, pemText := testRSAKey(t)

	ss, err := OpenSecretStore(filepath.Join(dir, "secrets.json"), key, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := SecretInput{
		Name: "cred/github_app/x", Type: SecretKindGitHubApp,
		AppID: 1, InstallationID: 2, PrivateKeyPEM: pemText,
	}
	if _, err := ss.Put("cli", base, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Put("cli", base, false); err == nil {
		t.Fatal("duplicate import must fail")
	}
	up := base
	up.PrivateKeyPEM = pemText
	info, err := ss.Put("cli", up, true)
	if err != nil {
		t.Fatal(err)
	}
	if info.Version != 2 {
		t.Fatalf("update version = %d, want 2", info.Version)
	}

	badPEM := base
	badPEM.Name = "cred/github_app/badpem"
	badPEM.PrivateKeyPEM = "not a pem"
	if _, err := ss.Put("cli", badPEM, false); err == nil {
		t.Fatal("bad PEM must fail")
	}
	badApp := base
	badApp.Name = "cred/github_app/badapp"
	badApp.AppID = 0
	if _, err := ss.Put("cli", badApp, false); err == nil {
		t.Fatal("missing app id must fail")
	}
	badInstall := base
	badInstall.Name = "cred/github_app/badinstall"
	badInstall.InstallationID = -1
	if _, err := ss.Put("cli", badInstall, false); err == nil {
		t.Fatal("bad installation id must fail")
	}
	badType := base
	badType.Name = "cred/x/badtype"
	badType.Type = "plaintext"
	if _, err := ss.Put("cli", badType, false); err == nil {
		t.Fatal("unknown type must fail")
	}
	if err := ss.Delete("cli", "missing"); err == nil {
		t.Fatal("delete of a missing entry must fail")
	}

	// Master key file checks: missing, wrong mode, wrong length.
	if _, err := LoadMasterKey(filepath.Join(dir, "nope")); err == nil {
		t.Fatal("missing master key file must fail")
	}
	badMode := filepath.Join(dir, "badmode.key")
	writeTestKey(t, badMode, key)
	if err := os.Chmod(badMode, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMasterKey(badMode); err == nil {
		t.Fatal("0644 master key must fail")
	}
	short := filepath.Join(dir, "short.key")
	writeTestKey(t, short, key[:16])
	if _, err := LoadMasterKey(short); err == nil {
		t.Fatal("short master key must fail")
	}

	// Wrong key cannot open an existing keyring.
	other := testMasterKey(t)
	if _, err := OpenSecretStore(filepath.Join(dir, "secrets.json"), other, nil); err == nil {
		t.Fatal("wrong master key must fail closed")
	}

	if err := ss.Delete("cli", "cred/github_app/x"); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Put("cli", up, true); err == nil {
		t.Fatal("update after delete must fail")
	}
}

func TestSecretStoreRotateMasterKey(t *testing.T) {
	dir := t.TempDir()
	oldKey := testMasterKey(t)
	newKey := testMasterKey(t)
	state := filepath.Join(dir, "secrets.json")
	_, pemText := testRSAKey(t)
	auditPath := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAuditLog(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := OpenSecretStore(state, oldKey, audit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Put("cli", SecretInput{
		Name: "cred/github_app/rot", Type: SecretKindGitHubApp,
		AppID: 10, InstallationID: 20, PrivateKeyPEM: pemText,
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := ss.RotateMasterKey("cli", newKey); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSecretStore(state, oldKey, nil); err == nil {
		t.Fatal("old key still opens the rotated keyring")
	}
	ss2, err := OpenSecretStore(state, newKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ss2.Get("cred/github_app/rot"); err != nil {
		t.Fatal(err)
	}
	auditRaw, _ := os.ReadFile(auditPath)
	if !bytes.Contains(auditRaw, []byte("secret.rotate")) {
		t.Fatal("rotation was not audited")
	}

	// The CLI path can persist the new key atomically.
	newKeyPath := filepath.Join(dir, "new-master.key")
	writeTestKey(t, newKeyPath, newKey)
	if err := WriteMasterKey(filepath.Join(dir, "master.key"), newKey); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadMasterKey(filepath.Join(dir, "master.key")); err != nil || !bytes.Equal(got, newKey) {
		t.Fatalf("persisted master key mismatch: %v", err)
	}
}

func TestSecretAdminSocketRoundTrip(t *testing.T) {
	dir := t.TempDir()
	key := testMasterKey(t)
	audit, err := OpenAuditLog(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ss, err := OpenSecretStore(filepath.Join(dir, "secrets.json"), key, audit)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, audit, map[string]Entry{})
	srv.EnableSecretStore(ss)

	sock := filepath.Join(dir, "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hs := &http.Server{Handler: srv.AdminHandler()}
	go hs.Serve(ln)
	defer hs.Close()

	client := NewAdminClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, pemText := testRSAKey(t)
	info, err := client.PutSecret(ctx, "dash:alice", SecretInput{
		Name: "cred/github_app/dash", Type: SecretKindGitHubApp,
		AppID: 5, InstallationID: 6, PrivateKeyPEM: pemText,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "cred/github_app/dash" || info.Fingerprint == "" {
		t.Fatalf("unexpected info: %+v", info)
	}
	list, err := client.ListSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("list len = %d", len(list))
	}
	rawList, _ := json.Marshal(list)
	if bytes.Contains(rawList, []byte("PRIVATE KEY")) {
		t.Fatal("list leaked the private key")
	}
	if err := client.DeleteSecret(ctx, "dash:alice", "cred/github_app/dash"); err != nil {
		t.Fatal(err)
	}
	if list, err := client.ListSecrets(ctx); err != nil || len(list) != 0 {
		t.Fatalf("list after delete: %v %d", err, len(list))
	}
}

func TestSecretConfigSecretRef(t *testing.T) {
	base := Config{
		DataAddr: "127.0.0.1:18996", AdminSocket: "/tmp/x.sock", StateDir: "/tmp/state",
		SecretStore: "/tmp/secrets.json",
		Entries: []Entry{{
			Name: "git/test", Upstream: "https://github.com", SecretRef: "cred/github_app/x",
		}},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("secret_ref entry should validate: %v", err)
	}
	mixed := base
	mixed.Entries = []Entry{{
		Name: "git/test", Upstream: "https://github.com",
		TokenEnv: "X", SecretRef: "cred/github_app/x",
	}}
	if err := mixed.Validate(); err == nil {
		t.Fatal("mixed token_env + secret_ref must fail")
	}
	none := base
	none.Entries = []Entry{{Name: "git/test", Upstream: "https://github.com"}}
	if err := none.Validate(); err == nil {
		t.Fatal("entry without any credential reference must fail")
	}
	api := base
	api.Entries = []Entry{{
		Name: "api/x", Kind: KindAPI, Upstream: "https://example.com",
		Headers: []HeaderSpec{{
			Name: "Authorization", Format: "Bearer {secret}", SecretRef: "cred/api_key/x",
		}},
	}}
	if err := api.Validate(); err != nil {
		t.Fatalf("api header secret_ref should validate: %v", err)
	}
	orphan := Config{
		DataAddr: "127.0.0.1:18996", AdminSocket: "/tmp/x.sock", StateDir: "/tmp/state",
		MasterKeyFile: "/tmp/master.key",
	}
	if err := orphan.Validate(); err == nil {
		t.Fatal("master_key_file without secret_store must fail")
	}
	nostore := base
	nostore.SecretStore = ""
	if err := nostore.Validate(); err == nil {
		t.Fatal("secret_ref without secret_store must fail")
	}
}

func TestSanitizePrivateKeyPEM(t *testing.T) {
	_, pemText := testRSAKey(t)
	got := Sanitize("before\n" + pemText + "after")
	if strings.Contains(got, "PRIVATE KEY") || strings.Contains(got, "MII") {
		t.Fatalf("PEM was not scrubbed: %q", got)
	}
	if !strings.Contains(got, "[redacted-private-key]") {
		t.Fatalf("PEM marker missing: %q", got)
	}
}

type fixedSecretResolver struct {
	value string
	calls int
}

func (f *fixedSecretResolver) Resolve(_ context.Context, _ string) (string, error) {
	f.calls++
	return f.value, nil
}

func TestSecretRefHeaderResolution(t *testing.T) {
	e := Entry{
		Name: "api/x", Kind: KindAPI, Upstream: "https://example.com",
		Headers: []HeaderSpec{{
			Name: "Authorization", Format: "Bearer {secret}", SecretRef: "cred/api_key/x",
		}},
	}
	if _, _, err := e.ResolveHeaders(); err == nil {
		t.Fatal("secret_ref header without a resolver must fail closed")
	}
	r := &fixedSecretResolver{value: "tok-test"}
	vals, secrets, err := e.ResolveHeadersWith(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if r.calls != 1 || len(vals) != 1 || vals[0].Value != "Bearer tok-test" {
		t.Fatalf("unexpected resolution: calls=%d vals=%+v", r.calls, vals)
	}
	if len(secrets) != 1 || secrets[0] != "tok-test" {
		t.Fatalf("unexpected raw secret set: %+v", secrets)
	}
}
