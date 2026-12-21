package mailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Delivery is one lane's at-least-once delivery state for a message. A direct
// message has one delivery for ToLane; a topic message snapshots one delivery
// per subscriber at send time.
type Delivery struct {
	MessageID       string `json:"message_id"`
	LaneID          string `json:"lane_id"`
	State           string `json:"state"`
	LeaseID         string `json:"lease_id,omitempty"`
	LeaseEpoch      int64  `json:"lease_epoch"`
	Attempts        int    `json:"attempts"`
	NextAttemptAtMS int64  `json:"next_attempt_at_ms"`
	FirstSentAtMS   int64  `json:"first_sent_at_ms,omitempty"`
	AckedAtMS       int64  `json:"acked_at_ms,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	DeadLetter      bool   `json:"dead_letter"`
	DeadLetterAtMS  int64  `json:"dead_letter_at_ms,omitempty"`
}

const deliveryColumns = `message_id,lane_id,state,lease_id,lease_epoch,attempts,next_attempt_at_ms,first_sent_at_ms,acked_at_ms,last_error,dead_letter,dead_letter_at_ms`

func scanDelivery(sc rowScanner) (Delivery, error) {
	var d Delivery
	var dead int
	err := sc.Scan(&d.MessageID, &d.LaneID, &d.State, &d.LeaseID, &d.LeaseEpoch,
		&d.Attempts, &d.NextAttemptAtMS, &d.FirstSentAtMS, &d.AckedAtMS,
		&d.LastError, &dead, &d.DeadLetterAtMS)
	if err != nil {
		return Delivery{}, err
	}
	d.DeadLetter = dead != 0
	return d, nil
}

// PollInput asks for due deliveries for one lane. LeaseID/LeaseEpoch are
// optional when the lane has no binding; when supplied they must match the
// lane's current binding or ErrStaleLeaseEpoch is returned.
type PollInput struct {
	LaneID          string `json:"lane_id"`
	LeaseID         string `json:"lease_id,omitempty"`
	LeaseEpoch      int64  `json:"lease_epoch,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	IncludeAcked    bool   `json:"include_acked,omitempty"`
	IncludeTerminal bool   `json:"include_terminal,omitempty"`
}

// PollResult returns due messages in per-stream seq order. Polling is
// non-destructive: until an ack commits, the same message is returned again on
// later polls (at-least-once). Cursors reports last_seq_seen per channel key.
type PollResult struct {
	Messages []Message        `json:"messages"`
	Cursors  map[string]int64 `json:"cursors"`
}

// Poll sweeps TTL/retry exhaustion, then leases due deliveries to the current
// lane binding by marking them sent and incrementing attempts. It never deletes
// or hides an unacked message.
func (s *Store) Poll(ctx context.Context, in PollInput) (PollResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateLaneID("lane_id", in.LaneID); err != nil {
		return PollResult{}, err
	}
	if in.Limit < 0 {
		return PollResult{}, fmt.Errorf("%w: limit must be >= 0", ErrInvalid)
	}
	limit := in.Limit
	if limit == 0 {
		limit = DefaultPollLimit
	}
	if MaxPollLimit > 0 && limit > MaxPollLimit {
		limit = MaxPollLimit
	}
	if in.LeaseEpoch < 0 {
		return PollResult{}, fmt.Errorf("%w: lease_epoch must be >= 0", ErrInvalid)
	}
	if in.LeaseID != "" {
		if err := validateText("lease_id", in.LeaseID, 256); err != nil {
			return PollResult{}, err
		}
	}
	now := s.nowMS()
	out := PollResult{Messages: []Message{}, Cursors: map[string]int64{}}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		binding, hasBinding, err := loadBinding(ctx, tx, in.LaneID)
		if err != nil {
			return err
		}
		if hasBinding {
			if in.LeaseEpoch != 0 && in.LeaseEpoch != binding.LeaseEpoch {
				return fmt.Errorf("%w: lane %s epoch %d != current %d", ErrStaleLeaseEpoch, in.LaneID, in.LeaseEpoch, binding.LeaseEpoch)
			}
			if in.LeaseID != "" && in.LeaseID != binding.LeaseID {
				return fmt.Errorf("%w: lane %s lease mismatch", ErrStaleLeaseEpoch, in.LaneID)
			}
		} else if in.LeaseEpoch != 0 || in.LeaseID != "" {
			return fmt.Errorf("%w: lane %s is not bound", ErrStaleLeaseEpoch, in.LaneID)
		}

		if _, err := sweepTx(ctx, tx, now, s.maxAttempts); err != nil {
			return err
		}

		stateFilter := "d.state IN ('pending','sent')"
		switch {
		case in.IncludeAcked && in.IncludeTerminal:
			stateFilter = "1=1"
		case in.IncludeAcked:
			stateFilter = "d.state IN ('pending','sent','acked')"
		case in.IncludeTerminal:
			stateFilter = "d.state IN ('pending','sent','expired','dead')"
		}
		query := `SELECT d.` + strings.ReplaceAll(deliveryColumns, ",", ",d.") + `
			FROM message_deliveries d
			JOIN messages m ON m.id = d.message_id
			WHERE d.lane_id = ?
			  AND ` + stateFilter + `
			  AND (d.state NOT IN ('pending','sent') OR d.next_attempt_at_ms <= ?)
			  AND (m.expires_at_ms = 0 OR m.expires_at_ms > ? OR d.state IN ('acked','expired','dead'))
			ORDER BY m.from_lane ASC, m.channel_key ASC, m.seq ASC`
		args := []any{in.LaneID, now, now}
		if limit > 0 {
			query += ` LIMIT ?`
			args = append(args, limit)
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("mailbox: poll query: %w", err)
		}
		var deliveries []Delivery
		for rows.Next() {
			d, err := scanDelivery(rows)
			if err != nil {
				rows.Close()
				return fmt.Errorf("mailbox: scan poll delivery: %w", err)
			}
			deliveries = append(deliveries, d)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("mailbox: poll rows: %w", err)
		}
		rows.Close()

		for _, d := range deliveries {
			m, err := scanMessage(tx.QueryRowContext(ctx,
				`SELECT `+messageColumns+` FROM messages WHERE id=?`, d.MessageID))
			if err != nil {
				return fmt.Errorf("mailbox: load polled message %s: %w", d.MessageID, err)
			}
			if d.State == DeliveryPending || d.State == DeliverySent {
				d.Attempts++
				d.State = DeliverySent
				d.NextAttemptAtMS = now
				if d.FirstSentAtMS == 0 {
					d.FirstSentAtMS = now
				}
				if hasBinding {
					d.LeaseID = binding.LeaseID
					d.LeaseEpoch = binding.LeaseEpoch
				}
				if _, err := tx.ExecContext(ctx, `
					UPDATE message_deliveries
					SET state=?, attempts=?, next_attempt_at_ms=?, first_sent_at_ms=?,
						lease_id=?, lease_epoch=?
					WHERE message_id=? AND lane_id=?`,
					d.State, d.Attempts, d.NextAttemptAtMS, d.FirstSentAtMS,
					d.LeaseID, d.LeaseEpoch, d.MessageID, d.LaneID); err != nil {
					return fmt.Errorf("mailbox: mark delivery sent: %w", err)
				}
			}
			cursorKey := cursorKeyForMessage(m.FromLane, m.Topic)
			if err := bumpCursorSeenTx(ctx, tx, in.LaneID, cursorKey, m.Seq, now); err != nil {
				return err
			}
			dc := d
			m.Delivery = &dc
			out.Messages = append(out.Messages, m)
		}

		crows, err := tx.QueryContext(ctx,
			`SELECT channel_key,last_seq_seen FROM mailbox_cursors WHERE lane_id=?`, in.LaneID)
		if err != nil {
			return fmt.Errorf("mailbox: poll cursors: %w", err)
		}
		defer crows.Close()
		for crows.Next() {
			var key string
			var seq int64
			if err := crows.Scan(&key, &seq); err != nil {
				return fmt.Errorf("mailbox: scan poll cursor: %w", err)
			}
			out.Cursors[key] = seq
		}
		if err := crows.Err(); err != nil {
			return fmt.Errorf("mailbox: poll cursor rows: %w", err)
		}
		return nil
	})
	if err != nil {
		return PollResult{}, err
	}
	return out, nil
}

// GetDelivery returns one delivery row for diagnostics/tests.
func (s *Store) GetDelivery(ctx context.Context, messageID, laneID string) (Delivery, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(messageID) == "" {
		return Delivery{}, fmt.Errorf("%w: message_id required", ErrInvalid)
	}
	if err := validateLaneID("lane_id", laneID); err != nil {
		return Delivery{}, err
	}
	d, err := scanDelivery(s.db.SQL().QueryRowContext(ctx,
		`SELECT `+deliveryColumns+` FROM message_deliveries WHERE message_id=? AND lane_id=?`,
		messageID, laneID))
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, ErrNotFound
	}
	if err != nil {
		return Delivery{}, fmt.Errorf("mailbox: get delivery: %w", err)
	}
	return d, nil
}

// SweepResult reports terminal delivery transitions from a sweep.
type SweepResult struct {
	Expired      int `json:"expired"`
	DeadLettered int `json:"dead_lettered"`
}

// Sweep expires deliveries whose message TTL elapsed and dead-letters active
// deliveries that reached MaxAttempts. Both set the message/delivery
// dead_letter flag while keeping state='expired' vs 'dead' for diagnostics.
func (s *Store) Sweep(ctx context.Context) (SweepResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.nowMS()
	var out SweepResult
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = sweepTx(ctx, tx, now, s.maxAttempts)
		return err
	})
	if err != nil {
		return SweepResult{}, err
	}
	return out, nil
}

func sweepTx(ctx context.Context, tx *sql.Tx, now int64, maxAttempts int) (SweepResult, error) {
	var out SweepResult
	res, err := tx.ExecContext(ctx, `
		UPDATE message_deliveries
		SET state='expired', dead_letter=1, dead_letter_at_ms=?,
		    last_error=CASE WHEN last_error='' THEN 'expired' ELSE last_error END
		WHERE state IN ('pending','sent')
		  AND message_id IN (
		    SELECT id FROM messages WHERE expires_at_ms > 0 AND expires_at_ms <= ?
		  )`, now, now)
	if err != nil {
		return out, fmt.Errorf("mailbox: sweep expired deliveries: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil {
		out.Expired = int(n)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE messages
		SET dead_letter=1,
		    dead_letter_reason=CASE WHEN dead_letter_reason='' THEN 'expired' ELSE dead_letter_reason END,
		    dead_letter_at_ms=CASE WHEN dead_letter_at_ms=0 THEN ? ELSE dead_letter_at_ms END
		WHERE EXISTS (
		  SELECT 1 FROM message_deliveries d
		  WHERE d.message_id=messages.id AND d.dead_letter=1 AND d.state='expired'
		)`, now); err != nil {
		return out, fmt.Errorf("mailbox: sweep expired message flags: %w", err)
	}

	if maxAttempts > 0 {
		// Control and handoff messages are intentionally not dead-lettered by the
		// retry cap: they stay deliverable until TTL expiry or explicit dead-letter.
		res, err = tx.ExecContext(ctx, `
			UPDATE message_deliveries
			SET state='dead', dead_letter=1, dead_letter_at_ms=?,
			    last_error=CASE WHEN last_error='' THEN 'max_attempts_exceeded' ELSE last_error END
			WHERE state IN ('pending','sent')
			  AND attempts >= ?
			  AND next_attempt_at_ms <= ?
			  AND message_id IN (
			    SELECT id FROM messages WHERE kind NOT IN ('control','handoff')
			  )`, now, maxAttempts, now)
		if err != nil {
			return out, fmt.Errorf("mailbox: sweep dead deliveries: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			out.DeadLettered = int(n)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE messages
			SET dead_letter=1,
			    dead_letter_reason=CASE WHEN dead_letter_reason='' THEN 'max_attempts_exceeded' ELSE dead_letter_reason END,
			    dead_letter_at_ms=CASE WHEN dead_letter_at_ms=0 THEN ? ELSE dead_letter_at_ms END
			WHERE EXISTS (
			  SELECT 1 FROM message_deliveries d
			  WHERE d.message_id=messages.id AND d.dead_letter=1 AND d.state='dead'
			)`, now); err != nil {
			return out, fmt.Errorf("mailbox: sweep dead message flags: %w", err)
		}
	}
	return out, nil
}

// MarkDeadLetter explicitly moves one lane's delivery to state=dead and sets
// the dead-letter flag on the delivery and message. Acked deliveries conflict.
func (s *Store) MarkDeadLetter(ctx context.Context, messageID, laneID, reason string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(messageID) == "" {
		return fmt.Errorf("%w: message_id required", ErrInvalid)
	}
	if err := validateLaneID("lane_id", laneID); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "manual"
	}
	if len(reason) > 1024 {
		return fmt.Errorf("%w: dead-letter reason exceeds 1024 bytes", ErrInvalid)
	}
	if err := validateText("dead_letter_reason", reason, 1024); err != nil {
		return err
	}
	now := s.nowMS()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx,
			`SELECT state FROM message_deliveries WHERE message_id=? AND lane_id=?`,
			messageID, laneID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("mailbox: dead-letter lookup: %w", err)
		}
		if state == DeliveryAcked {
			return fmt.Errorf("%w: delivery already acked", ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE message_deliveries
			SET state='dead', dead_letter=1, dead_letter_at_ms=?, last_error=?
			WHERE message_id=? AND lane_id=?`, now, reason, messageID, laneID); err != nil {
			return fmt.Errorf("mailbox: mark delivery dead: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE messages
			SET dead_letter=1,
			    dead_letter_reason=CASE WHEN dead_letter_reason='' THEN ? ELSE dead_letter_reason END,
			    dead_letter_at_ms=CASE WHEN dead_letter_at_ms=0 THEN ? ELSE dead_letter_at_ms END
			WHERE id=?`, reason, now, messageID); err != nil {
			return fmt.Errorf("mailbox: mark message dead: %w", err)
		}
		return nil
	})
}

// DetectSequenceGaps inspects messages already visible to a consumer and
// reports missing seq numbers per (from_lane, channel_key) stream, keyed as
// "<from_lane>/<channel_key>". Consumers must not silently skip a stream gap:
// a gap means an earlier message is pending elsewhere, expired, or dead.
func DetectSequenceGaps(msgs []Message) map[string][]int64 {
	streams := make(map[string]map[int64]bool)
	for _, m := range msgs {
		if m.FromLane == "" || m.ChannelKey == "" || m.Seq <= 0 {
			continue
		}
		key := m.FromLane + "/" + m.ChannelKey
		if streams[key] == nil {
			streams[key] = make(map[int64]bool)
		}
		streams[key][m.Seq] = true
	}
	out := make(map[string][]int64)
	for key, seen := range streams {
		seqs := make([]int64, 0, len(seen))
		for seq := range seen {
			seqs = append(seqs, seq)
		}
		sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
		var missing []int64
		for seq := seqs[0]; seq <= seqs[len(seqs)-1]; seq++ {
			if !seen[seq] {
				missing = append(missing, seq)
			}
		}
		if len(missing) > 0 {
			out[key] = missing
		}
	}
	return out
}
