package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// InstaBox scheduler-entry shadow ledger. Rows are observation only: every
// write pins applied=0 (also enforced by the table CHECK), and a conclusion
// can only be stored at/after the candidate's exit_at_ms.
const (
	IBXShadowProvider = "instabox"
	IBXShadowCredRef  = "cred://cloud/instabox"
)

// IBXShadowCandidate is one registered shadow candidate.
type IBXShadowCandidate struct {
	CandidateID    string `json:"candidate_id"`
	Provider       string `json:"provider"`
	Backend        string `json:"backend"`
	Source         string `json:"source"`
	RuntimeKind    string `json:"runtime_kind"`
	LeaseID        string `json:"lease_id"`
	CredRef        string `json:"cred_ref"`
	RegisteredAtMS int64  `json:"registered_at_ms"`
	ExitAtMS       int64  `json:"exit_at_ms"`
	Applied        bool   `json:"applied"`
	State          string `json:"state"`
	Conclusion     string `json:"conclusion"`
	ConcludedAtMS  int64  `json:"concluded_at_ms"`
	Reason         string `json:"reason"`
}

// IBXShadowUsage is one metered resource sample.
type IBXShadowUsage struct {
	CandidateID     string  `json:"candidate_id"`
	ObservedAtMS    int64   `json:"observed_at_ms"`
	Sessions        int     `json:"sessions"`
	MaxSessions     int     `json:"max_sessions"`
	CPUCores        float64 `json:"cpu_cores"`
	MemTotalMB      int64   `json:"mem_total_mb"`
	MemAvailMB      int64   `json:"mem_avail_mb"`
	Load1           float64 `json:"load1"`
	LeaseRemainingS int64   `json:"lease_remaining_s"`
	Decision        string  `json:"decision"`
	Applied         bool    `json:"applied"`
}

// RegisterIBXShadowCandidate inserts an open candidate. It is idempotent: an
// existing candidate keeps its original registration and exit instant.
func (s *Store) RegisterIBXShadowCandidate(ctx context.Context, c IBXShadowCandidate) (bool, error) {
	if c.Provider == "" {
		c.Provider = IBXShadowProvider
	}
	if c.CredRef == "" {
		c.CredRef = IBXShadowCredRef
	}
	if c.CandidateID == "" || c.Backend == "" {
		return false, fmt.Errorf("ibx shadow register: candidate_id and backend are required")
	}
	if c.RegisteredAtMS <= 0 || c.ExitAtMS <= 0 {
		return false, fmt.Errorf("ibx shadow register: registered_at_ms and exit_at_ms are required")
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO ibx_shadow_candidates
	(candidate_id, provider, backend, source, runtime_kind, lease_id, cred_ref,
	 registered_at_ms, exit_at_ms, applied, state, conclusion, concluded_at_ms, reason)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 'open', '', 0, '')
ON CONFLICT(candidate_id) DO NOTHING`,
		c.CandidateID, c.Provider, c.Backend, c.Source, c.RuntimeKind, c.LeaseID, c.CredRef,
		c.RegisteredAtMS, c.ExitAtMS)
	if err != nil {
		return false, fmt.Errorf("ibx shadow register %s: %w", c.CandidateID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("ibx shadow register %s rows: %w", c.CandidateID, err)
	}
	return n > 0, nil
}

// RecordIBXShadowUsage appends/replaces one metered sample. It refuses to
// meter a candidate that was never registered or was already concluded.
func (s *Store) RecordIBXShadowUsage(ctx context.Context, u IBXShadowUsage) error {
	if u.CandidateID == "" || u.ObservedAtMS <= 0 {
		return fmt.Errorf("ibx shadow usage: candidate_id and observed_at_ms are required")
	}
	var state string
	err := s.db.QueryRowContext(ctx,
		`SELECT state FROM ibx_shadow_candidates WHERE candidate_id = ?`, u.CandidateID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("ibx shadow usage: candidate %s is not registered", u.CandidateID)
	}
	if err != nil {
		return fmt.Errorf("ibx shadow usage lookup %s: %w", u.CandidateID, err)
	}
	if state != "open" {
		return fmt.Errorf("ibx shadow usage: candidate %s is %s", u.CandidateID, state)
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO ibx_shadow_usage
	(candidate_id, observed_at_ms, sessions, max_sessions, cpu_cores,
	 mem_total_mb, mem_avail_mb, load1, lease_remaining_s, decision, applied)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT(candidate_id, observed_at_ms) DO UPDATE SET
	sessions = excluded.sessions,
	max_sessions = excluded.max_sessions,
	cpu_cores = excluded.cpu_cores,
	mem_total_mb = excluded.mem_total_mb,
	mem_avail_mb = excluded.mem_avail_mb,
	load1 = excluded.load1,
	lease_remaining_s = excluded.lease_remaining_s,
	decision = excluded.decision`,
		u.CandidateID, u.ObservedAtMS, u.Sessions, u.MaxSessions, u.CPUCores,
		u.MemTotalMB, u.MemAvailMB, u.Load1, u.LeaseRemainingS, u.Decision)
	if err != nil {
		return fmt.Errorf("ibx shadow usage %s: %w", u.CandidateID, err)
	}
	return nil
}

// ListIBXShadowCandidates returns all registered candidates.
func (s *Store) ListIBXShadowCandidates(ctx context.Context) ([]IBXShadowCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT candidate_id, provider, backend, source, runtime_kind, lease_id, cred_ref,
	registered_at_ms, exit_at_ms, applied, state, conclusion, concluded_at_ms, reason
FROM ibx_shadow_candidates
ORDER BY registered_at_ms, candidate_id`)
	if err != nil {
		return nil, fmt.Errorf("ibx shadow list candidates: %w", err)
	}
	defer rows.Close()
	var out []IBXShadowCandidate
	for rows.Next() {
		var c IBXShadowCandidate
		var applied int
		if err := rows.Scan(&c.CandidateID, &c.Provider, &c.Backend, &c.Source, &c.RuntimeKind,
			&c.LeaseID, &c.CredRef, &c.RegisteredAtMS, &c.ExitAtMS, &applied,
			&c.State, &c.Conclusion, &c.ConcludedAtMS, &c.Reason); err != nil {
			return nil, fmt.Errorf("ibx shadow scan candidate: %w", err)
		}
		c.Applied = applied != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListIBXShadowUsage returns the metered samples for one candidate.
func (s *Store) ListIBXShadowUsage(ctx context.Context, candidateID string) ([]IBXShadowUsage, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT candidate_id, observed_at_ms, sessions, max_sessions, cpu_cores,
	mem_total_mb, mem_avail_mb, load1, lease_remaining_s, decision, applied
FROM ibx_shadow_usage
WHERE candidate_id = ?
ORDER BY observed_at_ms`, candidateID)
	if err != nil {
		return nil, fmt.Errorf("ibx shadow list usage: %w", err)
	}
	defer rows.Close()
	var out []IBXShadowUsage
	for rows.Next() {
		var u IBXShadowUsage
		var applied int
		if err := rows.Scan(&u.CandidateID, &u.ObservedAtMS, &u.Sessions, &u.MaxSessions,
			&u.CPUCores, &u.MemTotalMB, &u.MemAvailMB, &u.Load1, &u.LeaseRemainingS,
			&u.Decision, &applied); err != nil {
			return nil, fmt.Errorf("ibx shadow scan usage: %w", err)
		}
		u.Applied = applied != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

// ConcludeIBXShadowCandidate stores the binary exit conclusion. The SQL
// refuses to conclude an open candidate before its exit instant, so a caller
// clock mistake cannot turn PENDING into KEEP/DROP.
func (s *Store) ConcludeIBXShadowCandidate(ctx context.Context, candidateID, conclusion, reason string, concludedAtMS int64) (bool, error) {
	if conclusion != "KEEP" && conclusion != "DROP" {
		return false, fmt.Errorf("ibx shadow conclude: conclusion %q is not binary", conclusion)
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE ibx_shadow_candidates
SET state = 'concluded', conclusion = ?, concluded_at_ms = ?, reason = ?
WHERE candidate_id = ? AND state = 'open' AND ? >= exit_at_ms`,
		conclusion, concludedAtMS, reason, candidateID, concludedAtMS)
	if err != nil {
		return false, fmt.Errorf("ibx shadow conclude %s: %w", candidateID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("ibx shadow conclude %s rows: %w", candidateID, err)
	}
	return n > 0, nil
}

// IBXShadowNowMS is the millisecond clock used by callers that only have a
// time.Time. Kept here so the ledger and the pure exit rule share one unit.
func IBXShadowNowMS(t time.Time) int64 { return t.UTC().UnixMilli() }
