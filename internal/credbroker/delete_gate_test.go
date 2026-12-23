package credbroker

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gateEnv is the switch under test. The constant is added by the
// implementation; the literal keeps this acceptance file compiling first so
// the failure is behavioural (missing gate row / missing enforcement), not a
// compile error.
const gateEnv = "BRIDGE_CRED_BRANCH_DELETE_GATE"

// lastGateEvent returns the last six-gate audit row, if any.
func (x *deleteMergedTestEnv) lastGateEvent() *Event {
	x.t.Helper()
	evs := x.events()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Event == "use.branch-delete-gate" {
			return &evs[i]
		}
	}
	return nil
}

// newGateDB creates the read-only bridge.db fixture the default PR/in-flight
// lookups consume. Only the two existing tables are created; the gate adds no
// schema.
func newGateDB(t *testing.T, changes, lanes [][3]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bridge.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE changes (repo TEXT NOT NULL DEFAULT '', branch TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE lanes (repo TEXT NOT NULL DEFAULT '', branch TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT '')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range changes {
		if _, err := db.Exec(`INSERT INTO changes(repo,branch,state) VALUES(?,?,?)`, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range lanes {
		if _, err := db.Exec(`INSERT INTO lanes(repo,branch,state) VALUES(?,?,?)`, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// TestBranchDeleteGateShadowIsDefaultAndRecordsRealRow is the default-off
// contract: the merged branch is still deleted, and the gate writes a real
// shadow audit row (not just a response field). With no BRIDGE_DB the PR and
// in-flight facts are honestly unknown, never a pass.
func TestBranchDeleteGateShadowIsDefaultAndRecordsRealRow(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createMergedBranch("fix/gate-default", "main")

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-default", ExpectedHead: head,
	})
	if status != http.StatusOK || body["deleted"] != true {
		t.Fatalf("shadow must not block the existing delete: status=%d body=%v", status, body)
	}
	if got := x.bareRev("refs/heads/fix/gate-default"); got != "" {
		t.Fatalf("merged branch was not deleted: %q", got)
	}
	ev := x.lastGateEvent()
	if ev == nil {
		t.Fatal("no six-gate shadow audit row was written")
	}
	if ev.Decision != "shadow" {
		t.Fatalf("default gate decision = %q, want shadow", ev.Decision)
	}
	for _, want := range []string{
		"mode=shadow", "protected=pass", "ancestry=pass", "pr=unknown",
		"inflight=unknown", "unique-content=pass", "audit=pass", "overall=unknown",
	} {
		if !strings.Contains(ev.Detail, want) {
			t.Fatalf("gate row missing %q: %s", want, ev.Detail)
		}
	}
}

// TestBranchDeleteGateProtectedNeverDeletable is the protected-branch
// acceptance: beta is rejected and stays, regardless of the gate mode.
func TestBranchDeleteGateProtectedNeverDeletable(t *testing.T) {
	x := newDeleteMergedTest(t)
	x.createMergedBranch("fix/gate-seed", "beta")
	betaHead := x.bareRev("refs/heads/beta")
	if betaHead == "" {
		t.Fatal("fixture beta is missing")
	}
	for _, mode := range []string{"", "enforce"} {
		if mode != "" {
			t.Setenv(gateEnv, mode)
		}
		status, body := x.post(deleteMergedRequest{
			Mode: "manual", Repo: "owner/demo", Branch: "beta", ExpectedHead: betaHead,
		})
		if status != http.StatusForbidden || body["code"] != string(CodeDeleteDenied) {
			t.Fatalf("mode=%q protected beta: status=%d body=%v", mode, status, body)
		}
		if got := x.bareRev("refs/heads/beta"); got != betaHead {
			t.Fatalf("mode=%q protected beta changed: got %q want %q", mode, got, betaHead)
		}
	}
}

// TestBranchDeleteGateShadowOpenPRWouldDenyButStillDeletes proves the shadow
// verdict is real: an open change for the branch grades pr=deny, the row says
// overall=deny, and the shadow still leaves the execute decision untouched.
func TestBranchDeleteGateShadowOpenPRWouldDenyButStillDeletes(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createMergedBranch("fix/gate-pr-shadow", "main")
	t.Setenv("BRIDGE_DB", newGateDB(t,
		[][3]string{{"owner/demo", "fix/gate-pr-shadow", "running"}}, nil))

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-pr-shadow", ExpectedHead: head,
	})
	if status != http.StatusOK || body["deleted"] != true {
		t.Fatalf("shadow must not enforce: status=%d body=%v", status, body)
	}
	ev := x.lastGateEvent()
	if ev == nil || ev.Decision != "shadow" {
		t.Fatalf("gate row = %+v, want shadow", ev)
	}
	for _, want := range []string{"pr=deny", "overall=deny", "reason=pr"} {
		if !strings.Contains(ev.Detail, want) {
			t.Fatalf("gate row missing %q: %s", want, ev.Detail)
		}
	}
}

// TestBranchDeleteGateEnforceOpenPRDenies is the real-switch half: with the
// flag on, an open PR (change row) blocks the delete and the ref stays.
func TestBranchDeleteGateEnforceOpenPRDenies(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createMergedBranch("fix/gate-pr-enforce", "main")
	t.Setenv("BRIDGE_DB", newGateDB(t,
		[][3]string{{"owner/demo", "fix/gate-pr-enforce", "running"}}, nil))
	t.Setenv(gateEnv, "enforce")

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-pr-enforce", ExpectedHead: head,
	})
	if status != http.StatusForbidden || body["code"] != string(CodeDeleteDenied) {
		t.Fatalf("enforce open PR: status=%d body=%v", status, body)
	}
	if got := x.bareRev("refs/heads/fix/gate-pr-enforce"); got != head {
		t.Fatalf("enforce deleted a branch with an open PR: %q", got)
	}
	ev := x.lastGateEvent()
	if ev == nil || ev.Decision != "deny" || !strings.Contains(ev.Detail, "pr=deny") {
		t.Fatalf("gate row = %+v, want real deny with pr=deny", ev)
	}
}

// TestBranchDeleteGateEnforceInFlightDenies covers the in-flight fact from the
// existing lanes table.
func TestBranchDeleteGateEnforceInFlightDenies(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createMergedBranch("fix/gate-inflight", "main")
	t.Setenv("BRIDGE_DB", newGateDB(t, nil,
		[][3]string{{"owner/demo", "fix/gate-inflight", "running"}}))
	t.Setenv(gateEnv, "enforce")

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-inflight", ExpectedHead: head,
	})
	if status != http.StatusForbidden || body["code"] != string(CodeDeleteDenied) {
		t.Fatalf("enforce in-flight: status=%d body=%v", status, body)
	}
	if got := x.bareRev("refs/heads/fix/gate-inflight"); got != head {
		t.Fatalf("enforce deleted an in-flight branch: %q", got)
	}
	ev := x.lastGateEvent()
	if ev == nil || ev.Decision != "deny" || !strings.Contains(ev.Detail, "inflight=deny") {
		t.Fatalf("gate row = %+v, want real deny with inflight=deny", ev)
	}
}

// TestBranchDeleteGateEnforceUnknownDenies: a missing fact source is never a
// pass. With BRIDGE_DB unset the PR/in-flight lookups are unknown and enforce
// fails closed.
func TestBranchDeleteGateEnforceUnknownDenies(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createMergedBranch("fix/gate-unknown", "main")
	t.Setenv(gateEnv, "enforce")

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-unknown", ExpectedHead: head,
	})
	if status != http.StatusForbidden || body["code"] != string(CodeDeleteDenied) {
		t.Fatalf("enforce unknown: status=%d body=%v", status, body)
	}
	if got := x.bareRev("refs/heads/fix/gate-unknown"); got != head {
		t.Fatalf("enforce deleted with unknown facts: %q", got)
	}
	ev := x.lastGateEvent()
	if ev == nil || ev.Decision != "deny" {
		t.Fatalf("gate row = %+v, want deny", ev)
	}
	for _, want := range []string{"pr=unknown", "inflight=unknown", "overall=unknown"} {
		if !strings.Contains(ev.Detail, want) {
			t.Fatalf("gate row missing %q: %s", want, ev.Detail)
		}
	}
}

// TestBranchDeleteGateEnforceAllPassDeletes: with the tables present and no
// matching open rows, a merged branch passes every gate and is deleted.
func TestBranchDeleteGateEnforceAllPassDeletes(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createMergedBranch("fix/gate-pass", "main")
	t.Setenv("BRIDGE_DB", newGateDB(t, nil, nil))
	t.Setenv(gateEnv, "enforce")

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-pass", ExpectedHead: head,
	})
	if status != http.StatusOK || body["deleted"] != true {
		t.Fatalf("enforce all-pass: status=%d body=%v", status, body)
	}
	ev := x.lastGateEvent()
	if ev == nil || ev.Decision != "allow" || !strings.Contains(ev.Detail, "overall=pass") {
		t.Fatalf("gate row = %+v, want allow/pass", ev)
	}
}

// TestBranchDeleteGateUniqueContentShadow: an unmerged branch is denied by the
// existing ancestry proof, but the gate row must still be written first and
// must report the unique commit count (never a fabricated pass).
func TestBranchDeleteGateUniqueContentShadow(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createBranch("fix/gate-unique")

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-unique", ExpectedHead: head,
	})
	if status != http.StatusForbidden || body["code"] != string(CodeDeleteDenied) {
		t.Fatalf("unmerged: status=%d body=%v", status, body)
	}
	ev := x.lastGateEvent()
	if ev == nil || ev.Decision != "shadow" {
		t.Fatalf("gate row = %+v, want shadow", ev)
	}
	for _, want := range []string{"ancestry=deny", "unique-content=deny", "unique_commits="} {
		if !strings.Contains(ev.Detail, want) {
			t.Fatalf("gate row missing %q: %s", want, ev.Detail)
		}
	}
}

func TestDeleteGateModeParsing(t *testing.T) {
	cases := map[string]deleteGateMode{
		"":         deleteGateModeShadow,
		"shadow":   deleteGateModeShadow,
		"0":        deleteGateModeShadow,
		"off":      deleteGateModeShadow,
		"typo":     deleteGateModeShadow,
		"enforce":  deleteGateModeEnforce,
		"1":        deleteGateModeEnforce,
		"on":       deleteGateModeEnforce,
		"disabled": deleteGateModeOff,
		"skip":     deleteGateModeOff,
	}
	for raw, want := range cases {
		got := deleteGateModeFromEnv(func(string) string { return raw })
		if got != want {
			t.Errorf("mode(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestEvaluateDeleteGateUnknownIsNeverPass(t *testing.T) {
	base := deleteGateFacts{
		Ancestry: deleteGatePass, PRKnown: true, InFlightKnown: true,
		UniqueKnown: true, AuditReady: true,
	}
	if got := evaluateDeleteGate(deleteGateModeEnforce, base); got.Overall() != deleteGatePass {
		t.Fatalf("all known clean: overall = %s, want pass", got.Overall())
	}
	auditDown := base
	auditDown.AuditReady = false
	res := evaluateDeleteGate(deleteGateModeEnforce, auditDown)
	if res.Overall() != deleteGateUnknown || res.Reason() != "audit" {
		t.Fatalf("audit down: overall=%s reason=%s, want unknown/audit", res.Overall(), res.Reason())
	}
	prOpen := base
	prOpen.OpenPR = true
	res = evaluateDeleteGate(deleteGateModeEnforce, prOpen)
	if res.Overall() != deleteGateDeny || res.Reason() != "pr" {
		t.Fatalf("open PR: overall=%s reason=%s, want deny/pr", res.Overall(), res.Reason())
	}
}

func TestDefaultBranchDeleteLookups(t *testing.T) {
	db := newGateDB(t,
		[][3]string{
			{"owner/demo", "refs/heads/fix/open", "running"},
			{"owner/demo.git", "fix/merged", "merged"},
		},
		[][3]string{
			{"owner/demo", "fix/running", "running"},
			{"owner/demo", "fix/settled", "settled"},
		})
	t.Setenv("BRIDGE_DB", db)
	pr := defaultBranchDeletePRLookup(os.Getenv)
	inflight := defaultBranchDeleteInFlightLookup(os.Getenv)

	if inUse, known := pr(context.Background(), "owner/demo", "refs/heads/fix/open"); !inUse || !known {
		t.Fatalf("open change: inUse=%v known=%v, want true/true", inUse, known)
	}
	if inUse, known := pr(context.Background(), "owner/demo", "fix/merged"); inUse || !known {
		t.Fatalf("merged change: inUse=%v known=%v, want false/true", inUse, known)
	}
	if inUse, known := pr(context.Background(), "owner/demo", "fix/absent"); inUse || !known {
		t.Fatalf("absent change: inUse=%v known=%v, want false/true", inUse, known)
	}
	if inUse, known := inflight(context.Background(), "owner/demo", "fix/running"); !inUse || !known {
		t.Fatalf("running lane: inUse=%v known=%v, want true/true", inUse, known)
	}
	if inUse, known := inflight(context.Background(), "owner/demo", "fix/settled"); inUse || !known {
		t.Fatalf("settled lane: inUse=%v known=%v, want false/true", inUse, known)
	}

	t.Setenv("BRIDGE_DB", "")
	if inUse, known := pr(context.Background(), "owner/demo", "fix/open"); inUse || known {
		t.Fatalf("no DB: inUse=%v known=%v, want false/false", inUse, known)
	}
}

// TestBranchDeleteGateShadowMergedCleanPasses is the merged-branch acceptance:
// ancestry proof holds, unique content is zero, and every other fact is known
// clean, so the shadow verdict is pass while the real delete still happens.
func TestBranchDeleteGateShadowMergedCleanPasses(t *testing.T) {
	x := newDeleteMergedTest(t)
	head := x.createMergedBranch("fix/gate-clean", "main")
	t.Setenv("BRIDGE_DB", newGateDB(t, nil, nil))

	status, body := x.post(deleteMergedRequest{
		Mode: "manual", Repo: "owner/demo", Branch: "fix/gate-clean", ExpectedHead: head,
	})
	if status != http.StatusOK || body["deleted"] != true {
		t.Fatalf("shadow clean: status=%d body=%v", status, body)
	}
	ev := x.lastGateEvent()
	if ev == nil || ev.Decision != "shadow" {
		t.Fatalf("gate row = %+v, want shadow", ev)
	}
	for _, want := range []string{
		"mode=shadow", "ancestry=pass", "pr=pass", "inflight=pass",
		"unique-content=pass", "audit=pass", "overall=pass", "unique_commits=0",
	} {
		if !strings.Contains(ev.Detail, want) {
			t.Fatalf("gate row missing %q: %s", want, ev.Detail)
		}
	}
}
