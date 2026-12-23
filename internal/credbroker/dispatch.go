package credbroker

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Stage4: dispatch-time capability issuance.
//
// The control plane is the only caller: right before it uploads the lane's
// environment it turns the task's credential declaration into one capability.
// The declaration is a set of pre-authorizations (entry, ops, ref scope), so
// issuing is a pure translation plus the store's existing validation. Nothing
// in this file reads a credential value; the lane only ever receives the
// capability token and the broker URL.

// Environment variables injected into the lane. They mirror the design doc
// §4.2. BRIDGE_CRED_TOKEN is a capability (audience "lane"), never an upstream
// credential.
const (
	EnvCredURL        = "BRIDGE_CRED_URL"
	EnvCredToken      = "BRIDGE_CRED_TOKEN"
	EnvCredExpires    = "BRIDGE_CRED_EXPIRES"
	EnvCredMaxExpires = "BRIDGE_CRED_MAX_EXPIRES"
	EnvCredID         = "BRIDGE_CRED_ID"
	EnvCredLane       = "BRIDGE_CRED_LANE"
	EnvCredLease      = LeaseEnvLease // same wire key as the bootstrap builder
)

// DispatchSpec is the binding acp-remote has when it is about to start a lane:
// dispatch identity (trace), lane/lease/backend, repository and the declared
// grant set. TTL/MaxTTL are optional and fall back to the design defaults.
type DispatchSpec struct {
	Trace   string
	Session string
	Lane    string
	Backend string
	Lease   string
	Repo    string
	Kind    string
	TTL     time.Duration
	MaxTTL  time.Duration
	Grants  []Grant
}

// Validate applies the dispatch-only restrictions before anything is minted.
// The store already enforces the per-kind grant shape and the absolute TTL
// ceilings; this layer additionally refuses declarations that ask for force or
// deletion, because those are never part of a lane's pre-authorization and the
// dispatch path must not become a way to widen the stage3 policy.
func (s DispatchSpec) Validate() error { return s.validate(false) }

// ValidateLeaseGrants validates a declaration used with lease-mode derivation.
//
// A lease-derived capability is server-side narrowed to the parent lease, so a
// declaration may describe the same integration scope as the lease it derives
// from. The legacy allow_integration flag is only meaningful here: the broker
// still requires the parent lease to carry that permission, and derivation can
// only narrow it. The explicit merge_ref form is accepted in both issue and
// lease mode because it is self-contained (exact repo + exact allowed target)
// and remains off unless the dispatcher spells it out; force/delete stay
// forbidden everywhere.
func (s DispatchSpec) ValidateLeaseGrants() error { return s.validate(true) }

func (s DispatchSpec) validate(leaseDerivation bool) error {
	if len(s.Grants) == 0 {
		return fmt.Errorf("cred-dispatch: no grants declared")
	}
	kind, err := issueKind(s.Kind, s.Grants)
	if err != nil {
		return err
	}
	for i, g := range s.Grants {
		if strings.TrimSpace(g.Entry) == "" {
			return fmt.Errorf("cred-dispatch: grant[%d] has no entry", i)
		}
		if len(g.Ops) == 0 {
			return fmt.Errorf("cred-dispatch: grant[%d] has no operations", i)
		}
		if g.Force {
			return fmt.Errorf("cred-dispatch: grant[%d] requests force; dispatch grants are never force", i)
		}
		if g.Delete {
			return fmt.Errorf("cred-dispatch: grant[%d] requests delete; dispatch grants are never delete", i)
		}
		if g.AllowIntegration && !leaseDerivation {
			return fmt.Errorf("cred-dispatch: grant[%d] requests allow_integration; only lease bootstrap or lease derivation may grant integration refs", i)
		}
		if err := validateGrant(kind, g); err != nil {
			return fmt.Errorf("cred-dispatch: grant[%d]: %w", i, err)
		}
	}
	repo := strings.TrimSpace(s.Repo)
	if repo != "" {
		if err := ValidateExactRepoBinding(repo); err != nil {
			return fmt.Errorf("cred-dispatch: %w", err)
		}
	}
	if kind == KindGit && !leaseDerivation && repo == "" {
		// Lease derivation inherits the repo binding from the parent lease; a
		// declaration is not allowed to widen or replace it.
		return fmt.Errorf("cred-dispatch: git capability needs a repo binding")
	}
	ttl := s.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if ttl < MinTokenTTL || ttl > MaxTokenTTL {
		return fmt.Errorf("cred-dispatch: ttl %s outside [%s,%s]", ttl, MinTokenTTL, MaxTokenTTL)
	}
	maxTTL := s.MaxTTL
	if maxTTL <= 0 {
		maxTTL = DefaultMaxTTL
	}
	if maxTTL < ttl {
		return fmt.Errorf("cred-dispatch: max_ttl %s is below ttl %s", maxTTL, ttl)
	}
	// The sliding-renewal hard cap is deliberately below 24h. The store's
	// MaxTokenLife (8h) is the authority; this check keeps the requirement
	// visible at the dispatch layer too.
	if maxTTL > MaxTokenLife || maxTTL >= 24*time.Hour {
		return fmt.Errorf("cred-dispatch: max_ttl %s must be below 24h (store cap %s)", maxTTL, MaxTokenLife)
	}
	return nil
}

// Normalize validates the spec and turns it into the store/admin-plane request.
// The bindings (trace, lane, backend, lease, repo) are immutable on the issued
// capability.
func (s DispatchSpec) Normalize() (IssueInput, error) {
	if err := s.Validate(); err != nil {
		return IssueInput{}, err
	}
	if strings.TrimSpace(s.Trace) == "" {
		return IssueInput{}, fmt.Errorf("cred-dispatch: trace binding is required")
	}
	if strings.TrimSpace(s.Lane) == "" {
		return IssueInput{}, fmt.Errorf("cred-dispatch: lane binding is required")
	}
	if strings.TrimSpace(s.Repo) == "" && len(s.Grants) > 0 {
		kind, _ := issueKind(s.Kind, s.Grants)
		if kind == KindGit {
			return IssueInput{}, fmt.Errorf("cred-dispatch: repo binding is required for git")
		}
	}
	ttl, maxTTL := s.TTL, s.MaxTTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if maxTTL <= 0 {
		maxTTL = DefaultMaxTTL
	}
	return IssueInput{
		Trace: s.Trace, Session: s.Session, Lane: strings.TrimSpace(s.Lane),
		Backend: strings.TrimSpace(s.Backend), Lease: strings.TrimSpace(s.Lease), Repo: strings.TrimSpace(s.Repo),
		TTL: ttl, MaxTTL: maxTTL, Kind: s.Kind, Grants: s.Grants,
	}, nil
}

// binding resolves the task's expected capability kind. Git is the default
// even for the empty-grant lease declaration; other inherited kinds must be
// declared explicitly.
func (s DispatchSpec) binding() (capabilityBinding, error) {
	kind := strings.ToLower(strings.TrimSpace(s.Kind))
	if len(s.Grants) > 0 || kind == "" {
		var err error
		kind, err = issueKind(kind, s.Grants)
		if err != nil {
			return capabilityBinding{}, err
		}
	}
	if kind == KindGit {
		if err := ValidateExactRepoBinding(s.Repo); err != nil {
			return capabilityBinding{}, &Denial{Code: CodeRepoNotAllowed, Hint: err.Error()}
		}
	}
	return capabilityBinding{Repo: s.Repo, Lane: s.Lane, Lease: s.Lease, Backend: s.Backend, Kind: kind}, nil
}

// DispatchEnv returns the lane-facing environment. It deliberately contains
// only the capability and its metadata; upstream credentials stay in the
// broker process. lease is optional so older call sites keep their exact six
// keys; lease mode adds the seventh BRIDGE_CRED_LEASE value.
func DispatchEnv(token, brokerURL, lane, id string, expires, maxExpires time.Time, lease ...string) []string {
	if expires.IsZero() {
		return nil
	}
	out := []string{
		EnvCredToken + "=" + token,
		EnvCredExpires + "=" + expires.UTC().Format(time.RFC3339),
	}
	if brokerURL != "" {
		out = append(out, EnvCredURL+"="+brokerURL)
	}
	if lane != "" {
		out = append(out, EnvCredLane+"="+lane)
	}
	if id != "" {
		out = append(out, EnvCredID+"="+id)
	}
	if !maxExpires.IsZero() {
		out = append(out, EnvCredMaxExpires+"="+maxExpires.UTC().Format(time.RFC3339))
	}
	if len(lease) > 0 && strings.TrimSpace(lease[0]) != "" {
		out = append(out, EnvCredLease+"="+strings.TrimSpace(lease[0]))
	}
	return out
}

// Renewed is the small response of a sliding renewal. The store refuses a
// renewal that would pass MaxExpiresAt, so the cap cannot be extended by
// repeatedly renewing.
type Renewed struct {
	ID         string
	ExpiresAt  time.Time
	RenewCount int
}

// DispatchHandle is one issued capability. Settle and Cancel both revoke it;
// they differ only in the reason recorded in the audit log. Revocation is
// idempotent so the normal settle path plus a deferred safety net cannot turn
// a successful session into an error.
//
// A handle built from a lease capability may be Shared: the token is the
// lease's own (same lane), so settling it must not revoke the lease. Derived
// handles are real child tokens and are revoked normally.
type DispatchHandle struct {
	Token        string
	ID           string
	Trace        string
	Lane         string
	Backend      string
	Lease        string
	Repo         string
	Kind         string
	Grants       []Grant
	ExpiresAt    time.Time
	MaxExpiresAt time.Time
	// Shared reports that this handle is the lease capability itself, not a
	// child: revocation is a no-op because the lease outlives the dispatch.
	Shared bool
	// DerivedFrom is the parent lease capability id (empty when Shared).
	DerivedFrom string

	revoke func(reason string) error
	renew  func(ttl time.Duration) (Renewed, error)

	mu     sync.Mutex
	closed bool
	err    error
	// renewMu serializes concurrent Renew calls on one handle (e.g. a
	// heartbeat racing a one-shot caller) so they cannot both spend a
	// broker renewal or race each other's result.
	renewMu sync.Mutex
}

// CheckBinding verifies a candidate before a fresh handoff, not a transport
// resume. The task's declaration is resolved independently of the token.
func (h *DispatchHandle) CheckBinding(spec DispatchSpec) error {
	if h == nil || strings.TrimSpace(h.Token) == "" || h.ID == "" {
		return fmt.Errorf("cred-dispatch: no dispatch capability")
	}
	want, err := spec.binding()
	if err != nil {
		return err
	}
	got := capabilityBinding{Repo: h.Repo, Lane: h.Lane, Lease: h.Lease, Backend: h.Backend, Kind: h.Kind}
	if err := got.check(want, false); err != nil {
		return err
	}
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed {
		return &Denial{Code: CodeTokenRevoked, Hint: "dispatch capability has been settled"}
	}
	return checkDispatchExpiry(h.ExpiresAt, h.MaxExpiresAt)
}

func checkDispatchExpiry(expiresAt, maxExpiresAt time.Time) error {
	if maxExpiresAt.IsZero() {
		// UNKNOWN is not zero: no hard deadline is a distinct denial from an
		// elapsed one, so an operator sees the missing MAX rather than a
		// silently invented year-1 expiry.
		return &Denial{Code: CodeTokenExpired, Hint: "dispatch capability hard deadline is UNKNOWN"}
	}
	if !time.Now().Before(expiresAt) {
		return &Denial{Code: CodeTokenExpired, Hint: "dispatch capability has expired"}
	}
	if expiresAt.After(maxExpiresAt) {
		return &Denial{Code: CodeTokenExpired, Hint: "dispatch capability expires after its hard deadline"}
	}
	return nil
}

// Renew slides the expiry forward. It is capped server-side by the immutable
// MaxExpiresAt, which in turn is below 24h.
func (h *DispatchHandle) Renew(ttl time.Duration) (Renewed, error) {
	if h == nil || h.renew == nil {
		return Renewed{}, fmt.Errorf("cred-dispatch: handle has no renew path")
	}
	h.renewMu.Lock()
	defer h.renewMu.Unlock()
	return h.renew(ttl)
}

// Settle revokes the capability when a lane finishes normally.
func (h *DispatchHandle) Settle(reason string) error { return h.close("settle", reason) }

// Cancel revokes the capability when a lane is cancelled or its process exits.
func (h *DispatchHandle) Cancel(reason string) error { return h.close("cancel", reason) }

// Revoke is the common path behind Settle/Cancel.
func (h *DispatchHandle) Revoke(reason string) error { return h.close("revoke", reason) }

func (h *DispatchHandle) close(kind, reason string) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.closed {
		err := h.err
		h.mu.Unlock()
		return err
	}
	h.closed = true
	h.mu.Unlock()
	if h.revoke == nil {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "dispatch-" + kind
	} else {
		reason = "dispatch-" + kind + ":" + reason
	}
	err := h.revoke(reason)
	h.mu.Lock()
	h.err = err
	h.mu.Unlock()
	return err
}
