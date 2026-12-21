package credbroker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Promoter fail-first fixtures. Each fixture uses a real temp bare upstream
// served through git http-backend, a real 0600 unix admin socket, and a temp
// SQLite check ledger in the 7476 schemaV14 shape.

const promoterFixtureRepo = "owner/demo.git"
const promoterFixtureSecret = "ghp_promoterTestSecret0123456789"

type promoterFixture struct {
	t         *testing.T
	tmp       string
	gitBin    string
	env       []string
	root      string
	bare      string
	upstream  *httptest.Server
	api       *httptest.Server
	apiMu     sync.Mutex
	apiCalls  []string
	protected bool

	mainID   string
	betaID   string
	sideID   string
	divID    string
	checkDB  string
	registry string
	auditDB  string
	stateDir string
	sock     string
	client   *http.Client
	baseURL  string

	store *Store
	audit *AuditLog
	srv   *Server
}

func promoterTestGitEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=promoter-test",
		"GIT_AUTHOR_EMAIL=promoter-test@controller.invalid",
		"GIT_COMMITTER_NAME=promoter-test",
		"GIT_COMMITTER_EMAIL=promoter-test@controller.invalid",
	}
}

func (f *promoterFixture) run(dir string, args ...string) (string, error) {
	cmd := exec.Command(f.gitBin, args...)
	cmd.Dir = dir
	cmd.Env = f.env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func (f *promoterFixture) must(dir string, args ...string) string {
	f.t.Helper()
	out, err := f.run(dir, args...)
	if err != nil {
		f.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

func (f *promoterFixture) commit(dir, name, content string) string {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.must(dir, "add", "-A")
	f.must(dir, "commit", "-q", "-m", name)
	return f.must(dir, "rev-parse", "HEAD")
}

func newPromoterFixture(t *testing.T, realPush bool, allowRepos []string) *promoterFixture {
	t.Helper()
	gitBin := requireGit(t)
	f := &promoterFixture{t: t, gitBin: gitBin, protected: true}
	f.tmp = t.TempDir()
	f.checkDB = filepath.Join(f.tmp, "bridge.db")
	f.registry = filepath.Join(f.tmp, "check-registry.jsonl")
	f.stateDir = filepath.Join(f.tmp, "state")
	f.auditDB = filepath.Join(f.stateDir, "promoter-audit.db")
	f.sock = filepath.Join(f.tmp, "admin.sock")
	home := filepath.Join(f.tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = promoterTestGitEnv(home)

	f.root = filepath.Join(f.tmp, "upstream")
	f.bare = filepath.Join(f.root, "owner", "demo.git")
	if err := os.MkdirAll(filepath.Dir(f.bare), 0o755); err != nil {
		t.Fatal(err)
	}
	f.must("", "init", "--bare", "-q", f.bare)
	for _, kv := range [][2]string{
		{"http.receivepack", "true"},
		{"uploadpack.allowFilter", "true"},
		{"uploadpack.allowAnySHA1InWant", "true"},
		{"gc.auto", "0"},
	} {
		f.must(f.bare, "config", kv[0], kv[1])
	}
	seed := filepath.Join(f.tmp, "seed")
	f.must("", "clone", "-q", f.bare, seed)
	f.must(seed, "checkout", "-q", "-b", "main")
	f.mainID = f.commit(seed, "base.txt", "base\n")
	f.must(seed, "push", "-q", "origin", "main")
	f.must(f.bare, "symbolic-ref", "HEAD", "refs/heads/main")

	f.must(seed, "checkout", "-q", "-b", "beta", f.mainID)
	f.commit(seed, "beta1.txt", "beta1\n")
	f.betaID = f.commit(seed, "beta2.txt", "beta2\n")
	f.must(seed, "push", "-q", "origin", "beta")

	f.must(seed, "checkout", "-q", "-b", "side", f.mainID)
	f.sideID = f.commit(seed, "side.txt", "side\n")
	f.must(seed, "push", "-q", "origin", "side")

	f.must(seed, "checkout", "-q", "-b", "diverge", f.mainID)
	f.divID = f.commit(seed, "diverge.txt", "diverge\n")
	f.must(seed, "push", "-q", "origin", "diverge")

	f.upstream = httptest.NewServer(&cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Root: f.root,
		Env: []string{
			"GIT_PROJECT_ROOT=" + f.root,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1",
			"HOME=" + home,
		},
	})
	t.Cleanup(f.upstream.Close)

	f.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.apiMu.Lock()
		f.apiCalls = append(f.apiCalls, r.Method+" "+r.URL.Path)
		protected := f.protected
		f.apiMu.Unlock()
		if r.Header.Get("Authorization") == "" {
			http.Error(w, `{"message":"missing auth"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-OAuth-Scopes", "repo, workflow")
		switch r.URL.Path {
		case "/repos/owner/demo":
			_, _ = w.Write([]byte(`{"full_name":"owner/demo","private":true}`))
		case "/repos/owner/demo/branches/main":
			fmt.Fprintf(w, `{"name":"main","protected":%v}`, protected)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.api.Close)

	t.Setenv("PROMOTER_TEST_SECRET", promoterFixtureSecret)
	entry := Entry{
		Name:     "git/test",
		Upstream: f.upstream.URL,
		Username: "x-access-token",
		TokenEnv: "PROMOTER_TEST_SECRET",
	}
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAuditLog(filepath.Join(f.stateDir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	f.store, f.audit = store, audit
	f.srv = NewServer(store, audit, map[string]Entry{entry.Name: entry})
	cfg := PromoterConfig{
		Entry:             "git/test",
		CheckDB:           f.checkDB,
		CheckRegistryFile: f.registry,
		PassMaxAgeSeconds: 3600,
		RealPush:          realPush,
		RealPushRepos:     allowRepos,
		APIBase:           f.api.URL,
		AuditDB:           f.auditDB,
	}
	if err := f.srv.EnablePromoter(cfg, f.stateDir); err != nil {
		t.Fatalf("EnablePromoter: %v", err)
	}
	t.Cleanup(func() {
		if f.srv.Promoter != nil {
			f.srv.Promoter.Close()
		}
	})

	if err := os.MkdirAll(filepath.Dir(f.sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(f.sock, 0o600)
	adminHTTP := &http.Server{Handler: f.srv.AdminHandler()}
	go func() { _ = adminHTTP.Serve(ln) }()
	t.Cleanup(func() {
		_ = adminHTTP.Shutdown(context.Background())
		_ = ln.Close()
	})
	f.client = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", f.sock)
		},
	}}
	f.baseURL = "http://unix"
	return f
}

func (f *promoterFixture) do(method, path string, body string, headers map[string]string) (int, map[string]any, string) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.baseURL+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return resp.StatusCode, decoded, string(raw)
}

func (f *promoterFixture) promote(target string, realPush bool, extra string) (int, map[string]any, string) {
	f.t.Helper()
	body := fmt.Sprintf(`{"repo":%q,"target_sha":%q,"real_push":%v%s}`, promoterFixtureRepo, target, realPush, extra)
	return f.do(http.MethodPost, "/v1/promoter/promote", body, nil)
}

func (f *promoterFixture) mainRef() string {
	f.t.Helper()
	return strings.TrimSpace(f.must(f.bare, "rev-parse", "refs/heads/main"))
}

func (f *promoterFixture) ref(sha string) string {
	f.t.Helper()
	return strings.TrimSpace(f.must(f.bare, "rev-parse", sha))
}

func (f *promoterFixture) setMain(sha string) {
	f.t.Helper()
	f.must(f.bare, "update-ref", "refs/heads/main", sha)
}

func (f *promoterFixture) insertRun(runID, repo, head, conclusion string, startedMS, finishedMS int64) {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+f.checkDB)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
CREATE TABLE IF NOT EXISTS check_runs (
	run_id TEXT PRIMARY KEY,
	started_at_ms INTEGER NOT NULL,
	finished_at_ms INTEGER NOT NULL,
	repo TEXT NOT NULL,
	head_sha TEXT NOT NULL,
	suite TEXT NOT NULL,
	trigger_source TEXT NOT NULL,
	lane_id TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL,
	conclusion TEXT NOT NULL,
	input_format TEXT NOT NULL DEFAULT '',
	source_ref TEXT NOT NULL DEFAULT '',
	ingested_at_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS check_cases (
	case_id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id TEXT NOT NULL,
	case_name TEXT NOT NULL,
	module TEXT NOT NULL DEFAULT '',
	attempt INTEGER NOT NULL,
	conclusion TEXT NOT NULL,
	duration_ms INTEGER NOT NULL,
	failure_fingerprint TEXT NOT NULL DEFAULT '',
	source_ref TEXT NOT NULL DEFAULT ''
);`)
	if err != nil {
		f.t.Fatal(err)
	}
	_, err = db.Exec(`INSERT OR REPLACE INTO check_runs
		(run_id, started_at_ms, finished_at_ms, repo, head_sha, suite, trigger_source, duration_ms, conclusion, input_format, source_ref, ingested_at_ms)
		VALUES (?, ?, ?, ?, ?, 'go-test', 'lane', ?, 'PASS', 'go-test-json', 'transcript://'+?, ?)`,
		runID, startedMS, finishedMS, repo, head, finishedMS-startedMS, conclusion, runID, finishedMS)
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *promoterFixture) insertPass(head string) string {
	f.t.Helper()
	now := time.Now().UnixMilli()
	runID := "run-" + head[:8]
	f.insertRun(runID, "owner/demo", head, "PASS", now-2000, now-1000)
	return "check_runs:" + runID
}

func TestPromoterRefusesNonFF(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	f.setMain(f.divID)
	f.insertPass(f.betaID)
	code, body, raw := f.promote(f.betaID, false, "")
	if code != http.StatusConflict || body["code"] != "non-fast-forward" {
		t.Fatalf("non-FF promote got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.divID {
		t.Fatalf("main moved on non-FF refusal: %s", got)
	}
}

func TestPromoterRefusesUntestedSHA(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	code, body, raw := f.promote(f.betaID, false, "")
	if code != http.StatusConflict || body["code"] != "untested-sha" {
		t.Fatalf("untested promote got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("main moved on untested refusal: %s", got)
	}
}

func TestPromoterRefusesExpiredPassRow(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	old := time.Now().Add(-3 * time.Hour).UnixMilli()
	f.insertRun("run-expired", "owner/demo", f.betaID, "PASS", old-1000, old)
	code, body, raw := f.promote(f.betaID, false, "")
	if code != http.StatusConflict || body["code"] != "expired-pass" {
		t.Fatalf("expired PASS promote got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("main moved on expired refusal: %s", got)
	}
}

func TestPromoterRefusesNotAncestorOfBeta(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	f.insertPass(f.sideID)
	code, body, raw := f.promote(f.sideID, false, "")
	if code != http.StatusConflict || body["code"] != "not-ancestor-of-beta" {
		t.Fatalf("side SHA promote got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("main moved on beta-ancestry refusal: %s", got)
	}
}

func TestPromoterRefusesLaneCapabilityAndDataPlane(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	f.insertPass(f.betaID)
	// The data plane must never expose the promoter route.
	data := httptest.NewServer(f.srv.DataHandler())
	defer data.Close()
	resp, err := http.Post(data.URL+"/v1/promoter/promote", "application/json",
		strings.NewReader(fmt.Sprintf(`{"repo":%q,"target_sha":%q}`, promoterFixtureRepo, f.betaID)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("data plane promoter route got %d, want 404", resp.StatusCode)
	}
	// Extra lane/capability-shaped fields are refused, not ignored.
	code, body, raw := f.promote(f.betaID, false, `,"lane":"lane-evil","capability":"cbt_eviltoken"`)
	if code != http.StatusBadRequest || body["code"] != "bad-request" {
		t.Fatalf("lane field promote got %d %s", code, raw)
	}
	// A lane capability token presented to the admin route is refused.
	code, body, raw = f.do(http.MethodPost, "/v1/promoter/promote",
		fmt.Sprintf(`{"repo":%q,"target_sha":%q}`, promoterFixtureRepo, f.betaID),
		map[string]string{"Authorization": "Bearer cbt_lanetoken0123456789"})
	if code != http.StatusForbidden || body["code"] != "lane-capability-not-accepted" {
		t.Fatalf("lane token promote got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("main moved on lane/capability refusal: %s", got)
	}
}

func TestPromoterShadowDoesNotPushAndRecordsWouldFastForward(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	ref := f.insertPass(f.betaID)
	code, body, raw := f.promote(f.betaID, false, "")
	if code != http.StatusOK || body["mode"] != "shadow" || body["result"] != "would-fast-forward" {
		t.Fatalf("shadow promote got %d %s", code, raw)
	}
	if body["pushed"] != false || body["would_fast_forward_to"] != f.betaID ||
		body["old_sha"] != f.mainID || body["new_sha"] != f.betaID || body["check_row_ref"] != ref {
		t.Fatalf("shadow response fields wrong: %s", raw)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("shadow promotion really pushed main to %s", got)
	}
	code, auditBody, auditRaw := f.do(http.MethodGet, "/v1/promoter/audit?repo="+promoterFixtureRepo, "", nil)
	if code != http.StatusOK {
		t.Fatalf("audit query got %d %s", code, auditRaw)
	}
	rows, _ := auditBody["rows"].([]any)
	if len(rows) == 0 {
		t.Fatalf("audit query returned no rows: %s", auditRaw)
	}
	row, _ := rows[0].(map[string]any)
	if row["mode"] != "shadow" || row["result"] != "would-fast-forward" ||
		row["old_sha"] != f.mainID || row["new_sha"] != f.betaID || row["check_row_ref"] != ref || row["repo"] != promoterFixtureRepo {
		t.Fatalf("audit row wrong: %v", row)
	}
	auditFile, err := os.ReadFile(filepath.Join(f.stateDir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(auditFile), "would fast-forward to "+f.betaID) {
		t.Fatalf("audit log missing shadow would-fast-forward detail: %s", auditFile)
	}
	for _, text := range []string{raw, auditRaw, string(auditFile)} {
		if strings.Contains(text, promoterFixtureSecret) {
			t.Fatalf("secret leaked into output: %s", text)
		}
	}
}

func TestPromoterRealPushEscapeOffAndAllowlistRefused(t *testing.T) {
	f := newPromoterFixture(t, false, []string{promoterFixtureRepo})
	f.insertPass(f.betaID)
	code, body, raw := f.promote(f.betaID, true, "")
	if code != http.StatusForbidden || body["code"] != "real-push-disabled" {
		t.Fatalf("escape-off real push got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("main moved while escape off: %s", got)
	}

	g := newPromoterFixture(t, true, []string{"owner/other.git"})
	g.insertPass(g.betaID)
	code, body, raw = g.promote(g.betaID, true, "")
	if code != http.StatusForbidden || body["code"] != "repo-not-allowlisted" {
		t.Fatalf("non-allowlisted real push got %d %s", code, raw)
	}
	if got := g.mainRef(); got != g.mainID {
		t.Fatalf("main moved on allowlist refusal: %s", got)
	}
}

func TestPromoterRealPushAllowlistedFastForwardAndIdempotent(t *testing.T) {
	f := newPromoterFixture(t, true, []string{promoterFixtureRepo})
	ref := f.insertPass(f.betaID)
	code, body, raw := f.promote(f.betaID, true, "")
	if code != http.StatusOK || body["mode"] != "real" || body["result"] != "fast-forwarded" || body["pushed"] != true {
		t.Fatalf("real promote got %d %s", code, raw)
	}
	if body["check_row_ref"] != ref {
		t.Fatalf("real promote check ref wrong: %s", raw)
	}
	if got := f.mainRef(); got != f.betaID {
		t.Fatalf("main not fast-forwarded: got %s want %s", got, f.betaID)
	}
	code, body, raw = f.promote(f.betaID, true, "")
	if code != http.StatusOK || body["result"] != "idempotent" || body["pushed"] != false {
		t.Fatalf("idempotent rerun got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.betaID {
		t.Fatalf("idempotent rerun changed main: %s", got)
	}
	_, auditBody, auditRaw := f.do(http.MethodGet, "/v1/promoter/audit?repo="+promoterFixtureRepo, "", nil)
	rows, _ := auditBody["rows"].([]any)
	if len(rows) < 2 {
		t.Fatalf("expected 2 audit rows, got %s", auditRaw)
	}
	realFF, idem := 0, 0
	for _, r := range rows {
		row, _ := r.(map[string]any)
		if row["mode"] == "real" && row["result"] == "fast-forwarded" {
			realFF++
		}
		if row["mode"] == "real" && row["result"] == "idempotent" {
			idem++
		}
	}
	if realFF != 1 || idem != 1 {
		t.Fatalf("audit rows real_ff=%d idempotent=%d raw=%s", realFF, idem, auditRaw)
	}
}

func TestPromoterProbeReadOnlyAndPATShape(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	code, body, raw := f.do(http.MethodGet, "/v1/promoter/probe?repo="+promoterFixtureRepo, "", nil)
	if code != http.StatusOK || body["read_only"] != true {
		t.Fatalf("probe got %d %s", code, raw)
	}
	if body["main_branch_protected"] != "yes" || body["pat_kind"] != "classic" {
		t.Fatalf("probe shape wrong: %s", raw)
	}
	perms, _ := body["pat_permissions"].(map[string]any)
	if perms["contents_write"] != "granted" || perms["pull_requests_write"] != "granted" {
		t.Fatalf("probe PAT permissions wrong: %s", raw)
	}
	guard, _ := body["ff_drill_guard"].(map[string]any)
	if guard["main_rejected"] != true {
		t.Fatalf("probe drill guard wrong: %s", raw)
	}
	f.apiMu.Lock()
	calls := append([]string(nil), f.apiCalls...)
	f.apiMu.Unlock()
	if len(calls) == 0 {
		t.Fatal("probe did not call fake GitHub API")
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Fatalf("probe performed non-read-only API call: %s", c)
		}
	}
	if strings.Contains(raw, promoterFixtureSecret) {
		t.Fatalf("probe leaked secret: %s", raw)
	}
	code, body, raw = f.do(http.MethodGet, "/v1/promoter/probe?repo="+promoterFixtureRepo, "",
		map[string]string{"Authorization": "Bearer cbt_lanetoken0123456789"})
	if code != http.StatusForbidden || body["code"] != "lane-capability-not-accepted" {
		t.Fatalf("probe with lane token got %d %s", code, raw)
	}
}

func TestPromoterDrillRejectsMainAndUpdatesTestBranch(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	code, body, raw := f.do(http.MethodPost, "/v1/promoter/probe/ff",
		fmt.Sprintf(`{"repo":%q,"drill_ref":"refs/heads/main","target_sha":%q}`, promoterFixtureRepo, f.betaID), nil)
	if code != http.StatusForbidden || body["code"] != "drill-ref-denied" {
		t.Fatalf("main drill got %d %s", code, raw)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("drill moved main: %s", got)
	}
	drillRef := "refs/heads/probe/ff-drill-001"
	code, body, raw = f.do(http.MethodPost, "/v1/promoter/probe/ff",
		fmt.Sprintf(`{"repo":%q,"drill_ref":%q,"target_sha":%q}`, promoterFixtureRepo, drillRef, f.betaID), nil)
	if code != http.StatusOK || body["result"] != "drill-updated" {
		t.Fatalf("drill update got %d %s", code, raw)
	}
	if got := strings.TrimSpace(f.must(f.bare, "rev-parse", drillRef)); got != f.betaID {
		t.Fatalf("drill ref got %s want %s", got, f.betaID)
	}
	if got := f.mainRef(); got != f.mainID {
		t.Fatalf("drill changed main: %s", got)
	}
}

func TestPromoterRegistryFallbackWhenCheckTableAbsent(t *testing.T) {
	f := newPromoterFixture(t, false, nil)
	now := time.Now().UnixMilli()
	line := fmt.Sprintf(`{"run_id":"reg-1","repo":"owner/demo","head_sha":%q,"suite":"go-test","started_at_ms":%d,"finished_at_ms":%d,"conclusion":"PASS","source_ref":"registry://reg-1"}`,
		f.betaID, now-2000, now-1000)
	if err := os.WriteFile(f.registry, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body, raw := f.promote(f.betaID, false, "")
	if code != http.StatusOK || body["mode"] != "shadow" || body["check_row_ref"] != "registry:reg-1" {
		t.Fatalf("registry fallback promote got %d %s", code, raw)
	}
}
