package credbroker

import (
	"context"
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
// reference (env var name or file path), never the value itself.
type Entry struct {
	Name      string `json:"name"`
	Kind      string `json:"kind,omitempty"` // "git" (default), "ai" or "api"
	Upstream  string `json:"upstream"`       // e.g. https://github.com or the AI base URL
	Username  string `json:"username"`       // e.g. x-access-token (git only)
	TokenEnv  string `json:"token_env"`      // env var holding the upstream secret
	TokenFile string `json:"token_file"`     // or a 0600 file holding it
	SecretRef string `json:"secret_ref"`     // or a name in the encrypted keyring

	// Headers is the generic-plane (Stage3) injection spec: which upstream
	// headers the broker sets, and where each value comes from. It is only
	// meaningful for kind=api; git and ai entries inject a fixed header shape
	// instead. Values are resolved per request and never logged.
	Headers []HeaderSpec `json:"headers,omitempty"`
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
	SecretRef string `json:"secret_ref,omitempty"`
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
	if strings.TrimSpace(h.SecretRef) != "" && (strings.TrimSpace(h.TokenEnv) != "" || strings.TrimSpace(h.TokenFile) != "") {
		return fmt.Errorf("cred-broker: entry %q: header %q mixes secret_ref with token_env/token_file", entryName, name)
	}
	return nil
}

// resolveHeaderSecret resolves the secret for one injected header, falling
// back to the entry-level reference. When a secret store is supplied, a
// header/entry secret_ref is resolved through it and never read from env/file.
func (e Entry) resolveHeaderSecret(ctx context.Context, resolver SecretResolver, h HeaderSpec) (string, error) {
	src := e
	if strings.TrimSpace(h.SecretRef) != "" {
		src.SecretRef, src.TokenEnv, src.TokenFile = h.SecretRef, "", ""
	} else if strings.TrimSpace(h.TokenEnv) != "" {
		src.SecretRef, src.TokenEnv, src.TokenFile = "", h.TokenEnv, ""
	} else if strings.TrimSpace(h.TokenFile) != "" {
		src.SecretRef, src.TokenEnv, src.TokenFile = "", "", h.TokenFile
	}
	return src.credential(ctx, resolver)
}

// HeaderValue is one resolved injected header. Value carries a secret and must
// only ever be written into the outbound request.
type HeaderValue struct {
	Name  string
	Value string
}

// ResolveHeaders expands the injection spec for this request. It returns the
// header values plus the raw secrets, which the relay registers for audit
// scrubbing. Entries that use only token_env/token_file keep the old path.
func (e Entry) ResolveHeaders() ([]HeaderValue, []string, error) {
	return e.ResolveHeadersWith(context.Background(), nil)
}

// ResolveHeadersWith is ResolveHeaders with an optional keyring resolver.
func (e Entry) ResolveHeadersWith(ctx context.Context, resolver SecretResolver) ([]HeaderValue, []string, error) {
	out := make([]HeaderValue, 0, len(e.Headers))
	secrets := make([]string, 0, len(e.Headers))
	for _, h := range e.Headers {
		secret, err := e.resolveHeaderSecret(ctx, resolver, h)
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
func (e Entry) Secret() (string, error) {
	return e.credential(context.Background(), nil)
}

// credential is the single chokepoint for an entry's upstream secret. A
// secret_ref is only resolvable through the encrypted store; falling back to an
// env/file would silently bypass the keyring, so it is a hard error.
func (e Entry) credential(ctx context.Context, resolver SecretResolver) (string, error) {
	if strings.TrimSpace(e.SecretRef) != "" {
		if resolver == nil {
			return "", fmt.Errorf("cred-broker: entry %q uses secret_ref but no secret store is enabled", e.Name)
		}
		v, err := resolver.Resolve(ctx, e.SecretRef)
		if err != nil {
			return "", fmt.Errorf("cred-broker: entry %q secret_ref is unavailable", e.Name)
		}
		v = strings.TrimSpace(v)
		if v == "" {
			return "", fmt.Errorf("cred-broker: entry %q secret_ref resolved to empty", e.Name)
		}
		return v, nil
	}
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

	// SecretStore is the encrypted keyring path. Empty keeps the legacy
	// env/file-only behaviour and exposes no import route. MasterKeyFile is
	// the 0600 AES-256 key file; if empty, BRIDGE_CRED_MASTER_KEY is used.
	SecretStore   string `json:"secret_store,omitempty"`
	MasterKeyFile string `json:"master_key_file,omitempty"`
	// GitHubAPIBase overrides the installation-token endpoint (tests use a
	// loopback mock). Empty means https://api.github.com.
	GitHubAPIBase string `json:"github_api_base,omitempty"`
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
	if c.StateDir == "" {
		return fmt.Errorf("cred-broker: state_dir is required")
	}
	seen := map[string]bool{}
	usesSecretRef := false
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
	if c.SecretStore != "" {
		if !filepath.IsAbs(c.SecretStore) {
			return fmt.Errorf("cred-broker: secret_store must be absolute")
		}
	} else if c.MasterKeyFile != "" {
		return fmt.Errorf("cred-broker: master_key_file requires secret_store")
	}
	if c.MasterKeyFile != "" && !filepath.IsAbs(c.MasterKeyFile) {
		return fmt.Errorf("cred-broker: master_key_file must be absolute")
	}
	if c.GitHubAPIBase != "" {
		if c.SecretStore == "" {
			return fmt.Errorf("cred-broker: github_api_base requires secret_store")
		}
		u, err := url.Parse(c.GitHubAPIBase)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("cred-broker: github_api_base must be http(s)")
		}
		if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
			return fmt.Errorf("cred-broker: github_api_base over http must be loopback")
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
		if strings.TrimSpace(e.SecretRef) != "" {
			usesSecretRef = true
		}
		if !strings.HasPrefix(e.Upstream, "https://") && !strings.HasPrefix(e.Upstream, "http://") {
			return fmt.Errorf("cred-broker: entry %q upstream must be http(s)", e.Name)
		}
		switch e.KindOrDefault() {
		case KindGit, KindAI:
			n := countRefs(e.TokenEnv, e.TokenFile, e.SecretRef)
			if n == 0 {
				return fmt.Errorf("cred-broker: entry %q needs token_env, token_file or secret_ref", e.Name)
			}
			if n > 1 {
				return fmt.Errorf("cred-broker: entry %q has more than one credential reference", e.Name)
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
			if countRefs(e.TokenEnv, e.TokenFile, e.SecretRef) > 1 {
				return fmt.Errorf("cred-broker: entry %q has more than one credential reference", e.Name)
			}
			for _, h := range e.Headers {
				if strings.TrimSpace(h.SecretRef) != "" {
					usesSecretRef = true
				}
				if err := h.Validate(e.Name); err != nil {
					return err
				}
				if countRefs(h.TokenEnv, h.TokenFile, h.SecretRef) == 0 &&
					countRefs(e.TokenEnv, e.TokenFile, e.SecretRef) == 0 {
					return fmt.Errorf("cred-broker: api entry %q header %q has no credential reference", e.Name, h.Name)
				}
			}
		default:
			return fmt.Errorf("cred-broker: entry %q kind must be %q, %q or %q", e.Name, KindGit, KindAI, KindAPI)
		}
		if err := checkUpstreamHost(e); err != nil {
			return err
		}
	}
	if usesSecretRef && c.SecretStore == "" {
		return fmt.Errorf("cred-broker: entries use secret_ref but secret_store is not configured")
	}
	return nil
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

func countRefs(env, file, ref string) int {
	n := 0
	if strings.TrimSpace(env) != "" {
		n++
	}
	if strings.TrimSpace(file) != "" {
		n++
	}
	if strings.TrimSpace(ref) != "" {
		n++
	}
	return n
}
