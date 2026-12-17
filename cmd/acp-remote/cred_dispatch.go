package main

import (
	"context"
	"encoding/json"
	"errors"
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
	// envCredFolderRepoMap maps non-git workspaces to an exact repository so a
	// task folder without a git origin (newapi on the control plane) still
	// mints its own repo-bound capability instead of falling back to bridge.
	// Inline JSON: {"version":1,"folders":{"/abs/folder":"owner/repo.git"}}.
	envCredFolderRepoMap = "BRIDGE_CRED_FOLDER_REPO_MAP"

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
	// FolderRepos maps an absolute non-git workspace folder to its exact
	// repository. It is parsed from BRIDGE_CRED_FOLDER_REPO_MAP at startup.
	FolderRepos map[string]string
	// RepoPinned is true when BRIDGE_CRED_REPO explicitly names the repository.
	// An explicit pin wins over the folder's origin; otherwise the declaration
	// is only the fallback for non-git folders.
	RepoPinned bool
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
	folderRepos, err := parseFolderRepoMap(getenv(envCredFolderRepoMap))
	if err != nil {
		return credDispatchConfig{}, fmt.Errorf("%s: %w", envCredFolderRepoMap, err)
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
		FolderRepos: folderRepos,
		RepoPinned:  repoPinned, CapabilityOnly: capabilityOnly,
		LaneVersion: laneVersion,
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

// dispatchCredentialSpec resolves the expected binding without looking at any
// token or taking an identity from /healthz. In lease mode the parent lease
// capability is the binding; preflight.Target.Lease is the scheduler's
// colab-lab lease (id + executor name) and belongs to a different namespace,
// so it must never be copied into DeriveSpec. In issue mode the target is the
// only admission coordinate available and keeps its legacy behaviour.
func (r *acpRunner) dispatchCredentialSpec(ctx context.Context, target preflight.Target) (credbroker.DispatchSpec, string, error) {
	d := r.credDispatch
	spec := d.cfg.Spec
	spec.Trace = r.cfg.trace
	spec.Lane = strings.TrimSpace(r.cfg.lane)
	if spec.Lane == "" {
		spec.Lane = r.cfg.trace
	}
	if !d.cfg.credDispatchLeaseMode() {
		spec.Lease = strings.TrimSpace(target.Lease.ID)
		spec.Backend = strings.TrimSpace(target.Lease.Backend)
		if spec.Lease == "" || spec.Backend == "" {
			if spec.Lease == "" && spec.Backend == "" && !d.cfg.credDispatchCapabilityOnly() {
				// The legacy per-dispatch issue path also serves non-lease backends.
				spec.Backend = target.Backend.Name
			} else {
				return spec, "", &credbroker.Denial{Code: credbroker.CodeLeaseMismatch, Hint: "admitted lease and backend are required"}
			}
		}
	}
	spec.Session = r.currentDispatchExternalID()

	// A per-repo lease map or folder map makes the declaration an unsafe
	// fallback: an unresolved workspace must not silently mint bridge.
	sessionCwd := r.currentSessionCwd()
	multiRepo := len(d.cfg.LeaseTokenFiles) > 0 || len(d.cfg.FolderRepos) > 0
	repo, source, err := selectDispatchRepo(ctx, sessionCwd, r.cfg.localCwd, spec.Repo, d.cfg.RepoPinned, d.cfg.FolderRepos, multiRepo)
	if err != nil {
		return spec, source, fmt.Errorf("repo binding failed: %w", err)
	}
	if repo != "" {
		spec.Repo = repo
	}
	return spec, source, nil
}

// withoutDispatchEnv strips only the managed keys, including a preexisting
// capability that otherwise could leak through a best-effort failure.
func withoutDispatchEnv(base []string) []string {
	out := make([]string, 0, len(base))
	for _, pair := range base {
		key, _, _ := strings.Cut(pair, "=")
		switch key {
		case credbroker.EnvCredURL, credbroker.EnvCredToken, credbroker.EnvCredExpires, credbroker.EnvCredMaxExpires,
			credbroker.EnvCredID, credbroker.EnvCredLane, credbroker.EnvCredLease:
		default:
			out = append(out, pair)
		}
	}
	return out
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
	baseEnv = withoutDispatchEnv(baseEnv)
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
	spec, repoSource, bindingErr := r.dispatchCredentialSpec(ctx, target)
	if bindingErr != nil {
		d.logf("CRED-DISPATCH-BINDING-ERR trace=%s backend=%s lease=%s err=%v",
			r.cfg.trace, spec.Backend, spec.Lease, bindingErr)
		if capabilityOnly {
			return nil, nil, fmt.Errorf("capability-only: %w", bindingErr)
		}
		return baseEnv, nil, nil
	}
	if spec.Repo != "" && repoSource != dispatchRepoSourceDeclaration {
		d.logf("CRED-DISPATCH-REPO trace=%s session=%s folder=%s declared=%s selected=%s binding=%s",
			r.cfg.trace, r.currentSessionCwd(), r.cfg.localCwd, d.cfg.Spec.Repo, spec.Repo, repoSource)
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

// migrationCredentialDegradeReason recognizes failures where the parent
// lease binding cannot supply complete admitted lease/backend/lane
// coordinates (for example a session resumed against a broker that added
// lease-bound dispatch). Migration treats these as an explicit credential
// degradation instead of burning its lease budget and killing the session.
func migrationCredentialDegradeReason(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	var denial *credbroker.Denial
	if errors.As(err, &denial) && denial.Code == credbroker.CodeLeaseMismatch {
		reason := strings.TrimSpace(denial.Hint)
		if reason == "" {
			reason = "capability lease binding mismatch"
		}
		return reason, true
	}
	msg := err.Error()
	for _, needle := range []string{
		"resolve parent lease binding",
		"parent capability is not bound to a lease",
		"admitted lease and backend are required",
		"admitted lease, backend and lane are required",
		"capability is not bound to the admitted lease and backend",
		"lease capability unavailable",
		"lease token file",
	} {
		if strings.Contains(msg, needle) {
			return needle, true
		}
	}
	return "", false
}

// degradedMigrationCredentialEnv is the explicit no-capability environment for
// a migration whose lease coordinates could not be completed. It keeps the
// managed dispatch keys and static credential pointers out of the lane so the
// session survives without silently falling back to a stale upstream token.
func degradedMigrationCredentialEnv(baseEnv []string) []string {
	out := withoutDispatchEnv(baseEnv)
	out, _ = stripStaticCredentialEnv(out)
	if out == nil {
		return []string{}
	}
	return out
}

// issueMigrationCredentialHandle is the migration-specific wrapper around
// issueDispatchCredentialHandle. Missing/incomplete lease coordinates become
// an explicit degradation (base env with managed keys stripped, no handle)
// rather than an error that would make the migration loop consume its lease
// budget and report budget_exhausted.
func (r *acpRunner) issueMigrationCredentialHandle(ctx context.Context, target preflight.Target, baseEnv []string) ([]string, *credbroker.DispatchHandle, bool, string, error) {
	envPairs, h, err := r.issueDispatchCredentialHandle(ctx, target, baseEnv)
	if err != nil {
		if reason, ok := migrationCredentialDegradeReason(err); ok {
			r.discardDispatchHandle(h, "migration-capability-degraded")
			return degradedMigrationCredentialEnv(baseEnv), nil, true, reason, nil
		}
		return nil, nil, false, "", err
	}
	if r.credDispatch != nil && h == nil {
		return envPairs, nil, true, "dispatch credential unavailable", nil
	}
	return envPairs, h, false, "", nil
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

// renewDispatchCred is the sliding-renewal hook for long sessions. The
// heartbeat (credHeartbeat) calls it on its own cadence; the handle API is
// also exercised by tests and the store enforces the hard cap below 24h.
func (r *acpRunner) renewDispatchCred(ttl time.Duration) error {
	_, err := r.renewDispatchCredHandle(ttl)
	return err
}

// renewDispatchCredHandle renews the active capability and returns its new
// expiry. A renew-too-soon refusal is transient: the lease is still valid, so
// the handle is kept (never revoked) and the error keeps the broker hint for
// the heartbeat to schedule the next attempt.
func (r *acpRunner) renewDispatchCredHandle(ttl time.Duration) (time.Time, error) {
	d := r.credDispatch
	if d == nil {
		return time.Time{}, nil
	}
	d.mu.Lock()
	h := d.active
	d.mu.Unlock()
	if h == nil {
		return time.Time{}, nil
	}
	res, err := h.Renew(ttl)
	if err != nil {
		if credbroker.IsRenewTooSoon(err) {
			// Transient 429 even after renewLease's bounded internal
			// backoff: the tick landed inside the broker's renew interval
			// (duplicated/restarted watcher, racing host renew, clock skew).
			// The lease is still valid — hand the broker hint to the
			// heartbeat and do NOT revoke.
			r.logf("CRED-DISPATCH-RENEW-TOO-SOON trace=%s id=%s retry_after=%s err=%v (lease kept, not revoked)", r.cfg.trace, h.ID, credbroker.RenewTooSoonRetryAfter(err), err)
			return time.Time{}, err
		}
		r.logf("CRED-DISPATCH-RENEW-ERR trace=%s id=%s err=%v", r.cfg.trace, h.ID, err)
		return time.Time{}, err
	}
	return res.ExpiresAt, nil
}

// activeDispatchCred snapshots the active handle for the heartbeat. Only the
// id and expiry are returned so the heartbeat never holds the issuer lock
// across a broker call and a migration can swap the handle underneath it.
func (r *acpRunner) activeDispatchCred() (string, time.Time) {
	d := r.credDispatch
	if d == nil {
		return "", time.Time{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active == nil {
		return "", time.Time{}
	}
	return d.active.ID, d.active.ExpiresAt
}

// onCredHeartbeat is the session heartbeat hook. It only schedules work:
// credHeartbeat runs the broker call in a single-flight goroutine so a slow
// renewal can never delay the ping/heartbeat frame that detected the tick.
func (r *acpRunner) onCredHeartbeat() {
	if r == nil {
		return
	}
	r.credRenew.tick()
}

// credHeartbeat schedules the sliding renewal of the active dispatch
// capability on the session heartbeat tick. It is deliberately conservative:
//
//   - it renews only when the capability is within half its TTL of expiry, so
//     a 25s heartbeat does not become a renew attempt every tick (the broker's
//     renew interval would answer 429 and the lease's MaxRenews budget would
//     be spent for nothing);
//   - at most one renewal is in flight: a tick that lands while the broker
//     call is still running is dropped, never a second watcher goroutine;
//   - a renew-too-soon refusal sets the next attempt to the broker-advertised
//     retry_after instead of retrying on the next tick;
//   - any other refusal backs off by the lease renew interval (the capability
//     may be dead; the revoke path owns that decision, the heartbeat must not
//     spin).
//
// A new handle id (first issue or a migration reissue) resets the schedule so
// the expiry and renew window of the old capability never gate the new one.
type credHeartbeat struct {
	// current returns the active handle id and expiry; empty id = none.
	current func() (string, time.Time)
	// renew performs one broker renewal and returns the new expiry.
	renew func(ttl time.Duration) (time.Time, error)
	ttl   time.Duration
	lead  time.Duration // how long before expiry a renewal is due
	logf  func(string, ...any)
	now   func() time.Time

	mu       sync.Mutex
	inFlight bool
	handleID string
	expires  time.Time
	next     time.Time
}

func newCredHeartbeat(current func() (string, time.Time), renew func(time.Duration) (time.Time, error), ttl time.Duration, logf func(string, ...any)) *credHeartbeat {
	if ttl <= 0 {
		ttl = credbroker.DefaultTTL
	}
	lead := ttl / 2
	if lead < credbroker.MinLeaseRenewInterval {
		lead = credbroker.MinLeaseRenewInterval
	}
	return &credHeartbeat{current: current, renew: renew, ttl: ttl, lead: lead, logf: logf, now: time.Now}
}

// tick observes the active handle and, when a renewal is due, starts exactly
// one. It is cheap and never blocks on the broker.
func (h *credHeartbeat) tick() {
	if h == nil || h.current == nil || h.renew == nil {
		return
	}
	now := h.now()
	id, expires := h.current()
	h.mu.Lock()
	if id != h.handleID {
		h.handleID, h.expires, h.next = id, expires, time.Time{}
	}
	due := h.handleID != "" && !h.expires.IsZero() && !now.Before(h.expires.Add(-h.lead))
	if h.inFlight || !due || now.Before(h.next) {
		h.mu.Unlock()
		return
	}
	h.inFlight = true
	renewID := h.handleID
	h.mu.Unlock()

	go func() {
		exp, err := h.renew(h.ttl)
		done := h.now()
		h.mu.Lock()
		h.inFlight = false
		if h.handleID == renewID { // still the handle this renewal was for
			switch {
			case err == nil:
				if !exp.IsZero() {
					h.expires = exp
				}
				h.next = time.Time{}
				if h.logf != nil {
					h.logf("CRED-RENEW-HEARTBEAT id=%s expires=%s", renewID, h.expires.UTC().Format(time.RFC3339))
				}
			case credbroker.IsRenewTooSoon(err):
				retry := credbroker.RenewTooSoonRetryAfter(err)
				if retry <= 0 {
					retry = credbroker.DefaultLeaseRenewInterval
				}
				h.next = done.Add(retry)
				if h.logf != nil {
					h.logf("CRED-RENEW-HEARTBEAT-BACKOFF id=%s retry_after=%s err=%v (lease kept, not revoked)", renewID, retry, err)
				}
			default:
				h.next = done.Add(credbroker.DefaultLeaseRenewInterval)
				if h.logf != nil {
					h.logf("CRED-RENEW-HEARTBEAT-ERR id=%s retry_in=%s err=%v", renewID, credbroker.DefaultLeaseRenewInterval, err)
				}
			}
		}
		h.mu.Unlock()
	}()
}
