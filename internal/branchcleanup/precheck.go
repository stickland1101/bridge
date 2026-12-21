package branchcleanup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Pre-dispatch source branch precheck.
//
// A merge lane may only be dispatched after its source branches are proven to
// exist on the remote. The check is deliberately read-only: git ls-remote, no
// fetch, no local ref update. A missing source is a dispatch block (not a
// merge failure) and is recorded in an append-only JSONL ledger so the
// dispatcher can account for every skipped merge lane.
const (
	// ExitBlocked is the precheck CLI exit code for "do not dispatch".
	ExitBlocked = 3

	StatusPrecheckDispatchable = "dispatchable"
	StatusPrecheckBlocked      = "blocked"
	StatusPrecheckError        = "error"

	StatusSourceExists  = "exists"
	StatusSourceMissing = "missing"
	// StatusSourceUnpushed means the remote does not advertise the branch but
	// a local refs/heads/<branch> does exist: the commits were never pushed.
	StatusSourceUnpushed = "unpushed"
	StatusSourceError    = "error"

	// RecordKindMergeSourceBlocked / Error are the JSONL record kinds.
	RecordKindMergeSourceBlocked = "merge-source-blocked"
	RecordKindMergeSourceError   = "merge-source-error"
)

// PrecheckOptions configures Precheck.
type PrecheckOptions struct {
	Dir            string
	Remote         string
	SourceBranches []string
	Runner         Runner
}

// SourceCheck is the per-source ls-remote outcome.
type SourceCheck struct {
	SourceBranch string `json:"source_branch"`
	SourceRef    string `json:"source_ref"`
	Status       string `json:"status"`
	Exists       bool   `json:"exists"`
	Head         string `json:"head,omitempty"`
	// LocalHead is the local refs/heads tip when the remote ref is absent.
	// Together with Unpushed it is the "unpushed branch" determination.
	LocalHead string `json:"local_head,omitempty"`
	Unpushed  bool   `json:"unpushed,omitempty"`
	Output    string `json:"output,omitempty"`
}

// PrecheckResult is the machine-readable dispatch decision.
type PrecheckResult struct {
	Status       string        `json:"status"`
	OK           bool          `json:"ok"`
	Dispatchable bool          `json:"dispatchable"`
	Remote       string        `json:"remote"`
	Sources      []SourceCheck `json:"sources"`
	Blocked      []string      `json:"blocked,omitempty"`
	Unpushed     []string      `json:"unpushed,omitempty"`
	RecordPath   string        `json:"record_path,omitempty"`
}

// ExitCode maps a precheck result to the CLI contract: 0 dispatch, 3 blocked,
// 1 infrastructure error.
func (r PrecheckResult) ExitCode() int {
	switch r.Status {
	case StatusPrecheckDispatchable:
		return ExitOK
	case StatusPrecheckBlocked:
		return ExitBlocked
	default:
		return ExitError
	}
}

// Precheck verifies each source branch with `git ls-remote --heads`. It never
// fetches or mutates refs. An ls-remote failure is an error (not silently
// treated as missing), because the dispatcher must not guess.
func Precheck(ctx context.Context, opts PrecheckOptions) (PrecheckResult, error) {
	remote := strings.TrimSpace(opts.Remote)
	if remote == "" {
		remote = DefaultRemote
	}
	if strings.HasPrefix(remote, "-") || strings.ContainsAny(remote, " \t\r\n") {
		return PrecheckResult{}, fmt.Errorf("invalid remote %q", remote)
	}
	if len(opts.SourceBranches) == 0 {
		return PrecheckResult{}, fmt.Errorf("at least one source branch is required")
	}
	runner := opts.Runner
	if runner == nil {
		runner = GitRunner{}
	}
	res := PrecheckResult{
		Status: StatusPrecheckDispatchable, OK: true, Dispatchable: true,
		Remote: remote, Sources: make([]SourceCheck, 0, len(opts.SourceBranches)),
	}
	hadError := false
	seen := map[string]bool{}
	for _, raw := range opts.SourceBranches {
		sourceRef, sourceBranch, err := normalizeSourceBranch(raw)
		if err != nil {
			return PrecheckResult{}, err
		}
		if seen[sourceRef] {
			continue
		}
		seen[sourceRef] = true
		check := SourceCheck{SourceBranch: sourceBranch, SourceRef: sourceRef}
		ls := runner.Run(ctx, opts.Dir, "ls-remote", "--heads", remote, sourceRef)
		if ls.ExitCode != 0 {
			check.Status = StatusSourceError
			check.Output = sanitizeOutput(joinOutput(ls))
			res.Sources = append(res.Sources, check)
			hadError = true
			res.Status = StatusPrecheckError
			res.OK = false
			res.Dispatchable = false
			continue
		}
		check.Head = parseLSRemoteTip(ls.Stdout, sourceRef)
		if check.Head == "" {
			// The remote ref is absent. Distinguish "never pushed" from
			// "no such branch at all" by looking at the local ref. This is a
			// read-only rev-parse and never turns the block into a dispatch.
			local := runner.Run(ctx, opts.Dir, "rev-parse", "--verify", "--quiet", sourceRef)
			if local.ExitCode == 0 {
				check.LocalHead = firstNonEmptyLine(local.Stdout)
				check.Unpushed = check.LocalHead != ""
			}
			check.Status = StatusSourceMissing
			if check.Unpushed {
				check.Status = StatusSourceUnpushed
				res.Unpushed = append(res.Unpushed, sourceRef)
			}
			res.Blocked = append(res.Blocked, sourceRef)
			res.Status = StatusPrecheckBlocked
			res.OK = false
			res.Dispatchable = false
		} else {
			check.Status = StatusSourceExists
			check.Exists = true
		}
		res.Sources = append(res.Sources, check)
	}
	// A git error outranks a missing ref: an unreadable remote is not proof
	// that the branch is absent, and must exit 1 rather than a clean block.
	if hadError {
		res.Status = StatusPrecheckError
		res.OK = false
		res.Dispatchable = false
	}
	return res, nil
}

// PrecheckRecord is one append-only accounting entry for a merge-source block.
type PrecheckRecord struct {
	At          string `json:"at"`
	Kind        string `json:"kind"`
	DispatchID  string `json:"dispatch_id,omitempty"`
	LaneID      string `json:"lane_id,omitempty"`
	Remote      string `json:"remote"`
	SourceRef   string `json:"source_ref"`
	Status      string `json:"status"`
	Reason      string `json:"reason,omitempty"`
	ExitCode    int    `json:"exit_code"`
	RemoteHead  string `json:"remote_head,omitempty"`
	LocalHead   string `json:"local_head,omitempty"`
	CommandNote string `json:"command_note,omitempty"`
}

// RecordsFor builds accounting records for every blocked/error source. It
// returns nil when the precheck was dispatchable (no noise in the ledger).
func RecordsFor(res PrecheckResult, dispatchID, laneID string) []PrecheckRecord {
	if res.Dispatchable {
		return nil
	}
	at := time.Now().UTC().Format(time.RFC3339)
	out := make([]PrecheckRecord, 0, len(res.Sources))
	for _, src := range res.Sources {
		if src.Exists {
			continue
		}
		kind := RecordKindMergeSourceBlocked
		reason := "source branch is not advertised by the remote; do not dispatch a merge lane"
		if src.Unpushed {
			reason = "source branch exists locally but was never pushed to the remote (unpushed branch); push it or do not dispatch a merge lane"
		}
		exitCode := ExitBlocked
		if src.Status == StatusSourceError {
			kind = RecordKindMergeSourceError
			reason = "ls-remote failed; cannot prove the source branch exists; do not dispatch"
			exitCode = ExitError
		}
		out = append(out, PrecheckRecord{
			At: at, Kind: kind, DispatchID: dispatchID, LaneID: laneID,
			Remote: res.Remote, SourceRef: src.SourceRef, Status: src.Status,
			Reason: reason, ExitCode: exitCode, RemoteHead: src.Head, LocalHead: src.LocalHead,
			CommandNote: "git ls-remote --heads " + res.Remote + " " + src.SourceRef,
		})
	}
	return out
}

// firstNonEmptyLine returns the first non-empty trimmed line, so a rev-parse
// result with trailing noise still yields a single head SHA.
func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// RecordPrecheck appends records as JSON lines. Each line is written with one
// O_APPEND write so concurrent dispatchers do not interleave partial JSON.
func RecordPrecheck(path string, records []PrecheckRecord) error {
	path = strings.TrimSpace(path)
	if path == "" || len(records) == 0 {
		return nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("merge-source record: create %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("merge-source record: open %s: %w", path, err)
	}
	defer f.Close()
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("merge-source record: marshal: %w", err)
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			return fmt.Errorf("merge-source record: write %s: %w", path, err)
		}
	}
	return nil
}
