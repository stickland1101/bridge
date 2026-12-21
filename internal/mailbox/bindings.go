package mailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Binding maps a stable lane identity to its ephemeral lease/session. LaneID is
// the durable mailbox identity; LeaseID/LeaseEpoch fence stale workers, and
// SessionID/Trace/CapabilityID are informational bindings only (not secrets).
type Binding struct {
	LaneID       string `json:"lane_id"`
	LeaseID      string `json:"lease_id"`
	LeaseEpoch   int64  `json:"lease_epoch"`
	SessionID    string `json:"session_id,omitempty"`
	Trace        string `json:"trace,omitempty"`
	CapabilityID string `json:"capability_id,omitempty"`
	UpdatedAtMS  int64  `json:"updated_at_ms"`
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func loadBinding(ctx context.Context, q queryRower, laneID string) (Binding, bool, error) {
	var b Binding
	err := q.QueryRowContext(ctx,
		`SELECT lane_id,lease_id,lease_epoch,session_id,trace,capability_id,updated_at_ms
		 FROM lane_bindings WHERE lane_id=?`, laneID).Scan(
		&b.LaneID, &b.LeaseID, &b.LeaseEpoch, &b.SessionID, &b.Trace, &b.CapabilityID, &b.UpdatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, false, nil
	}
	if err != nil {
		return Binding{}, false, fmt.Errorf("mailbox: load binding: %w", err)
	}
	return b, true, nil
}

func validateBinding(in Binding) error {
	if err := validateLaneID("lane_id", in.LaneID); err != nil {
		return err
	}
	if in.LeaseID == "" || len(in.LeaseID) > 256 {
		return fmt.Errorf("%w: lease_id must be 1..256 bytes", ErrInvalid)
	}
	if strings.ContainsAny(in.LeaseID, "\x00\r\n") {
		return fmt.Errorf("%w: lease_id contains control characters", ErrInvalid)
	}
	if err := validateText("lease_id", in.LeaseID, 256); err != nil {
		return err
	}
	if in.LeaseEpoch < 0 {
		return fmt.Errorf("%w: lease_epoch must be >= 0", ErrInvalid)
	}
	if err := validateText("session_id", in.SessionID, 256); err != nil {
		return err
	}
	if err := validateText("trace", in.Trace, 256); err != nil {
		return err
	}
	return validateText("capability_id", in.CapabilityID, 256)
}

// BindLane creates or advances a lane's lease binding. Supplying LeaseEpoch=0
// keeps the epoch for the same lease and increments it for a new lease; an
// explicit older epoch (or same epoch with a different lease) is rejected with
// ErrStaleLeaseEpoch. Advancing the epoch requeues pending/sent deliveries so
// the new lease receives them at-least-once and the old lease can no longer ack.
func (s *Store) BindLane(ctx context.Context, in Binding) (Binding, error) {
	return s.bindLane(ctx, in, false)
}

// RebindLane unconditionally advances the lane's lease epoch and requeues
// pending/sent deliveries to the new lease.
func (s *Store) RebindLane(ctx context.Context, laneID, leaseID, sessionID, trace string) (Binding, error) {
	return s.bindLane(ctx, Binding{
		LaneID: laneID, LeaseID: leaseID, SessionID: sessionID, Trace: trace,
	}, true)
}

func (s *Store) bindLane(ctx context.Context, in Binding, forceIncrement bool) (Binding, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateBinding(in); err != nil {
		return Binding{}, err
	}
	now := s.nowMS()
	var out Binding
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, found, err := loadBinding(ctx, tx, in.LaneID)
		if err != nil {
			return err
		}
		var epoch int64
		if !found {
			epoch = in.LeaseEpoch
			if forceIncrement || epoch == 0 {
				epoch = 1
			}
			if epoch < 1 {
				return fmt.Errorf("%w: lease_epoch must be >= 1", ErrInvalid)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO lane_bindings(lane_id,lease_id,lease_epoch,session_id,trace,capability_id,updated_at_ms)
				VALUES(?,?,?,?,?,?,?)`,
				in.LaneID, in.LeaseID, epoch, in.SessionID, in.Trace, in.CapabilityID, now); err != nil {
				return fmt.Errorf("mailbox: insert binding: %w", err)
			}
			// Attach pre-existing pending deliveries to the first binding;
			// attempts are preserved because they have not been polled yet.
			if _, err := tx.ExecContext(ctx, `
				UPDATE message_deliveries SET lease_id=?, lease_epoch=?
				WHERE lane_id=? AND state IN ('pending','sent')`,
				in.LeaseID, epoch, in.LaneID); err != nil {
				return fmt.Errorf("mailbox: attach deliveries: %w", err)
			}
		} else {
			epoch = in.LeaseEpoch
			if forceIncrement {
				epoch = existing.LeaseEpoch + 1
			} else if epoch == 0 {
				if in.LeaseID == existing.LeaseID {
					epoch = existing.LeaseEpoch
				} else {
					epoch = existing.LeaseEpoch + 1
				}
			} else {
				if epoch < existing.LeaseEpoch {
					return fmt.Errorf("%w: lane %s epoch %d < current %d", ErrStaleLeaseEpoch, in.LaneID, epoch, existing.LeaseEpoch)
				}
				if epoch == existing.LeaseEpoch && in.LeaseID != existing.LeaseID {
					return fmt.Errorf("%w: lane %s epoch %d already bound to another lease", ErrStaleLeaseEpoch, in.LaneID, epoch)
				}
			}
			sessionID := in.SessionID
			if sessionID == "" {
				sessionID = existing.SessionID
			}
			trace := in.Trace
			if trace == "" {
				trace = existing.Trace
			}
			capabilityID := in.CapabilityID
			if capabilityID == "" {
				capabilityID = existing.CapabilityID
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE lane_bindings SET lease_id=?, lease_epoch=?, session_id=?, trace=?,
					capability_id=?, updated_at_ms=? WHERE lane_id=?`,
				in.LeaseID, epoch, sessionID, trace, capabilityID, now, in.LaneID); err != nil {
				return fmt.Errorf("mailbox: update binding: %w", err)
			}
			if epoch > existing.LeaseEpoch {
				if _, err := tx.ExecContext(ctx, `
					UPDATE message_deliveries
					SET state='pending', lease_id=?, lease_epoch=?, next_attempt_at_ms=?, last_error=''
					WHERE lane_id=? AND state IN ('pending','sent')`,
					in.LeaseID, epoch, now, in.LaneID); err != nil {
					return fmt.Errorf("mailbox: requeue deliveries: %w", err)
				}
			}
		}
		b, ok, err := loadBinding(ctx, tx, in.LaneID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("mailbox: binding missing after upsert")
		}
		out = b
		return nil
	})
	if err != nil {
		return Binding{}, err
	}
	return out, nil
}

// Subscribe registers a lane for topic fan-out. Existing subscriptions keep
// their last_seq and only refresh capability_id.
func (s *Store) Subscribe(ctx context.Context, laneID, topic, capabilityID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateLaneID("lane_id", laneID); err != nil {
		return err
	}
	if err := validateTopic("topic", topic); err != nil {
		return err
	}
	if err := validateText("capability_id", capabilityID, 256); err != nil {
		return err
	}
	now := s.nowMS()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO topic_subscriptions(lane_id,topic,capability_id,created_at_ms,last_seq)
			VALUES(?,?,?,?,0)
			ON CONFLICT(lane_id,topic) DO UPDATE SET capability_id=excluded.capability_id`,
			laneID, topic, capabilityID, now)
		if err != nil {
			return fmt.Errorf("mailbox: subscribe: %w", err)
		}
		return nil
	})
}

// Unsubscribe removes a lane's topic subscription. It is idempotent.
func (s *Store) Unsubscribe(ctx context.Context, laneID, topic string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateLaneID("lane_id", laneID); err != nil {
		return err
	}
	if err := validateTopic("topic", topic); err != nil {
		return err
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM topic_subscriptions WHERE lane_id=? AND topic=?`, laneID, topic); err != nil {
			return fmt.Errorf("mailbox: unsubscribe: %w", err)
		}
		return nil
	})
}

// Cursor tracks a consumer lane's progress on one channel key. The key is
// "lane:<from_lane>" for direct streams and "topic:<topic>" for topics.
type Cursor struct {
	ChannelKey   string `json:"channel_key"`
	LastSeqSeen  int64  `json:"last_seq_seen"`
	LastSeqAcked int64  `json:"last_seq_acked"`
	UpdatedAtMS  int64  `json:"updated_at_ms"`
}

// LaneState summarizes a lane's binding, cursors, subscriptions, and delivery
// counts for handoff/backtest inspection.
type LaneState struct {
	LaneID        string            `json:"lane_id"`
	Binding       *Binding          `json:"binding,omitempty"`
	Cursors       map[string]Cursor `json:"cursors"`
	Subscriptions []string          `json:"subscriptions"`
	Pending       int               `json:"pending"`
	Sent          int               `json:"sent"`
	Unacked       int               `json:"unacked"`
	Acked         int               `json:"acked"`
	DeadLetter    int               `json:"dead_letter"`
}

func cursorKeyForMessage(fromLane, topic string) string {
	if topic != "" {
		return "topic:" + topic
	}
	return "lane:" + fromLane
}

func bumpCursorSeenTx(ctx context.Context, tx *sql.Tx, laneID, channelKey string, seq, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO mailbox_cursors(lane_id,channel_key,last_seq_seen,last_seq_acked,updated_at_ms)
		VALUES(?,?,?,0,?)
		ON CONFLICT(lane_id,channel_key) DO UPDATE SET
			last_seq_seen=MAX(mailbox_cursors.last_seq_seen, excluded.last_seq_seen),
			updated_at_ms=excluded.updated_at_ms`,
		laneID, channelKey, seq, now)
	if err != nil {
		return fmt.Errorf("mailbox: update cursor seen: %w", err)
	}
	return nil
}

func bumpCursorAckedTx(ctx context.Context, tx *sql.Tx, laneID, channelKey string, seq, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO mailbox_cursors(lane_id,channel_key,last_seq_seen,last_seq_acked,updated_at_ms)
		VALUES(?,?,0,?,?)
		ON CONFLICT(lane_id,channel_key) DO UPDATE SET
			last_seq_acked=MAX(mailbox_cursors.last_seq_acked, excluded.last_seq_acked),
			updated_at_ms=excluded.updated_at_ms`,
		laneID, channelKey, seq, now)
	if err != nil {
		return fmt.Errorf("mailbox: update cursor acked: %w", err)
	}
	return nil
}

// State returns the current mailbox state for a lane. It is read-only.
func (s *Store) State(ctx context.Context, laneID string) (LaneState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateLaneID("lane_id", laneID); err != nil {
		return LaneState{}, err
	}
	db := s.db.SQL()
	out := LaneState{
		LaneID:        laneID,
		Cursors:       map[string]Cursor{},
		Subscriptions: []string{},
	}
	b, found, err := loadBinding(ctx, db, laneID)
	if err != nil {
		return LaneState{}, err
	}
	if found {
		out.Binding = &b
	}
	rows, err := db.QueryContext(ctx,
		`SELECT channel_key,last_seq_seen,last_seq_acked,updated_at_ms
		 FROM mailbox_cursors WHERE lane_id=? ORDER BY channel_key`, laneID)
	if err != nil {
		return LaneState{}, fmt.Errorf("mailbox: state cursors: %w", err)
	}
	for rows.Next() {
		var c Cursor
		if err := rows.Scan(&c.ChannelKey, &c.LastSeqSeen, &c.LastSeqAcked, &c.UpdatedAtMS); err != nil {
			rows.Close()
			return LaneState{}, fmt.Errorf("mailbox: scan cursor: %w", err)
		}
		out.Cursors[c.ChannelKey] = c
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return LaneState{}, fmt.Errorf("mailbox: state cursor rows: %w", err)
	}
	rows.Close()

	rows, err = db.QueryContext(ctx,
		`SELECT topic FROM topic_subscriptions WHERE lane_id=? ORDER BY topic`, laneID)
	if err != nil {
		return LaneState{}, fmt.Errorf("mailbox: state subscriptions: %w", err)
	}
	for rows.Next() {
		var topic string
		if err := rows.Scan(&topic); err != nil {
			rows.Close()
			return LaneState{}, fmt.Errorf("mailbox: scan subscription: %w", err)
		}
		out.Subscriptions = append(out.Subscriptions, topic)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return LaneState{}, fmt.Errorf("mailbox: state subscription rows: %w", err)
	}
	rows.Close()

	rows, err = db.QueryContext(ctx,
		`SELECT state, COUNT(*) FROM message_deliveries WHERE lane_id=? GROUP BY state`, laneID)
	if err != nil {
		return LaneState{}, fmt.Errorf("mailbox: state delivery counts: %w", err)
	}
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			rows.Close()
			return LaneState{}, fmt.Errorf("mailbox: scan delivery count: %w", err)
		}
		switch state {
		case DeliveryPending:
			out.Pending = count
			out.Unacked += count
		case DeliverySent:
			out.Sent = count
			out.Unacked += count
		case DeliveryAcked:
			out.Acked = count
		case DeliveryExpired, DeliveryDead:
			out.DeadLetter += count
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return LaneState{}, fmt.Errorf("mailbox: state delivery count rows: %w", err)
	}
	rows.Close()
	return out, nil
}
