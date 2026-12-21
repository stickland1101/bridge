package lanequeue

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Slot/pause/refill guardrails from the lane-queue v2 acceptance contract.
// They live in the queue store (and are enforced by Engine.Tick) so callers
// cannot bypass them by passing a larger batch or an arbitrary slot count.
const (
	DefaultTargetSlots = 13
	// DefaultHardMaxSlots is 0: no bridge-invented ceiling. A positive value
	// is an explicit measured hard limit from the operator.
	DefaultHardMaxSlots = 0
	// DefaultMinSlots is a low-water warning, never a floor or a fill target.
	DefaultMinSlots = 8
	// DefaultRefillRate coalesces completion-triggered refills to at most one
	// effective refill pass per 30 seconds.
	DefaultRefillRate = 30 * time.Second
)

const (
	metaSlotTarget         = "slot_target"
	metaSlotHardMax        = "slot_hard_max"
	metaSlotMin            = "slot_min"
	metaSlotDesired        = "slot_desired"
	metaSlotWatermarkLow   = "slot_watermark_low"
	metaQueuePaused        = "queue_paused"
	metaPauseReason        = "pause_reason"
	metaPauseAtMS          = "pause_at_ms"
	metaRefillPending      = "refill_pending"
	metaRefillRequestedAt  = "refill_requested_at_ms"
	metaLastRefillAt       = "last_refill_at_ms"
	metaRefillDeferredReq  = "refill_deferred_req"
	eventSlotPolicyChanged = "slot_policy_changed"
	eventSlotWatermarkLow  = "slot_watermark_low"
	eventQueuePaused       = "queue_paused"
	eventQueueResumed      = "queue_resumed"
	eventRefillTriggered   = "refill_triggered"
	eventRefillDeferred    = "refill_deferred"
	eventInboxWakeRefill   = "inbox_wake_refill_requested"
)

// SlotPolicy describes the dispatch concurrency guardrail. Target is the
// nominal setpoint (13), Min is a low-water warning (8), HardMax is an explicit
// measured hard limit (0 = unlimited), and Desired is the runtime setpoint.
// Effective is the concurrency limit enforced by the Engine.
type SlotPolicy struct {
	Target  int `json:"target"`
	HardMax int `json:"hard_max"`
	Min     int `json:"min"`
	Desired int `json:"desired"`
}

// DefaultSlotPolicy returns target=13, hard_max=0 (unlimited), min=8, desired=13.
func DefaultSlotPolicy() SlotPolicy {
	return SlotPolicy{
		Target: DefaultTargetSlots, HardMax: DefaultHardMaxSlots,
		Min: DefaultMinSlots, Desired: DefaultTargetSlots,
	}
}

// Normalize fills invalid fields and applies an explicit positive hard limit.
// A zero HardMax stays unlimited (it is never back-filled with 18), and Min is
// only a watermark: it neither truncates nor raises Desired.
func (p SlotPolicy) Normalize() SlotPolicy {
	d := DefaultSlotPolicy()
	if p.HardMax < 0 {
		p.HardMax = 0
	}
	if p.Min <= 0 {
		p.Min = d.Min
	}
	if p.Target <= 0 {
		p.Target = d.Target
	}
	if p.Desired <= 0 {
		p.Desired = p.Target
	}
	if p.HardMax > 0 {
		if p.Target > p.HardMax {
			p.Target = p.HardMax
		}
		if p.Desired > p.HardMax {
			p.Desired = p.HardMax
		}
	}
	return p
}

// Effective returns the dispatch concurrency limit. It is exactly Desired
// unless an explicit positive HardMax truncates it.
func (p SlotPolicy) Effective() int {
	return p.Normalize().Desired
}

// Watermark returns the low-water warning level.
func (p SlotPolicy) Watermark() int { return p.Normalize().Min }

// BelowWatermark reports a warning condition, not a policy violation: the
// effective limit is below Min but is still honoured unchanged.
func (p SlotPolicy) BelowWatermark() bool {
	n := p.Normalize()
	return n.Min > 0 && n.Desired < n.Min
}

// SetSlotPolicy persists a guarded slot policy and appends a parameter-change
// audit event. Out-of-range values are clamped, never accepted verbatim.
func (s *Store) SetSlotPolicy(ctx context.Context, p SlotPolicy) (SlotPolicy, error) {
	requested := p
	applied := p.Normalize()
	nowMS := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SlotPolicy{}, fmt.Errorf("lanequeue: begin slot policy: %w", err)
	}
	defer tx.Rollback()
	values := []struct {
		key string
		val int
	}{
		{metaSlotTarget, applied.Target},
		{metaSlotHardMax, applied.HardMax},
		{metaSlotMin, applied.Min},
		{metaSlotDesired, applied.Desired},
	}
	for _, kv := range values {
		if err := setMetaTx(ctx, tx, kv.key, strconv.Itoa(kv.val)); err != nil {
			return SlotPolicy{}, err
		}
	}
	detail := fmt.Sprintf(
		"requested target=%d hard_max=%d min=%d desired=%d; applied target=%d hard_max=%d min=%d desired=%d",
		requested.Target, requested.HardMax, requested.Min, requested.Desired,
		applied.Target, applied.HardMax, applied.Min, applied.Desired)
	if applied.BelowWatermark() {
		detail += fmt.Sprintf("; below_watermark effective=%d watermark=%d (warning only)", applied.Effective(), applied.Min)
	}
	if err := insertEventTx(ctx, tx, "", "", eventSlotPolicyChanged, nowMS, detail); err != nil {
		return SlotPolicy{}, err
	}
	if err := tx.Commit(); err != nil {
		return SlotPolicy{}, fmt.Errorf("lanequeue: commit slot policy: %w", err)
	}
	return applied, nil
}

// SlotPolicy reads the persisted slot policy, returning the guarded v2 default
// when the queue has not stored one yet.
func (s *Store) SlotPolicy(ctx context.Context) (SlotPolicy, error) {
	d := DefaultSlotPolicy()
	target, err := s.metaInt(ctx, metaSlotTarget, d.Target)
	if err != nil {
		return SlotPolicy{}, err
	}
	hard, err := s.metaInt(ctx, metaSlotHardMax, d.HardMax)
	if err != nil {
		return SlotPolicy{}, err
	}
	min, err := s.metaInt(ctx, metaSlotMin, d.Min)
	if err != nil {
		return SlotPolicy{}, err
	}
	desired, err := s.metaInt(ctx, metaSlotDesired, d.Desired)
	if err != nil {
		return SlotPolicy{}, err
	}
	return SlotPolicy{Target: target, HardMax: hard, Min: min, Desired: desired}.Normalize(), nil
}

// NoteSlotWatermark records a low-water transition in the audit log. It is a
// warning only: the effective limit is never changed here. Repeating the same
// state does not append another event.
func (s *Store) NoteSlotWatermark(ctx context.Context, limit, watermark int) (bool, error) {
	low := watermark > 0 && limit < watermark
	nowMS := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return low, fmt.Errorf("lanequeue: begin watermark note: %w", err)
	}
	defer tx.Rollback()
	prev, err := metaTx(ctx, tx, metaSlotWatermarkLow)
	if err != nil {
		return low, err
	}
	was := prev == "1"
	if low == was {
		return low, nil
	}
	cur := "0"
	if low {
		cur = "1"
	}
	if err := setMetaTx(ctx, tx, metaSlotWatermarkLow, cur); err != nil {
		return low, err
	}
	if low {
		detail := fmt.Sprintf("effective=%d watermark=%d (warning only; no truncation or forced fill)", limit, watermark)
		if err := insertEventTx(ctx, tx, "", "", eventSlotWatermarkLow, nowMS, detail); err != nil {
			return low, err
		}
	}
	if err := tx.Commit(); err != nil {
		return low, fmt.Errorf("lanequeue: commit watermark note: %w", err)
	}
	return low, nil
}

// PauseState is the persisted operator pause/rollback state of the queue.
type PauseState struct {
	Paused      bool   `json:"paused"`
	Reason      string `json:"reason,omitempty"`
	UpdatedAtMS int64  `json:"updated_at_ms,omitempty"`
}

// Pause stops new claims/dispatches while keeping queued tickets and pending
// done-triggered refills intact. Resuming rolls the pause back without losing
// queue state.
func (s *Store) Pause(ctx context.Context, reason string) (PauseState, error) {
	return s.setPaused(ctx, true, reason)
}

// Resume rolls back a pause and re-enables dispatch.
func (s *Store) Resume(ctx context.Context, reason string) (PauseState, error) {
	return s.setPaused(ctx, false, reason)
}

func (s *Store) setPaused(ctx context.Context, paused bool, reason string) (PauseState, error) {
	reason = strings.TrimSpace(reason)
	kind := eventQueueResumed
	if paused {
		kind = eventQueuePaused
		if reason == "" {
			reason = "operator paused"
		}
	} else if reason == "" {
		reason = "operator resumed (pause rollback)"
	}
	nowMS := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PauseState{}, fmt.Errorf("lanequeue: begin pause update: %w", err)
	}
	defer tx.Rollback()
	pausedVal := "0"
	storedReason := ""
	if paused {
		pausedVal = "1"
		storedReason = reason
	}
	if err := setMetaTx(ctx, tx, metaQueuePaused, pausedVal); err != nil {
		return PauseState{}, err
	}
	if err := setMetaTx(ctx, tx, metaPauseReason, storedReason); err != nil {
		return PauseState{}, err
	}
	if err := setMetaTx(ctx, tx, metaPauseAtMS, strconv.FormatInt(nowMS, 10)); err != nil {
		return PauseState{}, err
	}
	if err := insertEventTx(ctx, tx, "", "", kind, nowMS, reason); err != nil {
		return PauseState{}, err
	}
	if err := tx.Commit(); err != nil {
		return PauseState{}, fmt.Errorf("lanequeue: commit pause update: %w", err)
	}
	state := PauseState{Paused: paused, UpdatedAtMS: nowMS}
	if paused {
		state.Reason = reason
	}
	return state, nil
}

// Paused returns the current pause state. A missing pause record means the
// queue is active.
func (s *Store) Paused(ctx context.Context) (PauseState, error) {
	val, err := s.metaValue(ctx, metaQueuePaused)
	if err != nil {
		return PauseState{}, err
	}
	reason, err := s.metaValue(ctx, metaPauseReason)
	if err != nil {
		return PauseState{}, err
	}
	at, err := s.metaInt64(ctx, metaPauseAtMS)
	if err != nil {
		return PauseState{}, err
	}
	return PauseState{
		Paused:      strings.TrimSpace(val) == "1",
		Reason:      reason,
		UpdatedAtMS: at,
	}, nil
}

// RefillDecision reports what ClaimRefillTrigger did with a pending done-event
// refill request.
type RefillDecision struct {
	Triggered       bool  `json:"triggered,omitempty"`
	Pending         bool  `json:"pending,omitempty"`
	RateLimited     bool  `json:"rate_limited,omitempty"`
	RequestedAtMS   int64 `json:"requested_at_ms,omitempty"`
	LastRefillAtMS  int64 `json:"last_refill_at_ms,omitempty"`
	NextAllowedAtMS int64 `json:"next_allowed_at_ms,omitempty"`
}

// ClaimRefillTrigger atomically consumes a pending done-event refill request.
// The first pending request triggers immediately; later requests within the
// rate window stay pending (coalesced) and return RateLimited until the window
// expires. An absent request is a no-op.
func (s *Store) ClaimRefillTrigger(ctx context.Context, now time.Time, rate time.Duration) (RefillDecision, error) {
	if now.IsZero() {
		now = s.opts.Now()
	}
	if rate <= 0 {
		rate = DefaultRefillRate
	}
	rateMS := rate.Milliseconds()
	nowMS := now.UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RefillDecision{}, fmt.Errorf("lanequeue: begin refill trigger: %w", err)
	}
	defer tx.Rollback()

	pendingVal, err := metaTx(ctx, tx, metaRefillPending)
	if err != nil {
		return RefillDecision{}, err
	}
	if strings.TrimSpace(pendingVal) != "1" {
		return RefillDecision{}, nil
	}
	requested, err := metaInt64Tx(ctx, tx, metaRefillRequestedAt)
	if err != nil {
		return RefillDecision{}, err
	}
	if requested == 0 {
		requested = nowMS
	}
	last, err := metaInt64Tx(ctx, tx, metaLastRefillAt)
	if err != nil {
		return RefillDecision{}, err
	}
	dec := RefillDecision{Pending: true, RequestedAtMS: requested, LastRefillAtMS: last}
	if last > 0 && nowMS < last+rateMS {
		dec.RateLimited = true
		dec.NextAllowedAtMS = last + rateMS
		deferredReq, err := metaTx(ctx, tx, metaRefillDeferredReq)
		if err != nil {
			return RefillDecision{}, err
		}
		if strings.TrimSpace(deferredReq) != strconv.FormatInt(requested, 10) {
			detail := fmt.Sprintf("requested_at_ms=%d last_refill_at_ms=%d rate_ms=%d next_allowed_at_ms=%d",
				requested, last, rateMS, dec.NextAllowedAtMS)
			if err := insertEventTx(ctx, tx, "", "", eventRefillDeferred, nowMS, detail); err != nil {
				return RefillDecision{}, err
			}
			if err := setMetaTx(ctx, tx, metaRefillDeferredReq, strconv.FormatInt(requested, 10)); err != nil {
				return RefillDecision{}, err
			}
		}
		if err := tx.Commit(); err != nil {
			return RefillDecision{}, fmt.Errorf("lanequeue: commit refill deferred: %w", err)
		}
		return dec, nil
	}

	dec.Triggered = true
	dec.Pending = false
	dec.LastRefillAtMS = nowMS
	dec.NextAllowedAtMS = nowMS + rateMS
	if err := setMetaTx(ctx, tx, metaRefillPending, "0"); err != nil {
		return RefillDecision{}, err
	}
	if err := setMetaTx(ctx, tx, metaLastRefillAt, strconv.FormatInt(nowMS, 10)); err != nil {
		return RefillDecision{}, err
	}
	if err := setMetaTx(ctx, tx, metaRefillDeferredReq, ""); err != nil {
		return RefillDecision{}, err
	}
	detail := fmt.Sprintf("requested_at_ms=%d last_refill_at_ms=%d rate_ms=%d",
		requested, last, rateMS)
	if err := insertEventTx(ctx, tx, "", "", eventRefillTriggered, nowMS, detail); err != nil {
		return RefillDecision{}, err
	}
	if err := tx.Commit(); err != nil {
		return RefillDecision{}, fmt.Errorf("lanequeue: commit refill trigger: %w", err)
	}
	return dec, nil
}

// RequestRefill asks the dispatcher to check for free slots without
// completing a ticket or releasing a slot. A done/blocked inbox hint can
// wake the dispatcher, but is not terminal evidence. The request and audit
// event commit together; ClaimRefillTrigger applies the same rate guard.
func (s *Store) RequestRefill(ctx context.Context, reason string) error {
	reason = clip(strings.TrimSpace(reason), 300)
	if reason == "" {
		reason = "lane-inbox wake refill requested"
	}
	nowMS := s.nowMS()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("lanequeue: begin inbox-wake refill request: %w", err)
	}
	defer tx.Rollback()
	if err := markRefillPendingTx(ctx, tx, nowMS); err != nil {
		return err
	}
	if err := insertEventTx(ctx, tx, "", "", eventInboxWakeRefill, nowMS, reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("lanequeue: commit inbox-wake refill request: %w", err)
	}
	return nil
}

// markRefillPendingTx preserves the first pending request's timestamp.
// Later completions or hints cannot hide time spent waiting in this batch.
func markRefillPendingTx(ctx context.Context, tx *sql.Tx, nowMS int64) error {
	pending, err := metaTx(ctx, tx, metaRefillPending)
	if err != nil {
		return err
	}
	if pending == "1" {
		return nil
	}
	if err := setMetaTx(ctx, tx, metaRefillPending, "1"); err != nil {
		return err
	}
	return setMetaTx(ctx, tx, metaRefillRequestedAt, strconv.FormatInt(nowMS, 10))
}

// ActiveSlots also counts an unresolved receiver start in quarantine. A
// stale lease does not prove that the remote session stopped using its slot.
func (s *Store) ActiveSlots(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tickets t WHERE t.state IN (?,?) OR EXISTS
		 (SELECT 1 FROM dispatch_starts a WHERE a.ticket_id=t.ticket_id AND a.terminal_receipt_ref='')`,
		StateGranted, StateDispatched).Scan(&n); err != nil {
		return 0, fmt.Errorf("lanequeue: count active slots: %w", err)
	}
	return n, nil
}

func (s *Store) metaValue(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("lanequeue: read meta %s: %w", key, err)
	}
	return val, nil
}

func (s *Store) metaInt64(ctx context.Context, key string) (int64, error) {
	val, err := s.metaValue(ctx, key)
	if err != nil {
		return 0, err
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return 0, nil // tolerate legacy/corrupt metadata by falling back to zero
	}
	return n, nil
}

func (s *Store) metaInt(ctx context.Context, key string, fallback int) (int, error) {
	val, err := s.metaValue(ctx, key)
	if err != nil {
		return 0, err
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(val)
	if err != nil {
		return fallback, nil // fail safe to the guarded default
	}
	return n, nil
}

func metaTx(ctx context.Context, tx *sql.Tx, key string) (string, error) {
	var val string
	err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("lanequeue: read meta %s: %w", key, err)
	}
	return val, nil
}

func metaInt64Tx(ctx context.Context, tx *sql.Tx, key string) (int64, error) {
	val, err := metaTx(ctx, tx, key)
	if err != nil {
		return 0, err
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return 0, nil
	}
	return n, nil
}

func setMetaTx(ctx context.Context, tx *sql.Tx, key, value string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	if err != nil {
		return fmt.Errorf("lanequeue: write meta %s: %w", key, err)
	}
	return nil
}
