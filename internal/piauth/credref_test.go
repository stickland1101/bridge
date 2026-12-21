package piauth

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
)

func setupCredRefKeystore(t *testing.T, secret string) (storeDir, masterPath string) {
	t.Helper()
	storeDir = filepath.Join(t.TempDir(), "store")
	masterPath = filepath.Join(t.TempDir(), "master.key")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := credbroker.GenerateKeyMaster(masterPath); err != nil {
		t.Fatal(err)
	}
	master, err := credbroker.LoadKeyMaster(masterPath)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := credbroker.OpenAuditLog(filepath.Join(storeDir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ks, err := credbroker.OpenKeyStore(filepath.Join(storeDir, credbroker.KeystoreFile), master, audit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.Put("tester", credbroker.KeyInput{
		Name: "ai/gptload", Kind: credbroker.KindAI, Upstream: "https://gptload.example",
		Secret: secret, Policy: credbroker.KeyPolicy{Models: []string{"*"}},
	}, false); err != nil {
		t.Fatal(err)
	}
	return storeDir, masterPath
}

func TestSyncCredRefRewritesAndInjectsWithoutDiskSecret(t *testing.T) {
	c, root, agentDir := testEnv(t)
	const secret = "sk-TEST-credref-0123456789abcdef"
	storeDir, masterPath := setupCredRefKeystore(t, secret)

	// Control-plane configs hold only cred:// references.
	models := []byte(`{"v":1,"providers":{"gptload":{"baseURL":"https://gptload.example/v1","apiKey":"cred://ai/gptload","models":[{"id":"m"}],"headers":{"x-opencode-session":"x"}}}}`)
	auth := []byte(`{"gptload":{"type":"api_key","key":"cred://ai/gptload"}}`)
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), models, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "auth.json"), auth, 0o600); err != nil {
		t.Fatal(err)
	}
	lookup := func(k string) string {
		switch k {
		case "BRIDGE_PI_CRED_STORE":
			return storeDir
		case "BRIDGE_PI_CRED_KEY_FILE":
			return masterPath
		}
		return os.Getenv(k)
	}
	ctx := context.Background()
	remoteDir := filepath.Join(root, ".pi", "agent")
	pairs, err := SyncWithLookup(ctx, c, remoteDir, lookup, t.Logf)
	if err != nil {
		t.Fatalf("SyncWithLookup: %v", err)
	}
	varName := CredEnvVar("ai/gptload")
	found := false
	for _, p := range pairs {
		if p == varName+"="+secret {
			found = true
		}
		if strings.Contains(p, "=") {
			parts := strings.SplitN(p, "=", 2)
			if parts[0] != varName {
				t.Fatalf("unexpected env key %q", parts[0])
			}
		}
	}
	if !found {
		t.Fatalf("resolved value not returned in env pairs (got %d pairs)", len(pairs))
	}
	for _, name := range []string{"models.json", "auth.json"} {
		got, err := c.GetFile(ctx, remoteDir+"/"+name)
		if err != nil {
			t.Fatalf("GetFile %s: %v", name, err)
		}
		if bytes.Contains(got, []byte(secret)) {
			t.Fatalf("remote %s contains plaintext secret", name)
		}
		if !bytes.Contains(got, []byte("$"+varName)) {
			t.Fatalf("remote %s missing env ref: %s", name, got)
		}
		if bytes.Contains(got, []byte("cred://")) {
			t.Fatalf("remote %s still contains cred:// ref: %s", name, got)
		}
	}
	// Audit records key.use (write must succeed or resolve fails) and contains no secret.
	audit, err := os.ReadFile(filepath.Join(storeDir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(audit, []byte("key.use")) || !bytes.Contains(audit, []byte("ai/gptload")) {
		t.Fatalf("audit missing key.use: %s", audit)
	}
	if bytes.Contains(audit, []byte(secret)) {
		t.Fatal("audit contains plaintext secret")
	}

	// Fail-closed: a missing keystore/entry returns an error and pushes nothing.
	badLookup := func(k string) string {
		if k == "BRIDGE_PI_CRED_STORE" {
			return filepath.Join(t.TempDir(), "missing")
		}
		return lookup(k)
	}
	if _, err := SyncWithLookup(ctx, c, remoteDir, badLookup, t.Logf); err == nil {
		t.Fatal("missing keystore should fail closed")
	}
}

func TestRenderEnvFileEscapesAndRejectsNewlines(t *testing.T) {
	out, err := RenderEnvFile([]string{"K=a'b"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `K='a'\''b'`) {
		t.Fatalf("escaping wrong: %s", out)
	}
	if _, err := RenderEnvFile([]string{"K=a\nb"}); err == nil {
		t.Fatal("newline must be rejected")
	}
	if _, err := RenderEnvFile([]string{"bad-key=x"}); err == nil {
		t.Fatal("bad env key must be rejected")
	}
}
