package lanelledger

import (
	"context"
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
}

// AppendLaneEvent records one lane journal event. Empty lane id/kind is
// rejected; reason and payload are bounded by the schema.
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
	res, err := l.store.SQL().ExecContext(ctx, `INSERT INTO lane_events(
		lane_id,kind,from_state,to_state,source,external_id,reason,payload_json,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`,
		e.LaneID, e.Kind, e.FromState, e.ToState, e.Source, e.ExternalID, e.Reason, payload, e.CreatedAt)
	if err != nil {
		return 0, fmt.Errorf("lanelledger: append lane event: %w", err)
	}
	return res.LastInsertId()
}

// ListLaneEvents reads the newest events for a lane (all lanes when empty).
func (l *Ledger) ListLaneEvents(ctx context.Context, laneID string, limit int) ([]LaneEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q := `SELECT event_id,lane_id,kind,from_state,to_state,source,external_id,reason,payload_json,created_at FROM lane_events`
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
			&e.Source, &e.ExternalID, &e.Reason, &payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Payload = unmarshalMap(payload)
		out = append(out, e)
	}
	return out, rows.Err()
}
