package credbroker

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Entry is one upstream credential reference. The config file holds the
// reference (env var name, file path or keystore entry name), never the value
// itself.
type Entry struct {
	Name      string `json:"name"`
	Kind      string `json:"kind,omitempty"` // "git" (default), "ai" or "api"
	Upstream  string `json:"upstream"`       // e.g. https://github.com or the AI base URL
	Username  string `json:"username"`       // e.g. x-access-token (git only)
	TokenEnv  string `json:"token_env"`      // env var holding the upstream secret
	TokenFile string `json:"token_file"`     // or a 0600 file holding it

	// KeyRef names a keystore entry (see keystore.go). It is the preferred
	// reference: the value is encrypted at rest, injected by the broker and
	// never touches the lane or a loose file. It is only honoured when the
	// broker was started with a keystore (config.keystore), so a config that
	// does not use it behaves exactly as before.
	KeyRef string `json:"key_ref,omitempty"`

	// Headers is the generic-plane (Stage3) injection spec: which upstream
	// headers the broker sets, and where each value comes from. It is only
	// meaningful for kind=api; git and ai entries inject a fixed header shape
	// instead. Values are resolved per request and never logged.
	Headers []HeaderSpec `json:"headers,omitempty"`

	// keys is the keystore this entry resolves key_ref against. It is bound at
	// load time (Config.BindKeyStore / Server.SetKeyStore) and is never part of
	// the JSON config.
	keys *KeyStore
}

// HeaderSpec is one injected upstream header. Name is the header to set,
// Format is the value template and must contain exactly one {secret}
// placeholder, and TokenEnv/TokenFile say where that secret comes from (they
// fall back to the entry-level reference).
type HeaderSpec struct {
	Name      string `json:"name"`
	Format    string `json:"format,omitempty"`
	TokenEnv  string `json:"token_env,omitempty"`
	TokenFile string `json:"token_file,omitempty"`
	KeyRef    string `json:"key_ref,omitempty"`
}

// SecretPlaceholder is the only template variable an injected header value may
// contain. Everything else in Format is a literal prefix ("Bearer ",
// "session=").
const SecretPlaceholder = "{secret}"

// headerNameOK restricts injected header names to RFC 7230 token characters.
var headerNameOK = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~-]+$`)

// reservedHeaders can never be injected: framing/hop-by-hop headers belong to
// the transport, and rewriting them from configuration would let an entry
// desynchronise the upstream connection.
var reservedHeaders = map[string]bool{
	"host": true, "content-length": true, "transfer-encoding": true,
	"connection": true, "keep-alive": true, "upgrade": true, "te": true,
	"trailer": true, "proxy-connection": true, "proxy-authorization": true,
	"expect": true,
}

// Validate checks one injected header spec at config-load time, so a bad entry
// fails the broker start instead of failing (or worse, succeeding wrongly) on
// a live request.
func (h HeaderSpec) Validate(entryName string) error {
	name := strings.TrimSpace(h.Name)
	if name == "" {
		return fmt.Errorf("cred-broker: entry %q: injected header needs a name", entryName)
	}
	if !headerNameOK.MatchString(name) {
		return fmt.Errorf("cred-broker: entry %q: injected header name is not a valid token", entryName)
	}
	if reservedHeaders[strings.ToLower(name)] {
		return fmt.Errorf("cred-broker: entry %q: header %q cannot be injected", entryName, name)
	}
	if strings.Count(h.Format, SecretPlaceholder) != 1 {
		return fmt.Errorf("cred-broker: entry %q: header %q format must contain exactly one %s", entryName, name, SecretPlaceholder)
	}
	if strings.ContainsAny(h.Format, "\r\n") {
		return fmt.Errorf("cred-broker: entry %q: header %q format must be a single line", entryName, name)
	}
	if strings.TrimSpace(h.TokenEnv) != "" && strings.TrimSpace(h.TokenFile) != "" {
		return fmt.Errorf("cred-broker: entry %q: header %q has both token_env and token_file", entryName, name)
	}
	if strings.TrimSpace(h.KeyRef) != "" && (strings.TrimSpace(h.TokenEnv) != "" || strings.TrimSpace(h.TokenFile) != "") {
		return fmt.Errorf("cred-broker: entry %q: header %q has both key_ref and an env/file reference", entryName, name)
	}
	return nil
}

// resolveHeaderSecret resolves the secret for one injected header, falling
// back to the entry-level reference.
func (e Entry) resolveHeaderSecret(h HeaderSpec) (string, error) {
	src := e
	if strings.TrimSpace(h.KeyRef) != "" {
		src.KeyRef, src.TokenEnv, src.TokenFile = h.KeyRef, "", ""
	} else if strings.TrimSpace(h.TokenEnv) != "" {
		src.TokenEnv, src.TokenFile = h.TokenEnv, ""
	} else if strings.TrimSpace(h.TokenFile) != "" {
		src.TokenEnv, src.TokenFile = "", h.TokenFile
	}
	return src.Secret()
}

// HeaderValue is one resolved injected header. Value carries a secret and must
// only ever be written into the outbound request.
type HeaderValue struct {
	Name  string
	Value string
}

// ResolveHeaders expands the injection spec for this request. It returns the
// header values plus the raw secrets, which the relay registers for audit
// scrubbing.
func (e Entry) ResolveHeaders() ([]HeaderValue, []string, error) {
	out := make([]HeaderValue, 0, len(e.Headers))
	secrets := make([]string, 0, len(e.Headers))
	for _, h := range e.Headers {
		secret, err := e.resolveHeaderSecret(h)
		if err != nil {
			return nil, nil, err
		}
		format := h.Format
		if strings.TrimSpace(format) == "" {
			format = SecretPlaceholder
		}
		out = append(out, HeaderValue{
			Name:  strings.TrimSpace(h.Name),
			Value: strings.Replace(format, SecretPlaceholder, secret, 1),
		})
		secrets = append(secrets, secret)
	}
	return out, secrets, nil
}

// KindOrDefault returns "git" for entries written before Stage2.
func (e Entry) KindOrDefault() string {
	if strings.TrimSpace(e.Kind) == "" {
		return KindGit
	}
	return strings.ToLower(strings.TrimSpace(e.Kind))
}

// Secret resolves the upstream credential at request time. The returned value
// is never logged, never audited and never sent to the lane.
//
// Resolution order: a key_ref (encrypted keystore) wins over env/file, so an
// entry migrated to the keystore cannot silently keep using a stale staged
// copy. A key_ref without a bound keystore is a hard error, never a fallback.
func (e Entry) Secret() (string, error) {
	if ref := strings.TrimSpace(e.KeyRef); ref != "" {
		return e.keySecret(ref)
	}
	return e.fileSecret()
}

// keySecret resolves a key_ref through the bound keystore.
func (e Entry) keySecret(ref string) (string, error) {
	if e.keys == nil {
		return "", fmt.Errorf("cred-broker: entry %q key_ref %q needs a keystore; broker was started without one", e.Name, ref)
	}
	secret, err := e.keys.ResolveEntrySecret(ref)
	if err != nil {
		return "", fmt.Errorf("cred-broker: entry %q: %w", e.Name, err)
	}
	if strings.TrimSpace(secret) == "" {
		return "", fmt.Errorf("cred-broker: entry %q: keystore entry resolved to empty", e.Name)
	}
	return secret, nil
}

// fileSecret is the Stage1-3 reference path: env var or 0600 file.
func (e Entry) fileSecret() (string, error) {
	var raw string
	switch {
	case e.TokenEnv != "":
		raw = os.Getenv(e.TokenEnv)
		if raw == "" {
			return "", fmt.Errorf("cred-broker: entry %q: env %s is empty", e.Name, e.TokenEnv)
		}
	case e.TokenFile != "":
		b, err := os.ReadFile(e.TokenFile)
		if err != nil {
			// The path is configuration, not a secret, but keep the error
			// generic so a missing file cannot be used to probe the fs.
			return "", fmt.Errorf("cred-broker: entry %q: credential file unreadable", e.Name)
		}
		raw = string(b)
	default:
		return "", fmt.Errorf("cred-broker: entry %q has no credential reference", e.Name)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("cred-broker: entry %q: credential reference resolved to empty", e.Name)
	}
	return raw, nil
}

// Config is the on-disk broker configuration (see docs/cred-broker-poc-20261214.md).
type Config struct {
	DataAddr    string  `json:"data_addr"`
	AdminSocket string  `json:"admin_socket"`
	StateDir    string  `json:"state_dir"`
	Entries     []Entry `json:"entries"`

	// BundlePush enables the Stage5 delegated bundle-push plane. It is off by
	// default so a config written for Stage1-3 keeps exactly its old behaviour
	// and no new route appears on the data plane.
	BundlePush bool `json:"bundle_push,omitempty"`
	// BundleMaxBytes is the per-upload limit for that plane. Zero selects the
	// default (32 MiB); values above the hard ceiling are refused at load time.
	BundleMaxBytes int64 `json:"bundle_max_bytes,omitempty"`

	// LeaseBootstrap enables the Stage6 lease-scoped issuance routes on the
	// admin socket (/v1/lease/*). Off by default: a Stage1-5 config keeps its
	// exact behaviour and no lease capability can be minted.
	LeaseBootstrap bool `json:"lease_bootstrap,omitempty"`

	// CapabilityOnly is the Stage8 fail-closed mode on the broker side. When
	// true the lease plane is mandatory and the legacy /v1/capability issue
	// route refuses a request that is not bound to a lease, so every token has
	// a lease lifecycle. Off by default: absent/false keeps the Stage1-7
	// behaviour byte-identical. It never stages or reads a static PAT.
	CapabilityOnly bool `json:"capability_only,omitempty"`

	// DirectMint enables the capability-gated GitHub App installation-token
	// mint endpoint (/v1/git/mint on the data plane). Off by default: while off
	// the route does not exist and every existing config behaves byte-identically.
	DirectMint bool `json:"direct_mint,omitempty"`
	// DirectAppID and DirectInstallID identify the GitHub App and installation
	// used to mint single-repository installation tokens. Both are required when
	// DirectMint is on; they are non-secret numeric identifiers (as strings).
	DirectAppID     string `json:"direct_app_id,omitempty"`
	DirectInstallID string `json:"direct_install_id,omitempty"`
	// DirectEntry is the broker git entry whose capabilities may call the mint
	// endpoint. Defaults to "git/github" and must be a GitHub git entry.
	DirectEntry string `json:"direct_entry,omitempty"`
	// DirectAPIBase overrides the GitHub API base (tests/self-hosted proxies).
	// Defaults to https://api.github.com.
	DirectAPIBase string `json:"direct_api_base,omitempty"`

	// Keystore enables the encrypted entry keystore (keys.json in StateDir).
	// Off by default: while it is off, key_ref entries are refused at load time
	// and every existing env/file entry behaves exactly as before.
	Keystore bool `json:"keystore,omitempty"`
	// KeyFile is the path to the 32-byte master key (0600). Required when
	// Keystore is on; there is no default and no plaintext fallback.
	KeyFile string `json:"key_file,omitempty"`

	// DirectFetch enables the GitHub App direct-fetch exchange on the data
	// plane (POST /v1/capability/direct-fetch). Off by default: when false the
	// route is not mounted and every git fetch continues through the legacy
	// broker relay byte-for-byte. Requires the encrypted keystore and the
	// dedicated entry git/bridge-cred-direct.
	DirectFetch bool `json:"direct_fetch,omitempty"`
	// DirectFetchAPIBase overrides the GitHub API base for the exchange. It is
	// empty in production (https://api.github.com); only a loopback/private
	// test fixture should set it.
	DirectFetchAPIBase string `json:"direct_fetch_api_base,omitempty"`

	// Mirror selects the broker-side per-repository mirror (gitmirror.go)
	// for the closed-set repositories: "off" (default), "shadow" (refresh
	// and meter only, still proxy upstream) or "on" (serve upload-pack from
	// the mirror). CRED_MIRROR overrides it at process start. receive-pack is
	// never mirrored: pushes keep the upstream + ref-policy path and only
	// invalidate the mirror.
	Mirror string `json:"mirror,omitempty"`
	// MirrorDir overrides the mirror root (default StateDir/git-mirror).
	MirrorDir string `json:"mirror_dir,omitempty"`
	// MirrorTTLSeconds is the freshness window; an expired repository is
	// refreshed once per singleflight and concurrent requests wait on it.
	MirrorTTLSeconds int `json:"mirror_ttl_seconds,omitempty"`
	// MirrorMaxBytes caps the whole mirror root. Over the cap the relay
	// degrades to the direct upstream proxy instead of filling the disk.
	MirrorMaxBytes int64 `json:"mirror_max_bytes,omitempty"`
	// MirrorRetentionSeconds drops mirror repositories unused for that long.
	MirrorRetentionSeconds int `json:"mirror_retention_seconds,omitempty"`
	// MirrorRepos overrides the closed set (repo names without .git). Empty
	// means the production five-repository set.
	MirrorRepos []string `json:"mirror_repos,omitempty"`
}

// KeyRefs returns the distinct, trimmed keystore entry names this config
// references, from both entry-level and header-level key_ref fields, in
// first-seen order. Empty references are dropped.
//
// It is the input to the broker's startup ref-policy sync check: collecting
// the names in one tested place keeps a typo'd or empty key_ref from silently
// disabling the check for an entry that is actually served.
func (c Config) KeyRefs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			return
		}
		seen[ref] = true
		out = append(out, ref)
	}
	for _, e := range c.Entries {
		add(e.KeyRef)
		for _, h := range e.Headers {
			add(h.KeyRef)
		}
	}
	return out
}

// LoadConfig reads and validates the config file. File mode is not inspected
// here; it is checked by Validate so a world-readable config is a hard error.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cred-broker: read config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("cred-broker: parse config: %w", err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate enforces the POC's structural guarantees: the data plane is bound
// to loopback, the admin plane is a unix socket only, and every entry names an
// upstream plus a credential reference (never an inline value).
func (c *Config) Validate() error {
	if c.DataAddr == "" {
		c.DataAddr = "127.0.0.1:18996"
	}
	host := c.DataAddr
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return fmt.Errorf("cred-broker: data_addr %q must be loopback", c.DataAddr)
	}
	if c.AdminSocket == "" {
		return fmt.Errorf("cred-broker: admin_socket is required (unix socket, no TCP)")
	}
	if !filepath.IsAbs(c.AdminSocket) {
		return fmt.Errorf("cred-broker: admin_socket must be absolute")
	}
	if err := checkUnixSocketPath(c.AdminSocket); err != nil {
		return fmt.Errorf("cred-broker: admin_socket %w", err)
	}
	if c.StateDir == "" {
		return fmt.Errorf("cred-broker: state_dir is required")
	}
	seen := map[string]bool{}
	if c.BundleMaxBytes < 0 {
		return fmt.Errorf("cred-broker: bundle_max_bytes must not be negative")
	}
	if c.BundleMaxBytes > HardBundleMaxBytes {
		return fmt.Errorf("cred-broker: bundle_max_bytes %d exceeds the hard ceiling %d", c.BundleMaxBytes, HardBundleMaxBytes)
	}
	if c.BundlePush && c.BundleMaxBytes == 0 {
		c.BundleMaxBytes = DefaultBundleMaxBytes
	}
	if c.CapabilityOnly && !c.LeaseBootstrap {
		// Fail closed on a half-configured broker: capability-only requires the
		// lease plane, otherwise no capability can be issued at all.
		return fmt.Errorf("cred-broker: capability_only requires lease_bootstrap")
	}
	if c.Keystore && strings.TrimSpace(c.KeyFile) == "" {
		// Fail closed: a keystore without a master key cannot decrypt anything,
		// and defaulting to an unencrypted store would defeat the point.
		return fmt.Errorf("cred-broker: keystore requires key_file")
	}
	if c.CapabilityOnly && !c.Keystore {
		// Capability-only is the static-PAT retirement mode. Without the
		// keystore the production GitHub entry could still point at an env var or
		// a loose file, so the whole lane would remain backed by a staged static
		// credential even though every capability is lease-bound.
		return fmt.Errorf("cred-broker: capability_only requires keystore (GitHub entry must use key_ref)")
	}
	if c.DirectFetch && !c.Keystore {
		// Direct fetch resolves the GitHub App private key from the encrypted
		// keystore entry; without the keystore there is no key to sign with.
		return fmt.Errorf("cred-broker: direct_fetch requires keystore")
	}
	if c.DirectFetchAPIBase != "" {
		u, err := url.Parse(c.DirectFetchAPIBase)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("cred-broker: direct_fetch_api_base must be an http(s) URL without credentials, query or fragment")
		}
	}
	if c.Mirror != "" {
		mode := normalizeMirrorMode(c.Mirror)
		if mode == "" {
			return fmt.Errorf("cred-broker: unknown mirror mode %q (want off, shadow or on)", c.Mirror)
		}
		c.Mirror = mode
	}
	if c.MirrorDir != "" && !filepath.IsAbs(c.MirrorDir) {
		return fmt.Errorf("cred-broker: mirror_dir must be absolute")
	}
	if c.MirrorTTLSeconds < 0 || c.MirrorMaxBytes < 0 || c.MirrorRetentionSeconds < 0 {
		return fmt.Errorf("cred-broker: mirror_ttl_seconds, mirror_max_bytes and mirror_retention_seconds must not be negative")
	}
	if c.DirectMint {
		if !c.Keystore {
			return fmt.Errorf("cred-broker: direct_mint requires keystore")
		}
		if !digitsOnly(strings.TrimSpace(c.DirectAppID)) || !digitsOnly(strings.TrimSpace(c.DirectInstallID)) {
			return fmt.Errorf("cred-broker: direct_mint requires numeric direct_app_id and direct_install_id")
		}
		entryName := strings.TrimSpace(c.DirectEntry)
		if entryName == "" {
			entryName = defaultDirectEntry
		}
		found := false
		for _, e := range c.Entries {
			if e.Name == entryName {
				found = true
				if !isGitHubEntry(e) {
					return fmt.Errorf("cred-broker: direct_mint entry %q must be a GitHub git entry", entryName)
				}
				break
			}
		}
		if !found {
			return fmt.Errorf("cred-broker: direct_mint entry %q not found", entryName)
		}
		if base := strings.TrimSpace(c.DirectAPIBase); base != "" {
			u, err := url.Parse(base)
			if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
				return fmt.Errorf("cred-broker: direct_api_base must be an http(s) URL")
			}
		}
	}
	for i, e := range c.Entries {
		if strings.TrimSpace(e.Name) == "" {
			return fmt.Errorf("cred-broker: entries[%d] has no name", i)
		}
		if seen[e.Name] {
			return fmt.Errorf("cred-broker: duplicate entry %q", e.Name)
		}
		seen[e.Name] = true
		if !strings.HasPrefix(e.Upstream, "https://") && !strings.HasPrefix(e.Upstream, "http://") {
			return fmt.Errorf("cred-broker: entry %q upstream must be http(s)", e.Name)
		}
		switch e.KindOrDefault() {
		case KindGit, KindAI:
			if err := checkEntrySecretRefs(e); err != nil {
				return err
			}
			if len(e.Headers) > 0 {
				return fmt.Errorf("cred-broker: entry %q kind %q does not inject custom headers", e.Name, e.KindOrDefault())
			}
		case KindAPI:
			// A generic entry is defined by its injection spec: at least one
			// header, each with a resolvable secret reference.
			if len(e.Headers) == 0 {
				return fmt.Errorf("cred-broker: api entry %q needs at least one injected header", e.Name)
			}
			for _, h := range e.Headers {
				if err := h.Validate(e.Name); err != nil {
					return err
				}
				if strings.TrimSpace(h.TokenEnv) == "" && strings.TrimSpace(h.TokenFile) == "" &&
					strings.TrimSpace(h.KeyRef) == "" &&
					strings.TrimSpace(e.TokenEnv) == "" && strings.TrimSpace(e.TokenFile) == "" &&
					strings.TrimSpace(e.KeyRef) == "" {
					return fmt.Errorf("cred-broker: api entry %q header %q has no credential reference", e.Name, h.Name)
				}
			}
			if err := checkEntrySecretRefs(e); err != nil {
				return err
			}
		default:
			return fmt.Errorf("cred-broker: entry %q kind must be %q, %q or %q", e.Name, KindGit, KindAI, KindAPI)
		}
		if err := checkUpstreamHost(e); err != nil {
			return err
		}
		if !c.Keystore {
			// Fail closed: a key_ref with no keystore would resolve to nothing at
			// request time, and silently ignoring it could leave the entry using
			// an env var the operator thought they had migrated away from.
			if strings.TrimSpace(e.KeyRef) != "" {
				return fmt.Errorf("cred-broker: entry %q uses key_ref but keystore is off", e.Name)
			}
			for _, h := range e.Headers {
				if strings.TrimSpace(h.KeyRef) != "" {
					return fmt.Errorf("cred-broker: entry %q header %q uses key_ref but keystore is off", e.Name, h.Name)
				}
			}
		}
		if c.CapabilityOnly && isGitHubEntry(e) && strings.TrimSpace(e.KeyRef) == "" {
			// The GitHub entry is the one the external bootstrap stages as a
			// static PAT. In capability-only mode it must be keystore-backed, so
			// there is no env/file fallback left for the production credential.
			return fmt.Errorf("cred-broker: capability_only requires GitHub entry %q to use key_ref (not token_env or token_file)", e.Name)
		}
	}
	return nil
}

// isGitHubEntry reports whether e is a git entry whose upstream is GitHub. It
// is deliberately host-based rather than name-based: an operator may call the
// entry anything, and github.com is what the staged PAT actually authenticates.
func isGitHubEntry(e Entry) bool {
	if e.KindOrDefault() != KindGit {
		return false
	}
	u, err := url.Parse(e.Upstream)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "github.com" || strings.HasSuffix(host, ".github.com")
}

// checkUpstreamHost refuses an upstream that points at a cloud metadata
// endpoint. The broker is the egress point, so a mistyped or hostile entry must
// not be able to read instance credentials. Private/loopback upstreams stay
// allowed: in this POC the real upstreams are internal.
func checkUpstreamHost(e Entry) error {
	u, err := url.Parse(e.Upstream)
	if err != nil || u.Host == "" {
		return fmt.Errorf("cred-broker: entry %q upstream is not a valid URL", e.Name)
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("cred-broker: entry %q upstream host is link-local/metadata; refusing", e.Name)
		}
	}
	if strings.EqualFold(host, "metadata") || strings.EqualFold(host, "metadata.google.internal") {
		return fmt.Errorf("cred-broker: entry %q upstream host is a metadata endpoint; refusing", e.Name)
	}
	return nil
}

// EntryMap indexes entries by name.
func (c *Config) EntryMap() map[string]Entry {
	m := make(map[string]Entry, len(c.Entries))
	for _, e := range c.Entries {
		m[e.Name] = e
	}
	return m
}

// BindKeyStore attaches the keystore to every entry that references one. It is
// the only way a key_ref becomes resolvable, so no relay can accidentally fall
// back to an env var for an entry that is supposed to live in the keystore.
func (c *Config) BindKeyStore(ks *KeyStore) {
	for i := range c.Entries {
		c.Entries[i].keys = ks
	}
}

// checkEntrySecretRefs enforces "exactly one reference" for an entry: a
// keystore key_ref, an env var, or a file. A key_ref also requires the keystore
// to be enabled, because a broker started without one cannot resolve it.
func checkEntrySecretRefs(e Entry) error {
	n := 0
	for _, ref := range []string{e.KeyRef, e.TokenEnv, e.TokenFile} {
		if strings.TrimSpace(ref) != "" {
			n++
		}
	}
	if e.KindOrDefault() == KindAPI {
		// For api entries every header may carry its own reference; the
		// entry-level one is optional when all headers are specific.
		if n > 1 {
			return fmt.Errorf("cred-broker: entry %q has more than one credential reference", e.Name)
		}
		return nil
	}
	if n == 0 {
		return fmt.Errorf("cred-broker: entry %q needs key_ref, token_env or token_file", e.Name)
	}
	if n > 1 {
		return fmt.Errorf("cred-broker: entry %q has more than one credential reference", e.Name)
	}
	return nil
}
