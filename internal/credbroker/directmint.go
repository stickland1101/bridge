package credbroker

import (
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
	"time"
)

// DirectMintPath is the capability-gated data-plane route that exchanges a
// broker capability for a short-lived GitHub App installation token. The route
// is mounted only when the operator turns direct_mint on; while off it does not
// exist (the data plane's catch-all answers 404).
const DirectMintPath = "/v1/git/mint"

// DirectKeyRef is the keystore entry holding the GitHub App private key as
// base64-encoded PEM. The value is resolved through KeyStore.ResolveEntrySecret
// (the only read path), decoded only in memory to sign a JWT, and never
// persisted, echoed, or included in an error or audit row.
const DirectKeyRef = "git/bridge-cred-direct"

const defaultDirectEntry = "git/github"
const defaultDirectAPIBase = "https://api.github.com"
const directJWTMaxLifetime = 10 * time.Minute

// DirectMintConfig configures the direct installation-token mint endpoint.
type DirectMintConfig struct {
	AppID      string
	InstallID  string
	Entry      string
	KeyRef     string
	APIBase    string
	HTTPClient *http.Client
}

// DirectMint exchanges a broker git capability for a GitHub App installation
// token scoped to one repository and one permission set (fetch -> contents
// read, push -> contents write). It is mounted on the data plane only.
type DirectMint struct {
	store     *Store
	keys      *KeyStore
	audit     *AuditLog
	entries   map[string]Entry
	appID     string
	installID string
	entryName string
	keyRef    string
	apiBase   string
	client    *http.Client
}

func NewDirectMint(keys *KeyStore, audit *AuditLog, cfg DirectMintConfig) (*DirectMint, error) {
	if keys == nil {
		return nil, errors.New("cred-broker: direct mint requires the keystore")
	}
	appID, err := canonicalDirectID(cfg.AppID)
	if err != nil {
		return nil, err
	}
	installID, err := canonicalDirectID(cfg.InstallID)
	if err != nil {
		return nil, err
	}
	entryName := strings.TrimSpace(cfg.Entry)
	if entryName == "" {
		entryName = defaultDirectEntry
	}
	keyRef := strings.TrimSpace(cfg.KeyRef)
	if keyRef == "" {
		keyRef = DirectKeyRef
	}
	apiBase := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if apiBase == "" {
		apiBase = defaultDirectAPIBase
	}
	u, err := url.Parse(apiBase)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return nil, errors.New("cred-broker: direct mint API base must be an http(s) URL")
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &DirectMint{
		keys: keys, audit: audit, appID: appID, installID: installID,
		entryName: entryName, keyRef: keyRef, apiBase: apiBase, client: client,
	}, nil
}

// EnableDirectMint mounts the direct installation-token route. It is an
// explicit operator opt-in (config.direct_mint); NewServer never calls it.
func (s *Server) EnableDirectMint(cfg DirectMintConfig) error {
	dm, err := NewDirectMint(s.Keys, s.Audit, cfg)
	if err != nil {
		return err
	}
	dm.store = s.Store
	dm.entries = s.entries
	s.DirectMint = dm
	return nil
}

func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// normalizeDirectID parses a decimal GitHub App/installation identifier and
// returns its canonical decimal form. Leading zeros are normalized away here;
// canonicalDirectID is the config-facing check that refuses them outright.
func normalizeDirectID(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !digitsOnly(s) {
		return "", errors.New("cred-broker: direct mint requires numeric app id and installation id")
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return "", errors.New("cred-broker: direct mint id is out of range")
	}
	return strconv.FormatUint(n, 10), nil
}

func canonicalDirectID(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	canonical, err := normalizeDirectID(s)
	if err != nil {
		return "", err
	}
	if canonical != s {
		return "", errors.New("cred-broker: direct mint ids must not have leading zeros")
	}
	return canonical, nil
}

type directMintRequest struct {
	Repo string `json:"repo"`
	Op   string `json:"op"`
}

type directMintResponse struct {
	Token       string            `json:"token"`
	ExpiresAt   string            `json:"expires_at"`
	Repo        string            `json:"repo"`
	Op          string            `json:"op"`
	Permissions map[string]string `json:"permissions"`
}

type githubInstallationTokenResponse struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

func (d *DirectMint) deny(w http.ResponseWriter, cap *Capability, denial *Denial, r *http.Request) {
	d.denyStatus(w, cap, denial, r, statusFor(denial.Code))
}

func (d *DirectMint) denyStatus(w http.ResponseWriter, cap *Capability, denial *Denial, r *http.Request, status int) {
	ev := eventFor(cap)
	ev.Event = "deny"
	ev.Entry = denial.Entry
	ev.Op = denial.Op
	ev.Scope = denial.Scope
	ev.Decision = "deny"
	ev.Result = "denied"
	ev.Code = string(denial.Code)
	ev.Detail = "method=" + r.Method + " path=" + r.URL.Path
	_ = d.audit.Write(ev)
	writeDenial(w, status, denial)
}

func (d *DirectMint) auditMint(cap *Capability, entry, repo, op, decision, result, code, detail string) error {
	ev := eventFor(cap)
	ev.Event = "use.git.mint"
	ev.Entry = entry
	ev.Op = op
	ev.Scope = repo
	ev.Repo = repo
	ev.Decision = decision
	ev.Result = result
	ev.Code = code
	ev.Detail = detail
	return d.audit.Write(ev)
}

func (d *DirectMint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		d.denyStatus(w, nil, &Denial{Code: CodeMethodNotAllowed, Entry: d.entryName,
			Hint: "direct mint requires POST"}, r, http.StatusMethodNotAllowed)
		return
	}
	entry, ok := d.entries[d.entryName]
	if !ok || !isGitHubEntry(entry) {
		d.deny(w, nil, &Denial{Code: CodeEntryNotAllowed, Entry: d.entryName,
			Hint: "direct mint entry is not a GitHub git entry"}, r)
		return
	}
	var req directMintRequest
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	defer body.Close()
	dec := json.NewDecoder(body)
	if err := dec.Decode(&req); err != nil {
		d.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: d.entryName,
			Hint: "malformed mint request"}, r)
		return
	}
	op := strings.ToLower(strings.TrimSpace(req.Op))
	if op != OpFetch && op != OpPush {
		d.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: d.entryName, Op: op,
			Hint: "op must be fetch or push"}, r)
		return
	}
	owner, repoName, err := parseRepoBinding(req.Repo, false)
	if err != nil {
		d.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: d.entryName, Op: op,
			Hint: "repo must be exact owner/repo"}, r)
		return
	}
	repo := owner + "/" + repoName

	token := tokenFromRequest(r)
	cap, denial := d.storeAuthorize(token, entry.Name, repo, op)
	if denial != nil {
		d.deny(w, cap, denial, r)
		return
	}
	// Account for the mint before resolving the key or calling GitHub: an
	// unattributable mint must fail closed.
	if err := d.auditMint(cap, entry.Name, repo, op, "allow", "ok", "",
		"repo="+repo+" op="+op+" key_ref="+d.keyRef); err != nil {
		d.deny(w, cap, &Denial{Code: CodeAuditDown, Entry: entry.Name, Op: op,
			Hint: "audit log unavailable; refusing the request"}, r)
		return
	}

	rawKey, err := d.keys.ResolveEntrySecret(d.keyRef)
	if err != nil {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" key_ref="+d.keyRef+" detail=upstream credential unavailable")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream credential unavailable"})
		return
	}
	d.audit.AddSecret(rawKey)
	key, err := parseDirectPrivateKey(rawKey)
	if err != nil {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" key_ref="+d.keyRef+" detail=upstream credential invalid")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream credential unavailable"})
		return
	}
	jwt, err := signDirectAppJWT(key, d.appID, time.Now().UTC())
	if err != nil {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" key_ref="+d.keyRef+" detail=upstream credential unavailable")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream credential unavailable"})
		return
	}
	contents := "read"
	if op == OpPush {
		contents = "write"
	}
	permissions := map[string]string{"contents": contents, "metadata": "read"}
	upReqBody, _ := json.Marshal(map[string]any{
		"repositories": []string{repoName},
		"permissions":  permissions,
	})
	endpoint := fmt.Sprintf("%s/app/installations/%s/access_tokens", d.apiBase, d.installID)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, strings.NewReader(string(upReqBody)))
	if err != nil {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" detail=upstream request failed")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream request failed"})
		return
	}
	upReq.Header.Set("Accept", "application/vnd.github+json")
	upReq.Header.Set("Authorization", "Bearer "+jwt)
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	upReq.Header.Set("User-Agent", "cred-broker-direct-mint")
	upResp, err := d.client.Do(upReq)
	if err != nil {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" detail=upstream request failed")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream request failed"})
		return
	}
	defer upResp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(upResp.Body, 1<<20))
	if upResp.StatusCode != http.StatusCreated {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" detail=upstream request failed")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream request failed"})
		return
	}
	var minted githubInstallationTokenResponse
	if err := json.Unmarshal(respRaw, &minted); err != nil || strings.TrimSpace(minted.Token) == "" {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" detail=upstream request failed")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream request failed"})
		return
	}
	mintedToken := strings.TrimSpace(minted.Token)
	d.audit.AddSecret(mintedToken)
	expires, err := time.Parse(time.RFC3339, strings.TrimSpace(minted.ExpiresAt))
	if err != nil || !expires.After(time.Now().UTC()) ||
		expires.After(time.Now().UTC().Add(time.Hour+5*time.Minute)) ||
		strings.ContainsAny(mintedToken, "\r\n") {
		_ = d.auditMint(cap, entry.Name, repo, op, "allow", "error", string(CodeUpstreamError),
			"repo="+repo+" op="+op+" detail=upstream request failed")
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeUpstreamError, Entry: entry.Name,
			Op: op, Hint: "upstream request failed"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(directMintResponse{
		Token: mintedToken, ExpiresAt: expires.UTC().Format(time.RFC3339),
		Repo: repo, Op: op, Permissions: permissions,
	})
}

func (d *DirectMint) storeAuthorize(token, entry, repo, op string) (*Capability, *Denial) {
	cap, denial := d.store.AuthorizeOp(token, entry, repo, op)
	if denial != nil {
		return cap, denial
	}
	g := cap.grant(entry)
	if g == nil {
		return cap, &Denial{Code: CodeEntryNotAllowed, Entry: entry, Op: op,
			Hint: "entry is not in this capability"}
	}
	// Installation tokens are repository-wide and cannot encode ref or
	// force/delete restrictions. Refuse any scoped grant instead of minting a
	// broader contents:write token than the capability allows.
	if len(g.RefAllow) > 0 || len(g.RefDeny) > 0 || strings.TrimSpace(g.MergeRef) != "" ||
		g.AllowIntegration || g.Force || g.Delete {
		return cap, &Denial{Code: CodeScopeExceeded, Entry: entry, Op: op, Scope: repo,
			Hint: "direct mint cannot enforce ref-scoped or force/delete grants"}
	}
	return cap, nil
}

func parseDirectPrivateKey(raw string) (*rsa.PrivateKey, error) {
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(raw))
		if err != nil {
			return nil, errors.New("cred-broker: invalid direct private key encoding")
		}
	}
	block, _ := pem.Decode(decoded)
	if block == nil || !strings.Contains(block.Type, "PRIVATE KEY") {
		return nil, errors.New("cred-broker: invalid direct private key PEM")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("cred-broker: unsupported direct private key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("cred-broker: direct private key must be RSA")
	}
	return key, nil
}

func signDirectAppJWT(key *rsa.PrivateKey, appID string, now time.Time) (string, error) {
	canonicalAppID, err := normalizeDirectID(appID)
	if err != nil {
		return "", err
	}
	head, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", errors.New("cred-broker: direct app JWT header marshal failed")
	}
	payload, err := json.Marshal(map[string]any{
		"iss": json.Number(canonicalAppID),
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(directJWTMaxLifetime - time.Minute).Unix(),
	})
	if err != nil {
		return "", errors.New("cred-broker: direct app JWT payload marshal failed")
	}
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString(head) + "." + enc.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("cred-broker: direct private key signing failed")
	}
	return signing + "." + enc.EncodeToString(sig), nil
}
