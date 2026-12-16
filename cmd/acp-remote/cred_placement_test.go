package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/server"
)

func TestPlacementMintFourExactRepos(t *testing.T) {
	ctx := context.Background()
	_, sock, lc := stage7Broker(t)
	root := t.TempDir()
	names := []string{"bridge", "colab-lab", "one-agent", "newapi"}
	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example", Mode: credDispatchModeLease,
		Spec:            credbroker.DispatchSpec{Repo: "owner/bridge.git"},
		LeaseTokenFiles: make(map[string]string), FolderRepos: make(map[string]string),
	}
	for _, name := range names {
		spec := stage7LeaseSpec()
		spec.Repo, spec.Lease = "owner/"+name+".git", "parent-"+name
		spec.Grants[0].RefAllow = append(spec.Grants[0].RefAllow, "refs/heads/investigate/*")
		parent, err := lc.Bootstrap(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		cfg.LeaseTokenFiles[spec.Repo] = writeLeaseTokenFile(t, parent.Token)
		dir := filepath.Join(root, name)
		if name == "newapi" {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			cfg.FolderRepos[dir] = spec.Repo
		} else {
			initGitRepoWithOrigin(t, dir, "https://github.com/"+spec.Repo)
		}
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			wantRepo := "owner/" + name + ".git"
			// Even the parent lease's own lane must get a fresh child.
			r := stage7Runner(cfg, "trace-"+name, "lane-a")
			r.cfg.localCwd = filepath.Join(root, "bridge")
			r.noteSessionCwd(filepath.Join(root, name))
			var previous string
			for _, lease := range []string{"first-" + name, "retry-" + name, "migrate-" + name} {
				target := stage7Target(lease)
				target.Backend.Name = "pool-proxy"
				target.Lease.Backend = "actual-" + lease
				oldEnv := []string{"OTHER=test", "GIT_CONFIG_PARAMETERS=old", "GH_TOKEN=old"}
				for _, key := range credtools.CredKeys() {
					oldEnv = append(oldEnv, key+"=old")
				}
				env, h, err := r.mintDispatchCredential(ctx, target, oldEnv, true)
				if err != nil {
					t.Fatal(err)
				}
				if h == nil || h.Shared || h.ID == previous || h.Repo != wantRepo || h.Backend != target.Lease.Backend || h.Lease != lease {
					t.Fatalf("expected fresh capability for %s on %s/%s", wantRepo, target.Lease.Backend, lease)
				}
				previous = h.ID
				if len(h.Grants) != 1 || !slices.Equal(h.Grants[0].RefAllow, []string{"refs/heads/fix/*"}) ||
					!slices.Contains(h.Grants[0].RefDeny, "refs/heads/main") {
					t.Fatalf("unexpected narrowed grants: %+v", h.Grants)
				}
				if len(env) != 8 || !slices.Contains(env, "OTHER=test") ||
					!slices.Contains(env, credbroker.EnvCredLease+"="+lease) || len(credtools.MissingCredKeys(env)) != 0 {
					t.Fatal("placement env did not replace the seven keys and strip static credentials")
				}
				if n, err := lc.EndLease(ctx, lease, "", "test-end-placement"); err != nil || n != 1 {
					t.Fatalf("end actual placement revoked %d: %v", n, err)
				}
				// Retry and migration must not select again even if a later ACP
				// request names a different workspace for transcript recovery.
				r.noteSessionCwd(filepath.Join(root, "newapi"))
			}
		})
	}

	t.Run("wrong-parent", func(t *testing.T) {
		cfg.LeaseTokenFiles["owner/colab-lab.git"] = cfg.LeaseTokenFiles["owner/bridge.git"]
		r := stage7Runner(cfg, "trace-cross", "lane-cross")
		r.noteSessionCwd(filepath.Join(root, "colab-lab"))
		_, h, err := r.mintDispatchCredential(ctx, stage7Target("destination"), nil, true)
		var denial *credbroker.LeaseClientError
		if h != nil || !errors.As(err, &denial) || denial.Status != http.StatusForbidden || denial.Code != credbroker.CodeLeaseScopeDenied {
			t.Fatalf("wrong parent was not rejected: %v", err)
		}
	})
}

func TestPlacementClientVerifiesDirectLease(t *testing.T) {
	const token = "fixture-executor-signing-key"
	t.Setenv("BRIDGE_RUNTIME_ID", "lease-a")
	s := server.New(server.Config{Name: "worker", Token: token})
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/health" {
			// Keep the unsigned health snapshot unchanged even after rotation.
			_ = json.NewEncoder(w).Encode(client.Health{OK: true, RuntimeID: "lease-a"})
			return
		}
		s.Handler().ServeHTTP(w, req)
	}))
	defer h.Close()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "backends.json")
	pol := executorPolicy{Name: "worker", TokenFile: "/unmounted-host/worker.token"}
	pol.Listen.Backend = h.Listener.Addr().(*net.TCPAddr).Port
	writePlacementPolicy(t, root, "worker", pol)
	writeKey := func(key string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "worker.token"), []byte(key), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeKey(token)
	target := stage7Target("lease-a")
	target.Lease.Backend = "worker"
	target.Backend = client.Backend{Name: "pool", URL: "http://proxy.invalid", FallbackURL: h.URL,
		Token: "pool-key", Env: map[string]string{"GH_TOKEN": "old", credbroker.EnvCredToken: "old", "TERM": "dumb"}}
	c, _, err := verifyPlacementTarget(context.Background(), cfgPath, target)
	if err != nil {
		t.Fatal(err)
	}
	if c.B.Name != "worker" || c.B.URL != h.URL || c.B.FallbackURL != "" || len(c.B.Env) != 1 || c.B.Env["TERM"] != "dumb" {
		t.Fatal("verified client retained proxy routing or credentials")
	}

	refuse := func(target preflight.Target, reason string) {
		t.Helper()
		if c, _, err := verifyPlacementTarget(context.Background(), cfgPath, target); c != nil || err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("want refusal %q, got %v", reason, err)
		}
	}
	wrongLease := target
	wrongLease.Lease.ID = "different"
	refuse(wrongLease, "direct health")
	t.Setenv("BRIDGE_RUNTIME_ID", "lease-b")
	refuse(target, "HTTP 409")
	t.Setenv("BRIDGE_RUNTIME_ID", "lease-a")
	writeKey("wrong-fixture-executor-signing-key")
	refuse(target, "HTTP 401")
	writeKey(token)
	writePlacementPolicy(t, root, "duplicate-port", pol)
	refuse(target, "no unique direct executor policy")
}

func writePlacementPolicy(t *testing.T, cfgDir, name string, pol executorPolicy) {
	t.Helper()
	dir := filepath.Join(cfgDir, "executors")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pol)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlacementRepoNeverGuessesFromDeclaration(t *testing.T) {
	cfg := credDispatchConfig{BrokerURL: "https://cred.example", Spec: credbroker.DispatchSpec{Repo: "owner/bridge.git"}}
	r := stage7Runner(cfg, "trace", "lane")
	r.cfg.localCwd = "/tmp"
	if _, _, err := r.lockPlacementRepo(context.Background()); err == nil {
		t.Fatal("placeholder cwd selected the declaration")
	}
	foreign := filepath.Join(t.TempDir(), "colab-lab")
	initGitRepoWithOrigin(t, foreign, "https://not-github.example/owner/colab-lab.git")
	r.noteSessionCwd(foreign)
	if _, _, err := r.lockPlacementRepo(context.Background()); err == nil {
		t.Fatal("origin on a different host was used as evidence of a GitHub repo")
	}
	cfg.RepoPinned = true
	pinned := stage7Runner(cfg, "trace", "lane")
	pinned.noteSessionCwd(foreign)
	if repo, _, err := pinned.lockPlacementRepo(context.Background()); err != nil || repo != cfg.Spec.Repo {
		t.Fatalf("explicit pin not honored: repo=%q err=%v", repo, err)
	}
}
