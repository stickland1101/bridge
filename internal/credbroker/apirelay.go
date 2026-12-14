package credbroker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// Stage3 generic-plane limits. The request body is buffered because a body the
// broker cannot inspect is not forwarded blind (same rule as the git and AI
// relays); the response is buffered so a single response cannot stream past the
// cap after the status line has already been written.
const (
	maxAPIBody      = 8 << 20
	maxAPIResponse  = 32 << 20
	maxAPIRedirects = 2
)

// apiForwardedHeaders are the only lane headers copied to the upstream. The
// lane's Authorization / Cookie / X-Bridge-* headers are deliberately absent:
// on this plane the lane authenticates to the *broker* with them, and the
// upstream only ever sees the credential the broker injects.
var apiForwardedHeaders = []string{
	"Content-Type", "Accept", "Accept-Language", "Idempotency-Key", "X-Request-Id",
}

// apiRedirectKey carries the per-request redirect policy through the request
// context. The http.Client is shared, so the "which hosts may a redirect point
// at" decision has to travel with the request.
type apiRedirectKey struct{}

// APIRelay is the Stage3 data plane: /v1/api/<entry>/<path>. A lane presents a
// cba_ capability; the broker verifies (entry, method, lane, host, path
// prefix, expiry, revocation), then forwards the request to the entry's fixed
// upstream with the upstream's own authentication headers injected. The lane's
// credential-shaped headers are stripped, the capability never leaves the
// broker, and the response is scrubbed of Set-Cookie/WWW-Authenticate before it
// goes back.
type APIRelay struct {
	store   *Store
	audit   *AuditLog
	entries map[string]Entry
	client  *http.Client
	secrets secretResolverSlot
}

// SetSecretResolver attaches the encrypted keyring.
func (a *APIRelay) SetSecretResolver(r SecretResolver) { a.secrets.Set(r) }

// NewAPIRelay builds the generic relay. The transport does not inherit
// HTTP_PROXY (the broker is the egress point) and refuses link-local /
// metadata destinations at dial time, so a DNS answer cannot redirect the
// broker into the instance metadata service.
func NewAPIRelay(store *Store, audit *AuditLog, entries map[string]Entry) *APIRelay {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if err := checkDialTarget(address); err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, address)
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   4,
	}
	return &APIRelay{
		store:   store,
		audit:   audit,
		entries: entries,
		client: &http.Client{
			Transport: tr,
			// A redirect is followed only when the target stays inside the
			// same grant (host + path prefix). Anything else is handed back to
			// the lane as a 3xx: the broker never walks the lane into a host it
			// did not authorize, and never carries the injected credential
			// off-whitelist.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > maxAPIRedirects {
					return http.ErrUseLastResponse
				}
				policy, _ := req.Context().Value(apiRedirectKey{}).(func(*url.URL) bool)
				if policy == nil || !policy(req.URL) {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
	}
}

// checkDialTarget refuses to connect to link-local / metadata addresses after
// DNS resolution, which is the one destination class that must never be
// reachable from a credential-injecting proxy.
func checkDialTarget(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("cred-broker: cannot inspect dial target")
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return nil
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("cred-broker: dial to link-local/metadata address refused")
	}
	return nil
}

// apiRoute is /v1/api/<entry>/<path>. The path the grant is judged against and
// the path that is forwarded are the same cleaned upstream path (entry base
// path + lane path), so the whitelist can never be satisfied by one path and
// the request delivered to another.
type apiRoute struct {
	entryName string
	entry     Entry
	upstream  *url.URL
	host      string // entry upstream host[:port], never lane-controlled
	path      string // cleaned upstream path
	rawQuery  string
	method    string
}

func (a *APIRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt, d := a.route(r)
	if d != nil {
		a.deny(w, nil, d, r)
		return
	}
	token := apiTokenFromRequest(r)
	lane := r.Header.Get("X-Bridge-Lane")

	cap, d := a.store.AuthorizeAPI(token, rt.entryName, rt.host, rt.path, rt.method, lane)
	if d != nil {
		a.deny(w, cap, d, r)
		return
	}

	// Allow is written before the upstream call (fail-closed): a credential
	// use that cannot be accounted for must not happen.
	if d := a.auditAllow(cap, rt); d != nil {
		a.deny(w, cap, d, r)
		return
	}

	body, d := readAPIBody(r)
	if d != nil {
		d.Entry, d.Op = rt.entryName, rt.method
		a.deny(w, cap, d, r)
		return
	}

	req, secrets, err := a.upstreamRequest(r, rt, body, cap)
	if err != nil {
		// The error text never carries a secret; only the entry name.
		a.deny(w, cap, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.method,
			Hint: "upstream credential unavailable"}, r)
		return
	}
	for _, s := range secrets {
		a.audit.AddSecret(s)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		a.deny(w, cap, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.method,
			Hint: "upstream request failed"}, r)
		return
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse+1))
	if err != nil || len(raw) > maxAPIResponse {
		a.deny(w, cap, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.method,
			Hint: "upstream response unreadable or too large"}, r)
		return
	}
	copyAPIResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(raw)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

// route splits /v1/api/<entry>/<tail>. The entry may be escaped (api%2Fmock) or
// span several segments (api/mock), so the longest configured prefix wins —
// same rule as the git and AI planes.
func (a *APIRelay) route(r *http.Request) (*apiRoute, *Denial) {
	esc := r.URL.EscapedPath()
	if !strings.HasPrefix(esc, "/v1/api/") {
		return nil, &Denial{Code: CodeBadRequest, Hint: "unknown route"}
	}
	segs := strings.Split(strings.TrimPrefix(esc, "/v1/api/"), "/")
	name, entry, used := "", Entry{}, 0
	for i := len(segs); i >= 1; i-- {
		cand, err := url.PathUnescape(strings.Join(segs[:i], "/"))
		if err != nil {
			continue
		}
		if e, ok := a.entries[cand]; ok {
			name, entry, used = cand, e, i
			break
		}
	}
	if name == "" {
		return nil, &Denial{Code: CodeBadRequest, Hint: "unknown entry"}
	}
	if entry.KindOrDefault() != KindAPI {
		// A git or AI entry must never be reachable through the generic plane:
		// its credential would be injected into a request whose path the lane
		// controls.
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "entry is not a generic api entry"}
	}
	tail, err := url.PathUnescape(strings.Join(segs[used:], "/"))
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "malformed path"}
	}
	u, err := url.Parse(entry.Upstream)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, &Denial{Code: "upstream-error", Entry: name, Hint: "entry upstream is not a valid URL"}
	}
	base := strings.TrimSuffix(u.Path, "/")
	clean := path.Clean(base + "/" + strings.TrimPrefix(tail, "/"))
	return &apiRoute{
		entryName: name,
		entry:     entry,
		upstream:  u,
		host:      strings.ToLower(u.Host),
		path:      clean,
		rawQuery:  r.URL.RawQuery,
		method:    apiMethod(r.Method),
	}, nil
}

// upstreamRequest builds the outbound call: fixed upstream host + the judged
// path, protocol headers copied from an allowlist, upstream credentials
// injected from the entry's header spec. The lane's Authorization/Cookie never
// appear here.
func (a *APIRelay) upstreamRequest(r *http.Request, rt *apiRoute, body []byte, cap *Capability) (*http.Request, []string, error) {
	headers, secrets, err := rt.entry.ResolveHeadersWith(r.Context(), a.secrets.Get())
	if err != nil {
		return nil, nil, err
	}
	target := *rt.upstream
	target.User = nil
	target.Path = rt.path
	target.RawPath = ""
	target.RawQuery = rt.rawQuery
	target.Fragment = ""
	target.RawFragment = ""

	ctx := context.WithValue(r.Context(), apiRedirectKey{}, redirectPolicy(cap, rt.entryName))

	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, rt.method, target.String(), rd)
	if err != nil {
		return nil, nil, err
	}
	for _, h := range apiForwardedHeaders {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	req.Header.Set("User-Agent", "cred-broker-stage3")
	for _, h := range headers {
		// Header values carry the upstream secret; they are set last so a
		// copied header can never shadow an injected one.
		req.Header.Set(h.Name, h.Value)
	}
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}
	return req, secrets, nil
}

// redirectPolicy is the predicate the shared client applies to a redirect
// target: the target must stay inside the same grant (host + path prefix).
// A redirect that leaves the whitelist is not followed; the 3xx is returned to
// the lane unchanged, so the injected credential never travels to an
// unauthorized host.
func redirectPolicy(cap *Capability, entry string) func(*url.URL) bool {
	return func(u *url.URL) bool {
		if u.Host == "" || u.User != nil {
			return false
		}
		g := cap.grant(entry)
		if g == nil {
			return false
		}
		p := path.Clean("/" + strings.TrimPrefix(u.Path, "/"))
		return hostPathAllowed(g, strings.ToLower(u.Host), p) == nil
	}
}

// apiTokenFromRequest accepts the shapes a generic HTTP client can produce.
// The prefix check keeps a lane from accidentally presenting an upstream key as
// its capability: only cba_ is considered.
func apiTokenFromRequest(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		switch {
		case len(auth) > 7 && strings.EqualFold(auth[:7], "bearer "):
			return strings.TrimSpace(auth[7:])
		case len(auth) > 5 && strings.EqualFold(auth[:5], "basic"):
			if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(auth[5:])); err == nil {
				s := string(raw)
				if i := strings.IndexByte(s, ':'); i >= 0 {
					if pw := strings.TrimSpace(s[i+1:]); strings.HasPrefix(pw, TokenPrefixAPI) {
						return pw
					}
				}
			}
		}
	}
	if k := strings.TrimSpace(r.Header.Get("X-Api-Key")); k != "" && strings.HasPrefix(k, TokenPrefixAPI) {
		return k
	}
	return ""
}

func readAPIBody(r *http.Request) ([]byte, *Denial) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAPIBody+1))
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Hint: "cannot read request body"}
	}
	if len(raw) > maxAPIBody {
		return nil, &Denial{Code: CodeBadRequest, Hint: "request body exceeds the generic-plane buffer limit"}
	}
	return raw, nil
}

// auditAllow writes the use.api row before the upstream call. The row carries
// only lane/entry/method/host/path/result — never a header value, never the
// capability, never a token-derived fingerprint.
func (a *APIRelay) auditAllow(cap *Capability, rt *apiRoute) *Denial {
	ev := eventFor(cap)
	ev.Event = "use.api"
	ev.Kind = KindAPI
	ev.Entry = rt.entryName
	ev.Op = rt.method
	ev.Scope = rt.path
	ev.Decision = "allow"
	ev.Result = "ok"
	ev.Detail = "host=" + rt.host + " path=" + rt.path
	if err := a.audit.Write(ev); err != nil {
		return &Denial{Code: CodeAuditDown, Entry: rt.entryName, Op: rt.method,
			Hint: "audit log unavailable; refusing the request"}
	}
	return nil
}

func (a *APIRelay) deny(w http.ResponseWriter, cap *Capability, d *Denial, r *http.Request) {
	ev := eventFor(cap)
	ev.Event = "deny"
	ev.Kind = KindAPI
	ev.Entry = d.Entry
	ev.Op = d.Op
	ev.Scope = d.Scope
	ev.Decision = "deny"
	ev.Result = "denied"
	ev.Code = string(d.Code)
	// Path only: the query string can carry lane data and is never audited.
	ev.Detail = "method=" + r.Method + " path=" + path.Clean("/"+r.URL.Path)
	// An audit failure must not turn a denial into an allow; the denial is
	// still returned, the missing row is the operator's signal.
	_ = a.audit.Write(ev)
	writeAPIError(w, statusForAPI(d.Code), d)
}

func statusForAPI(code DenialCode) int {
	switch code {
	case CodeTokenMissing, CodeTokenInvalid, CodeTokenExpired, CodeTokenRevoked:
		return http.StatusUnauthorized
	case CodeBadRequest:
		return http.StatusBadRequest
	case CodeAuditDown, "upstream-error":
		return http.StatusBadGateway
	default:
		return http.StatusForbidden
	}
}

// writeAPIError emits the same small JSON refusal shape as the git plane, so a
// lane that already parses `code`/`hint` needs no new client.
func writeAPIError(w http.ResponseWriter, status int, d *Denial) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code": string(d.Code), "entry": d.Entry, "op": d.Op,
		"scope": d.Scope, "hint": d.Hint,
	})
}

// copyAPIResponseHeaders copies the upstream response back minus everything
// that could hand the lane a credential or a transport-control header: the
// upstream's own Set-Cookie and auth challenges stay inside the broker.
func copyAPIResponseHeaders(dst, src http.Header) {
	for k, vs := range src {
		switch strings.ToLower(k) {
		case "set-cookie", "www-authenticate", "proxy-authenticate", "cookie",
			"authorization", "x-api-key", "api-key", "x-auth-token",
			"connection", "keep-alive", "transfer-encoding", "content-length",
			"trailer", "upgrade", "proxy-connection":
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}
