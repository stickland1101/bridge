package credbroker

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ManifestWindow implements the GitHub App manifest single-window wizard's
// server leg. It is mounted on the broker admin socket only and only when
// explicitly enabled (config.manifest_window, default off):
//
//	POST /app-manifests/{code}/conversions
//
// exchanges the one-time manifest code with GitHub and writes the returned
// AppID + RSA private key straight into the encrypted keystore. The private
// key exists only in memory for this request: it is never logged, echoed or
// written to a temporary file. No decrypt/resolve route is added.
type ManifestWindow struct {
	keys    *KeyStore
	audit   *AuditLog
	apiBase string
	client  *http.Client
}

const (
	defaultManifestGitHubAPIBase = "https://api.github.com"
	manifestPathPrefix           = "/app-manifests/"
	manifestPathSuffix           = "/conversions"
	manifestConversionMaxBody    = 1 << 20
)

var manifestCodePattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,256}$`)

// NewManifestWindow builds the conversion handler. apiBase empty selects the
// public GitHub API; plain http is accepted only for loopback test upstreams.
func NewManifestWindow(keys *KeyStore, audit *AuditLog, apiBase string) (*ManifestWindow, error) {
	if keys == nil {
		return nil, fmt.Errorf("cred-broker: manifest window requires keystore")
	}
	base := strings.TrimSpace(apiBase)
	if base == "" {
		base = defaultManifestGitHubAPIBase
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("cred-broker: github_api_base must be an http(s) origin")
	}
	if u.Scheme == "http" && !isLoopbackManifestHost(u.Hostname()) {
		return nil, fmt.Errorf("cred-broker: github_api_base must use https (plain http only for loopback)")
	}
	tr, ok := http.DefaultTransport.(*http.Transport)
	var transport *http.Transport
	if ok {
		transport = tr.Clone()
		// Fail closed on ambient proxies: the conversion carries a one-time
		// code and returns a private key, so it must go straight to GitHub.
		transport.Proxy = nil
	} else {
		transport = &http.Transport{Proxy: nil}
	}
	return &ManifestWindow{
		keys:    keys,
		audit:   audit,
		apiBase: strings.TrimRight(base, "/"),
		client: &http.Client{
			Transport: transport,
			Timeout:   15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// EnableManifestWindow mounts the opt-in manifest conversion route on the
// admin socket. Calling it is an explicit operator decision; while it is not
// called the admin mux answers /app-manifests/... with 404.
func (s *Server) EnableManifestWindow(apiBase string) error {
	mw, err := NewManifestWindow(s.Keys, s.Audit, apiBase)
	if err != nil {
		return err
	}
	s.ManifestWindow = mw
	return nil
}

func isLoopbackManifestHost(h string) bool {
	switch strings.ToLower(strings.TrimSpace(h)) {
	case "127.0.0.1", "::1", "localhost":
		return true
	default:
		return false
	}
}

type manifestConversionRequest struct {
	Actor   string `json:"actor"`
	Name    string `json:"name,omitempty"`
	Replace bool   `json:"replace,omitempty"`
}

type manifestConversionResponse struct {
	ID      int64  `json:"id"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	PEM     string `json:"pem"`
	HTMLURL string `json:"html_url"`
}

func manifestCodeFromPath(p string) (string, bool) {
	if !strings.HasPrefix(p, manifestPathPrefix) || !strings.HasSuffix(p, manifestPathSuffix) {
		return "", false
	}
	code := strings.TrimSuffix(strings.TrimPrefix(p, manifestPathPrefix), manifestPathSuffix)
	if !manifestCodePattern.MatchString(code) {
		return "", false
	}
	return code, true
}

// validateManifestPrivateKeyPEM accepts the RSA private key GitHub returns
// (PKCS#1 "RSA PRIVATE KEY" or PKCS#8 "PRIVATE KEY"), requires >=2048 bits and
// checks the key is internally consistent. It never includes key material in
// the error.
func validateManifestPrivateKeyPEM(pemText string) error {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return fmt.Errorf("git_app secret must be an RSA private key PEM")
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return fmt.Errorf("git_app secret must be a valid RSA private key PEM")
		}
		key = k
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return fmt.Errorf("git_app secret must be a valid RSA private key PEM")
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return fmt.Errorf("git_app secret must be an RSA private key PEM")
		}
		key = rk
	default:
		return fmt.Errorf("git_app secret must be an RSA private key PEM")
	}
	if key.N == nil || key.N.BitLen() < 2048 {
		return fmt.Errorf("git_app secret RSA key must be at least 2048 bits")
	}
	if err := key.Validate(); err != nil {
		return fmt.Errorf("git_app secret RSA key is invalid")
	}
	return nil
}

func manifestEntryName(slug string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(slug)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-.")
	if s == "" {
		s = "github"
	}
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-.")
		if s == "" {
			s = "github"
		}
	}
	name := "git_app/" + s
	if !keyNamePattern.MatchString(name) {
		return "git_app/github"
	}
	return name
}

func (m *ManifestWindow) writeAudit(actor, decision, result, code, entry, detail string) {
	if m.audit == nil {
		return
	}
	_ = m.audit.Write(Event{
		Actor: defaultKeyActor(actor), Event: "manifest.convert",
		Entry: entry, Kind: KindGitApp, Decision: decision, Result: result,
		Code: code, Detail: detail,
	})
}

func (m *ManifestWindow) convert(ctx context.Context, code string) (*manifestConversionResponse, string, error) {
	endpoint := m.apiBase + manifestPathPrefix + url.PathEscape(code) + manifestPathSuffix
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return nil, "request-invalid", fmt.Errorf("GitHub manifest conversion request is invalid")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "bridge-cred-broker")
	resp, err := m.client.Do(req)
	if err != nil {
		// Never include the wrapped error: it carries the URL (and one-time code).
		return nil, "upstream-unreachable", fmt.Errorf("GitHub manifest conversion failed: upstream unreachable")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, manifestConversionMaxBody+1))
	if err != nil {
		return nil, "upstream-read", fmt.Errorf("GitHub manifest conversion failed: upstream read error")
	}
	if len(raw) > manifestConversionMaxBody {
		return nil, "upstream-too-large", fmt.Errorf("GitHub manifest conversion failed: upstream response too large")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "upstream-status", fmt.Errorf("GitHub manifest conversion failed (HTTP %d)", resp.StatusCode)
	}
	var out manifestConversionResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, "upstream-json", fmt.Errorf("GitHub manifest conversion returned invalid JSON")
	}
	return &out, "", nil
}

func (m *ManifestWindow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeKeystoreJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	code, ok := manifestCodeFromPath(r.URL.Path)
	if !ok {
		writeKeystoreJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "not found"})
		return
	}
	var req manifestConversionRequest
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
			return
		}
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name != "" {
		if _, err := m.keys.Get(req.Name); err == nil && !req.Replace {
			m.writeAudit(req.Actor, "deny", "denied", "entry-exists", req.Name, "duplicate name refused before conversion")
			writeKeystoreJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "entry already exists"})
			return
		}
	}
	resp, codeName, err := m.convert(r.Context(), code)
	if err != nil {
		m.writeAudit(req.Actor, "deny", "denied", codeName, req.Name, "conversion failed")
		writeKeystoreJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	secret := resp.PEM
	resp.PEM = ""
	if resp.ID <= 0 || strings.TrimSpace(secret) == "" {
		m.writeAudit(req.Actor, "deny", "denied", "upstream-invalid", req.Name, "conversion response missing id or pem")
		writeKeystoreJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "GitHub manifest conversion returned incomplete credentials"})
		return
	}
	if err := validateManifestPrivateKeyPEM(secret); err != nil {
		m.writeAudit(req.Actor, "deny", "denied", "upstream-invalid", req.Name, "conversion response private key invalid")
		writeKeystoreJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "GitHub manifest conversion returned an invalid private key"})
		return
	}
	name := req.Name
	if name == "" {
		name = manifestEntryName(resp.Slug)
	}
	upstream := strings.TrimSpace(resp.HTMLURL)
	if !strings.HasPrefix(upstream, "https://") && !strings.HasPrefix(upstream, "http://") {
		upstream = "https://github.com"
		if strings.TrimSpace(resp.Slug) != "" {
			upstream += "/apps/" + url.PathEscape(strings.TrimSpace(resp.Slug))
		}
	}
	entry, err := m.keys.Put(req.Actor, KeyInput{
		Name:     name,
		Kind:     KindGitApp,
		AppID:    resp.ID,
		Upstream: upstream,
		Secret:   secret,
	}, req.Replace)
	if err != nil {
		m.writeAudit(req.Actor, "deny", "denied", "keystore-rejected", name, "keystore refused converted credentials")
		status := http.StatusBadRequest
		if errors.Is(err, ErrKeyExists) {
			status = http.StatusConflict
		}
		writeKeystoreJSON(w, status, map[string]any{"ok": false, "error": keystoreErrMessage(err)})
		return
	}
	if err := m.keys.Verify(entry.Name); err != nil {
		m.writeAudit(req.Actor, "deny", "denied", "verify-failed", entry.Name, "stored entry could not be decrypted")
		writeKeystoreJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "条目写入后不可解密，已保留现场"})
		return
	}
	m.writeAudit(req.Actor, "allow", "ok", "", entry.Name, fmt.Sprintf("app_id=%d version=%d", resp.ID, entry.Version))
	writeKeystoreJSON(w, http.StatusOK, map[string]any{"ok": true, "app_id": resp.ID, "entry": entry})
}
