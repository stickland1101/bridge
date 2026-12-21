package bridgedb

// Phase-1 legacy lane-queue bridge: import/mirror current rows without copying
// prompts. Only prompt_ref and a one-way prompt hash may enter payload_json.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// LaneQueueQuery filters current lane_queue rows for dash/list readers.
type LaneQueueQuery struct {
	State string
	Limit int
}

// LaneQueueStats is the subset of lanequeue.Stats derivable from lane_queue.
type LaneQueueStats struct {
	Total          int   `json:"total"`
	Queued         int   `json:"queued"`
	Granted        int   `json:"granted"`
	Dispatched     int   `json:"dispatched"`
	Completed      int   `json:"completed"`
	Cancelled      int   `json:"cancelled"`
	Expired        int   `json:"expired"`
	Failed         int   `json:"failed"`
	Unknown        int   `json:"unknown"`
	Depth          int   `json:"depth"`
	OldestQueuedAt int64 `json:"oldest_queued_at,omitempty"`
	LegacyMirrors  int   `json:"-"` // read preference may use only a mirror-only view
}

// UpsertLaneTicket writes only legacy mirror rows. A snapshot replaces the
// row only if its (epoch, updated_at) is newer (an omitted token hash is
// retained within the same epoch). A high timestamp on an old epoch cannot
// overwrite a newer attempt's state or ownership.
func (s *Store) UpsertLaneTicket(ctx context.Context, in LaneTicket) (LaneTicket, error) {
	if s.degraded != "" {
		return LaneTicket{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	in.TicketID = strings.TrimSpace(in.TicketID)
	in.DispatchID = strings.TrimSpace(in.DispatchID)
	if in.TicketID == "" || len(in.TicketID) > 256 {
		return LaneTicket{}, fmt.Errorf("%w: ticket_id must be 1..256 bytes", ErrInvalid)
	}
	if in.DispatchID == "" || len(in.DispatchID) > 512 {
		return LaneTicket{}, fmt.Errorf("%w: dispatch_id must be 1..512 bytes", ErrInvalid)
	}
	if !validLaneState(in.State) {
		return LaneTicket{}, fmt.Errorf("%w: lane state %q", ErrInvalid, in.State)
	}
	if in.MaxAttempts <= 0 {
		in.MaxAttempts = defaultMaxAttempts
	}
	if in.EstMB < 0 || in.Epoch < 0 {
		return LaneTicket{}, fmt.Errorf("%w: est_mb and epoch must be >= 0", ErrInvalid)
	}
	payload, err := normalizeJSON(in.PayloadJSON, maxLanePayloadBytes)
	if err != nil {
		return LaneTicket{}, err
	}
	if len(in.LastError) > 2048 {
		in.LastError = in.LastError[:2048]
	}
	now := s.nowMS()
	if in.EnqueuedAt == 0 {
		in.EnqueuedAt = now
	}
	if in.UpdatedAt == 0 {
		in.UpdatedAt = in.EnqueuedAt
	}
	claimHash := ""
	if in.ClaimToken != "" {
		claimHash = tokenHash(in.ClaimToken)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: begin lane upsert: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO lane_queue(ticket_id,dispatch_id,lane_id,agent_type,working_dir,prompt_ref,payload_json,priority,est_mb,state,backend,owner_instance_id,claim_token_hash,attempts,epoch,max_attempts,enqueued_at,updated_at,not_before_at,expires_at,granted_at,lease_expires_at,dispatched_at,finished_at,last_error,authority)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(ticket_id) DO UPDATE SET
			lane_id=excluded.lane_id,
			agent_type=excluded.agent_type,
			working_dir=excluded.working_dir,
			prompt_ref=excluded.prompt_ref,
			payload_json=excluded.payload_json,
			priority=excluded.priority,
			est_mb=excluded.est_mb,
			state=excluded.state,
			backend=excluded.backend,
			owner_instance_id=excluded.owner_instance_id,
			claim_token_hash=CASE WHEN excluded.epoch=lane_queue.epoch AND excluded.claim_token_hash=''
			                     THEN lane_queue.claim_token_hash ELSE excluded.claim_token_hash END,
			attempts=excluded.attempts,
			epoch=excluded.epoch,
			max_attempts=excluded.max_attempts,
			enqueued_at=excluded.enqueued_at,
			updated_at=excluded.updated_at,
			not_before_at=excluded.not_before_at,
			expires_at=excluded.expires_at,
			granted_at=excluded.granted_at,
			lease_expires_at=excluded.lease_expires_at,
			dispatched_at=excluded.dispatched_at,
			finished_at=excluded.finished_at,
			last_error=excluded.last_error
		WHERE lane_queue.authority=excluded.authority AND lane_queue.dispatch_id=excluded.dispatch_id
		  AND (excluded.epoch > lane_queue.epoch OR
		      (excluded.epoch=lane_queue.epoch AND excluded.updated_at > lane_queue.updated_at))
		ON CONFLICT(dispatch_id) DO NOTHING`,
		in.TicketID, in.DispatchID, in.LaneID, in.AgentType, in.WorkingDir,
		in.PromptRef, payload, in.Priority, in.EstMB, in.State, in.Backend,
		in.OwnerInstanceID, claimHash, in.Attempts, in.Epoch, in.MaxAttempts,
		in.EnqueuedAt, in.UpdatedAt, in.NotBeforeAt, in.ExpiresAt,
		in.GrantedAt, in.LeaseExpiresAt, in.DispatchedAt, in.FinishedAt,
		in.LastError, LaneAuthorityLegacyMirror)
	if err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: upsert lane ticket: %w", err)
	}
	t, err := scanLaneTicket(tx.QueryRowContext(ctx,
		`SELECT `+laneTicketCols+` FROM lane_queue WHERE ticket_id=?`, in.TicketID))
	if errors.Is(err, ErrNotFound) || (err == nil && (t.Authority != LaneAuthorityLegacyMirror || t.DispatchID != in.DispatchID)) {
		return LaneTicket{}, fmt.Errorf("%w: lane snapshot conflicts with row authority or dispatch identity", ErrConflict)
	}
	if err != nil {
		return LaneTicket{}, err
	}
	if err := tx.Commit(); err != nil {
		return LaneTicket{}, fmt.Errorf("bridgedb: commit lane upsert: %w", err)
	}
	return t, nil
}

func validLaneState(state string) bool {
	switch state {
	case "queued", "granted", "dispatched", "completed", "cancelled", "expired", "failed", "unknown":
		return true
	}
	return false
}

// QueryLaneQueue returns current rows in the same active-first ordering used by
// internal/lanequeue so dash can switch source without a UI contract change.
func (s *Store) QueryLaneQueue(ctx context.Context, q LaneQueueQuery) ([]LaneTicket, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	sqlText := `SELECT ` + s.laneTicketReadCols() + ` FROM lane_queue`
	args := []any{}
	if q.State != "" {
		sqlText += ` WHERE state=?`
		args = append(args, q.State)
	}
	sqlText += ` ORDER BY CASE state
		WHEN 'queued' THEN 0 WHEN 'granted' THEN 1 WHEN 'dispatched' THEN 2
		WHEN 'unknown' THEN 3 ELSE 4 END,
		priority DESC, enqueued_at ASC, ticket_id ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: query lane queue: %w", err)
	}
	defer rows.Close()
	out := make([]LaneTicket, 0)
	for rows.Next() {
		t, err := scanLaneTicket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate lane queue: %w", err)
	}
	return out, nil
}

// GetLaneTicket looks up one current row by ticket_id or dispatch_id.
func (s *Store) GetLaneTicket(ctx context.Context, ref string) (LaneTicket, error) {
	t, err := scanLaneTicket(s.db.QueryRowContext(ctx,
		`SELECT `+s.laneTicketReadCols()+` FROM lane_queue WHERE ticket_id=? OR dispatch_id=?
		 ORDER BY CASE WHEN ticket_id=? THEN 0 ELSE 1 END LIMIT 1`, ref, ref, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return LaneTicket{}, ErrNotFound
	}
	return t, err
}

// LaneQueueStats returns per-state counts for dash/list. The totals, oldest
// timestamp and authority count describe the same snapshot, not just one page.
func (s *Store) LaneQueueStats(ctx context.Context) (LaneQueueStats, error) {
	var st LaneQueueStats
	rows, err := s.db.QueryContext(ctx, `SELECT state, COUNT(*),
		COUNT(CASE WHEN `+s.laneAuthorityReadExpr()+`=? THEN 1 END), MIN(enqueued_at)
		FROM lane_queue GROUP BY state`, LaneAuthorityLegacyMirror)
	if err != nil {
		return st, fmt.Errorf("bridgedb: lane stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n, mirrors int
		var oldest int64
		if err := rows.Scan(&state, &n, &mirrors, &oldest); err != nil {
			return st, fmt.Errorf("bridgedb: scan lane stats: %w", err)
		}
		st.Total += n
		st.LegacyMirrors += mirrors
		switch state {
		case "queued":
			st.Queued, st.OldestQueuedAt = n, oldest
		case "granted":
			st.Granted = n
		case "dispatched":
			st.Dispatched = n
		case "completed":
			st.Completed = n
		case "cancelled":
			st.Cancelled = n
		case "expired":
			st.Expired = n
		case "failed":
			st.Failed = n
		case "unknown":
			st.Unknown = n
		}
	}
	if err := rows.Err(); err != nil {
		return st, fmt.Errorf("bridgedb: lane stats rows: %w", err)
	}
	st.Depth = st.Queued
	return st, nil
}
