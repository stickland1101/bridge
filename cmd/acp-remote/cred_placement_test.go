package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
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
		if _, h, err := r.mintDispatchCredential(ctx, stage7Target("destination"), nil, true); h != nil || err == nil || !strings.Contains(err.Error(), "outside the lease binding") {
			t.Fatalf("wrong parent was not rejected: %v", err)
		}
	})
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
