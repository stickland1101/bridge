package credbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/branchdelete"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

func (x *deleteMergedTestEnv) postBranchDeletePropose(req proposeRequest) (int, map[string]any) {
	x.t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		x.t.Fatal(err)
	}
	resp, err := http.Post(x.adminURL+proposeBranchDeletePath, "application/json", bytes.NewReader(body))
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		x.t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		x.t.Fatalf("response is not JSON: %v: %s", err, raw)
	}
	return resp.StatusCode, out
}

type failingProposeStore struct{ err error }

func (s failingProposeStore) SaveManifest(context.Context, branchdelete.Manifest) error {
	return s.err
}

func TestBranchDeleteShadowProposeTiersMetricsAndZeroDelete(t *testing.T) {
	x := newDeleteMergedTest(t)
	x.server.Propose.whitelist = map[string]string{"owner/demo": "git/test"}
	ctx := context.Background()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := branchdelete.NewSQLStore(db.SQL())
	x.server.Propose.SetStore(store)

	status, body := x.postBranchDeletePropose(proposeRequest{
		Repo: "owner/demo", Target: "beta",
		Candidates: []proposeCandidate{{Branch: "fix/anything", ExpectedHead: strings.Repeat("a", 40)}},
	})
	if status != http.StatusForbidden || body["code"] != string(CodeDeleteDenied) {
		t.Fatalf("switch off: status=%d body=%v", status, body)
	}
	if n, _ := store.EventCount(ctx, "owner/demo.git"); n != 0 {
		t.Fatalf("switch off persisted events: %d", n)
	}

	t.Setenv(branchdelete.EnvEnabled, "on")
	merged := x.createMergedBranch("fix/merged", "beta")
	unmerged := x.createBranch("fix/unmerged")
	moved := x.createBranch("fix/moved")
	backup := x.createBranch("backup/2026")
	crawl := x.createBranch("crawl/full")
	mainTip := x.bareRev("refs/heads/main")
	betaTip := x.bareRev("refs/heads/beta")

	status, body = x.postBranchDeletePropose(proposeRequest{
		Repo: "owner/demo.git", Target: "refs/heads/beta",
		Candidates: []proposeCandidate{
			{Branch: "fix/merged", ExpectedHead: merged},
			{Branch: "fix/unmerged", ExpectedHead: unmerged},
			{Branch: "fix/moved", ExpectedHead: mainTip},
			{Branch: "main", ExpectedHead: mainTip},
			{Branch: "beta", ExpectedHead: betaTip},
			{Branch: "backup/2026", ExpectedHead: backup},
			{Branch: "crawl/full", ExpectedHead: crawl},
		},
	})
	if status != http.StatusOK || body["ok"] == false {
		t.Fatalf("propose: status=%d body=%v", status, body)
	}
	if body["execute"] != false || body["shadow"] != true {
		t.Fatalf("propose is not shadow-only: %v", body)
	}
	raw, _ := json.Marshal(body)
	var m branchdelete.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.TTLSeconds != int64(24*60*60) || m.ExpiresAt.Sub(m.CreatedAt).Hours() != 24 {
		t.Fatalf("TTL wrong: %+v", m)
	}
	want := map[string]string{
		"fix/merged":   branchdelete.TierMerged,
		"fix/unmerged": branchdelete.TierUnmerged,
		"fix/moved":    branchdelete.TierHeadMoved,
		"main":         branchdelete.TierProtected,
		"beta":         branchdelete.TierProtected,
		"backup/2026":  branchdelete.TierProtected,
		"crawl/full":   branchdelete.TierProtected,
	}
	for _, c := range m.Candidates {
		if want[c.Branch] != c.Tier {
			t.Fatalf("%s tier=%s want %s (%s)", c.Branch, c.Tier, want[c.Branch], c.Reason)
		}
		if c.Tier != branchdelete.TierMerged && c.Deletable {
			t.Fatalf("%s tier=%s marked deletable", c.Branch, c.Tier)
		}
	}
	if m.HeadLock["refs/heads/fix/merged"] != merged {
		t.Fatalf("head lock missing: %v", m.HeadLock)
	}
	rows, err := store.ActiveManifestRows(ctx, "owner/demo.git", "fix/merged")
	if err != nil || len(rows) != 1 || rows[0].Tier != branchdelete.TierMerged {
		t.Fatalf("manifest rows=%v err=%v", rows, err)
	}
	metrics, err := store.ReadShadowMetrics(ctx, "owner/demo.git", m.ManifestID)
	if err != nil || len(metrics) == 0 {
		t.Fatalf("metrics=%v err=%v", metrics, err)
	}
	var candidatesMetric float64 = -1
	for _, metric := range metrics {
		if metric.Metric == "branch_delete_shadow_candidates" {
			candidatesMetric = metric.Value
		}
	}
	if candidatesMetric != float64(len(m.Candidates)) {
		t.Fatalf("candidates metric=%v want %d", candidatesMetric, len(m.Candidates))
	}
	for ref, head := range map[string]string{
		"refs/heads/fix/merged": merged, "refs/heads/fix/unmerged": unmerged,
		"refs/heads/fix/moved": moved, "refs/heads/backup/2026": backup,
		"refs/heads/crawl/full": crawl,
	} {
		if got := x.bareRev(ref); got != head {
			t.Fatalf("%s changed: got %q want %q", ref, got, head)
		}
	}
	foundShadowAudit := false
	for _, ev := range x.events() {
		if ev.Event == "use.branch-delete-propose" && ev.Result == "shadow" {
			foundShadowAudit = true
		}
		if ev.Event == "use.delete-merged" {
			t.Fatalf("shadow propose wrote execute audit row: %+v", ev)
		}
	}
	if !foundShadowAudit {
		t.Fatal("missing use.branch-delete-propose shadow audit row")
	}
}

func TestBranchDeleteShadowProposeFailClosed(t *testing.T) {
	x := newDeleteMergedTest(t)
	x.server.Propose.whitelist = map[string]string{"owner/demo": "git/test"}
	ctx := context.Background()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := branchdelete.NewSQLStore(db.SQL())
	x.server.Propose.SetStore(store)
	t.Setenv(branchdelete.EnvEnabled, "on")

	x.server.Propose.SetStore(failingProposeStore{err: os.ErrPermission})
	merged := x.createMergedBranch("fix/merged", "beta")
	status, body := x.postBranchDeletePropose(proposeRequest{
		Repo: "owner/demo", Target: "beta",
		Candidates: []proposeCandidate{{Branch: "fix/merged", ExpectedHead: merged}},
	})
	if status != http.StatusBadGateway || body["code"] != string(CodeUpstreamError) {
		t.Fatalf("store failure must fail closed: status=%d body=%v", status, body)
	}

	x.server.Propose.SetStore(store)
	x.upstrm.Close()
	status, body = x.postBranchDeletePropose(proposeRequest{
		Repo: "owner/demo", Target: "beta",
		Candidates: []proposeCandidate{{Branch: "fix/merged", ExpectedHead: merged}},
	})
	if status != http.StatusBadGateway || body["code"] != string(CodeUpstreamError) {
		t.Fatalf("API failure must fail-closed upstream-error: status=%d body=%v", status, body)
	}
	if n, _ := store.EventCount(ctx, "owner/demo.git"); n != 0 {
		t.Fatalf("API failure persisted events: %d", n)
	}

	req, err := http.NewRequest(http.MethodPost, x.relay.URL+proposeBranchDeletePath, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("data plane shadow route status=%d want 404 body=%s", resp.StatusCode, raw)
	}
}
