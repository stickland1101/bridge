package credbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Stage6 lane-side client for the lease-bootstrap admin plane. It speaks to the
// broker's 0600 unix socket only; there is no TCP listener and no lane token on
// this plane. The lane host (the lease bootstrap script or an in-process
// wrapper) holds the client; the lane process itself only receives the
// capability token via the environment built by LaneEnvironment.
//
// Default off: constructing a client requires an existing socket file and the
// caller has to have passed LeaseBootstrapEnabled first.

// LeaseClient is a small JSON-over-unix-socket client for /v1/lease/*.
type LeaseClient struct {
	base   string // http://broker (transport dials the unix socket)
	socket string
	hc     *http.Client
}

// errLeaseSocketNotReady marks the short window between the broker binding the
// admin unix socket and chmodding it to 0600. Only WaitLeaseClient retries it;
// NewLeaseClient still refuses the socket so no caller can accept a loose mode.
var errLeaseSocketNotReady = errors.New("admin socket not ready")

// validateLeaseSocketPath rejects path errors that waiting cannot fix: empty,
// relative, or too long for sockaddr_un.sun_path.
func validateLeaseSocketPath(socket string) (string, error) {
	socket = strings.TrimSpace(socket)
	if socket == "" {
		return "", fmt.Errorf("cred-lease: admin socket path is required")
	}
	if !strings.HasPrefix(socket, "/") {
		return "", fmt.Errorf("cred-lease: admin socket must be an absolute path")
	}
	if err := checkUnixSocketPath(socket); err != nil {
		return "", fmt.Errorf("cred-lease: %w", err)
	}
	return socket, nil
}

// NewLeaseClient validates the socket path and builds a unix-socket client.
// A socket that is group/world accessible, a symlink or too permissive is
// refused: the admin plane is the only place capabilities are minted.
func NewLeaseClient(socket string) (*LeaseClient, error) {
	socket, err := validateLeaseSocketPath(socket)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(socket)
	if err != nil {
		return nil, fmt.Errorf("cred-lease: admin socket: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("cred-lease: admin socket must not be a symlink")
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return nil, fmt.Errorf("cred-lease: %s is not a unix socket", socket)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("cred-lease: admin socket mode %04o is not 0600: %w", perm, errLeaseSocketNotReady)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableCompression: true,
		MaxIdleConns:       1,
	}
	return &LeaseClient{base: "http://broker", socket: socket, hc: &http.Client{Transport: tr, Timeout: 15 * time.Second}}, nil
}

// WaitLeaseClient polls until the broker admin socket exists and is usable, or
// the timeout/context ends. It is for the container startup-order race: compose
// may start cred-lease while the broker is still opening its keystore and
// binding admin.sock. Only a missing socket and the bind->chmod window are
// retried; a symlink, regular file, permission error, bad path or bad mode that
// persists is returned immediately (fail-fast). timeout<=0 means no deadline
// (the caller's context still bounds the wait); callers that want the old
// fail-immediately behaviour do not call this at all.
func WaitLeaseClient(ctx context.Context, socket string, timeout, interval time.Duration) (*LeaseClient, error) {
	socket, err := validateLeaseSocketPath(socket)
	if err != nil {
		return nil, err
	}
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		client, err := NewLeaseClient(socket)
		if err == nil {
			return client, nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errLeaseSocketNotReady) {
			return nil, err
		}
		wait := interval
		if !deadline.IsZero() {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return nil, fmt.Errorf("cred-lease: admin socket not ready after %s: %w", timeout, err)
			}
			if remaining < wait {
				wait = remaining
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("cred-lease: waiting for admin socket: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

// newLeaseClientForURL is the test seam: the admin handler is exercised over
// an httptest server instead of a real unix socket.
func newLeaseClientForURL(base string, hc *http.Client) *LeaseClient {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &LeaseClient{base: strings.TrimRight(base, "/"), hc: hc}
}

// LeaseClientError is a non-2xx admin response. It carries the denial code, not
// a token and not a credential.
type LeaseClientError struct {
	Status  int
	Code    DenialCode
	Message string
	// RetryAfter is the broker-advertised wait before a retry can succeed.
	// It is set only for the transient 429 renew-too-soon refusal (parsed
	// from the Retry-After header / retry_after_s body field) and is zero
	// for every fatal refusal.
	RetryAfter time.Duration
}

func (e *LeaseClientError) Error() string {
	var s string
	if e.Code != "" && e.Message != "" {
		s = fmt.Sprintf("cred-lease: broker refused status=%d code=%s hint=%s", e.Status, e.Code, e.Message)
	} else if e.Code != "" {
		s = fmt.Sprintf("cred-lease: broker refused status=%d code=%s", e.Status, e.Code)
	} else {
		s = fmt.Sprintf("cred-lease: broker refused status=%d", e.Status)
	}
	if e.RetryAfter > 0 {
		s += fmt.Sprintf(" retry_after=%s", e.RetryAfter.Round(time.Millisecond))
	}
	return s
}

// IsRenewTooSoon reports whether err is the transient broker refusal
// (429 / renew-too-soon): the renewal arrived before the lease renew
// interval elapsed. It is retryable by waiting RetryAfter (or one renew
// interval) and trying again; it must never be treated as a dead lease.
// Every other refusal (expired, revoked, unknown token, lease/lane
// mismatch, renewal cap, transport error) is fatal and returns false.
func IsRenewTooSoon(err error) bool {
	var le *LeaseClientError
	return errors.As(err, &le) && le.Code == CodeRenewTooSoon
}

// RenewTooSoonRetryAfter returns the broker-advertised wait carried by a
// renew-too-soon refusal (0 when err is not such a refusal or the broker
// sent no hint). Dispatch-side callers (AdminClient.renewLease, the
// acp-remote renewal hook) use it to schedule their retry after the hint
// instead of treating the transient 429 as a dead lease.
func RenewTooSoonRetryAfter(err error) time.Duration {
	var le *LeaseClientError
	if errors.As(err, &le) {
		return le.RetryAfter
	}
	return 0
}

type leaseBootstrapRequest struct {
	Trace            string  `json:"trace"`
	Session          string  `json:"session,omitempty"`
	Lane             string  `json:"lane"`
	Backend          string  `json:"backend"`
	Lease            string  `json:"lease"`
	Repo             string  `json:"repo,omitempty"`
	Kind             string  `json:"kind,omitempty"`
	TTLSec           int     `json:"ttl_s,omitempty"`
	MaxTTLSec        int     `json:"max_ttl_s,omitempty"`
	RenewIntervalSec int     `json:"renew_interval_s,omitempty"`
	MaxRenews        int     `json:"max_renews,omitempty"`
	Grants           []Grant `json:"grants"`
}

type leaseBootstrapResponse struct {
	Token        string    `json:"token"`
	ID           string    `json:"id"`
	ExpiresAt    time.Time `json:"expires_at"`
	MaxExpiresAt time.Time `json:"max_expires_at"`
	capabilityBinding
	RenewIntervalSec int `json:"renew_interval_s"`
	MaxRenews        int `json:"max_renews"`
}

// LeaseSession is the lane host's handle on one bootstrapped capability. It
// holds the plaintext token in memory only; the caller writes the environment
// once and KeepAlive renews while the lease lives.
type LeaseSession struct {
	Client *LeaseClient
	Token  string
	Cap    *Capability
	TTL    time.Duration
	// mu serializes Renew so two goroutines sharing one session (a
	// heartbeat plus a one-shot caller) cannot race the broker or the
	// Cap fields Renew mutates.
	mu sync.Mutex
	// watcherID/watchEpoch are set only while KeepAlive owns the broker-side
	// watcher slot. Renew includes the epoch so a superseded watcher is refused
	// instead of consuming MaxRenews. Zero means an older broker without the
	// watch endpoint (legacy fallback).
	watcherID  string
	watchEpoch int64
}

// Bootstrap asks the broker for the lease capability.
func (c *LeaseClient) Bootstrap(ctx context.Context, spec LeaseSpec) (*LeaseSession, error) {
	s := spec.withDefaults()
	if err := s.Validate(nil); err != nil {
		return nil, err
	}
	req := leaseBootstrapRequest{
		Trace: s.Trace, Session: s.Session, Lane: s.Lane, Backend: s.Backend,
		Lease: s.Lease, Repo: s.Repo, Kind: s.Kind,
		TTLSec: int(s.TTL / time.Second), MaxTTLSec: int(s.MaxTTL / time.Second),
		RenewIntervalSec: int(s.RenewInterval / time.Second), MaxRenews: s.MaxRenews,
		Grants: cloneGrants(s.Grants),
	}
	var out leaseBootstrapResponse
	if err := c.post(ctx, "/v1/lease/bootstrap", req, &out); err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, fmt.Errorf("cred-lease: broker returned no token")
	}
	kind, _ := issueKind(s.Kind, s.Grants) // already validated
	if err := out.capabilityBinding.check(capabilityBinding{
		Repo: s.Repo, Lane: s.Lane, Lease: s.Lease, Backend: s.Backend, Kind: kind,
	}, false); err != nil {
		c.discardToken(out.Token, "bootstrap-binding-mismatch")
		return nil, err
	}
	cap := &Capability{
		ID: out.ID, TokenSHA256: tokenSHA256(out.Token), Kind: out.Kind,
		Trace: s.Trace, Session: s.Session, Lane: out.Lane, Backend: out.Backend,
		Lease: out.Lease, Repo: out.Repo, Grants: cloneGrants(s.Grants),
		IssuedAt: time.Now().UTC(), ExpiresAt: out.ExpiresAt, MaxExpiresAt: out.MaxExpiresAt,
		RenewIntervalS: out.RenewIntervalSec, MaxRenews: out.MaxRenews,
		Status: StatusActive, Audience: "lane",
	}
	return &LeaseSession{Client: c, Token: out.Token, Cap: cap, TTL: s.TTL}, nil
}

// Environment returns the BRIDGE_CRED_* pairs for the lane. Nothing else.
func (s *LeaseSession) Environment(brokerURL string) ([]string, error) {
	env, _, err := s.LeaseOutputs(brokerURL)
	return env, err
}

// LeaseOutputs returns a consistent snapshot of the lane environment and the
// capability token. Renew and token rotation mutate the session under mu, so
// the watcher uses this one snapshot when writing lane.env + lease.token.
func (s *LeaseSession) LeaseOutputs(brokerURL string) ([]string, string, error) {
	if s == nil {
		return nil, "", fmt.Errorf("cred-lease: session is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	env, err := LaneEnvironment(brokerURL, s.Token, s.Cap)
	if err != nil {
		return nil, "", err
	}
	return env, s.Token, nil
}

type leaseRenewRequest struct {
	Token      string `json:"token"`
	Lease      string `json:"lease"`
	Lane       string `json:"lane"`
	TTLSec     int    `json:"ttl_s,omitempty"`
	WatchEpoch int64  `json:"watch_epoch,omitempty"`
}

type leaseWatchRequest struct {
	Token  string `json:"token"`
	Lease  string `json:"lease"`
	Lane   string `json:"lane"`
	Owner  string `json:"owner"`
	Action string `json:"action"`
	Epoch  int64  `json:"epoch,omitempty"`
	TTLSec int    `json:"ttl_s,omitempty"`
}

type leaseWatchResponse struct {
	Epoch     int64     `json:"epoch"`
	ExpiresAt time.Time `json:"expires_at"`
	Released  bool      `json:"released,omitempty"`
}

type leaseRenewResponse struct {
	ID           string    `json:"id"`
	ExpiresAt    time.Time `json:"expires_at"`
	MaxExpiresAt time.Time `json:"max_expires_at"`
	RenewCount   int       `json:"renew_count"`
	MaxRenews    int       `json:"max_renews"`
	// Token is optional: a broker may rotate the capability on renewal. When
	// present the client adopts it and the watcher rewrites lane.env/token-out.
	Token string `json:"token,omitempty"`
}

// Renew slides the capability. A refusal (revoked, expired, wrong lease, too
// soon, count ceiling) comes back as *LeaseClientError and leaves the session
// as it was.
func (s *LeaseSession) Renew(ctx context.Context) error {
	if s == nil || s.Client == nil {
		return fmt.Errorf("cred-lease: session has no client")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out leaseRenewResponse
	err := s.Client.post(ctx, "/v1/lease/renew", leaseRenewRequest{
		Token: s.Token, Lease: s.Cap.Lease, Lane: s.Cap.Lane,
		TTLSec: int(s.TTL / time.Second), WatchEpoch: s.watchEpoch,
	}, &out)
	if err != nil {
		return err
	}
	s.Cap.ExpiresAt = out.ExpiresAt
	s.Cap.MaxExpiresAt = out.MaxExpiresAt
	s.Cap.RenewCount = out.RenewCount
	s.Cap.MaxRenews = out.MaxRenews
	if tok := strings.TrimSpace(out.Token); tok != "" && tok != s.Token {
		s.Token = tok
		s.Cap.TokenSHA256 = tokenSHA256(tok)
	}
	return nil
}

type leaseEndRequest struct {
	Lease  string `json:"lease"`
	Lane   string `json:"lane,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type leaseEndResponse struct {
	Revoked int `json:"revoked"`
}

// leaseDeriveRequest adds one lane to a lease. Grants may be omitted, in which
// case the child inherits the lease's grants unchanged.
type leaseDeriveRequest struct {
	Token   string  `json:"token"`
	Trace   string  `json:"trace,omitempty"`
	Session string  `json:"session,omitempty"`
	Lane    string  `json:"lane"`
	Lease   string  `json:"lease"`
	Backend string  `json:"backend"`
	Kind    string  `json:"kind,omitempty"`
	TTLSec  int     `json:"ttl_s,omitempty"`
	Repo    string  `json:"repo,omitempty"`
	Grants  []Grant `json:"grants,omitempty"`
}

func (s DeriveSpec) request(token string) leaseDeriveRequest {
	return leaseDeriveRequest{
		Token: token, Trace: strings.TrimSpace(s.Trace), Session: strings.TrimSpace(s.Session),
		Lane: strings.TrimSpace(s.Lane), Lease: strings.TrimSpace(s.Lease), Backend: strings.TrimSpace(s.Backend),
		Kind: strings.ToLower(strings.TrimSpace(s.Kind)), TTLSec: int(s.TTL / time.Second),
		Repo: strings.TrimSpace(s.Repo), Grants: s.Grants,
	}
}

type leaseDeriveResponse struct {
	Token        string    `json:"token"`
	ID           string    `json:"id"`
	ExpiresAt    time.Time `json:"expires_at"`
	MaxExpiresAt time.Time `json:"max_expires_at"`
	capabilityBinding
	RenewIntervalSec int    `json:"renew_interval_s"`
	MaxRenews        int    `json:"max_renews"`
	DerivedFrom      string `json:"derived_from,omitempty"`
	Shared           bool   `json:"shared"`
}

func (out leaseDeriveResponse) validate(req leaseDeriveRequest) error {
	if strings.TrimSpace(out.Token) == "" || out.Shared != (out.Token == req.Token) ||
		out.Shared != (out.DerivedFrom == "") || (out.Shared && len(req.Grants) > 0) {
		return fmt.Errorf("cred-lease: broker returned an inconsistent derived capability")
	}
	if err := checkAdmittedBinding(req.Lease, req.Backend, req.Lane); err != nil {
		return err
	}
	return out.capabilityBinding.check(capabilityBinding{
		Repo: req.Repo, Lane: req.Lane, Lease: req.Lease, Backend: req.Backend, Kind: req.Kind,
	}, true)
}

// ownsChild is deliberately conservative for a malformed response. Never
// revoke the supplied parent or a response that could be a shared token.
func (out leaseDeriveResponse) ownsChild(parent string) bool {
	token := strings.TrimSpace(out.Token)
	return !out.Shared && out.DerivedFrom != "" && token != "" && token != strings.TrimSpace(parent)
}

// End revokes every capability of the lease (the session's lane narrows the
// match). It is idempotent: ending a lease twice reports the second no-op.
func (s *LeaseSession) End(ctx context.Context, reason string) (int, error) {
	if s == nil || s.Client == nil {
		return 0, fmt.Errorf("cred-lease: session has no client")
	}
	return s.Client.EndLease(ctx, s.Cap.Lease, s.Cap.Lane, reason)
}

// RevokeToken revokes exactly one capability by its token (the broker's
// token form of /v1/capability/revoke). Unlike EndLease it cannot touch the
// lease's other capabilities, so a duplicate watcher can clean up the rival
// capability it just minted without killing the owner's.
func (c *LeaseClient) RevokeToken(ctx context.Context, token, reason string) error {
	if c == nil {
		return fmt.Errorf("cred-lease: client is required")
	}
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("cred-lease: token is required")
	}
	var out struct {
		Revoked int `json:"revoked"`
	}
	return c.post(ctx, "/v1/capability/revoke", struct {
		Token  string `json:"token"`
		Reason string `json:"reason,omitempty"`
	}{Token: token, Reason: reason}, &out)
}

func (c *LeaseClient) discardToken(token, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.RevokeToken(ctx, token, reason)
}

// EndLease revokes every capability of a lease without needing the session (or
// its token). It is what a supervisor calls when it sees a lease die: the
// call is idempotent, so a watchdog that fires twice reports revoked=0 the
// second time instead of failing.
func (c *LeaseClient) EndLease(ctx context.Context, lease, lane, reason string) (int, error) {
	if c == nil {
		return 0, fmt.Errorf("cred-lease: client is required")
	}
	lease = strings.TrimSpace(lease)
	if lease == "" {
		return 0, fmt.Errorf("cred-lease: lease binding is required")
	}
	var out leaseEndResponse
	if err := c.post(ctx, "/v1/lease/end", leaseEndRequest{
		Lease: lease, Lane: strings.TrimSpace(lane), Reason: reason,
	}, &out); err != nil {
		return 0, err
	}
	return out.Revoked, nil
}

// Derive asks the broker for the capability of one lane of an admitted lease.
// Only the same lane and unchanged scope can share the parent token. See
// LeaseIssuer.Derive for the narrowing rules.
func (c *LeaseClient) Derive(ctx context.Context, parentToken string, spec DeriveSpec) (*LeaseSession, bool, error) {
	if c == nil {
		return nil, false, fmt.Errorf("cred-lease: client is required")
	}
	if strings.TrimSpace(parentToken) == "" {
		return nil, false, fmt.Errorf("cred-lease: parent lease token is required")
	}
	req := spec.request(parentToken)
	if req.Kind == "" && len(req.Grants) > 0 {
		kind, err := issueKind("", req.Grants)
		if err != nil {
			return nil, false, err
		}
		req.Kind = kind
	}
	var out leaseDeriveResponse
	if err := c.post(ctx, "/v1/lease/derive", req, &out); err != nil {
		return nil, false, err
	}
	if err := out.validate(req); err != nil {
		if out.ownsChild(parentToken) {
			c.discardToken(out.Token, "derive-binding-mismatch")
		}
		return nil, false, err
	}
	cap := &Capability{
		ID: out.ID, TokenSHA256: tokenSHA256(out.Token), Kind: out.Kind,
		Trace: req.Trace, Session: req.Session, Lane: out.Lane, Backend: out.Backend,
		Lease: out.Lease, Repo: out.Repo, DerivedFrom: out.DerivedFrom,
		IssuedAt: time.Now().UTC(), ExpiresAt: out.ExpiresAt, MaxExpiresAt: out.MaxExpiresAt,
		RenewIntervalS: out.RenewIntervalSec, MaxRenews: out.MaxRenews,
		Status: StatusActive, Audience: "lane",
	}
	ttl := spec.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &LeaseSession{Client: c, Token: out.Token, Cap: cap, TTL: ttl}, out.Shared, nil
}

// KeepAlive renews every interval until ctx is done, then revokes the lease
// capability. It returns nil on a clean lease end; a fatal renewal refusal
// (expired, revoked, unknown token, mismatch, renewal cap) stops the loop,
// revokes the lease and is returned (the lease host must treat it as dead).
//
// A renew-too-soon refusal (429) is NOT fatal: the broker measures the
// interval from its own issuance/last-renew timestamps, so this watcher's
// ticker (started at process start, possibly by a restarted or duplicated
// container, possibly racing a one-shot host renew, possibly skewed by a
// few seconds of clock difference) can legitimately fire inside the
// broker's window. The watcher therefore backs off for the broker-advertised
// retry_after (falling back to the lease renew interval against an older
// broker) and retries, without revoking. If the lease expires while
// waiting, the next attempt fails with the true fatal code and the normal
// revoke path runs.
// keepAliveOwners tracks, per process, which lease watcher is running
// so a second KeepAlive for the same token/lease/lane in the same process
// refuses to start instead of racing the first: duplicate watchers each
// renew at their own cadence, overwrite the same env/token files, and burn
// the capability's MaxRenews budget to no purpose (and a duplicate that
// exits via ctx would End a lease the first watcher still owns).
// Cross-process duplicates on one host are refused by the credtools watch
// flock (see internal/credtools); cross-host/container duplicates cannot be
// seen here, but the broker's renew interval caps their combined successful
// renewals (too-soon refusals are not counted).
var keepAliveOwners = struct {
	sync.Mutex
	active map[string]struct{}
}{active: make(map[string]struct{})}

// ErrDuplicateLeaseWatcher marks the in-process single-flight refusal: another
// KeepAlive already owns this lease/lane, so the caller must not treat it as a
// dead lease (no renewal happened, no End was sent) and must not clean up the
// files the owning watcher still uses.
var ErrDuplicateLeaseWatcher = errors.New("duplicate lease watcher")

func leaseWatcherKey(s *LeaseSession) string {
	lease, lane, id := "", "", ""
	if s != nil && s.Cap != nil {
		lease, lane, id = s.Cap.Lease, s.Cap.Lane, s.Cap.ID
	}
	tok := ""
	if s != nil && strings.TrimSpace(s.Token) != "" {
		tok = tokenSHA256(s.Token)
	}
	// MaxRenews is a property of the lease capability, not of one handle:
	// two watchers that bootstrapped rival capabilities for the same
	// lease/lane still spend the same renewal budget. Key on that resource
	// so rivals are single-flighted too; a lane is separate because the
	// broker keeps one renewal budget per capability/lane. Fall back to the
	// handle identity when the lease is unknown.
	if lease != "" {
		return "lease|" + lease + "|" + lane
	}
	return "token|" + tok + "|" + lane + "|" + id
}

func claimLeaseWatcher(key string) bool {
	keepAliveOwners.Lock()
	defer keepAliveOwners.Unlock()
	if _, ok := keepAliveOwners.active[key]; ok {
		return false
	}
	keepAliveOwners.active[key] = struct{}{}
	return true
}

func releaseLeaseWatcher(key string) {
	keepAliveOwners.Lock()
	defer keepAliveOwners.Unlock()
	delete(keepAliveOwners.active, key)
}

// LeaseWatcherRunning reports whether an in-process KeepAlive already owns the
// watcher slot for this session's lease/lane. A caller that would otherwise
// write or remove the watcher's env/token files (cmd/cred-lease) checks this
// first; KeepAlive keeps the final say so a race still ends in the duplicate
// refusal rather than two renewers.
func LeaseWatcherRunning(s *LeaseSession) bool {
	key := leaseWatcherKey(s)
	keepAliveOwners.Lock()
	defer keepAliveOwners.Unlock()
	_, ok := keepAliveOwners.active[key]
	return ok
}

// IsLeaseWatcherSuperseded reports whether err is the broker refusal for a
// watcher whose slot epoch was taken over by another watcher after expiry.
// Such a watcher must stop without revoking: the new owner is keeping the
// lease alive.
func IsLeaseWatcherSuperseded(err error) bool {
	var le *LeaseClientError
	return errors.As(err, &le) && le.Code == CodeWatcherSuperseded
}

func (s *LeaseSession) leaseWatcherRetryAfter(err error) time.Duration {
	var le *LeaseClientError
	if errors.As(err, &le) {
		return le.RetryAfter
	}
	return 0
}

// claimBrokerWatcher registers this watcher with the broker's lease+lane slot.
// A 404/405 means an older broker without /v1/lease/watch: KeepAlive falls
// back to the legacy local-only guard so mixed deployments keep working.
func (s *LeaseSession) claimBrokerWatcher(ctx context.Context, interval time.Duration) (string, int64, error) {
	if s == nil || s.Client == nil || s.Cap == nil || s.Cap.Lease == "" || s.Cap.Lane == "" {
		return "", 0, nil
	}
	owner, err := randomID()
	if err != nil {
		return "", 0, err
	}
	owner = "w-" + owner
	ttl := 2 * interval
	if ttl < time.Second {
		ttl = time.Second
	}
	secs := int((ttl + time.Second - time.Nanosecond) / time.Second)
	if secs < 1 {
		secs = 1
	}
	var out leaseWatchResponse
	err = s.Client.post(ctx, "/v1/lease/watch", leaseWatchRequest{
		Token: s.Token, Lease: s.Cap.Lease, Lane: s.Cap.Lane,
		Owner: owner, Action: "claim", TTLSec: secs,
	}, &out)
	if err != nil {
		var le *LeaseClientError
		if errors.As(err, &le) {
			if le.Code == CodeDuplicateWatcher {
				return "", 0, fmt.Errorf("%w: %v", ErrDuplicateLeaseWatcher, err)
			}
			if le.Status == http.StatusNotFound || le.Status == http.StatusMethodNotAllowed {
				return "", 0, nil
			}
		}
		return "", 0, err
	}
	if out.Epoch <= 0 {
		return "", 0, fmt.Errorf("cred-lease: broker returned no watcher epoch")
	}
	s.mu.Lock()
	s.watcherID = owner
	s.watchEpoch = out.Epoch
	s.mu.Unlock()
	return owner, out.Epoch, nil
}

func (s *LeaseSession) releaseBrokerWatcher(owner string, epoch int64) {
	if s == nil || s.Client == nil || s.Cap == nil || owner == "" || epoch <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.Client.post(ctx, "/v1/lease/watch", leaseWatchRequest{
		Token: s.Token, Lease: s.Cap.Lease, Lane: s.Cap.Lane,
		Owner: owner, Action: "release", Epoch: epoch,
	}, nil)
	s.mu.Lock()
	if s.watcherID == owner && s.watchEpoch == epoch {
		s.watcherID = ""
		s.watchEpoch = 0
	}
	s.mu.Unlock()
}

func (s *LeaseSession) KeepAlive(ctx context.Context, interval time.Duration, logf func(string, ...any)) error {
	return s.KeepAliveWithRenew(ctx, interval, logf, nil)
}

// KeepAliveWithRenew is KeepAlive with an optional post-renew persistence hook.
// onRenew runs after every successful renewal (and is retried with backoff if
// it fails) so the lane env/token files always follow the session's updated
// expiry and rotated token. A persistence failure never revokes the lease and
// never blocks the next renewal tick: the watcher logs it explicitly and retries
// on a capped exponential backoff until it succeeds or the lease ends.
func (s *LeaseSession) KeepAliveWithRenew(ctx context.Context, interval time.Duration, logf func(string, ...any), onRenew func() error) error {
	return s.KeepAliveWithRenewAfterClaim(ctx, interval, logf, onRenew, nil)
}

// KeepAliveWithRenewAfterClaim is KeepAliveWithRenew with an onClaimed hook
// that runs only after this watcher owns both the in-process and broker-side
// watcher slots. A duplicate watcher returns ErrDuplicateLeaseWatcher before
// onClaimed runs, so the caller can defer replacing the env/token files until
// it knows it is the sole owner instead of clobbering the live watcher's
// copies and leaving a revoked rival token behind. If onClaimed returns an
// error the watcher slot is released and the error is returned; the caller
// owns any lease/end cleanup for that startup failure.
func (s *LeaseSession) KeepAliveWithRenewAfterClaim(ctx context.Context, interval time.Duration, logf func(string, ...any), onRenew func() error, onClaimed func() error) error {
	key := leaseWatcherKey(s)
	if !claimLeaseWatcher(key) {
		lease, lane := "", ""
		if s != nil && s.Cap != nil {
			lease, lane = s.Cap.Lease, s.Cap.Lane
		}
		if logf != nil {
			logf("cred-lease: duplicate watcher for lease=%s lane=%s already running in this process; refusing duplicate renewals (lease kept, MaxRenews protected)", lease, lane)
		}
		return fmt.Errorf("cred-lease: %w for lease %q lane %q: another watcher already owns it", ErrDuplicateLeaseWatcher, lease, lane)
	}
	defer releaseLeaseWatcher(key)
	if interval <= 0 {
		interval = DefaultLeaseRenewInterval
	}
	watcherID, watchEpoch, werr := s.claimBrokerWatcher(ctx, interval)
	if werr != nil {
		if errors.Is(werr, ErrDuplicateLeaseWatcher) {
			lease, lane := "", ""
			if s != nil && s.Cap != nil {
				lease, lane = s.Cap.Lease, s.Cap.Lane
			}
			retry := s.leaseWatcherRetryAfter(werr)
			if logf != nil {
				logf("cred-lease: duplicate watcher for lease=%s lane=%s already owns it on broker; retry_after=%s (lease kept, MaxRenews protected)", lease, lane, retry)
			}
			return fmt.Errorf("cred-lease: %w for lease %q lane %q: broker says another watcher already owns it (retry_after=%s)",
				ErrDuplicateLeaseWatcher, lease, lane, retry)
		}
		if logf != nil {
			logf("cred-lease: claim broker watcher slot failed: %v", werr)
		}
		return fmt.Errorf("cred-lease: claim watcher slot: %w", werr)
	}
	if watcherID != "" {
		defer s.releaseBrokerWatcher(watcherID, watchEpoch)
	}
	if onClaimed != nil {
		if err := onClaimed(); err != nil {
			return err
		}
	}
	nextRenew := time.Now().Add(interval)
	var (
		persistPending bool
		persistAt      time.Time
		persistBackoff time.Duration
	)
	for {
		if ctx.Err() != nil {
			// Lease end: revoke regardless of why the lease stopped. Use a
			// short detached context so a cancelled parent still reaches the
			// broker.
			endCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			n, err := s.End(endCtx, "lease-end")
			cancel()
			if err != nil {
				return fmt.Errorf("cred-lease: revoke at lease end: %w", err)
			}
			if logf != nil {
				logf("cred-lease: lease ended, revoked=%d", n)
			}
			return nil
		}
		wait := time.Until(nextRenew)
		if persistPending {
			if d := time.Until(persistAt); d < wait {
				wait = d
			}
		}
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			continue
		case <-timer.C:
		}
		now := time.Now()
		if persistPending && !now.Before(persistAt) {
			if err := onRenew(); err != nil {
				persistBackoff = nextPersistBackoff(persistBackoff)
				persistAt = time.Now().Add(persistBackoff)
				if logf != nil {
					logf("cred-lease: env writeback failed: %v (retrying in %s)", err, persistBackoff)
				}
			} else {
				persistPending = false
				persistBackoff = 0
				if logf != nil {
					logf("cred-lease: env writeback recovered")
				}
			}
		}
		if time.Now().Before(nextRenew) {
			continue
		}
		if err := s.Renew(ctx); err != nil {
			if ctx.Err() != nil {
				// Cancelled mid-renewal (lease end / shutdown): not a broker
				// refusal. Loop back so the ctx.Done branch performs the
				// normal lease-end revoke instead of a renewal-failure one.
				continue
			}
			if IsRenewTooSoon(err) {
				// Transient: back off and retry. Never revoke, never exit —
				// the capability is still valid (that is precisely why the
				// broker could measure elapsed time against it).
				retry := renewTooSoonRetryAfter(err, s, interval)
				if logf != nil {
					logf("cred-lease: renewal too soon, backing off retry_after=%s (lease kept): %v", retry, err)
				}
				nextRenew = time.Now().Add(retry)
				continue
			}
			if IsLeaseWatcherSuperseded(err) {
				lease, lane := "", ""
				if s != nil && s.Cap != nil {
					lease, lane = s.Cap.Lease, s.Cap.Lane
				}
				if logf != nil {
					logf("cred-lease: watcher superseded for lease=%s lane=%s; stopping without revoking (new owner active): %v", lease, lane, err)
				}
				return fmt.Errorf("cred-lease: %w for lease %q lane %q: watcher superseded", ErrDuplicateLeaseWatcher, lease, lane)
			}
			if logf != nil {
				logf("cred-lease: renewal refused: %v", err)
			}
			// The watcher is about to stop, so the lease has no keeper.
			// Revoke now instead of leaving the capability alive until
			// max_expires_at; end is idempotent and uses a detached
			// context so a refused renewal still reaches the broker.
			endCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			n, eerr := s.End(endCtx, "lease-renew-failed")
			cancel()
			if logf != nil {
				if eerr != nil {
					logf("cred-lease: revoke after renewal failure: %v", eerr)
				} else {
					logf("cred-lease: revoked after renewal failure, revoked=%d", n)
				}
			}
			return err
		}
		nextRenew = time.Now().Add(interval)
		if logf != nil {
			logf("cred-lease: renewed id=%s renew_count=%d expires_at=%s",
				s.Cap.ID, s.Cap.RenewCount, s.Cap.ExpiresAt.UTC().Format(time.RFC3339))
		}
		if onRenew != nil {
			hadPending := persistPending
			if err := onRenew(); err != nil {
				persistPending = true
				persistBackoff = nextPersistBackoff(persistBackoff)
				persistAt = time.Now().Add(persistBackoff)
				if logf != nil {
					logf("cred-lease: env writeback failed: %v (retrying in %s)", err, persistBackoff)
				}
			} else {
				persistPending = false
				persistBackoff = 0
				if hadPending && logf != nil {
					logf("cred-lease: env writeback recovered")
				}
			}
		}
	}
}

func nextPersistBackoff(current time.Duration) time.Duration {
	const (
		initial = 100 * time.Millisecond
		max     = 30 * time.Second
	)
	if current <= 0 {
		return initial
	}
	current *= 2
	if current > max {
		current = max
	}
	return current
}

// renewTooSoonRetryAfter picks the backoff before retrying a too-soon
// renewal: the broker-advertised retry_after when present, otherwise the
// lease's own renew interval (an older broker sends neither field),
// otherwise the watcher's tick interval. A small margin avoids landing
// exactly on the broker's boundary, and a floor keeps a misbehaving
// broker from turning the watcher into a spin loop. The result is not
// capped at the lease expiry: if the wait runs past expiry, the retry
// fails with the true fatal code and KeepAlive revokes as designed.
func renewTooSoonRetryAfter(err error, s *LeaseSession, interval time.Duration) time.Duration {
	retry := interval
	var le *LeaseClientError
	if errors.As(err, &le) && le.RetryAfter > 0 {
		retry = le.RetryAfter
	} else if s != nil && s.Cap != nil && s.Cap.RenewIntervalS > 0 {
		retry = time.Duration(s.Cap.RenewIntervalS) * time.Second
	}
	const floor = 10 * time.Millisecond
	if retry < floor {
		retry = floor
	}
	return retry + 10*time.Millisecond
}

// parseLeaseDenial turns a non-200 admin response into a *LeaseClientError,
// resolving the broker's retry hint from retry_after_s / retry_after body
// fields and, failing those, the Retry-After header. Shared by LeaseClient
// and AdminClient so the dispatch plane (renewLease) sees exactly the same
// typed refusal — code, hint and retry_after — as the watcher plane.
func parseLeaseDenial(status int, header http.Header, raw []byte) *LeaseClientError {
	le := &LeaseClientError{Status: status}
	var d struct {
		Code DenialCode `json:"code"`
		Hint string     `json:"hint"`
		// retry_after_s is the precise broker wait (fractional seconds);
		// retry_after is accepted as an alias.
		RetryAfterS *float64 `json:"retry_after_s"`
		RetryAfter  *float64 `json:"retry_after"`
	}
	if json.Unmarshal(raw, &d) == nil {
		le.Code = d.Code
		le.Message = Sanitize(shortLine(d.Hint, 120))
		if d.RetryAfterS != nil && *d.RetryAfterS > 0 {
			le.RetryAfter = time.Duration(*d.RetryAfterS * float64(time.Second))
		} else if d.RetryAfter != nil && *d.RetryAfter > 0 {
			le.RetryAfter = time.Duration(*d.RetryAfter * float64(time.Second))
		}
	}
	if le.RetryAfter <= 0 {
		if secs, err := time.ParseDuration(header.Get("Retry-After") + "s"); err == nil && secs > 0 {
			le.RetryAfter = secs
		}
	}
	if le.Code == "" {
		le.Message = Sanitize(shortLine(string(raw), 120))
	}
	return le
}

// post sends one JSON request and decodes the response. Error bodies are
// decoded as a denial ({code,...}) and never echoed verbatim into a log.
func (c *LeaseClient) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("cred-lease: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("cred-lease: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("cred-lease: %s: %w", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("cred-lease: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return parseLeaseDenial(resp.StatusCode, resp.Header, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("cred-lease: decode response: %w", err)
	}
	return nil
}

// shortLine returns the first non-empty line, trimmed to max bytes.
func shortLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > max {
		s = s[:max]
	}
	return strings.TrimSpace(s)
}

// ValidateBrokerURL is the tiny shared check used by the CLI before it hands
// the URL to the lane. It is exported so a lease bootstrap script can fail
// early instead of writing a bogus URL into the env file.
func ValidateBrokerURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("cred-lease: broker URL must be an http(s) URL")
	}
	return nil
}
