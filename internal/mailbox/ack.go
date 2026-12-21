package mailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// AckInput acknowledges one lane's delivery. LeaseID/LeaseEpoch must match the
// lane's current binding; acks from an old lease epoch are rejected with
// ErrStaleLeaseEpoch and cannot overwrite the first committed ack.
type AckInput struct {
	MessageID  string `json:"message_id"`
	LaneID     string `json:"lane_id"`
	LeaseID    string `json:"lease_id"`
	LeaseEpoch int64  `json:"lease_epoch"`
	Result     string `json:"result"`
	DetailRef  string `json:"detail_ref,omitempty"`
}

// Ack is the immutable first acknowledgement for (message_id, lane_id).
type Ack struct {
	MessageID  string `json:"message_id"`
	LaneID     string `json:"lane_id"`
	LeaseID    string `json:"lease_id"`
	LeaseEpoch int64  `json:"lease_epoch"`
	AckedAtMS  int64  `json:"acked_at_ms"`
	Result     string `json:"result"`
	DetailRef  string `json:"detail_ref,omitempty"`
}

// AckResult reports whether this call created the ack or replayed it.
type AckResult struct {
	Ack        Ack  `json:"ack"`
	Idempotent bool `json:"idempotent"`
}

func scanAck(sc rowScanner) (Ack, error) {
	var a Ack
	err := sc.Scan(&a.MessageID, &a.LaneID, &a.LeaseID, &a.LeaseEpoch,
		&a.AckedAtMS, &a.Result, &a.DetailRef)
	return a, err
}

// Ack records the first ack for (message_id, lane_id), moves the delivery to
// acked, and advances the consumer cursor's last_seq_acked. Replaying the same
// result/detail_ref returns the stored ack with Idempotent=true; a different
// result/detail_ref returns ErrAckConflict and preserves the first ack.
func (s *Store) Ack(ctx context.Context, in AckInput) (AckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	in.MessageID = strings.TrimSpace(in.MessageID)
	if in.MessageID == "" || len(in.MessageID) > 128 || strings.ContainsAny(in.MessageID, "\x00\r\n") {
		return AckResult{}, fmt.Errorf("%w: message_id must be 1..128 bytes", ErrInvalid)
	}
	if err := validateLaneID("lane_id", in.LaneID); err != nil {
		return AckResult{}, err
	}
	if in.LeaseID == "" || len(in.LeaseID) > 256 || strings.ContainsAny(in.LeaseID, "\x00\r\n") {
		return AckResult{}, fmt.Errorf("%w: lease_id must be 1..256 bytes", ErrInvalid)
	}
	if err := validateText("lease_id", in.LeaseID, 256); err != nil {
		return AckResult{}, err
	}
	if in.LeaseEpoch < 1 {
		return AckResult{}, fmt.Errorf("%w: lease_epoch must be >= 1", ErrInvalid)
	}
	result, err := normalizeResult(in.Result)
	if err != nil {
		return AckResult{}, err
	}
	if len(in.DetailRef) > 512 {
		return AckResult{}, fmt.Errorf("%w: detail_ref exceeds 512 bytes", ErrInvalid)
	}
	if err := validateText("detail_ref", in.DetailRef, 512); err != nil {
		return AckResult{}, err
	}
	now := s.nowMS()
	var out AckResult
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		binding, found, err := loadBinding(ctx, tx, in.LaneID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: lane %s is not bound", ErrStaleLeaseEpoch, in.LaneID)
		}
		if in.LeaseEpoch != binding.LeaseEpoch || in.LeaseID != binding.LeaseID {
			return fmt.Errorf("%w: lane %s presented lease=%s epoch=%d, current lease=%s epoch=%d",
				ErrStaleLeaseEpoch, in.LaneID, in.LeaseID, in.LeaseEpoch,
				binding.LeaseID, binding.LeaseEpoch)
		}

		var state string
		err = tx.QueryRowContext(ctx,
			`SELECT state FROM message_deliveries WHERE message_id=? AND lane_id=?`,
			in.MessageID, in.LaneID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("mailbox: ack delivery lookup: %w", err)
		}
		if state == DeliveryExpired || state == DeliveryDead {
			return fmt.Errorf("%w: delivery is %s", ErrConflict, state)
		}

		existing, err := scanAck(tx.QueryRowContext(ctx, `
			SELECT message_id,lane_id,lease_id,lease_epoch,acked_at_ms,result,detail_ref
			FROM message_acks WHERE message_id=? AND lane_id=?`, in.MessageID, in.LaneID))
		if err == nil {
			if existing.Result == result && existing.DetailRef == in.DetailRef {
				out = AckResult{Ack: existing, Idempotent: true}
				return nil
			}
			return fmt.Errorf("%w: first ack result=%s detail_ref=%q",
				ErrAckConflict, existing.Result, existing.DetailRef)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("mailbox: ack lookup: %w", err)
		}

		var fromLane string
		var topic sql.NullString
		var seq int64
		err = tx.QueryRowContext(ctx,
			`SELECT from_lane,topic,seq FROM messages WHERE id=?`, in.MessageID).Scan(&fromLane, &topic, &seq)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("mailbox: ack message lookup: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO message_acks(message_id,lane_id,lease_id,lease_epoch,acked_at_ms,result,detail_ref)
			VALUES(?,?,?,?,?,?,?)`,
			in.MessageID, in.LaneID, in.LeaseID, in.LeaseEpoch, now, result, in.DetailRef); err != nil {
			return fmt.Errorf("mailbox: insert ack: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE message_deliveries
			SET state='acked', acked_at_ms=?, lease_id=?, lease_epoch=?, last_error=''
			WHERE message_id=? AND lane_id=?`,
			now, in.LeaseID, in.LeaseEpoch, in.MessageID, in.LaneID); err != nil {
			return fmt.Errorf("mailbox: mark delivery acked: %w", err)
		}
		topicName := ""
		if topic.Valid {
			topicName = topic.String
		}
		if err := bumpCursorAckedTx(ctx, tx, in.LaneID,
			cursorKeyForMessage(fromLane, topicName), seq, now); err != nil {
			return err
		}
		out = AckResult{Ack: Ack{
			MessageID: in.MessageID, LaneID: in.LaneID, LeaseID: in.LeaseID,
			LeaseEpoch: in.LeaseEpoch, AckedAtMS: now, Result: result, DetailRef: in.DetailRef,
		}}
		return nil
	})
	if err != nil {
		return AckResult{}, err
	}
	return out, nil
}
