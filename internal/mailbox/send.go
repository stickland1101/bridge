package mailbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const messageColumns = `id,idempotency_key,from_lane,to_lane,topic,channel_key,kind,correlation_id,reply_to,payload_ref,body,body_bytes,seq,created_at_ms,expires_at_ms,ack_required,trace,metadata_json,dead_letter,dead_letter_reason,dead_letter_at_ms`

type rowScanner interface {
	Scan(dest ...any) error
}

// Message is a persisted mailbox message. ChannelKey is "lane:<to_lane>" for
// direct messages or "topic:<topic>" for topic fan-out; Seq is strictly
// monotonic per (from_lane, channel_key).
type Message struct {
	ID               string    `json:"id"`
	IdempotencyKey   string    `json:"idempotency_key"`
	FromLane         string    `json:"from_lane"`
	ToLane           string    `json:"to_lane,omitempty"`
	Topic            string    `json:"topic,omitempty"`
	ChannelKey       string    `json:"channel_key"`
	Kind             string    `json:"kind"`
	CorrelationID    string    `json:"correlation_id,omitempty"`
	ReplyTo          string    `json:"reply_to,omitempty"`
	PayloadRef       string    `json:"payload_ref,omitempty"`
	Body             string    `json:"body,omitempty"`
	BodyBytes        int       `json:"body_bytes"`
	Seq              int64     `json:"seq"`
	CreatedAtMS      int64     `json:"created_at_ms"`
	ExpiresAtMS      int64     `json:"expires_at_ms"`
	AckRequired      bool      `json:"ack_required"`
	Trace            string    `json:"trace,omitempty"`
	MetadataJSON     string    `json:"metadata_json"`
	DeadLetter       bool      `json:"dead_letter"`
	DeadLetterReason string    `json:"dead_letter_reason,omitempty"`
	DeadLetterAtMS   int64     `json:"dead_letter_at_ms,omitempty"`
	Delivery         *Delivery `json:"delivery,omitempty"`
}

// SendInput describes a message to persist. Exactly one of ToLane and Topic
// is required. AckRequired is the default; set DisableAck for fire-and-forget
// notifications that still use at-least-once delivery.
type SendInput struct {
	FromLane       string `json:"from_lane"`
	IdempotencyKey string `json:"idempotency_key"`
	ToLane         string `json:"to_lane,omitempty"`
	Topic          string `json:"topic,omitempty"`
	Kind           string `json:"kind"`
	CorrelationID  string `json:"correlation_id,omitempty"`
	ReplyTo        string `json:"reply_to,omitempty"`
	PayloadRef     string `json:"payload_ref,omitempty"`
	Body           string `json:"body,omitempty"`
	ExpiresAtMS    int64  `json:"expires_at_ms,omitempty"`
	AckRequired    bool   `json:"ack_required,omitempty"`
	DisableAck     bool   `json:"disable_ack,omitempty"`
	Trace          string `json:"trace,omitempty"`
	MetadataJSON   string `json:"metadata_json,omitempty"`
}

// SendResult carries the persisted message. Duplicate is true when the same
// (from_lane, idempotency_key) was already stored; the original message is
// returned and no new deliveries are fanned out.
type SendResult struct {
	Message   Message `json:"message"`
	Duplicate bool    `json:"duplicate"`
}

// Send persists a message and snapshots delivery rows before returning.
// Idempotency is keyed by (from_lane, idempotency_key). No network I/O occurs.
func (s *Store) Send(ctx context.Context, in SendInput) (SendResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateLaneID("from_lane", in.FromLane); err != nil {
		return SendResult{}, err
	}
	in.IdempotencyKey = strings.TrimSpace(in.IdempotencyKey)
	if in.IdempotencyKey == "" || len(in.IdempotencyKey) > 512 {
		return SendResult{}, fmt.Errorf("%w: idempotency_key must be 1..512 bytes", ErrInvalid)
	}
	if strings.ContainsAny(in.IdempotencyKey, "\x00\r\n") {
		return SendResult{}, fmt.Errorf("%w: idempotency_key contains control characters", ErrInvalid)
	}
	if err := validateText("idempotency_key", in.IdempotencyKey, 512); err != nil {
		return SendResult{}, err
	}
	if (in.ToLane == "") == (in.Topic == "") {
		return SendResult{}, fmt.Errorf("%w: exactly one of to_lane or topic is required", ErrInvalid)
	}
	if in.ToLane != "" {
		if err := validateLaneID("to_lane", in.ToLane); err != nil {
			return SendResult{}, err
		}
	} else if err := validateTopic("topic", in.Topic); err != nil {
		return SendResult{}, err
	}
	kind, err := normalizeKind(in.Kind)
	if err != nil {
		return SendResult{}, err
	}
	in.Kind = kind
	if err := validateText("correlation_id", in.CorrelationID, 256); err != nil {
		return SendResult{}, err
	}
	if err := validateText("reply_to", in.ReplyTo, 256); err != nil {
		return SendResult{}, err
	}
	if err := validateText("trace", in.Trace, 256); err != nil {
		return SendResult{}, err
	}
	if err := validatePayloadRef(in.PayloadRef); err != nil {
		return SendResult{}, err
	}
	if len(in.Body) > MaxBodyBytes {
		return SendResult{}, fmt.Errorf("%w: body exceeds %d bytes", ErrInvalid, MaxBodyBytes)
	}
	if err := validateText("body", in.Body, MaxBodyBytes); err != nil {
		return SendResult{}, err
	}
	metadata, err := normalizeMetadata(in.MetadataJSON)
	if err != nil {
		return SendResult{}, err
	}
	in.MetadataJSON = metadata
	if in.ExpiresAtMS < 0 {
		return SendResult{}, fmt.Errorf("%w: expires_at_ms must be >= 0", ErrInvalid)
	}
	now := s.nowMS()
	if in.ExpiresAtMS > 0 && in.ExpiresAtMS <= now {
		return SendResult{}, fmt.Errorf("%w: expires_at_ms must be in the future", ErrInvalid)
	}
	ackRequired := in.AckRequired || !in.DisableAck
	channelKey := "topic:" + in.Topic
	if in.ToLane != "" {
		channelKey = "lane:" + in.ToLane
	}

	var result SendResult
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		// Fast idempotent replay: return the original message (and original
		// seq/id/created_at) without allocating a new sequence or delivery.
		existing, err := scanMessage(tx.QueryRowContext(ctx,
			`SELECT `+messageColumns+` FROM messages WHERE from_lane=? AND idempotency_key=?`,
			in.FromLane, in.IdempotencyKey))
		if err == nil {
			result = SendResult{Message: existing, Duplicate: true}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("mailbox: lookup idempotency key: %w", err)
		}

		if s.ratePerMinute > 0 {
			var lastMinute int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM messages WHERE from_lane=? AND created_at_ms > ?`,
				in.FromLane, now-60_000).Scan(&lastMinute); err != nil {
				return fmt.Errorf("mailbox: rate limit: %w", err)
			}
			if lastMinute >= s.ratePerMinute {
				return fmt.Errorf("%w: sender %s exceeded %d messages/minute", ErrRateLimited, in.FromLane, s.ratePerMinute)
			}
		}

		var recipients []string
		if in.ToLane != "" {
			recipients = []string{in.ToLane}
		} else {
			rows, err := tx.QueryContext(ctx,
				`SELECT lane_id FROM topic_subscriptions WHERE topic=? ORDER BY lane_id`, in.Topic)
			if err != nil {
				return fmt.Errorf("mailbox: topic subscribers: %w", err)
			}
			for rows.Next() {
				var laneID string
				if err := rows.Scan(&laneID); err != nil {
					rows.Close()
					return fmt.Errorf("mailbox: scan subscriber: %w", err)
				}
				recipients = append(recipients, laneID)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return fmt.Errorf("mailbox: subscribers rows: %w", err)
			}
			rows.Close()
		}
		if s.maxPendingPerLane > 0 {
			for _, laneID := range recipients {
				var pending int
				if err := tx.QueryRowContext(ctx,
					`SELECT COUNT(*) FROM message_deliveries WHERE lane_id=? AND state IN ('pending','sent')`,
					laneID).Scan(&pending); err != nil {
					return fmt.Errorf("mailbox: pending check: %w", err)
				}
				if pending >= s.maxPendingPerLane {
					return fmt.Errorf("%w: recipient %s has %d/%d pending deliveries", ErrRateLimited, laneID, pending, s.maxPendingPerLane)
				}
			}
		}

		var maxSeq int64
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(seq), 0) FROM messages WHERE from_lane=? AND channel_key=?`,
			in.FromLane, channelKey).Scan(&maxSeq); err != nil {
			return fmt.Errorf("mailbox: allocate sequence: %w", err)
		}
		seq := maxSeq + 1
		id := newUUID()
		var toLane, topic any
		if in.ToLane != "" {
			toLane = in.ToLane
		} else {
			topic = in.Topic
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messages(id,idempotency_key,from_lane,to_lane,topic,channel_key,kind,
				correlation_id,reply_to,payload_ref,body,body_bytes,seq,created_at_ms,
				expires_at_ms,ack_required,trace,metadata_json)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, in.IdempotencyKey, in.FromLane, toLane, topic, channelKey, in.Kind,
			in.CorrelationID, in.ReplyTo, in.PayloadRef, in.Body, len(in.Body), seq,
			now, in.ExpiresAtMS, boolInt(ackRequired), in.Trace, in.MetadataJSON); err != nil {
			return fmt.Errorf("mailbox: insert message: %w", err)
		}
		for _, laneID := range recipients {
			if err := insertDeliveryTx(ctx, tx, id, laneID, now); err != nil {
				return err
			}
		}
		msg, err := scanMessage(tx.QueryRowContext(ctx,
			`SELECT `+messageColumns+` FROM messages WHERE id=?`, id))
		if err != nil {
			return fmt.Errorf("mailbox: read inserted message: %w", err)
		}
		result = SendResult{Message: msg}
		return nil
	})
	if err != nil {
		return SendResult{}, err
	}
	return result, nil
}

func insertDeliveryTx(ctx context.Context, tx *sql.Tx, messageID, laneID string, now int64) error {
	var leaseID string
	var epoch int64
	err := tx.QueryRowContext(ctx,
		`SELECT lease_id, lease_epoch FROM lane_bindings WHERE lane_id=?`, laneID).Scan(&leaseID, &epoch)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("mailbox: delivery binding lookup: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO message_deliveries(message_id,lane_id,state,lease_id,lease_epoch,
			attempts,next_attempt_at_ms,first_sent_at_ms,acked_at_ms,last_error,
			dead_letter,dead_letter_at_ms)
		VALUES(?,?,'pending',?,?,0,?,0,0,'',0,0)`,
		messageID, laneID, leaseID, epoch, now); err != nil {
		return fmt.Errorf("mailbox: insert delivery: %w", err)
	}
	return nil
}

func scanMessage(sc rowScanner) (Message, error) {
	var m Message
	var toLane, topic sql.NullString
	var ackRequired, deadLetter int
	err := sc.Scan(
		&m.ID, &m.IdempotencyKey, &m.FromLane, &toLane, &topic, &m.ChannelKey, &m.Kind,
		&m.CorrelationID, &m.ReplyTo, &m.PayloadRef, &m.Body, &m.BodyBytes, &m.Seq,
		&m.CreatedAtMS, &m.ExpiresAtMS, &ackRequired, &m.Trace, &m.MetadataJSON,
		&deadLetter, &m.DeadLetterReason, &m.DeadLetterAtMS,
	)
	if err != nil {
		return Message{}, err
	}
	if toLane.Valid {
		m.ToLane = toLane.String
	}
	if topic.Valid {
		m.Topic = topic.String
	}
	m.AckRequired = ackRequired != 0
	m.DeadLetter = deadLetter != 0
	return m, nil
}

// GetMessage returns one persisted message by ID (without delivery state).
func (s *Store) GetMessage(ctx context.Context, id string) (Message, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(id) == "" {
		return Message{}, fmt.Errorf("%w: message id required", ErrInvalid)
	}
	m, err := scanMessage(s.db.SQL().QueryRowContext(ctx,
		`SELECT `+messageColumns+` FROM messages WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, fmt.Errorf("mailbox: get message: %w", err)
	}
	return m, nil
}

// HandoffPackage is the structured payload carried by kind=handoff messages.
// A handoff moves task state to another lane by reference: StateRef points to
// the authoritative git/bundle/object/artifact, Cursor carries optional stream
// positions, and Body/PayloadRef on the enclosing message carry the summary.
type HandoffPackage struct {
	TaskID    string           `json:"task_id"`
	StateRef  string           `json:"state_ref"`
	FromLane  string           `json:"from_lane,omitempty"`
	Branch    string           `json:"branch,omitempty"`
	Commit    string           `json:"commit,omitempty"`
	Cursor    map[string]int64 `json:"cursor,omitempty"`
	CreatedMS int64            `json:"created_at_ms,omitempty"`
}

// HandoffInput is SendInput plus the typed handoff package. Handoffs are
// direct (to_lane) messages with kind=handoff.
type HandoffInput struct {
	FromLane       string         `json:"from_lane"`
	ToLane         string         `json:"to_lane"`
	IdempotencyKey string         `json:"idempotency_key"`
	CorrelationID  string         `json:"correlation_id,omitempty"`
	ReplyTo        string         `json:"reply_to,omitempty"`
	PayloadRef     string         `json:"payload_ref,omitempty"`
	Body           string         `json:"body,omitempty"`
	ExpiresAtMS    int64          `json:"expires_at_ms,omitempty"`
	Trace          string         `json:"trace,omitempty"`
	Package        HandoffPackage `json:"package"`
}

func validateHandoffPackage(p *HandoffPackage, fromLane string, now int64) error {
	p.TaskID = strings.TrimSpace(p.TaskID)
	p.StateRef = strings.TrimSpace(p.StateRef)
	if p.TaskID == "" || len(p.TaskID) > 256 {
		return fmt.Errorf("%w: handoff package task_id must be 1..256 bytes", ErrInvalid)
	}
	if p.StateRef == "" || len(p.StateRef) > 512 {
		return fmt.Errorf("%w: handoff package state_ref must be 1..512 bytes", ErrInvalid)
	}
	if containsSecret(p.TaskID) || containsSecret(p.StateRef) {
		return fmt.Errorf("%w: handoff package contains credential-like material", ErrInvalid)
	}
	if p.FromLane == "" {
		p.FromLane = fromLane
	}
	if p.FromLane != fromLane {
		return fmt.Errorf("%w: handoff package from_lane %q must equal sender %q", ErrInvalid, p.FromLane, fromLane)
	}
	if err := validateText("handoff state_ref", p.StateRef, 512); err != nil {
		return err
	}
	if err := validateText("handoff branch", p.Branch, 512); err != nil {
		return err
	}
	if err := validateText("handoff commit", p.Commit, 128); err != nil {
		return err
	}
	// Cursor keys are consumer channel keys such as "lane:<id>" or
	// "topic:<name>"; values must be non-negative stream positions.
	for k, v := range p.Cursor {
		if k == "" || len(k) > 160 || v < 0 || strings.ContainsAny(k, "\x00\r\n") {
			return fmt.Errorf("%w: invalid handoff cursor entry %q=%d", ErrInvalid, k, v)
		}
		if containsSecret(k) {
			return fmt.Errorf("%w: handoff cursor key contains credential-like material", ErrInvalid)
		}
	}
	if p.CreatedMS == 0 {
		p.CreatedMS = now
	}
	return nil
}

// SendHandoff validates and sends a typed handoff package as kind=handoff.
func (s *Store) SendHandoff(ctx context.Context, in HandoffInput) (SendResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateLaneID("to_lane", in.ToLane); err != nil {
		return SendResult{}, err
	}
	now := s.nowMS()
	if err := validateHandoffPackage(&in.Package, in.FromLane, now); err != nil {
		return SendResult{}, err
	}
	meta, err := json.Marshal(in.Package)
	if err != nil {
		return SendResult{}, fmt.Errorf("%w: marshal handoff package: %v", ErrInvalid, err)
	}
	return s.Send(ctx, SendInput{
		FromLane: in.FromLane, IdempotencyKey: in.IdempotencyKey,
		ToLane: in.ToLane, Kind: KindHandoff,
		CorrelationID: in.CorrelationID, ReplyTo: in.ReplyTo,
		PayloadRef: in.PayloadRef, Body: in.Body, ExpiresAtMS: in.ExpiresAtMS,
		Trace: in.Trace, MetadataJSON: string(meta),
	})
}

// ParseHandoffPackage decodes the typed package from a kind=handoff message.
func ParseHandoffPackage(m Message) (HandoffPackage, error) {
	if m.Kind != KindHandoff {
		return HandoffPackage{}, fmt.Errorf("%w: message kind is %q, not handoff", ErrInvalid, m.Kind)
	}
	var p HandoffPackage
	if err := json.Unmarshal([]byte(m.MetadataJSON), &p); err != nil {
		return HandoffPackage{}, fmt.Errorf("%w: decode handoff package: %v", ErrInvalid, err)
	}
	if err := validateHandoffPackage(&p, m.FromLane, m.CreatedAtMS); err != nil {
		return HandoffPackage{}, err
	}
	return p, nil
}
