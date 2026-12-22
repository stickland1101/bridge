package credbroker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/trunk"

	_ "modernc.org/sqlite"
)

type landTestEnv struct {
	*e2e
	admin    *httptest.Server
	adminURL string
	trains   map[string]TrainRecord
}

func newLandTest(t *testing.T) *landTestEnv {
	t.Helper()
	e := newE2E(t, defaultE2EGrants())
	x := &landTestEnv{e2e: e, trains: map[string]TrainRecord{}}
	e.server.Land.whitelist = map[string]string{"owner/demo": "git/test"}
	e.server.Land.lookup = func(_ context.Context, trainID string) (TrainRecord, error) {
		rec, ok := x.trains[trainID]
		if !ok {
			return TrainRecord{}, ErrTrainNotFound
		}
		return rec, nil
	}
	admin := httptest.NewServer(e.server.AdminHandler())
	t.Cleanup(admin.Close)
	x.admin, x.adminURL = admin, admin.URL
	return x
}

func (x *landTestEnv) postLandRaw(path, body string) (int, map[string]any) {
	x.t.Helper()
	resp, err := http.Post(x.adminURL+path, "application/json", bytes.NewBufferString(body))
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		x.t.Fatalf("response not JSON: %v: %s", err, raw)
	}
	return resp.StatusCode, out
}

func (x *landTestEnv) postLand(trainID string) (int, map[string]any) {
	x.t.Helper()
	body, _ := json.Marshal(map[string]string{"train_id": trainID})
	return x.postLandRaw(landPath, string(body))
}

func (x *landTestEnv) lastLandEvent(decision string) *Event {
	x.t.Helper()
	evs := x.events()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Event == "use.land" && evs[i].Decision == decision {
			return &evs[i]
		}
	}
	return nil
}

// createCandidate builds a real squashed candidate commit on top of live main
// and pushes that commit to an auxiliary ref so the broker can fetch its
// objects without ever touching main first.
func (x *landTestEnv) createCandidate(branch string) (parent, branchHead, candidateHead, treeHash string) {
	x.t.Helper()
	work := filepath.Join(x.t.TempDir(), "work-candidate")
	x.mustRun("", "clone", "-q", x.bare, work)
	x.mustRun(work, "checkout", "-q", "main")
	parent = strings.TrimSpace(x.mustRun(work, "rev-parse", "HEAD"))
	x.mustRun(work, "checkout", "-q", "-b", branch)
	file := "file-" + strings.ReplaceAll(branch, "/", "-") + ".txt"
	x.commit(work, file, "content-"+branch+"\n", "commit "+branch)
	branchHead = strings.TrimSpace(x.mustRun(work, "rev-parse", "HEAD"))
	x.mustRun(work, "push", "-q", "origin", "HEAD:refs/heads/"+branch)

	x.mustRun(work, "checkout", "-q", "main")
	x.mustRun(work, "checkout", branch, "--", file)
	x.mustRun(work, "commit", "-q", "-m", "trunk candidate "+branch)
	candidateHead = strings.TrimSpace(x.mustRun(work, "rev-parse", "HEAD"))
	treeHash = strings.TrimSpace(x.mustRun(work, "rev-parse", "HEAD^{tree}"))
	aux := "refs/heads/trunk-candidate-" + strings.ReplaceAll(branch, "/", "-")
	x.mustRun(work, "push", "-q", "origin", "HEAD:"+aux)
	return parent, branchHead, candidateHead, treeHash
}

func (x *landTestEnv) addGreenTrain(trainID, branch string) (parent, branchHead, candidateHead, treeHash string) {
	x.t.Helper()
	parent, branchHead, candidateHead, treeHash = x.createCandidate(branch)
	x.trains[trainID] = TrainRecord{
		TrainID: trainID, ChangeID: "chg-" + trainID, Repo: "owner/demo",
		Branch: branch, HeadSHA: branchHead, State: "GREEN",
		CandidateParentSHA: parent, CandidateHeadSHA: candidateHead,
		TreeHash: treeHash, TestedTreeHash: treeHash, GateVerdict: "GREEN",
	}
	return
}

func TestLandAdminOnlyLaneHasNoMainWrite(t *testing.T) {
	x := newLandTest(t)
	t.Setenv(trunk.EnvTrunkLandEnabled, "1")
	t.Setenv(trunk.EnvTrunkLandReal, "1")
	parent, _, candidateHead, _ := x.addGreenTrain("train-plane", "feat/trunk-plane")

	body := `{"train_id":"train-plane"}`
	// Lane/data-plane caller gets not-found and cannot write main.
	req, err := http.NewRequest(http.MethodPost, x.relay.URL+landPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("land unexpectedly reachable on data plane: status=%d", resp.StatusCode)
	}
	if got := x.bareRev("refs/heads/main"); got != parent {
		t.Fatalf("lane call changed main: got %s want %s", got, parent)
	}

	// A lane token cannot push main through the git relay either.
	work := filepath.Join(t.TempDir(), "lane-push-main")
	x.mustRun("", "clone", "-q", x.bare, work)
	x.mustRun(work, "checkout", "-q", "main")
	x.commit(work, "lane-main.txt", "bad\n", "lane tries main")
	args := append(authArgs(x.token), "push", "-q", x.url, "HEAD:refs/heads/main")
	if out, err := x.run(work, args...); err == nil {
		t.Fatalf("lane push to main unexpectedly succeeded: %s", out)
	}
	if got := x.bareRev("refs/heads/main"); got != parent {
		t.Fatalf("lane push modified main: got %s want %s", got, parent)
	}

	// Even on the admin listener/loopback, a lane capability token is not an
	// admin credential: reject it with 403 and leave main untouched.
	req, err = http.NewRequest(http.MethodPost, x.adminURL+landPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rawResp, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(rawResp), string(CodeScopeExceeded)) {
		t.Fatalf("lane token on admin land: status=%d body=%s", resp.StatusCode, rawResp)
	}
	if got := x.bareRev("refs/heads/main"); got != parent {
		t.Fatalf("lane token admin call changed main: got %s want %s", got, parent)
	}

	// Non-loopback admin handler caller is untrusted even if the route exists.
	req = httptest.NewRequest(http.MethodPost, landPath, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.9:12345"
	rec := httptest.NewRecorder()
	x.server.AdminHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(CodeScopeExceeded)) {
		t.Fatalf("untrusted caller: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := x.bareRev("refs/heads/main"); got != parent {
		t.Fatalf("untrusted admin caller modified main: got %s want %s", got, parent)
	}
	_ = candidateHead
}

func TestLandDefaultOffShadowWouldLandAndRealFastForward(t *testing.T) {
	x := newLandTest(t)
	parent, _, candidateHead, _ := x.addGreenTrain("train-shadow", "feat/trunk-shadow")

	// Default switch off: denied closed before any shadow/real decision.
	t.Setenv(trunk.EnvTrunkLandEnabled, "")
	t.Setenv(trunk.EnvTrunkLandReal, "")
	status, out := x.postLand("train-shadow")
	if status != http.StatusForbidden || out["code"] != "land-disabled" {
		t.Fatalf("default-off: status=%d body=%v", status, out)
	}
	if got := x.bareRev("refs/heads/main"); got != parent {
		t.Fatalf("default-off changed main: got %s want %s", got, parent)
	}

	// Enabled without REAL: shadow would-land and zero pushes.
	t.Setenv(trunk.EnvTrunkLandEnabled, "1")
	t.Setenv(trunk.EnvTrunkLandReal, "")
	status, out = x.postLand("train-shadow")
	if status != http.StatusOK || out["ok"] != true || out["action"] != "would-land" ||
		out["mode"] != "shadow" || out["pushed"] != false {
		t.Fatalf("shadow: status=%d body=%v", status, out)
	}
	if got := x.bareRev("refs/heads/main"); got != parent {
		t.Fatalf("shadow changed main: got %s want %s", got, parent)
	}
	if got := x.bareRev("refs/heads/feat/trunk-shadow"); got == "" {
		t.Fatal("shadow mode deleted the source branch")
	}
	ev := x.lastLandEvent("would-land")
	if ev == nil || ev.Actor != "admin" || ev.Op != OpLand || ev.Scope != "train-shadow" ||
		!strings.Contains(ev.Detail, "action=would-land") || !strings.Contains(ev.Detail, "pushed=false") {
		t.Fatalf("shadow audit row missing or wrong: %+v", ev)
	}

	// Both switches: real fast-forward push of candidate head to main.
	t.Setenv(trunk.EnvTrunkLandReal, "1")
	status, out = x.postLand("train-shadow")
	if status != http.StatusOK || out["ok"] != true || out["action"] != "pushed" ||
		out["mode"] != "real" || out["pushed"] != true {
		t.Fatalf("real land: status=%d body=%v", status, out)
	}
	if out["candidate_head"] != candidateHead || out["main"] != parent {
		t.Fatalf("real land coordinates wrong: %v", out)
	}
	if got := x.bareRev("refs/heads/main"); got != candidateHead {
		t.Fatalf("main not fast-forwarded: got %s want %s", got, candidateHead)
	}
	if got := x.bareRev("refs/heads/feat/trunk-shadow"); got != "" {
		t.Fatalf("landed source branch was not deleted: %s", got)
	}
	if out["branch_deleted"] != true {
		t.Fatalf("real land response missing branch_deleted=true: %v", out)
	}
	if ev := x.lastLandEvent("allow"); ev == nil || !strings.Contains(ev.Detail, "action=pushed") || !strings.Contains(ev.Detail, "pushed=true") || !strings.Contains(ev.Detail, "branch_deleted=true") {
		t.Fatalf("real land audit row missing or wrong: %+v", ev)
	}
}

func TestLandDoesNotDeleteConcurrentlyAdvancedOrProtectedBranch(t *testing.T) {
	t.Run("advanced-source-branch", func(t *testing.T) {
		x := newLandTest(t)
		t.Setenv(trunk.EnvTrunkLandEnabled, "1")
		t.Setenv(trunk.EnvTrunkLandReal, "1")
		parent, _, candidateHead, _ := x.addGreenTrain("train-advance", "feat/trunk-advance")
		work := filepath.Join(t.TempDir(), "advance")
		x.mustRun("", "clone", "-q", x.bare, work)
		x.mustRun(work, "checkout", "-q", "feat/trunk-advance")
		x.commit(work, "after-candidate.txt", "newer work\n", "advance source branch")
		advanced := strings.TrimSpace(x.mustRun(work, "rev-parse", "HEAD"))
		x.mustRun(work, "push", "-q", "origin", "HEAD:refs/heads/feat/trunk-advance")
		status, out := x.postLand("train-advance")
		if status != http.StatusOK || out["pushed"] != true {
			t.Fatalf("land with advanced branch: status=%d body=%v", status, out)
		}
		if got := x.bareRev("refs/heads/main"); got != candidateHead {
			t.Fatalf("main not landed: got %s want %s", got, candidateHead)
		}
		if got := x.bareRev("refs/heads/main"); got == parent {
			t.Fatal("main did not advance")
		}
		if out["branch_deleted"] != false || out["delete_detail"] != "branch-head-mismatch" {
			t.Fatalf("advanced branch delete result: %v", out)
		}
		if got := x.bareRev("refs/heads/feat/trunk-advance"); got != advanced {
			t.Fatalf("advanced branch changed/deleted: got %s want %s", got, advanced)
		}
	})
	t.Run("protected-ref", func(t *testing.T) {
		x := newLandTest(t)
		t.Setenv(trunk.EnvTrunkLandEnabled, "1")
		t.Setenv(trunk.EnvTrunkLandReal, "1")
		_, branchHead, candidateHead, _ := x.addGreenTrain("train-protected", "feat/trunk-protected")
		rec := x.trains["train-protected"]
		rec.Branch = "beta"
		rec.HeadSHA = branchHead
		x.trains["train-protected"] = rec
		status, out := x.postLand("train-protected")
		if status != http.StatusOK || out["pushed"] != true || out["branch_deleted"] != false ||
			out["delete_detail"] != "protected-or-non-source-ref" {
			t.Fatalf("protected branch land: status=%d body=%v", status, out)
		}
		if got := x.bareRev("refs/heads/main"); got != candidateHead {
			t.Fatalf("main not landed: got %s want %s", got, candidateHead)
		}
	})
}

func TestLandRejectsUnverifiedTreeMismatchAndMainAdvanced(t *testing.T) {
	x := newLandTest(t)
	t.Setenv(trunk.EnvTrunkLandEnabled, "1")
	t.Setenv(trunk.EnvTrunkLandReal, "1")
	parent, branchHead, candidateHead, treeHash := x.addGreenTrain("train-reject", "feat/trunk-reject")

	cases := []struct {
		name   string
		mod    func(*TrainRecord)
		extra  string
		status int
		code   string
	}{
		{"unverified-tree", func(r *TrainRecord) { r.TestedTreeHash = ""; r.GateVerdict = "" }, "", http.StatusForbidden, "tree-mismatch"},
		{"tree-mismatch", func(r *TrainRecord) { r.TestedTreeHash = strings.Repeat("d", 40) }, "", http.StatusForbidden, "tree-mismatch"},
		{"non-green", func(r *TrainRecord) { r.State = "RUNNING" }, "", http.StatusForbidden, "train-not-green"},
		{"red-gate", func(r *TrainRecord) { r.GateVerdict = "RED" }, "", http.StatusForbidden, "train-not-green"},
		{"repo-not-whitelisted", func(r *TrainRecord) { r.Repo = "other/repo" }, "", http.StatusForbidden, "repo-not-whitelisted"},
		{"expected-main-advanced", func(r *TrainRecord) {}, `{"train_id":"train-reject","expected_main_head":"` + strings.Repeat("e", 40) + `"}`, http.StatusConflict, "main-advanced"},
		{"live-main-advanced", func(r *TrainRecord) { r.CandidateParentSHA = strings.Repeat("a", 40) }, "", http.StatusConflict, "main-advanced"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := TrainRecord{
				TrainID: "train-reject", ChangeID: "chg-reject", Repo: "owner/demo",
				Branch: "feat/trunk-reject", HeadSHA: branchHead, State: "GREEN",
				CandidateParentSHA: parent, CandidateHeadSHA: candidateHead,
				TreeHash: treeHash, TestedTreeHash: treeHash, GateVerdict: "GREEN",
			}
			tc.mod(&rec)
			x.trains["train-reject"] = rec
			var status int
			var out map[string]any
			if tc.extra != "" {
				status, out = x.postLandRaw(landPath, tc.extra)
			} else {
				status, out = x.postLand("train-reject")
			}
			if status != tc.status || out["code"] != tc.code || out["ok"] != false || out["pushed"] != false {
				t.Fatalf("%s: status=%d body=%v want status=%d code=%s", tc.name, status, out, tc.status, tc.code)
			}
			if got := x.bareRev("refs/heads/main"); got != parent {
				t.Fatalf("%s changed main: got %s want %s", tc.name, got, parent)
			}
		})
	}

	// Fast-forward-invalid: same tree as the GREEN candidate but an orphan
	// commit that does not descend from live main. Must be rejected as
	// main-advanced and leave main/branch untouched.
	t.Run("ff-invalid-orphan", func(t *testing.T) {
		work := filepath.Join(t.TempDir(), "work-orphan")
		x.mustRun("", "clone", "-q", x.bare, work)
		x.mustRun(work, "fetch", "-q", "origin", "refs/heads/trunk-candidate-feat-trunk-reject")
		orphan := strings.TrimSpace(x.mustRun(work, "commit-tree", treeHash, "-m", "orphan same tree"))
		x.mustRun(work, "push", "-q", "origin", orphan+":refs/heads/trunk-orphan")
		x.trains["train-reject"] = TrainRecord{
			TrainID: "train-reject", ChangeID: "chg-reject", Repo: "owner/demo",
			Branch: "feat/trunk-reject", HeadSHA: branchHead, State: "GREEN",
			CandidateParentSHA: parent, CandidateHeadSHA: orphan,
			TreeHash: treeHash, TestedTreeHash: treeHash, GateVerdict: "GREEN",
		}
		status, out := x.postLand("train-reject")
		if status != http.StatusConflict || out["code"] != "main-advanced" || out["ok"] != false || out["pushed"] != false {
			t.Fatalf("ff-invalid: status=%d body=%v want 409 main-advanced", status, out)
		}
		if got := x.bareRev("refs/heads/main"); got != parent {
			t.Fatalf("ff-invalid changed main: got %s want %s", got, parent)
		}
		if got := x.bareRev("refs/heads/feat/trunk-reject"); got != branchHead {
			t.Fatalf("ff-invalid deleted/replaced branch: got %s want %s", got, branchHead)
		}
	})
}

func TestLandDefaultLookupReadsGateRunAndMetadataReadOnly(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE trains (
			train_id TEXT PRIMARY KEY, change_id TEXT, repo TEXT, branch TEXT,
			head_sha TEXT, state TEXT, metadata_json TEXT NOT NULL DEFAULT '{}')`,
		`CREATE TABLE gate_runs (
			run_id TEXT PRIMARY KEY, repo TEXT, train_id TEXT,
			candidate_parent_sha TEXT, candidate_head_sha TEXT, tree_hash TEXT,
			runner TEXT, verdict TEXT, created_at_ms INTEGER)`,
		`INSERT INTO trains(train_id,change_id,repo,branch,head_sha,state,metadata_json)
		 VALUES ('train-db','chg-db','owner/demo','feat/db','1111111111111111111111111111111111111111','GREEN',
		 '{"candidate_parent_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","candidate_head_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","tree_hash":"cccccccccccccccccccccccccccccccccccccccc"}')`,
		`INSERT INTO gate_runs(run_id,repo,train_id,candidate_parent_sha,candidate_head_sha,tree_hash,runner,verdict,created_at_ms)
		 VALUES ('run-1','owner/demo','train-db','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb','cccccccccccccccccccccccccccccccccccccccc','merge-gate','GREEN',100)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_DB", dbPath)
	rec, err := DefaultTrainLookup(os.Getenv)(context.Background(), "train-db")
	if err != nil {
		t.Fatalf("DefaultTrainLookup: %v", err)
	}
	if rec.CandidateParentSHA != strings.Repeat("a", 40) ||
		rec.CandidateHeadSHA != strings.Repeat("b", 40) ||
		rec.TreeHash != strings.Repeat("c", 40) ||
		rec.TestedTreeHash != strings.Repeat("c", 40) ||
		rec.GateVerdict != "GREEN" {
		t.Fatalf("gate evidence not populated: %+v", rec)
	}
	after, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("read-only train lookup modified bridge.db bytes")
	}
}

func TestLandAuditNoSecretLeak(t *testing.T) {
	x := newLandTest(t)
	t.Setenv(trunk.EnvTrunkLandEnabled, "1")
	x.addGreenTrain("train-audit", "feat/trunk-audit")
	if status, body := x.postLand("train-audit"); status != http.StatusOK {
		t.Fatalf("shadow status=%d body=%v", status, body)
	}
	raw, err := os.ReadFile(x.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "upstream-secret-value-1234567890") || strings.Contains(string(raw), x.token) {
		t.Fatal("land audit leaked a secret or capability token")
	}
}
