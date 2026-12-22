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

	"github.com/stickland1101/bridge/internal/trunk"
)

const (
	landPath       = "/v1/land"
	OpLand         = "land"
	landPushTimout = 2 * time.Minute
)

// Land denial codes mirror trunk's stable land codes plus the broker's own
// fail-closed refusal classes.
const (
	CodeLandDenied         DenialCode = "land-denied"
	CodeLandDisabled       DenialCode = DenialCode(trunk.CodeLandDisabled)
	CodeTreeMismatch       DenialCode = DenialCode(trunk.CodeTreeMismatch)
	CodeMainAdvanced       DenialCode = DenialCode(trunk.CodeMainAdvanced)
	CodeRepoNotWhitelisted DenialCode = DenialCode(trunk.CodeRepoDenied)
	CodeInvalidOID         DenialCode = DenialCode(trunk.CodeInvalidOID)
	CodePushFailed         DenialCode = DenialCode(trunk.CodePushFailed)
)

// Land is the admin-socket-only trunk lander. It accepts one train_id,
// self-verifies the recorded pipeline train against its GREEN gate_runs tree,
// live main, whitelist and CAS expectation, then delegates the closed-by-default
// shadow/real decision to trunk.DecideLand. Shadow mode never pushes; real
// fast-forward push requires both TRUNK_LAND_ENABLED=1 and TRUNK_LAND_REAL=1.
// Lane capability tokens are never accepted here and the data plane has no
// route to this handler.
type Land struct {
	audit     *AuditLog
	git       *GitRelay
	entries   map[string]Entry
	whitelist map[string]string
	lookup    TrainLookup
	now       func() time.Time
	getenv    func(string) string
}

func newLand(audit *AuditLog, entries map[string]Entry, git *GitRelay) *Land {
	return &Land{
		audit:     audit,
		git:       git,
		entries:   entries,
		whitelist: defaultPromoteRepoWhitelist(),
		lookup:    DefaultTrainLookup(os.Getenv),
		now:       time.Now,
		getenv:    os.Getenv,
	}
}

type landRequest struct {
	TrainID         string `json:"train_id"`
	ExpectedMainSHA string `json:"expected_main_head"`
}

type landResponse struct {
	trunk.LandResult
	Entry         string `json:"entry,omitempty"`
	Op            string `json:"op,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Hint          string `json:"hint,omitempty"`
	Branch        string `json:"branch,omitempty"`
	BranchDeleted bool   `json:"branch_deleted"`
	DeleteDetail  string `json:"delete_detail,omitempty"`
}

type landAuditState struct {
	train        string
	repo         string
	entry        string
	state        string
	mode         string
	action       string
	main         string
	parent       string
	head         string
	tree         string
	pushed       bool
	code         string
	detail       string
	reason       string
	actorVia     string
	remote       string
	eventName    string
	branch       string
	branchDelete bool
	deleteDetail string
}

func (l *Land) getenvOr(key string) string {
	if l.getenv == nil {
		return os.Getenv(key)
	}
	return l.getenv(key)
}

func landNow(l *Land) time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *Land) auditLand(st landAuditState, decision, result string) *Denial {
	ev := Event{
		TS:       landNow(l).UTC().Format(time.RFC3339Nano),
		Actor:    "admin",
		Event:    st.eventName,
		Entry:    st.entry,
		Op:       OpLand,
		Scope:    st.train,
		Decision: decision,
		Code:     st.code,
		Result:   result,
		Repo:     st.repo,
		Ref:      "refs/heads/main",
		Detail: fmt.Sprintf(
			"via=%s mode=%s action=%s train_id=%s state=%s main=%s candidate_parent=%s candidate_head=%s tree=%s pushed=%t branch=%s branch_deleted=%t delete_reason=%s reason=%s",
			nonEmpty(st.actorVia, "admin-socket"), nonEmpty(st.mode, "shadow"), nonEmpty(st.action, "denied"),
			st.train, st.state, st.main, st.parent, st.head, st.tree, st.pushed,
			st.branch, st.branchDelete, st.deleteDetail, st.reason,
		),
	}
	if l.audit != nil {
		if err := l.audit.Write(ev); err != nil {
			return &Denial{Code: CodeAuditDown, Hint: "audit sink unavailable; land fail closed"}
		}
	}
	return nil
}

func (l *Land) deny(w http.ResponseWriter, r *http.Request, st landAuditState, res trunk.LandResult, dny *Denial, writeRow bool) {
	if dny == nil {
		dny = &Denial{Code: CodeLandDenied, Hint: "land denied"}
	}
	st.code = string(dny.Code)
	st.detail = dny.Hint
	st.reason = nonEmpty(st.reason, string(dny.Code))
	st.action = "denied"
	st.pushed = false
	res.OK = false
	res.Eligible = false
	res.Action = "denied"
	res.Code = string(dny.Code)
	res.Detail = dny.Hint
	res.Pushed = false
	res.Repo = nonEmpty(st.repo, res.Repo)
	res.TrainID = nonEmpty(st.train, res.TrainID)
	res.Mode = nonEmpty(st.mode, "shadow")
	if writeRow {
		if auditErr := l.auditLand(st, "deny", "denied"); auditErr != nil && dny.Code != CodeAuditDown {
			dny = auditErr
			st.code = string(dny.Code)
			st.detail = dny.Hint
			res.Code = string(dny.Code)
			res.Detail = dny.Hint
		}
	}
	writeJSON(w, landStatus(dny.Code), landResponse{
		LandResult: res, Entry: st.entry, Op: OpLand, Scope: st.train, Hint: dny.Hint,
		Branch: st.branch, BranchDeleted: st.branchDelete, DeleteDetail: st.deleteDetail,
	})
}

func landStatus(code DenialCode) int {
	switch code {
	case CodeBadRequest:
		return http.StatusBadRequest
	case CodeMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case CodeScopeExceeded, CodeLandDisabled, CodeTrainNotGreen, CodeTreeMismatch,
		CodeRepoNotWhitelisted, CodeInvalidOID, CodeLandDenied, CodeEntryNotAllowed:
		return http.StatusForbidden
	case CodeMainAdvanced:
		return http.StatusConflict
	case CodeAuditDown:
		return http.StatusServiceUnavailable
	case CodeUpstreamError, CodePushFailed:
		return http.StatusBadGateway
	default:
		return http.StatusForbidden
	}
}

func writeLandJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (l *Land) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	st := landAuditState{actorVia: "admin-socket", remote: r.RemoteAddr, eventName: "use.land", mode: "shadow"}
	var res trunk.LandResult
	if !trustedDeleteMergedCaller(r.RemoteAddr) {
		l.deny(w, r, st, res, &Denial{Code: CodeScopeExceeded,
			Hint: "land is only accepted on the broker admin socket or trusted localhost"}, true)
		return
	}
	// Land is an admin-socket operation: a lane capability token is never an
	// admin credential. Reject any Authorization header even on trusted
	// loopback so a stolen lane token can never land main.
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		l.deny(w, r, st, res, &Denial{Code: CodeScopeExceeded,
			Hint: "land is admin-socket only and does not accept capability tokens"}, true)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		l.deny(w, r, st, res, &Denial{Code: CodeMethodNotAllowed, Hint: "land requires POST"}, true)
		return
	}
	var req landRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		l.deny(w, r, st, res, &Denial{Code: CodeBadRequest, Hint: "land requires one small JSON object with train_id"}, true)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		l.deny(w, r, st, res, &Denial{Code: CodeBadRequest, Hint: "land accepts exactly one JSON object"}, true)
		return
	}
	st.train = strings.TrimSpace(req.TrainID)
	if st.train == "" {
		l.deny(w, r, st, res, &Denial{Code: CodeBadRequest, Hint: "land accepts train_id only and it must be non-empty"}, true)
		return
	}
	// Closed-by-default kill switch is checked before any DB/upstream access.
	if !truthyEnv(l.getenvOr(trunk.EnvTrunkLandEnabled)) {
		st.reason = "land-disabled"
		l.deny(w, r, st, res, &Denial{Code: CodeLandDisabled,
			Hint: trunk.EnvTrunkLandEnabled + " is off (default denied-closed); refusing to land"}, true)
		return
	}
	if l.lookup == nil {
		l.deny(w, r, st, res, &Denial{Code: CodeLandDenied, Hint: "trains table lookup is not wired; refusing to land an unknown train"}, true)
		return
	}
	train, err := l.lookup(r.Context(), st.train)
	if err != nil {
		if errors.Is(err, ErrTrainNotFound) {
			l.deny(w, r, st, res, &Denial{Code: CodeLandDenied, Hint: "train_id lookup failed in trains table; fail closed"}, true)
		} else {
			l.deny(w, r, st, res, &Denial{Code: CodeLandDenied, Hint: "train_id lookup failed in trains table; fail closed"}, true)
		}
		return
	}
	st.state = train.State
	st.main = ""
	st.parent = firstTrainValue(train.CandidateParentSHA, train.CandidateParent, train.GateCandidateParentSHA, train.GateParent)
	st.head = firstTrainValue(train.CandidateHeadSHA, train.CandidateHead, train.GateCandidateHeadSHA, train.GateHead)
	st.tree = firstTrainValue(train.TreeHash, train.CandidateTreeHash, train.CandidateTree, train.GateTreeHash, train.GateTree)
	canonicalRepo, repoRef, repoErr := normalizeDeleteMergedRepo(train.Repo)
	if repoErr != nil {
		l.deny(w, r, st, res, &Denial{Code: CodeLandDenied, Hint: "train repo is not a valid owner/name repository"}, true)
		return
	}
	st.repo = repoRef
	res = trunk.LandResult{
		Repo: repoRef, TrainID: st.train, Main: "", CandidateParent: st.parent,
		CandidateHead: st.head, TreeHash: st.tree, Verdict: trunk.VerdictGreen, Mode: "shadow",
	}

	entry, ok := l.whitelist[canonicalRepo]
	if !ok {
		st.reason = "repo-not-whitelisted"
		l.deny(w, r, st, res, &Denial{Code: CodeRepoNotWhitelisted,
			Hint: "repo " + canonicalRepo + " is not whitelisted for trunk land"}, true)
		return
	}
	st.entry = entry
	upstream, authEnv, dny := l.landAuthEnv(entry, repoRef)
	if dny != nil {
		st.reason = string(dny.Code)
		l.deny(w, r, st, res, dny, true)
		return
	}

	// Self-verify the pipeline train: GREEN state + GREEN gate verdict +
	// matching recorded/gate candidate coordinates.
	if !strings.EqualFold(strings.TrimSpace(train.State), "GREEN") {
		st.reason = "train-not-green"
		l.deny(w, r, st, res, &Denial{Code: CodeTrainNotGreen,
			Hint: "train is not GREEN; refusing to land"}, true)
		return
	}
	gateVerdict := strings.ToUpper(strings.TrimSpace(firstTrainValue(train.GateVerdict, train.Verdict)))
	if gateVerdict != "" && gateVerdict != string(trunk.VerdictGreen) {
		st.reason = "train-not-green"
		l.deny(w, r, st, res, &Denial{Code: CodeTrainNotGreen,
			Hint: "latest gate verdict is not GREEN; refusing to land"}, true)
		return
	}
	trainParent := firstTrainValue(train.CandidateParentSHA, train.CandidateParent)
	gateParent := firstTrainValue(train.GateCandidateParentSHA, train.GateParent)
	trainHead := firstTrainValue(train.CandidateHeadSHA, train.CandidateHead)
	gateHead := firstTrainValue(train.GateCandidateHeadSHA, train.GateHead)
	trainTree := firstTrainValue(train.TreeHash, train.CandidateTreeHash, train.CandidateTree)
	gateTree := firstTrainValue(train.GateTreeHash, train.GateTree)
	if trainParent != "" && gateParent != "" && trainParent != gateParent {
		st.reason = "main-advanced"
		l.deny(w, r, st, res, &Denial{Code: CodeMainAdvanced,
			Hint: "recorded candidate parent does not match the GREEN gate run"}, true)
		return
	}
	if trainHead != "" && gateHead != "" && trainHead != gateHead {
		st.reason = "tree-mismatch"
		l.deny(w, r, st, res, &Denial{Code: CodeTreeMismatch,
			Hint: "recorded candidate head does not match the GREEN gate run"}, true)
		return
	}
	if trainTree != "" && gateTree != "" && trainTree != gateTree {
		st.reason = "tree-mismatch"
		l.deny(w, r, st, res, &Denial{Code: CodeTreeMismatch,
			Hint: "recorded candidate tree does not match the GREEN gate run"}, true)
		return
	}
	candParent := st.parent
	candHead := st.head
	candTree := st.tree
	testedTree := firstTrainValue(train.TestedTreeHash, train.TestedTree, gateTree)
	if candParent == "" || candHead == "" || candTree == "" {
		st.reason = "tree-mismatch"
		l.deny(w, r, st, res, &Denial{Code: CodeTreeMismatch,
			Hint: "train is missing candidate parent/head/tree coordinates; unverified tree rejected"}, true)
		return
	}
	res.CandidateParent, res.CandidateHead, res.TreeHash = candParent, candHead, candTree

	if l.git == nil {
		l.deny(w, r, st, res, &Denial{Code: CodeUpstreamError, Hint: "git relay unavailable for land"}, true)
		return
	}
	mirror, err := os.MkdirTemp("", "cred-broker-land-*")
	if err != nil {
		l.deny(w, r, st, res, &Denial{Code: CodeUpstreamError, Hint: "cannot create land verification dir"}, true)
		return
	}
	defer os.RemoveAll(mirror)
	if _, err := l.git.runGitTimeout(r.Context(), ancestryLocalTimeout, mirror, nil, nil, "init", "--bare", "-q"); err != nil {
		l.deny(w, r, st, res, &Denial{Code: CodeUpstreamError, Hint: "cannot initialize land verification repo"}, true)
		return
	}
	liveMain, err := l.git.remoteTip(r.Context(), mirror, authEnv, upstream, "refs/heads/main")
	if err != nil {
		l.deny(w, r, st, res, &Denial{Code: CodeUpstreamError, Hint: "cannot read live main before land"}, true)
		return
	}
	st.main = liveMain
	res.Main = liveMain

	pushFn := func(ctx context.Context, repo, ref, oldSHA, newSHA string) error {
		if repo != canonicalRepo || ref != "refs/heads/main" {
			return fmt.Errorf("land push only allows %s refs/heads/main", canonicalRepo)
		}
		if !isHexOID(oldSHA) || !isHexOID(newSHA) || oldSHA == newSHA {
			return fmt.Errorf("invalid land push coordinates")
		}
		// Make candidate objects available locally. Prefer the shared cache
		// mirror and fetch the exact OIDs from upstream when missing.
		fetchDir := mirror
		if l.git != nil {
			if cache := l.git.cacheRepo(ctx, upstream); cache != "" {
				if err := appendAlternate(mirror, filepath.Join(cache, "objects")); err == nil {
					fetchDir = cache
				}
			}
		}
		_ = l.git.fetchOIDs(ctx, mirror, fetchDir, authEnv, upstream, []string{oldSHA, newSHA})
		if !l.git.objectPresent(ctx, mirror, oldSHA) {
			_ = l.git.fetchSingleRefAt(ctx, mirror, fetchDir, authEnv, upstream, "refs/heads/main", oldSHA, "refs/land/old", commitOnlyFetchVariants())
		}
		if !l.git.objectPresent(ctx, mirror, oldSHA) {
			return fmt.Errorf("live main object %s is not available", oldSHA)
		}
		if !l.git.objectPresent(ctx, mirror, newSHA) {
			return fmt.Errorf("candidate head object %s is not available upstream", newSHA)
		}
		// Fetch the candidate's full commit/tree/blobs into a FRESH bare repo.
		// Fetching into the shared cache would skip trees/blobs whenever the
		// commit object was already present from a commit-only (tree:0) fetch.
		fullDir, err := os.MkdirTemp("", "cred-broker-land-cand-*")
		if err != nil {
			return fmt.Errorf("cannot create candidate fetch dir: %w", err)
		}
		defer os.RemoveAll(fullDir)
		if _, err := l.git.runGitTimeout(ctx, ancestryLocalTimeout, fullDir, nil, nil, "init", "--bare", "-q"); err != nil {
			return fmt.Errorf("cannot init candidate fetch dir: %w", err)
		}
		fetched := false
		if _, err := l.git.runGitTimeout(ctx, ancestryFetchTimeout, fullDir, authEnv, nil,
			"fetch", "-q", "--no-tags", upstream, newSHA); err == nil {
			fetched = true
		}
		if !fetched {
			if heads, err := l.git.remoteHeadsDetailed(ctx, mirror, authEnv, upstream); err == nil {
				for _, h := range heads {
					if h.oid != newSHA {
						continue
					}
					if _, err := l.git.runGitTimeout(ctx, ancestryFetchTimeout, fullDir, authEnv, nil,
						"fetch", "-q", "--no-tags", upstream, "+"+h.ref+":refs/land/candidate"); err == nil {
						fetched = true
						break
					}
				}
			}
		}
		if !fetched {
			return fmt.Errorf("candidate commit %s is not fetchable from upstream", newSHA)
		}
		if err := appendAlternate(mirror, filepath.Join(fullDir, "objects")); err != nil {
			return fmt.Errorf("cannot link candidate objects: %w", err)
		}
		treeOut, err := l.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil, "rev-parse", newSHA+"^{tree}")
		if err != nil {
			return fmt.Errorf("cannot resolve candidate tree: %w", err)
		}
		if gotTree := strings.TrimSpace(string(treeOut)); gotTree != candTree {
			return fmt.Errorf("candidate tree %s does not match GREEN tree %s", gotTree, candTree)
		}
		if _, err := l.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil,
			"merge-base", "--is-ancestor", oldSHA, newSHA); err != nil {
			return fmt.Errorf("candidate %s is not a fast-forward of live main %s", newSHA, oldSHA)
		}
		parentsOut, err := l.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil,
			"rev-list", "--parents", "-n", "1", newSHA)
		if err != nil {
			return fmt.Errorf("cannot inspect candidate parent: %w", err)
		}
		fields := strings.Fields(string(parentsOut))
		if len(fields) < 2 || fields[1] != oldSHA {
			return fmt.Errorf("candidate parent does not equal live main %s", oldSHA)
		}
		// Fetch the candidate head into a local ref and push only that exact
		// commit to main with an explicit force-with-lease CAS. Never push a
		// branch name, never touch beta, and never allow non-fast-forward.
		if _, err := l.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil,
			"update-ref", "refs/land/candidate", newSHA); err != nil {
			return fmt.Errorf("cannot stage candidate ref: %w", err)
		}
		if _, err := l.git.runGitTimeout(ctx, landPushTimout, mirror, authEnv, nil,
			"push", "--porcelain", "--no-follow-tags", "--force-with-lease=refs/heads/main:"+oldSHA,
			upstream, newSHA+":refs/heads/main"); err != nil {
			return fmt.Errorf("upstream rejected fast-forward land push: %w", err)
		}
		after, err := l.git.remoteTip(ctx, mirror, authEnv, upstream, "refs/heads/main")
		if err != nil {
			return fmt.Errorf("cannot verify main after land push: %w", err)
		}
		if after != newSHA {
			return fmt.Errorf("main after land push is %s, expected %s", after, newSHA)
		}
		return nil
	}

	landReq := trunk.LandRequest{
		Repo: canonicalRepo, TrainID: st.train,
		Candidate: trunk.Candidate{
			ParentSHA: candParent, HeadSHA: candHead, TreeHash: candTree,
		},
		TestedTreeHash:   testedTree,
		Verdict:          trunk.VerdictGreen,
		LiveMainHead:     liveMain,
		ExpectedMainHead: strings.TrimSpace(req.ExpectedMainSHA),
		Whitelist:        map[string]string{canonicalRepo: entry},
		Env: map[string]string{
			trunk.EnvTrunkLandEnabled: l.getenvOr(trunk.EnvTrunkLandEnabled),
			trunk.EnvTrunkLandReal:    l.getenvOr(trunk.EnvTrunkLandReal),
		},
	}
	res, err = trunk.DecideLand(r.Context(), landReq, pushFn)
	if err != nil && res.Code != string(trunk.CodePushFailed) {
		st.code = string(CodeLandDenied)
		st.detail = err.Error()
		st.reason = "decision-error"
		res.Repo = repoRef
		res.TrainID = st.train
		res.Main = liveMain
		res.CandidateParent, res.CandidateHead, res.TreeHash = candParent, candHead, candTree
		l.deny(w, r, st, res, &Denial{Code: CodeLandDenied, Hint: "land decision failed closed"}, true)
		return
	}
	res.Repo = repoRef
	res.TrainID = st.train
	res.Main = liveMain
	res.CandidateParent, res.CandidateHead, res.TreeHash = candParent, candHead, candTree
	st.mode = nonEmpty(res.Mode, "shadow")
	st.action = nonEmpty(res.Action, "denied")
	st.pushed = res.Pushed
	if !res.OK || res.Code != "" {
		denyCode := DenialCode(res.Code)
		denyHint := nonEmpty(res.Detail, "land denied")
		// Classify the broker's own pre-push ancestry/CAS/tree checks into the
		// stable land denial codes so FF-invalid and tree-mismatch fixtures see
		// 409 main-advanced / 403 tree-mismatch rather than a generic 502.
		if res.Code == string(trunk.CodePushFailed) {
			msg := res.Detail
			if err != nil {
				msg += " " + err.Error()
			}
			lower := strings.ToLower(msg)
			switch {
			case strings.Contains(lower, "fast-forward") || strings.Contains(lower, "parent does not equal") ||
				strings.Contains(lower, "invalid land push coordinates") || strings.Contains(lower, "force-with-lease") ||
				strings.Contains(lower, "upstream rejected"):
				denyCode = CodeMainAdvanced
				denyHint = "candidate is not a fast-forward of live main"
			case strings.Contains(lower, "tree") && strings.Contains(lower, "does not match"):
				denyCode = CodeTreeMismatch
				denyHint = "candidate tree does not match the GREEN tested tree"
			}
		}
		st.reason = string(denyCode)
		st.code = string(denyCode)
		st.detail = denyHint
		res.Code = string(denyCode)
		res.Detail = denyHint
		l.deny(w, r, st, res, &Denial{Code: denyCode, Hint: denyHint}, true)
		return
	}
	st.branch = strings.TrimSpace(train.Branch)
	if res.Pushed {
		st.reason = "landed"
		if st.branch != "" {
			expectedBranchHead := strings.TrimSpace(train.HeadSHA)
			if expectedBranchHead == candHead {
				expectedBranchHead = ""
			}
			st.branchDelete, st.deleteDetail = l.deleteBranchAfterLand(r.Context(), mirror, upstream, authEnv, train.Branch, expectedBranchHead)
		}
		if auditErr := l.auditLand(st, "allow", "pushed"); auditErr != nil {
			l.deny(w, r, st, res, auditErr, false)
			return
		}
	} else {
		st.reason = nonEmpty(res.Action, "would-land")
		if auditErr := l.auditLand(st, "would-land", nonEmpty(res.Action, "would-land")); auditErr != nil {
			l.deny(w, r, st, res, auditErr, false)
			return
		}
	}
	writeLandJSON(w, http.StatusOK, landResponse{
		LandResult: res, Entry: st.entry, Op: OpLand, Scope: st.train,
		Branch: st.branch, BranchDeleted: st.branchDelete, DeleteDetail: st.deleteDetail,
	})
}

// landAuthEnv mirrors delete-merged's outbound git auth construction: Basic
// auth is injected only into the child git process environment via
// http.extraHeader; the credential never appears in audit, response or logs.
func (l *Land) landAuthEnv(entryName, repoRef string) (string, []string, *Denial) {
	entry, ok := l.entries[entryName]
	if !ok || (entry.Kind != "" && entry.Kind != KindGit) {
		return "", nil, &Denial{Code: CodeEntryNotAllowed, Entry: entryName,
			Hint: "configured git entry for the whitelisted repository is unavailable"}
	}
	upstream, env, dny := deleteMergedGitEnv(entry, repoRef)
	if dny != nil {
		return "", nil, &Denial{Code: CodeUpstreamError, Hint: "upstream credential unavailable"}
	}
	return upstream, env, nil
}

// deleteBranchAfterLand removes the landed train's source branch only after a
// successful real FF main push. It is intentionally narrow: only fix/* and
// feat/* refs, never protected names, and only when the live branch tip still
// equals the recorded train head. It uses an explicit force-with-lease CAS so a
// concurrently advanced branch is never deleted. The existing delete-merged
// endpoint and its ancestry proof are untouched.
func (l *Land) deleteBranchAfterLand(ctx context.Context, mirror, upstream string, env []string, rawBranch, recordedHead string) (bool, string) {
	branch := strings.TrimSpace(rawBranch)
	if branch == "" {
		return false, "no-branch"
	}
	ref := branch
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	if !strings.HasPrefix(ref, "refs/heads/") || !deletableSourceRef(ref) || protectedDelete(ref) {
		return false, "protected-or-non-source-ref"
	}
	tip, err := l.git.remoteTip(ctx, mirror, env, upstream, ref)
	if err != nil {
		return false, "branch-tip-read-failed"
	}
	if tip == "" {
		return false, "branch-already-absent"
	}
	if recordedHead = strings.TrimSpace(recordedHead); recordedHead != "" && tip != recordedHead {
		return false, "branch-head-mismatch"
	}
	if _, err := l.git.runGitTimeout(ctx, landPushTimout, mirror, env, nil,
		"push", "--porcelain", "--no-follow-tags", "--force-with-lease="+ref+":"+tip,
		upstream, ":"+ref); err != nil {
		return false, "branch-delete-rejected"
	}
	after, err := l.git.remoteTip(ctx, mirror, env, upstream, ref)
	if err != nil {
		return false, "branch-delete-verify-failed"
	}
	if after != "" {
		return false, "branch-still-present"
	}
	return true, ""
}

func truthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
