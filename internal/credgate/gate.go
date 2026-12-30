// Package credgate is the spawn-time credential gate shared by the lease
// executor and the dispatch path.
//
// Background: credential refresh used to live only in a control-plane ensure
// loop (colab-lab admin/rotation), which the real spawn path never invokes.
// Leases therefore kept an old bridge binary, no credential helper shims, a
// staged static PAT, and zero BRIDGE_CRED_* variables in the lane environment.
//
// This package is intentionally called from the actual spawn/assembly points:
//   - bridge serve: before handleExec/startSession starts a child process
//   - acp-remote: before the session env file is uploaded/dispatched
//
// It never prints or returns credential values in audit records. Audit fields
// contain names, counts, booleans, versions, paths and error classes only.
package credgate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/gitexec"
)

const (
	EnvSpawnGate          = "BRIDGE_CRED_SPAWN_GATE"
	EnvBridgePath         = "BRIDGE_CRED_BRIDGE_PATH"
	EnvInstallDir         = "BRIDGE_CRED_INSTALL_DIR"
	EnvRequiredVersion    = "BRIDGE_CRED_LANE_VERSION"
	EnvBridgeURL          = "BRIDGE_CRED_BRIDGE_URL"
	EnvBridgeSHA256       = "BRIDGE_CRED_BRIDGE_SHA256"
	EnvLaneEnvFile        = "BRIDGE_CRED_LEASE_ENV_FILE"
	EnvRefreshMinInterval = "BRIDGE_CRED_REFRESH_MIN_INTERVAL_MS"
	EnvRefreshBackoffBase = "BRIDGE_CRED_REFRESH_BACKOFF_BASE_MS"
	EnvRefreshBackoffMax  = "BRIDGE_CRED_REFRESH_BACKOFF_MAX_MS"
	EnvRefreshDisabled    = "BRIDGE_CRED_REFRESH_DISABLED"

	// DefaultEnvFileDir is where acp-remote uploads its 0600 per-dispatch env
	// file. The server spawn gate only reads files inside this directory.
	// Windows uses C:\work\.acp-env (see defaultEnvFileDir).
	DefaultEnvFileDir = "/tmp/.acp-env"
	// EnvSpawnEnvFileDir overrides the directory on either platform.
	EnvSpawnEnvFileDir = "BRIDGE_CRED_ENV_FILE_DIR"
)

// Config controls the spawn gate. Empty fields receive conservative defaults.
type Config struct {
	// Enabled forces the gate on for every spawn. When false, Auto still
	// activates the gate for credential-dispatch spawns (an acp-remote env
	// file in argv, or BRIDGE_CRED_* in the request env) unless AutoDisabled
	// is set.
	Enabled bool
	// Disabled is the explicit kill switch (BRIDGE_CRED_SPAWN_GATE=off).
	Disabled bool
	// AutoDisabled suppresses auto activation when both credential-plane
	// switches are off. NewFromEnv sets it during rollback so an ordinary
	// acp-remote env file (which also carries model keys) is not mistaken for
	// a credential-dispatch spawn and rejected for missing BRIDGE_CRED_*.
	AutoDisabled bool

	BridgeVersion   string // version of the currently running process
	RequiredVersion string // version the on-disk bridge must report
	BridgePath      string // default: /usr/local/bin/bridge
	InstallDir      string // default: /usr/local/bin
	LaneEnvFile     string // optional fresh per-lease KEY=VALUE source
	EnvFileDir      string // default: /tmp/.acp-env
	LeaseID         string // optional lease identity for audit keys
	LaneID          string // optional default lane identity

	StagedDirs  []string
	StagedFiles []string
	// GitConfigPaths are global git config files whose credential.helper must
	// point at the capability helper, never at a staged store.
	GitConfigPaths []string
	// RewriteGitConfig, when non-nil, overrides the default `git config --file`
	// rewrite (used by tests to stay hermetic).
	RewriteGitConfig func(path string) error
	// BrokerURL is the lane-reachable broker base (BRIDGE_CRED_URL form). When
	// known, refresh also installs the GitHub -> broker remote rewrite
	// (url.<broker>/v1/git/git/github/.insteadOf). Empty = derive from env /
	// lane env file / per-spawn creds; unknown = skip.
	BrokerURL string
	// DirectFetch opts into the direct GitHub fetch mode
	// (BRIDGE_CRED_DIRECT_FETCH=on): fetch stays on github.com and the helper
	// exchanges the capability at the broker for a repo-scoped installation
	// token, while push still rewrites to the broker via pushInsteadOf. Off by
	// default so the legacy broker insteadOf path is unchanged.
	DirectFetch bool
	// RewriteGitRemote overrides the default broker remote rewrite (tests).
	RewriteGitRemote func(path string) error

	MinInterval time.Duration
	BackoffBase time.Duration
	BackoffMax  time.Duration

	BridgeURL    string
	BridgeSHA256 string
}

// Deps are host dependencies; nil fields use the real host implementation.
type Deps struct {
	Getenv           func(string) string
	LookupEnv        func(string) (string, bool) // needed to distinguish unset from set-empty
	LookPath         func(string) (string, error)
	Stat             func(string) (os.FileInfo, error)
	ReadFile         func(string) ([]byte, error)
	Remove           func(string) error
	RemoveAll        func(string) error
	MkdirAll         func(string, os.FileMode) error
	WriteFile        func(string, []byte, os.FileMode) error
	Rename           func(string, string) error
	InstallShims     func(string, string, bool) ([]string, error)
	FindTool         func(string) string
	ProbeVersion     func(string) string
	Download         func(context.Context, string, string) ([]byte, error)
	Now              func() time.Time
	Logf             func(string, ...any)
	HTTPClient       *http.Client
	SkipDefaultProbe bool
}

// Audit is the structured, secret-free spawn gate event. Values are never
// included: only key names/counts, versions, paths, booleans and error class.
type Audit struct {
	Event              string   `json:"event"`
	Lease              string   `json:"lease,omitempty"`
	Lane               string   `json:"lane,omitempty"`
	Kind               string   `json:"kind,omitempty"`
	Action             string   `json:"action"`
	Result             string   `json:"result"`
	Reason             string   `json:"reason,omitempty"`
	KeyCount           int      `json:"key_count"`
	KeyNames           []string `json:"key_names,omitempty"`
	OldRunningVersion  string   `json:"old_running_version,omitempty"`
	DiskVersion        string   `json:"disk_version,omitempty"`
	RequiredVersion    string   `json:"required_version,omitempty"`
	RefreshAction      string   `json:"refresh_action,omitempty"`
	ShimsInstalled     int      `json:"shims_installed,omitempty"`
	ShimsOK            bool     `json:"shims_ok,omitempty"`
	StagedScrubbed     int      `json:"staged_scrubbed,omitempty"`
	StagedClean        bool     `json:"staged_clean,omitempty"`
	GitConfigScrubbed  int      `json:"gitconfig_scrubbed,omitempty"`
	GitConfigOK        bool     `json:"gitconfig_ok,omitempty"`
	GitRemoteRewrite   int      `json:"git_remote_rewrite,omitempty"`
	GitRemoteRewriteOK bool     `json:"git_remote_rewrite_ok,omitempty"`
	GitRewriteProof    string   `json:"git_rewrite_proof,omitempty"` // digest of the verified broker replacement prefix
	DirectFetch        bool     `json:"direct_fetch,omitempty"`
	UpdateMode         string   `json:"update_mode,omitempty"`
	ServeRestart       string   `json:"serve_restart,omitempty"`
	InFlightPreserved  bool     `json:"in_flight_preserved,omitempty"`
	ErrorClass         string   `json:"error_class,omitempty"`
}

// SpawnRequest describes one actual spawn (session or one-shot exec).
type SpawnRequest struct {
	Kind     string // session | exec
	Lane     string // trace / lane identifier for audit
	Lease    string
	ExtraEnv map[string]string
	ChildEnv []string // assembled child env before credential injection or sourcing EnvFile
	EnvFile  string
	Argv     []string
}

type leaseState struct {
	mu                 sync.Mutex
	lastSuccess        time.Time
	lastFailure        time.Time
	lastBrokerURL      string
	lastGitConfigPaths []string
	lastDirectFetch    bool
	failures           int
}

// Gate is safe for concurrent use across lanes. Side effects are serialized
// per lease; returned env maps are per-spawn copies (no shared global env).
type Gate struct {
	cfg          Config
	deps         Deps
	findInjected bool

	statesMu sync.Mutex
	states   map[string]*leaseState
}

// New builds a Gate with defaults filled in.
func New(cfg Config, deps Deps) *Gate {
	d := deps
	if d.LookupEnv == nil {
		if d.Getenv == nil {
			d.LookupEnv = os.LookupEnv
		} else {
			d.LookupEnv = func(k string) (string, bool) {
				v := deps.Getenv(k)
				return v, v != ""
			}
		}
	}
	if d.Getenv == nil {
		d.Getenv = func(k string) string { v, _ := d.LookupEnv(k); return v }
	}
	if !cfg.DirectFetch && credtools.DirectFetchEnabled(d.Getenv) {
		cfg.DirectFetch = true
	}
	if d.LookPath == nil {
		d.LookPath = exec.LookPath
	}
	if d.Stat == nil {
		d.Stat = os.Stat
	}
	if d.ReadFile == nil {
		d.ReadFile = os.ReadFile
	}
	if d.Remove == nil {
		d.Remove = os.Remove
	}
	if d.RemoveAll == nil {
		d.RemoveAll = os.RemoveAll
	}
	if d.MkdirAll == nil {
		d.MkdirAll = os.MkdirAll
	}
	if d.WriteFile == nil {
		d.WriteFile = os.WriteFile
	}
	if d.Rename == nil {
		d.Rename = os.Rename
	}
	if d.InstallShims == nil {
		d.InstallShims = credtools.InstallShims
	}
	if d.FindTool == nil {
		d.FindTool = credtools.FindTool
	}
	if d.ProbeVersion == nil {
		d.ProbeVersion = probeBridgeVersion
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logf == nil {
		d.Logf = func(string, ...any) {}
	}
	if cfg.BridgePath == "" {
		cfg.BridgePath = firstNonEmpty(d.Getenv(EnvBridgePath), "/usr/local/bin/bridge")
	}
	findInjected := deps.FindTool != nil
	if cfg.InstallDir == "" {
		cfg.InstallDir = firstNonEmpty(d.Getenv(EnvInstallDir), filepath.Dir(cfg.BridgePath))
	}
	if cfg.EnvFileDir == "" {
		cfg.EnvFileDir = firstNonEmpty(d.Getenv(EnvSpawnEnvFileDir), defaultEnvFileDir(runtime.GOOS, d.Getenv))
	}
	if cfg.LeaseID == "" {
		cfg.LeaseID = firstNonEmpty(d.Getenv("BRIDGE_RUNTIME_ID"), d.Getenv("BRIDGE_LEASE_ID"), "local")
	}
	if cfg.RequiredVersion == "" {
		cfg.RequiredVersion = strings.TrimSpace(d.Getenv(EnvRequiredVersion))
	}
	if cfg.BridgeURL == "" {
		cfg.BridgeURL = strings.TrimSpace(d.Getenv(EnvBridgeURL))
	}
	if strings.TrimSpace(cfg.BrokerURL) == "" {
		cfg.BrokerURL = strings.TrimSpace(d.Getenv(credbroker.EnvCredURL))
	}
	if cfg.BridgeSHA256 == "" {
		cfg.BridgeSHA256 = strings.TrimSpace(d.Getenv(EnvBridgeSHA256))
	}
	if cfg.LaneEnvFile == "" {
		cfg.LaneEnvFile = strings.TrimSpace(d.Getenv(EnvLaneEnvFile))
	}
	if len(cfg.StagedDirs) == 0 {
		cfg.StagedDirs = []string{"/work/gitcred-stage"}
	}
	if len(cfg.StagedFiles) == 0 {
		cfg.StagedFiles = []string{
			"/root/.config/git/credentials",
			"/home/bridge/.config/git/credentials",
			"/tmp/.git-credentials",
			"/root/.git-credentials",
		}
	}
	if len(cfg.GitConfigPaths) == 0 {
		if p := gitConfigForEnv(d.LookupEnv); p != "" {
			cfg.GitConfigPaths = []string{p}
		}
	}
	if cfg.RewriteGitConfig == nil {
		cfg.RewriteGitConfig = rewriteGitConfigCapability
	}
	if cfg.MinInterval <= 0 {
		cfg.MinInterval = durationEnvMS(d.Getenv, EnvRefreshMinInterval, 2000*time.Millisecond)
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = durationEnvMS(d.Getenv, EnvRefreshBackoffBase, time.Second)
	}
	if cfg.BackoffMax <= 0 {
		cfg.BackoffMax = durationEnvMS(d.Getenv, EnvRefreshBackoffMax, 30*time.Second)
	}
	if cfg.BridgeURL != "" {
		if u, err := url.Parse(cfg.BridgeURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			// An invalid updater URL disables the updater (fail-closed later if
			// a version mismatch requires one). Never log the raw URL.
			cfg.BridgeURL = ""
		}
	}
	g := &Gate{cfg: cfg, deps: d, states: map[string]*leaseState{}}
	g.findInjected = findInjected
	return g
}

// NewFromEnv builds a Gate from the serving process environment.
//
// Default: explicit kill switch off; automatic activation for credential
// dispatch spawns (acp env file / BRIDGE_CRED_* request env). Setting
// BRIDGE_CRED_SPAWN_GATE=on forces the gate for every child spawn;
// BRIDGE_CRED_CAPABILITY_ONLY=on or BRIDGE_CRED_DISPATCH=on defaults it on.
func NewFromEnv(runningVersion string, logf func(string, ...any)) *Gate {
	return NewFromEnvForHome(runningVersion, "", logf)
}

// NewFromEnvForHome targets the configured child home rather than the home
// of the serving process. An empty home uses the environment (standalone CLI).
func NewFromEnvForHome(runningVersion, childHome string, logf func(string, ...any)) *Gate {
	getenv := os.Getenv
	cfg := Config{BridgeVersion: runningVersion, DirectFetch: credtools.DirectFetchEnabled(getenv)}
	if filepath.IsAbs(childHome) {
		cfg.GitConfigPaths = []string{filepath.Join(childHome, ".gitconfig")}
	}
	if raw := strings.TrimSpace(getenv(EnvSpawnGate)); raw != "" {
		switch strings.ToLower(raw) {
		case "off", "0", "false", "no":
			cfg.Disabled = true
		case "on", "1", "true", "yes":
			cfg.Enabled = true
		}
	} else if envOn(getenv, "BRIDGE_CRED_CAPABILITY_ONLY") || envOn(getenv, "BRIDGE_CRED_DISPATCH") {
		cfg.Enabled = true
	} else {
		// Both plane switches are off and there is no explicit spawn gate:
		// stay inert even when the child argv names an acp env file. This is
		// the single-lease canary rollback contract.
		cfg.AutoDisabled = true
	}
	return New(cfg, Deps{Logf: logf})
}

func gitConfigForEnv(lookup func(string) (string, bool)) string {
	if p, set := lookup("GIT_CONFIG_GLOBAL"); set {
		// Git treats an empty override as disabling normal global config lookup.
		// A relative path is cwd-dependent; do not repair a different file.
		if filepath.IsAbs(p) {
			return p
		}
		return ""
	}
	home, _ := lookup("HOME")
	if home == "" && runtime.GOOS == "windows" {
		home, _ = lookup("USERPROFILE")
	}
	if filepath.IsAbs(home) {
		return filepath.Join(home, ".gitconfig")
	}
	return ""
}

func (g *Gate) spawnGitConfigPaths(childEnv []string, sourced map[string]string) []string {
	if childEnv == nil {
		return g.cfg.GitConfigPaths
	}
	p := gitConfigForEnv(func(key string) (string, bool) {
		if v, ok := sourced[key]; ok {
			return v, true
		}
		// Match os/exec: the last environment entry wins.
		for i := len(childEnv) - 1; i >= 0; i-- {
			k, v, _ := strings.Cut(childEnv[i], "=")
			if k == key || (runtime.GOOS == "windows" && strings.EqualFold(k, key)) {
				return v, true
			}
		}
		return "", false
	})
	if p == "" {
		return nil
	}
	return []string{p}
}

func envOn(getenv func(string) string, key string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func durationEnvMS(getenv func(string) string, key string, def time.Duration) time.Duration {
	if raw := strings.TrimSpace(getenv(key)); raw != "" {
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err == nil && n > 0 {
			return time.Duration(n) * time.Millisecond
		}
	}
	return def
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func probeBridgeVersion(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

// localBrokerURL resolves the non-secret broker base for standalone refresh.
// Preserve an invalid configured value so refresh can reject it, not skip it;
// an absent value falls back to the canonical broker base so refresh without
// BRIDGE_CRED_URL still installs the insteadOf rewrite.
func (g *Gate) localBrokerURL() string {
	if g.cfg.BrokerURL != "" {
		return g.cfg.BrokerURL
	}
	if g.cfg.LaneEnvFile != "" {
		if p, ok := g.safeEnvFile(g.cfg.LaneEnvFile); ok {
			if raw, err := g.deps.ReadFile(p); err == nil && len(raw) <= 64<<10 {
				return credtools.EffectiveBrokerURL(parseEnvPairs(raw)[credbroker.EnvCredURL])
			}
		}
	}
	return credtools.DefaultBrokerURL
}

func rewriteGitConfigCapability(path string) error {
	if err := credtools.EnsureGitConfig(path); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := gitexec.Cmd(ctx, "", "config", "--file", path, "--replace-all",
		"credential.helper", "!"+credtools.HelperName)
	if out, err := cmd.CombinedOutput(); err != nil {
		// Never include command output: a malformed config could contain a
		// tokenized URL. Report only the error class and path.
		_ = out
		return fmt.Errorf("git config rewrite failed: %w", err)
	}
	return nil
}

func (g *Gate) lease(lease string) *leaseState {
	if lease == "" {
		lease = g.cfg.LeaseID
	}
	g.statesMu.Lock()
	defer g.statesMu.Unlock()
	st := g.states[lease]
	if st == nil {
		st = &leaseState{}
		g.states[lease] = st
	}
	return st
}

func (g *Gate) logAudit(a Audit) {
	a.Event = "cred_spawn_audit"
	b, err := json.Marshal(a)
	if err != nil {
		g.deps.Logf("CRED-SPAWN-AUDIT result=%s reason=%s", a.Result, a.Reason)
		return
	}
	g.deps.Logf("CRED-SPAWN-AUDIT %s", string(b))
}

// PrepareSpawn runs the per-lease refresh/scrub/version check and returns a
// fresh per-lane copy of the seven BRIDGE_CRED_* variables. It fails closed:
// if the gate is active and any key/tool/version/config refresh fails, it
// returns an error and the caller MUST NOT start the child process.
func (g *Gate) PrepareSpawn(ctx context.Context, req SpawnRequest) (map[string]string, Audit, error) {
	if g == nil || g.cfg.Disabled {
		return nil, Audit{}, nil
	}
	lane := firstNonEmpty(req.Lane, g.cfg.LaneID)
	lease := firstNonEmpty(req.Lease, g.cfg.LeaseID)
	audit := Audit{
		Lease: lease, Lane: lane, Kind: req.Kind,
		Action: "spawn_inject", OldRunningVersion: g.cfg.BridgeVersion,
		RequiredVersion: g.cfg.RequiredVersion,
	}
	// Keep KeyCount at 7 only on success; on failure 0.
	audit.KeyCount = 0

	envFile := strings.TrimSpace(req.EnvFile)
	if envFile == "" {
		envFile = envFileFromArgv(req.Argv)
	}
	explicitEnv := credEnvFromMap(req.ExtraEnv)
	autoActive := !g.cfg.AutoDisabled && (len(explicitEnv) > 0 || envFile != "")
	active := g.cfg.Enabled || autoActive
	if !active {
		// Rollback path: the credential plane is off. An acp env file may still
		// exist for model secrets; it is not credential-dispatch and must not be
		// rejected for missing BRIDGE_CRED_* keys.
		audit.Result = "skip"
		audit.Reason = "cred_plane_disabled"
		return nil, audit, nil
	}

	// Resolve the values the child will actually see first, including the
	// sourced file. Bad spawn input is not evidence of a broken lease refresh.
	sourced, err := g.readSpawnEnvFile(envFile)
	directFetch := g.directFetchForSpawn(sourced)
	var creds map[string]string
	if err == nil {
		creds, err = g.resolveCreds(req.ExtraEnv, sourced)
	}
	gitPaths := g.spawnGitConfigPaths(req.ChildEnv, sourced)
	if err == nil && len(gitPaths) == 0 {
		err = errors.New("gitremote_rewrite_failed")
	}
	if err != nil {
		audit.Result = "reject"
		audit.Reason = err.Error()
		audit.ErrorClass = audit.Reason
		g.logAudit(audit)
		return nil, audit, fmt.Errorf("cred spawn rejected: %s", audit.Reason)
	}
	brokerURL := creds[credbroker.EnvCredURL]
	st := g.lease(lease)
	st.mu.Lock()
	defer st.mu.Unlock()

	now := g.deps.Now()
	// Backoff on failures prevents a hot spawn loop from hammering downloads,
	// broker reads or disk scrub operations.
	if st.failures > 0 && !st.lastFailure.IsZero() {
		back := g.cfg.BackoffBase << minInt(st.failures-1, 5)
		if back > g.cfg.BackoffMax {
			back = g.cfg.BackoffMax
		}
		if now.Sub(st.lastFailure) < back {
			audit.Result = "reject"
			audit.Reason = "refresh_backoff"
			audit.ErrorClass = "refresh_backoff"
			g.logAudit(audit)
			return nil, audit, fmt.Errorf("cred spawn rejected: refresh_backoff")
		}
	}

	refreshNeeded := st.lastSuccess.IsZero() || st.lastBrokerURL != brokerURL ||
		st.lastDirectFetch != directFetch ||
		!slices.Equal(st.lastGitConfigPaths, gitPaths) || now.Sub(st.lastSuccess) >= g.cfg.MinInterval
	refreshAction := "noop"
	if refreshNeeded {
		act, rerr := g.refreshLeaseLocked(ctx, &audit, brokerURL, gitPaths, directFetch)
		if rerr != nil {
			st.failures++
			st.lastFailure = now
			audit.Result = "reject"
			audit.RefreshAction = act
			if audit.Reason == "" {
				audit.Reason = "refresh_failed"
			}
			audit.ErrorClass = audit.Reason
			g.logAudit(audit)
			return nil, audit, fmt.Errorf("cred spawn rejected: %s", audit.Reason)
		}
		refreshAction = act
		st.failures = 0
		st.lastSuccess = now
		st.lastBrokerURL = brokerURL
		st.lastGitConfigPaths = slices.Clone(gitPaths)
		st.lastDirectFetch = directFetch
	}
	audit.RefreshAction = refreshAction
	audit.UpdateMode = "atomic_replace_no_restart"
	audit.ServeRestart = "skipped"
	audit.InFlightPreserved = true

	audit.Result = "ok"
	audit.Reason = ""
	audit.ErrorClass = ""
	audit.KeyCount = len(creds)
	audit.KeyNames = credtools.CredKeys()
	audit.DiskVersion = g.deps.ProbeVersion(g.cfg.BridgePath)
	g.logAudit(audit)
	return creds, audit, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// BrokerRewriteProof identifies the verified replacement prefix without
// logging the URL. Older refresh-lane builds counted unverified writes.
func BrokerRewriteProof(brokerURL string) string {
	prefix, ok := credtools.BrokerRemotePrefix(brokerURL)
	if !ok {
		return ""
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(prefix)))
}

// refreshLeaseLocked performs the actual lease-side repair. It is idempotent:
// when tools/config/version are already current it records no changes.
func (g *Gate) refreshLeaseLocked(ctx context.Context, audit *Audit, brokerURL string, gitPaths []string, directFetch bool) (string, error) {
	brokerURL = credtools.EffectiveBrokerURL(brokerURL)
	if _, ok := credtools.BrokerRemotePrefix(brokerURL); !ok || len(gitPaths) == 0 {
		audit.Reason = "gitremote_rewrite_failed"
		return "refreshed", errors.New(audit.Reason)
	}
	changed := false
	// 1) Shim/helper presence.
	helper := g.deps.FindTool(credtools.HelperName)
	lease := g.deps.FindTool(credtools.LeaseName)
	if helper == "" || lease == "" {
		if _, err := g.deps.InstallShims(g.cfg.BridgePath, g.cfg.InstallDir, false); err != nil {
			audit.Reason = "shim_install_failed"
			return "refreshed", err
		}
		changed = true
		audit.ShimsInstalled = countMissing(2, helper, lease)
	}
	helper = g.deps.FindTool(credtools.HelperName)
	lease = g.deps.FindTool(credtools.LeaseName)
	if helper == "" || lease == "" {
		audit.Reason = "shim_missing"
		return "refreshed", errors.New("shim_missing")
	}
	// Presence is not enough: read the installed bytes and verify generated
	// shims point at this bridge (standalone binaries still count). A stale
	// or unreadable shim must reject the refresh, never set ShimsOK.
	for _, pair := range []struct{ name, path string }{{credtools.HelperName, helper}, {credtools.LeaseName, lease}} {
		body, err := g.deps.ReadFile(pair.path)
		if err != nil {
			if g.findInjected && os.IsNotExist(err) {
				continue // injected resolver may describe a virtual tool in tests
			}
			audit.Reason = "shim_content_mismatch"
			return "refreshed", fmt.Errorf("%s unreadable", pair.name)
		}
		if err := credtools.VerifyCredentialToolBody(pair.name, pair.path, body, g.cfg.BridgePath, g.deps.Stat); err != nil {
			audit.Reason = "shim_content_mismatch"
			return "refreshed", err
		}
	}
	audit.ShimsOK = true

	// 2) Scrub staged static-PAT stores. Existence/unlink only: never read or
	// log their contents.
	scrubbed := 0
	for _, dir := range g.cfg.StagedDirs {
		if fi, err := g.deps.Stat(dir); err == nil {
			_ = fi // only existence/type matters; contents are never read
			if err := g.deps.RemoveAll(dir); err != nil {
				audit.Reason = "staged_scrub_failed"
				return "refreshed", err
			}
			scrubbed++
		}
	}
	for _, f := range g.cfg.StagedFiles {
		if _, err := g.deps.Stat(f); err == nil {
			if err := g.deps.Remove(f); err != nil {
				audit.Reason = "staged_scrub_failed"
				return "refreshed", err
			}
			scrubbed++
		}
	}
	audit.StagedScrubbed = scrubbed
	audit.StagedClean = true
	if scrubbed > 0 {
		changed = true
	}

	// 3) Bootstrap and verify broker rewrites before switching the helper.
	// The helper never hands a capability to GitHub/CNB. A missing config is
	// not a successful no-op: this may be the first spawn on a clean HOME.
	// brokerURL always carries a value (effective canonical default when the
	// environment had no BRIDGE_CRED_URL), so the rewrite is never skipped.
	audit.DirectFetch = directFetch
	rewriteRemote := g.cfg.RewriteGitRemote
	if rewriteRemote == nil {
		if directFetch {
			rewriteRemote = func(path string) error {
				return credtools.InstallDirectFetchRewrite(path, brokerURL)
			}
		} else {
			rewriteRemote = func(path string) error {
				return credtools.InstallBrokerRemoteRewrite(path, brokerURL)
			}
		}
	}
	for _, p := range gitPaths {
		if err := rewriteRemote(p); err != nil {
			audit.Reason = "gitremote_rewrite_failed"
			return "refreshed", err
		}
		audit.GitRemoteRewrite++
	}
	audit.GitRemoteRewriteOK = audit.GitRemoteRewrite > 0
	for _, p := range gitPaths {
		if err := g.cfg.RewriteGitConfig(p); err != nil {
			audit.Reason = "gitconfig_rewrite_failed"
			return "refreshed", err
		}
		audit.GitConfigScrubbed++
	}
	audit.GitConfigOK = audit.GitConfigScrubbed > 0
	if audit.GitConfigOK && audit.GitRemoteRewriteOK {
		audit.GitRewriteProof = BrokerRewriteProof(brokerURL)
	}
	changed = changed || audit.GitConfigOK || audit.GitRemoteRewriteOK

	// 4) Version contract: probe the binary on disk. Never restart or signal
	// the running serve or any in-flight pi: replace atomically if an updater
	// is configured; the running process finishes naturally, new spawns and
	// shims use the replaced binary.
	diskVer := g.deps.ProbeVersion(g.cfg.BridgePath)
	verChanged := false
	if g.cfg.RequiredVersion != "" && diskVer != g.cfg.RequiredVersion {
		if g.cfg.BridgeURL == "" {
			audit.Reason = "version_stale_no_updater"
			return "refreshed", fmt.Errorf("bridge version %q != required %q and no updater configured", diskVer, g.cfg.RequiredVersion)
		}
		body, err := g.download(ctx, g.cfg.BridgeURL, g.cfg.BridgeSHA256)
		if err != nil {
			audit.Reason = "bridge_update_failed"
			return "refreshed", err
		}
		if err := g.atomicReplace(g.cfg.BridgePath, body); err != nil {
			audit.Reason = "bridge_update_failed"
			return "refreshed", err
		}
		verChanged = true
		changed = true
		diskVer = g.deps.ProbeVersion(g.cfg.BridgePath)
		if g.cfg.RequiredVersion != "" && diskVer != g.cfg.RequiredVersion {
			audit.Reason = "version_mismatch_after_update"
			return "updated", fmt.Errorf("bridge version after update %q != required %q", diskVer, g.cfg.RequiredVersion)
		}
	}
	audit.DiskVersion = diskVer
	if verChanged {
		audit.UpdateMode = "atomic_replace_no_restart"
		audit.ServeRestart = "skipped"
		audit.InFlightPreserved = true
		return "updated", nil
	}
	if changed {
		return "refreshed", nil
	}
	return "noop", nil
}

// directFetchForSpawn resolves the lane flag from the env file the child will
// actually source. A per-lane env file is the delivery vehicle for the canary
// flag, so the serving process environment alone is not authoritative: an
// explicit value in the sourced file (including 0/off for rollback) wins over
// the process-level default. No value is logged.
func (g *Gate) directFetchForSpawn(sourced map[string]string) bool {
	if v, ok := sourced[credtools.EnvDirectFetch]; ok {
		return credtools.DirectFetchEnabled(func(k string) string {
			if k == credtools.EnvDirectFetch {
				return v
			}
			return ""
		})
	}
	return g.cfg.DirectFetch
}

func countMissing(total int, present ...string) int {
	n := 0
	for _, p := range present {
		if p == "" {
			n++
		}
	}
	if n > total {
		return total
	}
	return n
}

func (g *Gate) download(ctx context.Context, rawURL, wantSHA string) ([]byte, error) {
	if g.deps.Download != nil {
		return g.deps.Download(ctx, rawURL, wantSHA)
	}
	cli := g.deps.HTTPClient
	if cli == nil {
		cli = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("bridge update request invalid")
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bridge update download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bridge update http %d", resp.StatusCode)
	}
	const maxBin = 128 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBin+1))
	if err != nil {
		return nil, fmt.Errorf("bridge update read failed")
	}
	if len(body) == 0 || len(body) > maxBin {
		return nil, fmt.Errorf("bridge update bad size")
	}
	if wantSHA != "" {
		sum := sha256.Sum256(body)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), strings.TrimSpace(wantSHA)) {
			return nil, fmt.Errorf("bridge update sha256 mismatch")
		}
	}
	return body, nil
}

func (g *Gate) atomicReplace(dst string, body []byte) error {
	if len(body) == 0 {
		return fmt.Errorf("empty bridge binary")
	}
	dir := filepath.Dir(dst)
	if err := g.deps.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := dst + ".credgate.tmp"
	if err := g.deps.WriteFile(tmp, body, 0o755); err != nil {
		return err
	}
	if err := g.deps.Rename(tmp, dst); err != nil {
		_ = g.deps.Remove(tmp)
		return err
	}
	return nil
}

func (g *Gate) readSpawnEnvFile(envFile string) (map[string]string, error) {
	if envFile == "" {
		return nil, nil
	}
	p, ok := g.safeEnvFile(envFile)
	if !ok {
		return nil, errors.New("cred_source_error")
	}
	raw, err := g.deps.ReadFile(p)
	if err != nil {
		return nil, errors.New("cred_source_error")
	}
	if len(raw) > 64<<10 {
		return nil, errors.New("cred_source_too_large")
	}
	return parseEnvPairs(raw), nil
}

// resolveCreds mirrors the child: the private sourced file overlays request
// env, and the lease file fills missing keys only. Never use process-wide
// credentials as a cross-lane fallback. Only the seven contract keys are copied.
func (g *Gate) resolveCreds(extra, sourced map[string]string) (map[string]string, error) {
	creds := credEnvFromMap(extra)
	merge := func(m map[string]string, overwrite bool) {
		for _, k := range credtools.CredKeys() {
			v, present := m[k]
			_, existing := creds[k]
			if present && (overwrite || !existing) {
				creds[k] = v
			}
		}
	}
	merge(sourced, true)
	if len(creds) < len(credtools.CredKeys()) && g.cfg.LaneEnvFile != "" {
		p, ok := g.safeEnvFile(g.cfg.LaneEnvFile)
		if !ok {
			return nil, errors.New("lane_env_error")
		}
		raw, err := g.deps.ReadFile(p)
		if err != nil {
			return nil, errors.New("lane_env_error")
		}
		if len(raw) > 64<<10 {
			return nil, errors.New("cred_source_too_large")
		}
		merge(parseEnvPairs(raw), false)
	}
	pairs := make([]string, 0, len(creds))
	for k, v := range creds {
		pairs = append(pairs, k+"="+v)
	}
	if missing := credtools.MissingCredKeys(pairs); len(missing) > 0 {
		// Names only, never values.
		return nil, fmt.Errorf("missing_cred_env:%s", strings.Join(missing, ","))
	}
	if bad := validateCredShape(creds); bad != "" {
		return nil, errors.New(bad)
	}
	return creds, nil
}

func validateCredShape(creds map[string]string) string {
	if _, ok := credtools.BrokerRemotePrefix(creds[credbroker.EnvCredURL]); !ok {
		return "cred_url_invalid"
	}
	tok := creds[credbroker.EnvCredToken]
	if !strings.HasPrefix(tok, "cbt_") || len(tok) < 16 {
		return "cred_token_shape"
	}
	exp := creds[credbroker.EnvCredExpires]
	if exp != "" {
		t, err := time.Parse(time.RFC3339, exp)
		if err != nil {
			return "cred_expiry_unparseable"
		}
		if !t.After(time.Now().Add(-time.Minute)) {
			return "cred_expired"
		}
	}
	return ""
}

func credEnvFromMap(m map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range credtools.CredKeys() {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

func commandBase(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func envFileFromArgv(argv []string) string {
	// Recognize invocations that source the dispatch file; chmod/rm (and
	// other commands mentioning the path) must not trigger auto-injection.
	var path string
	switch {
	case len(argv) >= 5 && argv[0] == "/bin/sh" && argv[1] == "-c" && argv[3] == "acp-env":
		path = argv[4]
	case len(argv) >= 3 && filepath.Base(argv[0]) == "bridge" && argv[1] == "-env-file":
		path = argv[2]
	case len(argv) >= 4 && strings.EqualFold(commandBase(argv[0]), "powershell.exe"):
		// Windows ACP: powershell -File <acp-*.ps1> <acp-*.env> <adapter> ...
		for i := 1; i+2 < len(argv); i++ {
			if strings.EqualFold(argv[i], "-File") &&
				strings.HasSuffix(strings.ToLower(argv[i+1]), ".ps1") &&
				strings.HasSuffix(strings.ToLower(argv[i+2]), ".env") {
				path = argv[i+2]
				break
			}
		}
	}
	if !filepath.IsAbs(path) || !strings.HasSuffix(path, ".env") {
		return ""
	}
	return filepath.Clean(path)
}

func defaultEnvFileDir(goos string, getenv func(string) string) string {
	if goos != "windows" {
		return DefaultEnvFileDir
	}
	drive := strings.TrimRight(strings.TrimSpace(getenv("SystemDrive")), `\/`)
	if drive == "" {
		drive = "C:"
	}
	return drive + `\work\.acp-env`
}

func envFilePermOK(goos string, mode os.FileMode) bool {
	if goos == "windows" {
		// Go reports synthesized 0666/0444 modes on Windows. The directory
		// boundary and the ACL applied by acp-remote are the control there.
		return true
	}
	return mode.Perm()&0o077 == 0
}

func (g *Gate) safeEnvFile(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	c := filepath.Clean(path)
	// Only accept a regular private file directly under the configured
	// env-file dir (or the explicit LaneEnvFile path).
	allowed := g.cfg.LaneEnvFile != "" && c == filepath.Clean(g.cfg.LaneEnvFile)
	if !allowed {
		rel, err := filepath.Rel(filepath.Clean(g.cfg.EnvFileDir), c)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.Contains(rel, string(filepath.Separator)) {
			return "", false
		}
	}
	fi, err := g.deps.Stat(c)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	// The per-dispatch capability file must stay private; reject group/other
	// readable files rather than injecting credentials from them.
	if !envFilePermOK(runtime.GOOS, fi.Mode()) {
		return "", false
	}
	return c, true
}

// parseEnvPairs extracts KEY=VALUE from raw KEY=VALUE or `export K='V'` files.
// Callers use credential keys and Git config selectors; no value is logged.
func parseEnvPairs(raw []byte) map[string]string {
	out := map[string]string{}
	lines := strings.Split(string(raw), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
			v = v[1 : len(v)-1]
			v = strings.ReplaceAll(v, `'\''`, `'`)
		} else if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out
}

// MergeEnv returns a fresh copy of base with creds overlaid. No input map is
// mutated, so concurrent lanes cannot cross-contaminate each other.
func MergeEnv(base, creds map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(creds))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range creds {
		out[k] = v
	}
	return out
}

// RefreshLocal runs the same lease-side refresh used by PrepareSpawn without
// resolving credentials. It is exposed for `bridge cred refresh-lane`, which
// the dispatch path invokes over /v1/exec before uploading the env file.
func (g *Gate) RefreshLocal(ctx context.Context) (Audit, error) {
	audit := Audit{
		Lease: g.cfg.LeaseID, Lane: g.cfg.LaneID, Kind: "refresh",
		Action: "refresh_lane", OldRunningVersion: g.cfg.BridgeVersion,
		RequiredVersion: g.cfg.RequiredVersion,
	}
	st := g.lease(g.cfg.LeaseID)
	st.mu.Lock()
	defer st.mu.Unlock()
	now := g.deps.Now()
	if st.failures > 0 && !st.lastFailure.IsZero() {
		back := g.cfg.BackoffBase << minInt(st.failures-1, 5)
		if back > g.cfg.BackoffMax {
			back = g.cfg.BackoffMax
		}
		if now.Sub(st.lastFailure) < back {
			audit.Result = "reject"
			audit.Reason = "refresh_backoff"
			audit.ErrorClass = "refresh_backoff"
			g.logAudit(audit)
			return audit, fmt.Errorf("refresh_backoff")
		}
	}
	brokerURL := g.localBrokerURL()
	act, err := g.refreshLeaseLocked(ctx, &audit, brokerURL, g.cfg.GitConfigPaths, g.cfg.DirectFetch)
	audit.RefreshAction = act
	audit.UpdateMode = "atomic_replace_no_restart"
	audit.ServeRestart = "skipped"
	audit.InFlightPreserved = true
	if err != nil {
		st.failures++
		st.lastFailure = now
		audit.Result = "reject"
		if audit.Reason == "" {
			audit.Reason = "refresh_failed"
		}
		audit.ErrorClass = audit.Reason
		g.logAudit(audit)
		return audit, err
	}
	st.failures = 0
	st.lastSuccess = now
	st.lastBrokerURL = brokerURL
	st.lastGitConfigPaths = slices.Clone(g.cfg.GitConfigPaths)
	audit.Result = "ok"
	audit.DiskVersion = g.deps.ProbeVersion(g.cfg.BridgePath)
	g.logAudit(audit)
	return audit, nil
}
