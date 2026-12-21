package credbroker

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
	"time"
)

// Operations a grant can authorize. Stage2 adds the AI data plane (chat and
// model listing) next to the POC's git data plane. Stage3 adds the generic
// header-injection plane, whose "operation" is the HTTP method itself, so the
// method names live in apiMethods rather than in this list.
const (
	OpFetch  = "fetch"
	OpPush   = "push"
	OpChat   = "chat"
	OpModels = "models"
)

// Capability kinds. One store, one issue/verify/revoke surface; the kind only
// decides which data plane may redeem the token and which grant fields are
// meaningful. A git capability can never be redeemed on the AI relay and vice
// versa.
const (
	KindGit = "git"
	KindAI  = "ai"
	// KindAPI is the Stage3 generic plane: the broker verifies a capability
	// bound to (host, path prefix, method) and injects the upstream's own
	// authentication headers. The lane never holds the upstream credential.
	KindAPI = "api"
)

// Token prefixes. The prefix is a routing hint for the relays and for humans;
// the authority is always the server-side record keyed by sha256(token).
const (
	TokenPrefixGit = "cbt_"
	TokenPrefixAI  = "cbk_"
	TokenPrefixAPI = "cba_"
)

// Capability status values. "expired" is derived on read, never persisted as
// a transition, so a clock skew cannot permanently burn a token.
const (
	StatusActive  = "active"
	StatusRevoked = "revoked"
)

// DenialCode mirrors the design doc §2.4 code column. Every denial carries
// one of these so an agent can tell "policy refused this ref" apart from
// "this token is gone" (401) and stop retrying the wrong thing.
type DenialCode string

const (
	CodeTokenMissing    DenialCode = "token-missing"
	CodeTokenExpired    DenialCode = "token-expired"
	CodeTokenRevoked    DenialCode = "token-revoked"
	CodeEntryNotAllowed DenialCode = "entry-not-authorized"
	CodeOpNotAuthorized DenialCode = "op-not-authorized"
	CodeScopeExceeded   DenialCode = "scope-exceeded"
	CodeProtectedRef    DenialCode = "protected-ref"
	CodeNonFastForward  DenialCode = "non-fast-forward"
	CodeRepoNotAllowed  DenialCode = "repo-not-allowed"
	CodeDeleteDenied    DenialCode = "delete-denied"
	CodeBadRequest      DenialCode = "bad-request"
	CodeAuditDown       DenialCode = "audit-unavailable"
	// Stage2 (AI virtual keys).
	CodeTokenInvalid    DenialCode = "token-invalid"
	CodeModelNotAllowed DenialCode = "model-not-allowed"
	CodeQuotaExceeded   DenialCode = "quota-exceeded"
	CodeLaneMismatch    DenialCode = "lane-mismatch"
	// Stage3 (generic header-injection proxy).
	CodeHostNotAllowed   DenialCode = "host-not-allowed"
	CodePathNotAllowed   DenialCode = "path-not-allowed"
	CodeMethodNotAllowed DenialCode = "method-not-allowed"
	// Stage5 (delegated bundle push). The bundle is data from the lane, so the
	// refusals name the failing property of that data rather than a policy
	// coordinate: corrupt/mistyped bundle, over-limit bundle, prerequisites the
	// upstream cannot satisfy, and a stale expected base.
	CodeBundleInvalid    DenialCode = "bundle-invalid"
	CodeBundleTooLarge   DenialCode = "bundle-too-large"
	CodeBundleIncomplete DenialCode = "bundle-incomplete"
	CodeStaleBase        DenialCode = "stale-base"
	// CodeUpstreamError is the data plane's "the far side failed" code. It is
	// shared by every plane; it never carries the upstream's response text.
	CodeUpstreamError DenialCode = "upstream-error"
	// Stage6 (lease-scoped issuance at lease bootstrap). A lease capability is
	// bound to one (lease, lane) pair for its whole life; renewal and end are
	// only accepted from that pair, renewals are rate-limited and counted, and
	// the sliding window can never pass the hard cap.
	CodeLeaseMismatch     DenialCode = "lease-mismatch"
	CodeRenewTooSoon      DenialCode = "renew-too-soon"
	CodeRenewCapReached   DenialCode = "renew-cap-reached"
	CodeLeaseScopeDenied  DenialCode = "lease-scope-denied"
	CodeDuplicateWatcher  DenialCode = "duplicate-watcher"
	CodeWatcherSuperseded DenialCode = "watcher-superseded"
)

// Denial is a policy refusal. It carries no secret and no request body, only
// the coordinates needed to act on the refusal.
type Denial struct {
	Code  DenialCode
	Entry string
	Op    string
	Scope string
	Hint  string
	// RetryAfter is set only for the transient renew-too-soon refusal: the
	// remaining lease renew interval the caller must wait before a retry can
	// succeed. It is surfaced on the wire as the Retry-After header and the
	// retry_after_s body field (see writeDenial), never as a secret.
	RetryAfter time.Duration
}

func (d *Denial) Error() string {
	var b strings.Builder
	b.WriteString("cred-denied code=")
	b.WriteString(string(d.Code))
	if d.Entry != "" {
		b.WriteString(" entry=" + d.Entry)
	}
	if d.Op != "" {
		b.WriteString(" op=" + d.Op)
	}
	if d.Scope != "" {
		b.WriteString(" scope=" + d.Scope)
	}
	if d.Hint != "" {
		b.WriteString(" hint=" + d.Hint)
	}
	return b.String()
}

// Is lets callers do errors.Is(err, ErrDenied).
func (d *Denial) Is(target error) bool { return target == ErrDenied }

// ErrDenied is the sentinel behind every *Denial.
var ErrDenied = fmt.Errorf("cred-denied")

// Grant is one (entry, ops, scope) tuple inside a capability. It holds
// references only: never a credential value, never a credential version.
//
// The git fields (ref_*) and the AI fields (models/quota_*) live in the same
// struct because both planes are redeemed through one capability surface; a
// grant for one kind must leave the other kind's fields empty (enforced by
// Issue).
type Grant struct {
	Entry    string   `json:"entry"`
	Ops      []string `json:"ops"`
	RefAllow []string `json:"ref_allow,omitempty"`
	RefDeny  []string `json:"ref_deny,omitempty"`
	Force    bool     `json:"force"`
	Delete   bool     `json:"delete"`

	// MergeRef is the explicit merge/integration grant form. It binds the grant
	// to exactly one integration ref (refs/heads/beta or the okx full-crawl ref
	// refs/heads/crawl/full-20261126) and requires the capability to be bound to
	// one exact repository (no wildcard). Merge permission is off by default;
	// it is only present when the declaration spells this field out. Force and
	// delete remain denied on every plane, and normal ref_allow scope is
	// unchanged. MergeRef may be used with or without normal ref_allow patterns.
	MergeRef string `json:"merge_ref,omitempty"`

	// AllowIntegration is the legacy explicit flag for the same narrow merge
	// grant. For compatibility it still works when RefAllow names exactly one
	// allowed integration ref (beta or crawl/full-20261126) and the repo binding
	// is exact; it can never grant main/master or more than one integration ref.
	// It defaults to false and is only accepted from the lease bootstrap path.
	AllowIntegration bool `json:"allow_integration,omitempty"`

	// AI virtual-key scope (Stage2). Models is a whitelist (glob allowed).
	// QuotaRequests limits the number of upstream calls; QuotaTokens limits the
	// total tokens reported by the upstream usage block. A zero value means
	// "no limit on that dimension"; an AI key must have at least one of them.
	Models        []string `json:"models,omitempty"`
	QuotaRequests int      `json:"quota_requests,omitempty"`
	QuotaTokens   int64    `json:"quota_tokens,omitempty"`

	// Stage3 generic-plane scope. Hosts is the (host[:port][/path-prefix])
	// whitelist; Ops holds the allowed HTTP methods for an api grant. The
	// upstream host must appear in Hosts, so changing an entry's upstream can
	// never silently widen what an already-issued capability reaches.
	Hosts []string `json:"hosts,omitempty"`
}

// Capability is the server-side record of one issued token. The plaintext
// token exists only in the issue response; here we keep its SHA-256.
type Capability struct {
	ID           string    `json:"id"` // first 12 hex of TokenSHA256
	TokenSHA256  string    `json:"token_sha256"`
	Trace        string    `json:"trace"`
	Session      string    `json:"session,omitempty"`
	Lane         string    `json:"lane,omitempty"`
	Backend      string    `json:"backend,omitempty"`
	Lease        string    `json:"lease,omitempty"`
	Repo         string    `json:"repo"`
	Grants       []Grant   `json:"grants"`
	IssuedAt     time.Time `json:"issued_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	MaxExpiresAt time.Time `json:"max_expires_at"`
	RenewCount   int       `json:"renew_count"`
	Status       string    `json:"status"`
	RevokedAt    time.Time `json:"revoked_at,omitempty"`
	RevokeReason string    `json:"revoke_reason,omitempty"`
	Audience     string    `json:"aud"` // always "lane"; the admin plane has no token audience

	// Stage6 lease-scoped lifecycle. LastRenewAt is the last accepted sliding
	// renewal (zero for never-renewed tokens), RenewIntervalS is the minimum
	// spacing between renewals and MaxRenews is the hard renewal count. All
	// three are zero for tokens minted outside the lease-bootstrap path, which
	// keeps Stage1-5 records byte-identical when re-saved.
	LastRenewAt    time.Time `json:"last_renew_at,omitempty"`
	RenewIntervalS int       `json:"renew_interval_s,omitempty"`
	MaxRenews      int       `json:"max_renews,omitempty"`

	// DerivedFrom is the id of the lease capability a lane capability was
	// derived from (Stage7). Empty on every token that was not derived, so
	// Stage1-6 records stay byte-identical when re-saved and a derived token is
	// never itself derivable (one hop only).
	DerivedFrom string `json:"derived_from,omitempty"`

	// Kind selects the data plane ("git" or "ai"). Empty means "git" so
	// POC-era capability files keep loading unchanged.
	Kind string `json:"kind,omitempty"`

	// Quota counters for AI virtual keys. RequestsUsed counts admitted
	// upstream calls; TokensUsed is the settled token total; TokensReserved is
	// the in-flight reservation that keeps concurrent requests from overshooting
	// the budget. All three are mutated under the Store mutex only.
	RequestsUsed   int   `json:"requests_used,omitempty"`
	TokensUsed     int64 `json:"tokens_used,omitempty"`
	TokensReserved int64 `json:"tokens_reserved,omitempty"`
}

// protectedPushRefs are refused for push unless a grant carries an explicit
// merge binding for that exact ref. main/master are never valid merge targets.
var protectedPushRefs = []string{
	"refs/heads/main",
	"refs/heads/master",
	"refs/heads/beta",
}

// Explicit merge/integration targets. The set is deliberately closed: beta for
// the bridge repo and the okx full-crawl integration ref. A merge grant that
// names any other ref is refused at issue/validation time and re-checked here.
const (
	MergeRefBeta         = "refs/heads/beta"
	MergeRefOKXCrawlFull = "refs/heads/crawl/full-20261126"
)

func allowedMergeRef(ref string) bool {
	return ref == MergeRefBeta || ref == MergeRefOKXCrawlFull
}

// Ordinary lane writes only cover topic branches. The ceiling additionally
// permits explicitly scoped beta and crawl grants; it is not a default grant.
var defaultLaneRefAllow = []string{"refs/heads/fix/*", "refs/heads/feat/*"}
var laneRefPolicy = append(DefaultLaneRefAllow(), MergeRefBeta, "refs/heads/crawl/*")

// ValidateLaneBranchName is the dispatch-side branch-name gate. A task
// branch must be covered by the current lane ref policy (fix/*, feat/*, beta,
// crawl/*) before a lane is dispatched. report/*, investigate/* and bare
// names are refused with a rename hint so a lane cannot start on a branch the
// credential plane will never allow it to push.
func ValidateLaneBranchName(branch string) error {
	raw := strings.TrimSpace(branch)
	if raw == "" {
		return fmt.Errorf("branch name is empty; use fix/<topic>")
	}
	if !strings.HasPrefix(raw, "refs/heads/") {
		raw = "refs/heads/" + raw
	}
	if _, ok := strings.CutPrefix(raw, "refs/heads/"); !ok || strings.HasSuffix(raw, "refs/heads/") {
		return fmt.Errorf("branch %q is not a branch ref; use fix/<topic>", branch)
	}
	for _, pat := range laneRefPolicy {
		if matchRef(pat, raw) {
			return nil
		}
	}
	return fmt.Errorf("branch %q is outside ref_allow policy (fix/*, feat/*, beta, crawl/*); rename to fix/<topic>", branch)
}

// DefaultLaneRefAllow returns a copy of the ordinary write scope.
func DefaultLaneRefAllow() []string {
	return append([]string(nil), defaultLaneRefAllow...)
}

// BridgeLeaseRefAllow returns a copy of the ceiling for an explicitly
// privileged lease declaration. Beta and the closed crawl integration ref
// still require their single-target merge bindings.
func BridgeLeaseRefAllow() []string {
	return append([]string(nil), laneRefPolicy...)
}

// mergeGrantTarget resolves the single integration ref a grant is explicitly
// bound to. It returns an error for any ambiguous or disallowed binding so both
// validation and the authorization gate fail closed.
func mergeGrantTarget(g Grant) (string, bool, error) {
	target := ""
	seen := map[string]bool{}
	consider := func(ref string) error {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return nil
		}
		if !allowedMergeRef(ref) {
			return fmt.Errorf("merge grant names disallowed integration ref %q", ref)
		}
		if seen[ref] {
			return nil
		}
		seen[ref] = true
		if target != "" && target != ref {
			return fmt.Errorf("merge grant must bind exactly one integration ref (got %q and %q)", target, ref)
		}
		target = ref
		return nil
	}
	if strings.TrimSpace(g.MergeRef) != "" {
		if err := consider(g.MergeRef); err != nil {
			return "", false, err
		}
	}
	if g.AllowIntegration {
		// Legacy form: the single integration ref is the exact entry in
		// RefAllow. A protected ref in RefAllow without a valid merge target is
		// refused here (main/master can never be a target).
		for _, pat := range g.RefAllow {
			p := strings.TrimSpace(pat)
			if p == "" || strings.ContainsAny(p, "*?") {
				continue
			}
			if allowedMergeRef(p) || protectedPush(p) {
				if err := consider(p); err != nil {
					return "", false, err
				}
			}
		}
	}
	return target, target != "", nil
}

// grantAuditType returns the audit grant type and bound target ref for one
// grant. Invalid merge shapes are reported as invalid rather than silently
// treated as normal grants.
func grantAuditType(g Grant) (string, string) {
	target, has, err := mergeGrantTarget(g)
	if err != nil {
		return "invalid", ""
	}
	if has {
		return "merge", target
	}
	return "standard", ""
}

// auditGrants returns the comma-joined grant type(s) and target ref(s) for a
// capability's audit rows. Only policy coordinates are included.
func (c *Capability) auditGrants() (string, string) {
	if c == nil {
		return "", ""
	}
	var types, targets []string
	seenType, seenTarget := map[string]bool{}, map[string]bool{}
	for _, g := range c.Grants {
		k, t := grantAuditType(g)
		if k != "" && !seenType[k] {
			seenType[k] = true
			types = append(types, k)
		}
		if t != "" && !seenTarget[t] {
			seenTarget[t] = true
			targets = append(targets, t)
		}
	}
	return strings.Join(types, ","), strings.Join(targets, ",")
}

// protectedPush returns the hard-coded protected ref hit, if any.
func protectedPush(ref string) bool {
	for _, p := range protectedPushRefs {
		if ref == p {
			return true
		}
	}
	return false
}

// deletableSourcePrefixes are the only branch namespaces whose refs may be
// deleted through the git relay, and only after checkAncestry proves the
// deleted tip is an ancestor of the live beta tip.
// deletableSourcePrefixes is derived from the single-source lane set so
// the delete namespace cannot drift from the push allow set. It stays
// exactly fix/ and feat/: crawl/* and integration refs are
// not deletable through the relay, and ancestry is still proven separately.
var deletableSourcePrefixes = func() []string {
	out := make([]string, 0, len(defaultLaneRefAllow))
	for _, pat := range defaultLaneRefAllow {
		out = append(out, strings.TrimSuffix(pat, "*"))
	}
	return out
}()

// deletableSourceRef reports whether ref is a source branch candidate for
// merged-branch deletion. Merge ancestry is checked separately in
// checkAncestry; this is only the static namespace gate.
func deletableSourceRef(ref string) bool {
	for _, prefix := range deletableSourcePrefixes {
		if rest, ok := strings.CutPrefix(ref, prefix); ok && rest != "" && !strings.HasSuffix(rest, "/") {
			return true
		}
	}
	return false
}

// protectedDeletePatterns are never deletable through the relay, even if a
// capability's RefAllow would otherwise cover them. main/master/beta are the
// protected push refs; backup/live mirror the branch-cleanup keep patterns so
// cleanup tooling and the relay agree on what is protected.
var protectedDeletePatterns = []string{
	"main", "master", "beta",
	"backup", "backup/*", "backup-*", "backup_*",
	"*-backup", "*-backup-*", "*-backup.*",
	"*_backup", "*_backup-*",
	"live", "live/*", "live-*", "live_*",
}

func protectedDelete(ref string) bool {
	if protectedPush(ref) {
		return true
	}
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || branch == "" {
		return true
	}
	for _, pattern := range protectedDeletePatterns {
		if matched, err := path.Match(pattern, branch); err == nil && matched {
			return true
		}
		if pattern == branch {
			return true
		}
	}
	return false
}

// exactRefIn reports whether ref is named literally in patterns. Integration
// refs are never matched through a glob: allow_integration must spell out the
// protected branch it intends to write.
func exactRefIn(patterns []string, ref string) bool {
	for _, p := range patterns {
		if strings.TrimSpace(p) == ref {
			return true
		}
	}
	return false
}

// matchRef matches a ref against a grant pattern. '*' matches any run of
// characters (including '/', so refs/heads/fix/* also covers fix/a/b), '?'
// matches one character. Patterns are matched exactly otherwise; an empty
// pattern matches nothing.
func matchRef(pattern, ref string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" || ref == "" {
		return false
	}
	if p == ref {
		return true
	}
	return globMatch(p, ref)
}

func globMatch(p, s string) bool {
	// Iterative glob with single-star backtracking; '?' matches one byte.
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(s) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == s[si]):
			pi++
			si++
		case pi < len(p) && p[pi] == '*':
			star = pi
			mark = si
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// validateRepoBinding checks the legacy repo binding format. A binding is
// exactly "owner/repo" (one non-empty segment each); the optional ".git"
// suffix is ignored, and '*' is allowed only in the repo segment, where it
// matches any run of characters inside that segment. Traversal, empty
// segments, owner wildcards (such as */*) and characters outside the GitHub
// owner/repo alphabet are refused.
func validateRepoBinding(binding string) error {
	_, _, err := parseRepoBinding(binding, true)
	return err
}

// ValidateExactRepoBinding is the generation-side gate for lease bootstrap and
// dispatch declarations: the binding must name exactly one repository
// ("owner/repo", optional ".git" suffix) and must not contain a wildcard.
// Wildcards fail loud with a readable error instead of reaching the broker as
// an accidentally broadened lease binding.
func ValidateExactRepoBinding(binding string) error {
	raw := strings.TrimSpace(binding)
	if raw == "" {
		return fmt.Errorf("repo binding is empty")
	}
	if strings.ContainsAny(raw, "*?") {
		return fmt.Errorf("repo binding %q uses a wildcard; exact repo binding required: exact single repo binding \"owner/repo\" (optional \".git\" suffix)", raw)
	}
	if _, _, err := parseRepoBinding(raw, false); err != nil {
		return fmt.Errorf("exact single repo binding required: %w", err)
	}
	return nil
}

func parseRepoBinding(raw string, allowWildcard bool) (owner, repo string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("repo binding is empty")
	}
	if strings.Contains(raw, "..") {
		return "", "", fmt.Errorf("repo binding %q contains a traversal segment", raw)
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("repo binding %q must name exactly owner/repo", raw)
	}
	owner, repo = parts[0], parts[1]
	if owner == "" || repo == "" {
		return "", "", fmt.Errorf("repo binding %q has an empty segment", raw)
	}
	if !validRepoBindingComponent(owner, false) {
		return "", "", fmt.Errorf("repo binding %q has an invalid owner segment", raw)
	}
	if !validRepoBindingComponent(repo, allowWildcard) {
		return "", "", fmt.Errorf("repo binding %q has an invalid repository segment", raw)
	}
	owner = strings.ToLower(owner)
	repo = strings.TrimSuffix(strings.ToLower(repo), ".git")
	if repo == "" {
		return "", "", fmt.Errorf("repo binding %q has an empty repository name", raw)
	}
	return owner, repo, nil
}

// NormalizeRepoBinding validates an exact repository binding and returns its
// canonical lower-case owner/repo.git form. Wildcards are refused: callers use
// this when a concrete repository was selected (for example from a workspace).
func NormalizeRepoBinding(raw string) (string, error) {
	owner, repo, err := parseRepoBinding(raw, false)
	if err != nil {
		return "", err
	}
	return owner + "/" + repo + ".git", nil
}

// RepoBindingOwner returns the lower-case owner segment of a repository
// binding. The repository segment may be exact or contain a '*' wildcard, so
// callers can compare a concrete folder repository with a wildcard lease.
func RepoBindingOwner(raw string) (string, error) {
	owner, _, err := parseRepoBinding(raw, true)
	if err != nil {
		return "", err
	}
	return owner, nil
}

func validRepoBindingComponent(s string, allowWildcard bool) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' {
			continue
		}
		if allowWildcard && c == '*' {
			continue
		}
		return false
	}
	return true
}

// matchRepoBinding reports whether a concrete request repo matches a
// capability binding. Matching is case-insensitive, ignores the optional
// ".git" suffix on both sides, compares the owner literally, and applies '*'
// only inside the repo segment. A malformed binding or request repo never
// matches.
func matchRepoBinding(binding, repo string) bool {
	pOwner, pRepo, err := parseRepoBinding(binding, true)
	if err != nil {
		return false
	}
	rOwner, rRepo, err := parseRepoBinding(repo, false)
	if err != nil {
		return false
	}
	if pOwner != rOwner {
		return false
	}
	return pRepo == rRepo || globMatch(pRepo, rRepo)
}

func containsOp(ops []string, op string) bool {
	for _, o := range ops {
		if strings.EqualFold(strings.TrimSpace(o), op) {
			return true
		}
	}
	return false
}

// grant returns the grant for an exact entry name, or nil.
func (c *Capability) grant(entry string) *Grant {
	for i := range c.Grants {
		if c.Grants[i].Entry == entry {
			return &c.Grants[i]
		}
	}
	return nil
}

// active reports whether the record may be used at now. Expiry is checked
// before revocation so the audit gets the more precise answer, but both are
// permanent for that token.
func (c *Capability) active(now time.Time) *Denial {
	if c.Status == StatusRevoked {
		return &Denial{Code: CodeTokenRevoked, Hint: "capability was revoked"}
	}
	if now.After(c.ExpiresAt) {
		return &Denial{Code: CodeTokenExpired, Hint: "capability ttl elapsed"}
	}
	if now.After(c.MaxExpiresAt) {
		return &Denial{Code: CodeTokenExpired, Hint: "capability hard cap reached"}
	}
	return nil
}

// AuthorizeOp is the policy gate without the ref dimension: token → entry →
// operation → repo. The relay uses it for the read-only receive-pack
// advertisement (GET info/refs?service=git-receive-pack), which carries no
// ref to judge.
func (c *Capability) AuthorizeOp(now time.Time, entry, repo, op string) *Denial {
	if d := c.active(now); d != nil {
		return d
	}
	g := c.grant(entry)
	if g == nil {
		return &Denial{Code: CodeEntryNotAllowed, Entry: entry, Op: op, Hint: "entry is not in this capability"}
	}
	if !containsOp(g.Ops, op) {
		return &Denial{Code: CodeOpNotAuthorized, Entry: entry, Op: op, Hint: "operation is not granted for this entry"}
	}
	if !sameRepoBinding(c.Repo, repo) {
		return &Denial{Code: CodeRepoNotAllowed, Entry: entry, Op: op, Scope: repo,
			Hint: "capability is bound to a different repository"}
	}
	return nil
}

// Authorize is the single policy gate used by the git relay: token → entry →
// operation → repo → ref. Any dimension failing produces a Denial that names
// that dimension. It never consults an approval loop; the grant set was
// decided when the token was issued (pre-authorization).
func (c *Capability) Authorize(now time.Time, entry, repo, op, ref string) *Denial {
	if d := c.AuthorizeOp(now, entry, repo, op); d != nil {
		return d
	}
	if op != OpPush {
		return nil
	}
	g := c.grant(entry) // non-nil: AuthorizeOp already checked it
	if ref == "" {
		return &Denial{Code: CodeBadRequest, Entry: entry, Op: op, Hint: "push without a ref"}
	}
	target, hasMerge, mergeErr := mergeGrantTarget(*g)
	if mergeErr != nil {
		return &Denial{Code: CodeProtectedRef, Entry: entry, Op: op, Scope: ref,
			Hint: "invalid merge grant binding"}
	}
	boundMerge := hasMerge && ref == target && allowedMergeRef(ref)
	if (protectedPush(ref) || allowedMergeRef(ref)) && !boundMerge {
		return &Denial{Code: CodeProtectedRef, Entry: entry, Op: op, Scope: ref,
			Hint: "integration branch requires an explicit merge grant"}
	}
	for _, pat := range g.RefDeny {
		if matchRef(pat, ref) {
			return &Denial{Code: CodeProtectedRef, Entry: entry, Op: op, Scope: ref,
				Hint: "ref matches ref_deny"}
		}
	}
	if boundMerge {
		return nil
	}
	for _, pat := range g.RefAllow {
		// A persisted pre-policy pattern must not grant writes beyond the
		// ceiling (or grant crawl via a repo-wide wildcard).
		if matchRef(pat, ref) && laneBranchPattern(pat, target) == nil {
			return nil
		}
	}
	return &Denial{Code: CodeScopeExceeded, Entry: entry, Op: op, Scope: ref,
		Hint: "ref is outside ref_allow or the lane policy"}
}

// mergeBetaCleanupGrant reports whether g is an explicit merge grant bound to
// beta. Only the beta integration target carries source-branch cleanup
// authority; other integration targets keep the old ref_allow-gated scope.
// Malformed merge bindings fail closed.
func mergeBetaCleanupGrant(g Grant) bool {
	target, has, err := mergeGrantTarget(g)
	return err == nil && has && target == MergeRefBeta
}

// mergeBetaSourceDeleteAllowed is the static half of merge-lane cleanup: a
// beta-bound merge grant may delete a fix/feat source branch even without
// ordinary ref_allow patterns. Protected refs, other namespaces and ref_deny
// stay closed; checkAncestry still has to prove the live source tip is merged
// into the live beta tip before the deletion reaches upstream.
func (c *Capability) mergeBetaSourceDeleteAllowed(entry, ref string) bool {
	if protectedDelete(ref) || !deletableSourceRef(ref) {
		return false
	}
	g := c.grant(entry)
	if g == nil || !containsOp(g.Ops, OpPush) || !mergeBetaCleanupGrant(*g) {
		return false
	}
	for _, pat := range g.RefDeny {
		if matchRef(pat, ref) {
			return false
		}
	}
	return true
}

// AuthorizePush applies the push policy, with the deletion dimension made
// explicit. A beta-bound merge grant can delete merged fix/feat sources even
// when its ordinary ref_allow has no source patterns; ordinary (non-delete)
// pushes are judged exactly like Authorize.
func (c *Capability) AuthorizePush(now time.Time, entry, repo, ref string, deleteRef bool) *Denial {
	d := c.Authorize(now, entry, repo, OpPush, ref)
	if d == nil || !deleteRef {
		return d
	}
	if d.Code == CodeScopeExceeded && c.mergeBetaSourceDeleteAllowed(entry, ref) {
		return nil
	}
	return d
}

// checkDeleteGrant is the static deletion gate used by both relays after
// scoped push authorization (and by tests): only fix/feat source branches
// survive it, either inside the capability's ref_allow push scope or under a
// beta-bound explicit merge grant (merge-lane cleanup). It deliberately does
// not require Grant.Delete: checkAncestry still has to prove the live source
// tip is an ancestor of the live beta tip before any deletion reaches
// upstream. A missing/mismatched grant, ref_deny or protected/other namespace
// fails closed here. Explicit Delete grants never widen this gate.
func (c *Capability) checkDeleteGrant(entry, ref string) *Denial {
	if protectedDelete(ref) || !deletableSourceRef(ref) {
		return &Denial{Code: CodeDeleteDenied, Entry: entry, Op: OpPush, Scope: ref,
			Hint: "ref deletion is limited to merged fix/feat source branches; protected refs are never deletable"}
	}
	g := c.grant(entry)
	if g == nil || !containsOp(g.Ops, OpPush) ||
		(!matchAnyRef(g.RefAllow, ref) && !mergeBetaCleanupGrant(*g)) {
		return &Denial{Code: CodeDeleteDenied, Entry: entry, Op: OpPush, Scope: ref,
			Hint: "ref deletion is outside the capability's push scope"}
	}
	for _, pat := range g.RefDeny {
		if matchRef(pat, ref) {
			return &Denial{Code: CodeDeleteDenied, Entry: entry, Op: OpPush, Scope: ref,
				Hint: "ref deletion matches ref_deny"}
		}
	}
	return nil
}

func matchAnyRef(patterns []string, ref string) bool {
	for _, p := range patterns {
		if matchRef(p, ref) {
			return true
		}
	}
	return false
}

// KindOrDefault returns the capability kind with the POC-era default applied:
// records written before Stage2 have no kind and are git capabilities.
func (c *Capability) KindOrDefault() string {
	if c.Kind == "" {
		return KindGit
	}
	return c.Kind
}

// matchModel matches a model id against a whitelist pattern. '*' matches any
// run of characters, '?' one character; an exact match always wins. Model ids
// contain '/' and ':' in the wild, so the glob is intentionally not
// path-aware.
func matchModel(pattern, model string) bool {
	p := strings.TrimSpace(pattern)
	m := strings.TrimSpace(model)
	if p == "" || m == "" {
		return false
	}
	if p == m {
		return true
	}
	return globMatch(p, m)
}

func matchAnyModel(patterns []string, model string) bool {
	for _, p := range patterns {
		if matchModel(p, model) {
			return true
		}
	}
	return false
}

// AuthorizeAI is the AI virtual-key gate: token → kind → entry → operation →
// model → lane binding. It never looks at a credential value; the upstream
// key is injected later by the relay, not by this function.
//
// An empty model means "no model dimension on this request" and is only used
// by the model-listing endpoint; a chat request must always carry a model,
// which the relay checks before calling this.
func (c *Capability) AuthorizeAI(now time.Time, entry, model, laneHeader string) *Denial {
	if d := c.active(now); d != nil {
		return d
	}
	if c.KindOrDefault() != KindAI {
		return &Denial{Code: CodeEntryNotAllowed, Entry: entry, Op: OpChat,
			Hint: "capability is not an AI virtual key"}
	}
	g := c.grant(entry)
	if g == nil {
		return &Denial{Code: CodeEntryNotAllowed, Entry: entry, Op: OpChat,
			Hint: "entry is not in this virtual key"}
	}
	if !containsOp(g.Ops, OpChat) && !containsOp(g.Ops, OpModels) {
		return &Denial{Code: CodeOpNotAuthorized, Entry: entry, Op: OpChat,
			Hint: "operation is not granted for this entry"}
	}
	if model != "" && !matchAnyModel(g.Models, model) {
		return &Denial{Code: CodeModelNotAllowed, Entry: entry, Op: OpChat, Scope: model,
			Hint: "model is outside the virtual key whitelist"}
	}
	// Lane binding is a soft check: the lane can only lie about this header,
	// but a mismatching header means a key is being used by the wrong lane and
	// must never be silently accepted. Absent header keeps the key usable by
	// clients that predate Stage2 (the key itself is the authority).
	if laneHeader != "" && c.Lane != "" && !strings.EqualFold(strings.TrimSpace(laneHeader), c.Lane) {
		return &Denial{Code: CodeLaneMismatch, Entry: entry, Op: OpChat, Scope: c.Lane,
			Hint: "virtual key is bound to a different lane"}
	}
	return nil
}

// apiMethods is the closed set of HTTP methods a generic grant may authorize.
// CONNECT and TRACE are absent on purpose: the first would turn the broker into
// a tunnel, the second can echo request headers back.
var apiMethods = []string{
	"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS",
}

// API method helpers. Methods are stored upper-case and compared upper-case
// so a grant written as "post" cannot silently authorize a different verb.
func apiMethod(m string) string { return strings.ToUpper(strings.TrimSpace(m)) }

func apiMethodAllowed(m string) bool {
	m = apiMethod(m)
	for _, v := range apiMethods {
		if v == m {
			return true
		}
	}
	return false
}

// ParseHostSpec splits a grant host spec into (host, path-prefix). A spec is
// host[:port] optionally followed by a path prefix; schemes, userinfo,
// queries, fragments and traversal are refused so a spec can only ever narrow
// the reach of the capability.
func ParseHostSpec(spec string) (host, prefix string, err error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return "", "", fmt.Errorf("empty host spec")
	}
	if strings.ContainsAny(s, " \t\r\n?#@") {
		return "", "", fmt.Errorf("host spec %q contains a forbidden character", spec)
	}
	if strings.Contains(s, "://") || strings.Contains(s, "..") {
		return "", "", fmt.Errorf("host spec %q must be host[:port][/path]", spec)
	}
	host, rest := s, ""
	if i := strings.IndexByte(s, '/'); i >= 0 {
		host, rest = s[:i], s[i:]
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return "", "", fmt.Errorf("host spec %q has no host", spec)
	}
	if strings.ContainsAny(host, "/\\") {
		return "", "", fmt.Errorf("host spec %q has a malformed host", spec)
	}
	if rest != "" {
		prefix = path.Clean("/" + strings.TrimPrefix(rest, "/"))
	}
	return host, prefix, nil
}

// matchPathPrefix reports whether p is covered by prefix. A prefix is matched
// on a path-segment boundary, so "/v1/charg" never authorizes "/v1/chargesx".
func matchPathPrefix(prefix, p string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	if p == prefix {
		return true
	}
	return strings.HasPrefix(p, prefix+"/")
}

// hostPathAllowed is the host+path dimension on its own, so the relay can
// reuse it for the redirect policy (a redirect may only be followed when the
// target host and path stay inside the same grant).
func hostPathAllowed(g *Grant, host, p string) *Denial {
	if g == nil {
		return &Denial{Code: CodeEntryNotAllowed, Hint: "no grant for this entry"}
	}
	seenHost := false
	for _, spec := range g.Hosts {
		h, prefix, err := ParseHostSpec(spec)
		if err != nil {
			continue
		}
		if !strings.EqualFold(h, host) {
			continue
		}
		seenHost = true
		if matchPathPrefix(prefix, p) {
			return nil
		}
	}
	if seenHost {
		return &Denial{Code: CodePathNotAllowed, Scope: p,
			Hint: "path is outside the granted path prefixes"}
	}
	return &Denial{Code: CodeHostNotAllowed, Scope: host,
		Hint: "host is outside the granted host whitelist"}
}

// AuthorizeAPI is the generic-plane gate: token → kind → entry → method →
// lane → host → path. It never looks at a credential value: the upstream
// headers are resolved by the relay after this returns nil.
//
// host is the host the request would actually reach (the entry's upstream
// host, never something the lane chose); p is the cleaned request path.
func (c *Capability) AuthorizeAPI(now time.Time, entry, host, p, method, laneHeader string) *Denial {
	if d := c.active(now); d != nil {
		return d
	}
	if c.KindOrDefault() != KindAPI {
		return &Denial{Code: CodeEntryNotAllowed, Entry: entry, Op: apiMethod(method),
			Hint: "capability is not a generic header-injection capability"}
	}
	g := c.grant(entry)
	if g == nil {
		return &Denial{Code: CodeEntryNotAllowed, Entry: entry, Op: apiMethod(method),
			Hint: "entry is not in this capability"}
	}
	m := apiMethod(method)
	if !apiMethodAllowed(m) {
		return &Denial{Code: CodeMethodNotAllowed, Entry: entry, Op: m,
			Hint: "method is not a forwardable HTTP method"}
	}
	if !containsOp(g.Ops, m) {
		return &Denial{Code: CodeMethodNotAllowed, Entry: entry, Op: m,
			Hint: "method is not granted for this entry"}
	}
	// Lane binding is strict on this plane: an api capability is always issued
	// with a lane, and a request without the header is indistinguishable from
	// a stolen capability being replayed from somewhere else.
	if c.Lane != "" && !strings.EqualFold(strings.TrimSpace(laneHeader), c.Lane) {
		return &Denial{Code: CodeLaneMismatch, Entry: entry, Op: m, Scope: c.Lane,
			Hint: "capability is bound to a different lane"}
	}
	if d := hostPathAllowed(g, host, p); d != nil {
		d.Entry, d.Op = entry, m
		return d
	}
	return nil
}

// quotaDenial reports the first exhausted quota dimension, or nil. Requests
// and tokens are checked independently so the audit can say which one ran out.
func (c *Capability) quotaDenial(g *Grant) *Denial {
	if g.QuotaRequests > 0 && c.RequestsUsed+1 > g.QuotaRequests {
		return &Denial{Code: CodeQuotaExceeded, Entry: g.Entry, Op: OpChat,
			Scope: fmt.Sprintf("requests=%d/%d", c.RequestsUsed, g.QuotaRequests),
			Hint:  "request quota exhausted"}
	}
	if g.QuotaTokens > 0 && c.TokensUsed+c.TokensReserved >= g.QuotaTokens {
		return &Denial{Code: CodeQuotaExceeded, Entry: g.Entry, Op: OpChat,
			Scope: fmt.Sprintf("tokens=%d/%d", c.TokensUsed+c.TokensReserved, g.QuotaTokens),
			Hint:  "token quota exhausted"}
	}
	return nil
}

// remainingTokens is the unreserved token budget, or -1 when unlimited.
func (c *Capability) remainingTokens(g *Grant) int64 {
	if g.QuotaTokens <= 0 {
		return -1
	}
	left := g.QuotaTokens - c.TokensUsed - c.TokensReserved
	if left < 0 {
		return 0
	}
	return left
}

// DefaultGrants is the保守 default pre-authorization: read everything in the
// bound repo, write only lane branches (fix/*, feat/*), never
// integration refs, never force, never delete. The ref set comes from
// DefaultLaneRefAllow, the same single source normalizePolicy's git entry
// default and ValidateLaneRefSync use, so the three cannot drift apart.
func DefaultGrants(entry string) []Grant {
	return []Grant{{
		Entry:    entry,
		Ops:      []string{OpFetch, OpPush},
		RefAllow: DefaultLaneRefAllow(),
		RefDeny:  []string{"refs/heads/main", "refs/heads/master", "refs/heads/beta"},
		Force:    false,
		Delete:   false,
	}}
}

// newToken returns (plaintext, sha256hex). 32 bytes of entropy from crypto/rand.
func newToken() (string, string, error) { return newTokenWithPrefix(TokenPrefixGit) }

// randomID returns a 12-hex opaque correlation id that is independent of the
// token, so an audit row can never be used to confirm a guessed key.
func randomID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cred-broker: random id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// newTokenWithPrefix mints a token with the given plane prefix. Git
// capabilities use cbt_, AI virtual keys use cbk_; both are 32 bytes of
// crypto/rand and both are stored only as sha256.
func newTokenWithPrefix(prefix string) (string, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("cred-broker: token entropy: %w", err)
	}
	token := prefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:]), nil
}

// tokenSHA256 is the only thing derived from a plaintext token that the
// broker keeps: a lookup key that cannot be replayed.
func tokenSHA256(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
