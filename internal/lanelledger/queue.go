package lanelledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// QueueEntriesFromUnified reads lane_queue rows from the unified DB and maps
// them to the ledger-facing QueueEntry view.
func (l *Ledger) QueueEntriesFromUnified(ctx context.Context) ([]QueueEntry, error) {
	rows, err := l.store.SQL().QueryContext(ctx, `SELECT ticket_id,dispatch_id,lane_id,agent_type,
		working_dir,prompt_ref,payload_json,priority,state,backend,enqueued_at,updated_at,
		granted_at,lease_expires_at,dispatched_at,finished_at,last_error FROM lane_queue`)
	if err != nil {
		return nil, fmt.Errorf("lanelledger: list lane_queue: %w", err)
	}
	defer rows.Close()
	out := make([]QueueEntry, 0)
	for rows.Next() {
		var e QueueEntry
		var payload string
		if err := rows.Scan(&e.TicketID, &e.DispatchID, &e.LaneID, &e.AgentType,
			&e.WorkingDir, &e.PromptRef, &payload, &e.Priority, &e.State, &e.Backend,
			&e.EnqueuedAt, &e.UpdatedAt, &e.GrantedAt, &e.LeaseExpiresAt,
			&e.DispatchedAt, &e.FinishedAt, &e.LastError); err != nil {
			return nil, fmt.Errorf("lanelledger: scan lane_queue: %w", err)
		}
		if strings.HasPrefix(strings.TrimSpace(payload), "{") {
			m := unmarshalMap(payload)
			mergeStrings(&e.Model, strAny(m["model"]))
			mergeStrings(&e.TaskClass, strAny(m["task_class"]))
			mergeStrings(&e.ExternalID, strAny(m["external_id"]))
			mergeStrings(&e.Title, strAny(m["title"]))
			if e.Backend == "" {
				mergeStrings(&e.Backend, strAny(m["requested_backend"]))
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SyncQueueFromUnified mirrors unified lane_queue rows into the ledger.
func (l *Ledger) SyncQueueFromUnified(ctx context.Context) (SyncResult, error) {
	entries, err := l.QueueEntriesFromUnified(ctx)
	if err != nil {
		return SyncResult{}, err
	}
	return l.SyncQueue(ctx, entries)
}

// QueueEntriesFromLegacyStore reads lanequeue's own SQLite tickets table
// (read-only). A missing file yields an empty slice, nil.
func QueueEntriesFromLegacyStore(ctx context.Context, path string) ([]QueueEntry, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return nil, nil
	}
	abs := path
	db, err := sql.Open("sqlite", "file:"+strings.ReplaceAll(abs, "?", "%3f")+"?mode=ro")
	if err != nil {
		return nil, nil
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// Detect whether the expected tickets table exists.
	var name string
	if err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='tickets'`).Scan(&name); err != nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT ticket_id,dispatch_id,lane_id,agent_type,working_dir,prompt_ref,
		model,priority,state,backend,external_id,enqueued_at_ms,granted_at_ms,dispatched_at_ms,
		finished_at_ms,last_error,updated_at_ms,task_class FROM tickets`)
	if err != nil {
		return nil, nil
	}
	defer rows.Close()
	out := make([]QueueEntry, 0)
	for rows.Next() {
		var e QueueEntry
		if err := rows.Scan(&e.TicketID, &e.DispatchID, &e.LaneID, &e.AgentType, &e.WorkingDir,
			&e.PromptRef, &e.Model, &e.Priority, &e.State, &e.Backend, &e.ExternalID,
			&e.EnqueuedAt, &e.GrantedAt, &e.DispatchedAt, &e.FinishedAt, &e.LastError,
			&e.UpdatedAt, &e.TaskClass); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SyncQueueFromLegacyStore mirrors a legacy lanequeue DB into the ledger.
func (l *Ledger) SyncQueueFromLegacyStore(ctx context.Context, path string) (SyncResult, error) {
	entries, err := QueueEntriesFromLegacyStore(ctx, path)
	if err != nil {
		return SyncResult{}, err
	}
	return l.SyncQueue(ctx, entries)
}

var _ = json.Marshal
