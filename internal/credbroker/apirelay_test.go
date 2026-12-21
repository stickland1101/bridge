package credbroker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// test upstream: a generic authenticated API, standing in for e.g. Stripe
// ---------------------------------------------------------------------------

// Placeholders only. They deliberately carry recognisable shapes so the audit
// leak assertions prove that a forwarded credential never reaches the log.
const (
	apiAuthPlaceholder   = "stage3-auth-placeholder-0001"
	apiKeyPlaceholder    = "stage3-key-placeholder-0002"
	apiCookiePlaceholder = "stage3-cookie-placeholder-0003"
)

type capturedReq struct {
	Method  string
	Path    string
	Query   string
	Body    string
	Headers http.Header
}

// mockAPIUpstream is the broker-side "real" credential holder. It refuses any
// request that does not carry the injected headers and records exactly what the
// broker forwarded, so a test can prove the lane's own credential-shaped
// headers never made it upstream.
type mockAPIUpstream struct {
	t    *testing.T
	srv  *httptest.Server
	hits int64

	mu   sync.Mutex
	reqs []capturedReq
}

func newMockAPIUpstream(t *testing.T) *mockAPIUpstream {
	t.Helper()
	m := &mockAPIUpstream{t: t}
	mux := http.NewServeMux()
	handle := func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&m.hits, 1)
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.reqs = append(m.reqs, capturedReq{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			Body: string(body), Headers: r.Header.Clone(),
		})
		m.mu.Unlock()

		if r.Header.Get("Authorization") != "Bearer "+apiAuthPlaceholder ||
			r.Header.Get("X-Api-Key") != apiKeyPlaceholder ||
			r.Header.Get("Cookie") != "session="+apiCookiePlaceholder {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad-upstream-credentials"}`))
			return
		}
		if r.URL.Path == "/v1/redirect" {
			// A relative redirect keeps host+path inside the grant.
			w.Header().Set("Location", "/v1/ok")
			w.WriteHeader(http.StatusFound)
			return
		}
		// Response-side headers that must never reach the lane.
		w.Header().Set("Set-Cookie", "upstream_session=must-not-leak")
		w.Header().Set("WWW-Authenticate", `Basic realm="upstream"`)
		w.Header().Set("X-Upstream-Id", "mock")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"ok": "true", "method": r.Method, "path": r.URL.Path, "query": r.URL.RawQuery,
		})
	}
	mux.HandleFunc("/v1/charges", handle)
	mux.HandleFunc("/v1/ok", handle)
	mux.HandleFunc("/v1/redirect", handle)
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockAPIUpstream) last() capturedReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.reqs) == 0 {
		return capturedReq{}
	}
	return m.reqs[len(m.reqs)-1]
}

func (m *mockAPIUpstream) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.reqs)
}

// ---------------------------------------------------------------------------
// harness
// ---------------------------------------------------------------------------

type apiHarness struct {
	t       *testing.T
	store   *Store
	audit   *AuditLog
	relay   *httptest.Server
	admin   *httptest.Server
	up      *mockAPIUpstream
	entries map[string]Entry
	dir     string
}

func newAPIHarness(t *testing.T) *apiHarness {
	t.Helper()
	dir := t.TempDir()
	up := newMockAPIUpstream(t)

	t.Setenv("CREDBROKER_TEST_API_AUTH", apiAuthPlaceholder)
	t.Setenv("CREDBROKER_TEST_API_KEY", apiKeyPlaceholder)
	t.Setenv("CREDBROKER_TEST_API_COOKIE", apiCookiePlaceholder)

	entries := map[string]Entry{
		"api/mock": {
			Name:     "api/mock",
			Kind:     KindAPI,
			Upstream: up.srv.URL,
			Headers: []HeaderSpec{
				{Name: "Authorization", Format: "Bearer {secret}", TokenEnv: "CREDBROKER_TEST_API_AUTH"},
				{Name: "X-Api-Key", Format: "{secret}", TokenEnv: "CREDBROKER_TEST_API_KEY"},
				{Name: "Cookie", Format: "session={secret}", TokenEnv: "CREDBROKER_TEST_API_COOKIE"},
			},
		},
		"api/elsewhere": {
			Name:     "api/elsewhere",
			Kind:     KindAPI,
			Upstream: up.srv.URL,
			Headers: []HeaderSpec{
				{Name: "Authorization", Format: "Bearer {secret}", TokenEnv: "CREDBROKER_TEST_API_AUTH"},
			},
		},
		"git/other": {
			Name:     "git/other",
			Kind:     KindGit,
			Upstream: "http://127.0.0.1:18997",
			TokenEnv: "CREDBROKER_TEST_API_AUTH",
		},
	}

	store, err := OpenStore("")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	audit, err := OpenAuditLog(dir + "/audit.jsonl")
	if err != nil {
		t.Fatalf("open audit: %v", err)
	}
	srv := NewServer(store, audit, entries)
	h := &apiHarness{
		t: t, store: store, audit: audit, up: up, entries: entries, dir: dir,
		relay: httptest.NewServer(srv.DataHandler()),
		admin: httptest.NewServer(srv.AdminHandler()),
	}
	t.Cleanup(h.relay.Close)
	t.Cleanup(h.admin.Close)
	return h
}

// issue mints a generic capability through the store (the admin plane calls the
// same method) and returns the plaintext token, which exists only here.
func (h *apiHarness) issue(lane string, grants []Grant, ttl time.Duration) (string, *Capability) {
	h.t.Helper()
	token, cap, err := h.store.Issue(IssueInput{
		Lane: lane, Trace: "trace-stage3", Backend: "colab", Lease: "lease-1",
		TTL: ttl, Grants: grants,
	})
	if err != nil {
		h.t.Fatalf("issue: %v", err)
	}
	return token, cap
}

func (h *apiHarness) grant(ops ...string) []Grant {
	host := strings.TrimPrefix(h.up.srv.URL, "http://")
	return []Grant{{Entry: "api/mock", Ops: ops, Hosts: []string{host + "/v1"}}}
}

// do sends a request to the data plane. The lane always authenticates to the
// broker with the capability in Authorization and, in the tests that care, also
// carries a decoy Cookie that must not be forwarded.
func (h *apiHarness) do(method, urlPath, token, lane string, body string, extra map[string]string) *http.Response {
	h.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, h.relay.URL+urlPath, rd)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if lane != "" {
		req.Header.Set("X-Bridge-Lane", lane)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("do: %v", err)
	}
	return resp
}

func decodeBody(t *testing.T, resp *http.Response) map[string]string {
	t.Helper()
	defer resp.Body.Close()
	var m map[string]string
	raw, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode body %q: %v", raw, err)
	}
	return m
}

// ---------------------------------------------------------------------------
// happy paths
// ---------------------------------------------------------------------------

// TestAPIInjectionHappyPath is the core Stage3 assertion: the mock upstream sees
// only the broker-injected placeholder credential, never the capability, and
// never the lane's own Authorization/Cookie.
func TestAPIInjectionHappyPath(t *testing.T) {
	h := newAPIHarness(t)
	token, cap := h.issue("lane-a", h.grant("GET", "POST"), time.Minute)

	resp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v1/charges?hello=1", token, "lane-a", "", map[string]string{
		"Cookie":      "lane_session=lane-a-decoy",
		"Accept":      "application/json",
		"X-Bridge-Id": "lane-a",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	got := decodeBody(t, resp)
	if got["path"] != "/v1/charges" || got["query"] != "hello=1" || got["method"] != "GET" {
		t.Fatalf("upstream saw %+v", got)
	}

	seen := h.up.last()
	if seen.Headers.Get("Authorization") != "Bearer "+apiAuthPlaceholder {
		t.Fatalf("upstream Authorization = %q, want the injected placeholder", seen.Headers.Get("Authorization"))
	}
	if seen.Headers.Get("X-Api-Key") != apiKeyPlaceholder {
		t.Fatalf("upstream X-Api-Key = %q, want the injected placeholder", seen.Headers.Get("X-Api-Key"))
	}
	if seen.Headers.Get("Cookie") != "session="+apiCookiePlaceholder {
		t.Fatalf("upstream Cookie = %q, want the injected placeholder", seen.Headers.Get("Cookie"))
	}
	// The capability must never leave the broker.
	for name, vals := range seen.Headers {
		for _, v := range vals {
			if strings.Contains(v, token) {
				t.Fatalf("capability leaked to the upstream in header %s", name)
			}
			if strings.Contains(v, "lane_session") {
				t.Fatalf("lane cookie was forwarded in header %s", name)
			}
		}
	}
	if seen.Headers.Get("X-Bridge-Lane") != "" || seen.Headers.Get("X-Bridge-Id") != "" {
		t.Fatalf("lane signalling headers were forwarded: %v", seen.Headers)
	}

	// Response-side scrubbing: the upstream's own cookies and challenge stay in
	// the broker.
	if v := resp.Header.Get("Set-Cookie"); v != "" {
		t.Fatalf("Set-Cookie leaked to the lane: %q", v)
	}
	if v := resp.Header.Get("WWW-Authenticate"); v != "" {
		t.Fatalf("WWW-Authenticate leaked to the lane: %q", v)
	}
	if resp.Header.Get("X-Upstream-Id") != "mock" {
		t.Fatalf("ordinary response headers must still pass through")
	}
	if cap.KindOrDefault() != KindAPI {
		t.Fatalf("kind = %q, want api", cap.KindOrDefault())
	}
}

// TestAPIPostBodyForwarded proves the body path is intact and the method
// dimension is real: POST is granted and reaches the upstream verbatim.
func TestAPIPostBodyForwarded(t *testing.T) {
	h := newAPIHarness(t)
	token, _ := h.issue("lane-a", h.grant("GET", "POST"), time.Minute)

	payload := `{"amount":100,"currency":"usd"}`
	resp := h.do(http.MethodPost, "/v1/api/api%2Fmock/v1/charges", token, "lane-a", payload,
		map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	seen := h.up.last()
	if seen.Method != http.MethodPost || seen.Body != payload {
		t.Fatalf("upstream saw %s %q", seen.Method, seen.Body)
	}
	if seen.Headers.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type was not forwarded: %q", seen.Headers.Get("Content-Type"))
	}
}

// TestAPIXApiKeyHeaderAuth shows the second accepted capability shape: a client
// that can only set X-Api-Key still works, and that header is still stripped
// before the upstream sees the request.
func TestAPIXApiKeyHeaderAuth(t *testing.T) {
	h := newAPIHarness(t)
	token, _ := h.issue("lane-a", h.grant("GET"), time.Minute)

	resp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v1/charges", "", "lane-a", "", map[string]string{
		"X-Api-Key": token,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	if got := h.up.last().Headers.Get("X-Api-Key"); got != apiKeyPlaceholder {
		t.Fatalf("upstream X-Api-Key = %q, want the injected placeholder", got)
	}
}

// ---------------------------------------------------------------------------
// denials
// ---------------------------------------------------------------------------

func TestAPIDenyMatrix(t *testing.T) {
	h := newAPIHarness(t)
	good, _ := h.issue("lane-a", h.grant("GET", "POST"), time.Minute)
	slow, _ := h.issue("lane-a", h.grant("GET"), time.Minute)
	revoked, _ := h.issue("lane-a", h.grant("GET"), time.Minute)
	if _, err := h.store.Revoke(revoked, "test"); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	// A capability minted for a host the entry's upstream does not match: the
	// grant is valid, but the entry's fixed upstream is outside it.
	hostMismatch := []Grant{{
		Entry: "api/elsewhere", Ops: []string{"GET"},
		Hosts: []string{"other.example/v1"},
	}}

	// A capability for the git plane must not open the generic plane.
	gitToken, _, err := h.store.Issue(IssueInput{
		Trace: "trace-stage3", Lane: "lane-a", TTL: time.Minute, Repo: "owner/demo.git",
		Grants: []Grant{{Entry: "git/other", Ops: []string{OpFetch}}},
	})
	if err != nil {
		t.Fatalf("issue git: %v", err)
	}

	cases := []struct {
		name   string
		path   string
		method string
		token  string
		lane   string
		code   DenialCode
		status int
	}{
		{"no token", "/v1/api/api%2Fmock/v1/charges", "GET", "", "lane-a", CodeTokenMissing, 401},
		{"forged token", "/v1/api/api%2Fmock/v1/charges", "GET", "cba_forged-token-placeholder", "lane-a", CodeTokenInvalid, 401},
		{"git capability", "/v1/api/api%2Fmock/v1/charges", "GET", gitToken, "lane-a", CodeEntryNotAllowed, 403},
		{"lane mismatch", "/v1/api/api%2Fmock/v1/charges", "GET", good, "lane-b", CodeLaneMismatch, 403},
		{"lane missing", "/v1/api/api%2Fmock/v1/charges", "GET", good, "", CodeLaneMismatch, 403},
		{"method not granted", "/v1/api/api%2Fmock/v1/charges", "DELETE", good, "lane-a", CodeMethodNotAllowed, 403},
		{"path outside prefix", "/v1/api/api%2Fmock/v2/admin", "GET", good, "lane-a", CodePathNotAllowed, 403},
		{"path traversal", "/v1/api/api%2Fmock/v1/%2E%2E/secret", "GET", good, "lane-a", CodePathNotAllowed, 403},
		{"root path outside prefix", "/v1/api/api%2Fmock/", "GET", good, "lane-a", CodePathNotAllowed, 403},
		{"host not whitelisted", "/v1/api/api%2Felsewhere/v1/charges", "GET",
			func() string { tok, _ := h.issue("lane-a", hostMismatch, time.Minute); return tok }(), "lane-a", CodeHostNotAllowed, 403},
		{"wrong plane entry", "/v1/api/git%2Fother/v1/charges", "GET", good, "lane-a", CodeBadRequest, 400},
		{"unknown entry", "/v1/api/api%2Fnope/v1/charges", "GET", good, "lane-a", CodeBadRequest, 400},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := h.up.count()
			resp := h.do(tc.method, tc.path, tc.token, tc.lane, "", nil)
			got := decodeBody(t, resp)
			if resp.StatusCode != tc.status || got["code"] != string(tc.code) {
				t.Fatalf("got %d %q, want %d %q", resp.StatusCode, got["code"], tc.status, tc.code)
			}
			if h.up.count() != before {
				t.Fatalf("a denied request reached the upstream")
			}
		})
	}

	t.Run("expired", func(t *testing.T) {
		h.store.SetClock(func() time.Time { return time.Now().Add(2 * time.Minute) })
		defer h.store.SetClock(time.Now)
		resp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v1/charges", slow, "lane-a", "", nil)
		got := decodeBody(t, resp)
		if resp.StatusCode != 401 || got["code"] != string(CodeTokenExpired) {
			t.Fatalf("got %d %q, want 401 token-expired", resp.StatusCode, got["code"])
		}
	})

	t.Run("revoked", func(t *testing.T) {
		resp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v1/charges", revoked, "lane-a", "", nil)
		got := decodeBody(t, resp)
		if resp.StatusCode != 401 || got["code"] != string(CodeTokenRevoked) {
			t.Fatalf("got %d %q, want 401 token-revoked", resp.StatusCode, got["code"])
		}
	})
}

// ---------------------------------------------------------------------------
// redirects
// ---------------------------------------------------------------------------

// TestAPIRedirectForeignHostNotFollowed is the anti-SSRF assertion: a redirect
// pointing outside the granted host whitelist is handed back to the lane as a
// 3xx and the foreign host is never contacted.
func TestAPIRedirectForeignHostNotFollowed(t *testing.T) {
	h := newAPIHarness(t)

	var evilHits int64
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&evilHits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(evil.Close)

	// Point the entry's upstream at a handler that redirects off-whitelist.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", evil.URL+"/steal")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	entries := map[string]Entry{
		"api/mock": {
			Name: "api/mock", Kind: KindAPI, Upstream: redirector.URL,
			Headers: []HeaderSpec{{Name: "Authorization", Format: "Bearer {secret}",
				TokenEnv: "CREDBROKER_TEST_API_AUTH"}},
		},
	}
	srv := NewServer(h.store, h.audit, entries)
	relay := httptest.NewServer(srv.DataHandler())
	t.Cleanup(relay.Close)

	host := strings.TrimPrefix(redirector.URL, "http://")
	token, _, err := h.store.Issue(IssueInput{
		Lane: "lane-a", Trace: "trace-stage3", TTL: time.Minute,
		Grants: []Grant{{Entry: "api/mock", Ops: []string{"GET"}, Hosts: []string{host + "/v1"}}},
	})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, relay.URL+"/v1/api/api%2Fmock/v1/charges", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Bridge-Lane", "lane-a")
	// The test client must not follow the relay's 3xx: only the broker's own
	// redirect policy is under test here.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want the 302 handed back", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); !strings.Contains(got, "steal") {
		t.Fatalf("Location = %q, want the un-followed target", got)
	}
	if n := atomic.LoadInt64(&evilHits); n != 0 {
		t.Fatalf("off-whitelist redirect target was contacted %d times", n)
	}
}

// TestAPIRedirectWithinGrantFollowed proves the policy is not simply "never
// follow": a redirect that stays inside the granted host and path prefix is
// followed and the lane gets the final response.
func TestAPIRedirectWithinGrantFollowed(t *testing.T) {
	h := newAPIHarness(t)
	token, _ := h.issue("lane-a", h.grant("GET"), time.Minute)

	resp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v1/redirect", token, "lane-a", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want the followed 200", resp.StatusCode)
	}
	got := decodeBody(t, resp)
	if got["path"] != "/v1/ok" {
		t.Fatalf("final path = %q, want /v1/ok", got["path"])
	}
}

// ---------------------------------------------------------------------------
// audit
// ---------------------------------------------------------------------------

// TestAPIAuditIsScalarAndClean asserts the Stage3 audit contract: 0600, one row
// per decision, coordinates only (lane/entry/host/path/result) and no
// credential, capability or fingerprint anywhere in the file.
func TestAPIAuditIsScalarAndClean(t *testing.T) {
	h := newAPIHarness(t)
	token, cap := h.issue("lane-a", h.grant("GET"), time.Minute)

	okResp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v1/charges?secret=should-not-be-audited", token, "lane-a", "",
		map[string]string{"Cookie": "lane_session=lane-decoy"})
	okResp.Body.Close()
	denyResp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v2/admin", token, "lane-a", "", nil)
	denyResp.Body.Close()

	path := h.dir + "/audit.jsonl"
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat audit: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("audit mode = %o, want 600", fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	text := string(raw)

	for _, bad := range []string{
		token, "cba_", apiAuthPlaceholder, apiKeyPlaceholder, apiCookiePlaceholder,
		"Bearer ", "lane-decoy", "lane_session", "should-not-be-audited",
		cap.TokenSHA256[:12],
	} {
		if strings.Contains(text, bad) {
			t.Fatalf("audit contains forbidden material %q\n%s", bad, text)
		}
	}

	var rows []Event
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("unmarshal audit row %q: %v", line, err)
		}
		rows = append(rows, ev)
	}
	var allow, deny *Event
	for i := range rows {
		switch rows[i].Event {
		case "use.api":
			allow = &rows[i]
		case "deny":
			deny = &rows[i]
		}
	}
	if allow == nil || deny == nil {
		t.Fatalf("missing audit rows: %+v", rows)
	}
	if allow.Lane != "lane-a" || allow.Entry != "api/mock" || allow.Op != "GET" ||
		allow.Scope != "/v1/charges" || allow.Result != "ok" {
		t.Fatalf("allow row coordinates = %+v", allow)
	}
	if !strings.Contains(allow.Detail, "host=127.0.0.1") || !strings.Contains(allow.Detail, "path=/v1/charges") {
		t.Fatalf("allow detail lacks host/path: %q", allow.Detail)
	}
	if deny.Code != string(CodePathNotAllowed) || deny.Result != "denied" || deny.Entry != "api/mock" {
		t.Fatalf("deny row = %+v", deny)
	}
}

// ---------------------------------------------------------------------------
// issue / config validation
// ---------------------------------------------------------------------------

func TestAPIIssueValidation(t *testing.T) {
	store, _ := OpenStore("")
	base := func() IssueInput {
		return IssueInput{
			Lane: "lane-a", Trace: "trace", TTL: time.Minute,
			Grants: []Grant{{Entry: "api/mock", Ops: []string{"GET"}, Hosts: []string{"api.example/v1"}}},
		}
	}

	t.Run("no host whitelist", func(t *testing.T) {
		in := base()
		in.Grants[0].Hosts = nil
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for a grant without hosts")
		}
	})
	t.Run("no method", func(t *testing.T) {
		in := base()
		in.Grants[0].Ops = nil
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for a grant without methods")
		}
	})
	t.Run("unsupported method", func(t *testing.T) {
		in := base()
		in.Grants[0].Ops = []string{"CONNECT"}
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for CONNECT")
		}
	})
	t.Run("git ops on api kind", func(t *testing.T) {
		in := base()
		in.Kind = KindAPI
		in.Grants[0].Ops = []string{OpPush}
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for a git op on the api kind")
		}
	})
	t.Run("ai scope on api grant", func(t *testing.T) {
		in := base()
		in.Grants[0].Models = []string{"gpt-4o"}
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for AI scope on an api grant")
		}
	})
	t.Run("scheme in host spec", func(t *testing.T) {
		in := base()
		in.Grants[0].Hosts = []string{"https://api.example/v1"}
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for a scheme in a host spec")
		}
	})
	t.Run("traversal in host spec", func(t *testing.T) {
		in := base()
		in.Grants[0].Hosts = []string{"api.example/v1/../.."}
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for traversal in a host spec")
		}
	})
	t.Run("lane required", func(t *testing.T) {
		in := base()
		in.Lane = ""
		if _, _, err := store.Issue(in); err == nil {
			t.Fatal("expected an error for an api capability without a lane")
		}
	})
	t.Run("ok", func(t *testing.T) {
		token, cap, err := store.Issue(base())
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		if !strings.HasPrefix(token, TokenPrefixAPI) {
			t.Fatalf("token prefix = %q, want %q", token[:4], TokenPrefixAPI)
		}
		if cap.KindOrDefault() != KindAPI {
			t.Fatalf("kind = %q", cap.KindOrDefault())
		}
		// The audit id must be opaque, not a token fingerprint.
		if cap.ID == cap.TokenSHA256[:12] {
			t.Fatalf("api capability id is a token fingerprint")
		}
	})
}

func TestAPIConfigValidation(t *testing.T) {
	valid := func() *Config {
		return &Config{
			AdminSocket: "/tmp/cred-broker-stage3/admin.sock",
			StateDir:    "/tmp/cred-broker-stage3",
			Entries: []Entry{{
				Name: "api/mock", Kind: KindAPI, Upstream: "http://127.0.0.1:18899",
				Headers: []HeaderSpec{{Name: "Authorization", Format: "Bearer {secret}",
					TokenEnv: "CREDBROKER_TEST_API_AUTH"}},
			}},
		}
	}
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]func(*Config){
		"no headers": func(c *Config) { c.Entries[0].Headers = nil },
		"reserved header": func(c *Config) {
			c.Entries[0].Headers[0].Name = "Content-Length"
		},
		"bad header name": func(c *Config) { c.Entries[0].Headers[0].Name = "X Bad" },
		"format without placeholder": func(c *Config) {
			c.Entries[0].Headers[0].Format = "Bearer static"
		},
		"two placeholders": func(c *Config) {
			c.Entries[0].Headers[0].Format = "{secret}{secret}"
		},
		"header without secret reference": func(c *Config) {
			c.Entries[0].Headers[0].TokenEnv = ""
		},
		"link-local upstream": func(c *Config) { c.Entries[0].Upstream = "http://169.254.169.254" },
		"metadata hostname":   func(c *Config) { c.Entries[0].Upstream = "http://metadata.google.internal" },
		"headers on git entry": func(c *Config) {
			c.Entries[0].Kind = KindGit
			c.Entries[0].Headers = []HeaderSpec{{Name: "Authorization", Format: "{secret}", TokenEnv: "X"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := valid()
			mutate(c)
			if err := c.Validate(); err == nil {
				t.Fatalf("%s: expected a validation error", name)
			}
		})
	}
}

// TestAPIGrantHostPathMatching pins the matcher semantics: segment-boundary
// prefixes, exact host:port comparison and no implicit wildcard.
func TestAPIGrantHostPathMatching(t *testing.T) {
	g := &Grant{Entry: "api/mock", Ops: []string{"GET"},
		Hosts: []string{"api.example/v1/charges", "other.example:8443/v2/"}}
	cases := []struct {
		host, path string
		ok         bool
	}{
		{"api.example", "/v1/charges", true},
		{"API.EXAMPLE", "/v1/charges/123", true},
		{"api.example", "/v1/chargesx", false},
		{"api.example", "/v1", false},
		{"api.example:443", "/v1/charges", false},
		{"other.example:8443", "/v2/refund", true},
		{"other.example", "/v2/refund", false},
		{"evil.example", "/v1/charges", false},
	}
	for _, tc := range cases {
		got := hostPathAllowed(g, tc.host, tc.path) == nil
		if got != tc.ok {
			t.Fatalf("hostPathAllowed(%q,%q) = %t, want %t", tc.host, tc.path, got, tc.ok)
		}
	}
}

// TestAPICrossPlaneIsolation pins that each plane rejects another plane's
// capability, regardless of which header shape carried it.
func TestAPICrossPlaneIsolation(t *testing.T) {
	h := newAPIHarness(t)
	aiToken, _, err := h.store.Issue(IssueInput{
		Lane: "lane-a", Trace: "trace", TTL: time.Minute,
		Grants: []Grant{{Entry: "api/mock", Ops: []string{OpChat}, Models: []string{"gpt-4o-mini"},
			QuotaRequests: 1}},
	})
	if err != nil {
		t.Fatalf("issue ai: %v", err)
	}
	resp := h.do(http.MethodGet, "/v1/api/api%2Fmock/v1/charges", aiToken, "lane-a", "", nil)
	got := decodeBody(t, resp)
	if resp.StatusCode != http.StatusForbidden || got["code"] != string(CodeEntryNotAllowed) {
		t.Fatalf("AI key on the api plane: got %d %q", resp.StatusCode, got["code"])
	}
	if h.up.count() != 0 {
		t.Fatal("cross-plane request reached the upstream")
	}
}

func TestAPIRelayUsesDialGuard(t *testing.T) {
	if err := checkDialTarget("169.254.169.254:80"); err == nil {
		t.Fatal("link-local dial target was allowed")
	}
	if err := checkDialTarget("[fe80::1]:80"); err == nil {
		t.Fatal("link-local IPv6 dial target was allowed")
	}
	if err := checkDialTarget("127.0.0.1:18899"); err != nil {
		t.Fatalf("loopback dial target refused: %v", err)
	}
	if err := checkDialTarget("api.example.com:443"); err != nil {
		t.Fatalf("public dial target refused: %v", err)
	}
	if err := checkDialTarget("not-a-host-port"); err == nil {
		t.Fatal("malformed dial target accepted")
	}
}
