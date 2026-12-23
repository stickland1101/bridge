package credbroker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHub App direct-fetch plane (S1).
//
// Fetch traffic is the bulk of the lane traffic that used to traverse the
// broker git relay. When direct fetch is enabled, a capability that explicitly
// grants `fetch` on the vault entry below can exchange itself for a short-lived
// GitHub App installation token scoped to exactly one repository. The lane then
// talks to github.com directly. Push is deliberately not part of this plane:
// it remains on the broker relay so ref_allow/protected-ref checks stay in the
// path.
//
// The installation key never leaves memory and is never written to an audit
// row, a response, or a log. The only value returned to the lane is the
// short-lived installation token, over a capability-authenticated request.
const (
	DirectFetchEntry       = "git/bridge-cred-direct"
	DirectFetchPath        = "/v1/capability/direct-fetch"
	DirectFetchEnv         = "BRIDGE_CRED_DIRECT_FETCH"
	githubAppID            = int64(6345853)
	githubInstallationID   = int64(196115378)
	defaultGitHubAPIBase   = "https://api.github.com"
	defaultTokenCacheGuard = 30 * time.Second
	githubJWTMaxLifetime   = 180 * time.Second
	// Upstream installation-token mints share one GitHub App rate limit.
	// A throttle response cools the whole direct-fetch plane down for a
	// bounded time so lane retries cannot amplify the upstream 429.
	defaultUpstreamThrottle = 60 * time.Second
	maxUpstreamThrottle     = 5 * time.Minute
)

// defaultDirectFetchRepoIDs maps the five repos selected on the GitHub App
// installation to their numeric GitHub repository IDs. The mint request always
// carries exactly one of these IDs: omitting repository_ids would broaden the
// token to every repository on the installation.
func defaultDirectFetchRepoIDs() map[string]int64 {
	return map[string]int64{
		"bridge":    1463997650,
		"colab-lab": 1465318032,
		"one-agent": 1459728063,
		"newapi":    1459758301,
		"okx":       1463065970,
	}
}

// DirectFetchConfig configures the direct-fetch exchange. Keys and Audit
// default to the Server's values when installed through Server.EnableDirectFetch.
type DirectFetchConfig struct {
	Keys *KeyStore
	// Audit is the structured event sink. It only records lane/repo/expiry and
	// the non-reversible keystore fingerprint, never a credential value.
	Audit      *AuditLog
	APIBaseURL string
	HTTPClient *http.Client
	Now        func() time.Time
	CacheGuard time.Duration
	RepoIDs    map[string]int64
}

type directFetchToken struct {
	token     string
	repo      string
	expiresAt time.Time
}

type directFetchCacheKey struct {
	capID string
	repo  string
}

// DirectFetch exchanges a lane capability for a repo-scoped GitHub App
// installation token and tracks those tokens so revocation can delete them at
// GitHub.
type DirectFetch struct {
	store   *Store
	keys    *KeyStore
	audit   *AuditLog
	apiBase string
	client  *http.Client
	now     func() time.Time
	guard   time.Duration
	repoIDs map[string]int64
	keyOnce sync.Once
	key     *rsa.PrivateKey
	keyErr  error
	mu      sync.Mutex
	cache   map[directFetchCacheKey]directFetchToken
	// throttleUntil is guarded by mu: while set, mint requests are refused
	// locally with Retry-After instead of calling GitHub.
	throttleUntil time.Time
	revoking      sync.Mutex
}

func NewDirectFetch(cfg DirectFetchConfig) (*DirectFetch, error) {
	if cfg.Keys == nil {
		return nil, errors.New("cred-broker: direct fetch requires the encrypted keystore")
	}
	apiBase := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = defaultGitHubAPIBase
	}
	u, err := url.Parse(apiBase)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("cred-broker: direct fetch GitHub API base must be an http(s) URL without query or credentials")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	guard := cfg.CacheGuard
	if guard <= 0 {
		guard = defaultTokenCacheGuard
	}
	repoIDs := cfg.RepoIDs
	if len(repoIDs) == 0 {
		repoIDs = defaultDirectFetchRepoIDs()
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("cred-broker: redirect refused on direct-fetch exchange")
			},
		}
	}
	df := &DirectFetch{
		keys:    cfg.Keys,
		audit:   cfg.Audit,
		apiBase: apiBase,
		client:  client,
		now:     now,
		guard:   guard,
		repoIDs: repoIDs,
		cache:   map[directFetchCacheKey]directFetchToken{},
	}
	if err := df.ValidateEntry(); err != nil {
		return nil, err
	}
	return df, nil
}

// ValidateEntry fail-fast checks that the dedicated keystore entry exists,
// decrypts to a non-empty value, and is a git entry whose policy allows fetch.
func (d *DirectFetch) ValidateEntry() error {
	if d == nil || d.keys == nil {
		return errors.New("cred-broker: direct fetch requires the encrypted keystore")
	}
	entry, err := d.keys.Get(DirectFetchEntry)
	if err != nil {
		return fmt.Errorf("cred-broker: direct fetch keystore entry: %w", err)
	}
	kind := entry.Kind
	if kind == "" {
		kind = KindGit
	}
	if kind != KindGit {
		return fmt.Errorf("cred-broker: direct fetch keystore entry %s must be a git entry", DirectFetchEntry)
	}
	if !containsOp(entry.Policy.Ops, OpFetch) {
		return fmt.Errorf("cred-broker: direct fetch keystore entry %s does not allow fetch", DirectFetchEntry)
	}
	if err := d.keys.Verify(DirectFetchEntry); err != nil {
		return fmt.Errorf("cred-broker: direct fetch keystore entry: %w", err)
	}
	return nil
}

// SetClock replaces the clock (tests only).
func (d *DirectFetch) SetClock(now func() time.Time) {
	if now != nil {
		d.now = now
	}
}

func directFetchCacheRepo(repo string) string {
	owner, name, ok := splitDirectFetchRepo(repo)
	if !ok {
		return strings.ToLower(strings.TrimSpace(repo))
	}
	return strings.ToLower(owner + "/" + name)
}

func validDirectRepoPart(s string) bool {
	if s == "" || s == "." || s == ".." || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

func splitDirectFetchRepo(repo string) (owner, name string, ok bool) {
	repo = strings.TrimSpace(repo)
	repo = strings.TrimSuffix(repo, ".git")
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return "", "", false
	}
	owner, name = parts[0], parts[1]
	if !validDirectRepoPart(owner) || !validDirectRepoPart(name) {
		return "", "", false
	}
	return owner, name, true
}

func (d *DirectFetch) repoID(repo string) (int64, bool) {
	_, name, ok := splitDirectFetchRepo(repo)
	if !ok {
		return 0, false
	}
	if id, ok := d.repoIDs[strings.ToLower(name)]; ok && id > 0 {
		return id, true
	}
	if id, ok := d.repoIDs[strings.ToLower(repo)]; ok && id > 0 {
		return id, true
	}
	return 0, false
}

func directFetchDenialStatus(d *Denial) int {
	if d == nil {
		return http.StatusForbidden
	}
	switch d.Code {
	case CodeTokenMissing, CodeTokenInvalid, CodeTokenExpired, CodeTokenRevoked:
		return http.StatusUnauthorized
	case CodeBadRequest:
		return http.StatusBadRequest
	case CodeUpstreamError, CodeAuditDown:
		return http.StatusBadGateway
	default:
		return http.StatusForbidden
	}
}

// ServeHTTP handles POST /v1/capability/direct-fetch.
func (d *DirectFetch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.Header().Set("Cache-Control", "no-store")
		writeDenial(w, http.StatusMethodNotAllowed, &Denial{Code: CodeMethodNotAllowed, Op: "direct-fetch", Hint: "POST only"})
		return
	}
	token := capabilitySelfToken(r)
	if token == "" {
		writeDenial(w, http.StatusUnauthorized, &Denial{Code: CodeTokenMissing, Op: OpFetch, Hint: "no capability token"})
		return
	}
	store := d.store
	if store == nil {
		writeDenial(w, http.StatusServiceUnavailable, &Denial{Code: CodeUpstreamError, Hint: "direct fetch store unavailable"})
		return
	}
	cap, err := store.Lookup(token)
	if err != nil {
		den := &Denial{Code: CodeTokenInvalid, Op: OpFetch, Hint: "capability is unknown, forged or tampered"}
		d.auditDeny(nil, "", den, r)
		writeDenial(w, http.StatusUnauthorized, den)
		return
	}
	cp := cap.Clone()
	if cp.KindOrDefault() != KindGit {
		den := &Denial{Code: CodeEntryNotAllowed, Entry: DirectFetchEntry, Op: OpFetch, Hint: "git capability required for direct fetch"}
		d.auditDeny(cp, "", den, r)
		writeDenial(w, http.StatusForbidden, den)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	if err != nil || len(bytes.TrimSpace(body)) == 0 {
		den := &Denial{Code: CodeBadRequest, Op: OpFetch, Hint: "missing JSON request body"}
		d.auditDeny(cp, "", den, r)
		writeDenial(w, http.StatusBadRequest, den)
		return
	}
	var req struct {
		Repo string `json:"repo"`
		Ref  string `json:"ref,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		den := &Denial{Code: CodeBadRequest, Op: OpFetch, Hint: "invalid JSON request body"}
		d.auditDeny(cp, "", den, r)
		writeDenial(w, http.StatusBadRequest, den)
		return
	}
	owner, name, ok := splitDirectFetchRepo(req.Repo)
	if !ok {
		den := &Denial{Code: CodeBadRequest, Op: OpFetch, Scope: req.Repo, Hint: "repo must be owner/name"}
		d.auditDeny(cp, req.Repo, den, r)
		writeDenial(w, http.StatusBadRequest, den)
		return
	}
	repo := owner + "/" + name
	now := d.now()
	if den := cp.AuthorizeOp(now, DirectFetchEntry, repo, OpFetch); den != nil {
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, directFetchDenialStatus(den), den)
		return
	}
	if strings.TrimSpace(req.Ref) != "" {
		if den := cp.Authorize(now, DirectFetchEntry, repo, OpFetch, req.Ref); den != nil {
			d.auditDeny(cp, repo, den, r)
			writeDenial(w, directFetchDenialStatus(den), den)
			return
		}
	}
	g := cp.grant(DirectFetchEntry)
	if g == nil {
		den := &Denial{Code: CodeEntryNotAllowed, Entry: DirectFetchEntry, Op: OpFetch, Hint: "entry is not in this capability"}
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, http.StatusForbidden, den)
		return
	}

	d.mu.Lock()
	// The entry-to-capability ceiling is checked before cache use or any
	// secret read: a capability can never ask for a repo/op outside the
	// keystore policy, even after a previously cached mint.
	if err := d.keys.CheckGrant(DirectFetchEntry, KindGit, repo, *g); err != nil {
		den := &Denial{Code: CodeScopeExceeded, Entry: DirectFetchEntry, Op: OpFetch, Scope: repo, Hint: "grant exceeds keystore entry policy"}
		var dd *Denial
		if errors.As(err, &dd) {
			den = dd
		}
		d.mu.Unlock()
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, directFetchDenialStatus(den), den)
		return
	}
	if entry, ok := d.cache[directFetchCacheKey{capID: cp.ID, repo: directFetchCacheRepo(repo)}]; ok &&
		now.Add(d.guard).Before(entry.expiresAt) {
		token, exp := entry.token, entry.expiresAt
		d.mu.Unlock()
		if err := d.auditAllow(cp, repo, exp); err != nil {
			writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeAuditDown, Op: OpFetch, Hint: "audit unavailable"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"username": "x-access-token", "token": token, "expires_at": exp.UTC().Format(time.RFC3339),
		})
		return
	}
	if wait := d.throttleUntil.Sub(now); wait > 0 {
		d.mu.Unlock()
		den := &Denial{Code: CodeQuotaExceeded, Entry: DirectFetchEntry, Op: OpFetch, Scope: repo,
			Hint: "upstream installation-token throttle active", RetryAfter: wait}
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, http.StatusTooManyRequests, den)
		return
	}
	repoID, ok := d.repoID(repo)
	if !ok {
		den := &Denial{Code: CodeRepoNotAllowed, Entry: DirectFetchEntry, Op: OpFetch, Scope: repo, Hint: "repository is not mapped to the GitHub App installation"}
		d.mu.Unlock()
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, http.StatusForbidden, den)
		return
	}
	key, err := d.signingKey()
	if err != nil {
		d.mu.Unlock()
		den := &Denial{Code: CodeUpstreamError, Entry: DirectFetchEntry, Op: OpFetch, Hint: "GitHub App signing key unavailable"}
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, http.StatusBadGateway, den)
		return
	}
	jwt, err := signGitHubAppJWT(key, githubAppID, now)
	if err != nil {
		d.mu.Unlock()
		den := &Denial{Code: CodeUpstreamError, Entry: DirectFetchEntry, Op: OpFetch, Hint: "GitHub App JWT unavailable"}
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, http.StatusBadGateway, den)
		return
	}
	instToken, exp, err := d.mintInstallationToken(r.Context(), jwt, repoID)
	if err != nil {
		var throttle *upstreamThrottleError
		if errors.As(err, &throttle) {
			until := now.Add(throttle.retryAfter)
			if until.After(d.throttleUntil) {
				d.throttleUntil = until
			}
			d.mu.Unlock()
			den := &Denial{Code: CodeQuotaExceeded, Entry: DirectFetchEntry, Op: OpFetch, Scope: repo,
				Hint: "GitHub App installation token exchange throttled", RetryAfter: throttle.retryAfter}
			d.auditDeny(cp, repo, den, r)
			writeDenial(w, http.StatusTooManyRequests, den)
			return
		}
		d.mu.Unlock()
		den := &Denial{Code: CodeUpstreamError, Entry: DirectFetchEntry, Op: OpFetch, Hint: "GitHub App installation token exchange failed"}
		d.auditDeny(cp, repo, den, r)
		writeDenial(w, http.StatusBadGateway, den)
		return
	}
	if exp.After(now.Add(d.guard)) {
		d.cache[directFetchCacheKey{capID: cp.ID, repo: directFetchCacheRepo(repo)}] = directFetchToken{
			token: instToken, repo: repo, expiresAt: exp,
		}
	}
	d.mu.Unlock()
	d.audit.AddSecret(instToken)
	if err := d.auditAllow(cp, repo, exp); err != nil {
		_ = d.deleteInstallationToken(context.Background(), instToken)
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeAuditDown, Op: OpFetch, Hint: "audit unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"username": "x-access-token", "token": instToken, "expires_at": exp.UTC().Format(time.RFC3339),
	})
}

func (d *DirectFetch) auditAllow(cp *Capability, repo string, exp time.Time) error {
	if d.audit == nil {
		return nil
	}
	ev := Event{
		Actor: "lane", Event: "direct-fetch.mint", Entry: DirectFetchEntry,
		Op: OpFetch, Repo: repo, Decision: "allow", Result: "ok",
		Code: "installation-token-issued", ExpiresAt: exp.UTC().Format(time.RFC3339),
		Fingerprint: d.entryFingerprint(),
		Detail: fmt.Sprintf("repo=%s expires_at=%s fingerprint=%s", repo,
			exp.UTC().Format(time.RFC3339), d.entryFingerprint()),
	}
	if cp != nil {
		ev.Lane = cp.Lane
		ev.Lease = cp.Lease
		ev.Trace = cp.Trace
		ev.Session = cp.Session
		ev.Backend = cp.Backend
		ev.Detail = fmt.Sprintf("lane=%s repo=%s expires_at=%s fingerprint=%s",
			cp.Lane, repo, exp.UTC().Format(time.RFC3339), d.entryFingerprint())
	}
	return d.audit.Write(ev)
}

func (d *DirectFetch) auditDeny(cp *Capability, repo string, den *Denial, r *http.Request) {
	if d.audit == nil || den == nil {
		return
	}
	ev := Event{
		Actor: "lane", Event: "direct-fetch.mint", Entry: DirectFetchEntry,
		Op: OpFetch, Repo: repo, Decision: "deny", Result: "denied",
		Code: string(den.Code), Detail: "repo=" + repo + " method=" + r.Method,
	}
	if cp != nil {
		ev.Lane = cp.Lane
		ev.Lease = cp.Lease
		ev.Trace = cp.Trace
		ev.Session = cp.Session
		ev.Backend = cp.Backend
	}
	_ = d.audit.Write(ev)
}

func (d *DirectFetch) entryFingerprint() string {
	if d == nil || d.keys == nil {
		return ""
	}
	e, err := d.keys.Get(DirectFetchEntry)
	if err != nil {
		return ""
	}
	return e.Fingerprint
}

func (d *DirectFetch) signingKey() (*rsa.PrivateKey, error) {
	d.keyOnce.Do(func() {
		secret, err := d.keys.ResolveEntrySecret(DirectFetchEntry)
		if err != nil {
			d.keyErr = errors.New("cred-broker: direct fetch signing key cannot be resolved")
			return
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(secret))
		if err != nil {
			d.keyErr = errors.New("cred-broker: direct fetch signing key is not valid base64 PEM")
			return
		}
		block, rest := pem.Decode(raw)
		if block == nil || len(bytes.TrimSpace(rest)) != 0 {
			d.keyErr = errors.New("cred-broker: direct fetch signing key is not valid PEM")
			return
		}
		var key *rsa.PrivateKey
		if parsed, perr := x509.ParsePKCS1PrivateKey(block.Bytes); perr == nil {
			key = parsed
		} else if parsedAny, perr := x509.ParsePKCS8PrivateKey(block.Bytes); perr == nil {
			var ok bool
			key, ok = parsedAny.(*rsa.PrivateKey)
			if !ok {
				d.keyErr = errors.New("cred-broker: direct fetch signing key is not RSA")
				return
			}
		} else {
			d.keyErr = errors.New("cred-broker: direct fetch signing key cannot be parsed")
			return
		}
		if key == nil || key.N == nil || key.D == nil {
			d.keyErr = errors.New("cred-broker: direct fetch signing key is incomplete")
			return
		}
		d.key = key
	})
	return d.key, d.keyErr
}

func b64url(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

func signGitHubAppJWT(key *rsa.PrivateKey, appID int64, now time.Time) (string, error) {
	if key == nil {
		return "", errors.New("missing RSA key")
	}
	now = now.UTC()
	header, err := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(githubJWTMaxLifetime).Unix(),
		"iss": appID,
	})
	if err != nil {
		return "", err
	}
	signingInput := b64url(header) + "." + b64url(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + b64url(sig), nil
}

type githubInstallationTokenResponse struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

// upstreamThrottleError marks a GitHub rate-limit refusal so the handler can
// cool down and answer 429+Retry-After instead of a generic 502.
type upstreamThrottleError struct{ retryAfter time.Duration }

func (e *upstreamThrottleError) Error() string { return "direct fetch upstream throttled" }

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil {
		if wait := when.Sub(now); wait > 0 {
			return wait
		}
	}
	return 0
}

// upstreamThrottleRetryAfter classifies primary (429) and secondary
// (403 + rate-limit headers) GitHub refusals and derives a bounded wait.
func upstreamThrottleRetryAfter(resp *http.Response, now time.Time) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	throttled := resp.StatusCode == http.StatusTooManyRequests
	if !throttled && resp.StatusCode == http.StatusForbidden {
		throttled = strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0" ||
			strings.TrimSpace(resp.Header.Get("Retry-After")) != ""
	}
	if !throttled {
		return 0, false
	}
	wait := parseRetryAfter(resp.Header.Get("Retry-After"), now)
	if wait <= 0 {
		if reset, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil && reset > 0 {
			if d := time.Unix(reset, 0).Sub(now); d > 0 {
				wait = d
			}
		}
	}
	if wait <= 0 {
		wait = defaultUpstreamThrottle
	}
	if wait > maxUpstreamThrottle {
		wait = maxUpstreamThrottle
	}
	return wait, true
}

func (d *DirectFetch) mintInstallationToken(ctx context.Context, jwt string, repoID int64) (string, time.Time, error) {
	endpoint := d.apiBase + fmt.Sprintf("/app/installations/%d/access_tokens", githubInstallationID)
	payload := struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}{
		RepositoryIDs: []int64{repoID},
		Permissions:   map[string]string{"contents": "read", "metadata": "read"},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", time.Time{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "bridge-cred-broker")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := d.client.Do(req)
	if err != nil {
		return "", time.Time{}, errors.New("direct fetch upstream request failed")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		if wait, throttled := upstreamThrottleRetryAfter(resp, d.now()); throttled {
			return "", time.Time{}, &upstreamThrottleError{retryAfter: wait}
		}
		return "", time.Time{}, fmt.Errorf("direct fetch upstream status %d", resp.StatusCode)
	}
	var parsed githubInstallationTokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil || strings.TrimSpace(parsed.Token) == "" {
		return "", time.Time{}, errors.New("direct fetch upstream returned no token")
	}
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(parsed.ExpiresAt))
	if err != nil || !exp.After(d.now()) {
		return "", time.Time{}, errors.New("direct fetch upstream returned invalid expiry")
	}
	return parsed.Token, exp, nil
}

func (d *DirectFetch) deleteInstallationToken(ctx context.Context, token string) error {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodDelete, d.apiBase+"/installation/token", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "bridge-cred-broker")
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK ||
		resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("github token delete status %d", resp.StatusCode)
}

// RevokeCapability is called by the Store revocation hook (single revoke and
// batch revoke by trace/lease). It removes every cached installation token
// bound to the capability and asks GitHub to delete each one.
func (d *DirectFetch) RevokeCapability(cp *Capability) {
	if d == nil || cp == nil || cp.ID == "" {
		return
	}
	d.mu.Lock()
	var tokens []directFetchToken
	for key, entry := range d.cache {
		if key.capID == cp.ID {
			tokens = append(tokens, entry)
			delete(d.cache, key)
		}
	}
	d.mu.Unlock()
	if len(tokens) == 0 {
		return
	}
	d.revoking.Lock()
	defer d.revoking.Unlock()
	for _, entry := range tokens {
		derr := d.deleteInstallationToken(context.Background(), entry.token)
		if d.audit == nil {
			continue
		}
		ev := Event{
			Actor: "lane", Event: "direct-fetch.revoke", Entry: DirectFetchEntry,
			Op: OpFetch, Repo: entry.repo, Lane: cp.Lane, Trace: cp.Trace, Lease: cp.Lease,
			ExpiresAt:   entry.expiresAt.UTC().Format(time.RFC3339),
			Fingerprint: d.entryFingerprint(),
			Detail: fmt.Sprintf("lane=%s repo=%s expires_at=%s fingerprint=%s",
				cp.Lane, entry.repo, entry.expiresAt.UTC().Format(time.RFC3339), d.entryFingerprint()),
		}
		if derr != nil {
			ev.Decision = "deny"
			ev.Result = "error"
			ev.Code = string(CodeUpstreamError)
		} else {
			ev.Decision = "allow"
			ev.Result = "ok"
			ev.Code = "installation-token-revoked"
		}
		_ = d.audit.Write(ev)
	}
}

// RevokeCacheForRepo is a test/ops helper: it drops and deletes a cached token
// for one capability+repo without revoking the capability itself.
func (d *DirectFetch) RevokeCacheForRepo(capID, repo string) {
	if d == nil {
		return
	}
	key := directFetchCacheKey{capID: capID, repo: directFetchCacheRepo(repo)}
	d.mu.Lock()
	entry, ok := d.cache[key]
	if ok {
		delete(d.cache, key)
	}
	d.mu.Unlock()
	if ok {
		_ = d.deleteInstallationToken(context.Background(), entry.token)
	}
}
