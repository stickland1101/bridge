package credbroker

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// This file is the generic credential keystore ("密钥库") described in
// docs/cred-broker-entry-import-20261214.md. It replaces the "reference an env
// var or a loose 0600 file" model of Stage1-8 with an encrypted-at-rest store of
// typed entries that the broker resolves at request time.
//
// It is deliberately independent of the optional GitHub App path: an App
// private key is just another payload kind, never a prerequisite for enabling
// the store. No entry value is ever returned to a caller outside the broker
// process: there is no read-back route on the CLI, the dash or the admin
// socket. Import writes it, use decrypts it in memory, nothing echoes it.
//
// Disciplines enforced here (all covered by keystore_test.go):
//   - AES-256-GCM, one random 96-bit nonce per record, AAD = name|kind|version;
//   - master key is a 32-byte file, mode must not be group/other accessible,
//     and a missing/short/wrong key is fail-closed (no plaintext fallback);
//   - the on-disk file is 0600, written temp+fsync+rename under the store mutex;
//   - the metadata view carries an HMAC fingerprint, never the value and never
//     a plain hash of the value (an unkeyed hash would be guessable offline);
//   - every import/update/delete/rotate/use writes one audit row and the use
//     path refuses to proceed if that row cannot be written.

// Entry types a keystore record can have. git/ai/api are the three planes the
// broker can inject into (they reuse the capability kinds); site is a website
// account/password kept for the future session-hosting plane, which today has
// no relay: it can be stored, listed, audited and deleted, nothing more.
const (
	KeyKindSite = "site"
	// KindGitApp holds a GitHub App private key (PEM). Its AppID metadata rides
	// in Policy.AppID so no database schema change is needed.
	KindGitApp = "git_app"
)

// KeystoreFile is the on-disk record file name inside the broker state dir.
const KeystoreFile = "keys.json"

// KeyMasterBytes is the AES-256 key length. One number, shared by the CLI, the
// dash and the docs.
const KeyMasterBytes = 32

// CipherName is written into every record so a future format change is
// detectable instead of silently mis-decrypted.
const CipherName = "aes-256-gcm"

// keyNonceBytes is the GCM standard nonce length.
const keyNonceBytes = 12

// Keystore errors. They never carry a value or a path fragment of one.
var (
	ErrKeyNotFound = errors.New("cred-keystore: entry not found")
	ErrKeyExists   = errors.New("cred-keystore: entry already exists")
	ErrKeyLocked   = errors.New("cred-keystore: master key unusable (fail closed)")
)

// keyNamePattern keeps names usable as an entry key, a URL segment and an AAD
// component: a scheme-like namespace (git/github, ai/openai) is allowed.
var keyNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

// KeyPolicy is the per-entry authorization policy. A capability grant must be
// inside it, so the entry (not the dispatcher) is the ceiling on what a lane
// can reach. Empty means "nothing", except where a kind's default is documented
// below: the safe direction is always narrow.
type KeyPolicy struct {
	Ops    []string `json:"ops,omitempty"`    // git: fetch/push; api: HTTP methods
	Repos  []string `json:"repos,omitempty"`  // git: owner/repo globs
	Refs   []string `json:"refs,omitempty"`   // git: allowed ref globs
	Hosts  []string `json:"hosts,omitempty"`  // api: host[:port][/path] whitelist
	Models []string `json:"models,omitempty"` // ai: model globs
	// AppID is non-secret metadata for git_app entries (the GitHub App ID).
	AppID int64 `json:"app_id,omitempty"`

	// AllowForce/AllowDelete stay false for every lane entry: the relay
	// verifies fast-forward (Grant.Force changes nothing there). Deletion of a
	// merged fix/feat source branch is honoured by the ordinary delete-less
	// lane capability via checkDeleteGrant plus a checkAncestry proof — no
	// Grant.Delete is required. These fields exist only so an operator can
	// record an explicit exception rather than have the keystore silently
	// disagree with the relay.
	AllowForce  bool `json:"allow_force,omitempty"`
	AllowDelete bool `json:"allow_delete,omitempty"`
}

// KeyInput is the one-time import payload. Secret is the value to encrypt; it
// is never stored in the struct that is returned to a caller.
type KeyInput struct {
	Name     string
	Kind     string
	Username string // git basic-auth user, or the site account name
	Upstream string // informational: https://github.com, https://api.openai.com
	Policy   KeyPolicy
	AppID    int64 // git_app metadata; persisted in Policy.AppID

	// Secret is the value: a git token, an AI API key, an API header secret, or
	// a site password. Never logged, never returned, never written in clear.
	Secret string

	// ExpiresAt is the entry-level hard expiry (zero = no expiry). It is a
	// credential lifetime, independent of capability TTLs.
	ExpiresAt time.Time
	// RotateAfterDays is the rotation reminder metadata: 0 disables it.
	RotateAfterDays int
}

// KeySecret is the decrypted payload. It only exists in memory for the
// duration of one broker request or one CLI import call.
type KeySecret struct {
	Secret   string `json:"secret,omitempty"`
	Username string `json:"username,omitempty"`
}

// KeyEntry is the metadata view returned by List/Get and by the dash. It
// carries no value and nothing from which the value can be recovered offline:
// Fingerprint is an HMAC under a key derived from the master key.
type KeyEntry struct {
	Name            string    `json:"name"`
	Kind            string    `json:"kind"`
	Username        string    `json:"username,omitempty"`
	Upstream        string    `json:"upstream,omitempty"`
	Policy          KeyPolicy `json:"policy"`
	AppID           int64     `json:"app_id,omitempty"`
	Fingerprint     string    `json:"-"` // 内部 HMAC 标签，不对外输出（路由/CLI/dash/socket 不回显值指纹）
	Version         int       `json:"version"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	ExpiresAt       time.Time `json:"expires_at,omitempty"`
	RotateAfterDays int       `json:"rotate_after_days,omitempty"`
	LastUsedAt      time.Time `json:"last_used_at,omitempty"`
	UseCount        int64     `json:"use_count"`
	Status          string    `json:"status"` // active | expired
}

// NeedsRotation reports whether the rotation reminder has elapsed.
func (e KeyEntry) NeedsRotation(now time.Time) bool {
	if e.RotateAfterDays <= 0 {
		return false
	}
	return !now.Before(e.UpdatedAt.Add(time.Duration(e.RotateAfterDays) * 24 * time.Hour))
}

// Expired reports whether the entry-level hard expiry has passed.
func (e KeyEntry) Expired(now time.Time) bool {
	return !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt)
}

type keyFile struct {
	Version int    `json:"version"`
	Cipher  string `json:"cipher"`
	// Check is an HMAC of a fixed label under the master key. It lets Open
	// refuse the wrong master key immediately instead of at the first use, so a
	// mistyped -key-file never looks like an empty-but-healthy store.
	Check   string       `json:"key_check,omitempty"`
	Entries []*keyRecord `json:"entries"`
}

// KeyStore is the encrypted entry store. One process, one mutex, same
// atomic-replace discipline as the capability store.
type KeyStore struct {
	mu     sync.Mutex
	nowMu  sync.RWMutex
	path   string
	aead   cipher.AEAD
	master [KeyMasterBytes]byte
	now    func() time.Time
	recs   map[string]*keyRecord
	audit  *AuditLog

	// Optional unified-DB persistence (secretstore.go). source is "db" when
	// bridge.db is authoritative, or "keys_json" for legacy/escape mode.
	secrets       SecretStore
	source        string
	dualWriteKeys bool
	dbNames       map[string]bool
	legacyRecs    map[string]*keyRecord
	cache         map[string]cachedKeySecret
	dbErr         string
	lastMirrorErr string
}

type cachedKeySecret struct {
	version int
	secret  string
}

// OpenKeyStore loads (or creates) the encrypted entry file. An empty path keeps
// the store memory-only (tests). An empty or wrong-length master key is a hard
// error: the store never falls back to plaintext.
func OpenKeyStore(path string, masterKey []byte, audit *AuditLog) (*KeyStore, error) {
	return openKeyStore(path, masterKey, audit, true)
}

// ReadKeyEntries loads metadata without creating the keystore or audit sink,
// and without returning a handle that can mutate the store. It reports
// os.ErrNotExist for a not-yet-published keystore, distinct from zero entries.
func ReadKeyEntries(path string, masterKey []byte) ([]KeyEntry, error) {
	k, err := openKeyStore(path, masterKey, nil, false)
	if err != nil {
		return nil, err
	}
	return k.List(), nil
}

func openKeyStore(path string, masterKey []byte, audit *AuditLog, createDir bool) (*KeyStore, error) {
	k, err := newKeyStoreSkeleton(path, masterKey, audit)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return k, nil
	}
	if createDir {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("cred-keystore: state dir: %w", err)
		}
	}
	recs, _, err := loadKeyRecordsInto(k, path, createDir)
	if err != nil {
		return nil, err
	}
	k.recs = recs
	return k, nil
}

func newKeyStoreSkeleton(path string, masterKey []byte, audit *AuditLog) (*KeyStore, error) {
	if len(masterKey) != KeyMasterBytes {
		return nil, fmt.Errorf("%w: master key must be %d bytes, got %d", ErrKeyLocked, KeyMasterBytes, len(masterKey))
	}
	aead, err := newKeyAEAD(masterKey)
	if err != nil {
		return nil, err
	}
	k := &KeyStore{path: path, aead: aead, now: time.Now, recs: map[string]*keyRecord{},
		audit: audit, source: "keys_json", dualWriteKeys: true,
		dbNames: map[string]bool{}, legacyRecs: map[string]*keyRecord{},
		cache: map[string]cachedKeySecret{}}
	copy(k.master[:], masterKey)
	return k, nil
}

// loadKeyRecordsInto parses keys.json (if present) with the existing mode,
// key_check and format validation. allowMissing keeps the legacy create path.
func loadKeyRecordsInto(k *KeyStore, path string, allowMissing bool) (map[string]*keyRecord, bool, error) {
	recs := map[string]*keyRecord{}
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) && allowMissing {
		return recs, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cred-keystore: stat keystore: %w", err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		// Fail closed: a keystore readable by another user is worse than a
		// broker that refuses to start.
		return nil, false, fmt.Errorf("%w: keystore file mode %04o must be 0600", ErrKeyLocked, fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("cred-keystore: read keystore: %w", err)
	}
	if len(raw) == 0 && allowMissing {
		return recs, false, nil
	}
	var f keyFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, false, fmt.Errorf("cred-keystore: parse keystore: %w", err)
	}
	if !allowMissing && (f.Version != 1 || f.Entries == nil) {
		return nil, false, errors.New("cred-keystore: invalid keystore version or entries")
	}
	if f.Check != "" {
		if subtle.ConstantTimeCompare([]byte(f.Check), []byte(k.keyCheck())) != 1 {
			return nil, false, fmt.Errorf("%w: keystore was sealed with a different master key", ErrKeyLocked)
		}
	}
	for _, r := range f.Entries {
		if r == nil || r.Name == "" {
			continue
		}
		if r.Cipher == "" {
			r.Cipher = CipherName
		}
		recs[r.Name] = r
	}
	return recs, true, nil
}

func newKeyAEAD(masterKey []byte) (cipher.AEAD, error) {
	blk, err := aes.NewCipher(masterKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeyLocked, err)
	}
	aead, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeyLocked, err)
	}
	return aead, nil
}

// SetClock is for tests only.
func (k *KeyStore) SetClock(f func() time.Time) {
	k.nowMu.Lock()
	k.now = f
	k.nowMu.Unlock()
}

func (k *KeyStore) clock() time.Time {
	k.nowMu.RLock()
	f := k.now
	k.nowMu.RUnlock()
	if f == nil {
		return time.Now()
	}
	return f()
}

// LoadKeyMaster reads the broker master key from a 0600 file. It is
// fail-closed by construction: no file, a symlink, a group/other-readable
// mode, a wrong length and an undecodable body are all hard errors. The key is
// returned as 32 raw bytes; the file may hold them raw or base64.
func LoadKeyMaster(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: no master key path configured", ErrKeyLocked)
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: master key file %s does not exist", ErrKeyLocked, path)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: master key file unreadable", ErrKeyLocked)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: master key path is a symlink", ErrKeyLocked)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: master key path is not a regular file", ErrKeyLocked)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: master key mode %04o must be 0600", ErrKeyLocked, fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: master key unreadable", ErrKeyLocked)
	}
	return decodeKeyMaster(raw)
}

func decodeKeyMaster(raw []byte) ([]byte, error) {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == KeyMasterBytes {
		return raw, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(string(raw)); err == nil && len(b) == KeyMasterBytes {
			return b, nil
		}
	}
	if b, err := hex.DecodeString(string(raw)); err == nil && len(b) == KeyMasterBytes {
		return b, nil
	}
	return nil, fmt.Errorf("%w: master key must decode to %d bytes", ErrKeyLocked, KeyMasterBytes)
}

// GenerateKeyMaster creates a new random master key at path with mode 0600. It
// refuses to overwrite: rotating the master key is a separate, explicit
// operation (KeyStore.RotateMasterKey) because losing it makes every entry
// unrecoverable.
func GenerateKeyMaster(path string) error {
	key := make([]byte, KeyMasterBytes)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("cred-keystore: master key entropy: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("cred-keystore: master key dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: master key file %s already exists; rotate instead of regenerating", ErrKeyLocked, path)
		}
		return fmt.Errorf("cred-keystore: create master key: %w", err)
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("cred-keystore: chmod master key: %w", err)
	}
	if _, err := f.Write([]byte(hex.EncodeToString(key) + "\n")); err != nil {
		return fmt.Errorf("cred-keystore: write master key: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("cred-keystore: sync master key: %w", err)
	}
	return nil
}

// fingerprint returns a non-reversible, non-guessable label for a value: an
// HMAC under a key derived from the master key. A plain SHA-256 of a PAT would
// let anyone with the store file confirm a guessed value offline.
func (k *KeyStore) fingerprint(secret string) string {
	mac := hmac.New(sha256.New, k.fingerprintKey())
	mac.Write([]byte(secret))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

// keyCheckKeyLabel is the fixed plaintext whose HMAC under the master key is
// stored as keys.json's key_check.
const keyCheckKeyLabel = "credbridge-keys-check-v1"

// keyCheck is the master-key verifier stored in keys.json.
func (k *KeyStore) keyCheck() string {
	mac := hmac.New(sha256.New, k.master[:])
	mac.Write([]byte(keyCheckKeyLabel))
	return hex.EncodeToString(mac.Sum(nil))
}

func (k *KeyStore) fingerprintKey() []byte {
	mac := hmac.New(sha256.New, k.master[:])
	mac.Write([]byte("credbridge-fingerprint-v1"))
	return mac.Sum(nil)
}

func (k *KeyStore) aad(name, kind string, version int) []byte {
	return []byte("credbridge-key-v1|" + name + "|" + kind + "|" + strconv.Itoa(version))
}

// validateKeyInput normalizes and checks one import payload. It is the only
// place that knows what a well-formed entry looks like, so the CLI and the dash
// cannot drift apart.
func validateKeyInput(in KeyInput) (KeyInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	in.Username = strings.TrimSpace(in.Username)
	in.Upstream = strings.TrimSpace(in.Upstream)

	if !keyNamePattern.MatchString(in.Name) {
		return in, fmt.Errorf("cred-keystore: name %q must match %s", in.Name, keyNamePattern)
	}
	switch in.Kind {
	case KindGit, KindGitApp, KindAI, KindAPI, KeyKindSite:
	case "":
		return in, fmt.Errorf("cred-keystore: name %q needs a kind (git|git_app|ai|api|site)", in.Name)
	default:
		return in, fmt.Errorf("cred-keystore: name %q: unknown kind %q (git|git_app|ai|api|site)", in.Name, in.Kind)
	}
	if in.AppID < 0 {
		return in, fmt.Errorf("cred-keystore: name %q: app_id must not be negative", in.Name)
	}
	if in.AppID == 0 {
		in.AppID = in.Policy.AppID
	}
	if in.AppID != 0 && in.Policy.AppID != 0 && in.AppID != in.Policy.AppID {
		return in, fmt.Errorf("cred-keystore: name %q: conflicting app_id", in.Name)
	}
	in.Policy.AppID = in.AppID
	if in.Kind == KindGitApp {
		if err := checkGitAppSecret(in.Secret); err != nil {
			return in, fmt.Errorf("cred-keystore: name %q: %w", in.Name, err)
		}
	} else if err := checkKeySecret(in.Secret); err != nil {
		return in, fmt.Errorf("cred-keystore: name %q: %w", in.Name, err)
	}
	if in.RotateAfterDays < 0 {
		return in, fmt.Errorf("cred-keystore: name %q: rotate_after_days must not be negative", in.Name)
	}
	if in.Upstream != "" && !strings.HasPrefix(in.Upstream, "https://") && !strings.HasPrefix(in.Upstream, "http://") {
		return in, fmt.Errorf("cred-keystore: name %q: upstream must be http(s)", in.Name)
	}
	p, err := normalizePolicy(in.Kind, in.Name, in.Policy)
	if err != nil {
		return in, err
	}
	in.Policy = p
	return in, nil
}

// checkGitAppSecret validates a GitHub App PEM private key. Unlike bearer
// tokens it is multi-line; only the parsed RSA key is accepted and the exact
// original PEM is retained for encryption.
func checkGitAppSecret(secret string) error {
	if secret == "" {
		return fmt.Errorf("no private key supplied")
	}
	if len(secret) > 64<<10 {
		return fmt.Errorf("private key is larger than 64 KiB")
	}
	block, rest := pem.Decode([]byte(secret))
	if block == nil || len(strings.TrimSpace(string(rest))) != 0 {
		return fmt.Errorf("git_app private key is not a valid PEM key")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		if _, err := x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return fmt.Errorf("git_app private key is not a valid RSA PEM key")
		}
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return fmt.Errorf("git_app private key is not a valid RSA PEM key")
		}
		if _, ok := k.(*rsa.PrivateKey); !ok {
			return fmt.Errorf("git_app private key is not an RSA key")
		}
	default:
		return fmt.Errorf("git_app private key is not a valid RSA PEM key")
	}
	return nil
}

// checkKeySecret rejects the shapes that would break a header or a URL: a
// value with a newline cannot be injected and a value with whitespace padding
// is a copy/paste bug worth surfacing at import time, not at request time.
func checkKeySecret(secret string) error {
	if secret == "" {
		return fmt.Errorf("no secret value supplied")
	}
	if len(secret) > 64<<10 {
		return fmt.Errorf("secret value is larger than 64 KiB")
	}
	if strings.ContainsAny(secret, "\r\n") {
		return fmt.Errorf("secret value must be a single line")
	}
	if strings.TrimSpace(secret) != secret {
		return fmt.Errorf("secret value has leading/trailing whitespace")
	}
	return nil
}

// normalizePolicy fills the kind defaults and refuses a policy that cannot
// authorize anything, so a stored entry is always usable and never wider than
// what the operator wrote.
func normalizePolicy(kind, name string, p KeyPolicy) (KeyPolicy, error) {
	// Ops are case-folded per kind: git/ai operation names are lowercase
	// ("fetch", "push", "chat"), HTTP methods are uppercase ("POST").
	p.Ops = normList(p.Ops, kind == KindAPI)
	p.Repos = normList(p.Repos, false)
	p.Refs = normList(p.Refs, false)
	p.Hosts = normList(p.Hosts, false)
	p.Models = normList(p.Models, false)
	if kind != KindGitApp && p.AppID != 0 {
		return p, fmt.Errorf("cred-keystore: %s: app_id is only valid for git_app entries", name)
	}
	switch kind {
	case KindGit, KindGitApp:
		if len(p.Ops) == 0 {
			p.Ops = []string{OpFetch, OpPush}
		}
		for _, op := range p.Ops {
			if op != OpFetch && op != OpPush {
				return p, fmt.Errorf("cred-keystore: %s: git entry op %q must be fetch or push", name, op)
			}
		}
		if len(p.Refs) == 0 {
			// Conservative default: lane branches only. This is the
			// single-source DefaultLaneRefAllow set, identical to
			// DefaultGrants; integration refs stay out. An explicitly
			// written policy is stored exactly as written (never silently
			// widened here) — drift in such a policy is caught loudly by
			// ValidateLaneRefSync at broker startup instead.
			p.Refs = DefaultLaneRefAllow()
		}
		if containsOp(p.Ops, OpPush) && len(p.Refs) == 0 {
			return p, fmt.Errorf("cred-keystore: %s: push needs refs", name)
		}
		if len(p.Hosts) > 0 || len(p.Models) > 0 {
			return p, fmt.Errorf("cred-keystore: %s: git entry must not carry hosts/models", name)
		}
	case KindAI:
		if len(p.Models) == 0 {
			return p, fmt.Errorf("cred-keystore: %s: ai entry needs a model whitelist", name)
		}
		if len(p.Ops) == 0 {
			p.Ops = []string{OpChat, OpModels}
		}
		for _, op := range p.Ops {
			if op != OpChat && op != OpModels {
				return p, fmt.Errorf("cred-keystore: %s: ai entry op %q must be chat or models", name, op)
			}
		}
		if len(p.Repos) > 0 || len(p.Refs) > 0 || len(p.Hosts) > 0 {
			return p, fmt.Errorf("cred-keystore: %s: ai entry must not carry repo/ref/host scope", name)
		}
	case KindAPI:
		if len(p.Ops) == 0 {
			return p, fmt.Errorf("cred-keystore: %s: api entry needs at least one HTTP method", name)
		}
		for _, op := range p.Ops {
			if !apiMethodAllowed(op) {
				return p, fmt.Errorf("cred-keystore: %s: api entry method %q is not forwardable", name, op)
			}
		}
		if len(p.Hosts) == 0 {
			return p, fmt.Errorf("cred-keystore: %s: api entry needs a host whitelist", name)
		}
		for _, h := range p.Hosts {
			if _, _, err := ParseHostSpec(h); err != nil {
				return p, fmt.Errorf("cred-keystore: %s: %w", name, err)
			}
		}
		if len(p.Repos) > 0 || len(p.Refs) > 0 || len(p.Models) > 0 {
			return p, fmt.Errorf("cred-keystore: %s: api entry must not carry repo/ref/model scope", name)
		}
	case KeyKindSite:
		// A site entry has no relay plane yet. Recording a host keeps the
		// metadata honest without pretending there is an injection path.
		if len(p.Ops) > 0 || len(p.Repos) > 0 || len(p.Refs) > 0 || len(p.Models) > 0 {
			return p, fmt.Errorf("cred-keystore: %s: site entry may only record hosts", name)
		}
	}
	return p, nil
}

func normList(v []string, upper bool) []string {
	out := make([]string, 0, len(v))
	seen := map[string]bool{}
	for _, s := range v {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if upper {
			s = strings.ToUpper(s)
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// lookupLocked resolves a name case-insensitively so "Git/GitHub" cannot be
// created next to "git/github": two entries that differ only in case are an
// operator mistake and an audit nightmare.
func (k *KeyStore) lookupLocked(name string) (*keyRecord, bool) {
	if rec, ok := k.recs[name]; ok {
		return rec, true
	}
	for n, rec := range k.recs {
		if strings.EqualFold(n, name) {
			return rec, true
		}
	}
	return nil, false
}

// Put imports a new entry, or replaces one when replace is true. A duplicate
// name without replace is refused: silently overwriting a credential would
// destroy the only copy of a value nobody can read back.
func (k *KeyStore) Put(actor string, in KeyInput, replace bool) (*KeyEntry, error) {
	in, err := validateKeyInput(in)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	actor = defaultKeyActor(actor)
	now := k.clock().UTC()
	old, exists := k.lookupLocked(in.Name)
	if exists && !replace {
		k.auditKey(Event{Actor: actor, Event: "key.import", Entry: in.Name, Kind: in.Kind,
			Decision: "deny", Result: "denied", Code: "entry-exists",
			Detail: "duplicate name refused"})
		return nil, fmt.Errorf("%w: %s", ErrKeyExists, in.Name)
	}
	rec := &keyRecord{Name: in.Name, Kind: in.Kind, Username: in.Username, Upstream: in.Upstream,
		Policy: in.Policy, ExpiresAt: in.ExpiresAt.UTC(), RotateAfterDays: in.RotateAfterDays,
		Version: 1, CreatedAt: now, UpdatedAt: now}
	if exists {
		// Update keeps the creation time and bumps the version; the AAD, and
		// therefore the ciphertext, changes with it.
		rec.CreatedAt = old.CreatedAt
		rec.Version = old.Version + 1
		rec.UseCount = old.UseCount
		rec.LastUsedAt = old.LastUsedAt
	}
	if err := k.sealLocked(rec, in.Secret); err != nil {
		return nil, err
	}
	k.recs[in.Name] = rec
	ev := "key.import"
	if exists {
		ev = "key.update"
	}
	auditEv := Event{Actor: actor, Event: ev, Entry: rec.Name, Kind: rec.Kind,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("version=%d fingerprint=%s rotate_after_days=%d expires_at=%s",
			rec.Version, rec.Fingerprint, rec.RotateAfterDays, fmtExpiry(rec.ExpiresAt))}
	if err := k.persistUpsertLocked(rec, auditEv); err != nil {
		// Roll back the in-memory view (and the legacy file when applicable);
		// a failed DB transaction never changed bridge.db.
		if exists {
			k.recs[in.Name] = old
		} else {
			delete(k.recs, in.Name)
		}
		if !k.dbMode() {
			if serr := k.saveLocked(); serr != nil {
				return nil, fmt.Errorf("%w; rollback failed: %v", err, serr)
			}
		}
		return nil, err
	}
	e := k.infoLocked(rec)
	return &e, nil
}

// Rotate replaces the value of an existing entry, keeping name, kind, policy
// and metadata and bumping the version. The old ciphertext is gone after the
// save; there is no history of credential values on disk by design.
func (k *KeyStore) Rotate(actor, name, newSecret string) (*KeyEntry, error) {
	name = strings.TrimSpace(name)
	if err := checkKeySecret(newSecret); err != nil {
		return nil, fmt.Errorf("cred-keystore: name %q: %w", name, err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	actor = defaultKeyActor(actor)
	rec, ok := k.recs[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrKeyNotFound, name)
	}
	prev := *rec
	rec.Version++
	rec.UpdatedAt = k.clock().UTC()
	rec.UseCount = 0
	rec.LastUsedAt = time.Time{}
	if err := k.sealLocked(rec, newSecret); err != nil {
		*rec = prev
		return nil, err
	}
	auditEv := Event{Actor: actor, Event: "key.rotate", Entry: rec.Name, Kind: rec.Kind,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("version=%d fingerprint=%s", rec.Version, rec.Fingerprint)}
	if err := k.persistUpsertLocked(rec, auditEv); err != nil {
		*rec = prev
		if !k.dbMode() {
			if serr := k.saveLocked(); serr != nil {
				return nil, fmt.Errorf("%w; rollback failed: %v", err, serr)
			}
		}
		return nil, err
	}
	e := k.infoLocked(rec)
	return &e, nil
}

// Delete removes an entry. A deleted entry cannot be resolved, so any
// capability that references it is refused at injection time (fail closed).
func (k *KeyStore) Delete(actor, name string) error {
	name = strings.TrimSpace(name)
	k.mu.Lock()
	defer k.mu.Unlock()
	actor = defaultKeyActor(actor)
	old, ok := k.recs[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrKeyNotFound, name)
	}
	delete(k.recs, name)
	auditEv := Event{Actor: actor, Event: "key.delete", Entry: name, Kind: old.Kind,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("version=%d fingerprint=%s", old.Version, old.Fingerprint)}
	if err := k.persistDeleteLocked(old, auditEv); err != nil {
		k.recs[name] = old
		if !k.dbMode() {
			if serr := k.saveLocked(); serr != nil {
				return fmt.Errorf("%w; rollback failed: %v", err, serr)
			}
		}
		return err
	}
	return nil
}

// List returns the metadata view, newest update first.
func (k *KeyStore) List() []KeyEntry {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]KeyEntry, 0, len(k.recs))
	for _, r := range k.recs {
		out = append(out, k.infoLocked(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].Name < out[j].Name
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// Get returns one metadata view.
func (k *KeyStore) Get(name string) (*KeyEntry, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	r, ok := k.recs[strings.TrimSpace(name)]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrKeyNotFound, name)
	}
	e := k.infoLocked(r)
	return &e, nil
}

func (k *KeyStore) infoLocked(r *keyRecord) KeyEntry {
	e := KeyEntry{
		Name: r.Name, Kind: r.Kind, Username: r.Username, Upstream: r.Upstream,
		Policy: r.Policy, AppID: r.Policy.AppID, Fingerprint: r.Fingerprint, Version: r.Version,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ExpiresAt: r.ExpiresAt,
		RotateAfterDays: r.RotateAfterDays, LastUsedAt: r.LastUsedAt,
		UseCount: r.UseCount, Status: "active",
	}
	if e.Expired(k.clock()) {
		e.Status = "expired"
	}
	e.Policy.Ops = append([]string(nil), r.Policy.Ops...)
	e.Policy.Repos = append([]string(nil), r.Policy.Repos...)
	e.Policy.Refs = append([]string(nil), r.Policy.Refs...)
	e.Policy.Hosts = append([]string(nil), r.Policy.Hosts...)
	e.Policy.Models = append([]string(nil), r.Policy.Models...)
	return e
}

// ResolveEntrySecret decrypts one entry for the broker's outbound hop. It is
// the only read path; it is not exposed on any CLI, dash route or socket.
//
// Every resolve writes a key.use audit row and fails closed if that row cannot
// be written: an unattributable use of a shared credential is exactly what this
// store exists to prevent.
func (k *KeyStore) ResolveEntrySecret(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: no entry name", ErrKeyNotFound)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	rec, ok := k.recs[name]
	if !ok {
		_ = k.auditKey(Event{Actor: "lane", Event: "key.resolve", Entry: name,
			Decision: "deny", Result: "denied", Code: "entry-not-found"})
		return "", fmt.Errorf("%w: %s", ErrKeyNotFound, name)
	}
	now := k.clock()
	if !rec.ExpiresAt.IsZero() && !now.Before(rec.ExpiresAt) {
		_ = k.auditKey(Event{Actor: "lane", Event: "key.resolve", Entry: name, Kind: rec.Kind,
			Decision: "deny", Result: "denied", Code: "entry-expired"})
		return "", &Denial{Code: CodeTokenExpired, Entry: name, Op: "resolve",
			Hint: "keystore entry passed its expiry"}
	}
	var sec *KeySecret
	if cached, ok := k.cache[rec.Name]; ok && cached.version == rec.Version {
		sec = &KeySecret{Secret: cached.secret}
	} else {
		var err error
		sec, err = k.openLocked(rec)
		if err != nil {
			_ = k.auditKey(Event{Actor: "lane", Event: "key.resolve", Entry: name, Kind: rec.Kind,
				Decision: "deny", Result: "denied", Code: "decrypt-failed"})
			return "", err
		}
		if k.cache == nil {
			k.cache = map[string]cachedKeySecret{}
		}
		k.cache[rec.Name] = cachedKeySecret{version: rec.Version, secret: sec.Secret}
	}
	rec.UseCount++
	rec.LastUsedAt = now.UTC()
	if err := k.auditKey(Event{Actor: "lane", Event: "key.use", Entry: name, Kind: rec.Kind,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("version=%d fingerprint=%s", rec.Version, rec.Fingerprint)}); err != nil {
		rec.UseCount--
		return "", err
	}
	return sec.Secret, nil
}

// Verify decrypts an entry and checks the value is non-empty without exposing
// it. Used by the migration tool to prove an import is usable before any copy
// of the source file is deleted.
func (k *KeyStore) Verify(name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	rec, ok := k.recs[strings.TrimSpace(name)]
	if !ok {
		return fmt.Errorf("%w: %s", ErrKeyNotFound, name)
	}
	sec, err := k.openLocked(rec)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sec.Secret) == "" {
		return fmt.Errorf("cred-keystore: entry %s decrypts to an empty value", name)
	}
	return nil
}

// CheckGrant is the entry→capability link: a capability minted for a
// keystore-backed entry may not exceed the entry's own policy. The issue routes
// call it before minting, so a dispatcher bug cannot widen a credential's reach.
func (k *KeyStore) CheckGrant(name, kind, repo string, g Grant) error {
	name = strings.TrimSpace(name)
	k.mu.Lock()
	rec, ok := k.recs[name]
	var entry KeyEntry
	entryKind := ""
	if ok {
		entry = k.infoLocked(rec)
		entryKind = rec.Kind
	}
	now := k.clock()
	k.mu.Unlock()

	if !ok {
		return fmt.Errorf("%w: %s", ErrKeyNotFound, name)
	}
	if entry.Expired(now) {
		return &Denial{Code: CodeTokenExpired, Entry: name, Op: "issue",
			Hint: "keystore entry passed its expiry; rotate it before issuing"}
	}
	if kind != "" && entryKind != kind && !(entryKind == KindGitApp && kind == KindGit) {
		return fmt.Errorf("cred-keystore: entry %s is a %s credential, capability is %s", name, entryKind, kind)
	}
	if entryKind == KeyKindSite {
		return fmt.Errorf("cred-keystore: entry %s is a site account with no injection plane", name)
	}
	if g.Entry != name {
		return fmt.Errorf("cred-keystore: grant entry %q does not match %s", g.Entry, name)
	}
	switch entryKind {
	case KindGit, KindGitApp:
		for _, op := range g.Ops {
			if !containsOp(entry.Policy.Ops, op) {
				return &Denial{Code: CodeOpNotAuthorized, Entry: name, Op: op,
					Hint: "op is outside the keystore entry policy"}
			}
		}
		if err := ValidateExactRepoBinding(repo); err != nil {
			return &Denial{Code: CodeRepoNotAllowed, Entry: name, Op: "issue", Hint: err.Error()}
		}
		if len(entry.Policy.Repos) > 0 && !matchAnyRepo(entry.Policy.Repos, repo) {
			return &Denial{Code: CodeRepoNotAllowed, Entry: name, Op: OpFetch, Scope: repo,
				Hint: "repo is outside the keystore entry policy"}
		}
		if g.Force && !entry.Policy.AllowForce {
			return &Denial{Code: CodeOpNotAuthorized, Entry: name, Op: OpPush,
				Hint: "force is not allowed by the keystore entry policy"}
		}
		if g.Delete && !entry.Policy.AllowDelete {
			return &Denial{Code: CodeDeleteDenied, Entry: name, Op: OpPush,
				Hint: "delete is not allowed by the keystore entry policy"}
		}
		if err := validateGrant(KindGit, g); err != nil {
			return err
		}
		for _, pat := range g.RefAllow {
			if !refPatternCovered(pat, entry.Policy.Refs) {
				return &Denial{Code: CodeScopeExceeded, Entry: name, Op: OpPush, Scope: pat,
					Hint: "ref pattern is wider than the keystore entry policy"}
			}
		}
		if target, has, err := mergeGrantTarget(g); err != nil {
			return &Denial{Code: CodeProtectedRef, Entry: name, Op: OpPush,
				Hint: "merge grant binding is not valid"}
		} else if has && !refPatternCovered(target, entry.Policy.Refs) {
			return &Denial{Code: CodeScopeExceeded, Entry: name, Op: OpPush, Scope: target,
				Hint: "merge ref is wider than the keystore entry policy"}
		}
	case KindAPI:
		for _, op := range g.Ops {
			if !containsOp(entry.Policy.Ops, apiMethod(op)) {
				return &Denial{Code: CodeMethodNotAllowed, Entry: name, Op: apiMethod(op),
					Hint: "method is outside the keystore entry policy"}
			}
		}
		for _, spec := range g.Hosts {
			if !hostSpecCovered(entry.Policy.Hosts, spec) {
				return &Denial{Code: CodeHostNotAllowed, Entry: name, Op: "", Scope: spec,
					Hint: "host is outside the keystore entry policy"}
			}
		}
	case KindAI:
		for _, m := range g.Models {
			if !patternCovered(entry.Policy.Models, m) {
				return &Denial{Code: CodeModelNotAllowed, Entry: name, Op: OpChat, Scope: m,
					Hint: "model is outside the keystore entry policy"}
			}
		}
		for _, op := range g.Ops {
			if !containsOp(entry.Policy.Ops, op) {
				return &Denial{Code: CodeOpNotAuthorized, Entry: name, Op: op,
					Hint: "op is outside the keystore entry policy"}
			}
		}
	}
	return nil
}

// ValidateLaneRefSync is the startup fail-loud check that the persisted
// keystore entry ceilings still cover the code lane policy.
//
// Only the ordinary topic defaults (fix/*, feat/*) are required. Privileged
// beta/crawl coverage is checked per grant, not required at startup.
//
// Scope is deliberately narrow:
//   - A ceiling that also names extra refs (beta, crawl/*, even main)
//     passes: coverage, not equality, is the sync invariant. Extra refs
//     grant nothing by themselves — protectedPushRefs and the closed
//     allowedMergeRef set still refuse direct main pushes and main merge
//     bindings at mint and push time.
//   - With no names, every git entry in the store is checked. With names,
//     only those entries are (cmd/cred-broker passes the key_refs its
//     config actually references). Unknown names are an error; non-git
//     entries are skipped.
//
// It is intentionally NOT run inside OpenKeyStore or normalizePolicy:
// cred-key must still be able to open the store to repair a drifted entry,
// and intentionally narrow entries must remain importable. The broker
// binary enforces it for its referenced entries before serving.
func (k *KeyStore) ValidateLaneRefSync(names ...string) error {
	want := DefaultLaneRefAllow()
	entries := k.List()
	byName := make(map[string]KeyEntry, len(entries))
	for _, e := range entries {
		byName[e.Name] = e
	}
	selected := entries
	if len(names) > 0 {
		selected = make([]KeyEntry, 0, len(names))
		for _, name := range names {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			e, ok := byName[name]
			if !ok {
				return fmt.Errorf("%w: %s", ErrKeyNotFound, name)
			}
			selected = append(selected, e)
		}
	}
	var drift []string
	for _, e := range selected {
		if e.Kind != KindGit && e.Kind != KindGitApp {
			continue
		}
		var missing []string
		for _, pat := range want {
			if !refPatternCovered(pat, e.Policy.Refs) {
				missing = append(missing, pat)
			}
		}
		if len(missing) > 0 {
			drift = append(drift, fmt.Sprintf(
				"entry %q ref ceiling out of sync with code lane policy: missing %s (stored refs %v, must cover %v); update the entry policy refs to cover the missing lane defaults (e.g. cred-key update -refs ...)",
				e.Name, strings.Join(missing, ","), e.Policy.Refs, want))
		}
	}
	if len(drift) > 0 {
		return fmt.Errorf("cred-broker: ref policy sync check failed: %s", strings.Join(drift, "; "))
	}
	return nil
}

// matchAnyRepo matches owner/repo against the policy globs. The ".git" suffix
// is optional on both sides because the relay's repo form carries it and an
// operator usually writes the plain name.
func matchAnyRepo(patterns []string, repo string) bool {
	repo = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(repo)), ".git")
	for _, p := range patterns {
		p = strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(p)), "/"), ".git")
		if p == "" {
			continue
		}
		if p == repo || globMatch(p, repo) {
			return true
		}
	}
	return false
}

// patternCovered reports whether every ref/model a grant pattern can match is
// already inside one of the policy patterns. It is conservative: a grant
// pattern is treated as a literal and must be matched by a policy pattern, so
// "fix/*" is covered by "fix/*" and "*" but not the other way round.
func patternCovered(policy []string, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	for _, p := range policy {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == want || globMatch(p, want) {
			return true
		}
	}
	return false
}

// hostSpecCovered reports whether a grant host spec is inside the policy. Both
// sides are host[:port][/path]; the host must match exactly and the grant path
// must not be wider than the policy path.
func hostSpecCovered(policy []string, want string) bool {
	wHost, wPrefix, err := ParseHostSpec(want)
	if err != nil {
		return false
	}
	for _, p := range policy {
		pHost, pPrefix, err := ParseHostSpec(p)
		if err != nil || !strings.EqualFold(pHost, wHost) {
			continue
		}
		if pPrefix == "" || pPrefix == "/" {
			return true
		}
		if wPrefix == "" || wPrefix == "/" {
			// A grant for the whole host is wider than a policy path prefix.
			continue
		}
		if wPrefix == pPrefix || strings.HasPrefix(wPrefix, pPrefix+"/") {
			return true
		}
	}
	return false
}

// RotateMasterKey re-encrypts every entry under a new master key. It is the
// documented rotation path; the old key stops being useful immediately and must
// still be destroyed out of band by the operator.
func (k *KeyStore) RotateMasterKey(actor string, newKey []byte) error {
	if len(newKey) != KeyMasterBytes {
		return fmt.Errorf("%w: new master key must be %d bytes", ErrKeyLocked, KeyMasterBytes)
	}
	aead, err := newKeyAEAD(newKey)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()

	// Decrypt everything under the old key first: a partially re-encrypted
	// store is unrecoverable.
	plain := make(map[string]string, len(k.recs))
	for name, rec := range k.recs {
		sec, err := k.openLocked(rec)
		if err != nil {
			return fmt.Errorf("cred-keystore: cannot re-encrypt %s: %w", name, err)
		}
		plain[name] = sec.Secret
	}
	prevAEAD, prevMaster := k.aead, k.master
	k.aead = aead
	copy(k.master[:], newKey)
	prevRecs := make(map[string]keyRecord, len(k.recs))
	for name, rec := range k.recs {
		prevRecs[name] = *rec
		if err := k.sealLocked(rec, plain[name]); err != nil {
			k.aead, k.master = prevAEAD, prevMaster
			for n, r := range prevRecs {
				*k.recs[n] = r
			}
			return err
		}
	}
	rotateEv := Event{Actor: defaultKeyActor(actor), Event: "key.master.rotate",
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("entries=%d", len(k.recs))}
	if k.dbMode() {
		names := make([]string, 0, len(k.recs))
		for n := range k.recs {
			names = append(names, n)
		}
		sort.Strings(names)
		recs := make([]SecretRecord, 0, len(names))
		for _, n := range names {
			k.recs[n].EncVersion = 1
			recs = append(recs, *k.recs[n])
		}
		if err := k.secrets.ImportSecretsWithEvent(context.Background(), recs, rotateEv); err != nil {
			k.aead, k.master = prevAEAD, prevMaster
			for n, r := range prevRecs {
				*k.recs[n] = r
			}
			return err
		}
		for _, n := range names {
			k.dbNames[n] = true
		}
		k.cache = map[string]cachedKeySecret{}
		k.mirrorKeysJSONLocked()
		k.writeLegacyAuditFile(rotateEv)
		return nil
	}
	if err := k.saveLocked(); err != nil {
		k.aead, k.master = prevAEAD, prevMaster
		for n, r := range prevRecs {
			*k.recs[n] = r
		}
		return err
	}
	k.cache = map[string]cachedKeySecret{}
	return k.auditKey(rotateEv)
}

// sealLocked encrypts one value into rec. The nonce is fresh per call, so
// re-sealing the same value produces different ciphertext.
func (k *KeyStore) sealLocked(rec *keyRecord, secret string) error {
	nonce := make([]byte, keyNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("cred-keystore: nonce entropy: %w", err)
	}
	body, err := json.Marshal(KeySecret{Secret: secret, Username: rec.Username})
	if err != nil {
		return fmt.Errorf("cred-keystore: marshal payload: %w", err)
	}
	sealed := k.aead.Seal(nil, nonce, body, k.aad(rec.Name, rec.Kind, rec.Version))
	// Overwrite the plaintext buffer: the payload holds the credential.
	for i := range body {
		body[i] = 0
	}
	rec.Cipher = CipherName
	rec.Nonce = base64.RawStdEncoding.EncodeToString(nonce)
	rec.Data = base64.RawStdEncoding.EncodeToString(sealed)
	rec.Fingerprint = k.fingerprint(secret)
	return nil
}

// openLocked decrypts one record. A record sealed under a different master key,
// a tampered AAD (name/kind/version) or a damaged ciphertext all fail here.
func (k *KeyStore) openLocked(rec *keyRecord) (*KeySecret, error) {
	if rec.Cipher != "" && rec.Cipher != CipherName {
		return nil, fmt.Errorf("%w: entry %s uses unsupported cipher %q", ErrKeyLocked, rec.Name, rec.Cipher)
	}
	nonce, err := base64.RawStdEncoding.DecodeString(rec.Nonce)
	if err != nil || len(nonce) != keyNonceBytes {
		return nil, fmt.Errorf("%w: entry %s has a malformed nonce", ErrKeyLocked, rec.Name)
	}
	raw, err := base64.RawStdEncoding.DecodeString(rec.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: entry %s has a malformed ciphertext", ErrKeyLocked, rec.Name)
	}
	body, err := k.aead.Open(nil, nonce, raw, k.aad(rec.Name, rec.Kind, rec.Version))
	if err != nil {
		return nil, fmt.Errorf("%w: entry %s failed to decrypt (wrong master key or tampered record)", ErrKeyLocked, rec.Name)
	}
	var sec KeySecret
	if err := json.Unmarshal(body, &sec); err != nil {
		return nil, fmt.Errorf("%w: entry %s payload is corrupt", ErrKeyLocked, rec.Name)
	}
	for i := range body {
		body[i] = 0
	}
	return &sec, nil
}

func (k *KeyStore) saveLocked() error {
	if k.path == "" {
		return nil
	}
	f := keyFile{Version: 1, Cipher: CipherName, Check: k.keyCheck(),
		Entries: make([]*keyRecord, 0, len(k.recs))}
	names := make([]string, 0, len(k.recs))
	for n := range k.recs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		f.Entries = append(f.Entries, k.recs[n])
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("cred-keystore: marshal keystore: %w", err)
	}
	dir := filepath.Dir(k.path)
	tmp, err := os.CreateTemp(dir, ".keys-*.tmp")
	if err != nil {
		return fmt.Errorf("cred-keystore: temp keystore: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-keystore: chmod keystore: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-keystore: write keystore: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-keystore: sync keystore: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cred-keystore: close keystore: %w", err)
	}
	if err := os.Rename(name, k.path); err != nil {
		return fmt.Errorf("cred-keystore: rename keystore: %w", err)
	}
	return nil
}

// auditKey writes one keystore audit row through the shared AuditLog, which
// scrubs tokens, credential shapes and every registered secret value.
func (k *KeyStore) auditKey(ev Event) error {
	if k.audit == nil {
		return nil
	}
	ev.TS = k.clock().UTC().Format(time.RFC3339Nano)
	return k.audit.Write(ev)
}

func defaultKeyActor(a string) string {
	if strings.TrimSpace(a) == "" {
		return "admin"
	}
	return a
}

func fmtExpiry(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format(time.RFC3339)
}

// ReadKeySecretFrom reads a secret value from a reader, enforcing the same
// single-line rule as import. It exists so the CLI can read stdin without ever
// putting a value in argv.
func ReadKeySecretFrom(r io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, 64<<10+1))
	if err != nil {
		return "", fmt.Errorf("cred-keystore: read secret: %w", err)
	}
	if len(raw) > 64<<10 {
		return "", fmt.Errorf("cred-keystore: secret value is larger than 64 KiB")
	}
	v := strings.TrimRight(string(raw), "\r\n")
	return v, checkKeySecret(v)
}

// FormatExpiry renders an entry expiry for the CLI and the dash: "never" for
// the zero time, RFC3339 otherwise.
func FormatExpiry(t time.Time) string { return fmtExpiry(t) }
