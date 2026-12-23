package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/preflight"
)

const (
	envCredRefresh         = "BRIDGE_CRED_REFRESH"
	envCredRefreshDisabled = credgate.EnvRefreshDisabled
	envCredStagedDir       = "BRIDGE_CRED_STAGED_DIR"
	// Not a credential key: forced spawn gating still requires real lease credentials.
	envRefreshBrokerHint = "BRIDGE_CRED_REFRESH_BROKER_URL"
)

// credRefreshConfig controls dispatch-time lease refresh. Default: enabled
// automatically when credential dispatch or capability-only mode is on; off
// for the legacy path so nothing changes when the credential plane is unused.
type credRefreshConfig struct {
	Enabled         bool
	BridgePath      string
	InstallDir      string
	BridgeURL       string
	BridgeSHA256    string
	RequiredVersion string
	StagedDir       string
	BrokerURL       string
	GitEnv          map[string]string // selectors that the session wrapper will export
}

func parseCredRefreshConfig(getenv func(string) string) credRefreshConfig {
	cfg := credRefreshConfig{
		BridgePath:      firstNonEmpty(getenv(credgate.EnvBridgePath), "/usr/local/bin/bridge"),
		InstallDir:      strings.TrimSpace(getenv(credgate.EnvInstallDir)),
		BridgeURL:       strings.TrimSpace(getenv(credgate.EnvBridgeURL)),
		BridgeSHA256:    strings.TrimSpace(getenv(credgate.EnvBridgeSHA256)),
		RequiredVersion: strings.TrimSpace(getenv(credgate.EnvRequiredVersion)),
		StagedDir:       firstNonEmpty(getenv(envCredStagedDir), "/work/gitcred-stage"),
		BrokerURL:       strings.TrimSpace(getenv(envCredBrokerURL)),
	}
	if cfg.InstallDir == "" {
		cfg.InstallDir = filepath.Dir(cfg.BridgePath)
	}
	if cfg.RequiredVersion == "" {
		cfg.RequiredVersion = strings.TrimSpace(getenv(envCredLaneVersion))
	}
	if cfg.BridgeURL != "" {
		u, err := url.Parse(cfg.BridgeURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			cfg.BridgeURL = ""
		}
	}
	if envOnValue(getenv(envCredRefreshDisabled)) {
		return cfg
	}
	switch strings.ToLower(strings.TrimSpace(getenv(envCredRefresh))) {
	case "off", "0", "false", "no":
		return cfg
	case "on", "1", "true", "yes":
		cfg.Enabled = true
		return cfg
	}
	cfg.Enabled = envOnValue(getenv(envCredDispatch)) || envOnValue(getenv(envCredCapabilityOnly))
	return cfg
}

func envOnValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// credRefreshReport is the secret-free JSON contract printed by the remote
// `bridge cred refresh-lane -json` command (or the shell fail-closed path).
type credRefreshReport struct {
	OK                 *bool  `json:"ok"`
	Result             string `json:"result"`
	ErrorClass         string `json:"error_class"`
	OldRunning         string `json:"old_running_version"`
	DiskVersion        string `json:"disk_version"`
	RequiredVersion    string `json:"required_version"`
	RefreshAction      string `json:"refresh_action"`
	ShimsInstalled     int    `json:"shims_installed"`
	ShimsOK            bool   `json:"shims_ok"`
	StagedScrubbed     int    `json:"staged_scrubbed"`
	StagedClean        bool   `json:"staged_clean"`
	GitConfigOK        bool   `json:"gitconfig_ok"`
	GitRemoteRewrite   int    `json:"git_remote_rewrite"`
	GitRemoteRewriteOK bool   `json:"git_remote_rewrite_ok"`
	GitRewriteProof    string `json:"git_rewrite_proof"`
	UpdateMode         string `json:"update_mode"`
	ServeRestart       string `json:"serve_restart"`
	InFlight           bool   `json:"in_flight_preserved"`
	RC                 int    `json:"rc"`
}

func (r credRefreshReport) ok() bool {
	if r.OK != nil {
		if !*r.OK {
			return false
		}
	}
	return r.Result == "ok"
}

// refreshScript is static; every dynamic value arrives through the child
// environment, never through shell interpolation. It contains no credential
// values and never prints one.
const refreshScript = `set -u
bp="${BRIDGE_CRED_BRIDGE_PATH:-/usr/local/bin/bridge}"
dir="${BRIDGE_CRED_INSTALL_DIR:-/usr/local/bin}"
url="${BRIDGE_CRED_BRIDGE_URL:-}"
sha="${BRIDGE_CRED_BRIDGE_SHA256:-}"
req="${BRIDGE_CRED_REQUIRED_VERSION:-}"
staged="${BRIDGE_CRED_STAGED_DIR:-/work/gitcred-stage}"
fail() { printf '{"ok":false,"error_class":"%s"}\n' "$1"; exit 20; }
ver() { "$bp" --version 2>/dev/null | awk '{print $NF}'; }
cur="$(ver)"
need_update=0
if [ -n "$req" ] && [ "$cur" != "$req" ]; then need_update=1; fi
if ! "$bp" cred refresh-lane -h >/dev/null 2>&1; then
  if [ -n "$url" ]; then need_update=1; else fail bridge_subcommand_missing; fi
fi
if [ "$need_update" = 1 ]; then
  [ -n "$url" ] || fail version_stale_no_updater
  tmp="${bp}.credgate.$$"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --max-time 120 "$url" -o "$tmp" || { rm -f "$tmp"; fail bridge_update_download_failed; }
  else
    wget -q -T 120 -O "$tmp" "$url" || { rm -f "$tmp"; fail bridge_update_download_failed; }
  fi
  chmod 755 "$tmp" || { rm -f "$tmp"; fail bridge_update_chmod_failed; }
  if [ -n "$sha" ]; then
    got="$(sha256sum "$tmp" 2>/dev/null | awk '{print $1}')"
    if [ "$got" != "$sha" ]; then rm -f "$tmp"; fail bridge_update_sha_mismatch; fi
  fi
  mv -f "$tmp" "$bp" || { rm -f "$tmp"; fail bridge_update_rename_failed; }
  cur="$(ver)"
  if [ -n "$req" ] && [ "$cur" != "$req" ]; then fail version_mismatch_after_update; fi
fi
broker="${BRIDGE_CRED_REFRESH_BROKER_URL:-}"
unset BRIDGE_CRED_REFRESH_BROKER_URL
if [ -n "$broker" ]; then export BRIDGE_CRED_URL="$broker"; fi
exec "$bp" cred refresh-lane -json -bridge-path "$bp" -install-dir "$dir" -staged-dir "$staged" -required-version "$req" 2>/dev/null`

type credExecFunc func(ctx context.Context, c *client.Client, req client.ExecReq, onEvent func(client.Event)) (int, error)

func defaultCredExec(ctx context.Context, c *client.Client, req client.ExecReq, onEvent func(client.Event)) (int, error) {
	return c.Exec(ctx, req, onEvent)
}

// refreshLaneForDispatch runs the lease-side refresh on the actual dispatch
// path before the session env file is built and uploaded. The refresh never
// kills/restarts a serving bridge and never touches an in-flight pi: it
// updates the binary atomically and installs shims; the running process
// finishes naturally while new spawns/helpers use the replaced binary.
func (r *acpRunner) refreshLaneForDispatch(ctx context.Context, c *client.Client) (credRefreshReport, error) {
	cfg := r.credRefresh
	if r.credDispatch != nil {
		if r.credDispatch.err != nil {
			return credRefreshReport{ErrorClass: "cred_dispatch_config_error"}, fmt.Errorf("credential dispatch unavailable: %w", r.credDispatch.err)
		}
		if !cfg.Enabled {
			return credRefreshReport{ErrorClass: "cred_refresh_disabled"}, fmt.Errorf("credential dispatch requires lane refresh")
		}
		cfg.BrokerURL = r.credDispatch.cfg.BrokerURL
		if cfg.BrokerURL == "" {
			return credRefreshReport{ErrorClass: "cred_url_missing"}, fmt.Errorf("credential dispatch requires a broker URL for lane refresh")
		}
	}
	cfg.GitEnv = refreshGitEnv(r.envPairs, r.credDispatch != nil)
	return runLaneRefresh(ctx, c, cfg, defaultCredExec)
}

// Match the session wrapper, including set-empty selectors. A configured
// issuer strips GIT_CONFIG_GLOBAL from dispatch env along with static PAT
// pointers, so it must not steer the pre-mint refresh either.
func refreshGitEnv(pairs []string, issuing bool) map[string]string {
	env := make(map[string]string)
	for _, pair := range pairs {
		k, v, ok := strings.Cut(pair, "=")
		if ok && (k == "HOME" || k == "USERPROFILE" || k == credtools.EnvDirectFetch || (k == "GIT_CONFIG_GLOBAL" && !issuing)) {
			env[k] = v
		}
	}
	return env
}

func runLaneRefresh(ctx context.Context, c *client.Client, cfg credRefreshConfig, execFn credExecFunc) (credRefreshReport, error) {
	if !cfg.Enabled {
		return credRefreshReport{}, nil
	}
	proof := credgate.BrokerRewriteProof(cfg.BrokerURL)
	if cfg.BrokerURL != "" && proof == "" {
		return credRefreshReport{ErrorClass: "cred_url_invalid"}, fmt.Errorf("lane refresh failed: cred_url_invalid")
	}
	env := map[string]string{
		credgate.EnvBridgePath:      cfg.BridgePath,
		credgate.EnvInstallDir:      cfg.InstallDir,
		credgate.EnvRequiredVersion: cfg.RequiredVersion,
		envCredStagedDir:            cfg.StagedDir,
		"BRIDGE_CRED_BRIDGE_URL":    cfg.BridgeURL,
		"BRIDGE_CRED_BRIDGE_SHA256": cfg.BridgeSHA256,
		envRefreshBrokerHint:        cfg.BrokerURL,
	}
	for k, v := range cfg.GitEnv {
		env[k] = v
	}
	req := client.ExecReq{
		Argv:           []string{"/bin/sh", "-c", refreshScript},
		Cwd:            "/tmp",
		Env:            env,
		TimeoutS:       30,
		Trace:          "cred-refresh",
		SkipBackendEnv: true,
	}
	var out []byte
	code, err := execFn(ctx, c, req, func(ev client.Event) {
		if ev.T == "out" {
			out = append(out, ev.Bytes()...)
		}
	})
	if err != nil {
		return credRefreshReport{}, fmt.Errorf("lane refresh exec: %w", err)
	}
	rep, perr := parseRefreshReport(out)
	if perr != nil {
		return credRefreshReport{OK: boolPtr(false), ErrorClass: "refresh_report_unparseable", RC: code}, fmt.Errorf("lane refresh report unparseable (rc=%d)", code)
	}
	rep.RC = code
	if code != 0 || !rep.ok() {
		reason := rep.ErrorClass
		if reason == "" {
			reason = "refresh_failed"
		}
		return rep, fmt.Errorf("lane refresh failed: %s", reason)
	}
	if proof != "" && (!rep.GitConfigOK || !rep.GitRemoteRewriteOK || rep.GitRemoteRewrite <= 0 || rep.GitRewriteProof != proof) {
		rep.OK = boolPtr(false)
		rep.ErrorClass = "gitremote_rewrite_unverified"
		return rep, fmt.Errorf("lane refresh failed: %s", rep.ErrorClass)
	}
	return rep, nil
}

// refreshBeforeDispatch is shared by initial/deferred dispatch and migration.
// Neither may contact the issuer unless this attempt verified readiness.
func (r *acpRunner) refreshBeforeDispatch(ctx context.Context, c *client.Client, target *preflight.Target) (string, error) {
	if !r.credRefresh.Enabled && r.credDispatch == nil {
		return "", nil
	}
	running := target.Health.BridgeVersion
	rep, err := r.refreshLaneForDispatch(ctx, c)
	if err != nil {
		r.logCredRefresh(*target, rep, running, err)
		return "cred_refresh_failed", err
	}
	if !applyRefreshedLaneHealth(target, rep, r.credRefresh.RequiredVersion) {
		rep.ErrorClass = "lane_readiness_unverified"
		err = fmt.Errorf("credential refresh did not verify lane readiness (disk_version=%q required=%q shims_ok=%t staged_clean=%t)",
			rep.DiskVersion, r.credRefresh.RequiredVersion, rep.ShimsOK, rep.StagedClean)
		r.logCredRefresh(*target, rep, running, err)
		return "cred_refresh_unverified", err
	}
	r.logCredRefresh(*target, rep, running, nil)
	return "", nil
}

func boolPtr(b bool) *bool { return &b }

func parseRefreshReport(out []byte) (credRefreshReport, error) {
	var last credRefreshReport
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
			continue
		}
		var rep credRefreshReport
		if err := json.Unmarshal([]byte(line), &rep); err == nil {
			last = rep
			found = true
		}
	}
	if !found {
		return credRefreshReport{}, fmt.Errorf("no json report")
	}
	return last, nil
}

// applyRefreshedLaneHealth updates the per-dispatch target copy with the
// effective, post-refresh credential-plane state. It does not claim the
// running serve process restarted; it records that the on-disk binary and
// shims are verified and the seven-key env file will reach the lane.
func applyRefreshedLaneHealth(target *preflight.Target, rep credRefreshReport, required string) bool {
	if !rep.ok() {
		return false
	}
	if !rep.ShimsOK || !rep.StagedClean {
		return false
	}
	if required != "" && rep.DiskVersion != required {
		return false
	}
	if rep.DiskVersion == "" {
		return false
	}
	target.Health.BridgeVersion = rep.DiskVersion
	target.Health.CredPlane = credtools.Features()
	target.Health.CredHelper = true
	target.Health.CredLease = true
	return true
}

func (r *acpRunner) logCredRefresh(target preflight.Target, rep credRefreshReport, runningVersion string, err error) {
	if err != nil {
		r.logf("CRED-DISPATCH-REFRESH-FAIL trace=%s backend=%s lease=%s running_lane_version=%q required=%q error_class=%s err=%v",
			r.cfg.trace, target.Backend.Name, target.Lease.ID, runningVersion, rep.RequiredVersion, rep.ErrorClass, err)
		return
	}
	r.logf("CRED-DISPATCH-REFRESH trace=%s backend=%s lease=%s running_lane_version=%q disk_version=%q required=%q action=%s shims_ok=%t staged_clean=%t gitconfig_ok=%t git_remote_rewrite_ok=%t git_remote_rewrite=%d update_mode=%s serve_restart=%s in_flight_preserved=%t",
		r.cfg.trace, target.Backend.Name, target.Lease.ID, runningVersion, rep.DiskVersion,
		rep.RequiredVersion, rep.RefreshAction, rep.ShimsOK, rep.StagedClean, rep.GitConfigOK,
		rep.GitRemoteRewriteOK, rep.GitRemoteRewrite, rep.UpdateMode, rep.ServeRestart, rep.InFlight)
}
