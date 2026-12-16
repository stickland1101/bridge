package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// Regressions for lane-capbind1448 (CAPABILITY-BINDING-LIVE): colab lanes were
// dispatched with a bridge-bound capability because the repo selector only
// read the process -cwd, which production codeg spawns as the placeholder
// "/tmp". The real folder arrives in session/new params.cwd.

// TestSelectDispatchRepoSessionCwdBeatsPlaceholderProcessCwd pins the live
// failure: process cwd is the /tmp placeholder, session cwd is the colab-lab
// worktree; the binding must be colab-lab, sourced from the session.
func TestSelectDispatchRepoSessionCwdBeatsPlaceholderProcessCwd(t *testing.T) {
	root := t.TempDir()
	colab := filepath.Join(root, "colab-lab")
	initGitRepoWithOrigin(t, colab, "https://github.com/stickland1101/colab-lab.git")

	repo, source, err := selectDispatchRepoFromCandidates(context.Background(),
		colab, "/tmp", "stickland1101/bridge.git", false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if repo != "stickland1101/colab-lab.git" || source != dispatchRepoSourceSession {
		t.Fatalf("session folder selected repo=%q source=%q", repo, source)
	}
}

// TestSelectDispatchRepoFourRepos pins exact per-folder binding for the four
// production repositories, including the non-git newapi folder bound through
// the folder repo map, and the process-cwd fallback when no session cwd was
// captured yet.
func TestSelectDispatchRepoFourRepos(t *testing.T) {
	root := t.TempDir()
	folders := map[string]string{}
	for name, repo := range map[string]string{
		"bridge":    "stickland1101/bridge.git",
		"colab-lab": "stickland1101/colab-lab.git",
		"one-agent": "stickland1101/one-agent.git",
	} {
		dir := filepath.Join(root, name)
		initGitRepoWithOrigin(t, dir, "https://github.com/"+repo)
		folders[repo] = dir
	}
	// newapi on the control plane is not a git worktree.
	newapi := filepath.Join(root, "newapi")
	if err := os.MkdirAll(newapi, 0o755); err != nil {
		t.Fatal(err)
	}
	folderRepos := map[string]string{newapi: "stickland1101/newapi.git"}

	declared := "stickland1101/bridge.git"
	for repo, dir := range folders {
		got, _, err := selectDispatchRepoFromCandidates(context.Background(),
			dir, "/tmp", declared, false, folderRepos, true)
		if err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
		if got != repo {
			t.Fatalf("folder %s bound to %q want %q", dir, got, repo)
		}
	}
	// Subdirectory of the mapped non-git folder resolves by prefix.
	sub := filepath.Join(newapi, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, source, err := selectDispatchRepoFromCandidates(context.Background(),
		sub, "/tmp", declared, false, folderRepos, true)
	if err != nil {
		t.Fatal(err)
	}
	if got != "stickland1101/newapi.git" || source != dispatchRepoSourceFolderMap {
		t.Fatalf("non-git newapi folder bound repo=%q source=%q", got, source)
	}
	// No session cwd captured: the process cwd candidate still works (legacy
	// spawns that pass a real -cwd).
	got, source, err = selectDispatchRepoFromCandidates(context.Background(),
		"", folders["stickland1101/colab-lab.git"], declared, false, folderRepos, true)
	if err != nil {
		t.Fatal(err)
	}
	if got != "stickland1101/colab-lab.git" || source != dispatchRepoSourceFolder {
		t.Fatalf("process-cwd fallback bound repo=%q source=%q", got, source)
	}
}

// TestSelectDispatchRepoRefusals pins the fail-loud edges: another owner's
// folder is rejected, and in a multi-repo deployment an unresolved folder
// refuses the silent bridge fallback (while the legacy single-repo fallback
// still works when multiRepo is off).
func TestSelectDispatchRepoRefusals(t *testing.T) {
	root := t.TempDir()
	foreign := filepath.Join(root, "colab-lab")
	initGitRepoWithOrigin(t, foreign, "https://github.com/someone-else/colab-lab.git")
	if _, _, err := selectDispatchRepoFromCandidates(context.Background(),
		foreign, "/tmp", "stickland1101/bridge.git", false, nil, true); err == nil ||
		!strings.Contains(err.Error(), "owner") {
		t.Fatalf("foreign-owner session folder accepted: %v", err)
	}

	plain := filepath.Join(root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err := selectDispatchRepoFromCandidates(context.Background(),
		plain, "/tmp", "stickland1101/bridge.git", false,
		map[string]string{filepath.Join(root, "newapi"): "stickland1101/newapi.git"}, true)
	if err == nil {
		t.Fatal("multi-repo dispatch silently fell back to the declared repo for an unresolved folder")
	}
	if !strings.Contains(err.Error(), plain) || !strings.Contains(err.Error(), "stickland1101/bridge.git") {
		t.Fatalf("fallback refusal must name folder and declared repo: %v", err)
	}

	repo, source, err := selectDispatchRepoFromCandidates(context.Background(),
		plain, "/tmp", "stickland1101/bridge.git", false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if repo != "stickland1101/bridge.git" || source != dispatchRepoSourceDeclaration {
		t.Fatalf("legacy fallback repo=%q source=%q", repo, source)
	}
}

// TestLeaseTokenFileForRepoSessionAndFolderMapSources: folder-sourced repos
// (session or folder-map) without a mapped parent lease are refused, never
// handed another repo's token.
func TestLeaseTokenFileForRepoSessionAndFolderMapSources(t *testing.T) {
	cfg := credDispatchConfig{
		Spec:           credbroker.DispatchSpec{Repo: "stickland1101/bridge.git"},
		LeaseTokenFile: "/fallback.token",
		LeaseTokenFiles: map[string]string{
			"stickland1101/colab-lab.git": "/colab.token",
			"stickland1101/newapi.git":    "/newapi.token",
		},
	}
	for _, tc := range []struct{ repo, source, want string }{
		{"stickland1101/colab-lab.git", dispatchRepoSourceSession, "/colab.token"},
		{"stickland1101/newapi.git", dispatchRepoSourceFolderMap, "/newapi.token"},
	} {
		got, err := cfg.leaseTokenFileForRepo(tc.repo, tc.source)
		if err != nil || got != tc.want {
			t.Fatalf("%s via %s: got=%q err=%v want %q", tc.repo, tc.source, got, err, tc.want)
		}
	}
	if _, err := cfg.leaseTokenFileForRepo("stickland1101/one-agent.git", dispatchRepoSourceSession); err == nil {
		t.Fatal("unmapped session repo silently reused a fallback token")
	}
	if _, err := cfg.leaseTokenFileForRepo("stickland1101/one-agent.git", dispatchRepoSourceFolderMap); err == nil {
		t.Fatal("unmapped folder-map repo silently reused a fallback token")
	}
}

func writeFolderRepoMap(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "folder-repos.json")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseFolderRepoMapFile(t *testing.T) {
	root := t.TempDir()
	newapi := filepath.Join(root, "newapi")
	good := `{"version":1,"folders":{"` + newapi + `":"stickland1101/NewAPI"}}`
	got, err := parseFolderRepoMapFile(writeFolderRepoMap(t, good, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if got[newapi] != "stickland1101/newapi.git" {
		t.Fatalf("newapi binding not normalized: %+v", got)
	}
	if repo, ok := folderRepoForPath(got, filepath.Join(newapi, "deep", "dir")); !ok || repo != "stickland1101/newapi.git" {
		t.Fatalf("prefix match failed: %q %v", repo, ok)
	}

	bad := []struct {
		name string
		body string
		mode os.FileMode
	}{
		{"loose mode", `{"folders":{"/tmp/x":"owner/repo.git"}}`, 0o644},
		{"relative folder", `{"folders":{"relative/path":"owner/repo.git"}}`, 0o600},
		{"unclean folder", `{"folders":{"/tmp//x":"owner/repo.git"}}`, 0o600},
		{"wildcard repo", `{"folders":{"/tmp/x":"owner/*.git"}}`, 0o600},
		{"empty folders", `{"folders":{}}`, 0o600},
		{"unknown field", `{"folders":{"/tmp/x":"owner/repo.git"},"extra":true}`, 0o600},
		{"trailing json", `{"folders":{"/tmp/x":"owner/repo.git"}} {}`, 0o600},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseFolderRepoMapFile(writeFolderRepoMap(t, tc.body, tc.mode)); err == nil {
				t.Fatalf("accepted invalid folder map: %s", tc.body)
			}
		})
	}
	if _, err := parseFolderRepoMapFile("relative/path.json"); err == nil {
		t.Fatal("relative folder map path accepted")
	}
}

// TestIssueDispatchSessionCwdSelectsRepoDespitePlaceholderLocalCwd is the
// end-to-end live regression: the runner's process cwd is the "/tmp"
// placeholder and the colab folder only arrived via session/new.
func TestIssueDispatchSessionCwdSelectsRepoDespitePlaceholderLocalCwd(t *testing.T) {
	_, sock, lc := stage7Broker(t)
	parentSpec := stage7LeaseSpec()
	parentSpec.Repo = "owner/colab-lab.git"
	parent, err := lc.Bootstrap(context.Background(), parentSpec)
	if err != nil {
		t.Fatal(err)
	}
	parentToken := writeLeaseTokenFile(t, parent.Token)

	root := t.TempDir()
	folder := filepath.Join(root, "colab-lab")
	initGitRepoWithOrigin(t, folder, "https://github.com/owner/colab-lab.git")

	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example/v1",
		Spec:            credbroker.DispatchSpec{Repo: "owner/bridge.git"},
		Mode:            credDispatchModeLease,
		LeaseTokenFiles: map[string]string{"owner/colab-lab.git": parentToken},
	}
	r := stage7Runner(cfg, "tr-7", "lane-b")
	r.cfg.localCwd = "/tmp" // production placeholder spawn
	r.noteSessionCwd(folder)

	_, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if h == nil || h.Repo != "owner/colab-lab.git" {
		t.Fatalf("dispatch bound to %+v, want owner/colab-lab.git", h)
	}
}

// TestIssueDispatchFolderMapSelectsNonGitRepo: a plain (non-git) newapi
// folder binds exactly to newapi via the folder map, end to end.
func TestIssueDispatchFolderMapSelectsNonGitRepo(t *testing.T) {
	_, sock, lc := stage7Broker(t)
	parentSpec := stage7LeaseSpec()
	parentSpec.Repo = "owner/newapi.git"
	parent, err := lc.Bootstrap(context.Background(), parentSpec)
	if err != nil {
		t.Fatal(err)
	}
	parentToken := writeLeaseTokenFile(t, parent.Token)

	root := t.TempDir()
	folder := filepath.Join(root, "newapi")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := credDispatchConfig{
		AdminSocket: sock, BrokerURL: "https://cred.example/v1",
		Spec:            credbroker.DispatchSpec{Repo: "owner/bridge.git"},
		Mode:            credDispatchModeLease,
		LeaseTokenFiles: map[string]string{"owner/newapi.git": parentToken},
		FolderRepos:     map[string]string{folder: "owner/newapi.git"},
	}
	r := stage7Runner(cfg, "tr-7", "lane-b")
	r.cfg.localCwd = "/tmp"
	r.noteSessionCwd(folder)

	_, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if h == nil || h.Repo != "owner/newapi.git" {
		t.Fatalf("dispatch bound to %+v, want owner/newapi.git", h)
	}
}

// TestRepoProbeRefusesDispatchOnNon200: in capability-only mode a broker
// answer other than HTTP 200 for the selected repo refuses the dispatch and
// names the repo; a 200 lets it through.
func TestRepoProbeRefusesDispatchOnNon200(t *testing.T) {
	newRunner := func(t *testing.T, probe repoProbeFunc) *acpRunner {
		_, sock, lc := stage7Broker(t)
		parentSpec := stage7LeaseSpec()
		parentSpec.Repo = "owner/colab-lab.git"
		parent, err := lc.Bootstrap(context.Background(), parentSpec)
		if err != nil {
			t.Fatal(err)
		}
		parentToken := writeLeaseTokenFile(t, parent.Token)
		root := t.TempDir()
		folder := filepath.Join(root, "colab-lab")
		initGitRepoWithOrigin(t, folder, "https://github.com/owner/colab-lab.git")
		cfg := credDispatchConfig{
			AdminSocket: sock, BrokerURL: "https://cred.example/v1",
			Spec:            credbroker.DispatchSpec{Repo: "owner/bridge.git"},
			Mode:            credDispatchModeLease,
			LeaseTokenFiles: map[string]string{"owner/colab-lab.git": parentToken},
			CapabilityOnly:  true,
			RepoProbe:       true,
		}
		r := stage7Runner(cfg, "tr-7", "lane-b")
		r.cfg.localCwd = "/tmp"
		r.noteSessionCwd(folder)
		r.credDispatch.repoProbe = probe
		return r
	}

	r := newRunner(t, func(context.Context, string, string, string) (int, error) {
		return http.StatusForbidden, nil
	})
	_, h, err := r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), nil)
	if err == nil {
		t.Fatal("403 repo probe did not refuse the dispatch")
	}
	if h != nil {
		t.Fatalf("refused dispatch returned a handle: %+v", h)
	}
	if !strings.Contains(err.Error(), "owner/colab-lab.git") || !strings.Contains(err.Error(), "403") {
		t.Fatalf("probe refusal must name repo and status: %v", err)
	}

	r = newRunner(t, func(context.Context, string, string, string) (int, error) {
		return http.StatusOK, nil
	})
	_, h, err = r.issueDispatchCredentialHandle(context.Background(), stage7Target("lease-7"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if h == nil || h.Repo != "owner/colab-lab.git" {
		t.Fatalf("200 probe dispatch bound to %+v", h)
	}
}

// TestHTTPRepoProbeShape pins the probe request: broker git relay path for
// the exact repo, capability as Bearer, service=git-upload-pack.
func TestHTTPRepoProbeShape(t *testing.T) {
	var gotPath, gotAuth, gotService string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotService = r.URL.Query().Get("service")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	status, err := httpRepoProbe(context.Background(), srv.URL+"/v1/cred",
		"stickland1101/colab-lab.git", "cbt_testtoken")
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusForbidden {
		t.Fatalf("status=%d want 403", status)
	}
	if gotPath != "/v1/cred/v1/git/git/github/stickland1101/colab-lab.git/info/refs" {
		t.Fatalf("probe path=%q", gotPath)
	}
	if gotAuth != "Bearer cbt_testtoken" {
		t.Fatalf("probe auth header wrong shape")
	}
	if gotService != "git-upload-pack" {
		t.Fatalf("probe service=%q", gotService)
	}
	if _, err := httpRepoProbe(context.Background(), srv.URL, "stickland1101/*.git", "cbt_x"); err == nil {
		t.Fatal("wildcard repo reached the probe endpoint construction")
	}
}

// TestParseCredDispatchConfigFolderMapAndProbeDefaults: the folder map is
// parsed at startup, and the probe defaults on only in capability-only mode
// unless explicitly switched off.
func TestParseCredDispatchConfigFolderMapAndProbeDefaults(t *testing.T) {
	tokenFile := writeLeaseTokenFile(t, "cbt_parenttoken")
	folder := filepath.Join(t.TempDir(), "newapi")
	folderMap := writeFolderRepoMap(t,
		`{"version":1,"folders":{"`+folder+`":"stickland1101/newapi.git"}}`, 0o600)
	base := map[string]string{
		envCredDispatch:       "on",
		envCredAdminSocket:    "/tmp/cred-admin.sock",
		envCredBrokerURL:      "https://cred.example/v1",
		envCredDeclaration:    `{"repo":"stickland1101/bridge.git","grants":[{"entry":"git/github","ops":["fetch","push"],"ref_allow":["refs/heads/fix/*"],"ref_deny":["refs/heads/beta","refs/heads/main"]}]}`,
		envCredDispatchMode:   credDispatchModeLease,
		envCredLeaseTokenFile: tokenFile,
		envCredFolderRepoMap:  folderMap,
		envCredCapabilityOnly: "on",
	}
	cfg, err := parseCredDispatchConfig(envMap(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FolderRepos[folder] != "stickland1101/newapi.git" {
		t.Fatalf("folder map not parsed: %+v", cfg.FolderRepos)
	}
	if !cfg.RepoProbe {
		t.Fatal("probe must default on in capability-only mode")
	}

	off := map[string]string{}
	for k, v := range base {
		off[k] = v
	}
	off[envCredRepoProbe] = "off"
	cfg, err = parseCredDispatchConfig(envMap(off))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RepoProbe {
		t.Fatal("explicit probe=off must win over the capability-only default")
	}

	bad := map[string]string{}
	for k, v := range base {
		bad[k] = v
	}
	bad[envCredFolderRepoMap] = "relative/folders.json"
	if _, err := parseCredDispatchConfig(envMap(bad)); err == nil {
		t.Fatal("relative folder map path accepted at startup")
	}
}

// TestNoteSessionCwdFromSessionFrames: session/new and session/load params.cwd
// are captured; unrelated lines are ignored.
func TestNoteSessionCwdFromSessionFrames(t *testing.T) {
	r := &acpRunner{}
	if got := r.currentSessionCwd(); got != "" {
		t.Fatalf("unexpected initial cwd %q", got)
	}
	_, _, cwd, ok := parseSessionNew([]byte(`{"method":"session/new","params":{"cwd":"/home/collin/colab-lab","sessionId":"s1"}}`))
	if !ok || cwd != "/home/collin/colab-lab" {
		t.Fatalf("parseSessionNew cwd=%q ok=%v", cwd, ok)
	}
	r.noteSessionCwd(cwd)
	if got := r.currentSessionCwd(); got != "/home/collin/colab-lab" {
		t.Fatalf("captured cwd=%q", got)
	}
	lp, ok := parseSessionLoad([]byte(`{"method":"session/load","params":{"sessionId":"s1","cwd":"/home/collin/one-agent"}}`))
	if !ok || lp.Cwd != "/home/collin/one-agent" {
		t.Fatalf("parseSessionLoad=%+v ok=%v", lp, ok)
	}
}
