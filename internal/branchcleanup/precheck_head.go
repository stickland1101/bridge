package branchcleanup

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Enqueue-head statuses and exit codes. The enqueue-head gate rejects merge
// candidates that carry no unique commits over the integration baseline so a
// no-op branch can never occupy a lane slot.
const (
	StatusHeadOK      = "ok"
	StatusHeadBlocked = "blocked"
	StatusHeadError   = "error"
)

// HeadPrecheckOptions configures the enqueue-head machine gate.
type HeadPrecheckOptions struct {
	Dir     string
	BaseRef string
	HeadRef string
	Runner  Runner
}

// HeadPrecheckResult is the stable JSON result of the enqueue-head gate.
type HeadPrecheckResult struct {
	Status        string `json:"status"`
	OK            bool   `json:"ok"`
	BaseRef       string `json:"base_ref"`
	HeadRef       string `json:"head_ref"`
	BaseSHA       string `json:"base_sha,omitempty"`
	HeadSHA       string `json:"head_sha,omitempty"`
	UniqueCommits int    `json:"unique_commits"`
	Reason        string `json:"reason,omitempty"`
}

// ExitCode maps the head gate result to the CLI exit code.
func (r HeadPrecheckResult) ExitCode() int {
	switch r.Status {
	case StatusHeadOK:
		return ExitOK
	case StatusHeadBlocked:
		return ExitBlocked
	default:
		return ExitError
	}
}

func validHeadRef(ref string) bool {
	return ref != "" && !strings.HasPrefix(ref, "-") && !strings.ContainsAny(ref, " \t\r\n")
}

// PrecheckHead checks that headRef has at least one commit not reachable from
// baseRef. Missing or malformed refs are errors (fail-closed), never a pass.
func PrecheckHead(ctx context.Context, opts HeadPrecheckOptions) (HeadPrecheckResult, error) {
	runner := opts.Runner
	if runner == nil {
		runner = GitRunner{}
	}
	res := HeadPrecheckResult{
		Status: StatusHeadError, OK: false,
		BaseRef: strings.TrimSpace(opts.BaseRef), HeadRef: strings.TrimSpace(opts.HeadRef),
	}
	if strings.TrimSpace(opts.Dir) == "" {
		res.Reason = "directory required"
		return res, errors.New("branchcleanup: enqueue-head requires a directory")
	}
	if !validHeadRef(res.BaseRef) || !validHeadRef(res.HeadRef) {
		res.Reason = "invalid ref"
		return res, fmt.Errorf("branchcleanup: invalid enqueue-head ref base=%q head=%q", res.BaseRef, res.HeadRef)
	}
	resolve := func(ref string) (string, error) {
		cr := runner.Run(ctx, opts.Dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if cr.ExitCode != 0 {
			detail := strings.TrimSpace(cr.Stderr)
			if detail == "" {
				detail = strings.TrimSpace(cr.Stdout)
			}
			if detail == "" {
				detail = "ref not found"
			}
			return "", fmt.Errorf("%s: %s", ref, detail)
		}
		return strings.TrimSpace(cr.Stdout), nil
	}
	baseSHA, err := resolve(res.BaseRef)
	if err != nil {
		res.Reason = err.Error()
		return res, fmt.Errorf("branchcleanup: resolve base %s: %w", res.BaseRef, err)
	}
	headSHA, err := resolve(res.HeadRef)
	if err != nil {
		res.Reason = err.Error()
		return res, fmt.Errorf("branchcleanup: resolve head %s: %w", res.HeadRef, err)
	}
	res.BaseSHA, res.HeadSHA = baseSHA, headSHA
	countRes := runner.Run(ctx, opts.Dir, "rev-list", "--count", baseSHA+".."+headSHA)
	if countRes.ExitCode != 0 {
		detail := strings.TrimSpace(countRes.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(countRes.Stdout)
		}
		res.Reason = detail
		return res, fmt.Errorf("branchcleanup: count unique commits %s..%s: %s", baseSHA, headSHA, detail)
	}
	n, err := strconv.Atoi(strings.TrimSpace(countRes.Stdout))
	if err != nil {
		res.Reason = "invalid rev-list count"
		return res, fmt.Errorf("branchcleanup: parse unique commit count %q: %w", countRes.Stdout, err)
	}
	res.UniqueCommits = n
	if n <= 0 {
		res.Status = StatusHeadBlocked
		res.Reason = "zero unique commits over base"
		return res, nil
	}
	res.Status = StatusHeadOK
	res.OK = true
	return res, nil
}
