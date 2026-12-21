package credbroker

import (
	"bytes"
	"context"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestExactRepoFourRepoLeaseReadWriteE2E exercises the multi-repo production
// shape through the real data plane: four exact-repo lease capabilities, four
// derived lane capabilities, and real Git clone/fetch/push against each repo.
// A token issued for one repository must never reach another.
func TestExactRepoFourRepoLeaseReadWriteE2E(t *testing.T) {
	gitBin := requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=lane-test",
		"GIT_AUTHOR_EMAIL=lane-test@controller.invalid",
		"GIT_COMMITTER_NAME=lane-test",
		"GIT_COMMITTER_EMAIL=lane-test@controller.invalid",
	}
	runGit := func(dir string, args ...string) (string, error) {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = env
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		return out.String(), err
	}
	mustGit := func(dir string, args ...string) string {
		t.Helper()
		out, err := runGit(dir, args...)
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	bareRev := func(bare, ref string) string {
		out, err := runGit(bare, "rev-parse", "--verify", "--quiet", ref)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}

	root := filepath.Join(tmp, "upstream")
	repos := []string{"bridge", "colab-lab", "one-agent", "newapi"}
	bare := make(map[string]string, len(repos))
	for _, name := range repos {
		repo := "stickland1101/" + name + ".git"
		barePath := filepath.Join(root, "stickland1101", name+".git")
		if err := os.MkdirAll(filepath.Dir(barePath), 0o755); err != nil {
			t.Fatal(err)
		}
		mustGit(tmp, "init", "--bare", "-q", barePath)
		for _, kv := range [][2]string{
			{"http.receivepack", "true"},
			{"uploadpack.allowFilter", "true"},
			{"uploadpack.allowAnySHA1InWant", "true"},
			{"gc.auto", "0"},
		} {
			mustGit(barePath, "config", kv[0], kv[1])
		}
		seed := filepath.Join(tmp, "seed-"+name)
		mustGit(tmp, "clone", "-q", barePath, seed)
		if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustGit(seed, "add", "README.md")
		mustGit(seed, "commit", "-q", "-m", "seed "+name)
		mustGit(seed, "push", "-q", "origin", "HEAD:refs/heads/main")
		mustGit(barePath, "symbolic-ref", "HEAD", "refs/heads/main")
		bare[repo] = barePath
	}

	upstream := httptest.NewServer(&cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Root: root,
		Env: []string{
			"GIT_PROJECT_ROOT=" + root,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1",
			"HOME=" + home,
		},
	})
	t.Cleanup(upstream.Close)

	const upstreamSecret = "four-repo-upstream-secret-0123456789"
	t.Setenv("CREDBROKER_TEST_UPSTREAM_TOKEN", upstreamSecret)
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAuditLog(filepath.Join(tmp, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	audit.AddSecret(upstreamSecret)
	srv := NewServer(store, audit, map[string]Entry{
		"git/test": {
			Name: "git/test", Upstream: upstream.URL,
			Username: "x-access-token", TokenEnv: "CREDBROKER_TEST_UPSTREAM_TOKEN",
		},
	})
	srv.EnableLeaseBootstrap()
	srv.CapabilityOnly = true

	admin := httptest.NewServer(srv.AdminHandler())
	t.Cleanup(admin.Close)
	data := httptest.NewServer(srv.DataHandler())
	t.Cleanup(data.Close)
	lc := newLeaseClientForURL(admin.URL, nil)
	ctx := context.Background()
	childTokens := make(map[string]string, len(repos))

	for _, name := range repos {
		repo := "stickland1101/" + name + ".git"
		spec := leaseTestSpec()
		spec.Trace = "tr-four-parent-" + name
		spec.Session = "sess-four-parent-" + name
		spec.Lane = "lane-four-parent-" + name
		spec.Lease = "lease-four-" + name
		spec.Repo = repo
		spec.Grants = []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: DefaultLaneRefAllow(),
			RefDeny:  []string{"refs/heads/main", "refs/heads/beta"},
		}}
		parent, err := lc.Bootstrap(ctx, spec)
		if err != nil {
			t.Fatalf("%s bootstrap: %v", name, err)
		}
		if parent.Cap.Repo != repo {
			t.Fatalf("%s parent repo = %q, want %q", name, parent.Cap.Repo, repo)
		}

		child, shared, err := lc.Derive(ctx, parent.Token, DeriveSpec{
			Trace: "tr-four-child-" + name, Session: "sess-four-child-" + name,
			Lane: "lane-four-child-" + name, Lease: spec.Lease, Backend: spec.Backend,
			Repo: repo, Kind: KindGit, TTL: 5 * time.Minute,
		})
		if err != nil {
			t.Fatalf("%s derive: %v", name, err)
		}
		if shared || child.Token == parent.Token || child.Cap.ID == parent.Cap.ID {
			t.Fatalf("%s child was not derived: shared=%t", name, shared)
		}
		if child.Cap.Repo != repo || child.Cap.DerivedFrom != parent.Cap.ID {
			t.Fatalf("%s child binding wrong: %+v", name, child.Cap)
		}
		if child.Cap.Lane != "lane-four-child-"+name || child.Cap.Lease != spec.Lease || child.Cap.Backend != spec.Backend {
			t.Fatalf("%s child coordinates changed: %+v", name, child.Cap)
		}
		rec, err := store.Lookup(child.Token)
		if err != nil {
			t.Fatalf("%s child lookup: %v", name, err)
		}
		if rec.Repo != repo || len(rec.Grants) != 1 || rec.Grants[0].Entry != "git/test" {
			t.Fatalf("%s child record wrong: repo=%q grants=%+v", name, rec.Repo, rec.Grants)
		}
		childTokens[repo] = child.Token

		url := data.URL + DataPathPrefix + "/v1/git/git%2Ftest/" + repo
		work := filepath.Join(tmp, "work-"+name)
		mustGit(tmp, append(authArgs(child.Token), "clone", "-q", url, work)...)
		if got := strings.TrimSpace(mustGit(work, "rev-parse", "HEAD")); got != bareRev(bare[repo], "refs/heads/main") {
			t.Fatalf("%s clone HEAD %s != upstream main", name, got)
		}
		mustGit(work, append(authArgs(child.Token), "fetch", "-q", "origin")...)
		if err := os.WriteFile(filepath.Join(work, "lane-"+name+".txt"), []byte("lane\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustGit(work, "add", "lane-"+name+".txt")
		mustGit(work, "commit", "-q", "-m", "lane change "+name)
		mustGit(work, append(authArgs(child.Token), "push", "-q", "origin", "HEAD:refs/heads/fix/four-repo")...)
		if bareRev(bare[repo], "refs/heads/fix/four-repo") == "" {
			t.Fatalf("%s push did not land upstream", name)
		}
	}

	// A child capability for bridge must remain unable to read or write the
	// other three exact repositories.
	bridgeToken := childTokens["stickland1101/bridge.git"]
	for _, name := range []string{"colab-lab", "one-agent", "newapi"} {
		repo := "stickland1101/" + name + ".git"
		if _, d := store.Authorize(bridgeToken, "git/test", repo, OpFetch, ""); d == nil || d.Code != CodeRepoNotAllowed {
			t.Fatalf("bridge token fetch %s: denial=%+v, want %s", repo, d, CodeRepoNotAllowed)
		}
		if _, d := store.Authorize(bridgeToken, "git/test", repo, OpPush, "refs/heads/fix/cross"); d == nil || d.Code != CodeRepoNotAllowed {
			t.Fatalf("bridge token push %s: denial=%+v, want %s", repo, d, CodeRepoNotAllowed)
		}
	}
}
