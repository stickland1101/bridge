package bridgedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// Deploy canary verdict constants. A pass requires all four probes to pass and
// no rollback attempt; a fail requires at least one failed probe and a recorded
// rollback attempt, so the persisted row cannot claim a lying verdict shape.
const (
	DeployCanaryPass    = "pass"
	DeployCanaryFail    = "fail"
	DeployCanaryUnknown = "unknown"

	maxDeployCanaryJSON = 16384
)

var deployCanaryRequiredChecks = []string{
	"spawn",
	"capability_exact_repo",
	"four_repo_read",
	"insteadof",
}

// DeployCanaryResult is the unified-DB record for one post-deploy canary run.
// It records only names, booleans, durations, versions/paths and redacted
// reason text; credential tokens or transcript content must never be stored.
type DeployCanaryResult struct {
	RunID        string                       `json:"run_id"`
	ObservedAtMS int64                        `json:"observed_at_ms"`
	Tag          string                       `json:"tag"`
	SHA256       string                       `json:"sha256"`
	ImageBefore  string                       `json:"image_before,omitempty"`
	ImageAfter   string                       `json:"image_after,omitempty"`
	Checks       map[string]DeployCanaryCheck `json:"checks"`
	Overall      string                       `json:"overall"`
	Rollback     DeployCanaryRollback         `json:"rollback"`
	Alarm        DeployCanaryAlarm            `json:"alarm"`
}

// DeployCanaryCheck is one independently judged post-deploy probe.
type DeployCanaryCheck struct {
	OK         bool   `json:"ok"`
	Unknown    bool   `json:"unknown,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Reason     string `json:"reason"`
}

// DeployCanaryRollback records the one automatic rollback attempt (control
// image tag plus the whole acp-remote cache binary set via sync manifest).
type DeployCanaryRollback struct {
	Attempted  bool   `json:"attempted"`
	OK         bool   `json:"ok"`
	Command    string `json:"command,omitempty"`
	ExitCode   int    `json:"exit_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Manifest   string `json:"manifest,omitempty"`
}

// DeployCanaryAlarm records the one alarm delivery attempt (or local-file
// fallback) made for a failed canary.
type DeployCanaryAlarm struct {
	Delivered bool   `json:"delivered"`
	Channel   string `json:"channel,omitempty"`
	Error     string `json:"error,omitempty"`
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func normalizeDeployCanaryResult(in DeployCanaryResult, now int64) (DeployCanaryResult, error) {
	in.RunID = strings.TrimSpace(in.RunID)
	in.Tag = strings.TrimSpace(in.Tag)
	if len(in.RunID) == 0 || len(in.RunID) > 256 {
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary run_id length", ErrInvalid)
	}
	if len(in.Tag) == 0 || len(in.Tag) > 256 {
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary tag length", ErrInvalid)
	}
	if !isLowerHex64(in.SHA256) {
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary sha256 must be 64 lowercase hex", ErrInvalid)
	}
	if len(in.ImageBefore) > 512 || len(in.ImageAfter) > 512 {
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary image reference too long", ErrInvalid)
	}
	if in.ObservedAtMS <= 0 {
		in.ObservedAtMS = now
	}
	if len(in.Checks) != len(deployCanaryRequiredChecks) {
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary requires exactly %d checks", ErrInvalid, len(deployCanaryRequiredChecks))
	}
	checks := make(map[string]DeployCanaryCheck, len(deployCanaryRequiredChecks))
	for _, name := range deployCanaryRequiredChecks {
		c, ok := in.Checks[name]
		if !ok {
			return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary missing check %q", ErrInvalid, name)
		}
		if c.DurationMS < 0 || len(c.Reason) > 1024 {
			return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary check %q bounds", ErrInvalid, name)
		}
		checks[name] = c
	}
	in.Checks = checks
	if in.Rollback.DurationMS < 0 || len(in.Rollback.Reason) > 1024 ||
		len(in.Rollback.Command) > 1024 || len(in.Rollback.Manifest) > 1024 {
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary rollback bounds", ErrInvalid)
	}
	if len(in.Alarm.Channel) > 1024 || len(in.Alarm.Error) > 1024 {
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary alarm bounds", ErrInvalid)
	}
	switch in.Overall {
	case DeployCanaryPass:
		for _, name := range deployCanaryRequiredChecks {
			if !checks[name].OK || checks[name].Unknown {
				return DeployCanaryResult{}, fmt.Errorf("%w: passing canary has failed/unknown check %q", ErrInvalid, name)
			}
		}
		if in.Rollback.Attempted {
			return DeployCanaryResult{}, fmt.Errorf("%w: passing canary must not attempt rollback", ErrInvalid)
		}
	case DeployCanaryFail:
		failed := false
		for _, name := range deployCanaryRequiredChecks {
			if !checks[name].OK && !checks[name].Unknown {
				failed = true
				break
			}
		}
		if !failed {
			return DeployCanaryResult{}, fmt.Errorf("%w: failing canary requires a failed check", ErrInvalid)
		}
		if !in.Rollback.Attempted {
			return DeployCanaryResult{}, fmt.Errorf("%w: failing canary requires rollback attempt", ErrInvalid)
		}
	case DeployCanaryUnknown:
		indeterminate := false
		for _, name := range deployCanaryRequiredChecks {
			if checks[name].Unknown {
				indeterminate = true
				if checks[name].OK {
					return DeployCanaryResult{}, fmt.Errorf("%w: unknown check %q must not claim ok", ErrInvalid, name)
				}
			}
			if !checks[name].OK && !checks[name].Unknown {
				return DeployCanaryResult{}, fmt.Errorf("%w: unknown canary has definite failure %q", ErrInvalid, name)
			}
		}
		if !indeterminate {
			return DeployCanaryResult{}, fmt.Errorf("%w: unknown canary requires an unknown check", ErrInvalid)
		}
		if in.Rollback.Attempted {
			return DeployCanaryResult{}, fmt.Errorf("%w: unknown canary must not attempt rollback", ErrInvalid)
		}
	default:
		return DeployCanaryResult{}, fmt.Errorf("%w: deploy canary overall must be pass, fail or unknown", ErrInvalid)
	}
	return in, nil
}

func deployCanaryJSON(in DeployCanaryResult) (checksJSON, rollbackJSON, alarmJSON string, err error) {
	checksRaw, err := json.Marshal(in.Checks)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: checks json", ErrInvalid)
	}
	rollbackRaw, err := json.Marshal(in.Rollback)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: rollback json", ErrInvalid)
	}
	alarmRaw, err := json.Marshal(in.Alarm)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: alarm json", ErrInvalid)
	}
	if len(checksRaw) > maxDeployCanaryJSON || len(rollbackRaw) > maxDeployCanaryJSON || len(alarmRaw) > maxDeployCanaryJSON {
		return "", "", "", fmt.Errorf("%w: deploy canary json section too large", ErrInvalid)
	}
	return string(checksRaw), string(rollbackRaw), string(alarmRaw), nil
}

func scanDeployCanary(row interface{ Scan(...any) error }) (DeployCanaryResult, error) {
	var out DeployCanaryResult
	var checksJSON, rollbackJSON, alarmJSON string
	if err := row.Scan(&out.RunID, &out.ObservedAtMS, &out.Tag, &out.SHA256,
		&out.ImageBefore, &out.ImageAfter, &out.Overall,
		&checksJSON, &rollbackJSON, &alarmJSON); err != nil {
		return DeployCanaryResult{}, err
	}
	if err := json.Unmarshal([]byte(checksJSON), &out.Checks); err != nil {
		return DeployCanaryResult{}, fmt.Errorf("bridgedb: decode deploy canary checks: %w", err)
	}
	if err := json.Unmarshal([]byte(rollbackJSON), &out.Rollback); err != nil {
		return DeployCanaryResult{}, fmt.Errorf("bridgedb: decode deploy canary rollback: %w", err)
	}
	if err := json.Unmarshal([]byte(alarmJSON), &out.Alarm); err != nil {
		return DeployCanaryResult{}, fmt.Errorf("bridgedb: decode deploy canary alarm: %w", err)
	}
	if out.Checks == nil {
		out.Checks = map[string]DeployCanaryCheck{}
	}
	return out, nil
}

func sameDeployCanaryResult(a, b DeployCanaryResult) bool {
	return a.RunID == b.RunID && a.ObservedAtMS == b.ObservedAtMS && a.Tag == b.Tag &&
		a.SHA256 == b.SHA256 && a.ImageBefore == b.ImageBefore && a.ImageAfter == b.ImageAfter &&
		a.Overall == b.Overall && reflect.DeepEqual(a.Checks, b.Checks) &&
		a.Rollback == b.Rollback && a.Alarm == b.Alarm
}

// RecordDeployCanaryResult stores one deploy canary result idempotently by
// run_id. Repeating the exact same record is a no-op; reusing a run_id with
// different content is ErrConflict.
func (s *Store) RecordDeployCanaryResult(ctx context.Context, in DeployCanaryResult) (DeployCanaryResult, error) {
	if s.degraded != "" {
		return DeployCanaryResult{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	now := s.nowMS()
	in, err := normalizeDeployCanaryResult(in, now)
	if err != nil {
		return DeployCanaryResult{}, err
	}
	checksJSON, rollbackJSON, alarmJSON, err := deployCanaryJSON(in)
	if err != nil {
		return DeployCanaryResult{}, err
	}
	var out DeployCanaryResult
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		existing, err := scanDeployCanary(tx.QueryRowContext(ctx, `SELECT
			run_id, observed_at_ms, tag, sha256, image_before, image_after, overall,
			checks_json, rollback_json, alarm_json
			FROM deploy_canary_results WHERE run_id = ?`, in.RunID))
		switch {
		case err == nil:
			if !sameDeployCanaryResult(existing, in) {
				return ErrConflict
			}
			out = existing
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_canary_results
			(run_id, observed_at_ms, created_at_ms, tag, sha256, image_before, image_after,
			 overall, checks_json, rollback_json, alarm_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.RunID, in.ObservedAtMS, now, in.Tag, in.SHA256, in.ImageBefore, in.ImageAfter,
			in.Overall, checksJSON, rollbackJSON, alarmJSON); err != nil {
			return err
		}
		out = in
		return nil
	})
	if err != nil {
		return DeployCanaryResult{}, err
	}
	return out, nil
}

// GetDeployCanaryResult returns one persisted canary run by id.
func (s *Store) GetDeployCanaryResult(ctx context.Context, runID string) (DeployCanaryResult, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" || len(runID) > 256 {
		return DeployCanaryResult{}, ErrInvalid
	}
	if s.degraded != "" {
		return DeployCanaryResult{}, ErrSchemaTooNew
	}
	out, err := scanDeployCanary(s.db.QueryRowContext(ctx, `SELECT
		run_id, observed_at_ms, tag, sha256, image_before, image_after, overall,
		checks_json, rollback_json, alarm_json
		FROM deploy_canary_results WHERE run_id = ?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return DeployCanaryResult{}, ErrNotFound
	}
	if err != nil {
		return DeployCanaryResult{}, err
	}
	return out, nil
}

// ListDeployCanaryResults returns newest-first canary results. limit <= 0
// defaults to 20; limits over 200 are rejected.
func (s *Store) ListDeployCanaryResults(ctx context.Context, limit int) ([]DeployCanaryResult, error) {
	if s.degraded != "" {
		return nil, ErrSchemaTooNew
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		return nil, fmt.Errorf("%w: deploy canary limit max 200", ErrInvalid)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT
		run_id, observed_at_ms, tag, sha256, image_before, image_after, overall,
		checks_json, rollback_json, alarm_json
		FROM deploy_canary_results
		ORDER BY observed_at_ms DESC, run_id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DeployCanaryResult, 0, limit)
	for rows.Next() {
		rec, err := scanDeployCanary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
