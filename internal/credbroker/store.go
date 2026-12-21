package credbroker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Lifecycle limits from the design doc §4.4. They are enforced at issue time
// so a caller cannot ask for a "day pass".
const (
	DefaultTTL    = 30 * time.Minute
	MaxTokenTTL   = 4 * time.Hour
	DefaultMaxTTL = 8 * time.Hour
	MaxTokenLife  = 8 * time.Hour
	MinTokenTTL   = time.Minute
)

// IssueInput is what acp-remote would pass over the unix socket. The grant set
// is the pre-authorization decision and is immutable for the token's life.
type IssueInput struct {
	Trace   string
	Session string
	Lane    string
	Backend string
	Lease   string
	Repo    string
	TTL     time.Duration
	MaxTTL  time.Duration
	Kind    string // "git" (default) or "ai"
	Grants  []Grant

	// Stage6 lease-scoped lifecycle. Zero on every non-lease path, so records
	// issued by Stage1-5 keep exactly their old shape.
	LeaseRenewInterval time.Duration
	LeaseMaxRenews     int

	// Stage7 derived lane capability. AbsoluteMaxExpiresAt carries the parent
	// lease's hard deadline so a derived token can never outlive the lease it
	// was derived from; DerivedFrom records the parent id for audit. Both are
	// zero on every other path, so existing records keep their exact shape.
	AbsoluteMaxExpiresAt time.Time
	DerivedFrom          string

	// leaseBootstrap marks an issuance that came from LeaseSpec.Normalize or a
	// lease derivation. It is intentionally unexported: only those two in-package
	// paths can set it, so allow_integration cannot be minted by a dispatch or a
	// hand-written /v1/capability request.
	leaseBootstrap bool
	parentHash     string // only set by Derive; recheck under the issue lock
}

// ErrNotFound is returned by Lookup/Revoke when the token or binding is unknown.
var ErrNotFound = errors.New("cred-broker: not found")

// Store holds capability records. Only sha256(token) is kept on disk.
//
// Persistence is a 0600 JSON file written via temp-file + rename, same
// atomic-replace discipline as the existing claim/nonce stores. The POC is a
// single process, so the mutex is the only concurrency control needed.
type Store struct {
	mu      sync.Mutex
	nowMu   sync.RWMutex
	path    string
	now     func() time.Time
	caps    map[string]*Capability // token sha256 -> record
	dirty   bool
	capSink CapabilitySink

	// leaseWatchers is the broker-side single-owner slot per lease+lane. It is
	// deliberately not persisted and not part of Capability: it is a short
	// lived coordination lease for watcher processes (including other hosts),
	// not credential state. A broker restart clears it and lets watchers
	// re-claim.
	leaseWatchers map[string]*leaseWatcherSlot
	leaseEpoch    int64
}

// leaseWatcherSlot records the current watcher owner of one lease+lane. Epoch
// increases monotonically on every claim/takeover so a superseded owner can be
// refused on its next renewal instead of continuing to burn MaxRenews.
type leaseWatcherSlot struct {
	Lease     string
	Lane      string
	Owner     string
	Epoch     int64
	ClaimedAt time.Time
	ExpiresAt time.Time
	TTL       time.Duration
}

type storeFile struct {
	Version      int           `json:"version"`
	Capabilities []*Capability `json:"capabilities"`
}

// OpenStore loads (or creates) the capability file. An empty path keeps the
// store memory-only, which is what the tests use.
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now, caps: map[string]*Capability{},
		leaseWatchers: map[string]*leaseWatcherSlot{}}
	if path == "" {
		return s, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("cred-broker: state dir: %w", err)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cred-broker: read capability store: %w", err)
	}
	var f storeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("cred-broker: parse capability store: %w", err)
	}
	for _, c := range f.Capabilities {
		if c == nil || c.TokenSHA256 == "" {
			continue
		}
		if c.Status == "" {
			c.Status = StatusActive
		}
		if c.Audience == "" {
			c.Audience = "lane"
		}
		s.caps[c.TokenSHA256] = c
	}
	return s, nil
}

// SetClock is for tests only. The clock is swapped under its own lock because
// the data plane reads it from HTTP goroutines.
func (s *Store) SetClock(f func() time.Time) {
	s.nowMu.Lock()
	s.now = f
	s.nowMu.Unlock()
}

// clock reads the current time source safely.
func (s *Store) clock() time.Time {
	s.nowMu.RLock()
	f := s.now
	s.nowMu.RUnlock()
	if f == nil {
		return time.Now()
	}
	return f()
}

// Issue mints a new capability and returns the plaintext token exactly once.
func (s *Store) Issue(in IssueInput) (string, *Capability, error) {
	if len(in.Grants) == 0 {
		return "", nil, fmt.Errorf("cred-broker: issue without grants")
	}
	kind, err := issueKind(in.Kind, in.Grants)
	if err != nil {
		return "", nil, err
	}
	repo := strings.TrimSpace(in.Repo)
	if kind == KindGit {
		if err := ValidateExactRepoBinding(repo); err != nil {
			return "", nil, &Denial{Code: CodeRepoNotAllowed, Op: "issue", Hint: err.Error()}
		}
	}
	for _, g := range in.Grants {
		if strings.TrimSpace(g.Entry) == "" || len(g.Ops) == 0 {
			return "", nil, fmt.Errorf("cred-broker: grant needs entry and ops")
		}
		if g.AllowIntegration && !in.leaseBootstrap {
			return "", nil, fmt.Errorf("cred-broker: allow_integration is only available through lease bootstrap")
		}
		if err := validateGrant(kind, g); err != nil {
			return "", nil, err
		}
	}
	// An AI virtual key is per-lane by construction; without a lane the
	// quota could not be attributed to anything. A generic capability is
	// per-lane for the same reason: the injection may only be redeemed by the
	// lane it was issued to.
	if (kind == KindAI || kind == KindAPI) && strings.TrimSpace(in.Lane) == "" {
		return "", nil, fmt.Errorf("cred-broker: %s capability needs a lane binding", kind)
	}
	ttl := in.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if ttl < MinTokenTTL || ttl > MaxTokenTTL {
		return "", nil, fmt.Errorf("cred-broker: ttl %s outside [%s,%s]", ttl, MinTokenTTL, MaxTokenTTL)
	}
	maxTTL := in.MaxTTL
	if maxTTL <= 0 {
		maxTTL = DefaultMaxTTL
	}
	if maxTTL < ttl || maxTTL > MaxTokenLife {
		return "", nil, fmt.Errorf("cred-broker: max_ttl %s outside [ttl,%s]", maxTTL, MaxTokenLife)
	}

	token, sum, err := newTokenWithPrefix(prefixForKind(kind))
	if err != nil {
		return "", nil, err
	}
	// Git capabilities keep the sha256 prefix as their id (the POC contract).
	// AI virtual keys and generic capabilities get an opaque random id instead:
	// their audit rows must carry no key-derived material at all, not even a
	// truncated hash.
	id := sum[:12]
	if kind == KindAI || kind == KindAPI {
		if id, err = randomID(); err != nil {
			return "", nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock().UTC()
	if in.parentHash != "" {
		if _, err := s.activeParentLocked(in.parentHash, now); err != nil {
			return "", nil, err
		}
	}
	maxExpires := now.Add(maxTTL)
	if abs := in.AbsoluteMaxExpiresAt; !abs.IsZero() {
		// A derived capability's hard deadline is the parent lease's. It may
		// only shorten the window, never extend it. Derive has already
		// reserved slack, but a delay before taking this lock can exhaust it.
		if abs.Before(now.Add(ttl)) {
			return "", nil, fmt.Errorf("cred-broker: absolute hard deadline is inside ttl %s", ttl)
		}
		if abs.Before(maxExpires) {
			maxExpires = abs.UTC()
		}
	}
	c := &Capability{
		ID:           id,
		TokenSHA256:  sum,
		Kind:         kind,
		Trace:        in.Trace,
		Session:      in.Session,
		Lane:         in.Lane,
		Backend:      in.Backend,
		Lease:        in.Lease,
		Repo:         repo,
		Grants:       cloneGrants(in.Grants),
		IssuedAt:     now,
		ExpiresAt:    now.Add(ttl),
		MaxExpiresAt: maxExpires,
		DerivedFrom:  in.DerivedFrom,
		Status:       StatusActive,
		Audience:     "lane",
	}
	if in.LeaseRenewInterval > 0 {
		c.RenewIntervalS = int(in.LeaseRenewInterval / time.Second)
	}
	if in.LeaseMaxRenews > 0 {
		c.MaxRenews = in.LeaseMaxRenews
	}

	s.caps[sum] = c
	if err := s.saveLocked(); err != nil {
		delete(s.caps, sum)
		return "", nil, err
	}
	s.notifyCapabilityLocked(c)
	return token, c.Clone(), nil
}

// activeParent snapshots an active derivation parent. The same check runs
// under the issue lock, so End cannot miss a child inserted after revocation.
func (s *Store) activeParent(hash string) (*Capability, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.activeParentLocked(hash, s.clock().UTC())
	if err != nil {
		return nil, err
	}
	return c.Clone(), nil
}

func (s *Store) activeParentLocked(hash string, now time.Time) (*Capability, error) {
	c := s.caps[hash]
	if c == nil {
		return nil, ErrNotFound
	}
	if d := c.active(now); d != nil {
		return nil, d
	}
	return c, nil
}

// issueKind resolves the capability kind. An unspecified kind is inferred from
// the grant operations so a caller that only knows "these are chat grants"
// cannot accidentally mint a git capability that opens the git plane.
func issueKind(want string, grants []Grant) (string, error) {
	want = strings.TrimSpace(strings.ToLower(want))
	if want != "" && want != KindGit && want != KindAI && want != KindAPI {
		return "", fmt.Errorf("cred-broker: unknown capability kind %q", want)
	}
	hasGit, hasAI, hasAPI := false, false, false
	for _, g := range grants {
		for _, op := range g.Ops {
			switch apiMethod(op) {
			case "CHAT", "MODELS":
				hasAI = true
			case "FETCH", "PUSH":
				hasGit = true
			default:
				if apiMethodAllowed(op) {
					hasAPI = true
				}
			}
		}
	}
	inferred := KindGit
	switch {
	case hasAPI && (hasGit || hasAI):
		return "", fmt.Errorf("cred-broker: grants mix generic-plane methods with git/ai operations")
	case hasAPI:
		inferred = KindAPI
	case hasAI:
		inferred = KindAI
	}
	if want == "" {
		return inferred, nil
	}
	if want != inferred {
		return "", fmt.Errorf("cred-broker: kind %q does not match the grant operations (%s)", want, inferred)
	}
	return want, nil
}

func prefixForKind(kind string) string {
	switch kind {
	case KindAI:
		return TokenPrefixAI
	case KindAPI:
		return TokenPrefixAPI
	default:
		return TokenPrefixGit
	}
}

// validateGrant enforces the per-kind grant shape. Mixing git, AI and generic
// fields in one grant is refused: a capability that could both push and inject
// headers would make the audit and the quota attribution lie about what the
// token is.
func validateGrant(kind string, g Grant) error {
	if kind == KindAPI {
		return validateAPIGrant(g)
	}
	for _, op := range g.Ops {
		switch op {
		case OpFetch, OpPush:
			if kind != KindGit {
				return fmt.Errorf("cred-broker: git op %q on a %s capability", op, kind)
			}
		case OpChat, OpModels:
			if kind != KindAI {
				return fmt.Errorf("cred-broker: AI op %q on a %s capability", op, kind)
			}
		default:
			return fmt.Errorf("cred-broker: unknown op %q", op)
		}
	}
	if len(g.Hosts) > 0 {
		return fmt.Errorf("cred-broker: grant for %q must not carry a host whitelist outside the api kind", g.Entry)
	}
	if kind == KindAI {
		if len(g.Models) == 0 {
			return fmt.Errorf("cred-broker: AI grant for %q needs a model whitelist", g.Entry)
		}
		if g.QuotaRequests <= 0 && g.QuotaTokens <= 0 {
			return fmt.Errorf("cred-broker: AI grant for %q needs a request or token quota", g.Entry)
		}
		if len(g.RefAllow) > 0 || len(g.RefDeny) > 0 || g.Force || g.Delete ||
			strings.TrimSpace(g.MergeRef) != "" || g.AllowIntegration {
			return fmt.Errorf("cred-broker: AI grant for %q must not carry git ref scope", g.Entry)
		}
		return nil
	}
	if len(g.Models) > 0 || g.QuotaRequests > 0 || g.QuotaTokens > 0 {
		return fmt.Errorf("cred-broker: git grant for %q must not carry AI scope", g.Entry)
	}
	push := containsOp(g.Ops, OpPush)
	if g.AllowIntegration && !push {
		return fmt.Errorf("cred-broker: allow_integration needs push")
	}
	target, hasMerge, err := mergeGrantTarget(g)
	if err != nil {
		return fmt.Errorf("cred-broker: grant for %q: %w", g.Entry, err)
	}
	if g.AllowIntegration && !hasMerge {
		return fmt.Errorf("cred-broker: allow_integration needs an exact integration ref")
	}
	if hasMerge && (!push || g.Force || g.Delete) {
		return fmt.Errorf("cred-broker: merge grant for %q needs push and cannot grant force or delete", g.Entry)
	}
	if push && len(g.RefAllow) == 0 && !hasMerge {
		return fmt.Errorf("cred-broker: push grant for %q needs ref_allow or merge_ref", g.Entry)
	}
	if g.Delete && !push {
		return fmt.Errorf("cred-broker: delete grant for %q needs push", g.Entry)
	}
	for _, pat := range g.RefAllow {
		if err := laneBranchPattern(pat, target); err != nil {
			return fmt.Errorf("cred-broker: grant for %q: %w", g.Entry, err)
		}
	}
	return nil
}

// validateAPIGrant enforces that a generic grant is exactly one thing: a set
// of HTTP methods plus a host/path whitelist. Quotas, models and git refs must
// be empty, and every host spec must parse.
func validateAPIGrant(g Grant) error {
	if len(g.Ops) == 0 {
		return fmt.Errorf("cred-broker: api grant for %q needs at least one method", g.Entry)
	}
	for _, op := range g.Ops {
		if !apiMethodAllowed(op) {
			return fmt.Errorf("cred-broker: api grant for %q has unsupported method %q", g.Entry, op)
		}
	}
	if len(g.Hosts) == 0 {
		return fmt.Errorf("cred-broker: api grant for %q needs a host whitelist", g.Entry)
	}
	for _, h := range g.Hosts {
		if _, _, err := ParseHostSpec(h); err != nil {
			return fmt.Errorf("cred-broker: api grant for %q: %w", g.Entry, err)
		}
	}
	if len(g.Models) > 0 || g.QuotaRequests > 0 || g.QuotaTokens > 0 {
		return fmt.Errorf("cred-broker: api grant for %q must not carry AI scope", g.Entry)
	}
	if len(g.RefAllow) > 0 || len(g.RefDeny) > 0 || g.Force || g.Delete ||
		strings.TrimSpace(g.MergeRef) != "" || g.AllowIntegration {
		return fmt.Errorf("cred-broker: api grant for %q must not carry git ref scope", g.Entry)
	}
	return nil
}

// Lookup resolves a plaintext token to its record.
func (s *Store) Lookup(token string) (*Capability, error) {
	if strings.TrimSpace(token) == "" {
		return nil, ErrNotFound
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return nil, ErrNotFound
	}
	return c.Clone(), nil
}

// AuthorizeOp resolves the token and applies the gate without the ref
// dimension (used for the receive-pack advertisement).
func (s *Store) AuthorizeOp(token, entry, repo, op string) (*Capability, *Denial) {
	c, err := s.Lookup(token)
	if err != nil {
		if strings.TrimSpace(token) == "" {
			return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: op, Hint: "no bearer token"}
		}
		return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: op, Hint: "unknown token"}
	}
	if d := c.AuthorizeOp(s.clock(), entry, repo, op); d != nil {
		return c, d
	}
	return c, nil
}

// Authorize resolves the token and applies the policy gate.
func (s *Store) Authorize(token, entry, repo, op, ref string) (*Capability, *Denial) {
	c, err := s.Lookup(token)
	if err != nil {
		if strings.TrimSpace(token) == "" {
			return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: op, Hint: "no bearer token"}
		}
		return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: op, Hint: "unknown token"}
	}
	if d := c.Authorize(s.clock(), entry, repo, op, ref); d != nil {
		return c, d
	}
	return c, nil
}

// AuthorizePush resolves the token and applies the push gate, including the
// deletion dimension for merge-lane source cleanup.
func (s *Store) AuthorizePush(token, entry, repo, ref string, deleteRef bool) (*Capability, *Denial) {
	c, err := s.Lookup(token)
	if err != nil {
		if strings.TrimSpace(token) == "" {
			return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: OpPush, Hint: "no bearer token"}
		}
		return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: OpPush, Hint: "unknown token"}
	}
	if d := c.AuthorizePush(s.clock(), entry, repo, ref, deleteRef); d != nil {
		return c, d
	}
	return c, nil
}

// AuthorizeAIKey resolves a virtual key and applies the AI gate without
// touching quota. Used by the model-listing endpoint, which is a read-only
// discovery call and must not burn a chat request.
func (s *Store) AuthorizeAIKey(token, entry, model, laneHeader string) (*Capability, *Denial) {
	if strings.TrimSpace(token) == "" {
		return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: OpChat, Hint: "no virtual key presented"}
	}
	c, err := s.Lookup(token)
	if err != nil {
		return nil, &Denial{Code: CodeTokenInvalid, Entry: entry, Op: OpChat,
			Hint: "virtual key is unknown, forged or tampered"}
	}
	if d := c.AuthorizeAI(s.clock(), entry, model, laneHeader); d != nil {
		return c, d
	}
	return c, nil
}

// AuthorizeAPI resolves a generic capability and applies the header-injection
// gate. host is the entry's upstream host (never lane-controlled) and p is the
// cleaned request path.
func (s *Store) AuthorizeAPI(token, entry, host, p, method, laneHeader string) (*Capability, *Denial) {
	if strings.TrimSpace(token) == "" {
		return nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: apiMethod(method),
			Hint: "no capability presented"}
	}
	c, err := s.Lookup(token)
	if err != nil {
		return nil, &Denial{Code: CodeTokenInvalid, Entry: entry, Op: apiMethod(method),
			Hint: "capability is unknown, forged or tampered"}
	}
	if d := c.AuthorizeAPI(s.clock(), entry, host, p, method, laneHeader); d != nil {
		return c, d
	}
	return c, nil
}

// Revoke marks one token revoked. Revoking twice is not an error.
func (s *Store) Revoke(token, reason string) (*Capability, error) {
	if strings.TrimSpace(token) == "" {
		return nil, ErrNotFound
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return nil, ErrNotFound
	}
	s.revokeLocked(c, reason)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	s.notifyCapabilityLocked(c)
	return c.Clone(), nil
}

// RevokeByTrace / RevokeByLease are the batch revocations: turn end and
// executor-death respectively. Both are idempotent and return how many records
// changed state.
func (s *Store) RevokeByTrace(trace, reason string) (int, error) {
	return s.revokeMatching(reason, func(c *Capability) bool { return c.Trace == trace })
}

func (s *Store) RevokeByLease(lease, reason string) (int, error) {
	return s.revokeMatching(reason, func(c *Capability) bool { return c.Lease == lease })
}

func (s *Store) revokeMatching(reason string, match func(*Capability) bool) (int, error) {
	if len(reason) == 0 {
		return 0, fmt.Errorf("cred-broker: revoke needs a reason")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	var changed []*Capability
	for _, c := range s.caps {
		if c.Status == StatusRevoked || !match(c) {
			continue
		}
		s.revokeLocked(c, reason)
		changed = append(changed, c)
		n++
	}
	if n == 0 {
		return 0, nil
	}
	if err := s.saveLocked(); err != nil {
		return 0, err
	}
	for _, c := range changed {
		s.notifyCapabilityLocked(c)
	}
	return n, nil
}

func (s *Store) revokeLocked(c *Capability, reason string) {
	c.Status = StatusRevoked
	c.RevokedAt = s.clock().UTC()
	c.RevokeReason = reason
}

// AIReservation is the accounting handle for one admitted AI request. It exists
// only in memory for the life of that request; it carries no key material.
type AIReservation struct {
	ID     string `json:"id"` // capability id (sha256 prefix), never the key
	Entry  string `json:"entry"`
	Model  string `json:"model"`
	Tokens int64  `json:"tokens"` // reserved token budget
}

// AIUsageEntry is the per-entry quota view exposed on the admin plane.
type AIUsageEntry struct {
	Entry         string   `json:"entry"`
	Models        []string `json:"models"`
	QuotaRequests int      `json:"quota_requests,omitempty"`
	QuotaTokens   int64    `json:"quota_tokens,omitempty"`
}

// AIUsage is the per-key quota and lifecycle view. It contains no secret and
// no fingerprint of a secret: only the token id (sha256 prefix), the lane
// labels and the counters.
type AIUsage struct {
	ID             string         `json:"id"`
	Lane           string         `json:"lane,omitempty"`
	Trace          string         `json:"trace,omitempty"`
	Session        string         `json:"session,omitempty"`
	Entries        []AIUsageEntry `json:"entries"`
	RequestsUsed   int            `json:"requests_used"`
	TokensUsed     int64          `json:"tokens_used"`
	TokensReserved int64          `json:"tokens_reserved"`
	ExpiresAt      time.Time      `json:"expires_at"`
	Status         string         `json:"status"`
}

// ReserveAI atomically authorizes one AI request and reserves its token
// budget. The check and the counter mutation happen under the same mutex, so
// concurrent requests cannot both see "one request left": the quota is exact
// for the request dimension, and bounded by one request for the token
// dimension (the reservation is clamped to the remaining budget).
//
// estimate is the worst-case token cost of the call (max_tokens, or a default
// when the client does not send one); it is settled to the upstream-reported
// usage by SettleAI.
func (s *Store) ReserveAI(token, entry, model, laneHeader string, estimate int64) (*Capability, *AIReservation, *Denial, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil, &Denial{Code: CodeTokenMissing, Entry: entry, Op: OpChat,
			Hint: "no virtual key presented"}, nil
	}
	if estimate < 0 {
		estimate = 0
	}
	sum := tokenSHA256(token)
	now := s.clock()

	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return nil, nil, &Denial{Code: CodeTokenInvalid, Entry: entry, Op: OpChat,
			Hint: "virtual key is unknown, forged or tampered"}, nil
	}
	if d := c.AuthorizeAI(now, entry, model, laneHeader); d != nil {
		return c.Clone(), nil, d, nil
	}
	g := c.grant(entry)
	if d := c.quotaDenial(g); d != nil {
		return c.Clone(), nil, d, nil
	}
	reserve := estimate
	if left := c.remainingTokens(g); left >= 0 && reserve > left {
		reserve = left
	}
	c.RequestsUsed++
	c.TokensReserved += reserve
	res := &AIReservation{ID: c.ID, Entry: entry, Model: model, Tokens: reserve}
	if err := s.saveLocked(); err != nil {
		c.RequestsUsed--
		c.TokensReserved -= reserve
		return c.Clone(), nil, nil, err
	}
	return c.Clone(), res, nil, nil
}

// SettleAI replaces the token reservation with the usage the upstream
// reported. The request counter stays incremented: the upstream call happened.
// Settling is idempotent only in the sense that a nil reservation is a no-op;
// a caller must settle once per reservation.
func (s *Store) SettleAI(token string, res *AIReservation, actualTokens int64) error {
	if res == nil {
		return nil
	}
	if actualTokens < 0 {
		actualTokens = 0
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return ErrNotFound
	}
	c.TokensReserved -= res.Tokens
	if c.TokensReserved < 0 {
		c.TokensReserved = 0
	}
	c.TokensUsed += actualTokens
	return s.saveLocked()
}

// ReleaseAI undoes a reservation that never reached the upstream (audit
// unavailable, unreadable request). It also gives the request slot back, so a
// request that was refused before forwarding does not consume quota.
func (s *Store) ReleaseAI(token string, res *AIReservation) error {
	if res == nil {
		return nil
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return ErrNotFound
	}
	c.TokensReserved -= res.Tokens
	if c.TokensReserved < 0 {
		c.TokensReserved = 0
	}
	if c.RequestsUsed > 0 {
		c.RequestsUsed--
	}
	return s.saveLocked()
}

// AIUsage returns every AI virtual key with its counters, newest first.
func (s *Store) AIUsage() []AIUsage {
	caps := s.List()
	out := make([]AIUsage, 0, len(caps))
	for _, c := range caps {
		if c.KindOrDefault() != KindAI {
			continue
		}
		u := AIUsage{
			ID: c.ID, Lane: c.Lane, Trace: c.Trace, Session: c.Session,
			RequestsUsed: c.RequestsUsed, TokensUsed: c.TokensUsed,
			TokensReserved: c.TokensReserved, ExpiresAt: c.ExpiresAt, Status: c.Status,
		}
		for _, g := range c.Grants {
			u.Entries = append(u.Entries, AIUsageEntry{
				Entry: g.Entry, Models: append([]string(nil), g.Models...),
				QuotaRequests: g.QuotaRequests, QuotaTokens: g.QuotaTokens,
			})
		}
		out = append(out, u)
	}
	return out
}

// Renew slides the expiry from now (never from the old expiry, per the Vault
// lease semantics recorded in the OSS report §2.3) and never past the hard cap.
// It cannot change scope; that requires a revoke + reissue.
func (s *Store) Renew(token string, ttl time.Duration) (*Capability, error) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if ttl > MaxTokenTTL {
		return nil, fmt.Errorf("cred-broker: renew ttl %s exceeds %s", ttl, MaxTokenTTL)
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return nil, ErrNotFound
	}
	now := s.clock().UTC()
	if d := c.active(now); d != nil {
		return nil, d
	}
	next := now.Add(ttl)
	if next.After(c.MaxExpiresAt) {
		return nil, &Denial{Code: CodeTokenExpired, Scope: tokenIDOf(c), Hint: "renew would pass the hard cap"}
	}
	c.ExpiresAt = next
	c.RenewCount++
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	s.notifyCapabilityLocked(c)
	return c.Clone(), nil
}

// List returns all records, newest first, for the admin plane.
func (s *Store) List() []*Capability {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Capability, 0, len(s.caps))
	for _, c := range s.caps {
		out = append(out, c.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IssuedAt.After(out[j].IssuedAt) })
	return out
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	f := storeFile{Version: 1, Capabilities: make([]*Capability, 0, len(s.caps))}
	for _, c := range s.caps {
		f.Capabilities = append(f.Capabilities, c)
	}
	sort.Slice(f.Capabilities, func(i, j int) bool {
		return f.Capabilities[i].IssuedAt.Before(f.Capabilities[j].IssuedAt)
	})
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("cred-broker: marshal capability store: %w", err)
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".capabilities-*.tmp")
	if err != nil {
		return fmt.Errorf("cred-broker: temp capability store: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-broker: chmod capability temp: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-broker: write capability store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-broker: sync capability store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cred-broker: close capability store: %w", err)
	}
	if err := os.Rename(name, s.path); err != nil {
		return fmt.Errorf("cred-broker: rename capability store: %w", err)
	}
	return nil
}

// Clone returns a value copy so callers cannot mutate the store's record.
func (c *Capability) Clone() *Capability {
	cp := *c
	cp.Grants = cloneGrants(c.Grants)
	return &cp
}

func cloneGrants(in []Grant) []Grant {
	out := make([]Grant, len(in))
	for i, g := range in {
		out[i] = g
		out[i].Ops = append([]string(nil), g.Ops...)
		out[i].RefAllow = append([]string(nil), g.RefAllow...)
		out[i].RefDeny = append([]string(nil), g.RefDeny...)
		out[i].Hosts = append([]string(nil), g.Hosts...)
	}
	return out
}

func tokenIDOf(c *Capability) string { return c.ID }
