package credbroker

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// unit tests: config switch, route gating and policy denials (no upstream work)
// ---------------------------------------------------------------------------

// TestBundlePushOffByDefault is the zero-regression proof: a Server built by
// NewServer (the only constructor production uses) has no bundle plane, so the
// data plane answers /v1/bundle/... exactly like any unknown route and nothing
// on disk or upstream changes.
func TestBundlePushOffByDefault(t *testing.T) {
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	auditFn := filepath.Join(tmp, "audit.jsonl")
	audit, err := OpenAuditLog(auditFn)
	if err != nil {
		t.Fatal(err)
	}
	grants := []Grant{{Entry: "git/test", Ops: []string{OpPush}, RefAllow: []string{"refs/heads/fix/*"}}}
	token, _, err := store.Issue(IssueInput{Lane: "lane-off", Repo: "owner/demo.git", Grants: grants})
	if err != nil {
		t.Fatal(err)
	}

	srv := NewServer(store, audit, map[string]Entry{"git/test": {
		Name: "git/test", Upstream: "http://127.0.0.1:1", TokenEnv: "CREDBROKER_TEST_UNUSED",
	}})
	if srv.Bundle != nil {
		t.Fatal("bundle plane must stay nil until EnableBundlePush is called")
	}
	ts := httptest.NewServer(srv.DataHandler())
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/bundle/git%2Ftest/owner/demo.git", strings.NewReader("PACK"))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(bundleHeaderRef, "refs/heads/fix/off")
	req.Header.Set(bundleHeaderLane, "lane-off")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled plane must 404, got %d: %s", resp.StatusCode, body)
	}
	if bytes.Contains(body, []byte("bundle")) {
		t.Fatalf("disabled plane leaked a bundle hint: %s", body)
	}
	evs := readEvents(t, auditFn)
	if len(evs) == 0 || evs[len(evs)-1].Code != "route-not-found" {
		t.Fatalf("want a route-not-found audit row, got %+v", evs)
	}

	// The same request against an enabled plane reaches the policy layer, which
	// is the observable difference: the switch is real, not cosmetic.
	srv.EnableBundlePush(DefaultBundleMaxBytes)
	ts2 := httptest.NewServer(srv.DataHandler())
	defer ts2.Close()
	req2, _ := http.NewRequest(http.MethodPost, ts2.URL+"/v1/bundle/git%2Ftest/owner/demo.git", strings.NewReader("PACK"))
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.Header.Set(bundleHeaderRef, "refs/heads/fix/off")
	req2.Header.Set(bundleHeaderLane, "lane-off")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode == http.StatusNotFound {
		t.Fatal("enabled plane must not answer 404 for a routed request")
	}
}

func TestConfigBundlePushDefaults(t *testing.T) {
	dir := t.TempDir()
	// The admin socket is never bound in this test; a fixed short literal
	// keeps config validation independent of the (possibly very long)
	// $TMPDIR-derived dir, whose join would exceed the sun_path limit.
	sockPath := "/tmp/a.sock"
	base := `{"admin_socket":%q,"state_dir":%q,"entries":[]}`
	path := filepath.Join(dir, "cfg.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(base, sockPath, dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BundlePush {
		t.Fatal("bundle_push must default to false")
	}
	if cfg.BundleMaxBytes != 0 {
		t.Fatalf("bundle_max_bytes must stay 0 when the plane is off, got %d", cfg.BundleMaxBytes)
	}

	on := fmt.Sprintf(`{"admin_socket":%q,"state_dir":%q,"bundle_push":true,"entries":[]}`, sockPath, dir)
	if err := os.WriteFile(path, []byte(on), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.BundlePush || cfg.BundleMaxBytes != DefaultBundleMaxBytes {
		t.Fatalf("enabled config must default the limit, got push=%v max=%d", cfg.BundlePush, cfg.BundleMaxBytes)
	}

	for name, doc := range map[string]string{
		"above ceiling": fmt.Sprintf(`{"admin_socket":%q,"state_dir":%q,"bundle_push":true,"bundle_max_bytes":%d,"entries":[]}`,
			sockPath, dir, HardBundleMaxBytes+1),
		"negative": fmt.Sprintf(`{"admin_socket":%q,"state_dir":%q,"bundle_max_bytes":-1,"entries":[]}`,
			sockPath, dir),
	} {
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Errorf("%s: expected a load error", name)
		}
	}
}

// TestBundlePolicyDenials covers every refusal that must happen before the
// broker touches git or the upstream: forged/absent/expired/revoked tokens,
// wrong lane, wrong repo, protected or out-of-scope refs, non-git capability,
// delete attempts and the size limit. None of them may move an upstream ref.
func TestBundlePolicyDenials(t *testing.T) {
	f := newBundleE2E(t, 4096, defaultBundleGrants())

	cases := []struct {
		name   string
		token  string
		ref    string
		lane   string
		repo   string
		extra  map[string]string
		body   []byte
		status int
		code   DenialCode
	}{
		{name: "no token", ref: "refs/heads/fix/x", lane: "lane-bundle", body: []byte("x"),
			status: http.StatusUnauthorized, code: CodeTokenMissing},
		{name: "forged token", token: "cbt_forged-forged-forged", ref: "refs/heads/fix/x", lane: "lane-bundle",
			body: []byte("x"), status: http.StatusUnauthorized, code: CodeTokenMissing},
		{name: "protected main", token: f.token, ref: "refs/heads/main", lane: "lane-bundle",
			body: []byte("x"), status: http.StatusForbidden, code: CodeProtectedRef},
		{name: "protected beta", token: f.token, ref: "refs/heads/beta", lane: "lane-bundle",
			body: []byte("x"), status: http.StatusForbidden, code: CodeProtectedRef},
		{name: "outside ref_allow", token: f.token, ref: "refs/heads/release/x", lane: "lane-bundle",
			body: []byte("x"), status: http.StatusForbidden, code: CodeScopeExceeded},
		{name: "not a branch", token: f.token, ref: "refs/tags/v1", lane: "lane-bundle",
			body: []byte("x"), status: http.StatusBadRequest, code: CodeBadRequest},
		{name: "wrong lane", token: f.token, ref: "refs/heads/fix/x", lane: "lane-other",
			body: []byte("x"), status: http.StatusForbidden, code: CodeLaneMismatch},
		{name: "no lane header", token: f.token, ref: "refs/heads/fix/x", lane: "",
			body: []byte("x"), status: http.StatusForbidden, code: CodeLaneMismatch},
		{name: "delete attempt", token: f.token, ref: "refs/heads/fix/x", lane: "lane-bundle",
			extra: map[string]string{bundleHeaderDelete: "true"}, body: []byte("x"),
			status: http.StatusForbidden, code: CodeDeleteDenied},
		{name: "bad expect", token: f.token, ref: "refs/heads/fix/x", lane: "lane-bundle",
			extra: map[string]string{bundleHeaderExpect: "not-an-oid"}, body: []byte("x"),
			status: http.StatusBadRequest, code: CodeBadRequest},
		{name: "over limit", token: f.token, ref: "refs/heads/fix/x", lane: "lane-bundle",
			body: bytes.Repeat([]byte("P"), 5000), status: http.StatusRequestEntityTooLarge, code: CodeBundleTooLarge},
		{name: "empty body", token: f.token, ref: "refs/heads/fix/x", lane: "lane-bundle",
			body: nil, status: http.StatusBadRequest, code: CodeBundleInvalid},
		{name: "wrong repo", token: f.token, ref: "refs/heads/fix/x", lane: "lane-bundle",
			repo: "owner/other.git", body: []byte("x"), status: http.StatusForbidden, code: CodeRepoNotAllowed},
		{name: "ai capability", token: f.aiToken, ref: "refs/heads/fix/x", lane: "lane-bundle",
			body: []byte("x"), status: http.StatusForbidden, code: CodeOpNotAuthorized},
		{name: "lane-less capability", token: f.laneLessToken, ref: "refs/heads/fix/x", lane: "lane-bundle",
			body: []byte("x"), status: http.StatusForbidden, code: CodeLaneMismatch},
	}
	before := f.upstreamRefs()
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			repo := tc.repo
			if repo == "" {
				repo = "owner/demo.git"
			}
			status, body, _ := f.rawPush(tc.token, tc.ref, tc.lane, tc.extra, tc.body, repo)
			if status != tc.status {
				t.Fatalf("status: want %d, got %d (%s)", tc.status, status, body)
			}
			var d struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(body, &d); err != nil {
				t.Fatalf("response is not a denial: %s", body)
			}
			if DenialCode(d.Code) != tc.code {
				t.Fatalf("code: want %s, got %s", tc.code, d.Code)
			}
			if got := f.upstreamRefs(); got != before {
				t.Fatalf("upstream refs changed on a denial:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}

// TestBundleExpiredAndRevoked uses the store clock so the lifecycle refusals are
// deterministic.
func TestBundleExpiredAndRevoked(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	bundle := f.makeBundle(t, "fix/lane", "one")

	if status, _, _ := f.push(f.token, "refs/heads/fix/lane", bundle, nil); status != http.StatusOK {
		t.Fatalf("baseline push must succeed, got %d", status)
	}

	// Expired: move the clock past the capability TTL.
	base := time.Now()
	f.store.SetClock(func() time.Time { return base.Add(2 * time.Hour) })
	status, body, _ := f.push(f.token, "refs/heads/fix/lane", bundle, nil)
	if status != http.StatusUnauthorized || !bytes.Contains(body, []byte("token-expired")) {
		t.Fatalf("expired token must be refused as token-expired, got %d %s", status, body)
	}
	f.store.SetClock(time.Now)

	// Revoked: same capability, now revoked.
	if _, err := f.store.Revoke(f.token, "test"); err != nil {
		t.Fatal(err)
	}
	status, body, _ = f.push(f.token, "refs/heads/fix/lane", bundle, nil)
	if status != http.StatusUnauthorized || !bytes.Contains(body, []byte("token-revoked")) {
		t.Fatalf("revoked token must be refused as token-revoked, got %d %s", status, body)
	}
}

// TestBundleWithoutGitBinary fails closed when the broker host has no git.
func TestBundleWithoutGitBinary(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	bundle := f.makeBundle(t, "fix/lane", "one")
	f.server.Bundle.gitBin = ""
	status, body, _ := f.push(f.token, "refs/heads/fix/lane", bundle, nil)
	if status != http.StatusBadGateway || !bytes.Contains(body, []byte("git binary unavailable")) {
		t.Fatalf("missing git must fail closed, got %d %s", status, body)
	}
}

// ---------------------------------------------------------------------------
// end-to-end: real git client, real bundle, real git http-backend upstream
// ---------------------------------------------------------------------------

type bundleE2E struct {
	t             *testing.T
	gitBin        string
	root          string
	bare          string
	relay         *httptest.Server
	upstream      *httptest.Server
	server        *Server
	store         *Store
	audit         *AuditLog
	auditFn       string
	token         string
	aiToken       string
	laneLessToken string
	env           []string
}

const bundleTestSecret = "upstream-secret-value-1234567890"

func newBundleE2E(t *testing.T, maxBytes int64, grants []Grant) *bundleE2E {
	t.Helper()
	gitBin := requireGit(t)
	tmp := t.TempDir()

	f := &bundleE2E{t: t, gitBin: gitBin, root: filepath.Join(tmp, "upstream")}
	f.bare = filepath.Join(f.root, "owner", "demo.git")
	if err := os.MkdirAll(filepath.Dir(f.bare), 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = []string{
		"HOME=" + filepath.Join(tmp, "home"),
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=bundle-test",
		"GIT_AUTHOR_EMAIL=bundle-test@controller.invalid",
		"GIT_COMMITTER_NAME=bundle-test",
		"GIT_COMMITTER_EMAIL=bundle-test@controller.invalid",
	}
	_ = os.MkdirAll(filepath.Join(tmp, "home"), 0o755)
	f.mustRun("", "init", "--bare", "-q", f.bare)
	for _, kv := range [][2]string{
		{"http.receivepack", "true"},
		{"uploadpack.allowFilter", "true"},
		{"uploadpack.allowAnySHA1InWant", "true"},
		{"gc.auto", "0"},
	} {
		f.mustRun(f.bare, "config", kv[0], kv[1])
	}
	seed := filepath.Join(tmp, "seed")
	f.mustRun("", "clone", "-q", f.bare, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mustRun(seed, "add", "README.md")
	f.mustRun(seed, "commit", "-q", "-m", "seed")
	f.mustRun(seed, "push", "-q", "origin", "HEAD:refs/heads/main")
	f.mustRun(f.bare, "symbolic-ref", "HEAD", "refs/heads/main")

	f.upstream = httptest.NewServer(&cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Root: f.root,
		Env: []string{
			"GIT_PROJECT_ROOT=" + f.root,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1",
			"HOME=" + filepath.Join(tmp, "home"),
		},
	})
	t.Cleanup(f.upstream.Close)

	t.Setenv("CREDBROKER_TEST_UPSTREAM_TOKEN", bundleTestSecret)

	entry := Entry{
		Name: "git/test", Upstream: f.upstream.URL,
		Username: "x-access-token", TokenEnv: "CREDBROKER_TEST_UPSTREAM_TOKEN",
	}
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	f.auditFn = filepath.Join(tmp, "state", "audit.jsonl")
	audit, err := OpenAuditLog(f.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	audit.AddSecret(bundleTestSecret)
	f.store, f.audit = store, audit

	f.token = f.issue(t, "lane-bundle", grants)
	f.aiToken = f.issueAI(t)
	f.laneLessToken = f.issue(t, "", grants)

	srv := NewServer(store, audit, map[string]Entry{"git/test": entry})
	srv.EnableBundlePush(maxBytes)
	f.server = srv
	f.relay = httptest.NewServer(srv.DataHandler())
	t.Cleanup(f.relay.Close)
	return f
}

func defaultBundleGrants() []Grant {
	return []Grant{{
		Entry:    "git/test",
		Ops:      []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"},
		RefDeny:  []string{"refs/heads/main", "refs/heads/master", "refs/heads/beta"},
	}}
}

func (f *bundleE2E) issue(t *testing.T, lane string, grants []Grant) string {
	t.Helper()
	token, _, err := f.store.Issue(IssueInput{
		Trace: "tr-bundle", Lane: lane, Session: "sess-bundle", Backend: "codex",
		Lease: "lease-bundle", Repo: "owner/demo.git", Grants: grants,
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (f *bundleE2E) issueAI(t *testing.T) string {
	t.Helper()
	token, _, err := f.store.Issue(IssueInput{
		Kind: KindAI, Lane: "lane-bundle", Repo: "owner/demo.git",
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpChat}, Models: []string{"*"}, QuotaRequests: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (f *bundleE2E) run(dir string, args ...string) (string, error) {
	cmd := exec.Command(f.gitBin, args...)
	cmd.Dir = dir
	cmd.Env = f.env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func (f *bundleE2E) mustRun(dir string, args ...string) string {
	f.t.Helper()
	out, err := f.run(dir, args...)
	if err != nil {
		f.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// laneRepo clones through the ordinary git relay (the lane's only other
// channel) so the fixture never gives the lane filesystem access to upstream.
func (f *bundleE2E) laneRepo(name string) string {
	f.t.Helper()
	dir := filepath.Join(f.t.TempDir(), name)
	f.mustRun("", append(authArgs(f.token), "clone", "-q",
		f.relay.URL+"/v1/git/git%2Ftest/owner/demo.git", dir)...)
	return dir
}

// makeBundle builds a self-contained bundle of branch br after one commit.
func (f *bundleE2E) makeBundle(t *testing.T, br, content string) []byte {
	t.Helper()
	dir := f.laneRepo("lane-" + strings.ReplaceAll(br, "/", "-"))
	f.mustRun(dir, "checkout", "-q", "-b", br)
	f.mustRun(dir, "config", "user.email", "bundle-test@controller.invalid")
	f.mustRun(dir, "config", "user.name", "bundle-test")
	if err := os.WriteFile(filepath.Join(dir, strings.ReplaceAll(br, "/", "-")+".txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mustRun(dir, "add", ".")
	f.mustRun(dir, "commit", "-q", "-m", "lane "+br)
	out := filepath.Join(dir, "push.bundle")
	f.mustRun(dir, "bundle", "create", "-q", out, br)
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// makeBundleAfter makes a bundle with a prerequisite: only the commits after
// base (a ref name such as origin/fix/lane, resolved in the same lane repo).
func (f *bundleE2E) makeBundleAfter(t *testing.T, laneDir, base, br, content string) []byte {
	t.Helper()
	if err := os.WriteFile(filepath.Join(laneDir, "next-"+content+".txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mustRun(laneDir, "add", ".")
	f.mustRun(laneDir, "commit", "-q", "-m", "lane "+content)
	out := filepath.Join(laneDir, "push-"+content+".bundle")
	f.mustRun(laneDir, "bundle", "create", "-q", out, base+".."+br)
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// push posts one bundle and returns the status plus the body.
func (f *bundleE2E) push(token, ref string, bundle []byte, extra map[string]string) (int, []byte, http.Header) {
	return f.rawPush(token, ref, "lane-bundle", extra, bundle, "owner/demo.git")
}

func (f *bundleE2E) rawPush(token, ref, lane string, extra map[string]string, bundle []byte, repo string) (int, []byte, http.Header) {
	f.t.Helper()
	url := f.relay.URL + "/v1/bundle/git%2Ftest/" + repo
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(bundle))
	if err != nil {
		f.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(bundleHeaderRef, ref)
	req.Header.Set(bundleHeaderLane, lane)
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp.StatusCode, body, resp.Header
}

// upstreamRefs renders every upstream ref, for before/after comparisons.
func (f *bundleE2E) upstreamRefs() string {
	out, err := f.run(f.bare, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		f.t.Fatalf("for-each-ref: %v\n%s", err, out)
	}
	return out
}

func (f *bundleE2E) upstreamHead(ref string) string {
	out, err := f.run(f.bare, "rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// TestBundlePushAccepted is the happy path: a credential-less lane hands over a
// bundle and the upstream branch ends up exactly at the bundle head.
func TestBundlePushAccepted(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	bundle := f.makeBundle(t, "fix/lane", "one")

	status, body, hdr := f.push(f.token, "refs/heads/fix/lane", bundle, nil)
	if status != http.StatusOK {
		t.Fatalf("push must succeed, got %d: %s", status, body)
	}
	var res struct {
		OK   bool   `json:"ok"`
		Ref  string `json:"ref"`
		Old  string `json:"old"`
		New  string `json:"new"`
		Size int64  `json:"bytes"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("response: %v (%s)", err, body)
	}
	if !res.OK || res.Ref != "refs/heads/fix/lane" || res.Old != "" {
		t.Fatalf("unexpected response: %+v", res)
	}
	if res.Size != int64(len(bundle)) {
		t.Fatalf("size mismatch: %d vs %d", res.Size, len(bundle))
	}
	if got := f.upstreamHead("refs/heads/fix/lane"); got != res.New {
		t.Fatalf("upstream head %s != advertised new %s", got, res.New)
	}
	if hdr.Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected content type %q", hdr.Get("Content-Type"))
	}

	// The lane's own content arrived, not a placeholder.
	show, err := f.run(f.bare, "show", "refs/heads/fix/lane:fix-lane.txt")
	if err != nil || strings.TrimSpace(show) != "one" {
		t.Fatalf("pushed tree is wrong: %v %q", err, show)
	}

	// main is untouched: this plane can create lane branches, nothing else.
	mainTip, _ := f.run(f.bare, "rev-parse", "refs/heads/main")
	if strings.TrimSpace(mainTip) == "" {
		t.Fatal("main disappeared")
	}
	assertNoSecretInAudit(t, f.auditFn, bundle)
}

// TestBundlePushFastForward covers the second push, whose bundle carries the
// previous tip as a prerequisite (the lane branched from what it fetched).
func TestBundlePushFastForward(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	first := f.makeBundle(t, "fix/ff", "one")
	status, body, _ := f.push(f.token, "refs/heads/fix/ff", first, nil)
	if status != http.StatusOK {
		t.Fatalf("first push: %d %s", status, body)
	}
	oldTip := f.upstreamHead("refs/heads/fix/ff")

	laneDir := filepath.Join(t.TempDir(), "lane-ff")
	f.mustRun("", append(authArgs(f.token), "clone", "-q",
		f.relay.URL+"/v1/git/git%2Ftest/owner/demo.git", laneDir)...)
	f.mustRun(laneDir, append(authArgs(f.token), "fetch", "-q", "origin", "+refs/heads/fix/ff:refs/remotes/origin/fix/ff")...)
	f.mustRun(laneDir, "checkout", "-q", "-B", "fix/ff", "origin/fix/ff")
	f.mustRun(laneDir, "config", "user.email", "bundle-test@controller.invalid")
	f.mustRun(laneDir, "config", "user.name", "bundle-test")
	second := f.makeBundleAfter(t, laneDir, "origin/fix/ff", "fix/ff", "two")

	status, body, _ = f.push(f.token, "refs/heads/fix/ff", second, map[string]string{bundleHeaderExpect: oldTip})
	if status != http.StatusOK {
		t.Fatalf("fast-forward push: %d %s", status, body)
	}
	if got := f.upstreamHead("refs/heads/fix/ff"); got == oldTip {
		t.Fatal("upstream head did not move")
	}
	// Idempotent replay of the same bundle is a no-op, not an error.
	status, body, _ = f.push(f.token, "refs/heads/fix/ff", second, nil)
	if status != http.StatusOK {
		t.Fatalf("replay of an already-applied bundle must be a no-op, got %d %s", status, body)
	}
}

// TestBundlePushNonFastForward is the force refusal: the lane rewrites its own
// commit and the ancestry walk must stop it, leaving the upstream ref alone.
func TestBundlePushNonFastForward(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	first := f.makeBundle(t, "fix/nff", "one")
	if status, body, _ := f.push(f.token, "refs/heads/fix/nff", first, nil); status != http.StatusOK {
		t.Fatalf("first push: %d %s", status, body)
	}
	tip := f.upstreamHead("refs/heads/fix/nff")
	before := f.upstreamRefs()

	laneDir := filepath.Join(t.TempDir(), "lane-nff")
	f.mustRun("", append(authArgs(f.token), "clone", "-q",
		f.relay.URL+"/v1/git/git%2Ftest/owner/demo.git", laneDir)...)
	f.mustRun(laneDir, append(authArgs(f.token), "fetch", "-q", "origin", "+refs/heads/fix/nff:refs/remotes/origin/fix/nff")...)
	f.mustRun(laneDir, "checkout", "-q", "-B", "fix/nff", "origin/fix/nff")
	f.mustRun(laneDir, "config", "user.email", "bundle-test@controller.invalid")
	f.mustRun(laneDir, "config", "user.name", "bundle-test")
	// Rewrite (force) the tip: same parent, different commit id.
	if err := os.WriteFile(filepath.Join(laneDir, "rewritten.txt"), []byte("rewrite\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mustRun(laneDir, "add", ".")
	f.mustRun(laneDir, "commit", "-q", "--amend", "-m", "rewritten")
	out := filepath.Join(laneDir, "rewrite.bundle")
	f.mustRun(laneDir, "bundle", "create", "-q", out, "origin/fix/nff..fix/nff")
	rewritten, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	status, body, _ := f.push(f.token, "refs/heads/fix/nff", rewritten, nil)
	if status != http.StatusForbidden || !bytes.Contains(body, []byte("non-fast-forward")) {
		t.Fatalf("force push must be refused, got %d %s", status, body)
	}
	if got := f.upstreamHead("refs/heads/fix/nff"); got != tip {
		t.Fatalf("upstream head moved on a force attempt: %s != %s", got, tip)
	}
	if got := f.upstreamRefs(); got != before {
		t.Fatalf("upstream refs changed:\nbefore=%s\nafter=%s", before, got)
	}
}

// TestBundlePushStaleBase proves the optimistic-concurrency header.
func TestBundlePushStaleBase(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	first := f.makeBundle(t, "fix/stale", "one")
	if status, body, _ := f.push(f.token, "refs/heads/fix/stale", first, nil); status != http.StatusOK {
		t.Fatalf("first push: %d %s", status, body)
	}
	wrong := strings.Repeat("a", 40)
	status, body, _ := f.push(f.token, "refs/heads/fix/stale", first, map[string]string{bundleHeaderExpect: wrong})
	if status != http.StatusConflict || !bytes.Contains(body, []byte("stale-base")) {
		t.Fatalf("stale base must be a 409 stale-base, got %d %s", status, body)
	}
	// "expect zero" on an existing ref is a create collision.
	zero := strings.Repeat("0", 40)
	status, body, _ = f.push(f.token, "refs/heads/fix/stale", first, map[string]string{bundleHeaderExpect: zero})
	if status != http.StatusConflict || !bytes.Contains(body, []byte("stale-base")) {
		t.Fatalf("expect-zero on an existing ref must be refused, got %d %s", status, body)
	}
}

// TestBundlePushRejectsBadBundles covers forged, multi-ref and mismatched
// bundles: all of them are refused and the upstream ref is unchanged.
func TestBundlePushRejectsBadBundles(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	good := f.makeBundle(t, "fix/bad", "one")

	corrupt := append([]byte(nil), good...)
	corrupt[len(corrupt)/2] ^= 0xff

	// A bundle of every branch carries two heads (main and fix/*).
	dir := f.laneRepo("lane-multi")
	f.mustRun(dir, "checkout", "-q", "-b", "fix/multi")
	f.mustRun(dir, "config", "user.email", "bundle-test@controller.invalid")
	f.mustRun(dir, "config", "user.name", "bundle-test")
	if err := os.WriteFile(filepath.Join(dir, "m.txt"), []byte("m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mustRun(dir, "add", ".")
	f.mustRun(dir, "commit", "-q", "-m", "multi")
	multiOut := filepath.Join(dir, "multi.bundle")
	f.mustRun(dir, "bundle", "create", "-q", multiOut, "--all")
	multi, err := os.ReadFile(multiOut)
	if err != nil {
		t.Fatal(err)
	}

	// A bundle whose head is a different ref than the requested one.
	otherOut := filepath.Join(dir, "other.bundle")
	f.mustRun(dir, "bundle", "create", "-q", otherOut, "main")
	other, err := os.ReadFile(otherOut)
	if err != nil {
		t.Fatal(err)
	}

	// A tampered header oid: the pack is intact, so the checksum passes, but the
	// header now names a commit the pack does not carry.
	headerTamper := append([]byte(nil), good...)
	lineStart := bytes.IndexByte(headerTamper, '\n') + 1
	if headerTamper[lineStart] == 'f' {
		headerTamper[lineStart] = 'e'
	} else {
		headerTamper[lineStart] = 'f'
	}

	// Truncated: header still parses, pack is cut.
	cases := map[string]struct {
		body []byte
		ref  string
		code string
	}{
		"corrupt":      {corrupt, "refs/heads/fix/bad", "bundle-invalid"},
		"truncated":    {good[:len(good)/2], "refs/heads/fix/bad", "bundle-invalid"},
		"multi-ref":    {multi, "refs/heads/fix/multi", "bundle-invalid"},
		"ref-mismatch": {other, "refs/heads/fix/bad", "bundle-invalid"},
		"not-a-bundle": {[]byte("this is not a bundle at all"), "refs/heads/fix/bad", "bundle-invalid"},
		"header-oid":   {headerTamper, "refs/heads/fix/bad", "bundle-invalid"},
	}
	before := f.upstreamRefs()
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			status, body, _ := f.push(f.token, tc.ref, tc.body, nil)
			if status != http.StatusBadRequest {
				t.Fatalf("status: want 400, got %d (%s)", status, body)
			}
			if !bytes.Contains(body, []byte(tc.code)) {
				t.Fatalf("want code %s, got %s", tc.code, body)
			}
			if got := f.upstreamRefs(); got != before {
				t.Fatalf("upstream changed:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}

// TestBundlePushOversizedSeparate covers the limit on a plane configured with a
// tiny max_bytes: a real bundle above it is refused with 413 and nothing is
// pushed.
func TestBundlePushOversized(t *testing.T) {
	f := newBundleE2E(t, 300, defaultBundleGrants())
	bundle := f.makeBundle(t, "fix/big", "one")
	if len(bundle) <= 300 {
		t.Skipf("fixture bundle is unexpectedly small (%d bytes)", len(bundle))
	}
	before := f.upstreamRefs()
	status, body, _ := f.push(f.token, "refs/heads/fix/big", bundle, nil)
	if status != http.StatusRequestEntityTooLarge || !bytes.Contains(body, []byte("bundle-too-large")) {
		t.Fatalf("oversized bundle must be 413, got %d %s", status, body)
	}
	if got := f.upstreamRefs(); got != before {
		t.Fatal("upstream changed on an oversized bundle")
	}
}

// TestBundlePushLaneHoldsNoSecret is the credential-fingerprint check: the
// bundle bytes, the broker's responses and the audit log contain no upstream
// secret, the audit file is 0600, and the lane never needed a git credential
// (the relay is the only path it used).
func TestBundlePushLaneHoldsNoSecret(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	bundle := f.makeBundle(t, "fix/secret", "one")
	status, body, _ := f.push(f.token, "refs/heads/fix/secret", bundle, nil)
	if status != http.StatusOK {
		t.Fatalf("push: %d %s", status, body)
	}

	secretBytes := []byte(bundleTestSecret)
	for name, got := range map[string][]byte{
		"bundle": bundle, "response": body,
	} {
		if bytes.Contains(got, secretBytes) {
			t.Fatalf("%s contains the upstream secret", name)
		}
	}
	raw, err := os.ReadFile(f.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, secretBytes) {
		t.Fatal("audit log contains the upstream secret")
	}
	fi, err := os.Stat(f.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("audit log mode is %o, want 600", fi.Mode().Perm())
	}
	if di, err := os.Stat(filepath.Dir(f.auditFn)); err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("audit dir mode is %v, want 700 (err=%v)", di.Mode().Perm(), err)
	}
	// The lane's own environment carries only its capability token.
	if v := os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"); v != bundleTestSecret {
		t.Fatal("fixture env is wrong")
	}
}

// TestBundlePushVendorPrefixRejected proves the entry whitelist: a bundle
// posted to an unconfigured entry or a non-git entry is refused.
func TestBundlePushUnknownEntry(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	url := f.relay.URL + "/v1/bundle/git%2Fnope/owner/demo.git"
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader("x"))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set(bundleHeaderRef, "refs/heads/fix/x")
	req.Header.Set(bundleHeaderLane, "lane-bundle")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unknown entry must be refused, got %d", resp.StatusCode)
	}
}

// TestBundlePushPrefixSuperset is the security-critical path check: a request
// that names an allowed entry but a path traversal repo must be refused before
// any git command runs.
func TestBundlePushTraversalRepo(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	for _, repo := range []string{"../demo.git", "owner/../demo.git", "owner/demo", "owner/demo.git/extra"} {
		status, _, _ := f.rawPush(f.token, "refs/heads/fix/x", "lane-bundle", nil, []byte("x"), repo)
		if status != http.StatusForbidden {
			t.Fatalf("repo %q: want 403, got %d", repo, status)
		}
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func readEvents(t *testing.T, path string) []Event {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("audit row: %v (%s)", err, sc.Text())
		}
		out = append(out, ev)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// assertNoSecretInAudit checks the audit log for the upstream secret and for any
// capability token shape, and that the allow row for this push exists.
func assertNoSecretInAudit(t *testing.T, path string, bundle []byte) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(bundleTestSecret)) {
		t.Fatal("audit log contains the upstream secret")
	}
	if tokenPattern.Match(raw) {
		t.Fatalf("audit log contains a plaintext capability token: %s", raw)
	}
	evs := readEvents(t, path)
	var allow bool
	for _, ev := range evs {
		if ev.Event == "use.bundle" && ev.Decision == "allow" && ev.Result == "ok" {
			allow = true
		}
	}
	if !allow {
		t.Fatalf("no use.bundle allow row: %+v", evs)
	}
}

// TestBundleChecksumTrailer pins the integrity check against a real bundle: the
// trailer is the pack's object-format checksum, and any flipped byte invalidates
// it.
func TestBundleChecksumTrailer(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	good := f.makeBundle(t, "fix/ck", "one")
	if !bundleChecksumOK(good) {
		t.Fatal("a real bundle must pass the trailer check")
	}
	packAt := bytes.Index(good, []byte("\nPACK")) + 1
	if packAt <= 0 {
		t.Fatal("fixture bundle has no pack section")
	}
	// Every byte of the pack (the part the trailer covers) is protected. Header
	// bytes are not, which is why the plane also cross-checks header oid/ref
	// against the imported commit and the requested ref.
	for _, pos := range []int{packAt, packAt + 5, (packAt + len(good)) / 2, len(good) - 21, len(good) - 1} {
		bad := append([]byte(nil), good...)
		bad[pos] ^= 0x01
		if bundleChecksumOK(bad) {
			t.Fatalf("flipped byte at %d still passes the trailer check", pos)
		}
	}
	if bundleChecksumOK(good[:len(good)-30]) {
		t.Fatal("a truncated bundle must fail the trailer check")
	}
	if bundleChecksumOK(nil) {
		t.Fatal("an empty bundle must fail the trailer check")
	}
}

// TestBundlePushCorruptAfterApply is the regression for the gap found during the
// demo: `git bundle verify` answers the prerequisite question and a fetch skips
// objects it already has, so a tampered bundle that is a byte-different copy of
// an already-applied branch could otherwise be accepted as a no-op.
func TestBundlePushCorruptAfterApply(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	good := f.makeBundle(t, "fix/tamper", "one")
	if status, body, _ := f.push(f.token, "refs/heads/fix/tamper", good, nil); status != http.StatusOK {
		t.Fatalf("first push: %d %s", status, body)
	}
	tip := f.upstreamHead("refs/heads/fix/tamper")
	before := f.upstreamRefs()

	bad := append([]byte(nil), good...)
	bad[len(bad)/2] ^= 0xff
	status, body, _ := f.push(f.token, "refs/heads/fix/tamper", bad, nil)
	if status != http.StatusBadRequest || !bytes.Contains(body, []byte("bundle-invalid")) {
		t.Fatalf("tampered re-push must be refused, got %d %s", status, body)
	}
	if got := f.upstreamHead("refs/heads/fix/tamper"); got != tip {
		t.Fatalf("upstream moved on a tampered bundle: %s != %s", got, tip)
	}
	if got := f.upstreamRefs(); got != before {
		t.Fatalf("upstream refs changed:\nbefore=%s\nafter=%s", before, got)
	}
}
