package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Check conclusions are three-state on purpose: UNKNOWN is never folded into
// PASS. Individual cases additionally keep SKIP so a skipped test is not
// mistaken for an executed pass.
const (
	CheckConclusionPass    = "PASS"
	CheckConclusionFail    = "FAIL"
	CheckConclusionUnknown = "UNKNOWN"
	CheckCaseSkip          = "SKIP"

	checkTriggerLane    = "lane"
	checkTriggerMerge   = "merge"
	checkTriggerDeploy  = "deploy"
	checkTriggerNightly = "nightly"
	checkTriggerWeekly  = "weekly"

	maxCheckSourceRef = 1024
	maxCheckModule    = 512
	maxCheckCaseName  = 512
)

var checkTriggers = map[string]bool{
	checkTriggerLane: true, checkTriggerMerge: true, checkTriggerDeploy: true,
	checkTriggerNightly: true, checkTriggerWeekly: true,
}

// CheckCaseInput is one test/check case attempt. Raw failure text is never
// persisted: only FailureFingerprint (sha256 hex) and SourceRef (a pointer).
type CheckCaseInput struct {
	Name               string `json:"name"`
	Module             string `json:"module,omitempty"`
	Attempt            int    `json:"attempt"`
	Conclusion         string `json:"conclusion"`
	DurationMS         int64  `json:"duration_ms"`
	FailureFingerprint string `json:"failure_fingerprint,omitempty"`
	SourceRef          string `json:"source_ref,omitempty"`
}

// CheckRunInput is one normalized check invocation ready for the ledger.
type CheckRunInput struct {
	RunID       string           `json:"run_id"`
	Repo        string           `json:"repo"`
	Head        string           `json:"head"`
	Suite       string           `json:"suite"`
	Trigger     string           `json:"trigger"`
	LaneID      string           `json:"lane_id,omitempty"`
	StartedAtMS int64            `json:"started_at_ms"`
	DurationMS  int64            `json:"duration_ms"`
	Conclusion  string           `json:"conclusion"`
	Format      string           `json:"format,omitempty"`
	SourceRef   string           `json:"source_ref,omitempty"`
	Cases       []CheckCaseInput `json:"cases"`
}

// CheckRun is the persisted run row (without cases).
type CheckRun struct {
	RunID        string `json:"run_id"`
	StartedAtMS  int64  `json:"started_at_ms"`
	FinishedAtMS int64  `json:"finished_at_ms"`
	Repo         string `json:"repo"`
	Head         string `json:"head"`
	Suite        string `json:"suite"`
	Trigger      string `json:"trigger"`
	LaneID       string `json:"lane_id,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
	Conclusion   string `json:"conclusion"`
	Format       string `json:"format,omitempty"`
	SourceRef    string `json:"source_ref,omitempty"`
	IngestedAtMS int64  `json:"ingested_at_ms"`
}

// CheckLastResult answers "when was this module really tested last, and what
// was the conclusion". Found=false is an explicit no-data answer, not green.
type CheckLastResult struct {
	Found          bool   `json:"found"`
	Module         string `json:"module"`
	RunID          string `json:"run_id,omitempty"`
	Repo           string `json:"repo,omitempty"`
	Head           string `json:"head,omitempty"`
	Suite          string `json:"suite,omitempty"`
	Trigger        string `json:"trigger,omitempty"`
	LaneID         string `json:"lane_id,omitempty"`
	StartedAtMS    int64  `json:"started_at_ms,omitempty"`
	Conclusion     string `json:"conclusion,omitempty"`
	CaseName       string `json:"case_name,omitempty"`
	Attempt        int    `json:"attempt,omitempty"`
	CaseConclusion string `json:"case_conclusion,omitempty"`
}

// CheckRedItem is one run in the red-window view.
type CheckRedItem struct {
	RunID       string `json:"run_id"`
	StartedAtMS int64  `json:"started_at_ms"`
	Conclusion  string `json:"conclusion"`
	Red         bool   `json:"red"`
}

// CheckRedWindow is "of the last N runs touching this module, how many were
// red" plus the rows that were considered.
type CheckRedWindow struct {
	Module       string         `json:"module"`
	Last         int            `json:"last"`
	RunsInWindow int            `json:"runs_in_window"`
	Reds         int            `json:"reds"`
	Items        []CheckRedItem `json:"items"`
}

// CheckExpectedRun is one dead-man expectation.
type CheckExpectedRun struct {
	Name               string `json:"name"`
	ExpectedIntervalMS int64  `json:"expected_interval_ms"`
	GraceMS            int64  `json:"grace_ms"`
	LastRunID          string `json:"last_run_id,omitempty"`
	LastSeenAtMS       int64  `json:"last_seen_at_ms"`
	Enabled            bool   `json:"enabled"`
	UpdatedAtMS        int64  `json:"updated_at_ms"`
}

// ExpectedRunInput is the set/upsert payload. LastRunID optionally advances
// the dead-man row to an already-ingested run.
type ExpectedRunInput struct {
	Name               string
	ExpectedIntervalMS int64
	GraceMS            int64
	Enabled            bool
	LastRunID          string
}

// CheckDeadmanItem is one evaluated expectation. A never-seen expectation is
// overdue by definition; absence is not health.
type CheckDeadmanItem struct {
	Name               string `json:"name"`
	ExpectedIntervalMS int64  `json:"expected_interval_ms"`
	GraceMS            int64  `json:"grace_ms"`
	LastRunID          string `json:"last_run_id,omitempty"`
	LastSeenAtMS       int64  `json:"last_seen_at_ms"`
	Overdue            bool   `json:"overdue"`
	Reason             string `json:"reason"` // never_seen | stale | fresh
	DueAtMS            int64  `json:"due_at_ms"`
}

// CheckFlakyItem groups the same repo/head/suite with conflicting run
// conclusions: a flaky candidate, not a verdict.
type CheckFlakyItem struct {
	Repo        string   `json:"repo"`
	Head        string   `json:"head"`
	Suite       string   `json:"suite"`
	Conclusions []string `json:"conclusions"`
	RunIDs      []string `json:"run_ids"`
}

// CheckStats is the compact ledger census used by fixtures/operations.
type CheckStats struct {
	Runs        int            `json:"runs"`
	Cases       int            `json:"cases"`
	Expected    int            `json:"expected"`
	Conclusions map[string]int `json:"conclusions"`
}

func normalizeCheckConclusion(v string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case CheckConclusionPass:
		return CheckConclusionPass, nil
	case CheckConclusionFail:
		return CheckConclusionFail, nil
	case CheckConclusionUnknown:
		return CheckConclusionUnknown, nil
	}
	return "", fmt.Errorf("%w: check conclusion %q (want PASS/FAIL/UNKNOWN)", ErrInvalid, v)
}

func normalizeCheckCaseConclusion(v string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case CheckConclusionPass:
		return CheckConclusionPass, nil
	case CheckConclusionFail:
		return CheckConclusionFail, nil
	case CheckConclusionUnknown:
		return CheckConclusionUnknown, nil
	case CheckCaseSkip:
		return CheckCaseSkip, nil
	}
	return "", fmt.Errorf("%w: check case conclusion %q (want PASS/FAIL/UNKNOWN/SKIP)", ErrInvalid, v)
}

func checkConclusionSeverity(v string) int {
	switch v {
	case CheckConclusionFail:
		return 2
	case CheckConclusionUnknown:
		return 1
	case CheckConclusionPass:
		return 0
	}
	return -1
}

// DeriveCheckConclusion folds cases into a run verdict. FAIL dominates, then
// UNKNOWN; SKIP is neutral and an all-skip/no-case run is UNKNOWN, not PASS.
func DeriveCheckConclusion(cases []CheckCaseInput) string {
	worst := -1
	for _, c := range cases {
		s := checkConclusionSeverity(c.Conclusion)
		if s > worst {
			worst = s
		}
	}
	switch worst {
	case 2:
		return CheckConclusionFail
	case 1, -1:
		return CheckConclusionUnknown
	default:
		return CheckConclusionPass
	}
}

// DeriveCheckRunID is the deterministic identity used by adapters that do not
// carry a native run id: the same repo/head/suite/trigger/lane/start re-ingests
// to the same run instead of double counting.
func DeriveCheckRunID(repo, head, suite, trigger, lane string, startedAtMS int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%d",
		repo, head, suite, trigger, lane, startedAtMS)))
	return "auto-" + hex.EncodeToString(sum[:16])
}

func normalizeCheckRunInput(in CheckRunInput) (CheckRunInput, error) {
	in.RunID = strings.TrimSpace(in.RunID)
	in.Repo = strings.TrimSpace(in.Repo)
	in.Head = strings.TrimSpace(in.Head)
	in.Suite = strings.TrimSpace(in.Suite)
	in.LaneID = strings.TrimSpace(in.LaneID)
	in.Format = strings.TrimSpace(in.Format)
	in.SourceRef = strings.TrimSpace(in.SourceRef)
	in.Trigger = strings.ToLower(strings.TrimSpace(in.Trigger))
	if in.RunID == "" || len(in.RunID) > 200 {
		return CheckRunInput{}, fmt.Errorf("%w: check run_id length", ErrInvalid)
	}
	if in.Repo == "" || len(in.Repo) > 200 {
		return CheckRunInput{}, fmt.Errorf("%w: check repo length", ErrInvalid)
	}
	if in.Head == "" || len(in.Head) > 200 {
		return CheckRunInput{}, fmt.Errorf("%w: check head length", ErrInvalid)
	}
	if in.Suite == "" || len(in.Suite) > 200 {
		return CheckRunInput{}, fmt.Errorf("%w: check suite length", ErrInvalid)
	}
	if !checkTriggers[in.Trigger] {
		return CheckRunInput{}, fmt.Errorf("%w: check trigger %q (want lane|merge|deploy|nightly|weekly)", ErrInvalid, in.Trigger)
	}
	if len(in.LaneID) > 200 {
		return CheckRunInput{}, fmt.Errorf("%w: check lane_id length", ErrInvalid)
	}
	if in.StartedAtMS <= 0 {
		return CheckRunInput{}, fmt.Errorf("%w: check started_at_ms required", ErrInvalid)
	}
	if in.DurationMS < 0 {
		return CheckRunInput{}, fmt.Errorf("%w: check duration_ms", ErrInvalid)
	}
	if in.StartedAtMS > int64(^uint64(0)>>1)-in.DurationMS {
		return CheckRunInput{}, fmt.Errorf("%w: check time overflow", ErrInvalid)
	}
	if len(in.Format) > 64 || len(in.SourceRef) > maxCheckSourceRef {
		return CheckRunInput{}, fmt.Errorf("%w: check source bounds", ErrInvalid)
	}

	seen := map[string]bool{}
	cases := make([]CheckCaseInput, 0, len(in.Cases))
	for i, c := range in.Cases {
		c.Name = strings.TrimSpace(c.Name)
		c.Module = strings.TrimSpace(c.Module)
		c.SourceRef = strings.TrimSpace(c.SourceRef)
		if c.Name == "" || len(c.Name) > maxCheckCaseName {
			return CheckRunInput{}, fmt.Errorf("%w: check case[%d] name", ErrInvalid, i)
		}
		if len(c.Module) > maxCheckModule {
			return CheckRunInput{}, fmt.Errorf("%w: check case[%d] module", ErrInvalid, i)
		}
		if c.Attempt == 0 {
			c.Attempt = 1
		}
		if c.Attempt < 1 {
			return CheckRunInput{}, fmt.Errorf("%w: check case[%d] attempt", ErrInvalid, i)
		}
		conc, err := normalizeCheckCaseConclusion(c.Conclusion)
		if err != nil {
			return CheckRunInput{}, err
		}
		c.Conclusion = conc
		if c.DurationMS < 0 {
			return CheckRunInput{}, fmt.Errorf("%w: check case[%d] duration", ErrInvalid, i)
		}
		c.FailureFingerprint = strings.ToLower(strings.TrimSpace(c.FailureFingerprint))
		if c.FailureFingerprint != "" && !isLowerHex64(c.FailureFingerprint) {
			return CheckRunInput{}, fmt.Errorf("%w: check case[%d] failure fingerprint must be 64 lowercase hex", ErrInvalid, i)
		}
		if len(c.SourceRef) > maxCheckSourceRef {
			return CheckRunInput{}, fmt.Errorf("%w: check case[%d] source_ref", ErrInvalid, i)
		}
		key := c.Module + "\x00" + c.Name + "\x00" + fmt.Sprint(c.Attempt)
		if seen[key] {
			return CheckRunInput{}, fmt.Errorf("%w: duplicate check case %q attempt %d", ErrInvalid, c.Name, c.Attempt)
		}
		seen[key] = true
		cases = append(cases, c)
	}
	sort.Slice(cases, func(i, j int) bool {
		if cases[i].Module != cases[j].Module {
			return cases[i].Module < cases[j].Module
		}
		if cases[i].Name != cases[j].Name {
			return cases[i].Name < cases[j].Name
		}
		return cases[i].Attempt < cases[j].Attempt
	})
	in.Cases = cases

	derived := DeriveCheckConclusion(cases)
	if strings.TrimSpace(in.Conclusion) == "" {
		in.Conclusion = derived
	} else {
		conc, err := normalizeCheckConclusion(in.Conclusion)
		if err != nil {
			return CheckRunInput{}, err
		}
		if checkConclusionSeverity(conc) < checkConclusionSeverity(derived) {
			return CheckRunInput{}, fmt.Errorf("%w: check conclusion %s is greener than case-derived %s", ErrInvalid, conc, derived)
		}
		in.Conclusion = conc
	}
	return in, nil
}

func sameCheckRunInput(a, b CheckRunInput) bool {
	return reflect.DeepEqual(a, b)
}

func checkRunFromInput(in CheckRunInput, ingestedAtMS int64) CheckRun {
	return CheckRun{
		RunID: in.RunID, StartedAtMS: in.StartedAtMS, FinishedAtMS: in.StartedAtMS + in.DurationMS,
		Repo: in.Repo, Head: in.Head, Suite: in.Suite, Trigger: in.Trigger, LaneID: in.LaneID,
		DurationMS: in.DurationMS, Conclusion: in.Conclusion, Format: in.Format,
		SourceRef: in.SourceRef, IngestedAtMS: ingestedAtMS,
	}
}

const checkRunColumns = `run_id, started_at_ms, finished_at_ms, repo, head_sha, suite,
	trigger_source, lane_id, duration_ms, conclusion, input_format, source_ref, ingested_at_ms`

func scanCheckRun(row interface{ Scan(...any) error }) (CheckRun, error) {
	var out CheckRun
	err := row.Scan(&out.RunID, &out.StartedAtMS, &out.FinishedAtMS, &out.Repo, &out.Head,
		&out.Suite, &out.Trigger, &out.LaneID, &out.DurationMS, &out.Conclusion,
		&out.Format, &out.SourceRef, &out.IngestedAtMS)
	return out, err
}

func loadCheckRunInput(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, runID string) (CheckRun, CheckRunInput, error) {
	run, err := scanCheckRun(q.QueryRowContext(ctx, `SELECT `+checkRunColumns+` FROM check_runs WHERE run_id = ?`, runID))
	if err != nil {
		return CheckRun{}, CheckRunInput{}, err
	}
	in := CheckRunInput{
		RunID: run.RunID, Repo: run.Repo, Head: run.Head, Suite: run.Suite, Trigger: run.Trigger,
		LaneID: run.LaneID, StartedAtMS: run.StartedAtMS, DurationMS: run.DurationMS,
		Conclusion: run.Conclusion, Format: run.Format, SourceRef: run.SourceRef,
	}
	rows, err := q.QueryContext(ctx, `SELECT case_name, module, attempt, conclusion, duration_ms,
		failure_fingerprint, source_ref FROM check_cases WHERE run_id = ? ORDER BY module, case_name, attempt`, runID)
	if err != nil {
		return CheckRun{}, CheckRunInput{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var c CheckCaseInput
		if err := rows.Scan(&c.Name, &c.Module, &c.Attempt, &c.Conclusion, &c.DurationMS,
			&c.FailureFingerprint, &c.SourceRef); err != nil {
			return CheckRun{}, CheckRunInput{}, err
		}
		in.Cases = append(in.Cases, c)
	}
	if err := rows.Err(); err != nil {
		return CheckRun{}, CheckRunInput{}, err
	}
	return run, in, nil
}

// IngestCheckRun writes one run and its cases in a single transaction. The
// second return value is false for an exact re-ingest (idempotent no-op).
// Reusing a run_id with different content is ErrConflict and changes nothing.
func (s *Store) IngestCheckRun(ctx context.Context, in CheckRunInput) (CheckRun, bool, error) {
	if s.degraded != "" {
		return CheckRun{}, false, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	in, err := normalizeCheckRunInput(in)
	if err != nil {
		return CheckRun{}, false, err
	}
	now := s.nowMS()
	var out CheckRun
	ingested := false
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		existingRun, existing, err := loadCheckRunInput(ctx, tx, in.RunID)
		switch {
		case err == nil:
			if !sameCheckRunInput(existing, in) {
				return fmt.Errorf("%w: check run %s already exists with different content", ErrConflict, in.RunID)
			}
			out = existingRun
			return nil
		case errors.Is(err, sql.ErrNoRows):
		default:
			return err
		}
		out = checkRunFromInput(in, now)
		if _, err := tx.ExecContext(ctx, `INSERT INTO check_runs
			(run_id, started_at_ms, finished_at_ms, repo, head_sha, suite, trigger_source,
			 lane_id, duration_ms, conclusion, input_format, source_ref, ingested_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			out.RunID, out.StartedAtMS, out.FinishedAtMS, out.Repo, out.Head, out.Suite,
			out.Trigger, out.LaneID, out.DurationMS, out.Conclusion, out.Format,
			out.SourceRef, out.IngestedAtMS); err != nil {
			return err
		}
		for _, c := range in.Cases {
			if _, err := tx.ExecContext(ctx, `INSERT INTO check_cases
				(run_id, case_name, module, attempt, conclusion, duration_ms,
				 failure_fingerprint, source_ref)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				in.RunID, c.Name, c.Module, c.Attempt, c.Conclusion, c.DurationMS,
				c.FailureFingerprint, c.SourceRef); err != nil {
				return err
			}
		}
		// Advance the matching expectation only forward. A late ingest of an
		// older run must never resurrect a dead-man row.
		if _, err := tx.ExecContext(ctx, `UPDATE expected_runs
			SET last_run_id = ?, last_seen_at_ms = ?, updated_at_ms = ?
			WHERE name = ? AND enabled = 1 AND last_seen_at_ms <= ?`,
			in.RunID, in.StartedAtMS, now, in.Suite, in.StartedAtMS); err != nil {
			return err
		}
		ingested = true
		return nil
	})
	if err != nil {
		return CheckRun{}, false, err
	}
	return out, ingested, nil
}

// LastCheckForModule returns the newest case row for a module. A missing row is
// reported as Found=false with no conclusion, never as PASS.
func (s *Store) LastCheckForModule(ctx context.Context, module string) (CheckLastResult, error) {
	module = strings.TrimSpace(module)
	out := CheckLastResult{Module: module}
	if module == "" || len(module) > maxCheckModule {
		return out, fmt.Errorf("%w: check module", ErrInvalid)
	}
	if s.degraded != "" {
		return out, ErrSchemaTooNew
	}
	err := s.db.QueryRowContext(ctx, `SELECT r.run_id, r.repo, r.head_sha, r.suite, r.trigger_source,
			r.lane_id, r.started_at_ms, r.conclusion, c.case_name, c.attempt, c.conclusion
		FROM check_cases c JOIN check_runs r ON r.run_id = c.run_id
		WHERE c.module = ?
		ORDER BY r.started_at_ms DESC, r.run_id DESC, c.attempt DESC, c.case_name ASC LIMIT 1`, module).
		Scan(&out.RunID, &out.Repo, &out.Head, &out.Suite, &out.Trigger, &out.LaneID,
			&out.StartedAtMS, &out.Conclusion, &out.CaseName, &out.Attempt, &out.CaseConclusion)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Found = true
	return out, nil
}

// CheckReds looks at the newest N runs that touched a module and counts red
// runs. limit <= 0 defaults to 10; > 200 is rejected.
func (s *Store) CheckReds(ctx context.Context, module string, limit int) (CheckRedWindow, error) {
	module = strings.TrimSpace(module)
	out := CheckRedWindow{Module: module, Last: limit, Items: []CheckRedItem{}}
	if module == "" || len(module) > maxCheckModule {
		return out, fmt.Errorf("%w: check module", ErrInvalid)
	}
	if limit <= 0 {
		limit = 10
		out.Last = limit
	}
	if limit > 200 {
		return out, fmt.Errorf("%w: check reds limit max 200", ErrInvalid)
	}
	if s.degraded != "" {
		return out, ErrSchemaTooNew
	}
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, started_at_ms, conclusion FROM (
			SELECT DISTINCT r.run_id, r.started_at_ms, r.conclusion
			FROM check_cases c JOIN check_runs r ON r.run_id = c.run_id
			WHERE c.module = ?
			ORDER BY r.started_at_ms DESC, r.run_id DESC
			LIMIT ?
		) ORDER BY started_at_ms DESC, run_id DESC`, module, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var it CheckRedItem
		if err := rows.Scan(&it.RunID, &it.StartedAtMS, &it.Conclusion); err != nil {
			return out, err
		}
		it.Red = it.Conclusion == CheckConclusionFail
		if it.Red {
			out.Reds++
		}
		out.Items = append(out.Items, it)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.RunsInWindow = len(out.Items)
	return out, nil
}

// SetExpectedRun upserts one dead-man expectation. LastRunID, when set, must
// name an already-ingested run and becomes the last-seen row.
func (s *Store) SetExpectedRun(ctx context.Context, in ExpectedRunInput) (CheckExpectedRun, error) {
	if s.degraded != "" {
		return CheckExpectedRun{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	in.Name = strings.TrimSpace(in.Name)
	in.LastRunID = strings.TrimSpace(in.LastRunID)
	if in.Name == "" || len(in.Name) > 200 {
		return CheckExpectedRun{}, fmt.Errorf("%w: expected run name", ErrInvalid)
	}
	if in.ExpectedIntervalMS <= 0 {
		return CheckExpectedRun{}, fmt.Errorf("%w: expected interval must be > 0", ErrInvalid)
	}
	if in.GraceMS < 0 {
		return CheckExpectedRun{}, fmt.Errorf("%w: expected grace", ErrInvalid)
	}
	now := s.nowMS()
	var out CheckExpectedRun
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var lastRunID string
		var lastSeen int64
		err := tx.QueryRowContext(ctx, `SELECT last_run_id, last_seen_at_ms FROM expected_runs WHERE name = ?`, in.Name).
			Scan(&lastRunID, &lastSeen)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if in.LastRunID != "" {
			lastRunID = in.LastRunID
			if err := tx.QueryRowContext(ctx, `SELECT started_at_ms FROM check_runs WHERE run_id = ?`, lastRunID).
				Scan(&lastSeen); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("%w: check run %s", ErrNotFound, lastRunID)
				}
				return err
			}
		} else if lastRunID == "" {
			// First configuration: adopt the newest already-ingested run with
			// the same suite so the dead-man row starts from real evidence.
			err := tx.QueryRowContext(ctx, `SELECT run_id, started_at_ms FROM check_runs
				WHERE suite = ? ORDER BY started_at_ms DESC, run_id DESC LIMIT 1`, in.Name).
				Scan(&lastRunID, &lastSeen)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		enabled := 0
		if in.Enabled {
			enabled = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO expected_runs
			(name, expected_interval_ms, grace_ms, last_run_id, last_seen_at_ms, enabled, updated_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET
				expected_interval_ms = excluded.expected_interval_ms,
				grace_ms = excluded.grace_ms,
				last_run_id = excluded.last_run_id,
				last_seen_at_ms = excluded.last_seen_at_ms,
				enabled = excluded.enabled,
				updated_at_ms = excluded.updated_at_ms`,
			in.Name, in.ExpectedIntervalMS, in.GraceMS, lastRunID, lastSeen, enabled, now); err != nil {
			return err
		}
		out, err = scanExpectedRun(tx.QueryRowContext(ctx, `SELECT name, expected_interval_ms, grace_ms,
			last_run_id, last_seen_at_ms, enabled, updated_at_ms FROM expected_runs WHERE name = ?`, in.Name))
		return err
	})
	if err != nil {
		return CheckExpectedRun{}, err
	}
	return out, nil
}

func scanExpectedRun(row interface{ Scan(...any) error }) (CheckExpectedRun, error) {
	var out CheckExpectedRun
	var enabled int
	err := row.Scan(&out.Name, &out.ExpectedIntervalMS, &out.GraceMS, &out.LastRunID,
		&out.LastSeenAtMS, &enabled, &out.UpdatedAtMS)
	out.Enabled = enabled == 1
	return out, err
}

// ListExpectedRuns returns all dead-man expectations ordered by name.
func (s *Store) ListExpectedRuns(ctx context.Context) ([]CheckExpectedRun, error) {
	if s.degraded != "" {
		return nil, ErrSchemaTooNew
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name, expected_interval_ms, grace_ms,
		last_run_id, last_seen_at_ms, enabled, updated_at_ms FROM expected_runs ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CheckExpectedRun{}
	for rows.Next() {
		rec, err := scanExpectedRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// EvaluateDeadman classifies every enabled expectation at nowMS. A row with no
// last run is never_seen and overdue; a row past last_seen+interval+grace is
// stale and overdue. Only fresh is healthy.
func (s *Store) EvaluateDeadman(ctx context.Context, nowMS int64) ([]CheckDeadmanItem, error) {
	if nowMS <= 0 {
		nowMS = s.nowMS()
	}
	if s.degraded != "" {
		return nil, ErrSchemaTooNew
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name, expected_interval_ms, grace_ms,
		last_run_id, last_seen_at_ms FROM expected_runs WHERE enabled = 1 ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CheckDeadmanItem{}
	for rows.Next() {
		var it CheckDeadmanItem
		if err := rows.Scan(&it.Name, &it.ExpectedIntervalMS, &it.GraceMS, &it.LastRunID, &it.LastSeenAtMS); err != nil {
			return nil, err
		}
		switch {
		case it.LastSeenAtMS <= 0:
			it.Overdue, it.Reason = true, "never_seen"
		default:
			it.DueAtMS = it.LastSeenAtMS + it.ExpectedIntervalMS + it.GraceMS
			if nowMS > it.DueAtMS {
				it.Overdue, it.Reason = true, "stale"
			} else {
				it.Reason = "fresh"
			}
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Overdue != out[j].Overdue {
			return out[i].Overdue
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// FlakyCheckCandidates lists repo/head/suite groups whose runs disagree. It is
// a candidate view only; it does not retry or auto-close anything.
func (s *Store) FlakyCheckCandidates(ctx context.Context, limit int) ([]CheckFlakyItem, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		return nil, fmt.Errorf("%w: flaky limit max 200", ErrInvalid)
	}
	if s.degraded != "" {
		return nil, ErrSchemaTooNew
	}
	rows, err := s.db.QueryContext(ctx, `SELECT repo, head_sha, suite
		FROM check_runs GROUP BY repo, head_sha, suite
		HAVING COUNT(DISTINCT conclusion) > 1
		ORDER BY MAX(started_at_ms) DESC, repo, head_sha, suite LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	type group struct{ repo, head, suite string }
	groups := []group{}
	for rows.Next() {
		var g group
		if err := rows.Scan(&g.repo, &g.head, &g.suite); err != nil {
			rows.Close()
			return nil, err
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]CheckFlakyItem, 0, len(groups))
	for _, g := range groups {
		it := CheckFlakyItem{Repo: g.repo, Head: g.head, Suite: g.suite}
		seen := map[string]bool{}
		rrows, err := s.db.QueryContext(ctx, `SELECT run_id, conclusion FROM check_runs
			WHERE repo = ? AND head_sha = ? AND suite = ? ORDER BY started_at_ms, run_id`,
			g.repo, g.head, g.suite)
		if err != nil {
			return nil, err
		}
		for rrows.Next() {
			var runID, conc string
			if err := rrows.Scan(&runID, &conc); err != nil {
				rrows.Close()
				return nil, err
			}
			it.RunIDs = append(it.RunIDs, runID)
			if !seen[conc] {
				seen[conc] = true
				it.Conclusions = append(it.Conclusions, conc)
			}
		}
		if err := rrows.Err(); err != nil {
			rrows.Close()
			return nil, err
		}
		rrows.Close()
		sort.Strings(it.Conclusions)
		out = append(out, it)
	}
	return out, nil
}

// CheckStats returns ledger counts without touching production paths.
func (s *Store) CheckStats(ctx context.Context) (CheckStats, error) {
	out := CheckStats{Conclusions: map[string]int{}}
	if s.degraded != "" {
		return out, ErrSchemaTooNew
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM check_runs`).Scan(&out.Runs); err != nil {
		return out, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM check_cases`).Scan(&out.Cases); err != nil {
		return out, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM expected_runs`).Scan(&out.Expected); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT conclusion, COUNT(*) FROM check_runs GROUP BY conclusion`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var conc string
		var n int
		if err := rows.Scan(&conc, &n); err != nil {
			return out, err
		}
		out.Conclusions[conc] = n
	}
	return out, rows.Err()
}
