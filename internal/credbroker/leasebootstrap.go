package credbroker

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Stage6: lease-scoped capability issuance at lease bootstrap.
//
// Stage4 mints one capability per dispatch, right before the control plane
// uploads a lane's environment. A lease (one executor slot on a Kaggle/Colab
// style host) usually carries several dispatches and outlives each of them, so
// the lane host needs a capability whose lifetime is the lease's lifetime:
//
//	lease bootstrap → issue once (bound to lease + lane + entries + branch set)
//	lease alive     → sliding renewal, rate-limited, capped by a hard deadline
//	lease ends      → revoke by lease (one call, every token of that lease)
//
// Nothing in this file reads a credential value. The lane host only ever
// receives BRIDGE_CRED_* (a capability token plus the broker URL); the upstream
// credential stays inside the broker and is injected on redemption.
//
// Default off. The admin routes mount only when EnableLeaseBootstrap was called
// (config.lease_bootstrap), and the lane-side tool refuses to run without
// BRIDGE_CRED_LEASE_BOOTSTRAP=on.

// Environment variables injected into the lane at lease bootstrap. The values
// are the same wire names Stage4 uses (so an adapter or helper reads one key
// set regardless of which issuer minted the token), but the Go identifiers are
// distinct so both stages can coexist in one package after they are merged.
const (
	LeaseEnvURL        = "BRIDGE_CRED_URL"
	LeaseEnvToken      = "BRIDGE_CRED_TOKEN"
	LeaseEnvExpires    = "BRIDGE_CRED_EXPIRES"
	LeaseEnvMaxExpires = "BRIDGE_CRED_MAX_EXPIRES"
	LeaseEnvID         = "BRIDGE_CRED_ID"
	LeaseEnvLane       = "BRIDGE_CRED_LANE"
	LeaseEnvLease      = "BRIDGE_CRED_LEASE"
)

// Lease-bootstrap limits. They are deliberately tighter than the store's
// absolute ceilings: a lease token is minted unattended, so the shapes it may
// ask for are a closed set.
const (
	// DefaultLeaseRenewInterval is how often a healthy lease renews. It is
	// well below the default TTL so one lost renewal does not expire a lease.
	DefaultLeaseRenewInterval = 5 * time.Minute
	// MinLeaseRenewInterval is the floor: a caller may not turn renewal into a
	// free issue loop (each renewal is an audit row and a store write).
	MinLeaseRenewInterval = 30 * time.Second
	// MaxLeaseRenews is the absolute renewal-count ceiling for any lease token,
	// independent of the clock. The hard deadline (MaxExpiresAt) is the other
	// ceiling; both must hold.
	MaxLeaseRenews = 48
	// MaxLeaseGrants bounds the pre-authorization set a lease may declare.
	MaxLeaseGrants = 16
)

// LeaseSpec is the lease host's declaration. It is the lease analogue of
// Stage4's DispatchSpec: identity (lease/lane/backend), repository, the closed
// pre-authorization set and the lifecycle knobs. Zero TTL knobs fall back to
// the design defaults; nothing is inferred from the environment.
type LeaseSpec struct {
	Trace   string
	Session string
	Lane    string
	Backend string
	Lease   string
	Repo    string
	Kind    string
	TTL     time.Duration
	MaxTTL  time.Duration
	// RenewInterval is the minimum spacing between renewals.
	RenewInterval time.Duration
	// MaxRenews is the renewal count ceiling; zero derives it from TTL/MaxTTL.
	MaxRenews int
	Grants    []Grant
}

// LeaseRenewCap derives the renewal-count ceiling from the TTL pair: enough
// renewals to cover the hard window, never above MaxLeaseRenews.
func LeaseRenewCap(ttl, maxTTL time.Duration) int {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if maxTTL <= 0 {
		maxTTL = DefaultMaxTTL
	}
	n := int(maxTTL/ttl) + 1
	if n < 1 {
		n = 1
	}
	if n > MaxLeaseRenews {
		n = MaxLeaseRenews
	}
	return n
}

// withDefaults fills the optional knobs. It is a pure value transform so
// validation and normalization see exactly the same numbers.
func (s LeaseSpec) withDefaults() LeaseSpec {
	if s.TTL <= 0 {
		s.TTL = DefaultTTL
	}
	if s.MaxTTL <= 0 {
		s.MaxTTL = DefaultMaxTTL
	}
	if s.RenewInterval <= 0 {
		s.RenewInterval = DefaultLeaseRenewInterval
	}
	if s.MaxRenews <= 0 {
		s.MaxRenews = LeaseRenewCap(s.TTL, s.MaxTTL)
	}
	return s
}

// Validate applies the lease-only restrictions. entries may be nil (unit
// tests); when present, every grant entry must exist and its kind must match
// the capability kind, so a lease cannot be issued for an entry the broker
// would never serve.
//
// Everything Stage4 refuses is refused here too (force, delete), plus the
// lease-specific shape: identity binding is mandatory and the renewal knobs
// are bounded. The shared Git grant validator enforces the ref policy.
func (s LeaseSpec) Validate(entries map[string]Entry) error {
	s = s.withDefaults()
	if strings.TrimSpace(s.Lease) == "" {
		return fmt.Errorf("cred-lease: lease binding is required")
	}
	if strings.TrimSpace(s.Lane) == "" {
		return fmt.Errorf("cred-lease: lane binding is required")
	}
	if strings.TrimSpace(s.Backend) == "" {
		return fmt.Errorf("cred-lease: backend binding is required")
	}
	if strings.TrimSpace(s.Trace) == "" {
		return fmt.Errorf("cred-lease: trace binding is required")
	}
	if strings.ContainsAny(s.Lease, " \t\r\n/") {
		return fmt.Errorf("cred-lease: lease id %q contains a forbidden character", s.Lease)
	}
	if strings.ContainsAny(s.Lane, " \t\r\n/") {
		return fmt.Errorf("cred-lease: lane id %q contains a forbidden character", s.Lane)
	}
	repo := strings.TrimSpace(s.Repo)
	if repo != "" {
		if err := ValidateExactRepoBinding(repo); err != nil {
			return fmt.Errorf("cred-lease: %w", err)
		}
	}
	if len(s.Grants) == 0 {
		return fmt.Errorf("cred-lease: no grants declared")
	}
	if len(s.Grants) > MaxLeaseGrants {
		return fmt.Errorf("cred-lease: %d grants declared, limit is %d", len(s.Grants), MaxLeaseGrants)
	}
	kind, err := issueKind(s.Kind, s.Grants)
	if err != nil {
		return err
	}
	if kind == KindGit && repo == "" {
		return fmt.Errorf("cred-lease: git capability needs a repo binding")
	}

	seen := map[string]bool{}
	for i, g := range s.Grants {
		entry := strings.TrimSpace(g.Entry)
		if entry == "" {
			return fmt.Errorf("cred-lease: grant[%d] has no entry", i)
		}
		if seen[strings.ToLower(entry)] {
			return fmt.Errorf("cred-lease: duplicate entry %q", entry)
		}
		seen[strings.ToLower(entry)] = true
		if len(g.Ops) == 0 {
			return fmt.Errorf("cred-lease: grant[%d] has no operations", i)
		}
		if g.Force {
			return fmt.Errorf("cred-lease: grant[%d] requests force; lease grants are never force", i)
		}
		if g.Delete {
			return fmt.Errorf("cred-lease: grant[%d] requests delete; lease grants are never delete", i)
		}
		if err := validateGrant(kind, g); err != nil {
			return fmt.Errorf("cred-lease: grant[%d]: %w", i, err)
		}
		if entries != nil {
			e, ok := entries[entry]
			if !ok {
				return fmt.Errorf("cred-lease: grant[%d] names unknown entry %q", i, entry)
			}
			if e.KindOrDefault() != kind {
				return fmt.Errorf("cred-lease: grant[%d] entry %q is a %s entry, capability is %s",
					i, entry, e.KindOrDefault(), kind)
			}
		}
	}
	if s.TTL < MinTokenTTL || s.TTL > MaxTokenTTL {
		return fmt.Errorf("cred-lease: ttl %s outside [%s,%s]", s.TTL, MinTokenTTL, MaxTokenTTL)
	}
	if s.MaxTTL < s.TTL {
		return fmt.Errorf("cred-lease: max_ttl %s is below ttl %s", s.MaxTTL, s.TTL)
	}
	if s.MaxTTL > MaxTokenLife || s.MaxTTL >= 24*time.Hour {
		return fmt.Errorf("cred-lease: max_ttl %s must be at most %s", s.MaxTTL, MaxTokenLife)
	}
	if s.RenewInterval < MinLeaseRenewInterval {
		return fmt.Errorf("cred-lease: renew interval %s below %s", s.RenewInterval, MinLeaseRenewInterval)
	}
	if s.RenewInterval >= s.TTL {
		return fmt.Errorf("cred-lease: renew interval %s must be shorter than ttl %s", s.RenewInterval, s.TTL)
	}
	if s.MaxRenews < 1 || s.MaxRenews > MaxLeaseRenews {
		return fmt.Errorf("cred-lease: max_renews %d outside [1,%d]", s.MaxRenews, MaxLeaseRenews)
	}
	return nil
}

// laneBranchPattern proves that an exact ref or a simple trailing-star
// prefix stays under the lane policy. The two integration targets require
// an explicit binding even when a crawl/* grant covers the target by name.
func laneBranchPattern(pat, mergeTarget string) error {
	p := strings.TrimSpace(pat)
	name, ok := strings.CutPrefix(p, "refs/heads/")
	if !ok {
		return fmt.Errorf("branch pattern %q must start with refs/heads/", p)
	}
	if name == "*" {
		return fmt.Errorf("branch pattern %q is a full wildcard; name a topic prefix", p)
	}
	if prefix, star := strings.CutSuffix(name, "*"); star {
		name = prefix + "x"
	}
	if !validBranchRefName(name) {
		return fmt.Errorf("branch pattern %q must be a valid branch ref or trailing-star prefix", p)
	}
	if (protectedPush(p) || allowedMergeRef(p)) && p != mergeTarget {
		return &Denial{Code: CodeProtectedRef, Op: OpPush, Scope: p, Hint: "branch pattern names a protected branch"}
	}
	if !refPatternCovered(p, laneRefPolicy) {
		return &Denial{Code: CodeScopeExceeded, Op: OpPush, Scope: p,
			Hint: "ref_allow is outside the fix/*, feat/*, beta and crawl/* lane policy"}
	}
	return nil
}

// validBranchRefName checks the part after refs/heads/. It deliberately follows
// git's conservative branch-name rules so a pattern cannot smuggle a glob, a
// traversal, a control character or an empty path component into a grant.
func validBranchRefName(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return false
	}
	if strings.Contains(name, "//") || strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return false
	}
	if strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") {
		return false
	}
	if strings.ContainsAny(name, " \t\r\n~^:?*[\\") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, comp := range strings.Split(name, "/") {
		if comp == "" || comp == "." || comp == ".." || strings.HasPrefix(comp, ".") ||
			strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, ".lock") {
			return false
		}
	}
	return true
}

// Normalize validates and turns the declaration into the store request. The
// bindings become immutable fields of the issued capability.
func (s LeaseSpec) Normalize(entries map[string]Entry) (IssueInput, error) {
	if err := s.Validate(entries); err != nil {
		return IssueInput{}, err
	}
	s = s.withDefaults()
	return IssueInput{
		Trace: strings.TrimSpace(s.Trace), Session: strings.TrimSpace(s.Session),
		Lane: strings.TrimSpace(s.Lane), Backend: strings.TrimSpace(s.Backend),
		Lease: strings.TrimSpace(s.Lease), Repo: strings.TrimSpace(s.Repo),
		TTL: s.TTL, MaxTTL: s.MaxTTL, Kind: s.Kind,
		Grants:             cloneGrants(s.Grants),
		LeaseRenewInterval: s.RenewInterval,
		LeaseMaxRenews:     s.MaxRenews,
		leaseBootstrap:     true,
	}, nil
}

// LeaseIssuer is the broker-side lease-bootstrap surface. It is only reachable
// from the admin unix socket, and only mounted when the operator enabled it.
type LeaseIssuer struct {
	Store   *Store
	Audit   *AuditLog
	Entries map[string]Entry

	// Keys is the encrypted entry keystore (nil when keystore is off). When it
	// is set, a lease grant for a key_ref entry is checked against that entry's
	// policy before the token is minted, exactly like the direct issue routes.
	Keys *KeyStore

	entries map[string]Entry
}

// NewLeaseIssuer builds the issuer. entries is the broker's entry map; it is
// used to refuse a declaration that names an entry the broker cannot serve.
func NewLeaseIssuer(store *Store, audit *AuditLog, entries map[string]Entry) *LeaseIssuer {
	return &LeaseIssuer{Store: store, Audit: audit, Entries: entries, entries: entries}
}

// checkKeyGrants applies the keystore entry policy to a lease declaration. It
// is a no-op when the keystore is off or the entry does not use one.
func (l *LeaseIssuer) checkKeyGrants(repo string, grants []Grant) error {
	if l.Keys == nil {
		return nil
	}
	for _, g := range grants {
		e, ok := l.entries[g.Entry]
		if !ok || strings.TrimSpace(e.KeyRef) == "" {
			continue
		}
		if err := l.Keys.CheckGrant(e.KeyRef, e.KindOrDefault(), repo, g); err != nil {
			return err
		}
	}
	return nil
}

// Bootstrap mints the lease capability. The audit row is written before the
// token is returned; if the row cannot be written the token is revoked and the
// caller gets an error (same fail-closed ordering as the other issue paths).
func (l *LeaseIssuer) Bootstrap(spec LeaseSpec) (string, *Capability, error) {
	in, err := spec.Normalize(l.Entries)
	if err != nil {
		return "", nil, err
	}
	if err := l.checkKeyGrants(in.Repo, in.Grants); err != nil {
		_ = l.Audit.Write(Event{Actor: "acp-remote", Event: "deny", Code: denialCodeOf(err),
			Trace: in.Trace, Session: in.Session, Lane: in.Lane, Lease: in.Lease,
			Decision: "deny", Result: "denied", Detail: "keystore policy: " + err.Error()})
		return "", nil, err
	}
	token, cap, err := l.Store.Issue(in)
	if err != nil {
		return "", nil, err
	}
	entries := make([]string, 0, len(cap.Grants))
	for _, g := range cap.Grants {
		entries = append(entries, g.Entry)
	}
	grantType, targetRef := cap.auditGrants()
	if err := l.Audit.Write(Event{
		Actor: "lease-host", Event: "cap.bootstrap", TokenID: cap.ID,
		Trace: cap.Trace, Session: cap.Session, Lane: cap.Lane, Backend: cap.Backend,
		Lease: cap.Lease, Repo: cap.Repo, Kind: cap.KindOrDefault(),
		Entry: strings.Join(entries, ","), Decision: "allow", Result: "ok",
		GrantType: grantType, TargetRef: targetRef,
		Detail: fmt.Sprintf("kind=%s repo=%s entries=%s grant_type=%s target_ref=%s ttl=%s max_ttl=%s renew_s=%d max_renews=%d",
			cap.KindOrDefault(), cap.Repo, strings.Join(entries, ","), grantType, targetRef,
			cap.ExpiresAt.Sub(cap.IssuedAt), cap.MaxExpiresAt.Sub(cap.IssuedAt),
			cap.RenewIntervalS, cap.MaxRenews),
	}); err != nil {
		_, _ = l.Store.Revoke(token, "audit-unavailable")
		return "", nil, fmt.Errorf("cred-lease: audit unavailable: %w", err)
	}
	return token, cap, nil
}

// Renew slides the lease capability forward. The binding is checked first: a
// token can only be renewed by the (lease, lane) it was minted for. Then the
// renewal rate, the renewal count and the hard deadline are enforced.
func (l *LeaseIssuer) Renew(token, lease, lane string, ttl time.Duration) (*Capability, error) {
	return l.RenewWithEpoch(token, lease, lane, 0, ttl)
}

// RenewWithEpoch is Renew with the optional broker watcher epoch. Epoch 0
// keeps the legacy one-shot host renew path unchanged.
func (l *LeaseIssuer) RenewWithEpoch(token, lease, lane string, watchEpoch int64, ttl time.Duration) (*Capability, error) {
	cap, err := l.Store.RenewLeaseForWatcher(token, lease, lane, watchEpoch, ttl)
	if err != nil {
		code := ""
		var d *Denial
		if errors.As(err, &d) {
			code = string(d.Code)
		}
		ev := Event{Actor: "lease-host", Event: "cap.renew",
			Lease: lease, Lane: lane, Decision: "deny", Result: "denied",
			Code: code, Detail: "renew refused"}
		if c, lerr := l.Store.Lookup(token); lerr == nil && c != nil {
			ev.Kind = c.KindOrDefault()
			ev.Trace, ev.Session, ev.Backend, ev.Repo = c.Trace, c.Session, c.Backend, c.Repo
		}
		_ = l.Audit.Write(ev)
		return nil, err
	}
	grantType, targetRef := cap.auditGrants()
	if err := l.Audit.Write(Event{
		Actor: "lease-host", Event: "cap.renew", TokenID: cap.ID, Trace: cap.Trace,
		Session: cap.Session, Lane: cap.Lane, Backend: cap.Backend, Lease: cap.Lease,
		Kind: cap.KindOrDefault(), Decision: "allow", Result: "ok",
		GrantType: grantType, TargetRef: targetRef,
		Detail: fmt.Sprintf("renew_count=%d expires_at=%s max_expires_at=%s",
			cap.RenewCount, cap.ExpiresAt.Format(time.RFC3339), cap.MaxExpiresAt.Format(time.RFC3339)),
	}); err != nil {
		// A renewal the audit cannot account for must not extend the token.
		_, _ = l.Store.Revoke(token, "audit-unavailable")
		return nil, fmt.Errorf("cred-lease: audit unavailable: %w", err)
	}
	return cap, nil
}

// End revokes every capability of a lease. lane narrows the match when the
// lease host knows its own lane; an empty lane revokes all tokens of the lease
// (the lease is dead, nothing it minted may survive).
func (l *LeaseIssuer) End(lease, lane, reason string) (int, error) {
	lease = strings.TrimSpace(lease)
	if lease == "" {
		return 0, fmt.Errorf("cred-lease: lease binding is required")
	}
	if reason == "" {
		reason = "lease-end"
	}
	lane = strings.TrimSpace(lane)
	n, err := l.Store.revokeMatching(reason, func(c *Capability) bool {
		if c.Lease != lease || c.Status == StatusRevoked {
			return false
		}
		if lane != "" && !strings.EqualFold(c.Lane, lane) {
			return false
		}
		return true
	})
	if err != nil {
		return n, err
	}
	if err := l.Audit.Write(Event{
		Actor: "lease-host", Event: "cap.end", Lease: lease, Lane: lane,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("revoked=%d reason=%s", n, reason),
	}); err != nil {
		return n, fmt.Errorf("cred-lease: audit unavailable: %w", err)
	}
	return n, nil
}

// ClaimWatcher, RefreshWatcher and ReleaseWatcher are the admin-plane entry
// points for the broker-side lease+lane watcher slot (cross-process/host
// single-owner coordination). They carry no credential value; only the
// capability token validates the lease/lane binding.
func (l *LeaseIssuer) ClaimWatcher(token, lease, lane, owner string, ttl time.Duration) (int64, time.Time, error) {
	return l.Store.ClaimLeaseWatcher(token, lease, lane, owner, ttl)
}

func (l *LeaseIssuer) RefreshWatcher(token, lease, lane, owner string, epoch int64, ttl time.Duration) (int64, time.Time, error) {
	return l.Store.RefreshLeaseWatcher(token, lease, lane, owner, epoch, ttl)
}

func (l *LeaseIssuer) ReleaseWatcher(token, lease, lane, owner string, epoch int64) error {
	return l.Store.ReleaseLeaseWatcher(token, lease, lane, owner, epoch)
}

// DeriveSpec is a dispatch-side request to reuse a lease capability for one
// lane: the lane that is about to be started plus an optional, possibly
// narrower, grant set. Empty grants inherit the lease's entries and operations
// but are clamped to the ordinary lane ref policy (fix/feat only); merge
// bindings, integration refs and force/delete flags are never inherited.
type DeriveSpec struct {
	Trace   string
	Session string
	Lane    string
	Lease   string // admitted lease, not inferred from the token
	Backend string // admitted backend, not inferred from the token
	Kind    string // optional for callers inheriting grants
	TTL     time.Duration
	Grants  []Grant
	// Repo optionally narrows the lease's repository binding. Empty inherits
	// the parent binding unchanged. A non-empty value must be covered by the
	// parent binding and, when it narrows, names an exact owner/repo (a merge
	// grant can only ride on an exact repository binding). A declaration that
	// names another repository must never silently receive the parent's repo.
	Repo string
}

// Derive turns one lease capability into the capability for one lane of that
// lease. It is the Stage7 wiring point between the Stage6 issuer and the Stage4
// dispatch/bootstrap path: instead of minting a fresh token per dispatch, the
// dispatch path asks for a lane capability that shares the lease's scope. It
// never mints a token for a lease it cannot prove is alive:
//
//   - the parent must be an active, renewable lease-bootstrap token bound
//     to the admitted lease and backend;
//   - only an unchanged binding and inherited grants that stay within the
//     ordinary lane policy on the parent's lane can share the parent token;
//   - otherwise the request gets a child bound to the same lease/backend, with
//     grants that may only narrow the parent's (empty grants are clamped to
//     the ordinary fix/feat lane policy), an expiry clamped to the
//     parent's hard deadline, and DerivedFrom set. A derived token cannot be
//     derived again, so the fan-out is one hop.
//
// Because the child carries the same Lease, LeaseIssuer.End revokes it together
// with the parent: ending the lease still ends every lane capability.
func (l *LeaseIssuer) Derive(parentToken string, spec DeriveSpec) (string, *Capability, bool, error) {
	if err := checkAdmittedBinding(spec.Lease, spec.Backend, spec.Lane); err != nil {
		return "", nil, false, err
	}
	parentHash := tokenSHA256(parentToken)
	parent, err := l.Store.activeParent(parentHash)
	if err != nil {
		return "", nil, false, err
	}
	if parent.DerivedFrom != "" || parent.RenewIntervalS <= 0 || parent.MaxRenews <= 0 {
		return "", nil, false, &Denial{Code: CodeLeaseMismatch,
			Hint: "capability was not minted by the lease plane, or is already derived"}
	}
	if parent.Lease != strings.TrimSpace(spec.Lease) || parent.Backend != strings.TrimSpace(spec.Backend) {
		return "", nil, false, &Denial{Code: CodeLeaseMismatch,
			Hint: "capability is not bound to the admitted lease and backend"}
	}
	if kind := strings.ToLower(strings.TrimSpace(spec.Kind)); kind != "" && kind != parent.KindOrDefault() {
		return "", nil, false, &Denial{Code: CodeLeaseScopeDenied, Hint: "capability kind does not match the declaration"}
	}
	lane := strings.TrimSpace(spec.Lane)
	trace := strings.TrimSpace(spec.Trace)
	if trace == "" {
		trace = parent.Trace
	}
	session := strings.TrimSpace(spec.Session)
	if session == "" {
		session = parent.Session
	}

	repo := strings.TrimSpace(parent.Repo)
	requestedRepo := strings.TrimSpace(spec.Repo)
	repoNarrowed := false
	if requestedRepo != "" {
		if err := ValidateExactRepoBinding(requestedRepo); err != nil {
			return "", nil, false, &Denial{Code: CodeRepoNotAllowed, Hint: err.Error()}
		}
		if !sameRepoBinding(parent.Repo, requestedRepo) {
			if !matchRepoBinding(parent.Repo, requestedRepo) {
				return "", nil, false, &Denial{Code: CodeRepoNotAllowed,
					Hint: "capability is bound to a different repository"}
			}
			repo = requestedRepo
			repoNarrowed = true
		}
	}
	// Legacy records remain loadable so they can be revoked or explicitly
	// narrowed, but they must never be shared or redeemed as Git tokens.
	if parent.KindOrDefault() == KindGit {
		if err := ValidateExactRepoBinding(repo); err != nil {
			return "", nil, false, &Denial{Code: CodeRepoNotAllowed, Hint: err.Error()}
		}
	}
	grants := parent.Grants
	inheritedNarrowed := false
	if len(spec.Grants) > 0 {
		if err := grantsWithinParent(spec.Grants, parent.Grants); err != nil {
			return "", nil, false, &Denial{Code: CodeLeaseScopeDenied, Hint: err.Error()}
		}
		grants = spec.Grants
	} else if parent.KindOrDefault() == KindGit {
		// Empty grants are not a wildcard for the lease's full scope. They
		// inherit the lease's entries and operations narrowed to the ordinary
		// fix/feat lane policy; integration bindings (beta/crawl), widenings
		// and force/delete flags never ride along. If nothing survives the
		// clamp the derive fails closed rather than minting an empty/wide set.
		var narrowed bool
		grants, narrowed = minimalInheritedGrants(parent.Grants)
		if len(grants) == 0 {
			return "", nil, false, &Denial{Code: CodeLeaseScopeDenied,
				Hint: "lease has no ordinary lane grant that empty grants can inherit"}
		}
		inheritedNarrowed = narrowed
	}
	for _, grant := range grants {
		if grant.Force || grant.Delete {
			return "", nil, false, &Denial{Code: CodeLeaseScopeDenied, Hint: "lease grants cannot grant force or delete"}
		}
		if err := validateGrant(parent.KindOrDefault(), grant); err != nil {
			return "", nil, false, &Denial{Code: CodeLeaseScopeDenied, Hint: err.Error()}
		}
	}
	if err := l.checkKeyGrants(repo, grants); err != nil {
		return "", nil, false, err
	}
	// Same lane shares the lease token only when the request does not narrow
	// either the repository binding or the grants. A narrower declaration on
	// the lease lane still gets its own derived child.
	if strings.EqualFold(lane, parent.Lane) && len(spec.Grants) == 0 && !repoNarrowed && !inheritedNarrowed {
		// Same lane: hand back the lease capability itself. No new record, so a
		// lease with N dispatches on its own lane holds exactly one token.
		grantType, targetRef := parent.auditGrants()
		if err := l.Audit.Write(Event{
			Actor: "lease-host", Event: "cap.derive", TokenID: parent.ID,
			Trace: trace, Session: session, Lane: parent.Lane, Backend: parent.Backend,
			Lease: parent.Lease, Kind: parent.KindOrDefault(), Decision: "allow", Result: "ok",
			GrantType: grantType, TargetRef: targetRef,
			Detail: "shared=true lane matches the lease capability",
		}); err != nil {
			return "", nil, false, fmt.Errorf("cred-lease: audit unavailable: %w", err)
		}
		// Recheck after grant/keystore validation and audit. A concurrent lease
		// end must not hand back the now-revoked parent as a usable capability.
		active, err := l.Store.activeParent(parentHash)
		if err != nil {
			return "", nil, false, err
		}
		return parentToken, active, true, nil
	}

	hardLeft := parent.MaxExpiresAt.Sub(l.Store.clock().UTC())
	if hardLeft < MinTokenTTL+time.Second {
		return "", nil, false, &Denial{Code: CodeLeaseScopeDenied,
			Hint: "lease hard deadline is too close to derive a lane capability"}
	}
	// Keep a second of slack so the store's (later) clock cannot put the ttl
	// past the parent's hard deadline.
	ttlCap := hardLeft - time.Second
	ttl := spec.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if ttl > ttlCap {
		ttl = ttlCap
	}
	if ttl < MinTokenTTL {
		return "", nil, false, &Denial{Code: CodeBadRequest,
			Hint: fmt.Sprintf("ttl %s is below the %s minimum", ttl, MinTokenTTL)}
	}

	in := IssueInput{
		Trace: trace, Session: session, Lane: lane,
		Backend: parent.Backend, Lease: parent.Lease, Repo: repo,
		Kind: parent.KindOrDefault(), Grants: grants,
		TTL: ttl, MaxTTL: hardLeft,
		// A child inherits the lease's renewal bounds, so it cannot be renewed
		// more often or more times than the lease itself.
		LeaseRenewInterval:   time.Duration(parent.RenewIntervalS) * time.Second,
		LeaseMaxRenews:       parent.MaxRenews,
		DerivedFrom:          parent.ID,
		AbsoluteMaxExpiresAt: parent.MaxExpiresAt,
		leaseBootstrap:       true,
		parentHash:           parentHash,
	}
	token, cap, err := l.Store.Issue(in)
	if err != nil {
		return "", nil, false, err
	}
	entries := make([]string, 0, len(cap.Grants))
	for _, g := range cap.Grants {
		entries = append(entries, g.Entry)
	}
	grantType, targetRef := cap.auditGrants()
	if err := l.Audit.Write(Event{
		Actor: "lease-host", Event: "cap.derive", TokenID: cap.ID,
		Trace: cap.Trace, Session: cap.Session, Lane: cap.Lane, Backend: cap.Backend,
		Lease: cap.Lease, Kind: cap.KindOrDefault(), Decision: "allow", Result: "ok",
		GrantType: grantType, TargetRef: targetRef,
		Detail: fmt.Sprintf("shared=false derived_from=%s repo=%s entries=%s grant_type=%s target_ref=%s ttl=%s max_expires_at=%s",
			parent.ID, cap.Repo, strings.Join(entries, ","), grantType, targetRef,
			cap.ExpiresAt.Sub(cap.IssuedAt), cap.MaxExpiresAt.Format(time.RFC3339)),
	}); err != nil {
		_, _ = l.Store.Revoke(token, "audit-unavailable")
		return "", nil, false, fmt.Errorf("cred-lease: audit unavailable: %w", err)
	}
	return token, cap, false, nil
}

// minimalInheritedGrants clamps a parent lease's git grants to the ordinary
// lane policy for empty-grant derives. Entries, ops the parent held, ref_deny
// and resource limits are kept; merge/integration bindings and ref_allow
// patterns outside fix/feat are dropped. It reports whether anything was
// narrowed so the caller does not share the wider parent token on the same
// lane.
func minimalInheritedGrants(parent []Grant) ([]Grant, bool) {
	out := make([]Grant, 0, len(parent))
	narrowed := false
	for _, pg := range parent {
		g := pg
		g.Ops = append([]string(nil), pg.Ops...)
		g.RefAllow = append([]string(nil), pg.RefAllow...)
		g.RefDeny = append([]string(nil), pg.RefDeny...)
		if g.Force || g.Delete || g.AllowIntegration || strings.TrimSpace(g.MergeRef) != "" {
			g.Force, g.Delete, g.AllowIntegration, g.MergeRef = false, false, false, ""
			narrowed = true
		}
		if len(g.RefAllow) > 0 {
			kept := make([]string, 0, len(g.RefAllow))
			for _, pat := range g.RefAllow {
				if refPatternCovered(pat, defaultLaneRefAllow) {
					kept = append(kept, pat)
				} else {
					narrowed = true
				}
			}
			g.RefAllow = kept
		}
		if containsOp(g.Ops, OpPush) && len(g.RefAllow) == 0 {
			ops := make([]string, 0, len(g.Ops))
			for _, op := range g.Ops {
				if op != OpPush {
					ops = append(ops, op)
				}
			}
			g.Ops = ops
			narrowed = true
		}
		if len(g.Ops) == 0 {
			narrowed = true
			continue
		}
		out = append(out, g)
	}
	if len(out) == 0 {
		narrowed = true
	}
	return out, narrowed
}

// sameRepoBinding compares two bindings by parsed owner/repo (case-insensitive,
// optional .git ignored) so an equivalent spelling does not force a new record.
func sameRepoBinding(a, b string) bool {
	ao, ar, aerr := parseRepoBinding(a, false)
	bo, br, berr := parseRepoBinding(b, false)
	return aerr == nil && berr == nil && ao == bo && ar == br
}

// ValidateLeaseDeclaration is the generation-side gate for a lane dispatch
// declaration paired with the lease bootstrap declaration. It applies the same
// exact single-repo binding and ref_allow/ref_deny subset rules the broker
// applies on derive, so a mis-generated declaration fails locally with a
// readable error before any capability is requested. Empty declaration grants
// are valid and mean "inherit the lease's entries and operations clamped to
// the ordinary lane policy" (the broker narrows them on derive).
func ValidateLeaseDeclaration(lease LeaseSpec, decl DispatchSpec) error {
	if err := lease.Validate(nil); err != nil {
		return fmt.Errorf("cred-lease-declaration: lease spec: %w", err)
	}
	leaseRepo := strings.TrimSpace(lease.Repo)
	if kind, err := issueKind(lease.Kind, lease.Grants); err == nil && kind == KindGit {
		if err := ValidateExactRepoBinding(leaseRepo); err != nil {
			return fmt.Errorf("cred-lease-declaration: lease repo binding: %w", err)
		}
	}
	declRepo := strings.TrimSpace(decl.Repo)
	if declRepo != "" {
		if err := ValidateExactRepoBinding(declRepo); err != nil {
			return fmt.Errorf("cred-lease-declaration: declaration repo binding: %w", err)
		}
		if leaseRepo != "" && !sameRepoBinding(leaseRepo, declRepo) {
			return fmt.Errorf("cred-lease-declaration: declaration repo %q is outside lease repo %q", declRepo, leaseRepo)
		}
	}
	if len(decl.Grants) == 0 {
		return nil
	}
	if err := decl.ValidateLeaseGrants(); err != nil {
		return err
	}
	if err := grantsWithinParent(decl.Grants, lease.Grants); err != nil {
		return fmt.Errorf("cred-lease-declaration: %w", err)
	}
	return nil
}

// grantsWithinParent refuses a derived grant set that is not a pure narrowing
// of the lease capability's. Every child grant must resolve to a parent grant
// for the same entry, every operation must already be granted, ref/models/hosts
// scope may only shrink, quotas may only tighten, and force/delete can never
// appear unless the parent already had them (it cannot: the lease plane refuses
// both at validation time).
func grantsWithinParent(child, parent []Grant) error {
	for _, cg := range child {
		var pg *Grant
		for j := range parent {
			if strings.EqualFold(strings.TrimSpace(parent[j].Entry), strings.TrimSpace(cg.Entry)) {
				pg = &parent[j]
				break
			}
		}
		if pg == nil {
			return fmt.Errorf("entry %q is not covered by the lease capability", cg.Entry)
		}
		if len(cg.Ops) == 0 {
			return fmt.Errorf("grant for %q has no operations", cg.Entry)
		}
		for _, op := range cg.Ops {
			if !containsOp(pg.Ops, op) {
				return fmt.Errorf("operation %q is not granted to the lease for %q", op, cg.Entry)
			}
		}
		if cg.Force && !pg.Force {
			return fmt.Errorf("grant for %q requests force the lease does not have", cg.Entry)
		}
		if cg.Delete && !pg.Delete {
			return fmt.Errorf("grant for %q requests delete the lease does not have", cg.Entry)
		}
		cgTarget, cgMerge, cgErr := mergeGrantTarget(cg)
		if cgErr != nil {
			return fmt.Errorf("grant for %q has invalid merge binding: %w", cg.Entry, cgErr)
		}
		pgTarget, pgMerge, pgErr := mergeGrantTarget(*pg)
		if pgErr != nil {
			return fmt.Errorf("parent lease grant for %q has invalid merge binding: %w", cg.Entry, pgErr)
		}
		if cgMerge && (!pgMerge || cgTarget != pgTarget) {
			return fmt.Errorf("merge ref %q is outside the lease scope for %q", cgTarget, cg.Entry)
		}
		if cg.AllowIntegration && !pg.AllowIntegration && !(cgMerge && pgMerge && cgTarget == pgTarget) {
			return fmt.Errorf("grant for %q requests allow_integration the lease does not have", cg.Entry)
		}
		for _, pat := range cg.RefAllow {
			if cgMerge && pgMerge && cgTarget == pgTarget && strings.TrimSpace(pat) == cgTarget {
				continue // covered by the parent's bound merge target
			}
			if !refPatternCovered(pat, pg.RefAllow) {
				return fmt.Errorf("branch pattern %q is outside the lease scope for %q", pat, cg.Entry)
			}
		}
		for _, pat := range pg.RefDeny {
			if !denyPatternKept(pat, cg.RefDeny) {
				return fmt.Errorf("derived grant for %q drops the lease's ref_deny %q", cg.Entry, pat)
			}
		}
		for _, m := range cg.Models {
			if !matchAnyModel(pg.Models, m) {
				return fmt.Errorf("model %q is outside the lease scope for %q", m, cg.Entry)
			}
		}
		for _, h := range cg.Hosts {
			if !hostListed(pg.Hosts, h) {
				return fmt.Errorf("host %q is outside the lease scope for %q", h, cg.Entry)
			}
		}
		if pg.QuotaRequests > 0 && (cg.QuotaRequests == 0 || cg.QuotaRequests > pg.QuotaRequests) {
			return fmt.Errorf("request quota for %q widens the lease's", cg.Entry)
		}
		if pg.QuotaTokens > 0 && (cg.QuotaTokens == 0 || cg.QuotaTokens > pg.QuotaTokens) {
			return fmt.Errorf("token quota for %q widens the lease's", cg.Entry)
		}
	}
	return nil
}

// refPatternCovered reports whether a child ref pattern stays inside the
// parent's set. Identical patterns cover each other, a literal ref is covered
// by a parent glob, and a trailing-'*' child glob is covered when the parent
// glob's prefix contains it. Other glob shapes are refused rather than guessed:
// a widening bug here would silently hand out a branch the lease never had.
func refPatternCovered(child string, parent []string) bool {
	c := strings.TrimSpace(child)
	if c == "" {
		return false
	}
	for _, p := range parent {
		if globSubsumes(p, c) {
			return true
		}
	}
	return false
}

func globSubsumes(parent, child string) bool {
	p := strings.TrimSpace(parent)
	c := strings.TrimSpace(child)
	if p == "" || c == "" {
		return false
	}
	if p == c {
		return true
	}
	if !strings.ContainsAny(c, "*?") {
		return matchRef(p, c)
	}
	pp, ps := strings.CutSuffix(p, "*")
	cp, cs := strings.CutSuffix(c, "*")
	return ps && cs && !strings.ContainsAny(pp, "*?") && !strings.ContainsAny(cp, "*?") && strings.HasPrefix(cp, pp)
}

func denyPatternKept(pat string, child []string) bool {
	for _, c := range child {
		if strings.TrimSpace(c) == strings.TrimSpace(pat) {
			return true
		}
	}
	return false
}

func hostListed(list []string, want string) bool {
	for _, h := range list {
		if strings.TrimSpace(h) == strings.TrimSpace(want) {
			return true
		}
	}
	return false
}

// leaseWatcherSlotKey normalizes the resource key. Lease and lane identity are
// case-insensitive everywhere else in the lease plane (EqualFold), so the slot
// table must not split them by case.
func leaseWatcherSlotKey(lease, lane string) string {
	return strings.ToLower(strings.TrimSpace(lease)) + "|" + strings.ToLower(strings.TrimSpace(lane))
}

func normalizeLeaseWatchTTL(ttl time.Duration, c *Capability) time.Duration {
	if ttl <= 0 && c != nil && c.RenewIntervalS > 0 {
		ttl = 2 * time.Duration(c.RenewIntervalS) * time.Second
	}
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	if ttl < time.Second {
		ttl = time.Second
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	return ttl
}

// ClaimLeaseWatcher registers the single active watcher for a lease+lane. A
// second watcher with a different owner is refused with duplicate-watcher and
// the remaining slot lifetime as retry_after. An expired slot, or a repeated
// claim by the same owner while the slot is live, follows the idempotent
// rules described in the lease watcher design (epoch only increases on a new
// owner/takeover).
func (s *Store) ClaimLeaseWatcher(token, lease, lane, owner string, ttl time.Duration) (int64, time.Time, error) {
	lease = strings.TrimSpace(lease)
	lane = strings.TrimSpace(lane)
	owner = strings.TrimSpace(owner)
	if lease == "" || lane == "" || owner == "" {
		return 0, time.Time{}, &Denial{Code: CodeBadRequest, Hint: "lease, lane and owner are required to claim a watcher"}
	}
	if len(owner) > 128 || strings.ContainsAny(owner, " \t\r\n/") {
		return 0, time.Time{}, &Denial{Code: CodeBadRequest, Hint: "watcher owner contains a forbidden character"}
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return 0, time.Time{}, ErrNotFound
	}
	if c.Lease == "" || !strings.EqualFold(c.Lease, lease) || !strings.EqualFold(c.Lane, lane) {
		return 0, time.Time{}, &Denial{Code: CodeLeaseMismatch,
			Hint: "capability is bound to a different lease or lane"}
	}
	now := s.clock().UTC()
	if d := c.active(now); d != nil {
		return 0, time.Time{}, d
	}
	ttl = normalizeLeaseWatchTTL(ttl, c)
	key := leaseWatcherSlotKey(c.Lease, c.Lane)
	slot := s.leaseWatchers[key]
	if slot != nil && slot.ExpiresAt.After(now) {
		if slot.Owner != owner {
			retry := slot.ExpiresAt.Sub(now)
			if retry <= 0 {
				retry = time.Second
			}
			return 0, time.Time{}, &Denial{Code: CodeDuplicateWatcher,
				Scope:      "epoch=" + strconv.FormatInt(slot.Epoch, 10),
				RetryAfter: retry,
				Hint:       "another watcher already owns this lease lane"}
		}
		slot.ExpiresAt = now.Add(ttl)
		slot.TTL = ttl
		return slot.Epoch, slot.ExpiresAt, nil
	}
	s.leaseEpoch++
	slot = &leaseWatcherSlot{
		Lease: lease, Lane: lane, Owner: owner, Epoch: s.leaseEpoch,
		ClaimedAt: now, ExpiresAt: now.Add(ttl), TTL: ttl,
	}
	s.leaseWatchers[key] = slot
	return slot.Epoch, slot.ExpiresAt, nil
}

// RefreshLeaseWatcher extends an already-owned slot. Owner and epoch must both
// match; a stale watcher learns it was superseded instead of silently taking
// the slot back from the current owner.
func (s *Store) RefreshLeaseWatcher(token, lease, lane, owner string, epoch int64, ttl time.Duration) (int64, time.Time, error) {
	lease = strings.TrimSpace(lease)
	lane = strings.TrimSpace(lane)
	owner = strings.TrimSpace(owner)
	if lease == "" || lane == "" || owner == "" || epoch <= 0 {
		return 0, time.Time{}, &Denial{Code: CodeBadRequest, Hint: "lease, lane, owner and epoch are required to refresh a watcher"}
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return 0, time.Time{}, ErrNotFound
	}
	if c.Lease == "" || !strings.EqualFold(c.Lease, lease) || !strings.EqualFold(c.Lane, lane) {
		return 0, time.Time{}, &Denial{Code: CodeLeaseMismatch,
			Hint: "capability is bound to a different lease or lane"}
	}
	now := s.clock().UTC()
	if d := c.active(now); d != nil {
		return 0, time.Time{}, d
	}
	key := leaseWatcherSlotKey(c.Lease, c.Lane)
	slot := s.leaseWatchers[key]
	if slot == nil || slot.Owner != owner || slot.Epoch != epoch {
		retry := time.Second
		if slot != nil {
			if rem := slot.ExpiresAt.Sub(now); rem > 0 {
				retry = rem
			}
		}
		return 0, time.Time{}, &Denial{Code: CodeWatcherSuperseded,
			Scope: strconv.FormatInt(epoch, 10), RetryAfter: retry,
			Hint: "watcher epoch is no longer current"}
	}
	if ttl <= 0 {
		ttl = slot.TTL
	}
	ttl = normalizeLeaseWatchTTL(ttl, c)
	slot.ExpiresAt = now.Add(ttl)
	slot.TTL = ttl
	return slot.Epoch, slot.ExpiresAt, nil
}

// ReleaseLeaseWatcher removes the slot only when owner and epoch still match,
// so a superseded watcher exiting cannot release the new owner's slot. A
// revoked capability record is still accepted here: cleanup after a fatal
// renewal must be able to release its slot.
func (s *Store) ReleaseLeaseWatcher(token, lease, lane, owner string, epoch int64) error {
	lease = strings.TrimSpace(lease)
	lane = strings.TrimSpace(lane)
	owner = strings.TrimSpace(owner)
	if lease == "" || lane == "" || owner == "" || epoch <= 0 {
		return nil
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return nil
	}
	if c.Lease == "" || !strings.EqualFold(c.Lease, lease) || !strings.EqualFold(c.Lane, lane) {
		return &Denial{Code: CodeLeaseMismatch, Hint: "capability is bound to a different lease or lane"}
	}
	key := leaseWatcherSlotKey(c.Lease, c.Lane)
	if slot := s.leaseWatchers[key]; slot != nil && slot.Owner == owner && slot.Epoch == epoch {
		delete(s.leaseWatchers, key)
	}
	return nil
}

// RenewLease is the store-side renewal for lease-scoped tokens: token →
// binding → liveness → (optional watcher epoch) → rate → count → hard cap. It
// runs under the store mutex so two concurrent renewals cannot both pass the
// count check.
func (s *Store) RenewLease(token, lease, lane string, ttl time.Duration) (*Capability, error) {
	return s.RenewLeaseForWatcher(token, lease, lane, 0, ttl)
}

// RenewLeaseForWatcher is RenewLease with the optional broker watcher epoch.
// Epoch 0 preserves the legacy one-shot host renew path; a claimed watcher
// passes its epoch so a superseded rival cannot keep consuming MaxRenews.
func (s *Store) RenewLeaseForWatcher(token, lease, lane string, watchEpoch int64, ttl time.Duration) (*Capability, error) {
	lease = strings.TrimSpace(lease)
	lane = strings.TrimSpace(lane)
	if lease == "" || lane == "" {
		return nil, &Denial{Code: CodeLeaseMismatch, Hint: "lease and lane are required to renew"}
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if ttl < MinTokenTTL || ttl > MaxTokenTTL {
		return nil, fmt.Errorf("cred-broker: renew ttl %s outside [%s,%s]", ttl, MinTokenTTL, MaxTokenTTL)
	}
	sum := tokenSHA256(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.caps[sum]
	if !ok {
		return nil, ErrNotFound
	}
	if c.Lease == "" || !strings.EqualFold(c.Lease, lease) || !strings.EqualFold(c.Lane, lane) {
		return nil, &Denial{Code: CodeLeaseMismatch, Scope: c.Lease,
			Hint: "capability is bound to a different lease or lane"}
	}
	now := s.clock().UTC()
	if d := c.active(now); d != nil {
		return nil, d
	}
	key := leaseWatcherSlotKey(c.Lease, c.Lane)
	var slot *leaseWatcherSlot
	if watchEpoch > 0 {
		slot = s.leaseWatchers[key]
		if slot == nil || slot.Epoch != watchEpoch {
			retry := time.Second
			if slot != nil {
				if rem := slot.ExpiresAt.Sub(now); rem > 0 {
					retry = rem
				}
			}
			return nil, &Denial{Code: CodeWatcherSuperseded,
				Scope: strconv.FormatInt(watchEpoch, 10), RetryAfter: retry,
				Hint: "watcher epoch is no longer current"}
		}
	}
	if c.RenewIntervalS > 0 {
		// Before the first renewal the cadence is measured from issuance, so a
		// lane cannot burn its renewal budget (or slide its expiry) instantly.
		last := c.LastRenewAt
		if last.IsZero() {
			last = c.IssuedAt
		}
		if interval := time.Duration(c.RenewIntervalS) * time.Second; now.Sub(last) < interval {
			// Transient, not fatal: tell the caller exactly how long to wait
			// (the remaining interval) so a watcher can back off and retry
			// instead of treating a 429 as a dead lease.
			return nil, &Denial{Code: CodeRenewTooSoon, Scope: interval.String(),
				RetryAfter: interval - now.Sub(last),
				Hint:       "renewal arrived before the lease renew interval elapsed"}
		}
	}
	if c.MaxRenews > 0 && c.RenewCount >= c.MaxRenews {
		return nil, &Denial{Code: CodeRenewCapReached, Scope: strconv.Itoa(c.MaxRenews),
			Hint: "renewal count ceiling reached"}
	}
	next := now.Add(ttl)
	if next.After(c.MaxExpiresAt) {
		return nil, &Denial{Code: CodeRenewCapReached, Scope: "hard-cap",
			Hint: "renew would pass the lease hard deadline"}
	}
	c.ExpiresAt = next
	c.RenewCount++
	c.LastRenewAt = now
	if slot != nil {
		slotTTL := slot.TTL
		if slotTTL <= 0 {
			slotTTL = normalizeLeaseWatchTTL(slotTTL, c)
		}
		slot.ExpiresAt = now.Add(slotTTL)
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	s.notifyCapabilityLocked(c)
	return c.Clone(), nil
}

// LaneEnvironment renders the environment the lease host may hand to the lane:
// the broker URL, the capability token and the token's public metadata. It
// never includes an upstream credential, an entry credential reference or a
// session identifier. The caller writes these pairs into a 0600 env file.
func LaneEnvironment(brokerURL, token string, cap *Capability) ([]string, error) {
	u, err := url.Parse(strings.TrimSpace(brokerURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("cred-lease: broker URL must be an http(s) URL")
	}
	if cap == nil {
		return nil, fmt.Errorf("cred-lease: capability is required")
	}
	if !strings.HasPrefix(token, TokenPrefixGit) && !strings.HasPrefix(token, TokenPrefixAI) &&
		!strings.HasPrefix(token, TokenPrefixAPI) {
		return nil, fmt.Errorf("cred-lease: token is not a capability")
	}
	env := []string{
		LeaseEnvURL + "=" + u.String(),
		LeaseEnvToken + "=" + token,
		LeaseEnvExpires + "=" + cap.ExpiresAt.UTC().Format(time.RFC3339),
		LeaseEnvID + "=" + cap.ID,
		LeaseEnvLane + "=" + cap.Lane,
		LeaseEnvLease + "=" + cap.Lease,
	}
	// UNKNOWN is not zero: no hard deadline means the key is absent, never
	// 0001-01-01, which downstream doctors would grade as max-before-expires.
	if !cap.MaxExpiresAt.IsZero() {
		env = append(env, LeaseEnvMaxExpires+"="+cap.MaxExpiresAt.UTC().Format(time.RFC3339))
	}
	return env, nil
}

// LeaseBootstrapEnabled reads the lane-side opt-in. Absent/empty/off means the
// lease bootstrap path does not exist: no client, no socket, no token.
func LeaseBootstrapEnabled(getenv func(string) string) (bool, error) {
	raw := strings.TrimSpace(getenv(EnvLeaseBootstrap))
	if raw == "" {
		return false, nil
	}
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("cred-lease: %s wants on/off (got %q)", EnvLeaseBootstrap, raw)
	}
}

// EnvLeaseBootstrap is the lane-side gate. Distinct from Stage4's
// BRIDGE_CRED_DISPATCH: a lease may enable either issuer, never both.
const EnvLeaseBootstrap = "BRIDGE_CRED_LEASE_BOOTSTRAP"
