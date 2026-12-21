package lanequeue

// Export reads a consistent snapshot of the legacy lane-queue DB for explicit
// migration/backfill commands. It is read-only and never touches the legacy
// file; callers decide how to map prompts (bridge's importer stores only
// prompt_ref plus a one-way hash in the unified DB).

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
)

// Export is the full legacy snapshot used by `bridge db import-laneq`.
type Export struct {
	Path    string   `json:"path"`
	Stats   Stats    `json:"stats"`
	Tickets []Ticket `json:"tickets"`
	Events  []Event  `json:"events"`
}

// ExportSnapshot opens path read-only and returns all tickets and audit events.
func ExportSnapshot(ctx context.Context, path string) (*Export, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if path == "" {
		path = DefaultPath()
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteDSN(abs, true))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// Read-only DSN does not use BEGIN IMMEDIATE. Pin one WAL snapshot so
	// ticket rows, metadata and corresponding audit events share a cut.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := &Export{Path: abs, Tickets: []Ticket{}, Events: []Event{}}
	out.Stats.MaxDepth = DefaultMaxDepth
	var maxDepth int
	if err := tx.QueryRowContext(ctx,
		`SELECT CAST(value AS INTEGER) FROM meta WHERE key='max_depth'`).Scan(&maxDepth); err == nil && maxDepth > 0 {
		out.Stats.MaxDepth = maxDepth
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT `+ticketCols+` FROM tickets ORDER BY enqueued_at_ms ASC, ticket_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: export tickets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanTicket(rows)
		if err != nil {
			return nil, fmt.Errorf("lanequeue: export scan ticket: %w", err)
		}
		out.Tickets = append(out.Tickets, t)
		addTicketToStats(&out.Stats, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lanequeue: export ticket rows: %w", err)
	}
	out.Stats.Depth = out.Stats.Queued
	erows, err := tx.QueryContext(ctx,
		`SELECT id,ticket_id,dispatch_id,kind,ts_ms,detail FROM events ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("lanequeue: export events: %w", err)
	}
	defer erows.Close()
	for erows.Next() {
		var e Event
		if err := erows.Scan(&e.ID, &e.TicketID, &e.DispatchID, &e.Kind, &e.TSMS, &e.Detail); err != nil {
			return nil, fmt.Errorf("lanequeue: export scan event: %w", err)
		}
		out.Events = append(out.Events, e)
	}
	if err := erows.Err(); err != nil {
		return nil, fmt.Errorf("lanequeue: export event rows: %w", err)
	}
	return out, nil
}

func addTicketToStats(st *Stats, t Ticket) {
	st.Total++
	switch t.State {
	case StateQueued:
		st.Queued++
		if st.OldestQueuedMS == 0 || (t.EnqueuedAtMS > 0 && t.EnqueuedAtMS < st.OldestQueuedMS) {
			st.OldestQueuedMS = t.EnqueuedAtMS
		}
	case StateGranted:
		st.Granted++
	case StateDispatched:
		st.Dispatched++
	case StateCompleted:
		st.Completed++
	case StateCancelled:
		st.Cancelled++
	case StateExpired:
		st.Expired++
	case StateFailed:
		st.Failed++
	case StateUnknown:
		st.Unknown++
	}
}
