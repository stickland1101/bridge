package credbroker

import (
	"context"
	"encoding/json"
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

// ProposeBranchDelete is the trusted admin-socket dry-run endpoint. It reads
// live refs with the broker credential, proves ahead_by=0 server-side and
// writes a shadow manifest. It has no execute path: it never pushes, deletes
// or mutates a ref, and it never issues a capability token.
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

// SetStore attaches the unified-DB manifest store. A nil store keeps the
// endpoint response-only; it never enables an execute path.
func (p *ProposeBranchDelete) SetStore(store branchdelete.ManifestStore) { p.store = store }

type proposeCandidate struct {
	Branch       string `json:"branch"`
	ExpectedHead string `json:"expected_head"`
}

type proposeRequest struct {
	Repo       string             `json:"repo"`
	Target     string             `json:"target"`
	Candidates []proposeCandidate `json:"candidates"`
}

func (p *ProposeBranchDelete) deny(w http.ResponseWriter, dny *Denial, detail string) {
	if dny.Op == "" {
		dny.Op = OpProposeBranchDelete
	}
	if p.audit != nil {
		_ = p.audit.Write(Event{
			Actor: "admin", Event: "deny", Op: OpProposeBranchDelete,
			Entry: dny.Entry, Scope: dny.Scope, Ref: dny.Scope,
			Decision: "deny", Code: string(dny.Code), Result: "denied",
			Detail: detail,
		})
	}
	writeDenial(w, statusFor(dny.Code), dny)
}

func (p *ProposeBranchDelete) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !trustedDeleteMergedCaller(r.RemoteAddr) {
		p.deny(w, &Denial{Code: CodeScopeExceeded, Hint: "branch-delete propose is only accepted on the broker admin socket or trusted localhost"}, "untrusted caller")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		p.deny(w, &Denial{Code: CodeMethodNotAllowed, Hint: "branch-delete propose requires POST"}, "method="+r.Method)
		return
	}
	var req proposeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		p.deny(w, &Denial{Code: CodeBadRequest, Hint: "branch-delete propose requires one small JSON object"}, "decode")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		p.deny(w, &Denial{Code: CodeBadRequest, Hint: "branch-delete propose accepts exactly one JSON object"}, "trailing")
		return
	}
	if !branchdelete.Enabled(p.getenv) {
		p.deny(w, &Denial{Code: CodeDeleteDenied, Hint: branchdelete.EnvEnabled + " is off (default); refusing before touching upstream"},
			"kill-switch=off")
		return
	}
	if len(req.Candidates) == 0 {
		p.deny(w, &Denial{Code: CodeBadRequest, Hint: "candidates[] is required"}, "empty")
		return
	}
	if len(req.Candidates) > maxProposeCandidates {
		p.deny(w, &Denial{Code: CodeBadRequest, Hint: fmt.Sprintf("at most %d candidates per proposal", maxProposeCandidates)}, "too-many")
		return
	}

	canonicalRepo, repoRef, err := normalizeDeleteMergedRepo(req.Repo)
	if err != nil {
		p.deny(w, &Denial{Code: CodeBadRequest, Hint: "repo must be an exact owner/repo or owner/repo.git binding"}, "repo")
		return
	}
	entryName, ok := p.whitelist[canonicalRepo]
	if !ok {
		p.deny(w, &Denial{Code: CodeRepoNotAllowed, Hint: "repository is not in the branch-delete propose whitelist"}, "repo="+repoRef)
		return
	}
	entry, ok := p.entries[entryName]
	if !ok || (entry.Kind != "" && entry.Kind != KindGit) {
		p.deny(w, &Denial{Code: CodeEntryNotAllowed, Entry: entryName, Hint: "configured git entry for the whitelisted repository is unavailable"}, "entry="+entryName)
		return
	}

	targetRef := branchdelete.BranchRef(req.Target)
	if targetRef == "refs/heads/" || !validBranchRefName(strings.TrimPrefix(targetRef, "refs/heads/")) {
		p.deny(w, &Denial{Code: CodeBadRequest, Hint: "target must be a valid branch under refs/heads/"}, "target="+targetRef)
		return
	}

	seen := map[string]bool{}
	inputs := make([]branchdelete.CandidateInput, 0, len(req.Candidates))
	headRef := map[string]string{}
	for _, c := range req.Candidates {
		ref := branchdelete.BranchRef(c.Branch)
		branch := strings.TrimPrefix(ref, "refs/heads/")
		if ref == "refs/heads/" || !validBranchRefName(branch) {
			p.deny(w, &Denial{Code: CodeBadRequest, Scope: ref, Hint: "candidate branch name is not a valid git branch name"}, "candidate="+c.Branch)
			return
		}
		if seen[ref] {
			p.deny(w, &Denial{Code: CodeBadRequest, Scope: ref, Hint: "duplicate candidate ref"}, "duplicate="+ref)
			return
		}
		seen[ref] = true
		expected := strings.TrimSpace(c.ExpectedHead)
		if expected == "" || isZeroOID(expected) || !isHexOID(expected) {
			p.deny(w, &Denial{Code: CodeBadRequest, Scope: ref, Hint: "candidate expected_head must be a non-zero object id"}, "candidate="+ref)
			return
		}
		inputs = append(inputs, branchdelete.CandidateInput{Branch: branch, ExpectedHead: expected})
		headRef[strings.ToLower(expected)] = ref
	}

	if p.git == nil || p.git.gitBin == "" {
		p.deny(w, &Denial{Code: CodeUpstreamError, Hint: "git binary unavailable"}, "git")
		return
	}
	ctx := r.Context()
	mirror, err := os.MkdirTemp("", "cred-broker-propose-branch-*")
	if err != nil {
		p.deny(w, &Denial{Code: CodeUpstreamError, Hint: "cannot create the verification mirror"}, "mirror")
		return
	}
	defer os.RemoveAll(mirror)
	if _, err := p.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil, "init", "--bare", "-q"); err != nil {
		p.deny(w, &Denial{Code: CodeUpstreamError, Hint: "cannot initialize the verification mirror"}, "mirror-init")
		return
	}
	upstream, env, dny := deleteMergedGitEnv(entry, repoRef)
	if dny != nil {
		p.deny(w, dny, "entry-env")
		return
	}

	// One ls-remote supplies every live head. A failure is UNKNOWN: no
	// candidate is judged from a partial or guessed view.
	heads, err := p.git.remoteHeadsDetailed(ctx, mirror, env, upstream)
	if err != nil {
		p.deny(w, &Denial{Code: CodeUpstreamError, Hint: "cannot read the upstream refs"}, "ls-remote")
		return
	}
	live := make(map[string]string, len(heads))
	for _, h := range heads {
		live[h.ref] = h.oid
	}
	targetHead := live[targetRef]
	if targetHead == "" {
		p.deny(w, &Denial{Code: CodeDeleteDenied, Scope: targetRef, Hint: "target ref is not advertised upstream; cannot prove ancestry"}, "target-missing="+targetRef)
		return
	}
	for i := range inputs {
		inputs[i].LiveHead = live[branchdelete.BranchRef(inputs[i].Branch)]
	}

	fetchDir := mirror
	if cache := p.git.cacheRepo(ctx, upstream); cache != "" {
		if err := appendAlternate(mirror, filepath.Join(cache, "objects")); err == nil {
			fetchDir = cache
		}
	}
	if !p.git.fetchSingleRefAt(ctx, mirror, fetchDir, env, upstream, targetRef, targetHead, "refs/propose-branch/target", commitOnlyFetchVariants()) {
		p.deny(w, &Denial{Code: CodeUpstreamError, Scope: targetRef, Hint: "cannot fetch the target head for ancestry"}, "fetch-target")
		return
	}

	// Comparisons are cached by candidate head in BuildManifest, so equal-head
	// branches cost exactly one fetch+rev-list pair.
	compare := func(target, candidate string) (int, int, error) {
		ref := headRef[strings.ToLower(candidate)]
		if ref == "" {
			return 0, 0, fmt.Errorf("no ref for head %s", candidate)
		}
		if !p.git.fetchSingleRefAt(ctx, mirror, fetchDir, env, upstream, ref, candidate, "refs/propose-branch/candidate", commitOnlyFetchVariants()) {
			return 0, 0, fmt.Errorf("cannot fetch candidate %s", ref)
		}
		out, err := p.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil,
			"rev-list", "--left-right", "--count", target+"..."+candidate)
		if err != nil {
			return 0, 0, fmt.Errorf("rev-list %s", ref)
		}
		var behind, ahead int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "%d %d", &behind, &ahead); err != nil {
			return 0, 0, fmt.Errorf("rev-list output for %s", ref)
		}
		return ahead, behind, nil
	}

	events := map[string]branchdelete.EventState{}
	if reader, ok := p.store.(interface {
		LatestEvents(context.Context, string) (map[string]branchdelete.EventState, error)
	}); ok {
		events, err = reader.LatestEvents(ctx, repoRef)
		if err != nil {
			p.deny(w, &Denial{Code: CodeUpstreamError, Scope: targetRef, Hint: "branch event history unavailable; refusing to judge recreates blindly"}, "latest-events")
			return
		}
	}
	manifest := branchdelete.BuildManifest(branchdelete.Options{
		Repo:       repoRef,
		TargetRef:  targetRef,
		TargetHead: targetHead,
		Remote:     "origin",
		Now:        p.now().UTC(),
		Events:     events,
		Compare:    compare,
	}, inputs)
	manifest.KillSwitch = true

	if p.store != nil {
		if err := p.store.SaveManifest(ctx, manifest); err != nil {
			p.deny(w, &Denial{Code: CodeUpstreamError, Scope: targetRef, Hint: "manifest store unavailable; refusing to return an unrecorded proposal"}, "manifest-store")
			return
		}
	}
	if p.audit != nil {
		_ = p.audit.Write(Event{
			Actor: "admin", Event: "use.branch-delete-propose", Op: OpProposeBranchDelete,
			Entry: entryName, Repo: repoRef, Scope: targetRef, Ref: targetRef,
			Decision: "allow", Result: "shadow",
			Detail: fmt.Sprintf("manifest=%s candidates=%d deletable=%d held=%d unknown=%d ttl=%s execute=false",
				manifest.ManifestID, len(manifest.Candidates), manifest.Deletable, manifest.Held, manifest.Unknown, branchdelete.DefaultTTL),
		})
	}
	writeJSON(w, http.StatusOK, manifest)
}
