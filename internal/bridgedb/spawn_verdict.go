package bridgedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/stickland1101/bridge/internal/spawnverdict"
)

const maxSpawnVerdictJSON = 32 << 10

func spawnVerdictCandidatesJSON(in spawnverdict.Verdict) (string, error) {
	raw, err := json.Marshal(in.CandidateBackends)
	if err != nil {
		return "", fmt.Errorf("%w: candidate_backends json", ErrInvalid)
	}
	if len(raw) > maxSpawnVerdictJSON {
		return "", fmt.Errorf("%w: candidate_backends too large", ErrInvalid)
	}
	return string(raw), nil
}

func scanSpawnVerdict(row interface{ Scan(...any) error }) (spawnverdict.Verdict, error) {
	var out spawnverdict.Verdict
	var candidatesJSON string
	if err := row.Scan(&out.VerdictID, &out.TraceID, &out.ConversationID,
		&out.DispatchID, &out.Wave, &out.Attempt, &out.Outcome,
		&out.ExternalPresent, &out.ExternalID, &out.DurMS, &candidatesJSON,
		&out.SelectedBackend, &out.FailureType, &out.Detail, &out.ObservedAtMS); err != nil {
		return spawnverdict.Verdict{}, err
	}
	if err := json.Unmarshal([]byte(candidatesJSON), &out.CandidateBackends); err != nil {
		return spawnverdict.Verdict{}, fmt.Errorf("bridgedb: decode spawn verdict candidates: %w", err)
	}
	if out.CandidateBackends == nil {
		out.CandidateBackends = []string{}
	}
	return out, nil
}

const spawnVerdictColumns = `verdict_id, trace_id, conversation_id, dispatch_id,
	wave, attempt, outcome, external_present, external_id, dur_ms,
	candidate_backends_json, selected_backend, failure_type, detail, observed_at`

// RecordSpawnVerdict stores one spawn verdict idempotently by verdict_id.
// Repeating the exact record is a no-op; reusing an id with different content
// is ErrConflict. The record is metadata-only and validated before any write.
func (s *Store) RecordSpawnVerdict(ctx context.Context, in spawnverdict.Verdict) (spawnverdict.Verdict, error) {
	if s.degraded != "" {
		return spawnverdict.Verdict{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	in = spawnverdict.Normalize(in)
	if err := spawnverdict.Validate(in); err != nil {
		return spawnverdict.Verdict{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	candidatesJSON, err := spawnVerdictCandidatesJSON(in)
	if err != nil {
		return spawnverdict.Verdict{}, err
	}
	var out spawnverdict.Verdict
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		existing, err := scanSpawnVerdict(tx.QueryRowContext(ctx,
			`SELECT `+spawnVerdictColumns+` FROM spawn_verdicts WHERE verdict_id = ?`, in.VerdictID))
		switch {
		case err == nil:
			if !spawnverdict.Same(existing, in) {
				return ErrConflict
			}
			out = existing
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO spawn_verdicts
			(verdict_id, trace_id, conversation_id, dispatch_id, wave, attempt,
			 outcome, external_present, external_id, dur_ms, candidate_backends_json,
			 selected_backend, failure_type, detail, observed_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.VerdictID, in.TraceID, in.ConversationID, in.DispatchID, in.Wave, in.Attempt,
			in.Outcome, in.ExternalPresent, in.ExternalID, in.DurMS, candidatesJSON,
			in.SelectedBackend, in.FailureType, in.Detail, in.ObservedAtMS, s.nowMS()); err != nil {
			return err
		}
		out = in
		return nil
	})
	if err != nil {
		return spawnverdict.Verdict{}, err
	}
	return out, nil
}

// GetSpawnVerdict returns one verdict by id.
func (s *Store) GetSpawnVerdict(ctx context.Context, verdictID string) (spawnverdict.Verdict, error) {
	verdictID = strings.TrimSpace(verdictID)
	if verdictID == "" || len(verdictID) > spawnverdict.MaxTraceLen {
		return spawnverdict.Verdict{}, ErrInvalid
	}
	if s.degraded != "" {
		return spawnverdict.Verdict{}, ErrSchemaTooNew
	}
	out, err := scanSpawnVerdict(s.db.QueryRowContext(ctx,
		`SELECT `+spawnVerdictColumns+` FROM spawn_verdicts WHERE verdict_id = ?`, verdictID))
	if errors.Is(err, sql.ErrNoRows) {
		return spawnverdict.Verdict{}, ErrNotFound
	}
	if err != nil {
		return spawnverdict.Verdict{}, err
	}
	return out, nil
}

// ListSpawnVerdicts returns newest-first verdicts, optionally filtered by
// trace. limit <= 0 defaults to 20; limits over 200 are rejected.
func (s *Store) ListSpawnVerdicts(ctx context.Context, traceID string, limit int) ([]spawnverdict.Verdict, error) {
	if s.degraded != "" {
		return nil, ErrSchemaTooNew
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		return nil, fmt.Errorf("%w: spawn verdict limit max 200", ErrInvalid)
	}
	traceID = strings.TrimSpace(traceID)
	if len(traceID) > spawnverdict.MaxTraceLen {
		return nil, ErrInvalid
	}
	query := `SELECT ` + spawnVerdictColumns + ` FROM spawn_verdicts`
	args := []any{}
	if traceID != "" {
		query += ` WHERE trace_id = ?`
		args = append(args, traceID)
	}
	query += ` ORDER BY observed_at DESC, verdict_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]spawnverdict.Verdict, 0, limit)
	for rows.Next() {
		rec, err := scanSpawnVerdict(rows)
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
