package credbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/branchdelete"
)

type proposeTestStore struct {
	manifests []branchdelete.Manifest
	err       error
}

func (s *proposeTestStore) SaveManifest(_ context.Context, m branchdelete.Manifest) error {
	if s.err != nil {
		return s.err
	}
	s.manifests = append(s.manifests, m)
	return nil
}

func (x *deleteMergedTestEnv) postPropose(req proposeRequest) (int, map[string]any) {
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

func TestProposeBranchDeleteShadowOnlyNeverDeletes(t *testing.T) {
	x := newDeleteMergedTest(t)
	x.server.Propose.whitelist = map[string]string{"owner/demo": "git/test"}
	store := &proposeTestStore{}
	x.server.Propose.SetStore(store)

	// Kill switch is off by default: no upstream read, no manifest.
	status, body := x.postPropose(proposeRequest{
		Repo: "owner/demo", Target: "beta",
		Candidates: []proposeCandidate{{Branch: "fix/anything", ExpectedHead: strings.Repeat("a", 40)}},
	})
	if status != http.StatusForbidden || body["code"] != string(CodeDeleteDenied) {
		t.Fatalf("switch off: status=%d body=%v", status, body)
	}
	if len(store.manifests) != 0 {
		t.Fatal("switch off persisted a manifest")
	}

	t.Setenv(branchdelete.EnvEnabled, "on")
	merged := x.createMergedBranch("fix/merged", "beta")
	unmerged := x.createBranch("fix/unmerged")
	moved := x.createBranch("fix/moved")
	backup := x.createBranch("backup/2026")
	crawl := x.createBranch("crawl/full")
	mainTip := x.bareRev("refs/heads/main")
	betaTip := x.bareRev("refs/heads/beta")

	status, body = x.postPropose(proposeRequest{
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
	if m.TTLSeconds != int64((24 * 60 * 60)) || m.ExpiresAt.Sub(m.CreatedAt).Hours() != 24 {
		t.Fatalf("TTL wrong: %+v", m)
	}
	want := map[string]string{
		"fix/merged": "B", "fix/unmerged": "D", "fix/moved": "C",
		"main": "A", "beta": "A", "backup/2026": "A", "crawl/full": "A",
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
	if len(store.manifests) != 1 {
		t.Fatalf("manifest was not persisted exactly once: %d", len(store.manifests))
	}
	// Zero deletion: every proposed branch, including the merged one, is
	// still advertised with its original head.
	for ref, head := range map[string]string{
		"refs/heads/fix/merged": merged, "refs/heads/fix/unmerged": unmerged,
		"refs/heads/fix/moved": moved, "refs/heads/backup/2026": backup,
		"refs/heads/crawl/full": crawl,
	} {
		if got := x.bareRev(ref); got != head {
			t.Fatalf("%s changed: got %q want %q", ref, got, head)
		}
	}
}

func TestProposeBranchDeleteAPIFailureZeroJudgment(t *testing.T) {
	x := newDeleteMergedTest(t)
	x.server.Propose.whitelist = map[string]string{"owner/demo": "git/test"}
	store := &proposeTestStore{}
	x.server.Propose.SetStore(store)
	t.Setenv(branchdelete.EnvEnabled, "on")
	x.upstrm.Close()
	status, body := x.postPropose(proposeRequest{
		Repo: "owner/demo", Target: "beta",
		Candidates: []proposeCandidate{{Branch: "fix/x", ExpectedHead: strings.Repeat("a", 40)}},
	})
	if status != http.StatusBadGateway || body["code"] != string(CodeUpstreamError) {
		t.Fatalf("API failure must be fail-closed upstream-error: status=%d body=%v", status, body)
	}
	if len(store.manifests) != 0 {
		t.Fatal("API failure still persisted a manifest")
	}
}

func TestProposeBranchDeleteStoreFailureFailsClosed(t *testing.T) {
	x := newDeleteMergedTest(t)
	x.server.Propose.whitelist = map[string]string{"owner/demo": "git/test"}
	x.server.Propose.SetStore(&proposeTestStore{err: os.ErrPermission})
	t.Setenv(branchdelete.EnvEnabled, "on")
	merged := x.createMergedBranch("fix/merged", "beta")
	status, body := x.postPropose(proposeRequest{
		Repo: "owner/demo", Target: "beta",
		Candidates: []proposeCandidate{{Branch: "fix/merged", ExpectedHead: merged}},
	})
	if status != http.StatusBadGateway || body["code"] != string(CodeUpstreamError) {
		t.Fatalf("store failure must fail closed: status=%d body=%v", status, body)
	}
}

func TestBranchDeleteDataPlaneLaneToken403(t *testing.T) {
	x := newDeleteMergedTest(t)
	for _, path := range []string{"/v1/branch-delete/propose", "/v1/branch-delete/execute"} {
		req, err := http.NewRequest(http.MethodPost, x.relay.URL+path, strings.NewReader(`{}`))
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
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s with lane token: status=%d want 403 body=%s", path, resp.StatusCode, raw)
		}
		if !strings.Contains(string(raw), string(CodeDeleteDenied)) {
			t.Fatalf("%s body missing delete-denied: %s", path, raw)
		}
	}
}
