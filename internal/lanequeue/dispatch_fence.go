package lanequeue

// Receiver-side phase-2 skeleton. No Engine, HTTP handler or keeper calls it
// yet. See docs/attempt-epoch-fencing-gpt62sol-20261216.md for activation gates.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrDispatchStartHeld     = errors.New("lanequeue: accepted start requires verified settlement")
	ErrDispatchStartConflict = errors.New("lanequeue: dispatch start binding conflicts")
	ErrDispatchResourceBusy  = errors.New("lanequeue: branch or worktree held by another dispatch")
	ErrDispatchNotGrantable  = errors.New("lanequeue: start requires a live grant on an unpaused queue")
	ErrUnverifiedCompletion  = errors.New("lanequeue: dispatch completion not verified")
)

// DispatchStart binds the epoch from ClaimTicket to one dispatch and its
// write resources. The receiver must authenticate the caller and resolve the
// keys from trusted metadata, not from caller-supplied paths or URL aliases.
// ResourceKey identifies the canonical repository + full branch ref;
// WorktreeKey identifies the actual shared write root across path aliases.
// Epoch orders grants; it is not an authentication secret.
type DispatchStart struct {
	TicketID    string
	DispatchID  string
	Epoch       int64
	ResourceKey string
	WorktreeKey string
}

// DispatchStartDecision is the durable outcome of a receiver admission. Only
// Fresh admits a start. Replays are status lookups, never instructions to
// create or resume a session. Settled means successful terminal evidence was
// previously recorded; it must not cause another start either.
type DispatchStartDecision struct {
	Fresh   bool
	Settled bool
}

// AcceptDispatchStart is the receiver's durable acceptance point, not a
// preflight check to put before an unrelated/non-idempotent POST. Claim,
// recovery, pause and this insert serialize on the same authoritative DB.
// The reference uses DefaultGrantLease; a live adapter must persist the
// authority's per-grant deadline at issuance (not accept it over the wire).
// After an ambiguous result, query or replay the same key, never a new one.
func (s *Store) AcceptDispatchStart(ctx context.Context, start DispatchStart) (DispatchStartDecision, error) {
	var decision DispatchStartDecision
	if !validEvidenceRef(start.ResourceKey) || !validEvidenceRef(start.WorktreeKey) {
		return decision, fmt.Errorf("%w: missing or invalid resource binding", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return decision, err
	}
	defer tx.Rollback()
	t, err := getTicketTx(ctx, tx, start.TicketID)
	if err != nil {
		return decision, err
	}
	if t.DispatchID != start.DispatchID {
		return decision, ErrDispatchStartConflict
	}
	if err := ValidateAttemptEpoch(t.Epoch, start.Epoch); err != nil {
		return decision, err
	}
	stored, status, err := loadDispatchStart(ctx, tx, start.DispatchID)
	if err == nil {
		if stored != start {
			return decision, ErrDispatchStartConflict
		}
		return DispatchStartDecision{Settled: status.TerminalReceiptRef != ""}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return decision, err
	}
	now := s.nowMS() // sample after acquiring the writer lock
	paused, err := metaTx(ctx, tx, metaQueuePaused)
	if err != nil {
		return decision, err
	}
	if paused != "0" || t.State != StateGranted || t.DeadlineMS <= now ||
		t.GrantedAtMS <= 0 || t.GrantedAtMS <= now-DefaultGrantLease.Milliseconds() {
		return decision, ErrDispatchNotGrantable
	}
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dispatch_starts
		 WHERE terminal_receipt_ref='' AND (resource_key=? OR worktree_key=?))`,
		start.ResourceKey, start.WorktreeKey).Scan(&held); err != nil {
		return decision, err
	}
	if held {
		return decision, ErrDispatchResourceBusy
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO dispatch_starts
		 (dispatch_id,ticket_id,epoch,resource_key,worktree_key,accepted_at_ms) VALUES(?,?,?,?,?,?)`,
		start.DispatchID, start.TicketID, start.Epoch, start.ResourceKey, start.WorktreeKey, now); err != nil {
		return decision, err
	}
	if err := insertEventTx(ctx, tx, start.TicketID, start.DispatchID, "dispatch_start_accepted", now,
		fmt.Sprintf("epoch=%d", start.Epoch)); err != nil {
		return decision, err
	}
	if err := tx.Commit(); err != nil {
		return decision, err // do not grant permission on an uncertain commit
	}
	return DispatchStartDecision{Fresh: true}, nil
}

// DispatchStartStatus is an observation of the authority's latch, not a
// live-session check. A nonempty receipt denotes durable settlement.
// Neither this status nor its absence authorizes starting or resuming work.
type DispatchStartStatus struct {
	AcceptedAtMS       int64
	TerminalReceiptRef string
}

// GetDispatchStartStatus reads the latch bound to start, without admitting a
// start or consuming a grant. It is intended for the authenticated receiver
// and reconciler, not callers presenting arbitrary resource keys.
func (s *Store) GetDispatchStartStatus(ctx context.Context, start DispatchStart) (DispatchStartStatus, error) {
	stored, status, err := loadDispatchStart(ctx, s.db, start.DispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return DispatchStartStatus{}, ErrNotFound
	}
	if err != nil {
		return DispatchStartStatus{}, err
	}
	if stored != start {
		return DispatchStartStatus{}, ErrDispatchStartConflict
	}
	return status, nil
}

// DispatchCompletionVerifier is supplied by the trusted receiver/reconciler,
// never by a worker. Success requires a terminal success receipt bound to
// this exact start (including execution generation), verified delivery
// evidence, and a monotonic guarantee that no old starter/writer can still
// run. Liveness timeouts, an inbox marker, turn_end, or a bare pending_review
// are not sufficient. Return a stable, nonsecret receipt reference.
type DispatchCompletionVerifier interface {
	VerifyDispatchCompletion(context.Context, DispatchStart) (receiptRef string, err error)
}

// SettleDispatchStart projects a verified success onto the queue, releases
// both resource holds and enqueues exactly one refill. Duplicate evidence is
// idempotent. This skeleton intentionally has no timeout/force-release API.
func (s *Store) SettleDispatchStart(ctx context.Context, start DispatchStart, verifier DispatchCompletionVerifier) (Ticket, error) {
	if verifier == nil {
		return Ticket{}, ErrUnverifiedCompletion
	}
	// Do not hold a write transaction while verifying external evidence. The
	// proof must be immutable; recheck its binding in the write transaction.
	receipt, err := verifier.VerifyDispatchCompletion(ctx, start)
	if err != nil {
		return Ticket{}, fmt.Errorf("%w: %w", ErrUnverifiedCompletion, err)
	}
	if !validEvidenceRef(receipt) {
		return Ticket{}, ErrUnverifiedCompletion
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Ticket{}, err
	}
	defer tx.Rollback()
	t, err := getTicketTx(ctx, tx, start.TicketID)
	if err != nil {
		return Ticket{}, err
	}
	if t.DispatchID != start.DispatchID {
		return Ticket{}, ErrDispatchStartConflict
	}
	if err := ValidateAttemptEpoch(t.Epoch, start.Epoch); err != nil {
		return Ticket{}, err
	}
	stored, status, err := loadDispatchStart(ctx, tx, start.DispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return Ticket{}, ErrNotCompletable
	}
	if err != nil {
		return Ticket{}, err
	}
	settled := status.TerminalReceiptRef
	if stored != start || (settled != "" && settled != receipt) {
		return Ticket{}, ErrDispatchStartConflict
	}
	if settled == receipt {
		return t, nil
	}
	if t.State != StateGranted && t.State != StateDispatched && t.State != StateUnknown {
		return Ticket{}, ErrNotCompletable
	}
	res, err := tx.ExecContext(ctx, `UPDATE dispatch_starts SET terminal_receipt_ref=?
		 WHERE dispatch_id=? AND epoch=? AND terminal_receipt_ref=''`, receipt, start.DispatchID, start.Epoch)
	if err != nil {
		return Ticket{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Ticket{}, err
	}
	if n != 1 {
		return Ticket{}, ErrDispatchStartConflict
	}
	if err := completeTicketTx(ctx, tx, t, s.nowMS(), "verified dispatch receipt"); err != nil {
		return Ticket{}, err
	}
	t, err = getTicketTx(ctx, tx, start.TicketID)
	if err != nil {
		return Ticket{}, err
	}
	if err := tx.Commit(); err != nil {
		return Ticket{}, err
	}
	s.mirrorTicket(ctx, t)
	return t, nil
}

func validEvidenceRef(ref string) bool {
	return ref != "" && len(ref) <= 512 && strings.TrimSpace(ref) == ref
}

func loadDispatchStart(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, dispatchID string) (DispatchStart, DispatchStartStatus, error) {
	var st DispatchStart
	var status DispatchStartStatus
	err := db.QueryRowContext(ctx, `SELECT ticket_id,dispatch_id,epoch,resource_key,worktree_key,accepted_at_ms,terminal_receipt_ref
		FROM dispatch_starts WHERE dispatch_id=?`, dispatchID).Scan(&st.TicketID, &st.DispatchID, &st.Epoch, &st.ResourceKey,
		&st.WorktreeKey, &status.AcceptedAtMS, &status.TerminalReceiptRef)
	return st, status, err
}

func hasDispatchStartTx(ctx context.Context, tx *sql.Tx, ticketID string) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dispatch_starts WHERE ticket_id=?)`, ticketID).Scan(&found)
	return found, err
}
