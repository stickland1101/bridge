package credbroker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestE2EGitHubAppKeyringRelay proves the whole replacement path without a
// real credential: a github_app keyring entry signs a JWT, a mock GitHub API
// returns an installation token, and the git relay injects that token into a
// real git smart-HTTP clone/push. The lane never sees the private key or token.
func TestE2EGitHubAppKeyringRelay(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	_, pemText := testRSAKey(t)
	const appID int64 = 9090
	const installID int64 = 8080
	const installationToken = "ghs_zzzzzzzzzzzzzzzzzzzzzzzzzzzz"

	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/app/installations/8080/access_tokens" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "no jwt", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      installationToken,
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	}))
	defer api.Close()

	dir := t.TempDir()
	key := testMasterKey(t)
	audit2, err := OpenAuditLog(filepath.Join(dir, "secrets-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ss, err := OpenSecretStore(filepath.Join(dir, "secrets.json"), key, audit2)
	if err != nil {
		t.Fatal(err)
	}
	if err := ss.SetGitHubAPIBase(api.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Put("test", SecretInput{
		Name: "cred/github_app/e2e", Type: SecretKindGitHubApp,
		AppID: appID, InstallationID: installID, PrivateKeyPEM: pemText,
	}, false); err != nil {
		t.Fatal(err)
	}

	// Stop the fixture server before mutating its entry map: the server
	// goroutine was started before this write, so touching the map while it is
	// accepting would be a data race even with no request in flight.
	e.relay.Close()
	entry := e.server.entries["git/test"]
	entry.TokenEnv = ""
	entry.SecretRef = "cred/github_app/e2e"
	e.server.entries["git/test"] = entry
	e.server.EnableSecretStore(ss)
	e.relay = httptest.NewServer(e.server.DataHandler())
	e.url = e.relay.URL + "/v1/git/git%2Ftest/owner/demo.git"
	t.Cleanup(e.relay.Close)

	work := e.clone("keyring")
	e.mustRun(work, "checkout", "-q", "-b", "fix/keyring")
	e.commit(work, "KEYRING.md", "keyring\n", "keyring change")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/keyring")...); err != nil {
		t.Fatalf("push through keyring credential failed: %v\n%s", err, out)
	}
	if e.bareRev("refs/heads/fix/keyring") == "" {
		t.Fatal("upstream did not receive the branch pushed via an installation token")
	}
	if calls.Load() != 1 {
		t.Fatalf("installation token should have been minted once and cached, got %d calls", calls.Load())
	}

	// Deleting the entry must refuse the next use even though the capability is
	// still valid and the token was cached.
	if err := ss.Delete("test", "cred/github_app/e2e"); err != nil {
		t.Fatal(err)
	}
	if out, err := e.run(work, append(authArgs(e.token), "fetch", "-q", "origin")...); err == nil {
		t.Fatalf("fetch after keyring delete should fail, got:\n%s", out)
	}

	for _, path := range []string{e.auditFn, filepath.Join(dir, "secrets-audit.jsonl"), filepath.Join(dir, "secrets.json")} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("PRIVATE KEY")) ||
			bytes.Contains(raw, []byte(installationToken)) ||
			bytes.Contains(raw, []byte(strings.Split(strings.TrimSpace(pemText), "\n")[1])) {
			t.Fatalf("%s leaked secret material", path)
		}
	}
	assertNoSecrets(t, e.auditFn, e.token, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
}
