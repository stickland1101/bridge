package credbroker

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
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

// DirectGit is the opt-in GitHub App direct-mint plane. The broker holds the
// App private key in the encrypted keystore, signs a short-lived RS256 JWT and
// exchanges it for a one-hour installation token narrowed to exactly one
// repository id. Fetch/read and push/write tokens are minted separately.
// Fetched tokens are delivered in memory only, cached until shortly before
// expiry, audited by SHA-256 fingerprint only, and revocable with DELETE.
type DirectGit struct {
	store   *Store
	audit   *AuditLog
	entries map[string]Entry
	client  *http.Client
	now     func() time.Time

	cacheMu sync.Mutex
	cache   map[string]directToken
	repoIDs map[string]int64

	locks keyedMutex
}

type directToken struct {
	value     string
	fp        string
	expiresAt time.Time
	access    string
}

type directAuditMeta struct {
	cap   *Capability
	actor string
}

const (
	directMintPath       = "/v1/direct/git/mint"
	directTokenLifetime  = time.Hour
	directCacheSkew      = 5 * time.Minute
	directJWTClockSkew   = 60 * time.Second
	directJWTLifetime    = 9 * time.Minute
	directHTTPTimeout    = 15 * time.Second
	directMaxBody        = 64 << 10
	directMaxResponseLen = 1 << 20
)

func NewDirectGit(store *Store, audit *AuditLog, entries map[string]Entry) *DirectGit {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Fail closed on ambient proxy settings.
	tr.Proxy = nil
	return &DirectGit{
		store: store, audit: audit, entries: entries,
		client: &http.Client{Transport: tr, Timeout: directHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cache: map[string]directToken{}, repoIDs: map[string]int64{},
	}
}

func (d *DirectGit) clock() time.Time {
	if d != nil && d.now != nil {
		return d.now()
	}
	if d != nil && d.store != nil {
		return d.store.clock()
	}
	return time.Now()
}

func parseRSAPrivateKeyPEM(pemText string) (*rsa.PrivateKey, error) {
	block, rest := pem.Decode([]byte(strings.TrimSpace(pemText)))
	if block == nil {
		return nil, errors.New("no PEM block")
	}
	if strings.TrimSpace(string(rest)) != "" {
		return nil, errors.New("trailing data after PEM block")
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("invalid PKCS#1 RSA private key")
		}
		key = k
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("invalid PKCS#8 private key")
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("PKCS#8 key is not RSA")
		}
		key = rk
	default:
		return nil, errors.New("unsupported PEM private key type")
	}
	if key.N.BitLen() < 2048 {
		return nil, errors.New("RSA private key is weaker than 2048 bits")
	}
	return key, nil
}

func signAppJWT(e Entry, now time.Time) (string, error) {
	key, err := e.AppPrivateKey()
	if err != nil {
		return "", err
	}
	priv, err := parseRSAPrivateKeyPEM(key)
	if err != nil {
		return "", err
	}
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	iat := now.Add(-directJWTClockSkew).Unix()
	exp := now.Add(directJWTLifetime).Unix()
	claims, _ := json.Marshal(map[string]any{"iat": iat, "exp": exp, "iss": e.AppID})
	signing := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("JWT signing failed")
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func tokenFingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func directAccessForOp(op string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case OpFetch:
		return "read", true
	case OpPush:
		return "write", true
	default:
		return "", false
	}
}

func normalizeDirectRepo(raw string) (string, error) {
	if err := ValidateExactRepoBinding(raw); err != nil {
		return "", err
	}
	owner, repo, err := parseRepoBinding(raw, false)
	if err != nil {
		return "", err
	}
	return owner + "/" + repo, nil
}

func (d *DirectGit) directEntry(name, repo, op string) (Entry, *Denial) {
	name = strings.TrimSpace(name)
	e, ok := d.entries[name]
	if !ok || e.KindOrDefault() != KindGitApp {
		return Entry{}, &Denial{Code: CodeEntryNotAllowed, Entry: name, Op: op, Scope: repo,
			Hint: "entry is not a git_app direct-mint entry"}
	}
	norm, err := normalizeDirectRepo(repo)
	if err != nil {
		return Entry{}, &Denial{Code: CodeRepoNotAllowed, Entry: name, Op: op, Scope: repo, Hint: err.Error()}
	}
	if norm != strings.ToLower(strings.TrimSpace(repo)) && norm+".git" != strings.ToLower(strings.TrimSpace(repo)) {
		return Entry{}, &Denial{Code: CodeRepoNotAllowed, Entry: name, Op: op, Scope: repo, Hint: "repository binding is not exact"}
	}
	return e, nil
}

func (d *DirectGit) resolveEntry(cap *Capability, explicit, repo, op string) (Entry, *Denial) {
	if cap == nil {
		return Entry{}, &Denial{Code: CodeTokenMissing, Entry: explicit, Op: op, Scope: repo, Hint: "no capability"}
	}
	if strings.TrimSpace(explicit) == "" {
		var candidates []string
		for _, g := range cap.Grants {
			e, ok := d.entries[g.Entry]
			if !ok || e.KindOrDefault() != KindGitApp {
				continue
			}
			if sameRepoBinding(cap.Repo, repo) {
				candidates = append(candidates, g.Entry)
			}
		}
		if len(candidates) == 0 {
			return Entry{}, &Denial{Code: CodeEntryNotAllowed, Entry: explicit, Op: op, Scope: repo,
				Hint: "capability has no git_app grant for the requested repository"}
		}
		if len(candidates) > 1 {
			return Entry{}, &Denial{Code: CodeBadRequest, Op: op, Scope: repo,
				Hint: "multiple git_app entries in capability; specify entry"}
		}
		explicit = candidates[0]
	}
	return d.directEntry(explicit, repo, op)
}

func (s *Server) EnableDirectGit() {
	d := NewDirectGit(s.Store, s.Audit, s.entries)
	s.DirectGit = d
	if s.Git != nil {
		s.Git.direct = d
	}
}

func (d *DirectGit) apiCall(ctx context.Context, method, apiBase, path, bearer string, body []byte, want ...int) (int, []byte, error) {
	base, err := url.Parse(strings.TrimRight(apiBase, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" || base.User != nil {
		return 0, nil, errors.New("configured GitHub API base is invalid")
	}
	u := *base
	if p, q, ok := strings.Cut(path, "?"); ok {
		u.Path = strings.TrimRight(u.Path, "/") + p
		u.RawQuery = q
	} else {
		u.Path = strings.TrimRight(u.Path, "/") + path
		u.RawQuery = ""
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytesReader(body))
	if err != nil {
		return 0, nil, errors.New("GitHub API request build failed")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "cred-broker-direct-git")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, nil, errors.New("GitHub API request failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, directMaxResponseLen+1))
	if err != nil {
		return resp.StatusCode, nil, errors.New("GitHub API response unreadable")
	}
	if len(raw) > directMaxResponseLen {
		return resp.StatusCode, nil, errors.New("GitHub API response too large")
	}
	if len(want) > 0 {
		ok := false
		for _, code := range want {
			if resp.StatusCode == code {
				ok = true
				break
			}
		}
		if !ok {
			return resp.StatusCode, raw, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
		}
	} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, raw, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}
	return resp.StatusCode, raw, nil
}

func bytesReader(b []byte) io.Reader {
	if b == nil {
		return nil
	}
	return strings.NewReader(string(b))
}

func (d *DirectGit) repositoryID(ctx context.Context, e Entry, repo, jwt string) (int64, error) {
	key := e.Name + "\x00" + repo
	d.cacheMu.Lock()
	id, ok := d.repoIDs[key]
	d.cacheMu.Unlock()
	if ok && id > 0 {
		return id, nil
	}
	for page := 1; page <= 5; page++ {
		path := "/app/installations/" + strconv.FormatInt(e.InstallID, 10) +
			"/repositories?per_page=100&page=" + strconv.Itoa(page)
		_, raw, err := d.apiCall(ctx, http.MethodGet, e.APIBase, path, jwt, nil, http.StatusOK)
		if err != nil {
			break
		}
		var list struct {
			TotalCount   int `json:"total_count"`
			Repositories []struct {
				ID       int64  `json:"id"`
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			break
		}
		for _, r := range list.Repositories {
			if r.ID > 0 && strings.EqualFold(r.FullName, repo) {
				d.cacheMu.Lock()
				d.repoIDs[key] = r.ID
				d.cacheMu.Unlock()
				return r.ID, nil
			}
		}
		if len(list.Repositories) < 100 || (list.TotalCount > 0 && page*100 >= list.TotalCount) {
			break
		}
	}
	parts := strings.SplitN(repo, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return 0, errors.New("repository binding is malformed")
	}
	path := "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	_, raw, err := d.apiCall(ctx, http.MethodGet, e.APIBase, path, jwt, nil, http.StatusOK)
	if err != nil {
		return 0, errors.New("repository lookup failed")
	}
	var info struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	}
	if err := json.Unmarshal(raw, &info); err != nil || info.ID <= 0 {
		return 0, errors.New("repository lookup returned no id")
	}
	if info.FullName != "" && !strings.EqualFold(info.FullName, repo) {
		return 0, errors.New("repository lookup returned a different repository")
	}
	d.cacheMu.Lock()
	d.repoIDs[key] = info.ID
	d.cacheMu.Unlock()
	return info.ID, nil
}

func (d *DirectGit) auditDirect(e Entry, repo, op, access, fp string, cached bool, expires time.Time, meta directAuditMeta) *Denial {
	ev := Event{Actor: meta.actor, Event: "direct_git.mint", Entry: e.Name,
		Kind: KindGitApp, Op: op, Scope: repo, Repo: repo,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("access=%s cached=%v expires_at=%s token_fp=%s", access, cached, expires.UTC().Format(time.RFC3339), fp)}
	if meta.actor == "" {
		ev.Actor = "lane"
	}
	if meta.cap != nil {
		ev.TokenID = meta.cap.ID
		ev.Trace, ev.Session, ev.Lane = meta.cap.Trace, meta.cap.Session, meta.cap.Lane
		ev.Backend, ev.Lease = meta.cap.Backend, meta.cap.Lease
	}
	if err := d.audit.Write(ev); err != nil {
		return &Denial{Code: CodeAuditDown, Entry: e.Name, Op: op, Scope: repo,
			Hint: "audit unavailable; refusing to hand out direct credential"}
	}
	return nil
}

func (d *DirectGit) mintToken(ctx context.Context, e Entry, repo, op string, meta directAuditMeta) (string, string, bool, time.Time, *Denial) {
	access, ok := directAccessForOp(op)
	if !ok {
		return "", "", false, time.Time{}, &Denial{Code: CodeOpNotAuthorized, Entry: e.Name, Op: op, Scope: repo,
			Hint: "unsupported direct git operation"}
	}
	key := e.Name + "\x00" + repo + "\x00" + access
	unlock := d.locks.lock(key)
	defer unlock()
	now := d.clock()
	d.cacheMu.Lock()
	cached, hit := d.cache[key]
	if hit && !cached.expiresAt.Add(-directCacheSkew).After(now) {
		delete(d.cache, key)
		hit = false
	}
	d.cacheMu.Unlock()
	if hit {
		if ad := d.auditDirect(e, repo, op, access, cached.fp, true, cached.expiresAt, meta); ad != nil {
			d.cacheMu.Lock()
			if cur, ok := d.cache[key]; ok && cur.value == cached.value {
				delete(d.cache, key)
			}
			d.cacheMu.Unlock()
			_ = d.revokeUpstreamToken(ctx, e, cached.value)
			return "", "", false, time.Time{}, ad
		}
		return cached.value, cached.fp, true, cached.expiresAt, nil
	}
	jwt, err := signAppJWT(e, now)
	if err != nil {
		return "", "", false, time.Time{}, &Denial{Code: CodeUpstreamError, Entry: e.Name, Op: op, Scope: repo,
			Hint: "App private key unavailable or invalid"}
	}
	repoID, err := d.repositoryID(ctx, e, repo, jwt)
	if err != nil {
		return "", "", false, time.Time{}, &Denial{Code: CodeUpstreamError, Entry: e.Name, Op: op, Scope: repo,
			Hint: "installation repository lookup failed"}
	}
	body, _ := json.Marshal(map[string]any{
		"repository_ids": []int64{repoID},
		"permissions":    map[string]string{"contents": access},
	})
	path := "/app/installations/" + strconv.FormatInt(e.InstallID, 10) + "/access_tokens"
	_, raw, err := d.apiCall(ctx, http.MethodPost, e.APIBase, path, jwt, body, http.StatusCreated)
	if err != nil {
		return "", "", false, time.Time{}, &Denial{Code: CodeUpstreamError, Entry: e.Name, Op: op, Scope: repo,
			Hint: "installation token mint failed"}
	}
	var minted struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &minted); err != nil || strings.TrimSpace(minted.Token) == "" ||
		strings.ContainsAny(minted.Token, "\r\n\t ") || len(minted.Token) > 4096 {
		return "", "", false, time.Time{}, &Denial{Code: CodeUpstreamError, Entry: e.Name, Op: op, Scope: repo,
			Hint: "installation token response invalid"}
	}
	expires := now.Add(directTokenLifetime)
	if rawExp := strings.TrimSpace(minted.ExpiresAt); rawExp != "" {
		parsed, perr := time.Parse(time.RFC3339, rawExp)
		if perr != nil || !parsed.After(now) {
			_ = d.revokeUpstreamToken(ctx, e, minted.Token)
			return "", "", false, time.Time{}, &Denial{Code: CodeUpstreamError, Entry: e.Name, Op: op, Scope: repo,
				Hint: "installation token expiry invalid"}
		}
		if parsed.After(expires) {
			parsed = expires
		}
		expires = parsed
	}
	fp := tokenFingerprint(minted.Token)
	if ad := d.auditDirect(e, repo, op, access, fp, false, expires, meta); ad != nil {
		_ = d.revokeUpstreamToken(ctx, e, minted.Token)
		return "", "", false, time.Time{}, ad
	}
	d.cacheMu.Lock()
	d.cache[key] = directToken{value: minted.Token, fp: fp, expiresAt: expires, access: access}
	d.cacheMu.Unlock()
	return minted.Token, fp, false, expires, nil
}

// MintForRelay is the broker-internal credential source for the git relay.
// Push/write tokens are never exposed on the lane-facing mint route.
func (d *DirectGit) MintForRelay(ctx context.Context, entryName, repo, op string) (string, *Denial) {
	e, deny := d.directEntry(entryName, repo, op)
	if deny != nil {
		return "", deny
	}
	norm, err := normalizeDirectRepo(repo)
	if err != nil {
		return "", &Denial{Code: CodeRepoNotAllowed, Entry: entryName, Op: op, Scope: repo, Hint: err.Error()}
	}
	token, _, _, _, deny := d.mintToken(ctx, e, norm, op, directAuditMeta{actor: "broker"})
	if deny != nil {
		return "", deny
	}
	return token, nil
}

func (d *DirectGit) revokeUpstreamToken(ctx context.Context, e Entry, token string) error {
	path := "/app/installations/" + strconv.FormatInt(e.InstallID, 10) + "/access_tokens"
	_, _, err := d.apiCall(ctx, http.MethodDelete, e.APIBase, path, token, nil, http.StatusNoContent)
	return err
}

func (d *DirectGit) revoke(ctx context.Context, e Entry, repo, op string, meta directAuditMeta) (bool, string, *Denial) {
	access, ok := directAccessForOp(op)
	if !ok {
		return false, "", &Denial{Code: CodeOpNotAuthorized, Entry: e.Name, Op: op, Scope: repo, Hint: "unsupported direct git operation"}
	}
	key := e.Name + "\x00" + repo + "\x00" + access
	unlock := d.locks.lock(key)
	defer unlock()
	d.cacheMu.Lock()
	cached, ok := d.cache[key]
	if ok {
		delete(d.cache, key)
	}
	d.cacheMu.Unlock()
	if !ok {
		return false, "", nil
	}
	if err := d.revokeUpstreamToken(ctx, e, cached.value); err != nil {
		return false, "", &Denial{Code: CodeUpstreamError, Entry: e.Name, Op: op, Scope: repo,
			Hint: "upstream token revocation failed"}
	}
	ev := Event{Actor: meta.actor, Event: "direct_git.revoke", Entry: e.Name, Kind: KindGitApp,
		Op: op, Scope: repo, Repo: repo, Decision: "allow", Result: "ok",
		Detail: "access=" + access + " token_fp=" + cached.fp}
	if ev.Actor == "" {
		ev.Actor = "lane"
	}
	if meta.cap != nil {
		ev.TokenID = meta.cap.ID
		ev.Trace, ev.Session, ev.Lane = meta.cap.Trace, meta.cap.Session, meta.cap.Lane
		ev.Backend, ev.Lease = meta.cap.Backend, meta.cap.Lease
	}
	if err := d.audit.Write(ev); err != nil {
		return false, "", &Denial{Code: CodeAuditDown, Entry: e.Name, Op: op, Scope: repo,
			Hint: "audit unavailable after direct credential revocation"}
	}
	return true, cached.fp, nil
}

func (d *DirectGit) writeDeny(w http.ResponseWriter, cap *Capability, deny *Denial, method, path string) {
	ev := Event{Actor: "lane", Event: "direct_git.deny", Entry: deny.Entry, Kind: KindGitApp,
		Op: deny.Op, Scope: deny.Scope, Code: string(deny.Code), Decision: "deny", Result: "denied",
		Detail: "method=" + method + " path=" + path}
	if cap != nil {
		ev.TokenID = cap.ID
		ev.Trace, ev.Session, ev.Lane = cap.Trace, cap.Session, cap.Lane
		ev.Backend, ev.Lease, ev.Repo = cap.Backend, cap.Lease, cap.Repo
	}
	_ = d.audit.Write(ev)
	writeDenial(w, statusFor(deny.Code), deny)
}

func readDirectMintRequest(r *http.Request) (entry, repo, op string, deny *Denial) {
	var req struct {
		Entry string `json:"entry"`
		Repo  string `json:"repo"`
		Op    string `json:"op"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, directMaxBody+1))
	if err != nil || len(raw) > directMaxBody {
		return "", "", "", &Denial{Code: CodeBadRequest, Op: OpFetch, Hint: "request body invalid or too large"}
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return "", "", "", &Denial{Code: CodeBadRequest, Op: OpFetch, Hint: "bad json"}
	}
	entry = strings.TrimSpace(req.Entry)
	op = strings.ToLower(strings.TrimSpace(req.Op))
	if op == "" {
		op = OpFetch
	}
	repo, err = normalizeDirectRepo(req.Repo)
	if err != nil {
		return entry, "", op, &Denial{Code: CodeRepoNotAllowed, Entry: entry, Op: op, Scope: req.Repo, Hint: err.Error()}
	}
	return entry, repo, op, nil
}

func (d *DirectGit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if d == nil || d.store == nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path != directMintPath {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		d.writeDeny(w, nil, &Denial{Code: CodeBadRequest, Op: OpFetch, Hint: "POST or DELETE only"}, r.Method, r.URL.Path)
		return
	}
	token := tokenFromRequest(r)
	repoRaw := ""
	// Parse body before auth only to get entry; never echo its content.
	entry, repo, op, deny := readDirectMintRequest(r)
	_ = repoRaw
	if deny != nil {
		d.writeDeny(w, nil, deny, r.Method, r.URL.Path)
		return
	}
	// Resolve an implicit single git_app entry before capability authorization.
	capRec, _ := d.store.Lookup(token)
	resolved, rdeny := d.resolveEntry(capRec, entry, repo, op)
	if rdeny != nil {
		d.writeDeny(w, capRec, rdeny, r.Method, r.URL.Path)
		return
	}
	capRec, deny = d.store.AuthorizeOp(token, resolved.Name, repo, op)
	if deny != nil {
		d.writeDeny(w, capRec, deny, r.Method, r.URL.Path)
		return
	}
	meta := directAuditMeta{cap: capRec, actor: "lane"}
	if r.Method == http.MethodDelete {
		revoked, fp, deny := d.revoke(r.Context(), resolved, repo, op, meta)
		if deny != nil {
			d.writeDeny(w, capRec, deny, r.Method, r.URL.Path)
			return
		}
		resp := map[string]any{"revoked": revoked, "entry": resolved.Name, "repo": repo, "op": op}
		if fp != "" {
			resp["token_fingerprint"] = fp
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	access, ok := directAccessForOp(op)
	if !ok || access != "read" {
		d.writeDeny(w, capRec, &Denial{Code: CodeOpNotAuthorized, Entry: resolved.Name, Op: op, Scope: repo,
			Hint: "lane direct mint is fetch/read only; push credentials stay broker-internal"}, r.Method, r.URL.Path)
		return
	}
	tok, fp, cached, expires, deny := d.mintToken(r.Context(), resolved, repo, op, meta)
	if deny != nil {
		d.writeDeny(w, capRec, deny, r.Method, r.URL.Path)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token": tok, "token_fingerprint": fp, "entry": resolved.Name, "repo": repo,
		"op": op, "access": access, "expires_at": expires.UTC().Format(time.RFC3339), "cached": cached,
	})
}
