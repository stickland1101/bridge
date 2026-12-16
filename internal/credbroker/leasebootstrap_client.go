package credbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// NewLeaseClient validates the socket path and builds a unix-socket client.
// A socket that is group/world accessible, a symlink or too permissive is
// refused: the admin plane is the only place capabilities are minted.
func NewLeaseClient(socket string) (*LeaseClient, error) {
	socket = strings.TrimSpace(socket)
	if socket == "" {
		return nil, fmt.Errorf("cred-lease: admin socket path is required")
	}
	if !strings.HasPrefix(socket, "/") {
		return nil, fmt.Errorf("cred-lease: admin socket must be an absolute path")
	}
	if err := checkUnixSocketPath(socket); err != nil {
		return nil, fmt.Errorf("cred-lease: %w", err)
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
		return nil, fmt.Errorf("cred-lease: admin socket mode %04o is not 0600", perm)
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
	Token            string    `json:"token"`
	ID               string    `json:"id"`
	ExpiresAt        time.Time `json:"expires_at"`
	MaxExpiresAt     time.Time `json:"max_expires_at"`
	Repo             string    `json:"repo"`
	Lane             string    `json:"lane"`
	Lease            string    `json:"lease"`
	Kind             string    `json:"kind"`
	RenewIntervalSec int       `json:"renew_interval_s"`
	MaxRenews        int       `json:"max_renews"`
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
	cap := &Capability{
		ID: out.ID, TokenSHA256: tokenSHA256(out.Token), Kind: out.Kind,
		Trace: s.Trace, Session: s.Session, Lane: out.Lane, Backend: s.Backend,
		Lease: out.Lease, Repo: out.Repo, Grants: cloneGrants(s.Grants),
		IssuedAt: time.Now().UTC(), ExpiresAt: out.ExpiresAt, MaxExpiresAt: out.MaxExpiresAt,
		RenewIntervalS: out.RenewIntervalSec, MaxRenews: out.MaxRenews,
		Status: StatusActive, Audience: "lane",
	}
	return &LeaseSession{Client: c, Token: out.Token, Cap: cap, TTL: s.TTL}, nil
}

// Environment returns the BRIDGE_CRED_* pairs for the lane. Nothing else.
func (s *LeaseSession) Environment(brokerURL string) ([]string, error) {
	return LaneEnvironment(brokerURL, s.Token, s.Cap)
}

type leaseRenewRequest struct {
	Token  string `json:"token"`
	Lease  string `json:"lease"`
	Lane   string `json:"lane"`
	TTLSec int    `json:"ttl_s,omitempty"`
}

type leaseRenewResponse struct {
	ID           string    `json:"id"`
	ExpiresAt    time.Time `json:"expires_at"`
	MaxExpiresAt time.Time `json:"max_expires_at"`
	RenewCount   int       `json:"renew_count"`
	MaxRenews    int       `json:"max_renews"`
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
		TTLSec: int(s.TTL / time.Second),
	}, &out)
	if err != nil {
		return err
	}
	s.Cap.ExpiresAt = out.ExpiresAt
	s.Cap.MaxExpiresAt = out.MaxExpiresAt
	s.Cap.RenewCount = out.RenewCount
	s.Cap.MaxRenews = out.MaxRenews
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
	TTLSec  int     `json:"ttl_s,omitempty"`
	Repo    string  `json:"repo,omitempty"`
	Grants  []Grant `json:"grants,omitempty"`
	// Only /v1/lease/placement accepts destination coordinates.
	Backend string `json:"backend,omitempty"`
	Lease   string `json:"lease,omitempty"`
	MaxTTLS int    `json:"max_ttl_s,omitempty"`
}

type leaseDeriveResponse struct {
	Token            string    `json:"token"`
	ID               string    `json:"id"`
	ExpiresAt        time.Time `json:"expires_at"`
	MaxExpiresAt     time.Time `json:"max_expires_at"`
	Repo             string    `json:"repo"`
	Lane             string    `json:"lane"`
	Lease            string    `json:"lease"`
	Backend          string    `json:"backend"`
	Kind             string    `json:"kind"`
	RenewIntervalSec int       `json:"renew_interval_s"`
	MaxRenews        int       `json:"max_renews"`
	DerivedFrom      string    `json:"derived_from,omitempty"`
	Shared           bool      `json:"shared"`
	Grants           []Grant   `json:"grants,omitempty"`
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

// Derive asks the broker for the capability of one more lane of a lease. lane
// equal to the parent's lane returns the parent token itself (shared=true);
// any other lane gets a child bound to the same lease (shared=false). See
// LeaseIssuer.Derive for the narrowing rules.
func (c *LeaseClient) Derive(ctx context.Context, parentToken string, spec DeriveSpec) (*LeaseSession, bool, error) {
	if c == nil {
		return nil, false, fmt.Errorf("cred-lease: client is required")
	}
	if strings.TrimSpace(parentToken) == "" {
		return nil, false, fmt.Errorf("cred-lease: parent lease token is required")
	}
	req := leaseDeriveRequest{
		Token: parentToken, Trace: strings.TrimSpace(spec.Trace),
		Session: strings.TrimSpace(spec.Session), Lane: strings.TrimSpace(spec.Lane),
		TTLSec: int(spec.TTL / time.Second), Repo: strings.TrimSpace(spec.Repo),
		Grants: cloneGrants(spec.Grants),
	}
	var out leaseDeriveResponse
	if err := c.post(ctx, "/v1/lease/derive", req, &out); err != nil {
		return nil, false, err
	}
	if out.Token == "" {
		return nil, false, fmt.Errorf("cred-lease: broker returned no token")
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

func (s *LeaseSession) KeepAlive(ctx context.Context, interval time.Duration, logf func(string, ...any)) error {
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
	delay := interval
	for {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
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
		case <-timer.C:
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
				delay = retry
				continue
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
		delay = interval
		if logf != nil {
			logf("cred-lease: renewed id=%s renew_count=%d expires_at=%s",
				s.Cap.ID, s.Cap.RenewCount, s.Cap.ExpiresAt.UTC().Format(time.RFC3339))
		}
	}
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
