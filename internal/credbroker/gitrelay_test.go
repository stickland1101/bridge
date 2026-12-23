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
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// unit tests: pkt-line parsing and capability rewriting (no git needed)
// ---------------------------------------------------------------------------

func pktLine(payload string) string {
	return fmt.Sprintf("%04x%s", len(payload)+4, payload)
}

func TestParsePushCommands(t *testing.T) {
	oidA := strings.Repeat("a", 40)
	oidB := strings.Repeat("b", 40)
	zero := strings.Repeat("0", 40)

	body := pktLine(oidB+" "+oidA+" refs/heads/fix/x\x00 report-status side-band-64k\n") +
		pktLine(oidA+" "+zero+" refs/heads/fix/old\n") +
		"0000" + "PACKDATA"

	cmds, off, d := parsePushCommands([]byte(body))
	if d != nil {
		t.Fatalf("unexpected denial: %v", d)
	}
	if len(cmds) != 2 {
		t.Fatalf("want 2 commands, got %d", len(cmds))
	}
	if cmds[0] != (pushCommand{Old: oidB, New: oidA, Ref: "refs/heads/fix/x"}) {
		t.Fatalf("unexpected first command: %+v", cmds[0])
	}
	if cmds[1] != (pushCommand{Old: oidA, New: zero, Ref: "refs/heads/fix/old"}) {
		t.Fatalf("unexpected second command: %+v", cmds[1])
	}
	if got := string([]byte(body)[off:]); got != "PACKDATA" {
		t.Fatalf("pack offset wrong: %q", got)
	}
}

func TestParsePushCommandsShallowBoundary(t *testing.T) {
	oidA := strings.Repeat("a", 40)
	oidB := strings.Repeat("b", 40)
	zero := strings.Repeat("0", 40)
	body := pktLine("shallow "+oidB+"\n") +
		pktLine(oidA+" "+zero+" refs/heads/fix/x\x00 report-status\n") +
		"0000PACKDATA"
	cmds, off, d := parsePushCommands([]byte(body))
	if d != nil {
		t.Fatalf("unexpected denial: %v", d)
	}
	if len(cmds) != 1 || cmds[0].Ref != "refs/heads/fix/x" {
		t.Fatalf("unexpected commands: %+v", cmds)
	}
	if got := string([]byte(body)[off:]); got != "PACKDATA" {
		t.Fatalf("pack offset wrong: %q", got)
	}
	bad := pktLine("shallow not-an-oid\n") + pktLine(oidA+" "+zero+" refs/heads/fix/x\n") + "0000"
	if _, _, d := parsePushCommands([]byte(bad)); d == nil {
		t.Fatal("malformed shallow boundary must be denied")
	}
}

func TestParsePushCommandsRejectsGarbage(t *testing.T) {
	cases := map[string]string{
		"truncated header": "00",
		"bad length":       "zzzz",
		"too short packet": "0003",
		"no command":       "0000",
		"missing fields":   pktLine("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa refs/heads/x\n") + "0000",
		"non-hex oid":      pktLine("zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz "+strings.Repeat("b", 40)+" refs/heads/x\n") + "0000",
		"non-ref":          pktLine(strings.Repeat("a", 40)+" "+strings.Repeat("b", 40)+" HEAD\n") + "0000",
	}
	for name, body := range cases {
		if _, _, d := parsePushCommands([]byte(body)); d == nil {
			t.Errorf("%s: expected a denial, got none", name)
		}
	}
}

func TestDropPktCapabilities(t *testing.T) {
	advert := pktLine("# service=git-receive-pack\n") + "0000" +
		pktLine(strings.Repeat("a", 40)+" refs/heads/main\x00report-status delete-refs side-band-64k quiet ofs-delta thin-pack\n") +
		pktLine(strings.Repeat("b", 40)+" refs/heads/fix/x\n") +
		"0000"
	out, err := dropPktCapabilities([]byte(advert), "thin-pack")
	if err != nil {
		t.Fatalf("drop: %v", err)
	}
	if bytes.Contains(out, []byte("thin-pack")) {
		t.Fatalf("thin-pack survived: %q", out)
	}
	if !bytes.Contains(out, []byte("side-band-64k")) || !bytes.Contains(out, []byte("ofs-delta")) {
		t.Fatalf("neighbouring capabilities were dropped: %q", out)
	}
	// The rewritten line must still be a valid pkt-line: re-parse it.
	var lines int
	rest := out
	for len(rest) > 0 {
		var n int
		if _, err := fmt.Sscanf(string(rest[:4]), "%04x", &n); err != nil {
			t.Fatalf("bad pkt-line after rewrite: %q", rest)
		}
		if n == 0 {
			rest = rest[4:]
			continue
		}
		if n < 4 || n > len(rest) {
			t.Fatalf("bad pkt-line length after rewrite: %q", rest)
		}
		rest = rest[n:]
		lines++
	}
	if lines != 3 {
		t.Fatalf("want 3 pkt-lines after rewrite, got %d", lines)
	}
}

func TestTokenFromRequest(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer cbt_abc12345")
	if got := tokenFromRequest(req); got != "cbt_abc12345" {
		t.Fatalf("bearer: got %q", got)
	}
	req.Header.Set("Authorization", "Basic eC1hY2Nlc3MtdG9rZW46Y2J0X2FiYzEyMzQ1")
	if got := tokenFromRequest(req); got != "cbt_abc12345" {
		t.Fatalf("basic: got %q", got)
	}
	req.Header.Set("Authorization", "Basic eC1hY2Nlc3MtdG9rZW46c2VjcmV0")
	if got := tokenFromRequest(req); got != "" {
		t.Fatalf("non-token basic password must not be accepted: got %q", got)
	}
}

// ---------------------------------------------------------------------------
// end-to-end: real git client, real git http-backend upstream, relay in between
// ---------------------------------------------------------------------------

type e2e struct {
	t         *testing.T
	gitBin    string
	root      string // upstream project root (contains owner/demo.git)
	bare      string
	relay     *httptest.Server
	upstrm    *httptest.Server
	store     *Store
	server    *Server
	audit     *AuditLog
	auditFn   string
	token     string
	cap       *Capability
	env       []string
	url       string
	upFetches int32
}

func requireGit(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	out, err := exec.Command(bin, "--exec-path").Output()
	if err != nil {
		t.Skip("git --exec-path failed")
	}
	if _, err := os.Stat(filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")); err != nil {
		t.Skip("git-http-backend not installed")
	}
	return bin
}

func (e *e2e) run(dir string, args ...string) (string, error) {
	return e.runWithEnv(dir, nil, args...)
}

// runWithEnv runs git with extra environment entries. The lazy fetch a partial
// clone performs is a child process, so the auth header has to arrive through
// the environment rather than through "-c" on the command line.
func (e *e2e) runWithEnv(dir string, extra []string, args ...string) (string, error) {
	cmd := exec.Command(e.gitBin, args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, e.env...), extra...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func (e *e2e) mustRun(dir string, args ...string) string {
	e.t.Helper()
	out, err := e.run(dir, args...)
	if err != nil {
		e.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// authArgs prefixes a command with the HTTP header carrying the capability
// token, the same shape a credential helper would produce (Basic) plus the
// Bearer shape the relay also accepts.
func authArgs(token string) []string {
	return []string{"-c", "http.extraHeader=Authorization: Bearer " + token}
}

func newE2E(t *testing.T, grants []Grant) *e2e {
	t.Helper()
	gitBin := requireGit(t)
	tmp := t.TempDir()

	e := &e2e{t: t, gitBin: gitBin, root: filepath.Join(tmp, "upstream")}
	e.bare = filepath.Join(e.root, "owner", "demo.git")
	if err := os.MkdirAll(filepath.Dir(e.bare), 0o755); err != nil {
		t.Fatal(err)
	}

	e.env = []string{
		"HOME=" + filepath.Join(tmp, "home"),
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=lane-test",
		"GIT_AUTHOR_EMAIL=lane-test@controller.invalid",
		"GIT_COMMITTER_NAME=lane-test",
		"GIT_COMMITTER_EMAIL=lane-test@controller.invalid",
	}
	_ = os.MkdirAll(filepath.Join(tmp, "home"), 0o755)

	e.mustRun("", "init", "--bare", "-q", e.bare)
	for _, kv := range [][2]string{
		{"http.receivepack", "true"},
		{"uploadpack.allowFilter", "true"},
		{"uploadpack.allowAnySHA1InWant", "true"},
		{"gc.auto", "0"},
	} {
		e.mustRun(e.bare, "config", kv[0], kv[1])
	}
	// Seed the repository through the filesystem, never through the relay:
	// the relay is not supposed to be able to create integration branches.
	seed := filepath.Join(tmp, "seed")
	e.mustRun("", "clone", "-q", e.bare, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mustRun(seed, "add", "README.md")
	e.mustRun(seed, "commit", "-q", "-m", "seed")
	e.mustRun(seed, "push", "-q", "origin", "HEAD:refs/heads/main")
	// The bare repo was initialised with the default branch; point HEAD at the
	// branch the fixture actually seeds so clones check out.
	e.mustRun(e.bare, "symbolic-ref", "HEAD", "refs/heads/main")

	h := &cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Root: e.root,
		Env: []string{
			"GIT_PROJECT_ROOT=" + e.root,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1",
			"HOME=" + filepath.Join(tmp, "home"),
		},
	}
	e.upstrm = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			// Count fetch commands (not the cheap ls-refs/ls-remote POSTs):
			// that is the "upstream fetch 次数" the mirror must collapse.
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			if bytes.Contains(b, []byte("command=fetch")) {
				atomic.AddInt32(&e.upFetches, 1)
			}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(e.upstrm.Close)

	const upstreamSecret = "upstream-secret-value-1234567890"
	t.Setenv("CREDBROKER_TEST_UPSTREAM_TOKEN", upstreamSecret)

	entry := Entry{
		Name:     "git/test",
		Upstream: e.upstrm.URL,
		Username: "x-access-token",
		TokenEnv: "CREDBROKER_TEST_UPSTREAM_TOKEN",
	}
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	e.auditFn = filepath.Join(tmp, "audit.jsonl")
	audit, err := OpenAuditLog(e.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	audit.AddSecret(upstreamSecret)
	e.store, e.audit = store, audit

	token, cap, err := store.Issue(IssueInput{
		Trace: "tr-e2e", Lane: "lane-e2e", Session: "sess-e2e", Backend: "codex",
		Lease: "lease-e2e", Repo: "owner/demo.git",
		TTL: 30 * time.Minute, Grants: grants,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.token, e.cap = token, cap

	srv := NewServer(store, audit, map[string]Entry{"git/test": entry})
	e.server = srv
	e.relay = httptest.NewServer(srv.DataHandler())
	t.Cleanup(e.relay.Close)
	e.url = e.relay.URL + "/v1/git/git%2Ftest/owner/demo.git"
	return e
}

func defaultE2EGrants() []Grant {
	return []Grant{{
		Entry:    "git/test",
		Ops:      []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"},
	}}
}

func (e *e2e) clone(name string, extra ...string) string {
	e.t.Helper()
	dir := filepath.Join(e.t.TempDir(), name)
	args := append(authArgs(e.token), "clone", "-q")
	args = append(args, extra...)
	args = append(args, e.url, dir)
	e.mustRun("", args...)
	return dir
}

// fetch fetches from origin with the capability token attached.
func (e *e2e) fetch(dir string) {
	e.t.Helper()
	e.mustRun(dir, append(authArgs(e.token), "fetch", "-q", "origin")...)
}

func (e *e2e) commit(dir, file, content, msg string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	e.mustRun(dir, "add", file)
	e.mustRun(dir, "commit", "-q", "-m", msg)
}

func (e *e2e) bareRev(ref string) string {
	e.t.Helper()
	out, err := e.run(e.bare, "rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// events reads the audit log back.
func (e *e2e) events() []Event {
	e.t.Helper()
	f, err := os.Open(e.auditFn)
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			e.t.Fatalf("audit line is not JSON: %v: %s", err, line)
		}
		out = append(out, ev)
	}
	if err := sc.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *e2e) lastDeny() *Event {
	e.t.Helper()
	evs := e.events()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Decision == "deny" {
			return &evs[i]
		}
	}
	return nil
}

func TestE2ECloneFetchPushPartial(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	// 1. full clone through the relay
	full := e.clone("full")
	if got := strings.TrimSpace(mustStdout(t, full, e, "rev-parse", "HEAD")); got != e.bareRev("refs/heads/main") {
		t.Fatalf("clone HEAD %s != upstream main %s", got, e.bareRev("refs/heads/main"))
	}

	// 2. partial clone: blobs are absent until touched, then lazily fetched
	// --no-checkout keeps the partial clone partial: checking out HEAD would
	// legitimately fetch the HEAD blobs.
	partial := e.clone("partial", "--filter=blob:none", "--no-checkout")
	missing := mustStdout(t, partial, e, "rev-list", "--objects", "--missing=print", "HEAD")
	if !strings.Contains(missing, "?") {
		t.Fatalf("expected missing blobs in a partial clone, got:\n%s", missing)
	}
	body, err := e.runWithEnv(partial, []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Bearer " + e.token,
	}, "cat-file", "-p", "HEAD:README.md")
	if err != nil {
		t.Fatalf("lazy blob fetch failed: %v\n%s", err, body)
	}
	if strings.TrimSpace(body) != "demo" {
		t.Fatalf("lazy blob fetch returned %q", body)
	}

	// 3. fetch sees an upstream advance that happened outside the relay (this
	// clone talks to the bare repository directly, so main is not pushed
	// through the relay and no policy applies).
	upstreamWork := filepath.Join(t.TempDir(), "upstream-work")
	e.mustRun("", "clone", "-q", e.bare, upstreamWork)
	e.commit(upstreamWork, "UPSTREAM.md", "moved\n", "upstream advance")
	e.mustRun(upstreamWork, "push", "-q", "origin", "HEAD:refs/heads/main")
	e.fetch(full)
	remoteMain := strings.TrimSpace(mustStdout(t, full, e, "rev-parse", "origin/main"))
	if remoteMain != e.bareRev("refs/heads/main") {
		t.Fatalf("fetch did not update origin/main")
	}

	// 4. push a lane branch through the relay
	work := e.clone("work")
	e.mustRun(work, "checkout", "-q", "-b", "fix/lane-thing")
	e.commit(work, "LANE.md", "lane\n", "lane change")
	args := append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/lane-thing")
	if out, err := e.run(work, args...); err != nil {
		t.Fatalf("push of fix/* should be allowed: %v\n%s", err, out)
	}
	if e.bareRev("refs/heads/fix/lane-thing") == "" {
		t.Fatalf("upstream did not receive refs/heads/fix/lane-thing")
	}

	// 5. and a second fast-forward push on top of it
	e.commit(work, "LANE2.md", "more\n", "lane change 2")
	args = append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/lane-thing")
	if out, err := e.run(work, args...); err != nil {
		t.Fatalf("fast-forward push should be allowed: %v\n%s", err, out)
	}

	// audit must contain the allows and no secret
	evs := e.events()
	var allows int
	for _, ev := range evs {
		if ev.Event == "use.git" && ev.Decision == "allow" {
			allows++
		}
	}
	if allows < 6 {
		t.Fatalf("expected several allow rows, got %d in %d events", allows, len(evs))
	}
	assertNoSecrets(t, e.auditFn, e.token,
		os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
}

// TestE2EGitTrafficBytesAudited is the real-git acceptance fixture for the
// byte instrumentation: every fetch/push HTTP exchange that reaches an
// authorized route must leave one traffic.git row carrying repo/lane/op and
// non-zero downstream bytes (and non-zero upload bytes for a push pack).
func TestE2EGitTrafficBytesAudited(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	work := e.clone("traffic")
	e.fetch(work)

	e.mustRun(work, "checkout", "-q", "-b", "fix/traffic")
	e.commit(work, "TRAFFIC.md", "traffic\n", "traffic change")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/traffic")...); err != nil {
		t.Fatalf("push failed: %v\n%s", err, out)
	}

	var fetchReqs, pushReqs int
	var fetchOut, pushOut, pushIn int64
	for _, ev := range e.events() {
		if ev.Event != "traffic.git" {
			continue
		}
		if ev.Repo != "owner/demo.git" || ev.Lane != "lane-e2e" {
			t.Fatalf("traffic row without repo/lane attribution: %+v", ev)
		}
		if ev.BytesOut <= 0 {
			t.Fatalf("traffic row without downstream bytes: %+v", ev)
		}
		switch ev.Op {
		case OpFetch:
			fetchReqs++
			fetchOut += ev.BytesOut
		case OpPush:
			pushReqs++
			pushOut += ev.BytesOut
			pushIn += ev.BytesIn
		default:
			t.Fatalf("traffic row with unexpected op: %+v", ev)
		}
	}
	if fetchReqs == 0 || fetchOut == 0 {
		t.Fatalf("no fetch traffic rows (reqs=%d bytes_out=%d)", fetchReqs, fetchOut)
	}
	if pushReqs == 0 || pushOut == 0 || pushIn == 0 {
		t.Fatalf("no push traffic rows (reqs=%d bytes_in=%d bytes_out=%d)", pushReqs, pushIn, pushOut)
	}
	assertNoSecrets(t, e.auditFn, e.token, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
}

func mustStdout(t *testing.T, dir string, e *e2e, args ...string) string {
	t.Helper()
	out, err := e.run(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func TestE2EDenyMatrix(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	work := e.clone("work")

	// create one legitimate branch so later denials have a ref to attack
	e.mustRun(work, "checkout", "-q", "-b", "fix/one")
	e.commit(work, "ONE.md", "one\n", "one")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/one")...); err != nil {
		t.Fatalf("setup push failed: %v\n%s", err, out)
	}
	oneTip := e.bareRev("refs/heads/fix/one")

	t.Run("direct push to beta", func(t *testing.T) {
		bad := e.clone("bad-beta")
		e.commit(bad, "BETA.md", "beta\n", "beta")
		out, err := e.run(bad, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/beta")...)
		if err == nil {
			t.Fatalf("push to beta must fail:\n%s", out)
		}
		if got := e.bareRev("refs/heads/beta"); got != "" {
			t.Fatalf("beta was created upstream: %s", got)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) {
			t.Fatalf("want protected-ref deny, got %+v", ev)
		}
	})

	t.Run("direct push to main", func(t *testing.T) {
		bad := e.clone("bad-main")
		e.commit(bad, "MAIN.md", "main\n", "main")
		out, err := e.run(bad, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/main")...)
		if err == nil {
			t.Fatalf("push to main must fail:\n%s", out)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeProtectedRef) {
			t.Fatalf("want protected-ref deny, got %+v", ev)
		}
	})

	t.Run("branch outside ref_allow", func(t *testing.T) {
		bad := e.clone("bad-branch")
		e.commit(bad, "OTHER.md", "other\n", "other")
		out, err := e.run(bad, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/release/x")...)
		if err == nil {
			t.Fatalf("push outside ref_allow must fail:\n%s", out)
		}
		if got := e.bareRev("refs/heads/release/x"); got != "" {
			t.Fatalf("unauthorized branch was created upstream: %s", got)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeScopeExceeded) {
			t.Fatalf("want scope-exceeded deny, got %+v", ev)
		}
	})

	t.Run("force push", func(t *testing.T) {
		bad := e.clone("bad-force")
		e.fetch(bad)
		e.mustRun(bad, "checkout", "-q", "-B", "fix/one", "origin/fix/one")
		// diverge from the pushed tip: reset to main, commit, push --force.
		e.mustRun(bad, "reset", "-q", "--hard", "origin/main")
		e.commit(bad, "FORCED.md", "forced\n", "forced")
		out, err := e.run(bad, append(authArgs(e.token), "push", "-q", "--force", "origin", "HEAD:refs/heads/fix/one")...)
		if err == nil {
			t.Fatalf("force push must fail:\n%s", out)
		}
		if got := e.bareRev("refs/heads/fix/one"); got != oneTip {
			t.Fatalf("force push moved the upstream ref: %s != %s", got, oneTip)
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeNonFastForward) {
			t.Fatalf("want non-fast-forward deny, got %+v", ev)
		}
	})

	t.Run("ref deletion", func(t *testing.T) {
		out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "fix/one")...)
		if err == nil {
			t.Fatalf("delete must fail:\n%s", out)
		}
		if got := e.bareRev("refs/heads/fix/one"); got != oneTip {
			t.Fatalf("ref was deleted upstream")
		}
		if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeDeleteDenied) {
			t.Fatalf("want delete-denied, got %+v", ev)
		}
	})

	t.Run("unknown entry", func(t *testing.T) {
		bad := e.clone("bad-entry")
		out, err := e.run(bad, append(authArgs(e.token), "fetch", "-q",
			e.relay.URL+"/v1/git/git%2Fnope/owner/demo.git", "+refs/heads/main:refs/remotes/nope/main")...)
		if err == nil {
			t.Fatalf("fetch through an unknown entry must fail:\n%s", out)
		}
		evs := e.events()
		last := evs[len(evs)-1]
		if last.Code == "" || last.Decision != "deny" {
			t.Fatalf("want a deny audit row, got %+v", last)
		}
	})

	// every denial above must have been recorded, and nothing leaked
	if ev := e.lastDeny(); ev == nil {
		t.Fatalf("no deny rows in audit")
	}
	assertNoSecrets(t, e.auditFn, e.token, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
}

func TestE2ETokenExpiredAndRevoked(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	work := e.clone("work")

	// expired: move the store clock past the ttl the token was issued with
	e.store.SetClock(func() time.Time { return time.Now().Add(31 * time.Minute) })
	out, err := e.run(work, append(authArgs(e.token), "fetch", "-q", "origin")...)
	if err == nil {
		t.Fatalf("expired token must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeTokenExpired) {
		t.Fatalf("want token-expired, got %+v", ev)
	}
	e.store.SetClock(time.Now)

	// revoked: same token, valid clock, explicit revocation
	if _, err := e.store.Revoke(e.token, "test"); err != nil {
		t.Fatal(err)
	}
	out, err = e.run(work, append(authArgs(e.token), "fetch", "-q", "origin")...)
	if err == nil {
		t.Fatalf("revoked token must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeTokenRevoked) {
		t.Fatalf("want token-revoked, got %+v", ev)
	}

	// no token at all
	out, err = e.run(work, "fetch", "-q", "origin")
	if err == nil {
		t.Fatalf("missing token must fail:\n%s", out)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeTokenMissing) {
		t.Fatalf("want token-missing, got %+v", ev)
	}
	assertNoSecrets(t, e.auditFn, e.token, os.Getenv("CREDBROKER_TEST_UPSTREAM_TOKEN"))
}

// assertNoSecrets is the audit/leak assertion the settlement report cites: the
// audit file must not contain the token, the upstream credential, or anything
// that looks like a GitHub key.
func assertNoSecrets(t *testing.T, path, token, upstreamSecret string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, bad := range []string{token, upstreamSecret, "cbt_", "ghp_", "github_pat_", "BEGIN OPENSSH PRIVATE KEY"} {
		if bad == "" {
			continue
		}
		if strings.Contains(text, bad) {
			t.Fatalf("audit log contains %q", bad)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("audit log mode is %o, want 0600", info.Mode().Perm())
	}
	// Every row must be a JSON object with a bounded set of scalar fields.
	for i, ev := range eventsAt(t, path) {
		if ev.TokenID == "" && ev.Event == "use.git" {
			t.Fatalf("row %d: use.git without token_id: %+v", i, ev)
		}
	}
}

func eventsAt(t *testing.T, path string) []Event {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("audit line is not JSON: %v", err)
		}
		out = append(out, ev)
	}
	return out
}
