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
	"strings"
	"time"
)

// AdminClient is the acp-remote side of the dispatch-time issuance wiring. It
// talks to the broker's 0600 unix socket only; no capability is ever minted
// over TCP. It issues, inspects, renews and revokes dispatch capabilities.
type AdminClient struct {
	socket string
	base   string // "http://unix" in production (transport dials the socket)
	hc     *http.Client
}

// NewAdminClient builds a client bound to one admin socket. An empty socket is
// rejected at call time so a default-off dispatch path never invents a default
// production endpoint.
func NewAdminClient(socket string) *AdminClient {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		// The socket is local; proxy inheritance would be a routing surprise.
		Proxy: nil,
	}
	return &AdminClient{socket: socket, base: "http://unix", hc: &http.Client{Transport: tr, Timeout: 5 * time.Second}}
}

// newAdminClientForURL is the test seam, mirroring newLeaseClientForURL: it
// points the client at an httptest server instead of a real unix socket.
func newAdminClientForURL(base string, hc *http.Client) *AdminClient {
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	return &AdminClient{socket: "test", base: strings.TrimRight(base, "/"), hc: hc}
}

func (c *AdminClient) endpoint(path string) string {
	base := c.base
	if base == "" {
		base = "http://unix"
	}
	return base + path
}

func (c *AdminClient) post(ctx context.Context, path string, in, out any) error {
	return c.request(ctx, http.MethodPost, path, "", in, out)
}

func (c *AdminClient) request(ctx context.Context, method, path, bearer string, in, out any) error {
	if c == nil || strings.TrimSpace(c.socket) == "" {
		return fmt.Errorf("cred-dispatch: admin socket is not configured")
	}
	// NewAdminClient has no error return, so the sun_path limit is enforced
	// here, at the dial site, rather than at construction.
	if err := checkUnixSocketPath(c.socket); err != nil {
		return fmt.Errorf("cred-dispatch: %w", err)
	}
	var payload io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("cred-dispatch: marshal request: %w", err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(path), payload)
	if err != nil {
		return fmt.Errorf("cred-dispatch: build request: %w", err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("cred-dispatch: admin socket: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		// Typed denial (same parser as LeaseClient): renew-too-soon arrives
		// here with its Retry-After header / retry_after_s field intact, so
		// renewLease can back off instead of surfacing an opaque string.
		if le := parseLeaseDenial(resp.StatusCode, resp.Header, body); le.Code != "" {
			return le
		}
		msg := strings.TrimSpace(Sanitize(string(body)))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return fmt.Errorf("cred-dispatch: admin status %d: %s", resp.StatusCode, msg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("cred-dispatch: decode admin response: %w", err)
	}
	return nil
}

// Issue mints one capability from the declaration. The returned handle owns
// the plaintext token and knows how to revoke or renew it.
func (c *AdminClient) Issue(ctx context.Context, spec DispatchSpec) (*DispatchHandle, error) {
	in, err := spec.Normalize()
	if err != nil {
		return nil, err
	}
	req := issueRequest{
		Kind: in.Kind, Trace: in.Trace, Session: in.Session, Lane: in.Lane,
		Backend: in.Backend, Lease: in.Lease, Repo: in.Repo,
		TTLSec: int(in.TTL / time.Second), MaxTTLS: int(in.MaxTTL / time.Second),
		Grants: in.Grants,
	}
	var resp issueResponse
	if err := c.post(ctx, "/v1/capability", req, &resp); err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Token) == "" {
		return nil, fmt.Errorf("cred-dispatch: admin returned an empty capability")
	}
	h := &DispatchHandle{
		Token: resp.Token, ID: resp.ID, Trace: in.Trace, Lane: resp.Lane,
		Backend: resp.Backend, Lease: resp.Lease, Repo: resp.Repo, Kind: resp.Kind,
		Grants: cloneGrants(in.Grants), ExpiresAt: resp.ExpiresAt, MaxExpiresAt: resp.MaxExpiry,
	}
	if err := h.CheckBinding(spec); err != nil {
		_ = c.revoke(resp.Token, "issue-binding-mismatch")
		return nil, err
	}
	h.revoke = func(reason string) error { return c.revoke(resp.Token, reason) }
	h.renew = func(ttl time.Duration) (Renewed, error) { return c.renew(ctx, resp.Token, ttl) }
	return h, nil
}

// LeaseBinding is the broker-recorded binding of one capability. It is read
// from /v1/capability/self, never inferred from a caller's request.
type LeaseBinding struct {
	Repo    string
	Lane    string
	Lease   string
	Backend string
	Kind    string
}

// ParentBinding reads the binding of a presented capability from the broker.
// The admin socket is the only transport; no token is minted or changed.
func (c *AdminClient) ParentBinding(ctx context.Context, token string) (LeaseBinding, error) {
	if strings.TrimSpace(token) == "" {
		return LeaseBinding{}, fmt.Errorf("cred-dispatch: parent lease token is required")
	}
	var resp capabilitySelfResponse
	if err := c.request(ctx, http.MethodGet, "/v1/capability/self", token, nil, &resp); err != nil {
		return LeaseBinding{}, err
	}
	return LeaseBinding{Repo: resp.Repo, Lane: resp.Lane, Lease: resp.Lease, Backend: resp.Backend, Kind: resp.Kind}, nil
}

// checkParentBinding proves that the parent capability is the credential
// lease the dispatch expects: same exact repository, same kind, and a lease
// that is actually bound. Lane is deliberately not compared: a child derive
// legitimately asks for a different lane.
func (b LeaseBinding) checkParentBinding(want capabilityBinding) error {
	if strings.TrimSpace(b.Lease) == "" {
		return &Denial{Code: CodeLeaseMismatch, Hint: "parent capability is not bound to a lease"}
	}
	if want.Kind != "" && b.Kind != want.Kind {
		return &Denial{Code: CodeLeaseScopeDenied, Hint: "parent capability kind does not match the declaration"}
	}
	if want.Repo != "" && !sameRepoBinding(b.Repo, want.Repo) {
		return &Denial{Code: CodeRepoNotAllowed, Hint: "parent capability is bound to a different repository"}
	}
	return nil
}

// DeriveFromLease builds the lane capability from an existing lease token.
// Only the same lane and unchanged scope can share the lease token. A child
// can only narrow the lease's grants and cannot extend its hard deadline.
//
// When the caller has not named the lease/backend, they are read from the
// parent capability itself (never from the scheduler's colab-lab lease, which
// is a different namespace). Explicit values are still checked against the
// parent before any derive request is sent.
func (c *AdminClient) DeriveFromLease(ctx context.Context, parentToken string, spec DispatchSpec) (*DispatchHandle, error) {
	if strings.TrimSpace(parentToken) == "" {
		return nil, fmt.Errorf("cred-dispatch: parent lease token is required")
	}
	if strings.TrimSpace(spec.Trace) == "" {
		return nil, fmt.Errorf("cred-dispatch: trace binding is required")
	}
	binding, err := spec.binding()
	if err != nil {
		return nil, err
	}
	resolved := spec
	if strings.TrimSpace(resolved.Lease) == "" || strings.TrimSpace(resolved.Backend) == "" || strings.TrimSpace(resolved.Lane) == "" {
		parent, perr := c.ParentBinding(ctx, parentToken)
		if perr != nil {
			return nil, fmt.Errorf("cred-dispatch: resolve parent lease binding: %w", perr)
		}
		if err := parent.checkParentBinding(binding); err != nil {
			return nil, err
		}
		if resolved.Lease != "" && resolved.Lease != parent.Lease {
			return nil, &Denial{Code: CodeLeaseMismatch, Hint: "capability is not bound to the admitted lease and backend"}
		}
		if resolved.Backend != "" && resolved.Backend != parent.Backend {
			return nil, &Denial{Code: CodeLeaseMismatch, Hint: "capability is not bound to the admitted lease and backend"}
		}
		resolved.Lease, resolved.Backend = parent.Lease, parent.Backend
		if strings.TrimSpace(resolved.Lane) == "" {
			resolved.Lane = parent.Lane
		}
	}
	if err := checkAdmittedBinding(resolved.Lease, resolved.Backend, resolved.Lane); err != nil {
		return nil, err
	}
	req := (DeriveSpec{
		Trace: resolved.Trace, Session: resolved.Session, Lane: resolved.Lane, Lease: resolved.Lease, Backend: resolved.Backend,
		Repo: resolved.Repo, Kind: binding.Kind, Grants: resolved.Grants, TTL: resolved.TTL,
	}).request(parentToken)
	var resp leaseDeriveResponse
	if err := c.post(ctx, "/v1/lease/derive", req, &resp); err != nil {
		return nil, err
	}
	h := &DispatchHandle{
		Token: resp.Token, ID: resp.ID, Trace: spec.Trace, Lane: resp.Lane,
		Backend: resp.Backend, Lease: resp.Lease, Repo: resp.Repo, Kind: resp.Kind,
		Grants: cloneGrants(spec.Grants), ExpiresAt: resp.ExpiresAt,
		MaxExpiresAt: resp.MaxExpiresAt, Shared: resp.Shared, DerivedFrom: resp.DerivedFrom,
	}
	if err = resp.validate(req); err == nil {
		err = h.CheckBinding(resolved)
	}
	if err != nil {
		if resp.ownsChild(parentToken) {
			_ = c.revoke(resp.Token, "derive-binding-mismatch")
		}
		return nil, err
	}
	if resp.Shared {
		// The lease token is not ours to revoke: the lease host still owns it.
		h.revoke = func(string) error { return nil }
	} else {
		h.revoke = func(reason string) error { return c.revoke(resp.Token, reason) }
	}
	// Lease-scoped tokens renew through the lease plane (rate-limited and
	// counted), never through the per-dispatch /v1/capability/renew path.
	h.renew = func(ttl time.Duration) (Renewed, error) {
		return c.renewLease(ctx, resp.Token, resp.Lease, resp.Lane, ttl)
	}
	return h, nil
}

// VerifyDispatch checks both local coordinates and the current broker record:
// a valid local expiry cannot detect revocation or lease end during handoff.
func (c *AdminClient) VerifyDispatch(ctx context.Context, h *DispatchHandle, spec DispatchSpec) error {
	if err := h.CheckBinding(spec); err != nil {
		return err
	}
	want, err := spec.binding()
	if err != nil {
		return err
	}
	var resp capabilitySelfResponse
	if err := c.request(ctx, http.MethodGet, "/v1/capability/self", h.Token, nil, &resp); err != nil {
		return err
	}
	if resp.ID != h.ID || resp.Status != StatusActive {
		return fmt.Errorf("cred-dispatch: broker did not verify the active capability")
	}
	got := capabilityBinding{Repo: resp.Repo, Lane: resp.Lane, Lease: resp.Lease, Backend: resp.Backend, Kind: resp.Kind}
	if err := got.check(want, false); err != nil {
		return err
	}
	return checkDispatchExpiry(resp.ExpiresAt, resp.MaxExpiresAt)
}

// maxLeaseRenewTooSoonRetries bounds how many broker-advertised too-soon
// waits renewLease absorbs internally before surfacing the typed refusal
// (which still carries RetryAfter for the caller to schedule around).
const maxLeaseRenewTooSoonRetries = 3

// renewLease renews a lease-scoped capability. A broker renew-too-soon
// refusal (429) is transient — the dispatch tick landed inside the broker's
// renew interval (restarted/duplicated watcher, a racing host one-shot, or
// clock skew) — so renewLease waits the broker-advertised retry_after
// (Retry-After header / retry_after_s field, parsed by post) and retries,
// without revoking anything, up to maxLeaseRenewTooSoonRetries times.
// Exhausted retries return the typed *LeaseClientError so the caller can
// check IsRenewTooSoon and keep the lease alive. Every other refusal
// (expired, revoked, mismatch, renewal cap, transport) is returned
// immediately and unchanged: the caller decides the fatal path.
func (c *AdminClient) renewLease(ctx context.Context, token, lease, lane string, ttl time.Duration) (Renewed, error) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	for attempt := 0; ; attempt++ {
		var out struct {
			ID         string    `json:"id"`
			ExpiresAt  time.Time `json:"expires_at"`
			RenewCount int       `json:"renew_count"`
		}
		err := c.post(ctx, "/v1/lease/renew", leaseRenewRequest{
			Token: token, Lease: lease, Lane: lane, TTLSec: int(ttl / time.Second),
		}, &out)
		if err == nil {
			return Renewed{ID: out.ID, ExpiresAt: out.ExpiresAt, RenewCount: out.RenewCount}, nil
		}
		if !IsRenewTooSoon(err) || attempt >= maxLeaseRenewTooSoonRetries {
			return Renewed{}, err
		}
		retry := RenewTooSoonRetryAfter(err)
		if retry <= 0 {
			retry = DefaultLeaseRenewInterval
		}
		const floor = 10 * time.Millisecond
		if retry < floor {
			retry = floor
		}
		wait := retry + 10*time.Millisecond
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Renewed{}, err
		case <-timer.C:
		}
	}
}

func (c *AdminClient) renew(ctx context.Context, token string, ttl time.Duration) (Renewed, error) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	var out struct {
		ID         string    `json:"id"`
		ExpiresAt  time.Time `json:"expires_at"`
		RenewCount int       `json:"renew_count"`
	}
	if err := c.post(ctx, "/v1/capability/renew", renewRequest{
		Token: token, TTLSec: int(ttl / time.Second),
	}, &out); err != nil {
		return Renewed{}, err
	}
	return Renewed{ID: out.ID, ExpiresAt: out.ExpiresAt, RenewCount: out.RenewCount}, nil
}

// Revoke is safe to call after a successful settle. A missing record means the
// token was already gone (expired/reaped), which is not an error for cleanup.
func (c *AdminClient) Revoke(token, reason string) error { return c.revoke(token, reason) }

func (c *AdminClient) revoke(token, reason string) error {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	// Revocation must not depend on the session context: acp-remote can be
	// cancelled the moment this runs, and a cancelled context would leave a
	// live capability behind.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := c.post(ctx, "/v1/capability/revoke", revokeRequest{
		Token: token, Reason: reason,
	}, nil)
	var le *LeaseClientError
	if err != nil && ((errors.As(err, &le) && le.Status == http.StatusNotFound) || strings.Contains(err.Error(), "admin status 404")) {
		return nil
	}
	return err
}
