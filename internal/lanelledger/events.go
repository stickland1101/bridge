package lanelledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// LaneEvent is one append-only lane journal row. It records decisions that
// would otherwise be silently lost (illegal transitions, source joins,
// heartbeat/settlement classifications).
type LaneEvent struct {
	EventID    int64          `json:"event_id"`
	LaneID     string         `json:"lane_id"`
	Kind       string         `json:"kind"`
	FromState  string         `json:"from_state,omitempty"`
	ToState    string         `json:"to_state,omitempty"`
	Source     string         `json:"source,omitempty"`
	ExternalID string         `json:"external_id,omitempty"`
	Reason     string         `json:"reason,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
	CreatedAt  int64          `json:"created_at"`
	// Aggregation fields for upserted (lane_id,kind,from_state,to_state) rows.
	Count       int64  `json:"count,omitempty"`
	EventCount  int64  `json:"event_count,omitempty"`
	Occurrences int64  `json:"occurrences,omitempty"`
	FirstSeen   int64  `json:"first_seen,omitempty"`
	FirstSeenAt int64  `json:"first_seen_at,omitempty"`
	FirstSeenMS int64  `json:"first_seen_ms,omitempty"`
	LastSeen    int64  `json:"last_seen,omitempty"`
	LastSeenAt  int64  `json:"last_seen_at,omitempty"`
	LastSeenMS  int64  `json:"last_seen_ms,omitempty"`
	LastReason  string `json:"last_reason,omitempty"`
}

func isAggregatedLaneEventKind(kind string) bool {
	switch strings.TrimSpace(kind) {
	case "illegal_transition", "activity_after_terminal":
		return true
	}
	return false
}

// AppendLaneEvent records one lane journal event. Empty lane id/kind is
// rejected; reason and payload are bounded by the schema.
//
// For illegal_transition / activity_after_terminal events the row is upserted
// on (lane_id,kind,from_state,to_state): repeated reconcile triggers only
// increment count and refresh last_seen/last_reason, instead of appending a
// new row every time.
func (l *Ledger) AppendLaneEvent(ctx context.Context, e LaneEvent) (int64, error) {
	e.LaneID = strings.TrimSpace(e.LaneID)
	e.Kind = strings.TrimSpace(e.Kind)
	if e.LaneID == "" || e.Kind == "" {
		return 0, fmt.Errorf("%w: lane event needs lane_id and kind", ErrInvalid)
	}
	if e.CreatedAt <= 0 {
		e.CreatedAt = l.nowMS()
	}
	payload := "{}"
	if len(e.Payload) > 0 {
		if b, err := json.Marshal(e.Payload); err == nil {
			payload = string(b)
		}
	}
	agg := isAggregatedLaneEventKind(e.Kind)
	var res sql.Result
	var err error
	cols := `lane_id,kind,from_state,to_state,source,external_id,reason,payload_json,created_at,
		count,event_count,occurrences,first_seen,first_seen_at,first_seen_ms,last_seen,last_seen_at,last_seen_ms,last_reason`
	if agg {
		res, err = l.store.SQL().ExecContext(ctx, `INSERT INTO lane_events(`+cols+`)
			VALUES(?,?,?,?,?,?,?,?,?, 1,1,1, ?,?,?, ?,?,?, ?)
			ON CONFLICT(lane_id,kind,from_state,to_state) WHERE kind IN ('illegal_transition','activity_after_terminal')
			DO UPDATE SET
				count=count+1,
				event_count=event_count+1,
				occurrences=occurrences+1,
				last_seen=excluded.last_seen,
				last_seen_at=excluded.last_seen_at,
				last_seen_ms=excluded.last_seen_ms,
				last_reason=excluded.last_reason,
				reason=excluded.reason,
				source=excluded.source,
				external_id=excluded.external_id,
				payload_json=excluded.payload_json`,
			e.LaneID, e.Kind, e.FromState, e.ToState, e.Source, e.ExternalID, e.Reason, payload, e.CreatedAt,
			e.CreatedAt, e.CreatedAt, e.CreatedAt, e.CreatedAt, e.CreatedAt, e.CreatedAt, e.Reason)
	} else {
		res, err = l.store.SQL().ExecContext(ctx, `INSERT INTO lane_events(`+cols+`)
			VALUES(?,?,?,?,?,?,?,?,?, 1,1,1, ?,?,?, ?,?,?, ?)`,
			e.LaneID, e.Kind, e.FromState, e.ToState, e.Source, e.ExternalID, e.Reason, payload, e.CreatedAt,
			e.CreatedAt, e.CreatedAt, e.CreatedAt, e.CreatedAt, e.CreatedAt, e.CreatedAt, e.Reason)
	}
	if err != nil {
		return 0, fmt.Errorf("lanelledger: append lane event: %w", err)
	}
	id, _ := res.LastInsertId()
	if id == 0 && agg {
		_ = l.store.SQL().QueryRowContext(ctx,
			`SELECT event_id FROM lane_events WHERE lane_id=? AND kind=? AND from_state=? AND to_state=?`,
			e.LaneID, e.Kind, e.FromState, e.ToState).Scan(&id)
	}
	if id == 0 {
		// Fallback for non-aggregated rows where LastInsertId is unavailable.
		_ = l.store.SQL().QueryRowContext(ctx,
			`SELECT event_id FROM lane_events WHERE lane_id=? AND kind=? ORDER BY event_id DESC LIMIT 1`,
			e.LaneID, e.Kind).Scan(&id)
	}
	return id, nil
}

// ListLaneEvents reads the newest events for a lane (all lanes when empty).
func (l *Ledger) ListLaneEvents(ctx context.Context, laneID string, limit int) ([]LaneEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q := `SELECT event_id,lane_id,kind,from_state,to_state,source,external_id,reason,payload_json,created_at,
		count,event_count,occurrences,first_seen,first_seen_at,first_seen_ms,last_seen,last_seen_at,last_seen_ms,last_reason FROM lane_events`
	args := []any{}
	if strings.TrimSpace(laneID) != "" {
		q += ` WHERE lane_id=?`
		args = append(args, strings.TrimSpace(laneID))
	}
	q += ` ORDER BY event_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := l.store.SQL().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("lanelledger: list lane events: %w", err)
	}
	defer rows.Close()
	out := make([]LaneEvent, 0)
	for rows.Next() {
		var e LaneEvent
		var payload string
		if err := rows.Scan(&e.EventID, &e.LaneID, &e.Kind, &e.FromState, &e.ToState,
			&e.Source, &e.ExternalID, &e.Reason, &payload, &e.CreatedAt,
			&e.Count, &e.EventCount, &e.Occurrences, &e.FirstSeen, &e.FirstSeenAt, &e.FirstSeenMS,
			&e.LastSeen, &e.LastSeenAt, &e.LastSeenMS, &e.LastReason); err != nil {
			return nil, err
		}
		if e.Count == 0 {
			e.Count = 1
		}
		if e.EventCount == 0 {
			e.EventCount = e.Count
		}
		if e.Occurrences == 0 {
			e.Occurrences = e.Count
		}
		if e.FirstSeen == 0 {
			e.FirstSeen = e.CreatedAt
		}
		if e.FirstSeenAt == 0 {
			e.FirstSeenAt = e.CreatedAt
		}
		if e.FirstSeenMS == 0 {
			e.FirstSeenMS = e.CreatedAt
		}
		if e.LastSeen == 0 {
			e.LastSeen = e.CreatedAt
		}
		if e.LastSeenAt == 0 {
			e.LastSeenAt = e.CreatedAt
		}
		if e.LastSeenMS == 0 {
			e.LastSeenMS = e.CreatedAt
		}
		if e.LastReason == "" {
			e.LastReason = e.Reason
		}
		e.Payload = unmarshalMap(payload)
		out = append(out, e)
	}
	return out, rows.Err()
}
