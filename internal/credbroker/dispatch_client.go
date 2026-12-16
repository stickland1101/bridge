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
// over TCP. The client is intentionally small: issue, renew, revoke.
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
	if c == nil || strings.TrimSpace(c.socket) == "" {
		return fmt.Errorf("cred-dispatch: admin socket is not configured")
	}
	// NewAdminClient has no error return, so the sun_path limit is enforced
	// here, at the dial site, rather than at construction.
	if err := checkUnixSocketPath(c.socket); err != nil {
		return fmt.Errorf("cred-dispatch: %w", err)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("cred-dispatch: marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(path), bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("cred-dispatch: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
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
	return c.issue(ctx, spec, false)
}

// IssueForPlacement uses the stricter Git policy and checks the binding
// actually returned by the broker, not metadata copied from the request.
func (c *AdminClient) IssueForPlacement(ctx context.Context, spec DispatchSpec) (*DispatchHandle, error) {
	return c.issue(ctx, spec, true)
}

func (c *AdminClient) issue(ctx context.Context, spec DispatchSpec, placement bool) (*DispatchHandle, error) {
	path := "/v1/capability"
	if placement {
		if err := spec.validatePlacement(false); err != nil {
			return nil, err
		}
		path = "/v1/capability/placement"
	}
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
	if err := c.post(ctx, path, req, &resp); err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Token) == "" {
		return nil, fmt.Errorf("cred-dispatch: admin returned an empty capability")
	}
	h := &DispatchHandle{
		Token: resp.Token, ID: resp.ID, Trace: in.Trace, Lane: in.Lane,
		Backend: in.Backend, Lease: in.Lease, Repo: resp.Repo,
		Grants: respGrants(in.Grants), ExpiresAt: resp.ExpiresAt, MaxExpiresAt: resp.MaxExpiry,
	}
	h.revoke = func(reason string) error { return c.revoke(resp.Token, reason) }
	h.renew = func(ttl time.Duration) (Renewed, error) { return c.renew(ctx, resp.Token, ttl) }
	if placement {
		h.Lane, h.Lease, h.Backend = resp.Lane, resp.Lease, resp.Backend
		return verifyPlacement(h, spec)
	}
	return h, nil
}

func respGrants(in []Grant) []Grant {
	out := make([]Grant, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Ops = append([]string(nil), in[i].Ops...)
		out[i].RefAllow = append([]string(nil), in[i].RefAllow...)
		out[i].RefDeny = append([]string(nil), in[i].RefDeny...)
		out[i].Models = append([]string(nil), in[i].Models...)
		out[i].Hosts = append([]string(nil), in[i].Hosts...)
	}
	return out
}

// DeriveFromLease builds the lane capability from an existing lease token.
// The lease's own lane shares the lease token (no new record, and settling does
// not revoke the lease); any other lane gets a child bound to the same lease
// whose grants may only narrow the lease's and whose hard deadline is the
// lease's. Empty grants inherit the lease's grants unchanged.
func (c *AdminClient) DeriveFromLease(ctx context.Context, parentToken string, spec DispatchSpec) (*DispatchHandle, error) {
	return c.deriveFromLease(ctx, parentToken, spec, false)
}

// DeriveForPlacement always mints a new exact-repo Git capability for the
// selected destination. The parent only authorizes that repo and bounds the
// grants and lifetime; a migration must not inherit the parent's lease ID.
func (c *AdminClient) DeriveForPlacement(ctx context.Context, parentToken string, spec DispatchSpec) (*DispatchHandle, error) {
	return c.deriveFromLease(ctx, parentToken, spec, true)
}

func (c *AdminClient) deriveFromLease(ctx context.Context, parentToken string, spec DispatchSpec, placement bool) (*DispatchHandle, error) {
	if strings.TrimSpace(parentToken) == "" {
		return nil, fmt.Errorf("cred-dispatch: parent lease token is required")
	}
	if strings.TrimSpace(spec.Trace) == "" {
		return nil, fmt.Errorf("cred-dispatch: trace binding is required")
	}
	if strings.TrimSpace(spec.Lane) == "" {
		return nil, fmt.Errorf("cred-dispatch: lane binding is required")
	}
	req := leaseDeriveRequest{Token: parentToken, Trace: spec.Trace, Session: spec.Session, Lane: spec.Lane,
		TTLSec: int(spec.TTL / time.Second), Repo: strings.TrimSpace(spec.Repo), Grants: spec.Grants}
	path := "/v1/lease/derive"
	if placement {
		if err := validatePlacementBinding(spec); err != nil {
			return nil, err
		}
		if len(spec.Grants) != 0 {
			if err := spec.validatePlacement(true); err != nil {
				return nil, err
			}
		}
		path = "/v1/lease/placement"
		req.Backend, req.Lease, req.MaxTTLS = spec.Backend, spec.Lease, int(spec.MaxTTL/time.Second)
	}
	var resp leaseDeriveResponse
	if err := c.post(ctx, path, req, &resp); err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Token) == "" {
		return nil, fmt.Errorf("cred-dispatch: admin returned an empty capability")
	}
	h := &DispatchHandle{
		Token: resp.Token, ID: resp.ID, Trace: spec.Trace, Lane: resp.Lane,
		Backend: resp.Backend, Lease: resp.Lease, Repo: resp.Repo,
		Grants: respGrants(spec.Grants), ExpiresAt: resp.ExpiresAt,
		MaxExpiresAt: resp.MaxExpiresAt, Shared: resp.Shared, DerivedFrom: resp.DerivedFrom,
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
	if placement {
		h.Grants = respGrants(resp.Grants)
		return verifyPlacement(h, spec)
	}
	return h, nil
}

func verifyPlacement(h *DispatchHandle, spec DispatchSpec) (*DispatchHandle, error) {
	if !h.Shared && h.ID != "" && !h.ExpiresAt.IsZero() && !h.MaxExpiresAt.Before(h.ExpiresAt) &&
		h.Lane == spec.Lane && h.Lease == spec.Lease && h.Backend == spec.Backend && sameRepoBinding(h.Repo, spec.Repo) {
		return h, nil
	}
	err := fmt.Errorf("cred-placement: broker returned a capability that does not match the requested placement")
	if cancelErr := h.Cancel("placement-binding-mismatch"); cancelErr != nil {
		err = errors.Join(err, cancelErr)
	}
	return nil, err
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
