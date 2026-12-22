package credbroker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchdelete"
)

const (
	proposeBranchDeletePath = "/v1/branch-delete/propose"
	OpProposeBranchDelete   = "propose-branch-delete"
	maxProposeCandidates    = 100
)

// ProposeBranchDelete is the admin-socket shadow proposal endpoint. It
// classifies branches into A-H tiers, locks expected_head, proves ancestry
// against the target head and persists a manifest plus dash metrics. It has
// no execute path and never deletes, pushes or advances any ref.
type ProposeBranchDelete struct {
	audit     *AuditLog
	entries   map[string]Entry
	git       *GitRelay
	whitelist map[string]string
	now       func() time.Time
	getenv    func(string) string
	store     branchdelete.ManifestStore
}

func newProposeBranchDelete(audit *AuditLog, entries map[string]Entry, git *GitRelay) *ProposeBranchDelete {
	return &ProposeBranchDelete{
		audit:     audit,
		entries:   entries,
		git:       git,
		whitelist: defaultDeleteMergedRepoWhitelist(),
		now:       time.Now,
		getenv:    os.Getenv,
	}
}

// SetStore attaches the manifest/metrics sink. Nil keeps the endpoint
// response-only; it still never executes a deletion.
func (p *ProposeBranchDelete) SetStore(store branchdelete.ManifestStore) {
	p.store = store
}

type proposeCandidate struct {
	Branch       string `json:"branch"`
	ExpectedHead string `json:"expected_head"`
}

type proposeRequest struct {
	Repo       string             `json:"repo"`
	Target     string             `json:"target"`
	Candidates []proposeCandidate `json:"candidates"`
}

func (p *ProposeBranchDelete) shadowAudit(decision, result, code, entry, repo, ref, detail string) {
	if p.audit == nil {
		return
	}
	_ = p.audit.Write(Event{
		TS:       p.now().UTC().Format(time.RFC3339Nano),
		Actor:    "admin",
		Event:    "use.branch-delete-propose",
		Entry:    entry,
		Op:       OpProposeBranchDelete,
		Scope:    ref,
		Repo:     repo,
		Ref:      ref,
		Decision: decision,
		Code:     code,
		Result:   result,
		Detail:   detail,
	})
}

func (p *ProposeBranchDelete) deny(w http.ResponseWriter, status int, code DenialCode, entry, repo, ref, hint string) {
	p.shadowAudit("deny", "denied", string(code), entry, repo, ref, hint)
	writeDenial(w, status, &Denial{
		Code: code, Entry: entry, Op: OpProposeBranchDelete, Scope: ref, Hint: hint,
	})
}

func (p *ProposeBranchDelete) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		p.deny(w, statusFor(CodeMethodNotAllowed), CodeMethodNotAllowed, "", "", "",
			"branch-delete propose requires POST")
		return
	}
	if !trustedDeleteMergedCaller(r.RemoteAddr) {
		p.deny(w, http.StatusForbidden, CodeScopeExceeded, "", "", "",
			"branch-delete propose is admin-socket/loopback only")
		return
	}
	// Default-OFF kill switch: refuse before reading any upstream ref.
	if !branchdelete.Enabled(p.getenv) {
		p.deny(w, http.StatusForbidden, CodeDeleteDenied, "", "", "",
			branchdelete.EnvEnabled+" is off by default; shadow proposal refused before touching upstream")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		p.deny(w, http.StatusBadRequest, CodeBadRequest, "", "", "", "cannot read request body")
		return
	}
	var req proposeRequest
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		p.deny(w, http.StatusBadRequest, CodeBadRequest, "", "", "", "invalid JSON request body")
		return
	}
	if len(req.Candidates) == 0 || len(req.Candidates) > maxProposeCandidates {
		p.deny(w, http.StatusBadRequest, CodeBadRequest, "", "", "",
			fmt.Sprintf("candidates must contain 1..%d entries", maxProposeCandidates))
		return
	}
	canonicalRepo, repoRef, err := normalizeDeleteMergedRepo(req.Repo)
	if err != nil {
		p.deny(w, http.StatusBadRequest, CodeBadRequest, "", "", "",
			"repo must be an exact owner/repo or owner/repo.git binding")
		return
	}
	entryName, ok := p.whitelist[canonicalRepo]
	if !ok {
		p.deny(w, http.StatusForbidden, CodeRepoNotAllowed, "", repoRef, "",
			"repository is not in the branch-delete shadow whitelist")
		return
	}
	entry, ok := p.entries[entryName]
	if !ok || (entry.Kind != "" && entry.Kind != KindGit) {
		p.deny(w, http.StatusForbidden, CodeEntryNotAllowed, entryName, repoRef, "",
			"configured git entry for the whitelisted repository is unavailable")
		return
	}
	targetRef, dny := normalizeDeleteMergedRef("", req.Target)
	if dny != nil {
		p.deny(w, statusFor(dny.Code), dny.Code, entryName, repoRef, "", "target must be a valid branch ref")
		return
	}
	inputs := make([]branchdelete.CandidateInput, 0, len(req.Candidates))
	branchByHead := map[string]string{}
	for _, raw := range req.Candidates {
		ref, dny := normalizeDeleteMergedRef("", raw.Branch)
		if dny != nil {
			p.deny(w, http.StatusBadRequest, CodeBadRequest, entryName, repoRef, "",
				"candidate branch name is not a valid git branch name")
			return
		}
		branch := strings.TrimPrefix(ref, "refs/heads/")
		expected := strings.TrimSpace(raw.ExpectedHead)
		if expected != "" && (isZeroOID(expected) || !isHexOID(expected)) {
			p.deny(w, http.StatusBadRequest, CodeBadRequest, entryName, repoRef, ref,
				"expected_head must be a non-zero object id")
			return
		}
		inputs = append(inputs, branchdelete.CandidateInput{Branch: branch, ExpectedHead: expected})
	}
	if p.git == nil || p.git.gitBin == "" {
		p.deny(w, http.StatusBadGateway, CodeUpstreamError, entryName, repoRef, targetRef,
			"git binary unavailable")
		return
	}
	ctx := r.Context()
	mirror, err := os.MkdirTemp("", "cred-broker-branch-delete-shadow-*")
	if err != nil {
		p.deny(w, http.StatusBadGateway, CodeUpstreamError, entryName, repoRef, targetRef,
			"cannot create verification mirror")
		return
	}
	defer os.RemoveAll(mirror)
	if _, err := p.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil, "init", "--bare", "-q"); err != nil {
		p.deny(w, http.StatusBadGateway, CodeUpstreamError, entryName, repoRef, targetRef,
			"cannot initialize verification mirror")
		return
	}
	upstream, env, dny := deleteMergedGitEnv(entry, repoRef)
	if dny != nil {
		p.deny(w, statusFor(dny.Code), dny.Code, entryName, repoRef, targetRef,
			"upstream credential unavailable")
		return
	}
	heads, err := p.git.remoteHeadsDetailed(ctx, mirror, env, upstream)
	if err != nil {
		p.deny(w, http.StatusBadGateway, CodeUpstreamError, entryName, repoRef, targetRef,
			"cannot read upstream refs")
		return
	}
	live := make(map[string]string, len(heads))
	for _, h := range heads {
		live[h.ref] = h.oid
	}
	for i := range inputs {
		ref := "refs/heads/" + inputs[i].Branch
		inputs[i].LiveHead = live[ref]
		if inputs[i].LiveHead != "" {
			if _, exists := branchByHead[inputs[i].LiveHead]; !exists {
				branchByHead[inputs[i].LiveHead] = inputs[i].Branch
			}
		}
	}
	targetHead := live[targetRef]
	fetchDir := mirror
	if cache := p.git.cacheRepo(ctx, upstream); cache != "" {
		if err := appendAlternate(mirror, filepath.Join(cache, "objects")); err == nil {
			fetchDir = cache
		}
	}
	targetReady := false
	if targetHead != "" {
		targetReady = p.git.fetchSingleRefAt(ctx, mirror, fetchDir, env, upstream,
			targetRef, targetHead, "refs/shadow/target", commitOnlyFetchVariants())
	}
	compare := func(_ string, candidateHead string) (int, int, error) {
		if targetHead == "" {
			return 0, 0, errors.New("target head unavailable")
		}
		if !targetReady {
			return 0, 0, errors.New("target graph unavailable")
		}
		branch := branchByHead[candidateHead]
		if branch == "" {
			return 0, 0, errors.New("candidate head has no branch mapping")
		}
		if !p.git.fetchSingleRefAt(ctx, mirror, fetchDir, env, upstream,
			"refs/heads/"+branch, candidateHead, "refs/shadow/candidate", commitOnlyFetchVariants()) {
			return 0, 0, errors.New("candidate graph unavailable")
		}
		out, err := p.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil,
			"rev-list", "--left-right", "--count", targetHead+"..."+candidateHead)
		if err != nil {
			return 0, 0, err
		}
		var behind, ahead int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "%d\t%d", &behind, &ahead); err != nil {
			return 0, 0, fmt.Errorf("parse ancestry counts: %w", err)
		}
		return ahead, behind, nil
	}
	var events map[string]branchdelete.EventState
	if lister, ok := p.store.(interface {
		LatestEvents(context.Context, string) (map[string]branchdelete.EventState, error)
	}); ok {
		events, err = lister.LatestEvents(ctx, repoRef)
		if err != nil {
			p.deny(w, http.StatusBadGateway, CodeUpstreamError, entryName, repoRef, targetRef,
				"cannot read branch incarnation events")
			return
		}
	}
	manifest := branchdelete.BuildManifest(branchdelete.Options{
		Repo: repoRef, TargetRef: targetRef, TargetHead: targetHead,
		Now: p.now(), Events: events, Compare: compare,
	}, inputs)
	if p.store != nil {
		if err := p.store.SaveManifest(ctx, manifest); err != nil {
			p.deny(w, http.StatusBadGateway, CodeUpstreamError, entryName, repoRef, targetRef,
				"cannot persist shadow manifest; refusing to return unrecorded proposal")
			return
		}
	}
	p.shadowAudit("propose", "shadow", "", entryName, repoRef, targetRef,
		fmt.Sprintf("manifest_id=%s target_head=%s candidates=%d deletable=%d unknown=%d",
			manifest.ManifestID, nonEmpty(targetHead, "unknown"), manifest.Total, manifest.Deletable, manifest.Unknown))
	raw, err := json.Marshal(manifest)
	if err != nil {
		p.deny(w, http.StatusInternalServerError, CodeUpstreamError, entryName, repoRef, targetRef,
			"cannot encode manifest response")
		return
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		p.deny(w, http.StatusInternalServerError, CodeUpstreamError, entryName, repoRef, targetRef,
			"cannot encode manifest response")
		return
	}
	out["ok"] = true
	out["propose"] = true
	out["entry"] = entryName
	out["op"] = OpProposeBranchDelete
	writeJSON(w, http.StatusOK, out)
}
