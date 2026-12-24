package credbroker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// EnvDeleteMerged is the operator escape hatch for the trusted delete-merged
// endpoint. Per the 2026-12-22 approval the switch defaults to on; setting it
// to off/0/false/no/disabled makes every request fail closed before any
// upstream read or mutation.
const EnvDeleteMerged = "BRIDGE_CRED_DELETE_MERGED"

// EnvBranchDeleteTrue is the second, independent switch for the real delete.
// It is default OFF. The execute endpoint still evaluates and audits every
// gate, but on the enforce path it refuses to mutate an upstream ref until an
// operator explicitly turns this switch on. It never weakens a gate: shadow
// stays shadow, and an in-flight lane or an open PR is still denied.
const EnvBranchDeleteTrue = "BRIDGE_CRED_BRANCH_DELETE_TRUE"

const (
	deleteMergedPath = "/v1/delete-merged"
	// proposeDeletePath is the read-only shadow of deleteMergedPath: it runs
	// the same gates and ancestry proof but never mutates an upstream ref.
	proposeDeletePath   = "/v1/delete-merged/propose"
	OpDeleteMerged      = "delete-merged"
	OpProposeDelete     = "propose-delete"
	deleteMergedBackoff = 15 * time.Second
)

// deleteMergedGrade is the stable classification shared by the propose shadow
// and the execute path. It is deliberately coarse: one grade per decision the
// caller can act on, and "unknown" is never collapsed into a pass.
type deleteMergedGrade string

const (
	deleteGradeEligible      deleteMergedGrade = "eligible"
	deleteGradeAlreadyAbsent deleteMergedGrade = "already-absent"
	deleteGradeStaleHead     deleteMergedGrade = "stale-head"
	deleteGradeNotMerged     deleteMergedGrade = "not-merged"
	deleteGradeProtected     deleteMergedGrade = "protected"
	deleteGradeRefused       deleteMergedGrade = "refused"
	deleteGradeUnknown       deleteMergedGrade = "unknown"
)

// deleteMergedRepoWhitelist is the v1 allowlist. The key is the canonical
// lower-case owner/repo binding; the value is the broker git entry that holds
// the credential reference. Other repositories are denied even if a usable
// git entry exists for them.
func defaultDeleteMergedRepoWhitelist() map[string]string {
	return map[string]string{
		"stickland1101/bridge": "git/github",
	}
}

// DeleteMerged is the broker-internal trusted deletion endpoint mounted on the
// admin unix socket. It never issues or consumes a capability token: the
// request itself is trusted because only the 0600 root-owned admin socket (or
// loopback in tests) reaches this handler. The caller supplies only the
// repository, the fix/feat source branch, and the registered/passed head OID;
// the broker independently reads the live refs and proves ancestry before it
// writes an allow-audit row and performs exactly one non-forced ref deletion.
//
// Batch 0 has no trains table, so auto mode always denies fail-closed. Manual
// mode is the only deletion path until batch 1 wires change_id/train_id into
// the trains/changes tables; those request fields are already parsed so the
// batch-1 handoff keeps the same trusted endpoint.
type DeleteMerged struct {
	audit     *AuditLog
	entries   map[string]Entry
	git       *GitRelay
	whitelist map[string]string
	now       func() time.Time
	getenv    func(string) string
	// trains resolves train_id in auto mode from the pipeline trains table.
	// Fixtures inject a fake lookup; production reads BRIDGE_DB read-only.
	trains TrainLookup
	// openPR / inFlight are the six-gate use facts. Fixtures inject fakes;
	// production reads the existing changes/lanes tables in BRIDGE_DB
	// read-only (no schema change).
	openPR   branchDeleteLookup
	inFlight branchDeleteLookup

	backoffMu sync.Mutex
	backoffTo map[string]time.Time
}

func newDeleteMerged(audit *AuditLog, entries map[string]Entry, git *GitRelay) *DeleteMerged {
	return &DeleteMerged{
		audit:     audit,
		entries:   entries,
		git:       git,
		whitelist: defaultDeleteMergedRepoWhitelist(),
		now:       time.Now,
		getenv:    os.Getenv,
		trains:    DefaultTrainLookup(os.Getenv),
		openPR:    defaultBranchDeletePRLookup(os.Getenv),
		inFlight:  defaultBranchDeleteInFlightLookup(os.Getenv),
		backoffTo: map[string]time.Time{},
	}
}

type deleteMergedRequest struct {
	// Mode is "manual" in batch 0. Empty or "auto" is the future trains-table
	// path and therefore fails closed here because no trains table exists.
	Mode string `json:"mode,omitempty"`
	// Repo is the exact owner/repo (optional .git suffix) binding.
	Repo string `json:"repo,omitempty"`
	// Ref is refs/heads/<branch>; Branch is accepted as the bare branch form.
	// Supplying both is rejected.
	Ref    string `json:"ref,omitempty"`
	Branch string `json:"branch,omitempty"`
	// ExpectedHead is the registered/passed head OID. It is mandatory in
	// manual mode; missing/invalid is an UNKNOWN and fails closed.
	ExpectedHead string `json:"expected_head,omitempty"`
	// Batch-1 auto inputs. Present in the schema now so the endpoint contract
	// does not have to change when trains lands, but batch 0 denies them.
	ChangeID string `json:"change_id,omitempty"`
	TrainID  string `json:"train_id,omitempty"`
}

type deleteMergedResponse struct {
	OK             bool   `json:"ok"`
	Mode           string `json:"mode"`
	Repo           string `json:"repo,omitempty"`
	Ref            string `json:"ref,omitempty"`
	Deleted        bool   `json:"deleted"`
	AlreadyDeleted bool   `json:"already_deleted,omitempty"`
	Head           string `json:"head,omitempty"`
	ExpectedHead   string `json:"expected_head,omitempty"`
	AncestorOf     string `json:"ancestor_of,omitempty"`
	MergeBase      string `json:"merge_base,omitempty"`
}

// deleteMergedAuditState is the sanitized scalar evidence carried in the
// audit detail. Credential values and request headers are never part of it.
// proposeDeleteResponse is the shadow verdict. Grade is the same
// classification the execute path reaches; would_delete is true only for
// grade=eligible, so a caller can never read "unknown" as a pass.
type proposeDeleteResponse struct {
	OK           bool    `json:"ok"`
	Propose      bool    `json:"propose"`
	Grade        string  `json:"grade"`
	WouldDelete  bool    `json:"would_delete"`
	Mode         string  `json:"mode,omitempty"`
	Repo         string  `json:"repo,omitempty"`
	Ref          string  `json:"ref,omitempty"`
	Head         string  `json:"head,omitempty"`
	ExpectedHead string  `json:"expected_head,omitempty"`
	AncestorOf   string  `json:"ancestor_of,omitempty"`
	MergeBase    string  `json:"merge_base,omitempty"`
	Code         string  `json:"code,omitempty"`
	Entry        string  `json:"entry,omitempty"`
	Op           string  `json:"op,omitempty"`
	Scope        string  `json:"scope,omitempty"`
	Hint         string  `json:"hint,omitempty"`
	RetryAfterS  float64 `json:"retry_after_s,omitempty"`
}

type deleteMergedAuditState struct {
	entry      string
	mode       string
	repo       string
	ref        string
	head       string
	expected   string
	ancestry   string
	result     string
	reason     string
	actorVia   string
	requestID  string
	changeID   string
	trainID    string
	remoteAddr string
	// grade is the coarse decision classification carried into the response
	// and audit detail. propose/op/event keep the shadow row distinct from a
	// real delete row.
	grade string
	// post is the post-delete ls-remote observation ("absent" only after a
	// fresh read). It is set on the verified row, never on the pre-delete row.
	post string
	// gate carries the six-gate verdict detail (mode, per-gate verdicts,
	// overall, unique commit count) when the gate ran.
	gate    string
	propose bool
	op      string
	event   string
}

func (d *DeleteMerged) auditEvent(decision string, code DenialCode, st deleteMergedAuditState) Event {
	detail := fmt.Sprintf("via=%s mode=%s branch=%s head=%s expected=%s ancestry=%s result=%s reason=%s",
		nonEmpty(st.actorVia, "admin-socket"), nonEmpty(st.mode, "auto"),
		nonEmpty(st.ref, "none"), nonEmpty(st.head, "unknown"),
		nonEmpty(st.expected, "none"), nonEmpty(st.ancestry, "not-checked"),
		nonEmpty(st.result, "denied"), nonEmpty(st.reason, "none"))
	if st.changeID != "" {
		detail += " change_id=" + st.changeID
	}
	if st.trainID != "" {
		detail += " train_id=" + st.trainID
	}
	if st.grade != "" {
		detail += " grade=" + st.grade
	}
	if st.post != "" {
		detail += " post=" + st.post
	}
	if st.gate != "" {
		detail += " gate=" + st.gate
	}
	return Event{
		TS:       d.now().UTC().Format(time.RFC3339Nano),
		Actor:    "admin",
		Event:    nonEmpty(st.event, "use.delete-merged"),
		Entry:    st.entry,
		Op:       nonEmpty(st.op, OpDeleteMerged),
		Scope:    st.ref,
		Repo:     st.repo,
		Ref:      st.ref,
		Decision: decision,
		Code:     string(code),
		Result:   nonEmpty(st.result, decision),
		Detail:   detail,
	}
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func deleteMergedSwitchOn(getenv func(string) string) bool {
	v := strings.ToLower(strings.TrimSpace(getenv(EnvDeleteMerged)))
	switch v {
	case "off", "0", "false", "no", "disabled":
		return false
	default:
		return true
	}
}

// branchDeleteTrueSwitchOn reports whether the real delete is explicitly
// armed. Unset, empty, false/0/no/off/disabled and any unrecognized value all
// stay OFF: a typo can never arm a deletion.
func branchDeleteTrueSwitchOn(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv(EnvBranchDeleteTrue))) {
	case "1", "true", "yes", "on", "execute":
		return true
	default:
		return false
	}
}

// trustedDeleteMergedCaller enforces the admin-socket/localhost trust boundary
// even though the handler is only mounted on AdminHandler: a unix socket has
// an "@" (or path-like) remote address, and loopback tests/operators are
// accepted. Anything else fails closed.
func trustedDeleteMergedCaller(remoteAddr string) bool {
	remote := strings.TrimSpace(remoteAddr)
	if remote == "" || remote == "@" || strings.HasPrefix(remote, "@") || strings.HasPrefix(remote, "/") {
		return true
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (d *DeleteMerged) deny(w http.ResponseWriter, r *http.Request, st deleteMergedAuditState, dny *Denial, writeRow bool) {
	if dny.Op == "" {
		dny.Op = nonEmpty(st.op, OpDeleteMerged)
	}
	if dny.Entry == "" {
		dny.Entry = st.entry
	}
	if dny.Scope == "" {
		dny.Scope = st.ref
	}
	if writeRow {
		if st.result == "" {
			st.result = "denied"
		}
		if st.reason == "" {
			st.reason = string(dny.Code)
		}
		st.remoteAddr = ""
		decision := "deny"
		if st.propose {
			// A propose row is never mistaken for a real delete decision.
			decision = "propose"
		}
		_ = d.audit.Write(d.auditEvent(decision, dny.Code, st))
	}
	if st.propose {
		d.writeProposeDenial(w, st, dny)
		return
	}
	writeDenial(w, statusFor(dny.Code), dny)
}

// writeProposeDenial returns the same denial coordinates as execute plus the
// shadow grade. It never carries a credential or request header.
func (d *DeleteMerged) writeProposeDenial(w http.ResponseWriter, st deleteMergedAuditState, dny *Denial) {
	out := proposeDeleteResponse{
		OK: false, Propose: true, Grade: st.grade, WouldDelete: false,
		Mode: nonEmpty(st.mode, "auto"), Repo: st.repo, Ref: st.ref,
		Head: st.head, ExpectedHead: st.expected,
		Code: string(dny.Code), Entry: dny.Entry, Op: dny.Op, Scope: dny.Scope, Hint: dny.Hint,
	}
	if dny.RetryAfter > 0 {
		ms := int64((dny.RetryAfter + time.Millisecond - time.Nanosecond) / time.Millisecond)
		out.RetryAfterS = float64(ms) / 1000
	}
	writeJSON(w, statusFor(dny.Code), out)
}

// ServeHTTP is the execute endpoint. It keeps the historical path and
// behaviour; ServeProposeHTTP is the same evaluation stopped before mutation.
func (d *DeleteMerged) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.serve(w, r, false)
}

// ServeProposeHTTP is the shadow endpoint: identical request schema, gates and
// ancestry proof as ServeHTTP, then it returns the grade without deleting,
// without advancing a ref and without recording the execute backoff.
func (d *DeleteMerged) ServeProposeHTTP(w http.ResponseWriter, r *http.Request) {
	d.serve(w, r, true)
}

func (d *DeleteMerged) serve(w http.ResponseWriter, r *http.Request, propose bool) {
	st := deleteMergedAuditState{
		actorVia: "admin-socket", remoteAddr: r.RemoteAddr, propose: propose,
		grade: string(deleteGradeRefused),
	}
	label := "delete-merged"
	if propose {
		st.op, st.event = OpProposeDelete, "use.propose-delete"
		label = "propose-delete"
	} else {
		st.op, st.event = OpDeleteMerged, "use.delete-merged"
	}
	if !trustedDeleteMergedCaller(r.RemoteAddr) {
		d.deny(w, r, st, &Denial{Code: CodeScopeExceeded,
			Hint: label + " is only accepted on the broker admin socket or trusted localhost"}, true)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		d.deny(w, r, st, &Denial{Code: CodeMethodNotAllowed,
			Hint: label + " requires POST"}, true)
		return
	}

	var req deleteMergedRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		d.deny(w, r, st, &Denial{Code: CodeBadRequest,
			Hint: label + " requires one small JSON object"}, true)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		d.deny(w, r, st, &Denial{Code: CodeBadRequest,
			Hint: label + " accepts exactly one JSON object"}, true)
		return
	}

	st.mode = strings.TrimSpace(req.Mode)
	if st.mode == "" {
		st.mode = "auto"
	}
	st.expected = strings.TrimSpace(req.ExpectedHead)
	st.changeID = strings.TrimSpace(req.ChangeID)
	st.trainID = strings.TrimSpace(req.TrainID)
	if st.mode == "manual" {
		st.repo = strings.TrimSpace(req.Repo)
		st.ref = strings.TrimSpace(req.Ref)
		if st.ref == "" {
			st.ref = strings.TrimSpace(req.Branch)
		}
	}

	if !deleteMergedSwitchOn(d.getenv) {
		st.reason = "switch-off"
		d.deny(w, r, st, &Denial{Code: CodeDeleteDenied,
			Hint: EnvDeleteMerged + " disables delete-merged; refusing before touching upstream"}, true)
		return
	}

	// Auto mode accepts train_id only and self-verifies the pipeline train:
	// whitelist + GREEN + merged source head (ancestry/FF proof below). When
	// the trains table is unreachable (batch 0 cold start, BRIDGE_DB unset) it
	// fails closed with a trains hint. Manual mode remains the operator escape
	// for the admin socket and still passes every independent gate below.
	if st.mode != "manual" {
		if st.mode != "auto" {
			d.deny(w, r, st, &Denial{Code: CodeBadRequest,
				Hint: "delete-merged mode must be auto or manual"}, true)
			return
		}
		if st.trainID == "" {
			d.deny(w, r, st, &Denial{Code: CodeDeleteDenied,
				Hint: "auto-delete requires train_id (trains table lookup); fail-closed default deny"}, true)
			return
		}
		if d.trains == nil {
			d.deny(w, r, st, &Denial{Code: CodeDeleteDenied,
				Hint: "auto-delete train lookup is not wired (trains table); fail-closed default deny"}, true)
			return
		}
		train, err := d.trains(r.Context(), st.trainID)
		if err != nil {
			d.deny(w, r, st, &Denial{Code: CodeDeleteDenied,
				Hint: "auto-delete train lookup failed in trains table; fail-closed default deny"}, true)
			return
		}
		if st.changeID != "" || strings.TrimSpace(req.Repo) != "" ||
			strings.TrimSpace(req.Ref) != "" || strings.TrimSpace(req.Branch) != "" ||
			strings.TrimSpace(req.ExpectedHead) != "" {
			d.deny(w, r, st, &Denial{Code: CodeBadRequest,
				Hint: "auto delete-merged accepts train_id only (self-verifies repo/ref/head from trains)"}, true)
			return
		}
		if strings.ToUpper(strings.TrimSpace(train.State)) != "GREEN" {
			d.deny(w, r, st, &Denial{Code: CodeDeleteDenied,
				Hint: "auto-delete requires a GREEN train; refusing non-GREEN state"}, true)
			return
		}
		req.Repo = train.Repo
		req.Branch = train.Branch
		req.Ref = ""
		req.ExpectedHead = train.HeadSHA
		st.expected = strings.TrimSpace(train.HeadSHA)
	} else if st.changeID != "" || st.trainID != "" {
		d.deny(w, r, st, &Denial{Code: CodeBadRequest,
			Hint: "manual delete-merged accepts repo, ref/branch and expected_head only"}, true)
		return
	}
	if strings.TrimSpace(req.Ref) != "" && strings.TrimSpace(req.Branch) != "" {
		d.deny(w, r, st, &Denial{Code: CodeBadRequest,
			Hint: "provide either ref or branch, not both"}, true)
		return
	}

	canonicalRepo, repoRef, err := normalizeDeleteMergedRepo(req.Repo)
	if err != nil {
		d.deny(w, r, st, &Denial{Code: CodeBadRequest, Hint: "repo must be an exact owner/repo or owner/repo.git binding"}, true)
		return
	}
	st.repo = repoRef
	entryName, ok := d.whitelist[canonicalRepo]
	if !ok {
		d.deny(w, r, st, &Denial{Code: CodeRepoNotAllowed, Hint: "repository is not in the delete-merged whitelist"}, true)
		return
	}
	st.entry = entryName
	entry, ok := d.entries[entryName]
	if !ok || (entry.Kind != "" && entry.Kind != KindGit) {
		d.deny(w, r, st, &Denial{Code: CodeEntryNotAllowed, Entry: entryName,
			Hint: "configured git entry for the whitelisted repository is unavailable"}, true)
		return
	}

	ref, dny := normalizeDeleteMergedRef(req.Ref, req.Branch)
	if dny != nil {
		st.reason = string(dny.Code)
		d.deny(w, r, st, dny, true)
		return
	}
	st.ref = ref
	if protectedDelete(ref) {
		st.grade = string(deleteGradeProtected)
	}
	if protectedDelete(ref) || !deletableSourceRef(ref) {
		d.deny(w, r, st, &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: "ref deletion is limited to merged fix/feat source branches; protected refs are never deletable"}, true)
		return
	}

	expected := strings.TrimSpace(req.ExpectedHead)
	if expected == "" {
		d.deny(w, r, st, &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: "expected_head is required for manual deletion; unverified branch head is denied"}, true)
		return
	}
	if isZeroOID(expected) || !isHexOID(expected) {
		d.deny(w, r, st, &Denial{Code: CodeBadRequest, Scope: ref,
			Hint: "expected_head must be a non-zero object id"}, true)
		return
	}
	st.expected = expected

	// Reject a target while a prior transient upstream failure is still in
	// its cooldown. Successful or permanent-deny paths never set this.
	if dny := d.backoffDenial(repoRef, ref); dny != nil {
		st.grade = string(deleteGradeUnknown)
		d.deny(w, r, st, dny, true)
		return
	}

	if d.git == nil || d.git.gitBin == "" {
		st.grade = string(deleteGradeUnknown)
		d.deny(w, r, st, &Denial{Code: CodeUpstreamError, Scope: ref,
			Hint: "git binary unavailable"}, true)
		return
	}

	ctx := r.Context()
	mirror, err := os.MkdirTemp("", "cred-broker-delete-merged-*")
	if err != nil {
		st.grade = string(deleteGradeUnknown)
		d.deny(w, r, st, &Denial{Code: CodeUpstreamError, Scope: ref,
			Hint: "cannot create the verification mirror"}, true)
		return
	}
	defer os.RemoveAll(mirror)

	if _, err := d.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil, "init", "--bare", "-q"); err != nil {
		st.grade = string(deleteGradeUnknown)
		d.deny(w, r, st, &Denial{Code: CodeUpstreamError, Scope: ref,
			Hint: "cannot initialize the verification mirror"}, true)
		return
	}

	upstream, env, dny := deleteMergedGitEnv(entry, repoRef)
	if dny != nil {
		st.grade = string(deleteGradeUnknown)
		d.deny(w, r, st, dny, true)
		return
	}
	// One ls-remote gives the live source head and the live main/beta tips.
	// Reading the live refs with the broker's own credential is the self-check
	// that the caller's expected_head is still current.
	heads, err := d.git.remoteHeadsDetailed(ctx, mirror, env, upstream)
	if err != nil {
		st.grade = string(deleteGradeUnknown)
		// The shadow never records the cooldown; only execute does.
		if !propose {
			d.recordTransientFailure(repoRef, ref)
		}
		d.deny(w, r, st, &Denial{Code: CodeUpstreamError, Scope: ref,
			Hint: "cannot read the upstream refs", RetryAfter: deleteMergedBackoff}, true)
		return
	}
	live := map[string]string{}
	for _, h := range heads {
		live[h.ref] = h.oid
	}
	tip := live[ref]
	if tip == "" {
		// Already absent is idempotent success: a retry of a completed delete
		// must not turn into a failure or touch upstream again.
		st.result = "already-absent"
		st.ancestry = "not-needed"
		st.grade = string(deleteGradeAlreadyAbsent)
		if propose {
			if err := d.audit.Write(d.auditEvent("propose", "", st)); err != nil {
				d.deny(w, r, st, &Denial{Code: CodeAuditDown, Scope: ref,
					Hint: "audit unavailable; refusing to report propose success"}, false)
				return
			}
			writeJSON(w, http.StatusOK, proposeDeleteResponse{
				OK: true, Propose: true, Grade: st.grade, WouldDelete: false,
				Mode: nonEmpty(st.mode, "auto"), Repo: repoRef, Ref: ref,
				ExpectedHead: expected,
			})
			return
		}
		d.clearBackoff(repoRef, ref)
		ev := d.auditEvent("allow", "", st)
		if err := d.audit.Write(ev); err != nil {
			d.deny(w, r, st, &Denial{Code: CodeAuditDown, Scope: ref,
				Hint: "audit unavailable; refusing to report delete success"}, false)
			return
		}
		writeJSON(w, http.StatusOK, deleteMergedResponse{
			OK: true, Mode: nonEmpty(st.mode, "auto"), Repo: repoRef, Ref: ref,
			Deleted: false, AlreadyDeleted: true, ExpectedHead: expected,
		})
		return
	}
	st.head = tip
	if !strings.EqualFold(expected, tip) {
		st.grade = string(deleteGradeStaleHead)
		d.deny(w, r, st, &Denial{Code: CodeStaleBase, Scope: ref,
			Hint: "upstream tip changed; refusing the delete (expected_head no longer matches)"}, true)
		return
	}

	var targets []remoteHead
	if v := live["refs/heads/main"]; v != "" {
		targets = append(targets, remoteHead{ref: "refs/heads/main", oid: v})
	}
	if v := live["refs/heads/beta"]; v != "" {
		targets = append(targets, remoteHead{ref: "refs/heads/beta", oid: v})
	}
	if len(targets) == 0 {
		st.grade = string(deleteGradeUnknown)
		d.deny(w, r, st, &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: "neither main nor beta exists upstream; cannot prove the source branch is merged"}, true)
		return
	}

	ancestorOf, mergeBase, proven, unknown := d.proveDeleteMergedAncestor(ctx, mirror, upstream, env, ref, tip, targets)
	// Six-gate decision (shadow by default): always audited before the
	// existing ancestry deny/allow path, enforced only when the flag is on.
	if !propose {
		if dny := d.branchDeleteGate(ctx, &st, mirror, canonicalRepo, ref, tip, targets, proven, unknown); dny != nil {
			d.deny(w, r, st, dny, false)
			return
		}
	}
	if !proven {
		switch {
		case unknown:
			// A fetch/graph read failure is an UNKNOWN ancestry proof.
			st.grade = string(deleteGradeUnknown)
			d.deny(w, r, st, &Denial{Code: CodeDeleteDenied, Scope: ref,
				Hint: "source branch merge into main or beta cannot be verified; refusing the delete"}, true)
		default:
			st.grade = string(deleteGradeNotMerged)
			st.ancestry = "not-ancestor-of-main-or-beta"
			d.deny(w, r, st, &Denial{Code: CodeDeleteDenied, Scope: ref,
				Hint: "source branch is not an ancestor of main or beta; refusing the delete"}, true)
		}
		return
	}
	st.ancestry = "ancestor-of-" + ancestorOf + ":base-" + mergeBase
	st.grade = string(deleteGradeEligible)

	if propose {
		// Shadow stop: no audit allow, no backoff mutation, no push.
		st.result = "eligible"
		if err := d.audit.Write(d.auditEvent("propose", "", st)); err != nil {
			d.deny(w, r, st, &Denial{Code: CodeAuditDown, Scope: ref,
				Hint: "audit unavailable; refusing to report propose success"}, false)
			return
		}
		writeJSON(w, http.StatusOK, proposeDeleteResponse{
			OK: true, Propose: true, Grade: st.grade, WouldDelete: true,
			Mode: nonEmpty(st.mode, "auto"), Repo: repoRef, Ref: ref, Head: tip,
			ExpectedHead: expected, AncestorOf: ancestorOf, MergeBase: mergeBase,
		})
		return
	}

	// The true switch is the second, independent lock on the true-delete
	// (enforce) path. The full gate verdict was still evaluated and audited
	// above; in enforce mode an unarmed switch refuses the mutation. An
	// armed switch additionally forces the six-gate into enforce mode (see
	// deleteGateModeFromEnv) so it can never bypass PR/in-flight protection.
	if deleteGateModeFromEnv(d.getenv) == deleteGateModeEnforce && !branchDeleteTrueSwitchOn(d.getenv) {
		st.result = "not-deleted"
		st.reason = "true-switch-off"
		d.deny(w, r, st, &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: EnvBranchDeleteTrue + " is off; refusing the real delete (evaluate/audit only)"}, true)
		return
	}

	// Fail closed if the allow row cannot be written before mutation.
	st.result = "ok"
	allowEv := d.auditEvent("allow", "", st)
	if err := d.audit.Write(allowEv); err != nil {
		d.deny(w, r, st, &Denial{Code: CodeAuditDown, Scope: ref,
			Hint: "audit unavailable; refusing the delete"}, false)
		return
	}

	if _, err := d.git.runGitTimeout(ctx, deleteMergedBackoff, mirror, env, nil,
		"push", "--porcelain", "--no-force", "--no-follow-tags", upstream, ":"+ref); err != nil {
		d.recordTransientFailure(repoRef, ref)
		st.result = "upstream-error"
		st.reason = "delete-push-failed"
		_ = d.audit.Write(d.auditEvent("deny", CodeUpstreamError, st))
		writeDenial(w, statusFor(CodeUpstreamError), &Denial{Code: CodeUpstreamError, Entry: entryName,
			Op: OpDeleteMerged, Scope: ref, Hint: "upstream refused the delete",
			RetryAfter: deleteMergedBackoff})
		return
	}
	after, err := d.git.remoteTip(ctx, mirror, env, upstream, ref)
	if err != nil {
		d.recordTransientFailure(repoRef, ref)
		st.result = "upstream-error"
		st.reason = "post-delete-verify-failed"
		_ = d.audit.Write(d.auditEvent("deny", CodeUpstreamError, st))
		writeDenial(w, statusFor(CodeUpstreamError), &Denial{Code: CodeUpstreamError, Entry: entryName,
			Op: OpDeleteMerged, Scope: ref, Hint: "cannot verify the upstream ref after the delete",
			RetryAfter: deleteMergedBackoff})
		return
	}
	if after != "" {
		d.recordTransientFailure(repoRef, ref)
		st.result = "upstream-error"
		st.reason = "ref-still-present"
		st.post = "still-present"
		_ = d.audit.Write(d.auditEvent("deny", CodeUpstreamError, st))
		writeDenial(w, statusFor(CodeUpstreamError), &Denial{Code: CodeUpstreamError, Entry: entryName,
			Op: OpDeleteMerged, Scope: ref, Hint: "upstream ref still present after the delete",
			RetryAfter: deleteMergedBackoff})
		return
	}
	// Record the fresh ls-remote result as its own real row. The pre-delete
	// allow row is already durable; this row is the post-mutation evidence and
	// is best-effort because the delete has already happened and verified.
	st.event, st.op = "use.delete-merged-verified", "delete-merged-verified"
	st.result, st.reason, st.post = "deleted-verified", "none", "absent"
	_ = d.audit.Write(d.auditEvent("allow", "", st))
	d.clearBackoff(repoRef, ref)
	writeJSON(w, http.StatusOK, deleteMergedResponse{
		OK: true, Mode: nonEmpty(st.mode, "auto"), Repo: repoRef, Ref: ref,
		Deleted: true, Head: tip, ExpectedHead: expected,
		AncestorOf: ancestorOf, MergeBase: mergeBase,
	})
}

func normalizeDeleteMergedRepo(raw string) (canonical, repoRef string, err error) {
	if err := ValidateExactRepoBinding(raw); err != nil {
		return "", "", err
	}
	owner, repo, err := parseRepoBinding(raw, false)
	if err != nil {
		return "", "", err
	}
	canonical = owner + "/" + repo
	repoRef = canonical + ".git"
	if !repoPattern.MatchString(repoRef) {
		return "", "", fmt.Errorf("repository path is outside the broker repo alphabet")
	}
	return canonical, repoRef, nil
}

func normalizeDeleteMergedRef(rawRef, rawBranch string) (string, *Denial) {
	raw := strings.TrimSpace(rawRef)
	if raw == "" {
		raw = strings.TrimSpace(rawBranch)
	}
	if raw == "" {
		return "", &Denial{Code: CodeBadRequest,
			Hint: "manual delete-merged requires ref or branch"}
	}
	ref := raw
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	if !strings.HasPrefix(ref, "refs/heads/") {
		return "", &Denial{Code: CodeDeleteDenied,
			Hint: "ref deletion is limited to refs/heads/fix/* and refs/heads/feat/*; protected refs are never deletable"}
	}
	name := strings.TrimPrefix(ref, "refs/heads/")
	if !validBranchRefName(name) {
		return "", &Denial{Code: CodeBadRequest,
			Hint: "branch name is not a valid git branch name"}
	}
	return ref, nil
}

// deleteMergedGitEnv builds the outbound git authentication environment once.
// The secret is only ever in memory and in the child process environment; it is
// never logged, put in a denial hint, or written to audit.
func deleteMergedGitEnv(entry Entry, repoRef string) (string, []string, *Denial) {
	secret, err := entry.Secret()
	if err != nil {
		return "", nil, &Denial{Code: CodeUpstreamError,
			Hint: "upstream credential unavailable"}
	}
	user := entry.Username
	if user == "" {
		user = "x-access-token"
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	)
	upstream := strings.TrimSuffix(entry.Upstream, "/") + "/" + repoRef
	return upstream, env, nil
}

// proveDeleteMergedAncestor fetches only the commit graphs needed to prove the
// live source tip is an ancestor of live main or beta. It reuses GitRelay's
// shared object cache and fetch helpers; any graph-read failure returns
// unknown=true so the caller denies closed.
func (d *DeleteMerged) proveDeleteMergedAncestor(ctx context.Context, mirror, upstream string, env []string, ref, tip string, targets []remoteHead) (ancestorOf, mergeBase string, proven, unknown bool) {
	fetchDir := mirror
	if cache := d.git.cacheRepo(ctx, upstream); cache != "" {
		if err := appendAlternate(mirror, filepath.Join(cache, "objects")); err == nil {
			fetchDir = cache
		}
	}
	if !d.git.fetchSingleRefAt(ctx, mirror, fetchDir, env, upstream, ref, tip, "refs/delete-merged/source", commitOnlyFetchVariants()) {
		return "", "", false, true
	}
	tried := false
	allUnknown := true
	for _, target := range targets {
		tried = true
		localRef := "refs/delete-merged/" + strings.TrimPrefix(target.ref, "refs/heads/")
		if !d.git.fetchSingleRefAt(ctx, mirror, fetchDir, env, upstream, target.ref, target.oid, localRef, commitOnlyFetchVariants()) {
			continue
		}
		allUnknown = false
		if _, err := d.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil,
			"merge-base", "--is-ancestor", tip, target.oid); err != nil {
			continue
		}
		base := ""
		if out, err := d.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil,
			"merge-base", tip, target.oid); err == nil {
			base = strings.TrimSpace(string(out))
		}
		if base == "" {
			base = tip
		}
		return strings.TrimPrefix(target.ref, "refs/heads/"), base, true, false
	}
	if !tried {
		return "", "", false, false
	}
	return "", "", false, allUnknown
}

func deleteMergedBackoffKey(repoRef, ref string) string {
	return repoRef + "|" + ref
}

func (d *DeleteMerged) recordTransientFailure(repoRef, ref string) {
	now := d.now()
	d.backoffMu.Lock()
	if d.backoffTo == nil {
		d.backoffTo = map[string]time.Time{}
	}
	d.backoffTo[deleteMergedBackoffKey(repoRef, ref)] = now.Add(deleteMergedBackoff)
	d.backoffMu.Unlock()
}

func (d *DeleteMerged) clearBackoff(repoRef, ref string) {
	d.backoffMu.Lock()
	delete(d.backoffTo, deleteMergedBackoffKey(repoRef, ref))
	d.backoffMu.Unlock()
}

func (d *DeleteMerged) backoffDenial(repoRef, ref string) *Denial {
	now := d.now()
	d.backoffMu.Lock()
	until, ok := d.backoffTo[deleteMergedBackoffKey(repoRef, ref)]
	if ok && !now.Before(until) {
		delete(d.backoffTo, deleteMergedBackoffKey(repoRef, ref))
		ok = false
	}
	d.backoffMu.Unlock()
	if !ok {
		return nil
	}
	return &Denial{Code: CodeUpstreamError, Entry: "", Op: OpDeleteMerged, Scope: ref,
		Hint:       "upstream transient backoff active; retry after the advertised delay",
		RetryAfter: until.Sub(now)}
}
