package credbroker

// Six-gate branch-delete decision.
//
// The broker already proves ancestry and protects integration refs before it
// deletes a merged source branch. This gate adds the remaining use facts that
// make a delete safe: an open PR/change, an in-flight lane, unique content and
// a writable audit trail, all on top of the existing protected/ancestry proof.
//
// Rollout is shadow first. BRIDGE_CRED_BRANCH_DELETE_GATE is unset by default,
// which means shadow: every gate is evaluated and written as a real audit row,
// but the existing delete decision is unchanged. Explicit enforce turns the
// same verdict into a denial. There is no "unknown is a pass": a missing fact
// source is unknown, and enforce fails closed on it.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// EnvBranchDeleteGate selects the six-gate rollout mode.
//   - unset/empty/shadow/0/off: shadow (default; evaluate + audit only)
//   - 1/true/yes/on/enforce: enforce (any deny/unknown blocks the delete)
//   - disabled/never/skip: no gate evaluation at all
const EnvBranchDeleteGate = "BRIDGE_CRED_BRANCH_DELETE_GATE"

type deleteGateMode string

const (
	deleteGateModeOff     deleteGateMode = "off"
	deleteGateModeShadow  deleteGateMode = "shadow"
	deleteGateModeEnforce deleteGateMode = "enforce"
)

// parseDeleteGateMode accepts the env spellings. An unknown value falls back
// to shadow with ok=false: a typo can never silently turn enforcement on or
// skip the gate.
func parseDeleteGateMode(raw string) (deleteGateMode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "shadow", "0", "off", "false", "no":
		return deleteGateModeShadow, true
	case "enforce", "1", "true", "yes", "on":
		return deleteGateModeEnforce, true
	case "disabled", "never", "skip":
		return deleteGateModeOff, true
	default:
		return deleteGateModeShadow, false
	}
}

func deleteGateModeFromEnv(getenv func(string) string) deleteGateMode {
	mode, ok := parseDeleteGateMode(getenv(EnvBranchDeleteGate))
	if !ok {
		mode = deleteGateModeShadow
	}
	// An armed true-delete switch never bypasses the six-gate protection:
	// it forces the gate into enforce mode even when the env is left in
	// shadow/off. A typo or unset env can never turn a real delete into a
	// shadow pass.
	if branchDeleteTrueSwitchOn(getenv) {
		return deleteGateModeEnforce
	}
	return mode
}

type deleteGateVerdict string

const (
	deleteGatePass    deleteGateVerdict = "pass"
	deleteGateDeny    deleteGateVerdict = "deny"
	deleteGateUnknown deleteGateVerdict = "unknown"
)

// deleteGateOrder is the stable reporting order shared by the audit detail and
// the summary. It is the six gates from the task contract.
var deleteGateOrder = []string{"protected", "ancestry", "pr", "inflight", "unique-content", "audit"}

// deleteGateFacts is the sanitized input of one evaluation. Every fact has an
// explicit known bit (or is a tri-state verdict) so a missing source cannot be
// mistaken for a clean value.
type deleteGateFacts struct {
	Protected     bool
	Ancestry      deleteGateVerdict
	OpenPR        bool
	PRKnown       bool
	InFlight      bool
	InFlightKnown bool
	UniqueCommits int
	UniqueKnown   bool
	AuditReady    bool
}

type deleteGateResult struct {
	Mode          deleteGateMode
	Verdicts      map[string]deleteGateVerdict
	UniqueCommits int
	UniqueKnown   bool
}

func evalUse(inUse, known bool) deleteGateVerdict {
	switch {
	case !known:
		return deleteGateUnknown
	case inUse:
		return deleteGateDeny
	default:
		return deleteGatePass
	}
}

func evaluateDeleteGate(mode deleteGateMode, f deleteGateFacts) deleteGateResult {
	unique := deleteGateUnknown
	if f.UniqueKnown {
		if f.UniqueCommits == 0 {
			unique = deleteGatePass
		} else {
			unique = deleteGateDeny
		}
	}
	protected := deleteGatePass
	if f.Protected {
		protected = deleteGateDeny
	}
	audit := deleteGatePass
	if !f.AuditReady {
		audit = deleteGateUnknown
	}
	return deleteGateResult{
		Mode: mode,
		Verdicts: map[string]deleteGateVerdict{
			"protected":      protected,
			"ancestry":       f.Ancestry,
			"pr":             evalUse(f.OpenPR, f.PRKnown),
			"inflight":       evalUse(f.InFlight, f.InFlightKnown),
			"unique-content": unique,
			"audit":          audit,
		},
		UniqueCommits: f.UniqueCommits,
		UniqueKnown:   f.UniqueKnown,
	}
}

// Overall is deny if any gate denies, else unknown if any gate is unknown,
// else pass.
func (r deleteGateResult) Overall() deleteGateVerdict {
	out := deleteGatePass
	for _, name := range deleteGateOrder {
		switch r.Verdicts[name] {
		case deleteGateDeny:
			return deleteGateDeny
		case deleteGateUnknown:
			out = deleteGateUnknown
		}
	}
	return out
}

// Reason names the first blocking gate in stable order (deny outranks unknown).
func (r deleteGateResult) Reason() string {
	overall := r.Overall()
	if overall == deleteGatePass {
		return ""
	}
	for _, name := range deleteGateOrder {
		if r.Verdicts[name] == overall {
			return name
		}
	}
	return ""
}

// Summary is the compact reason list used in denial hints.
func (r deleteGateResult) Summary() string {
	var parts []string
	for _, name := range deleteGateOrder {
		if v := r.Verdicts[name]; v != deleteGatePass {
			parts = append(parts, name+"="+string(v))
		}
	}
	if len(parts) == 0 {
		return "all gates pass"
	}
	return strings.Join(parts, " ")
}

// Detail is the scalar audit detail: one token per gate plus the overall
// verdict and the measured unique commit count.
func (r deleteGateResult) Detail() string {
	var b strings.Builder
	b.WriteString("mode=")
	b.WriteString(string(r.Mode))
	for _, name := range deleteGateOrder {
		b.WriteString(" ")
		b.WriteString(name)
		b.WriteString("=")
		b.WriteString(string(r.Verdicts[name]))
	}
	b.WriteString(" overall=")
	b.WriteString(string(r.Overall()))
	b.WriteString(" reason=")
	reason := r.Reason()
	if reason == "" {
		reason = "none"
	}
	b.WriteString(reason)
	b.WriteString(" unique_commits=")
	if r.UniqueKnown {
		b.WriteString(strconv.Itoa(r.UniqueCommits))
	} else {
		b.WriteString("unknown")
	}
	return b.String()
}

// branchDeleteLookup resolves one branch-use fact. known=false means the
// source was unavailable (missing DB/table/read error), never "not in use".
type branchDeleteLookup func(ctx context.Context, repo, branch string) (inUse, known bool)

func openBranchDeleteGateDB(getenv func(string) string) (*sql.DB, error) {
	path := strings.TrimSpace(getenv("BRIDGE_DB"))
	if path == "" {
		return nil, fmt.Errorf("BRIDGE_DB is unset")
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("BRIDGE_DB missing: %w", err)
	}
	// Read-only: the broker is a reader of the pipeline tables, never a writer.
	return sql.Open("sqlite", "file:"+path+"?mode=ro")
}

func queryBranchInUse(ctx context.Context, db *sql.DB, query string, args ...any) (inUse, known bool) {
	var one int
	err := db.QueryRowContext(ctx, query, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return false, true
	}
	if err != nil {
		return false, false
	}
	return true, true
}

// repoBranchVariants normalizes the two spellings a pipeline row may use:
// owner/repo or owner/repo.git, and a bare branch or refs/heads/<branch>.
func repoBranchVariants(repo, branch string) (repoA, repoB, branchA, branchB string) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	repo = strings.TrimSuffix(repo, ".git")
	branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	return repo, repo + ".git", branch, "refs/heads/" + branch
}

// defaultBranchDeletePRLookup reads the bridge pipeline change table. A change
// row that is not terminal is the bridge PR-equivalent record for the branch;
// there is no GitHub PR table in this system. Missing DB/table is unknown.
func defaultBranchDeletePRLookup(getenv func(string) string) branchDeleteLookup {
	return func(ctx context.Context, repo, branch string) (bool, bool) {
		db, err := openBranchDeleteGateDB(getenv)
		if err != nil {
			return false, false
		}
		defer db.Close()
		repoA, repoB, branchA, branchB := repoBranchVariants(repo, branch)
		return queryBranchInUse(ctx, db, `SELECT 1 FROM changes
			WHERE lower(repo) IN (?, ?) AND branch IN (?, ?)
			  AND lower(state) NOT IN ('merged','deployed','abandoned','cancelled','failed','closed')
			LIMIT 1`, repoA, repoB, branchA, branchB)
	}
}

// defaultBranchDeleteInFlightLookup reads the existing lanes table for an
// actively running lane on the branch. Settled/merged/deployed rows are not
// in flight: their branch is expected to be cleaned up.
func defaultBranchDeleteInFlightLookup(getenv func(string) string) branchDeleteLookup {
	return func(ctx context.Context, repo, branch string) (bool, bool) {
		db, err := openBranchDeleteGateDB(getenv)
		if err != nil {
			return false, false
		}
		defer db.Close()
		repoA, repoB, branchA, branchB := repoBranchVariants(repo, branch)
		return queryBranchInUse(ctx, db, `SELECT 1 FROM lanes
			WHERE lower(repo) IN (?, ?) AND branch IN (?, ?)
			  AND lower(state) IN ('queued','dispatching','running','stalled','blocked','active')
			LIMIT 1`, repoA, repoB, branchA, branchB)
	}
}

// countUniqueDeleteGateCommits counts commits reachable from tip but not from
// any fetched integration target. The verification mirror is fetched
// commit-only, so this is a commit-graph fact, not a blob-level content diff;
// it is still an independent check from merge-base and it reports unknown when
// the graph is not available. A proven ancestor has zero unique commits.
func (d *DeleteMerged) countUniqueDeleteGateCommits(ctx context.Context, mirror, tip string, targets []remoteHead, proven bool) (int, bool) {
	if proven {
		return 0, true
	}
	var present []string
	for _, target := range targets {
		if target.oid != "" && d.git.objectPresent(ctx, mirror, target.oid) {
			present = append(present, target.oid)
		}
	}
	if len(present) == 0 {
		return 0, false
	}
	args := append([]string{"rev-list", "--count", tip, "--not"}, present...)
	out, err := d.git.runGitTimeout(ctx, ancestryLocalTimeout, mirror, nil, nil, args...)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// branchDeleteGate evaluates the six gates for one execute request and records
// them as a real audit row. It returns a denial only when enforcement is on
// and the overall verdict is not a pass; shadow always returns nil.
func (d *DeleteMerged) branchDeleteGate(ctx context.Context, st *deleteMergedAuditState,
	mirror, canonicalRepo, ref, tip string, targets []remoteHead, proven, ancestryUnknown bool) *Denial {

	mode := deleteGateModeFromEnv(d.getenv)
	if mode == deleteGateModeOff {
		return nil
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")

	prInUse, prKnown := false, false
	if d.openPR != nil {
		prInUse, prKnown = d.openPR(ctx, canonicalRepo, branch)
	}
	inflightInUse, inflightKnown := false, false
	if d.inFlight != nil {
		inflightInUse, inflightKnown = d.inFlight(ctx, canonicalRepo, branch)
	}
	ancestry := deleteGateDeny
	if proven {
		ancestry = deleteGatePass
	} else if ancestryUnknown {
		ancestry = deleteGateUnknown
	}
	unique, uniqueKnown := d.countUniqueDeleteGateCommits(ctx, mirror, tip, targets, proven)

	res := evaluateDeleteGate(mode, deleteGateFacts{
		Protected:     protectedDelete(ref),
		Ancestry:      ancestry,
		OpenPR:        prInUse,
		PRKnown:       prKnown,
		InFlight:      inflightInUse,
		InFlightKnown: inflightKnown,
		UniqueCommits: unique,
		UniqueKnown:   uniqueKnown,
		AuditReady:    d.audit.Writable(),
	})
	st.gate = res.Detail()
	ev := deleteGateAuditState(*st)
	ev.result = string(res.Overall())
	ev.reason = res.Reason()

	decision := "shadow"
	code := DenialCode("")
	var dny *Denial
	if mode == deleteGateModeEnforce {
		switch res.Overall() {
		case deleteGatePass:
			decision = "allow"
		default:
			decision, code = "deny", CodeDeleteDenied
			if res.Reason() == "audit" {
				code = CodeAuditDown
			}
			dny = &Denial{Code: code, Scope: ref,
				Hint: "branch-delete gate denied: " + res.Summary()}
		}
	}
	if err := d.audit.Write(d.auditEvent(decision, code, ev)); err != nil {
		if mode == deleteGateModeEnforce {
			return &Denial{Code: CodeAuditDown, Scope: ref,
				Hint: "audit unavailable; refusing the delete"}
		}
		// Shadow cannot record its verdict, but it must never change the
		// existing execute decision.
		return nil
	}
	return dny
}

// deleteGateAuditState keeps the request evidence but gives the gate its own
// event/op so a shadow verdict is never mistaken for a real delete decision.
func deleteGateAuditState(st deleteMergedAuditState) deleteMergedAuditState {
	st.event = "use.branch-delete-gate"
	st.op = "branch-delete-gate"
	// grade belongs to the execute decision path; the gate row carries its
	// own per-gate verdicts in gate= instead of a stale pre-gate grade.
	st.grade = ""
	return st
}
