package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/preflight"
)

// Stage4 dispatch-time credential wiring.
//
// Default OFF: with no BRIDGE_CRED_DISPATCH the runner never creates a client,
// never reads a declaration and never appends an environment variable. The
// existing lane credential path is untouched.
//
// When explicitly enabled, the only injection point is right before buildArgv
// uploads the 0600 env file. The lane gets BRIDGE_CRED_* (a short-lived
// capability plus broker URL), never an upstream credential. Settlement,
// cancellation and process exit revoke the capability.

const (
	envCredDispatch          = "BRIDGE_CRED_DISPATCH"
	envCredAdminSocket       = "BRIDGE_CRED_ADMIN_SOCKET"
	envCredBrokerURL         = "BRIDGE_CRED_URL"
	envCredDeclaration       = "BRIDGE_CRED_DECLARATION"
	envCredDeclarationFile   = "BRIDGE_CRED_DECLARATION_FILE"
	envCredTTLSeconds        = "BRIDGE_CRED_TTL_S"
	envCredMaxTTLSeconds     = "BRIDGE_CRED_MAX_TTL_S"
	envCredRepo              = "BRIDGE_CRED_REPO"
	credDispatchMaxDeclBytes = 1 << 20

	// envCredFolderRepoMap maps control-plane folder path prefixes to the
	// exact repo a dispatch from that folder binds to. It covers folders that
	// are not git worktrees on the control plane (no origin URL to select
	// from). See parseFolderRepoMapFile.
	envCredFolderRepoMap = credFolderRepoMapEnvName
	// envCredRepoProbe enables the pre-dispatch broker repo probe (see
	// cred_repo_probe.go). Explicit on/off wins; unset defaults to on in
	// capability-only mode and off otherwise.
	envCredRepoProbe = "BRIDGE_CRED_REPO_PROBE"

	// Stage7: how the dispatch path obtains its capability. "" and "issue"
	// keep the Stage4 behaviour (one fresh capability per dispatch). "lease"
	// reuses the lease capability from a 0600 token file (share on the lease's
	// own lane, one-hop derive for another lane).
	envCredDispatchMode   = "BRIDGE_CRED_DISPATCH_MODE"
	envCredLeaseTokenFile = "BRIDGE_CRED_LEASE_TOKEN_FILE"
	// envCredLeaseTokenMap optionally maps exact repositories to the 0600
	// token file of the parent lease that covers each one. It lets the folder
	// selector use four exact leases instead of widening any lease to a
	// wildcard repo.
	envCredLeaseTokenMap = "BRIDGE_CRED_LEASE_TOKEN_MAP"

	// Stage8: fail-closed capability-only mode. When on, the runner refuses
	// to start (or to dispatch) unless a capability could be issued; it never
	// falls back to a static PAT in the base environment. Off by default.
	envCredCapabilityOnly = "BRIDGE_CRED_CAPABILITY_ONLY"

	// envCredLaneVersion pins the executor build the lane must report before a
	// capability is dispatched to it. Unset means "any build that reports the
	// credential plane", which still refuses a pre-fix binary (those report
	// nothing). See docs/cred-dispatch-lane-env-20261214.md.
	envCredLaneVersion = "BRIDGE_CRED_LANE_VERSION"

	credDispatchModeIssue = "issue"
	credDispatchModeLease = "lease"
)

type dispatchDeclaration struct {
	Kind       string             `json:"kind,omitempty"`
	Repo       string             `json:"repo,omitempty"`
	TTLSeconds int                `json:"ttl_s,omitempty"`
	MaxTTL     int                `json:"max_ttl_s,omitempty"`
	Grants     []credbroker.Grant `json:"grants"`
}

type credDispatchConfig struct {
	AdminSocket string
	BrokerURL   string
	Spec        credbroker.DispatchSpec
	// Mode is credDispatchModeIssue (default) or credDispatchModeLease.
	Mode string
	// LeaseTokenFile is the 0600 file holding the parent lease capability when
	// Mode is "lease". It is re-read on every dispatch so a rotated lease
	// token takes effect without restarting the runner. When LeaseTokenFiles
	// has an entry for the selected repo, that entry takes precedence.
	LeaseTokenFile string
	// LeaseTokenFiles maps a canonical exact repo (owner/repo.git) to its own
	// 0600 parent-lease token file. It is empty unless
	// BRIDGE_CRED_LEASE_TOKEN_MAP is configured.
	LeaseTokenFiles map[string]string
	// RepoPinned is true when BRIDGE_CRED_REPO explicitly names the repository.
	// An explicit pin wins over the folder's origin; otherwise the declaration
	// is only the fallback for non-git folders.
	RepoPinned bool
	// FolderRepos maps cleaned absolute folder path prefixes to canonical
	// exact repositories (BRIDGE_CRED_FOLDER_REPO_MAP). It is consulted when
	// the dispatched folder has no usable git origin.
	FolderRepos map[string]string
	// RepoProbe enables the pre-dispatch ls-remote-equivalent probe of the
	// selected repository through the broker git relay.
	RepoProbe bool
	// CapabilityOnly makes a failed issuance fatal for the lane instead of
	// continuing with the base environment (which may still point at the
	// image's static PAT). It also strips static-PAT git env pointers.
	CapabilityOnly bool
	// LaneVersion, when set, is the exact bridge_version a lane must report
	// before it may receive a capacity-only dispatch. It closes the "old lease
	// kept the old binary" hole: a lease that never got refreshed fails loudly
	// instead of serving with a stale helper.
	LaneVersion string
}

// credDispatchLeaseMode reports whether the lease-reuse wiring is selected.
func (c credDispatchConfig) credDispatchLeaseMode() bool { return c.Mode == credDispatchModeLease }

// credDispatchCapabilityOnly reports whether the fail-closed Stage8 mode is on.
func (c credDispatchConfig) credDispatchCapabilityOnly() bool { return c.CapabilityOnly }

// parseCredDispatchConfig is pure so the default-off behavior is testable
// without touching the process environment.
func parseCredDispatchConfig(getenv func(string) string) (credDispatchConfig, error) {
	capabilityOnly, err := parseOnOffDefault(getenv(envCredCapabilityOnly))
	if err != nil {
		return credDispatchConfig{}, fmt.Errorf("%s: %w", envCredCapabilityOnly, err)
	}
	raw := strings.TrimSpace(getenv(envCredDispatch))
	if raw == "" {
		if capabilityOnly {
			return credDispatchConfig{}, fmt.Errorf("%s=on requires %s=on", envCredCapabilityOnly, envCredDispatch)
		}
		return credDispatchConfig{}, nil
	}
	on, err := parseOnOff(raw)
	if err != nil {
		return credDispatchConfig{}, fmt.Errorf("%s: %w", envCredDispatch, err)
	}
	if !on {
		if capabilityOnly {
			return credDispatchConfig{}, fmt.Errorf("%s=on requires %s=on", envCredCapabilityOnly, envCredDispatch)
		}
		return credDispatchConfig{}, nil
	}
	socket := strings.TrimSpace(getenv(envCredAdminSocket))
	if socket == "" {
		return credDispatchConfig{}, fmt.Errorf("%s=on but %s is empty", envCredDispatch, envCredAdminSocket)
	}
	brokerURL := strings.TrimSpace(getenv(envCredBrokerURL))
	if brokerURL == "" {
		return credDispatchConfig{}, fmt.Errorf("%s=on but %s is empty", envCredDispatch, envCredBrokerURL)
	}
	u, err := url.Parse(brokerURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return credDispatchConfig{}, fmt.Errorf("%s must be an http(s) URL", envCredBrokerURL)
	}

	var decl dispatchDeclaration
	if p := strings.TrimSpace(getenv(envCredDeclarationFile)); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return credDispatchConfig{}, fmt.Errorf("read %s: %w", envCredDeclarationFile, err)
		}
		if len(raw) > credDispatchMaxDeclBytes {
			return credDispatchConfig{}, fmt.Errorf("%s is larger than %d bytes", envCredDeclarationFile, credDispatchMaxDeclBytes)
		}
		if err := json.Unmarshal(raw, &decl); err != nil {
			return credDispatchConfig{}, fmt.Errorf("parse %s: %w", envCredDeclarationFile, err)
		}
	} else {
		raw := strings.TrimSpace(getenv(envCredDeclaration))
		if raw == "" {
			return credDispatchConfig{}, fmt.Errorf("%s=on but no declaration (%s or %s)", envCredDispatch, envCredDeclaration, envCredDeclarationFile)
		}
		if len(raw) > credDispatchMaxDeclBytes {
			return credDispatchConfig{}, fmt.Errorf("%s is larger than %d bytes", envCredDeclaration, credDispatchMaxDeclBytes)
		}
		if err := json.Unmarshal([]byte(raw), &decl); err != nil {
			return credDispatchConfig{}, fmt.Errorf("parse %s: %w", envCredDeclaration, err)
		}
	}

	ttl, err := envSeconds(getenv, envCredTTLSeconds, decl.TTLSeconds)
	if err != nil {
		return credDispatchConfig{}, err
	}
	maxTTL, err := envSeconds(getenv, envCredMaxTTLSeconds, decl.MaxTTL)
	if err != nil {
		return credDispatchConfig{}, err
	}
	repo := strings.TrimSpace(getenv(envCredRepo))
	repoPinned := repo != ""
	if repo == "" {
		repo = strings.TrimSpace(decl.Repo)
	}
	spec := credbroker.DispatchSpec{
		Repo: repo, Kind: strings.TrimSpace(decl.Kind),
		TTL: ttl, MaxTTL: maxTTL, Grants: decl.Grants,
	}

	mode := strings.ToLower(strings.TrimSpace(getenv(envCredDispatchMode)))
	switch mode {
	case "", credDispatchModeIssue:
		mode = credDispatchModeIssue
	case credDispatchModeLease:
	default:
		return credDispatchConfig{}, fmt.Errorf("%s must be %q or %q (got %q)",
			envCredDispatchMode, credDispatchModeIssue, credDispatchModeLease, mode)
	}
	leaseTokenFile := strings.TrimSpace(getenv(envCredLeaseTokenFile))
	leaseTokenMapPath := strings.TrimSpace(getenv(envCredLeaseTokenMap))
	var leaseTokenFiles map[string]string
	if mode == credDispatchModeLease {
		// Lease mode: grants are optional (empty inherits the lease's set).
		// Validate against lease derivation (not standalone issue): a
		// declaration may name allow_integration because the broker narrows it
		// against the parent lease and refuses anything the parent lacks.
		// The repo binding is still subject to the exact single-repo rule even
		// when grants are inherited.
		if strings.TrimSpace(spec.Repo) != "" {
			if err := credbroker.ValidateExactRepoBinding(spec.Repo); err != nil {
				return credDispatchConfig{}, fmt.Errorf("cred-dispatch: %w", err)
			}
		}
		if len(decl.Grants) > 0 {
			if err := spec.ValidateLeaseGrants(); err != nil {
				return credDispatchConfig{}, err
			}
		}
		if leaseTokenMapPath != "" {
			if !filepath.IsAbs(leaseTokenMapPath) {
				return credDispatchConfig{}, fmt.Errorf("%s must be an absolute path", envCredLeaseTokenMap)
			}
			var merr error
			leaseTokenFiles, merr = parseLeaseTokenMapFile(leaseTokenMapPath)
			if merr != nil {
				return credDispatchConfig{}, fmt.Errorf("%s: %w", envCredLeaseTokenMap, merr)
			}
		}
		// When the lease bootstrap declaration is available on this host, fail
		// local validation for ref_allow/ref_deny subsets and the shared exact
		// repo binding before any derive request is sent to the broker.
		if leaseSpecPath := strings.TrimSpace(getenv(credtools.EnvLeaseSpec)); leaseSpecPath != "" {
			leaseSpec, err := credtools.LoadLeaseSpecFile(leaseSpecPath)
			if err != nil {
				return credDispatchConfig{}, fmt.Errorf("%s: %w", credtools.EnvLeaseSpec, err)
			}
			if err := credbroker.ValidateLeaseDeclaration(leaseSpec, spec); err != nil {
				return credDispatchConfig{}, err
			}
		}
		if leaseTokenFile == "" && len(leaseTokenFiles) == 0 {
			return credDispatchConfig{}, fmt.Errorf("%s=%s but both %s and %s are empty",
				envCredDispatchMode, credDispatchModeLease, envCredLeaseTokenFile, envCredLeaseTokenMap)
		}
		if leaseTokenFile != "" {
			if !filepath.IsAbs(leaseTokenFile) {
				return credDispatchConfig{}, fmt.Errorf("%s must be an absolute path", envCredLeaseTokenFile)
			}
			// Validate the file now so a misconfigured runner fails before the
			// first dispatch; the token itself is re-read per dispatch. Mapped
			// token files are validated lazily for the selected repo.
			if _, err := readLeaseTokenFile(leaseTokenFile); err != nil {
				return credDispatchConfig{}, err
			}
		}
	} else if leaseTokenFile != "" || leaseTokenMapPath != "" {
		return credDispatchConfig{}, fmt.Errorf("%s and %s are only valid with %s=%s",
			envCredLeaseTokenFile, envCredLeaseTokenMap, envCredDispatchMode, credDispatchModeLease)
	} else if err := spec.Validate(); err != nil {
		return credDispatchConfig{}, err
	}
	// Folder->repo map: repo selection only, valid in both dispatch modes.
	// Parsed (and mode-checked) at startup so a broken map fails the runner
	// boot instead of the first colab/newapi dispatch.
	var folderRepos map[string]string
	if folderMapPath := strings.TrimSpace(getenv(envCredFolderRepoMap)); folderMapPath != "" {
		if !filepath.IsAbs(folderMapPath) {
			return credDispatchConfig{}, fmt.Errorf("%s must be an absolute path", envCredFolderRepoMap)
		}
		var ferr error
		folderRepos, ferr = parseFolderRepoMapFile(folderMapPath)
		if ferr != nil {
			return credDispatchConfig{}, fmt.Errorf("%s: %w", envCredFolderRepoMap, ferr)
		}
	}
	// Repo probe: explicit on/off wins; unset defaults to capability-only,
	// where a silently unusable capability is the failure mode being closed.
	repoProbe := capabilityOnly
	if rawProbe := strings.TrimSpace(getenv(envCredRepoProbe)); rawProbe != "" {
		on, perr := parseOnOff(rawProbe)
		if perr != nil {
			return credDispatchConfig{}, fmt.Errorf("%s: %w", envCredRepoProbe, perr)
		}
		repoProbe = on
	}
	laneVersion := strings.TrimSpace(getenv(envCredLaneVersion))
	if strings.ContainsAny(laneVersion, " \t\r\n") {
		return credDispatchConfig{}, fmt.Errorf("%s must be a single version token", envCredLaneVersion)
	}
	if capabilityOnly && laneVersion == "" {
		// Refusing to start without a pin would be too strict for a mixed
		// fleet; the dispatch gate below still refuses a pre-fix lane.
		laneVersion = ""
	}
	return credDispatchConfig{
		AdminSocket: socket, BrokerURL: brokerURL, Spec: spec,
		Mode: mode, LeaseTokenFile: leaseTokenFile, LeaseTokenFiles: leaseTokenFiles,
		RepoPinned: repoPinned, FolderRepos: folderRepos, RepoProbe: repoProbe,
		CapabilityOnly: capabilityOnly,
		LaneVersion:    laneVersion,
	}, nil
}

// readLeaseTokenFile reads the parent lease capability from a 0600 regular
// file. The token is never accepted from argv or from a world-readable file:
// it grants the whole lease's scope.
func readLeaseTokenFile(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("lease token file: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("lease token file must not be a symlink")
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("lease token file is not a regular file")
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("lease token file mode %04o is not 0600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("lease token file: %w", err)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", fmt.Errorf("lease token file is empty")
	}
	if strings.ContainsAny(tok, " \t\r\n") {
		return "", fmt.Errorf("lease token file must hold exactly one token")
	}
	return tok, nil
}

func parseOnOff(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("want on/off (got %q)", raw)
	}
}

// parseOnOffDefault treats an empty value as off (the switch is optional).
func parseOnOffDefault(raw string) (bool, error) {
	if strings.TrimSpace(raw) == "" {
		return false, nil
	}
	return parseOnOff(raw)
}

// staticCredentialEnvKey names the environment entries that can point git at a
// pre-staged static PAT (a credentials store path or git config that selects
// one). In capability-only mode they are dropped from the lane environment;
// the capability plus the broker URL are the only credential material.
func staticCredentialEnvKey(key string) bool {
	switch key {
	case "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_COUNT",
		"GIT_ASKPASS", "SSH_ASKPASS", "GIT_CREDENTIAL_HELPER", "GIT_CREDENTIALS":
		return true
	}
	return strings.HasPrefix(key, "GIT_CONFIG_KEY_") ||
		strings.HasPrefix(key, "GIT_CONFIG_VALUE_")
}

// stripStaticCredentialEnv removes static-PAT git pointers. It never inspects
// or logs values; only the key names matter.
func stripStaticCredentialEnv(baseEnv []string) ([]string, int) {
	if len(baseEnv) == 0 {
		return baseEnv, 0
	}
	out := make([]string, 0, len(baseEnv))
	removed := 0
	for _, kv := range baseEnv {
		key, _, ok := strings.Cut(kv, "=")
		if ok && staticCredentialEnvKey(key) {
			removed++
			continue
		}
		out = append(out, kv)
	}
	return out, removed
}

// checkLaneCredPlane is the dispatch-time lane-readiness gate. It answers one
// question: can this lease actually *use* a capability right now?
//
//	A pre-fix executor reports no bridge_version and no credential features,
//	which is exactly the "old lease silently kept the old binary" case: the
//	helper it needs does not exist on that host. Refusing the lane (rather
//	than issuing a token nobody can spend) turns a silent stale-credential
//	fallback into a visible CRED-DISPATCH-LANE-STALE line.
//
// requireVersion is the optional exact pin (BRIDGE_CRED_LANE_VERSION).
func checkLaneCredPlane(h client.Health, requireVersion string) error {
	ver := strings.TrimSpace(h.BridgeVersion)
	if ver == "" {
		return fmt.Errorf("lane binary reports no bridge_version (pre-fix executor: refresh it with the current bridge build)")
	}
	if req := strings.TrimSpace(requireVersion); req != "" && ver != req {
		return fmt.Errorf("lane bridge_version %q != required %q (refresh the executor binary)", ver, req)
	}
	if !credtools.HasFeature(h.CredPlane, credtools.FeatureDispatchEnv) {
		return fmt.Errorf("lane bridge_version %q does not report the %s feature (refresh the executor binary)",
			ver, credtools.FeatureDispatchEnv)
	}
	if !h.CredHelper {
		return fmt.Errorf("lane bridge_version %q has no %s on PATH (run `bridge cred install` on the lane)",
			ver, credtools.HelperName)
	}
	return nil
}

// validateCapabilityOnlyEnv is the startup gate for the Stage8 switch. When it
// is on, a misconfigured dispatch/lease path is fatal instead of the legacy
// warn-and-continue: the lane must not silently keep a static PAT. Off/absent
// is a no-op, so the Stage4-7 startup path is byte-identical.
func validateCapabilityOnlyEnv(getenv func(string) string) error {
	on, err := parseOnOffDefault(getenv(envCredCapabilityOnly))
	if err != nil {
		return fmt.Errorf("%s: %w", envCredCapabilityOnly, err)
	}
	if !on {
		return nil
	}
	cfg, err := parseCredDispatchConfig(getenv)
	if err != nil {
		return fmt.Errorf("capability-only: %w", err)
	}
	if !cfg.CapabilityOnly {
		return fmt.Errorf("capability-only: switch did not reach the dispatch config")
	}
	return nil
}

func envSeconds(getenv func(string) string, key string, fallback int) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		if fallback <= 0 {
			return 0, nil
		}
		return time.Duration(fallback) * time.Second, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", key)
	}
	return time.Duration(n) * time.Second, nil
}

// credDispatchIssuer owns the admin client and the currently active handle.
// One lane has at most one capability at a time; a migration reissues for the
// new lease and revokes the old one.
type credDispatchIssuer struct {
	cfg    credDispatchConfig
	client *credbroker.AdminClient
	logf   func(string, ...any)
	// repoProbe overrides the broker repo probe (tests); nil uses
	// httpRepoProbe.
	repoProbe repoProbeFunc

	mu     sync.Mutex
	active *credbroker.DispatchHandle
	err    error
	warn   sync.Once
}

func newCredDispatchIssuer(getenv func(string) string, envFile bool, logf func(string, ...any)) *credDispatchIssuer {
	cfg, err := parseCredDispatchConfig(getenv)
	if err != nil {
		return &credDispatchIssuer{err: err, logf: logf}
	}
	if cfg.AdminSocket == "" && cfg.BrokerURL == "" {
		return nil // default off
	}
	iss := &credDispatchIssuer{cfg: cfg, client: credbroker.NewAdminClient(cfg.AdminSocket), logf: logf}
	if !envFile {
		// The capability is a secret-shaped value. Without the env-file path
		// buildArgv would put it in argv, so refuse to inject rather than leak.
		iss.err = fmt.Errorf("dispatch credential needs -env-file so the token stays out of argv")
	}
	return iss
}

func (r *acpRunner) currentDispatchExternalID() string {
	r.dispatchMu.Lock()
	defer r.dispatchMu.Unlock()
	return strings.TrimSpace(r.dispatchExternalID)
}

// noteSessionCwd records the folder cwd carried by session/new (or
// session/load) params. Production codeg spawns acp-remote with a placeholder
// -cwd (/tmp); the real folder only ever arrives in these params, so the
// credential repo binding must read it from here, not from the process flag.
func (r *acpRunner) noteSessionCwd(cwd string) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return
	}
	r.dispatchMu.Lock()
	r.dispatchSessionCwd = cwd
	r.dispatchMu.Unlock()
}

func (r *acpRunner) currentSessionCwd() string {
	if r == nil {
		return ""
	}
	r.dispatchMu.Lock()
	defer r.dispatchMu.Unlock()
	return strings.TrimSpace(r.dispatchSessionCwd)
}

// issueDispatchCredential returns baseEnv with BRIDGE_CRED_* appended. A
// broker/declaration failure is logged and the session continues without a
// capability in the default mode, matching the design's "issuance failure
// never blocks a lane". In capability-only mode the same failure is returned
// as an error so the caller refuses the lane instead of falling back to a
// static PAT.
func (r *acpRunner) issueDispatchCredential(ctx context.Context, target preflight.Target, baseEnv []string) ([]string, error) {
	out, h, err := r.issueDispatchCredentialHandle(ctx, target, baseEnv)
	if err != nil {
		return nil, err
	}
	if h != nil {
		r.credDispatch.replace(h, r.credDispatch.logf, r.cfg.trace)
	}
	return out, nil
}

// issueDispatchCredentialHandle issues without replacing the active handle.
// Migration uses this so a failed env upload cannot revoke the capability of
// the lease that is still serving the session; it commits the new handle only
// after buildArgv has actually uploaded the new env file.
func (r *acpRunner) issueDispatchCredentialHandle(ctx context.Context, target preflight.Target, baseEnv []string) ([]string, *credbroker.DispatchHandle, error) {
	d := r.credDispatch
	if d == nil {
		return baseEnv, nil, nil
	}
	capabilityOnly := d.cfg.credDispatchCapabilityOnly()
	if capabilityOnly {
		var removed int
		baseEnv, removed = stripStaticCredentialEnv(baseEnv)
		if removed > 0 {
			d.logf("CRED-DISPATCH-CAPABILITY-ONLY trace=%s stripped_static_env=%d", r.cfg.trace, removed)
		}
		// Last-mile gate: a lease that is still running a pre-fix binary must
		// not receive a capability. It would have no helper to use it, so the
		// session would fall back to whatever stale git credential it has.
		if err := checkLaneCredPlane(target.Health, d.cfg.LaneVersion); err != nil {
			d.logf("CRED-DISPATCH-LANE-STALE trace=%s backend=%s lease=%q version=%q err=%v",
				r.cfg.trace, target.Backend.Name, target.Lease.ID, target.Health.BridgeVersion, err)
			return nil, nil, fmt.Errorf("capability-only: %w", err)
		}
	}
	if d.err != nil {
		d.warn.Do(func() { d.logf("CRED-DISPATCH-OFF trace=%s err=%v", r.cfg.trace, d.err) })
		if capabilityOnly {
			return nil, nil, fmt.Errorf("capability-only: dispatch credential unavailable: %w", d.err)
		}
		return baseEnv, nil, nil
	}
	spec := d.cfg.Spec
	spec.Trace = r.cfg.trace
	spec.Lane = strings.TrimSpace(r.cfg.lane)
	if spec.Lane == "" {
		spec.Lane = r.cfg.trace
	}
	spec.Backend = target.Backend.Name
	spec.Lease = strings.TrimSpace(target.Lease.ID)
	if spec.Lease == "" {
		spec.Lease = strings.TrimSpace(target.Lease.Backend)
	}
	spec.Session = r.currentDispatchExternalID()

	// Bind the capability to the repository of the folder being dispatched.
	// The session/new cwd is the real codeg folder; the process -cwd is only a
	// secondary candidate (production spawns pass "-cwd /tmp"). The declaration
	// is only a fallback for non-git folders; BRIDGE_CRED_REPO is an explicit
	// operator pin. A failed resolution is never papered over with the
	// declaration's token: that would turn a folder bug into an opaque broker
	// 403 inside the lane.
	sessionCwd := r.currentSessionCwd()
	multiRepo := len(d.cfg.LeaseTokenFiles) > 0 || len(d.cfg.FolderRepos) > 0
	selectedRepo, repoSource, rerr := selectDispatchRepoFromCandidates(ctx, sessionCwd, r.cfg.localCwd, spec.Repo, d.cfg.RepoPinned, d.cfg.FolderRepos, multiRepo)
	if rerr != nil {
		d.logf("CRED-DISPATCH-REPO-ERR trace=%s session_cwd=%s folder=%s declared=%s err=%v",
			r.cfg.trace, sessionCwd, r.cfg.localCwd, spec.Repo, rerr)
		if capabilityOnly {
			return nil, nil, fmt.Errorf("capability-only: repo binding failed: %w", rerr)
		}
		return baseEnv, nil, nil
	}
	if selectedRepo != "" {
		switch {
		case isFolderRepoSource(repoSource):
			d.logf("CRED-DISPATCH-REPO trace=%s session_cwd=%s folder=%s declared=%s selected=%s binding=%s",
				r.cfg.trace, sessionCwd, r.cfg.localCwd, spec.Repo, selectedRepo, repoSource)
		case repoSource == dispatchRepoSourceDeclaration && !d.cfg.RepoPinned && (sessionCwd != "" || r.cfg.localCwd != ""):
			// Legacy single-repo fallback, loud: a folder was dispatched but
			// yielded no repo of its own, so the declaration repo is used.
			d.logf("CRED-DISPATCH-REPO-FALLBACK trace=%s session_cwd=%s folder=%s selected=%s",
				r.cfg.trace, sessionCwd, r.cfg.localCwd, selectedRepo)
		}
		spec.Repo = selectedRepo
	}

	var (
		h   *credbroker.DispatchHandle
		err error
	)
	if d.cfg.credDispatchLeaseMode() {
		// Stage7: reuse the lease capability instead of minting a new one.
		// Same lane ⇒ the lease token itself; other lane ⇒ one-hop child.
		tokenPath, perr := d.cfg.leaseTokenFileForRepo(spec.Repo, repoSource)
		if perr == nil {
			parent, rerr := readLeaseTokenFile(tokenPath)
			if rerr != nil {
				perr = rerr
			} else {
				h, err = d.client.DeriveFromLease(ctx, parent, spec)
			}
		}
		if perr != nil {
			d.logf("CRED-DISPATCH-LEASE-ERR trace=%s backend=%s lease=%s repo=%s err=%v",
				r.cfg.trace, spec.Backend, spec.Lease, spec.Repo, perr)
			if capabilityOnly {
				return nil, nil, fmt.Errorf("capability-only: lease capability unavailable: %w", perr)
			}
			return baseEnv, nil, nil
		}
	} else {
		h, err = d.client.Issue(ctx, spec)
	}
	if err != nil {
		// Never log the declaration body: it may contain URLs, and the broker
		// is the only component allowed to see the entry configuration.
		d.logf("CRED-DISPATCH-ISSUE-ERR trace=%s backend=%s lease=%s err=%v",
			r.cfg.trace, spec.Backend, spec.Lease, err)
		if capabilityOnly {
			return nil, nil, fmt.Errorf("capability-only: capability issuance failed: %w", err)
		}
		return baseEnv, nil, nil
	}
	// Pre-dispatch repo probe: a minted capability that the broker git relay
	// rejects for the selected repo (HTTP != 200) must refuse the dispatch
	// here, naming the repo, instead of failing opaquely inside the lane.
	if d.cfg.RepoProbe && spec.Repo != "" {
		if perr := d.probeDispatchRepo(ctx, spec.Repo, h.Token); perr != nil {
			d.logf("CRED-DISPATCH-REPO-PROBE-ERR trace=%s repo=%s err=%v",
				r.cfg.trace, spec.Repo, perr)
			r.discardDispatchHandle(h, "repo-probe-failed")
			if capabilityOnly {
				return nil, nil, fmt.Errorf("capability-only: %w", perr)
			}
			return baseEnv, nil, nil
		}
		d.logf("CRED-DISPATCH-REPO-PROBE-OK trace=%s repo=%s",
			r.cfg.trace, spec.Repo)
	}
	out := append([]string(nil), baseEnv...)
	out = append(out, credbroker.DispatchEnv(h.Token, d.cfg.BrokerURL, h.Lane, h.ID,
		h.ExpiresAt, h.MaxExpiresAt, h.Lease)...)
	// Self-check the seven-key contract before the env leaves this process.
	// A short env is a bug here, not a lane problem, so it is always fatal
	// under capability-only (never silently start git without a credential).
	if missing := credtools.MissingCredKeys(out); len(missing) > 0 {
		d.logf("CRED-DISPATCH-ENV-SHORT trace=%s id=%s missing=%s",
			r.cfg.trace, h.ID, strings.Join(missing, ","))
		if capabilityOnly {
			r.discardDispatchHandle(h, "dispatch-env-short")
			return nil, nil, fmt.Errorf("capability-only: dispatched env missing %s", strings.Join(missing, ","))
		}
	}
	if d.cfg.credDispatchLeaseMode() {
		d.logf("CRED-DISPATCH-LEASE trace=%s id=%s shared=%t derived_from=%s lane=%s backend=%s lease=%s repo=%s binding=%s expires=%s max_expires=%s",
			r.cfg.trace, h.ID, h.Shared, h.DerivedFrom, h.Lane, h.Backend, h.Lease, h.Repo, repoSource,
			h.ExpiresAt.Format(time.RFC3339), h.MaxExpiresAt.Format(time.RFC3339))
		return out, h, nil
	}
	d.logf("CRED-DISPATCH-ISSUE trace=%s id=%s lane=%s backend=%s lease=%s repo=%s entries=%d expires=%s max_expires=%s",
		r.cfg.trace, h.ID, h.Lane, h.Backend, h.Lease, h.Repo, len(h.Grants),
		h.ExpiresAt.Format(time.RFC3339), h.MaxExpiresAt.Format(time.RFC3339))
	return out, h, nil
}

// discardDispatchHandle revokes a handle that was issued for an attempt that
// never became active (for example a failed env upload).
func (r *acpRunner) discardDispatchHandle(h *credbroker.DispatchHandle, reason string) {
	if h == nil {
		return
	}
	if err := h.Cancel(reason); err != nil {
		r.logf("CRED-DISPATCH-REVOKE-ERR trace=%s id=%s reason=%s err=%v", r.cfg.trace, h.ID, reason, err)
		return
	}
	r.logf("CRED-DISPATCH-REVOKE trace=%s id=%s reason=%s", r.cfg.trace, h.ID, reason)
}

func (d *credDispatchIssuer) replace(h *credbroker.DispatchHandle, logf func(string, ...any), trace string) {
	d.mu.Lock()
	old := d.active
	d.active = h
	d.mu.Unlock()
	if old != nil {
		if err := old.Cancel("superseded"); err != nil {
			logf("CRED-DISPATCH-REVOKE-ERR trace=%s id=%s reason=superseded err=%v", trace, old.ID, err)
		} else {
			logf("CRED-DISPATCH-REVOKE trace=%s id=%s reason=superseded", trace, old.ID)
		}
	}
}

// revokeDispatchCred revokes the active capability. Reasons are fixed strings
// chosen by acp-remote; they contain no token and no credential value.
func (r *acpRunner) revokeDispatchCred(reason string, cancelled bool) {
	d := r.credDispatch
	if d == nil {
		return
	}
	d.mu.Lock()
	h := d.active
	d.active = nil
	d.mu.Unlock()
	if h == nil {
		return
	}
	var err error
	if cancelled {
		err = h.Cancel(reason)
	} else {
		err = h.Settle(reason)
	}
	if err != nil {
		r.logf("CRED-DISPATCH-REVOKE-ERR trace=%s id=%s reason=%s err=%v", r.cfg.trace, h.ID, reason, err)
		return
	}
	r.logf("CRED-DISPATCH-REVOKE trace=%s id=%s reason=%s", r.cfg.trace, h.ID, reason)
}

// renewDispatchCred is the sliding-renewal hook for long sessions. It is not
// wired into a heartbeat yet; the handle API is exercised by tests and the
// store enforces the hard cap below 24h.
func (r *acpRunner) renewDispatchCred(ttl time.Duration) error {
	d := r.credDispatch
	if d == nil {
		return nil
	}
	d.mu.Lock()
	h := d.active
	d.mu.Unlock()
	if h == nil {
		return nil
	}
	_, err := h.Renew(ttl)
	if err != nil {
		if credbroker.IsRenewTooSoon(err) {
			// Transient 429 even after renewLease's bounded internal
			// backoff: the tick landed inside the broker's renew interval
			// (duplicated/restarted watcher, racing host renew, clock skew).
			// The lease is still valid — log the broker hint for the next
			// heartbeat tick and do NOT revoke. A future heartbeat must
			// retry after RenewTooSoonRetryAfter instead of settling.
			r.logf("CRED-DISPATCH-RENEW-TOO-SOON trace=%s id=%s retry_after=%s err=%v (lease kept, not revoked)", r.cfg.trace, h.ID, credbroker.RenewTooSoonRetryAfter(err), err)
			return err
		}
		r.logf("CRED-DISPATCH-RENEW-ERR trace=%s id=%s err=%v", r.cfg.trace, h.ID, err)
		return err
	}
	return nil
}
