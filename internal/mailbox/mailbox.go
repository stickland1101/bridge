// Package mailbox implements the cross-executor interaction phase-1 storage
// core on top of the control-plane unified DB (internal/bridgedb).
//
// It is deliberately transport-free: there is no point-to-point connection,
// tunnel, HTTP server, or push worker in this package. A lane interacts with
// the mailbox only through the control-plane store/API; persistence happens
// before delivery, delivery is at-least-once, and acknowledgements are
// idempotent per (message_id, lane_id).
package mailbox

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

const (
	// MaxBodyBytes is the hard message body limit from the design contract.
	MaxBodyBytes = 4096
	// MaxPayloadRefBytes is the payload reference limit.
	MaxPayloadRefBytes = 512
	// MaxMetadataBytes bounds metadata_json (small structured fields only).
	MaxMetadataBytes = 16384
	// DefaultPollLimit / MaxPollLimit: 0 means unlimited. Explicit positive
	// poll limits are honoured; there is no self-imposed default or ceiling.
	DefaultPollLimit = 0
	MaxPollLimit     = 0
	// DefaultMaxAttempts is the delivery retry cap before dead-lettering.
	// 0 means unlimited; explicit positive values still dead-letter at the cap.
	DefaultMaxAttempts = 0
	// DefaultRatePerMinute is the per-sender send quota. 0 means unlimited.
	DefaultRatePerMinute = 0
	// DefaultMaxPendingPerLane bounds unacked direct deliveries per lane.
	DefaultMaxPendingPerLane = 0
)

// Message kinds. Handoff is a first-class package kind (see HandoffPackage).
const (
	KindRequest  = "request"
	KindResponse = "response"
	KindEvent    = "event"
	KindControl  = "control"
	KindHandoff  = "handoff"
)

// Delivery states. Expired (TTL) and dead (retry exhausted) are terminal and
// set the dead-letter flag while keeping their distinct state for auditing.
const (
	DeliveryPending = "pending"
	DeliverySent    = "sent"
	DeliveryAcked   = "acked"
	DeliveryExpired = "expired"
	DeliveryDead    = "dead"
)

// Ack results.
const (
	ResultAccepted = "accepted"
	ResultDone     = "done"
	ResultRejected = "rejected"
	ResultFailed   = "failed"
	ResultOK       = "ok"
)

var (
	// ErrInvalid marks caller input that violates the mailbox contract.
	ErrInvalid = errors.New("mailbox: invalid input")
	// ErrNotFound marks a missing message/binding/delivery.
	ErrNotFound = errors.New("mailbox: not found")
	// ErrConflict marks a state conflict (for example acking a terminal delivery).
	ErrConflict = errors.New("mailbox: state conflict")
	// ErrStaleLeaseEpoch marks an ack/poll from an old or unknown lease binding.
	ErrStaleLeaseEpoch = errors.New("mailbox: stale lease epoch")
	// ErrAckConflict marks a second ack with a different result/detail_ref.
	ErrAckConflict = errors.New("mailbox: ack result conflict")
	// ErrRateLimited marks send quota/backpressure limits.
	ErrRateLimited = errors.New("mailbox: rate limited")
)

var validKinds = map[string]bool{
	KindRequest: true, KindResponse: true, KindEvent: true,
	KindControl: true, KindHandoff: true,
}

var validResults = map[string]bool{
	ResultAccepted: true, ResultDone: true, ResultRejected: true,
	ResultFailed: true, ResultOK: true,
}

var validDeliveryStates = map[string]bool{
	DeliveryPending: true, DeliverySent: true, DeliveryAcked: true,
	DeliveryExpired: true, DeliveryDead: true,
}

var (
	// Same class of checks used by credbroker's audit sanitizer: plaintext
	// capability tokens, classic credential literals, URL userinfo, and PEM
	// private keys must never enter the mailbox DB.
	tokenPattern    = regexp.MustCompile(`\b(?:cbt|cbk|cba|cnb)_[A-Za-z0-9_-]{8,}\b`)
	secretPattern   = regexp.MustCompile(`(?i)(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9]{16,}|x-access-token:[^ @]+|://[^/@\s]+:[^/@\s]+@|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)
	allowedRefTypes = []string{"git://", "bundle://", "object://", "artifact://"}
)

// Options configures a mailbox store. Zero values are safe standalone values.
type Options struct {
	// Path is the unified DB path when DB is nil. Defaults to bridgedb.DefaultPath.
	Path string
	// Role is registered in instances when this store opens the unified DB.
	Role string
	// Now overrides the clock (tests and deterministic TTL/backoff checks).
	Now func() time.Time
	// DB reuses an already-open unified DB store (the caller still owns Close).
	DB *bridgedb.Store
	// MaxAttempts is the retry cap before dead-lettering (default 5).
	MaxAttempts int
	// RatePerMinute caps sends per from_lane in a rolling minute. Zero uses the
	// design default (30); a negative value disables send rate limiting.
	RatePerMinute int
	// MaxPendingPerLane caps unacked direct deliveries per recipient lane. Zero
	// uses the design default (256); a negative value disables the cap.
	MaxPendingPerLane int
}

// Store is a mailbox handle bound to one unified DB.
type Store struct {
	db                *bridgedb.Store
	ownsDB            bool
	now               func() time.Time
	maxAttempts       int
	ratePerMinute     int
	maxPendingPerLane int
	closeOnce         sync.Once
}

// Open opens (or creates/migrates) the unified DB and returns a mailbox store.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxAttempts < 0 {
		opts.MaxAttempts = 0
	}
	if opts.RatePerMinute < 0 {
		opts.RatePerMinute = 0
	}
	if opts.MaxPendingPerLane < 0 {
		opts.MaxPendingPerLane = 0
	}
	owns := false
	db := opts.DB
	if db == nil {
		role := strings.TrimSpace(opts.Role)
		if role == "" {
			role = "mailbox"
		}
		opened, err := bridgedb.Open(ctx, bridgedb.Options{
			Path: opts.Path, Role: role, Now: opts.Now,
		})
		if err != nil {
			return nil, err
		}
		db = opened
		owns = true
	}
	return &Store{
		db: db, ownsDB: owns, now: opts.Now,
		maxAttempts: opts.MaxAttempts, ratePerMinute: opts.RatePerMinute,
		maxPendingPerLane: opts.MaxPendingPerLane,
	}, nil
}

// Close closes the unified DB only when this store opened it.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var err error
	s.closeOnce.Do(func() {
		if s.ownsDB && s.db != nil {
			err = s.db.Close()
		}
	})
	return err
}

// DBPath returns the resolved unified DB path.
func (s *Store) DBPath() string { return s.db.Path() }

func (s *Store) nowMS() int64 { return s.now().UTC().UnixMilli() }

func (s *Store) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.db.DegradedReason() != "" {
		return fmt.Errorf("mailbox: unified DB degraded: %s", s.db.DegradedReason())
	}
	return s.db.WithTx(ctx, fn)
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (i % 8 * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst[:])
}

func containsSecret(v string) bool {
	return tokenPattern.MatchString(v) || secretPattern.MatchString(v)
}

func validateText(field, v string, max int) error {
	if len(v) > max {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalid, field, max)
	}
	if containsSecret(v) {
		return fmt.Errorf("%w: %s contains credential-like material", ErrInvalid, field)
	}
	return nil
}

func validateLaneID(field, v string) error {
	if v == "" || len(v) > 128 {
		return fmt.Errorf("%w: %s must be 1..128 bytes", ErrInvalid, field)
	}
	if strings.ContainsAny(v, "\x00\r\n\t ") {
		return fmt.Errorf("%w: %s contains whitespace/control characters", ErrInvalid, field)
	}
	return validateText(field, v, 128)
}

func validateTopic(field, v string) error {
	if v == "" || len(v) > 128 {
		return fmt.Errorf("%w: %s must be 1..128 bytes", ErrInvalid, field)
	}
	if strings.ContainsAny(v, "\x00\r\n\t ") {
		return fmt.Errorf("%w: %s contains whitespace/control characters", ErrInvalid, field)
	}
	return validateText(field, v, 128)
}

func validatePayloadRef(ref string) error {
	if ref == "" {
		return nil
	}
	if len(ref) > MaxPayloadRefBytes {
		return fmt.Errorf("%w: payload_ref exceeds %d bytes", ErrInvalid, MaxPayloadRefBytes)
	}
	ok := false
	for _, prefix := range allowedRefTypes {
		if strings.HasPrefix(ref, prefix) {
			ok = true
			break
		}
	}
	if !ok {
		return fmt.Errorf("%w: payload_ref must use git://, bundle://, object:// or artifact://", ErrInvalid)
	}
	return validateText("payload_ref", ref, MaxPayloadRefBytes)
}

func normalizeMetadata(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "{}"
	}
	if len(raw) > MaxMetadataBytes {
		return "", fmt.Errorf("%w: metadata_json exceeds %d bytes", ErrInvalid, MaxMetadataBytes)
	}
	if !json.Valid([]byte(raw)) {
		return "", fmt.Errorf("%w: metadata_json is not valid JSON", ErrInvalid)
	}
	if containsSecret(raw) {
		return "", fmt.Errorf("%w: metadata_json contains credential-like material", ErrInvalid)
	}
	return raw, nil
}

func normalizeKind(kind string) (string, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if !validKinds[kind] {
		return "", fmt.Errorf("%w: kind %q", ErrInvalid, kind)
	}
	return kind, nil
}

func normalizeResult(result string) (string, error) {
	result = strings.ToLower(strings.TrimSpace(result))
	if result == "" {
		result = ResultOK
	}
	if !validResults[result] {
		return "", fmt.Errorf("%w: ack result %q", ErrInvalid, result)
	}
	return result, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
