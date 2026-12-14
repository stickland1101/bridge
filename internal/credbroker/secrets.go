package credbroker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Secret entry types. The keyring keeps a typed, encrypted payload so a
// multi-line PEM can live next to an App ID without ever being exposed as a
// log line, an argv element or an audit field.
const (
	SecretKindGitHubApp = "github_app"
	SecretKindGitPAT    = "git_pat"
	SecretKindAPIKey    = "api_key"
)

// DefaultGitHubAPIBase is the production installation-token endpoint. Tests
// point a SecretStore at a loopback mock instead; config refuses a non-loopback
// http:// base so a typo can never send an App JWT in clear text.
const DefaultGitHubAPIBase = "https://api.github.com"

// MasterKeyBytes is the AES-256 key length. Exported so the CLI and the deploy
// docs agree on exactly one number.
const MasterKeyBytes = 32

var (
	ErrSecretNotFound = errors.New("cred-secret: secret not found")
	ErrSecretExists   = errors.New("cred-secret: secret already exists")
)

// secretNamePattern keeps names safe as filenames/AAD components and as URLs in
// an entry's secret_ref. '/' is allowed for the cred/<type>/<slug> namespace.
var secretNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// SecretInput is the one-time import value. It is never returned by List.
type SecretInput struct {
	Name           string
	Type           string
	Upstream       string
	AppID          int64
	InstallationID int64
	PrivateKeyPEM  string
	Username       string
	Token          string
}

// SecretPayload is the decrypted payload. It only exists in memory for the
// duration of one broker request (or one CLI/import call).
type SecretPayload struct {
	AppID          int64  `json:"app_id,omitempty"`
	InstallationID int64  `json:"installation_id,omitempty"`
	PrivateKeyPEM  string `json:"private_key,omitempty"`
	Username       string `json:"username,omitempty"`
	Token          string `json:"token,omitempty"`
}

// SecretInfo is the metadata view: no private key, no token, only a
// non-reversible fingerprint and non-secret identifiers.
type SecretInfo struct {
	Name           string    `json:"name"`
	Type           string    `json:"type"`
	Upstream       string    `json:"upstream,omitempty"`
	AppID          int64     `json:"app_id,omitempty"`
	InstallationID int64     `json:"installation_id,omitempty"`
	Fingerprint    string    `json:"fingerprint"`
	Version        int       `json:"version"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type secretRecord struct {
	Name           string    `json:"name"`
	Type           string    `json:"type"`
	Upstream       string    `json:"upstream,omitempty"`
	AppID          int64     `json:"app_id,omitempty"`
	InstallationID int64     `json:"installation_id,omitempty"`
	Fingerprint    string    `json:"fingerprint"`
	Version        int       `json:"version"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Nonce          string    `json:"nonce"`
	Ciphertext     string    `json:"ciphertext"`
}

type secretFile struct {
	Version int             `json:"version"`
	Entries []*secretRecord `json:"entries"`
}

type cachedInstallationToken struct {
	Token     string
	ExpiresAt time.Time
	// Generation identifies the exact encrypted record that minted this
	// token. Re-import/re-create/rotate changes it, so an in-flight mint for
	// an old record can never populate the cache for its replacement.
	Generation string
}

// SecretResolver is the minimal contract the relays need. SecretStore
// implements it; tests can substitute a fake without touching relay internals.
type SecretResolver interface {
	Resolve(ctx context.Context, name string) (string, error)
}

// secretResolverSlot is an atomically replaceable resolver. Attaching the
// keyring before Serve is the expected order, but a hot attach must not race a
// request goroutine.
type secretResolverSlot struct{ v atomic.Value }

type secretResolverBox struct{ r SecretResolver }

func (s *secretResolverSlot) Set(r SecretResolver) {
	if r == nil {
		return
	}
	s.v.Store(secretResolverBox{r: r})
}

func (s *secretResolverSlot) Get() SecretResolver {
	v := s.v.Load()
	if v == nil {
		return nil
	}
	return v.(secretResolverBox).r
}

// SecretStore is the encrypted-at-rest keyring. Only AES-GCM ciphertext and
// non-secret metadata are written; the master key never is.
type SecretStore struct {
	mu      sync.Mutex
	path    string
	key     []byte
	audit   *AuditLog
	now     func() time.Time
	entries map[string]*secretRecord

	githubBase string
	client     *http.Client
	cache      map[string]cachedInstallationToken
}

// OpenSecretStore loads (or creates) the keyring. path == "" keeps it
// memory-only (tests). A nil/short key is refused here, and every existing
// entry is decrypted once on load so a wrong master key fails closed at
// startup instead of at the first lane request.
func OpenSecretStore(path string, masterKey []byte, audit *AuditLog) (*SecretStore, error) {
	if len(masterKey) != MasterKeyBytes {
		return nil, fmt.Errorf("cred-secret: master key must be %d bytes", MasterKeyBytes)
	}
	s := &SecretStore{
		path:       path,
		key:        append([]byte(nil), masterKey...),
		audit:      audit,
		now:        time.Now,
		entries:    map[string]*secretRecord{},
		githubBase: DefaultGitHubAPIBase,
		cache:      map[string]cachedInstallationToken{},
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	s.client = &http.Client{Transport: tr, Timeout: 30 * time.Second}
	if path == "" {
		return s, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("cred-secret: state dir: %w", err)
	}
	unlock, err := lockFile(path + ".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("cred-secret: keyring must not be a symlink")
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("cred-secret: keyring must be a regular file")
		}
		if fi.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("cred-secret: %s mode %04o is not 0600", path, fi.Mode().Perm())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("cred-secret: stat keyring: %w", err)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cred-secret: read keyring: %w", err)
	}
	var f secretFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("cred-secret: parse keyring: %w", err)
	}
	if f.Version != 0 && f.Version != 1 {
		return nil, fmt.Errorf("cred-secret: unsupported keyring version %d", f.Version)
	}
	for _, rec := range f.Entries {
		if rec == nil || rec.Name == "" {
			continue
		}
		if _, err := s.decryptLocked(rec); err != nil {
			// Do not echo the ciphertext or the key. The name is metadata.
			return nil, fmt.Errorf("cred-secret: cannot decrypt %q with the supplied master key", rec.Name)
		}
		s.entries[rec.Name] = rec
	}
	return s, nil
}

// SetClock is a test seam for token expiry/caching.
func (s *SecretStore) SetClock(f func() time.Time) {
	s.mu.Lock()
	s.now = f
	s.mu.Unlock()
}

func (s *SecretStore) clockLocked() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

// SetGitHubAPIBase points installation-token minting at a mock in tests. A
// non-loopback http:// base is refused: an App JWT must never travel in clear.
func (s *SecretStore) SetGitHubAPIBase(base string) error {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return fmt.Errorf("cred-secret: github api base is empty")
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("cred-secret: github api base must be http(s)")
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return fmt.Errorf("cred-secret: github api base over http must be loopback")
	}
	s.mu.Lock()
	s.githubBase = base
	s.mu.Unlock()
	return nil
}

func isLoopbackHost(h string) bool {
	return h == "127.0.0.1" || h == "::1" || h == "localhost"
}

// Put imports or updates one entry. replace=false is a strict import (duplicate
// -> ErrSecretExists); replace=true is an update (missing -> ErrSecretNotFound).
func (s *SecretStore) Put(actor string, in SecretInput, replace bool) (*SecretInfo, error) {
	payload, recMeta, err := validateSecretInput(in)
	if err != nil {
		return nil, err
	}
	actor = defaultActor(actor)

	s.mu.Lock()
	defer s.mu.Unlock()
	old, exists := s.entries[in.Name]
	if exists && !replace {
		return nil, fmt.Errorf("%w: %s", ErrSecretExists, in.Name)
	}
	if !exists && replace {
		return nil, fmt.Errorf("%w: %s", ErrSecretNotFound, in.Name)
	}
	now := s.clockLocked().UTC()
	rec := &secretRecord{
		Name: recMeta.Name, Type: recMeta.Type, Upstream: recMeta.Upstream,
		AppID: recMeta.AppID, InstallationID: recMeta.InstallationID,
		Fingerprint: recMeta.Fingerprint, Version: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if exists {
		rec.Version = old.Version + 1
		rec.CreatedAt = old.CreatedAt
	}
	if err := s.sealLocked(rec, payload); err != nil {
		return nil, err
	}
	s.entries[in.Name] = rec
	if err := s.saveLocked(); err != nil {
		if exists {
			s.entries[in.Name] = old
		} else {
			delete(s.entries, in.Name)
		}
		return nil, err
	}
	delete(s.cache, in.Name)
	event := "secret.import"
	if exists {
		event = "secret.update"
	}
	ev := Event{
		Actor: actor, Event: event, Entry: in.Name, Kind: rec.Type,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("version=%d fingerprint=%s", rec.Version, rec.Fingerprint),
	}
	if err := s.auditWrite(ev); err != nil {
		// Fail closed: put the previous value back rather than keeping an
		// unaudited change.
		if exists {
			s.entries[in.Name] = old
		} else {
			delete(s.entries, in.Name)
		}
		_ = s.saveLocked()
		return nil, err
	}
	s.scrubSecret(payload)
	return infoOf(rec), nil
}

// Delete removes one entry and all cached installation tokens for it. A lane
// that already holds a capability is refused on its next request because the
// entry is resolved on every hop.
func (s *SecretStore) Delete(actor, name string) error {
	actor = defaultActor(actor)
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.entries[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrSecretNotFound, name)
	}
	delete(s.entries, name)
	delete(s.cache, name)
	if err := s.saveLocked(); err != nil {
		s.entries[name] = old
		return err
	}
	if err := s.auditWrite(Event{
		Actor: actor, Event: "secret.delete", Entry: name, Kind: old.Type,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("version=%d fingerprint=%s", old.Version, old.Fingerprint),
	}); err != nil {
		s.entries[name] = old
		_ = s.saveLocked()
		return err
	}
	return nil
}

// List returns metadata only, sorted by name. No payload is decrypted.
func (s *SecretStore) List() []SecretInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SecretInfo, 0, len(s.entries))
	for _, rec := range s.entries {
		out = append(out, *infoOf(rec))
	}
	sortSecretInfo(out)
	return out
}

// Get returns one metadata row.
func (s *SecretStore) Get(name string) (*SecretInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.entries[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSecretNotFound, name)
	}
	return infoOf(rec), nil
}

// Resolve turns an entry's secret_ref into the upstream credential. For a
// github_app entry this mints (or reuses) a 1h installation token; for a static
// token type it returns the token. Nothing is ever sent back to the lane.
func (s *SecretStore) Resolve(ctx context.Context, name string) (string, error) {
	payload, typ, _, err := s.payload(name)
	if err != nil {
		return "", err
	}
	defer s.scrubSecret(payload)
	switch typ {
	case SecretKindGitHubApp:
		return s.githubInstallationToken(ctx, name)
	case SecretKindGitPAT, SecretKindAPIKey:
		if strings.TrimSpace(payload.Token) == "" {
			return "", fmt.Errorf("cred-secret: entry %q has no token", name)
		}
		return payload.Token, nil
	default:
		return "", fmt.Errorf("cred-secret: entry %q has unsupported type %q", name, typ)
	}
}

func (s *SecretStore) payload(name string) (*SecretPayload, string, *secretRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.entries[name]
	if !ok {
		return nil, "", nil, fmt.Errorf("%w: %s", ErrSecretNotFound, name)
	}
	payload, err := s.decryptLocked(rec)
	if err != nil {
		return nil, "", nil, fmt.Errorf("cred-secret: cannot decrypt %q", name)
	}
	return payload, rec.Type, rec, nil
}

// githubInstallationToken is the only place a GitHub App JWT is minted. The
// token cache is keyed by entry name; Put/Delete purge it. A request never
// reads the App private key after it has obtained a still-valid token.
func (s *SecretStore) githubInstallationToken(ctx context.Context, name string) (string, error) {
	s.mu.Lock()
	rec, ok := s.entries[name]
	if !ok {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: %s", ErrSecretNotFound, name)
	}
	if rec.Type != SecretKindGitHubApp {
		s.mu.Unlock()
		return "", fmt.Errorf("cred-secret: entry %q is not a github_app", name)
	}
	now := s.clockLocked()
	if c, ok := s.cache[name]; ok && c.Token != "" && c.Generation == rec.Ciphertext &&
		c.ExpiresAt.After(now.Add(time.Minute)) {
		s.mu.Unlock()
		return c.Token, nil
	}
	payload, err := s.decryptLocked(rec)
	generation := rec.Ciphertext
	typ, fingerprint := rec.Type, rec.Fingerprint
	s.mu.Unlock()
	if err != nil {
		return "", fmt.Errorf("cred-secret: cannot decrypt %q", name)
	}
	appID, installID := payload.AppID, payload.InstallationID
	if appID <= 0 || installID <= 0 {
		return "", fmt.Errorf("cred-secret: entry %q has invalid app/installation id", name)
	}

	defer s.scrubSecret(payload)
	key, err := parseRSAPrivateKey(payload.PrivateKeyPEM)
	if err != nil {
		return "", fmt.Errorf("cred-secret: entry %q has an invalid private key", name)
	}
	jwt, err := signAppJWT(appID, key, now)
	if err != nil {
		return "", fmt.Errorf("cred-secret: sign app jwt: %w", err)
	}
	body := []byte(`{}`)
	u := fmt.Sprintf("%s/app/installations/%d/access_tokens", strings.TrimRight(s.githubBaseValue(), "/"), installID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("cred-secret: build token request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("cred-secret: installation token request failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("cred-secret: installation token request refused (status %d)", resp.StatusCode)
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || strings.TrimSpace(out.Token) == "" {
		return "", fmt.Errorf("cred-secret: installation token response was invalid")
	}
	expires := out.ExpiresAt
	if expires.IsZero() {
		// GitHub always returns expires_at; a mock may omit it. Stay
		// conservative so a missing expiry cannot make a token eternal.
		expires = now.Add(50 * time.Minute)
	}
	if !expires.After(now) {
		return "", fmt.Errorf("cred-secret: installation token is already expired")
	}
	if expires.After(now.Add(61 * time.Minute)) {
		expires = now.Add(61 * time.Minute)
	}

	s.mu.Lock()
	if cur, ok := s.entries[name]; ok && cur.Ciphertext == generation {
		s.cache[name] = cachedInstallationToken{Token: out.Token, ExpiresAt: expires, Generation: generation}
	}
	s.mu.Unlock()
	if s.audit != nil {
		s.audit.AddSecret(out.Token)
	}
	_ = s.auditWrite(Event{
		Actor: "broker", Event: "secret.use", Entry: name, Kind: typ,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("installation_token expires_at=%s fingerprint=%s",
			expires.UTC().Format(time.RFC3339), fingerprint),
	})
	return out.Token, nil
}

func (s *SecretStore) githubBaseValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.githubBase == "" {
		return DefaultGitHubAPIBase
	}
	return s.githubBase
}

// RotateMasterKey re-encrypts every entry under newKey only after all entries
// decrypt with the old key. The caller (CLI) then replaces the on-disk key
// file; docs/cred-broker-secret-import-20261214.md has the exact order.
func (s *SecretStore) RotateMasterKey(actor string, newKey []byte) error {
	if len(newKey) != MasterKeyBytes {
		return fmt.Errorf("cred-secret: master key must be %d bytes", MasterKeyBytes)
	}
	actor = defaultActor(actor)
	s.mu.Lock()
	defer s.mu.Unlock()
	plain := make(map[string]*SecretPayload, len(s.entries))
	for name, rec := range s.entries {
		p, err := s.decryptLocked(rec)
		if err != nil {
			return fmt.Errorf("cred-secret: cannot decrypt %q with the old master key", name)
		}
		plain[name] = p
	}
	oldKey := s.key
	s.key = append([]byte(nil), newKey...)
	for name, p := range plain {
		if err := s.sealLocked(s.entries[name], p); err != nil {
			s.key = oldKey
			return err
		}
	}
	if err := s.saveLocked(); err != nil {
		s.key = oldKey
		return err
	}
	if err := s.auditWrite(Event{
		Actor: actor, Event: "secret.rotate", Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("entries=%d", len(plain)),
	}); err != nil {
		// Put the old key back and re-seal so the failed rotation is atomic.
		s.key = oldKey
		for name, p := range plain {
			_ = s.sealLocked(s.entries[name], p)
		}
		_ = s.saveLocked()
		return err
	}
	// Force a re-mint on the next use: the rotated key should not leave old
	// installation tokens cached indefinitely in this process.
	s.cache = map[string]cachedInstallationToken{}
	return nil
}

func (s *SecretStore) sealLocked(rec *secretRecord, p *SecretPayload) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("cred-secret: marshal payload: %w", err)
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return fmt.Errorf("cred-secret: cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("cred-secret: gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("cred-secret: nonce: %w", err)
	}
	ct := gcm.Seal(nil, nonce, raw, aadFor(rec.Name, rec.Type, rec.AppID, rec.InstallationID))
	rec.Nonce = base64.StdEncoding.EncodeToString(nonce)
	rec.Ciphertext = base64.StdEncoding.EncodeToString(ct)
	return nil
}

func (s *SecretStore) decryptLocked(rec *secretRecord) (*SecretPayload, error) {
	nonce, err := base64.StdEncoding.DecodeString(rec.Nonce)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(rec.Ciphertext)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("bad nonce")
	}
	raw, err := gcm.Open(nil, nonce, ct, aadFor(rec.Name, rec.Type, rec.AppID, rec.InstallationID))
	if err != nil {
		return nil, err
	}
	var p SecretPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func aadFor(name, typ string, appID, installationID int64) []byte {
	return []byte(fmt.Sprintf("bridge/credbroker/v1/%s|%s|%d|%d", name, typ, appID, installationID))
}

func (s *SecretStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	f := secretFile{Version: 1, Entries: make([]*secretRecord, 0, len(s.entries))}
	for _, rec := range s.entries {
		f.Entries = append(f.Entries, rec)
	}
	sortRecords(f.Entries)
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("cred-secret: marshal keyring: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cred-secret: state dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".secrets-*.tmp")
	if err != nil {
		return fmt.Errorf("cred-secret: temp keyring: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-secret: chmod temp keyring: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-secret: write keyring: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-secret: sync keyring: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cred-secret: close keyring: %w", err)
	}
	if err := os.Rename(name, s.path); err != nil {
		return fmt.Errorf("cred-secret: rename keyring: %w", err)
	}
	// Rename is atomic, but the directory entry needs its own fsync so a
	// crash right after import cannot resurrect the previous keyring.
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return nil
}

func (s *SecretStore) auditWrite(ev Event) error {
	if s.audit == nil {
		return nil
	}
	return s.audit.Write(ev)
}

func (s *SecretStore) scrubSecret(p *SecretPayload) {
	if s.audit == nil || p == nil {
		return
	}
	if p.PrivateKeyPEM != "" {
		s.audit.AddSecret(p.PrivateKeyPEM)
	}
	if p.Token != "" {
		s.audit.AddSecret(p.Token)
	}
}

func validateSecretInput(in SecretInput) (*SecretPayload, *secretRecord, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, nil, fmt.Errorf("cred-secret: name is required")
	}
	if len(name) > 200 || !secretNamePattern.MatchString(name) || strings.Contains(name, "..") ||
		strings.Contains(name, "//") || strings.HasSuffix(name, "/") {
		return nil, nil, fmt.Errorf("cred-secret: invalid name")
	}
	typ := strings.ToLower(strings.TrimSpace(in.Type))
	p := &SecretPayload{Username: strings.TrimSpace(in.Username)}
	rec := &secretRecord{Name: name, Type: typ, Upstream: strings.TrimSpace(in.Upstream)}
	if rec.Upstream != "" {
		if _, err := url.ParseRequestURI(rec.Upstream); err != nil {
			return nil, nil, fmt.Errorf("cred-secret: invalid upstream")
		}
	}
	switch typ {
	case SecretKindGitHubApp:
		if in.AppID <= 0 {
			return nil, nil, fmt.Errorf("cred-secret: app_id must be a positive integer")
		}
		if in.InstallationID <= 0 {
			return nil, nil, fmt.Errorf("cred-secret: installation_id must be a positive integer")
		}
		key, pemText, err := normalizeRSAPrivateKey(in.PrivateKeyPEM)
		if err != nil {
			return nil, nil, fmt.Errorf("cred-secret: invalid github_app private key")
		}
		p.AppID, p.InstallationID = in.AppID, in.InstallationID
		p.PrivateKeyPEM = pemText
		rec.AppID, rec.InstallationID = in.AppID, in.InstallationID
		rec.Fingerprint = fingerprintOf(p.PrivateKeyPEM)
		_ = key
	case SecretKindGitPAT, SecretKindAPIKey:
		token := strings.TrimSpace(in.Token)
		if token == "" {
			return nil, nil, fmt.Errorf("cred-secret: token is required")
		}
		if strings.ContainsAny(token, "\r\n") {
			return nil, nil, fmt.Errorf("cred-secret: token must be one line")
		}
		p.Token = token
		rec.Fingerprint = fingerprintOf(token)
	default:
		return nil, nil, fmt.Errorf("cred-secret: type must be %q, %q or %q",
			SecretKindGitHubApp, SecretKindGitPAT, SecretKindAPIKey)
	}
	return p, rec, nil
}

func fingerprintOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])[:12]
}

func normalizeRSAPrivateKey(in string) (*rsa.PrivateKey, string, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(in)))
	if block == nil {
		return nil, "", fmt.Errorf("no PEM block")
	}
	if !strings.Contains(block.Type, "PRIVATE KEY") {
		return nil, "", fmt.Errorf("not a private key PEM")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	} else if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		var ok bool
		key, ok = k.(*rsa.PrivateKey)
		if !ok {
			return nil, "", fmt.Errorf("not an RSA key")
		}
	} else {
		return nil, "", fmt.Errorf("unparseable private key")
	}
	if err := key.Validate(); err != nil {
		return nil, "", err
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return key, string(out), nil
}

func parseRSAPrivateKey(pemText string) (*rsa.PrivateKey, error) {
	_, normalized, err := normalizeRSAPrivateKey(pemText)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode([]byte(normalized))
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}

// signAppJWT builds the RS256 assertion GitHub expects. iat is back-dated 60s
// for clock skew and exp is 9 minutes ahead (GitHub's ceiling is 10).
func signAppJWT(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	if appID <= 0 || key == nil {
		return "", fmt.Errorf("app id and key are required")
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": appID,
	})
	if err != nil {
		return "", err
	}
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// LoadMasterKey reads the AES-256 key from a 0600 file. When path is empty it
// falls back to BRIDGE_CRED_MASTER_KEY (base64 or hex). Missing, world-readable
// or wrong-length keys are hard errors; there is no implicit/dev key.
func LoadMasterKey(path string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		if v := strings.TrimSpace(os.Getenv("BRIDGE_CRED_MASTER_KEY")); v != "" {
			return decodeMasterKey([]byte(v))
		}
		return nil, fmt.Errorf("cred-secret: master key file or BRIDGE_CRED_MASTER_KEY is required")
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("cred-secret: master key file: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("cred-secret: master key file must not be a symlink")
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("cred-secret: master key must be a regular file")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("cred-secret: master key file mode %04o is not 0600", fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cred-secret: read master key: %w", err)
	}
	return decodeMasterKey(raw)
}

func decodeMasterKey(raw []byte) ([]byte, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == MasterKeyBytes {
		return append([]byte(nil), raw...), nil
	}
	if b, err := base64.StdEncoding.DecodeString(string(raw)); err == nil && len(b) == MasterKeyBytes {
		return b, nil
	}
	if b, err := hex.DecodeString(string(raw)); err == nil && len(b) == MasterKeyBytes {
		return b, nil
	}
	return nil, fmt.Errorf("cred-secret: master key must be %d raw bytes, or base64/hex of that length", MasterKeyBytes)
}

// WriteMasterKey atomically writes a new 0600 key file. It is used by the
// rotation CLI only; the broker never writes its own master key.
func WriteMasterKey(path string, key []byte) error {
	if len(key) != MasterKeyBytes {
		return fmt.Errorf("cred-secret: master key must be %d bytes", MasterKeyBytes)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cred-secret: master key dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".master-key-*.tmp")
	if err != nil {
		return fmt.Errorf("cred-secret: temp master key: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(key); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// lockFile serializes CLI/dash/broker mutations across processes.
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cred-secret: lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("cred-secret: lock keyring: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func infoOf(rec *secretRecord) *SecretInfo {
	return &SecretInfo{
		Name: rec.Name, Type: rec.Type, Upstream: rec.Upstream,
		AppID: rec.AppID, InstallationID: rec.InstallationID,
		Fingerprint: rec.Fingerprint, Version: rec.Version,
		CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
	}
}

func sortSecretInfo(v []SecretInfo) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j].Name < v[j-1].Name; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

func sortRecords(v []*secretRecord) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j].Name < v[j-1].Name; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

func defaultActor(a string) string {
	if strings.TrimSpace(a) == "" {
		return "admin"
	}
	return a
}

// SecretRefPrefix is the conventional prefix for entry.secret_ref values. It is
// documentation, not an enforced namespace: an operator may use any safe name.
const SecretRefPrefix = "cred/"

// ParseAppID is a small helper for the CLI: a decimal string, positive.
func ParseAppID(s string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
}
