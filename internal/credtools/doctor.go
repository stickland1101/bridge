// Lane credential-plane doctor: one command that answers "can this lane do
// capability-only git right now?" without ever touching a credential value.
//
// Why this exists: a leased lane (Colab/Kaggle) only ever receives the single
// `bridge` binary. Historically the credential plane was a separate
// `cred-git-helper` + `cred-lease` pair that lived in the docker lane image,
// so a leased lane that was not that image silently had no plane at all: no
// helper, no `BRIDGE_CRED_*`, and git still pointing at a staged PAT. Nothing
// failed loudly — dispatches just fell back to the stale credential.
//
// `bridge cred doctor` turns that silence into a check with an exit code, and
// `bridge cred install` makes the single binary sufficient (shims named like
// the old artifacts, so existing bootstrap code keeps working).
//
// The report contains key NAMES, paths and booleans only. Values are never
// read into the report, printed or returned.
package credtools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// Capability-plane feature names reported by health checks and the doctor.
const (
	FeatureDispatchEnv = "dispatch-env" // the seven BRIDGE_CRED_* keys
	FeatureGitHelper   = "git-helper"   // git credential helper protocol
	FeatureLease       = "lease"        // cred-lease bootstrap/watch/renew/end
)

// Doctor environment grading modes.
const (
	DoctorModeBootstrap = "bootstrap"
	DoctorModeFull      = "full"
)

// HelperName / LeaseName are the historical union paths of the credential
// plane. `bridge cred install` writes thin shims under exactly these names.
const (
	HelperName = "cred-git-helper"
	LeaseName  = "cred-lease"

	// DefaultInstallDir is where the shims go on a lane.
	DefaultInstallDir = "/usr/local/bin"
)

// Features lists the credential-plane features compiled into this binary.
// A lane binary older than the dispatch lane-env work reports nothing at all,
// which is what makes a stale lease detectable instead of silently reused.
func Features() []string {
	return []string{FeatureDispatchEnv, FeatureGitHelper, FeatureLease}
}

// HasFeature reports whether features contains name.
func HasFeature(features []string, name string) bool {
	for _, f := range features {
		if f == name {
			return true
		}
	}
	return false
}

// FindTool resolves a credential-plane tool: PATH first, then the default
// install dir (a lane's PATH does not always include /usr/local/bin).
func FindTool(name string) string {
	return FindToolWith(exec.LookPath, os.Stat, name)
}

// FindToolWith is FindTool with the host lookups injected, so the doctor's
// helper check is testable without touching the real machine.
func FindToolWith(lookPath func(string) (string, error), stat func(string) (os.FileInfo, error), name string) string {
	if lookPath != nil {
		if p, err := lookPath(name); err == nil && p != "" {
			return p
		}
	}
	p := filepath.Join(DefaultInstallDir, name)
	if stat != nil {
		if fi, err := stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// RedactKeyish removes anything token-shaped from a string that is about to be
// put in a report. git config values are operator-supplied, so a helper line
// could in principle carry a secret; the report must never echo it.
func RedactKeyish(s string) string {
	out := redactPrefix(s, "cbt_")
	for _, p := range []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"} {
		out = redactPrefix(out, p)
	}
	return out
}

// redactPrefix replaces "<prefix><token chars>" with "<prefix><redacted>".
func redactPrefix(s, prefix string) string {
	for {
		i := strings.Index(s, prefix)
		if i < 0 {
			return s
		}
		j := i + len(prefix)
		for j < len(s) && isTokenChar(s[j]) {
			j++
		}
		if j == i+len(prefix) {
			// Prefix with no token body; leave it alone but stop looping.
			return s
		}
		s = s[:i+len(prefix)] + "<redacted>" + s[j:]
	}
}

func isTokenChar(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-'
}

// DoctorOptions are the settings for a lane self-check. Every ambient
// dependency is injectable so the checks are testable without a real lane.
type DoctorOptions struct {
	// Version is this binary's build version (cmd/bridge main.Version).
	Version string
	// RequireVersion, when set, makes a different observed version fatal. This
	// is how "the lease silently kept the old binary" becomes a hard failure.
	RequireVersion string
	// CapabilityOnly makes env/helper/gitconfig/lease failures fatal, matching
	// BRIDGE_CRED_CAPABILITY_ONLY=on (no static-PAT fallback allowed).
	// It does NOT disable bootstrap grading: bootstrap itself runs with this
	// switch on before any capability exists.
	CapabilityOnly bool
	// RequireCapability disables bootstrap grading and requires the seven-key
	// capability contract. Fail-closed callers (dispatch/proof self-checks)
	// must use this so a URL-only/bootstrap environment cannot satisfy them.
	RequireCapability bool
	// Strict makes every check fatal and implies RequireCapability.
	Strict bool
	// SkipBroker disables the broker /healthz probe (the only network call).
	SkipBroker bool
	// BrokerTimeout bounds the healthz probe.
	BrokerTimeout time.Duration

	Getenv   func(string) string
	LookPath func(string) (string, error)
	ReadFile func(string) ([]byte, error)
	Stat     func(string) (os.FileInfo, error)
	// GitConfig reads git's effective global config for a key. nil uses
	// `git config --global --get-all <key>`.
	GitConfig func(key string) ([]string, error)
	// HTTPGet does the broker probe. nil uses a short-timeout client.
	HTTPGet func(string) (*http.Response, error)
	// HTTPGetAuth does the authenticated capability-scope probe. nil uses a
	// short-timeout client that sends Authorization: Bearer <BRIDGE_CRED_TOKEN>.
	HTTPGetAuth func(url, token string) (*http.Response, error)
	// CheckoutDir is the working tree whose .git/HEAD content is verified.
	// Empty means the current directory; a non-git cwd is skipped unless the
	// dir was set explicitly.
	CheckoutDir string
	// CheckoutProbe inspects dir for a real checkout and returns ok plus a
	// one-line evidence detail. nil uses the git probe.
	CheckoutProbe func(dir string) (bool, string)
}

func (o DoctorOptions) getenv(k string) string {
	if o.Getenv != nil {
		return o.Getenv(k)
	}
	return os.Getenv(k)
}

func (o DoctorOptions) lookPath(name string) (string, error) {
	if o.LookPath != nil {
		return o.LookPath(name)
	}
	return exec.LookPath(name)
}

func (o DoctorOptions) stat(path string) (os.FileInfo, error) {
	if o.Stat != nil {
		return o.Stat(path)
	}
	return os.Stat(path)
}

// DoctorCheck is one line of the report. Detail never contains a value.
type DoctorCheck struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Fatal   bool   `json:"fatal"`
	Skipped bool   `json:"skipped,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// DoctorReport is the machine-readable lane self-check.
type DoctorReport struct {
	// OK is the exit-code contract: only required checks (fatal) count.
	OK bool `json:"ok"`
	// Ready is "every check passed", including the warnings. A capability-only
	// lane must be Ready; a lane that is merely reporting can be OK without it.
	Ready bool `json:"ready"`
	// Mode is "bootstrap" (all six capability values absent; URL may be set)
	// or "full" (at least one capability value present, or RequireCapability).
	Mode          string        `json:"mode"`
	Version       string        `json:"version"`
	Features      []string      `json:"features"`
	Checks        []DoctorCheck `json:"checks"`
	MissingKeys   []string      `json:"missing_keys,omitempty"`
	HelperPath    string        `json:"helper_path,omitempty"`
	LeasePath     string        `json:"lease_path,omitempty"`
	GitHelpers    []string      `json:"git_helpers,omitempty"`
	StagedStore   string        `json:"staged_store,omitempty"`
	BrokerURLHost string        `json:"broker_url_host,omitempty"`
	// Provenance: a report must say when and how it was produced so a stale
	// or cached OK cannot be mistaken for a live observation.
	DataSource  string `json:"data_source"`
	CheckedAt   int64  `json:"checked_at"`
	CheckedAtMS int64  `json:"checked_at_ms"`
	FreshForS   int    `json:"fresh_for_s"`
}

// CredKeys is the seven-key contract a dispatched lane must carry.
func CredKeys() []string {
	return []string{
		credbroker.EnvCredURL, credbroker.EnvCredToken, credbroker.EnvCredExpires,
		credbroker.EnvCredMaxExpires, credbroker.EnvCredID, credbroker.EnvCredLane,
		credbroker.EnvCredLease,
	}
}

// envMap turns env pairs into a lookup, keeping only key names we ask about.
func envMap(pairs []string) map[string]string {
	out := make(map[string]string, len(pairs))
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

// MissingCredKeys returns the names (never values) of the seven contract keys
// that are absent or empty in pairs.
func MissingCredKeys(pairs []string) []string {
	m := envMap(pairs)
	var missing []string
	for _, k := range CredKeys() {
		if strings.TrimSpace(m[k]) == "" {
			missing = append(missing, k)
		}
	}
	return missing
}

// stagedStorePaths are the legacy static-PAT locations the lane must not rely
// on in capability-only mode. Only existence is checked; never contents.
func stagedStorePaths(getenv func(string) string) []string {
	paths := []string{"/work/gitcred-stage/.git-credentials"}
	if p := strings.TrimSpace(getenv("BRIDGE_GITCRED_STAGE_FILE")); p != "" {
		paths = append(paths, p)
	}
	for _, h := range []string{"/root/.config/git/credentials", "/home/bridge/.config/git/credentials"} {
		paths = append(paths, h)
	}
	return paths
}

// Doctor runs the lane self-check and returns the report. It never reads a
// credential value and never writes anything.
func Doctor(opts DoctorOptions) DoctorReport {
	// Grading rule (single source of truth):
	//   - all six capability values (everything except BRIDGE_CRED_URL) absent,
	//     and RequireCapability not set => bootstrap mode, env check skipped;
	//   - any capability value present (or RequireCapability/Strict) => full
	//     mode, all seven keys required. Partial capability is an injection
	//     failure and is always fatal, never downgraded to bootstrap.
	capKeys := []string{
		credbroker.EnvCredToken, credbroker.EnvCredExpires,
		credbroker.EnvCredMaxExpires, credbroker.EnvCredID,
		credbroker.EnvCredLane, credbroker.EnvCredLease,
	}
	capPresent := 0
	for _, k := range capKeys {
		if strings.TrimSpace(opts.getenv(k)) != "" {
			capPresent++
		}
	}
	mode := DoctorModeFull
	if capPresent == 0 && !opts.RequireCapability && !opts.Strict {
		mode = DoctorModeBootstrap
	}
	checkedAt := time.Now()
	rep := DoctorReport{
		Version: opts.Version, Mode: mode, Features: Features(), OK: true,
		DataSource: "live_probe", CheckedAt: checkedAt.Unix(),
		CheckedAtMS: checkedAt.UnixMilli(), FreshForS: 30,
	}
	fatalIf := func(cond bool) bool { return cond || opts.Strict }

	// 1. The seven-key contract, graded by mode.
	pairs := make([]string, 0, 8)
	for _, k := range CredKeys() {
		if v := opts.getenv(k); strings.TrimSpace(v) != "" {
			pairs = append(pairs, k+"="+v)
		}
	}
	missing := MissingCredKeys(pairs)
	rep.MissingKeys = missing
	if mode == DoctorModeBootstrap {
		presentTotal := len(CredKeys()) - len(missing)
		detail := "skipped: bootstrap: no capability yet"
		if presentTotal > 0 {
			detail += fmt.Sprintf(" (%d/%d keys present, capability values absent)", presentTotal, len(CredKeys()))
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "env", OK: true, Fatal: false, Skipped: true, Detail: detail,
		})
	} else {
		envOK := len(missing) == 0
		envDetail := fmt.Sprintf("%d/%d keys", len(CredKeys())-len(missing), len(CredKeys()))
		if !envOK {
			envDetail += " missing=" + strings.Join(missing, ",")
		}
		if envOK {
			if bad := tokenShapeProblem(opts.getenv(credbroker.EnvCredToken)); bad != "" {
				envOK = false
				envDetail += " token=" + bad
			}
			if bad := expiryProblem(opts.getenv(credbroker.EnvCredExpires), opts.getenv(credbroker.EnvCredMaxExpires)); bad != "" {
				envOK = false
				envDetail += " expiry=" + bad
			}
			if u := strings.TrimSpace(opts.getenv(credbroker.EnvCredURL)); u != "" {
				if h := urlHost(u); h != "" {
					rep.BrokerURLHost = h
				} else {
					envOK = false
					envDetail += " url=not-http(s)"
				}
			}
		}
		// A full-mode lane with missing keys is partial/broken injection:
		// always fatal. With all seven present, legacy fatal semantics apply.
		envFatal := fatalIf(opts.CapabilityOnly) || len(missing) > 0
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "env", OK: envOK, Fatal: envFatal, Detail: envDetail,
		})
	}

	// Bootstrap with an active URL (or -capability-only) is a real preflight:
	// helper/gitconfig/rewrite failures must fail the command. A completely
	// unconfigured legacy lane (no URL, no credential plane) stays report-only
	// unless capability-only/strict was requested.
	bootstrapActive := mode == DoctorModeBootstrap &&
		(opts.CapabilityOnly || opts.Strict || strings.TrimSpace(opts.getenv(credbroker.EnvCredURL)) != "")
	coreFatal := fatalIf(opts.CapabilityOnly || opts.RequireCapability || bootstrapActive)

	// 2. Helper + lease availability. A shim, the standalone binary or
	// `bridge cred ...` all count: what matters is that git and the bootstrap
	// can find the plane.
	helper := FindToolWith(opts.lookPath, opts.stat, HelperName)
	lease := FindToolWith(opts.lookPath, opts.stat, LeaseName)
	rep.HelperPath, rep.LeasePath = helper, lease
	toolOK := helper != "" && lease != ""
	toolDetail := "helper+lease present"
	if !toolOK {
		var b []string
		if helper == "" {
			b = append(b, HelperName+" missing")
		}
		if lease == "" {
			b = append(b, LeaseName+" missing")
		}
		toolDetail = strings.Join(b, ", ") + " (run: bridge cred install)"
	}
	// Existence on PATH is not enough: a stale generated shim pointing at an
	// old/missing bridge, an unreadable file, or a foreign shell script must
	// not be audited as a ready credential plane. ReadFile is injected in unit
	// tests; RunDoctor wires os.ReadFile so the CLI always reads target state.
	if toolOK && opts.ReadFile != nil {
		// Injected Stat fakes in unit tests may not know the real target file;
		// fall back to the host stat on error so a readable valid shim whose
		// bridge target exists is still accepted, while a missing target fails.
		statFn := opts.stat
		if opts.Stat != nil {
			statFn = func(p string) (os.FileInfo, error) {
				if fi, err := opts.Stat(p); err == nil {
					return fi, nil
				}
				return os.Stat(p)
			}
		}
		for _, pair := range []struct{ name, path string }{{HelperName, helper}, {LeaseName, lease}} {
			if err := ReadAndVerifyCredentialTool(pair.name, pair.path, "", opts.ReadFile, statFn); err != nil {
				toolOK = false
				toolDetail = err.Error() + " (run: bridge cred install)"
				break
			}
		}
	}
	rep.Checks = append(rep.Checks, DoctorCheck{
		Name: "helpers", OK: toolOK, Fatal: coreFatal, Detail: toolDetail,
	})

	// 3. git's global credential helper must be the capability helper, not a
	// store pointing at a staged PAT.
	helpers, gerr := gitConfigValue(opts, "credential.helper")
	if gerr != nil {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "gitconfig", OK: false, Fatal: coreFatal,
			Detail: "git config unreadable: " + RedactKeyish(gerr.Error()),
		})
	} else {
		safe := make([]string, 0, len(helpers))
		for _, h := range helpers {
			safe = append(safe, RedactKeyish(h))
		}
		rep.GitHelpers = safe
		ok, detail := gitHelperOK(helpers)
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "gitconfig", OK: ok, Fatal: coreFatal, Detail: detail,
		})
	}

	// 3b. Broker git remote rewrite: helper alone is not enough. Without the
	// url.<broker>/v1/git/git/github/.insteadOf rewrite a github.com clone
	// talks straight to GitHub and the host-gated helper rightly refuses the
	// cbt_ — every clone fails while env/helpers/healthz look ready. This
	// check makes that visible instead of a false ready (2248).
	{
		ok, detail := brokerRemoteRewriteOK(opts)
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "broker-remote", OK: ok, Fatal: coreFatal, Detail: detail,
		})
	}

	// 3c. The checkout itself: existence of a directory is not enough; .git/HEAD
	// must be readable and resolve to a commit. An empty repo or an unreadable
	// .git/HEAD previously looked fine while every dispatch failed.
	{
		chk := checkCheckout(opts)
		rep.Checks = append(rep.Checks, chk)
	}

	// 4. No static PAT may be relied on. Existence only.
	var staged []string
	for _, p := range stagedStorePaths(opts.getenv) {
		if fi, err := opts.stat(p); err == nil && fi.Mode().IsRegular() {
			staged = append(staged, p)
		}
	}
	if len(staged) > 0 {
		rep.StagedStore = strings.Join(staged, ",")
	}
	rep.Checks = append(rep.Checks, DoctorCheck{
		Name: "staged-pat", OK: len(staged) == 0, Fatal: false,
		Detail: stagedDetail(staged),
	})

	// 4b. Static token variables in the environment are the other way a lane
	// keeps the pre-capability model alive. Reported by NAME only, never
	// fatal: git itself does not read them, so this is a warning, not a
	// blocker (and other tooling on the lane may legitimately use them).
	var staticVars []string
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GITHUB_PAT", "GIT_TOKEN"} {
		if strings.TrimSpace(opts.getenv(k)) != "" {
			staticVars = append(staticVars, k)
		}
	}
	rep.Checks = append(rep.Checks, DoctorCheck{
		Name: "static-token-env", OK: len(staticVars) == 0, Fatal: false,
		Detail: staticVarDetail(staticVars),
	})

	// 5. Version contract. An empty observed version is an old binary.
	verOK := true
	verDetail := opts.Version
	if strings.TrimSpace(opts.Version) == "" || opts.Version == "dev" {
		if opts.RequireVersion != "" {
			verOK = false
			verDetail = "unversioned binary (want " + opts.RequireVersion + ")"
		} else {
			verDetail = "unversioned (dev) build"
		}
	}
	if opts.RequireVersion != "" && opts.Version != opts.RequireVersion {
		verOK = false
		verDetail = fmt.Sprintf("version %q != required %q", opts.Version, opts.RequireVersion)
	}
	rep.Checks = append(rep.Checks, DoctorCheck{
		Name: "version", OK: verOK, Fatal: opts.RequireVersion != "", Detail: verDetail,
	})

	// 6. Broker reachability (optional, the only network call).
	brokerURL := strings.TrimSpace(opts.getenv(credbroker.EnvCredURL))
	if opts.SkipBroker {
		rep.Checks = append(rep.Checks, DoctorCheck{Name: "broker", OK: true, Detail: "skipped"})
	} else if brokerURL != "" {
		chk := probeBroker(opts, brokerURL)
		chk.Fatal = opts.CapabilityOnly || opts.RequireCapability || opts.Strict
		rep.Checks = append(rep.Checks, chk)
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{Name: "broker", OK: false, Detail: "no BRIDGE_CRED_URL"})
	}

	// 6b. Capability scope: a 200 from /healthz only proves the process answers.
	// The grant scope itself comes from /v1/capability/self with the lane token.
	// Full-mode only; skipped under -no-broker.
	scopeFatal := opts.CapabilityOnly || opts.RequireCapability
	switch {
	case opts.SkipBroker:
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "capability-scope", OK: true, Skipped: true, Detail: "skipped: -no-broker",
		})
	case mode != DoctorModeFull:
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "capability-scope", OK: true, Skipped: true,
			Detail: "skipped: bootstrap: no capability yet",
		})
	case brokerURL == "":
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name: "capability-scope", OK: false, Fatal: scopeFatal,
			Detail: "no BRIDGE_CRED_URL; cannot verify capability scope",
		})
	default:
		chk := probeCapabilityScope(opts, brokerURL)
		chk.Fatal = scopeFatal
		rep.Checks = append(rep.Checks, chk)
	}

	rep.Ready = true
	for _, c := range rep.Checks {
		if !c.OK {
			rep.Ready = false
		}
		if c.Fatal && !c.OK {
			rep.OK = false
		}
	}
	return rep
}

// brokerRemoteRewriteOK reports whether effective global gitconfig rewrites
// https://github.com/ to the broker git relay for BRIDGE_CRED_URL.
func brokerRemoteRewriteOK(opts DoctorOptions) (bool, string) {
	brokerURL := strings.TrimSpace(opts.getenv(EnvCredURL))
	if brokerURL == "" {
		if opts.RequireCapability || opts.Strict {
			return false, "no BRIDGE_CRED_URL; cannot verify capability scope"
		}
		return false, "no BRIDGE_CRED_URL; broker git remote form unknown"
	}
	prefix, ok := BrokerRemotePrefix(brokerURL)
	if !ok {
		return false, "BRIDGE_CRED_URL invalid for broker git remote"
	}
	vals, err := gitConfigValue(opts, "url."+prefix+".insteadOf")
	if err != nil {
		return false, "git config unreadable: " + RedactKeyish(err.Error())
	}
	sawTarget := false
	for _, v := range vals {
		switch strings.TrimSpace(v) {
		case gitHubURLPrefix:
			sawTarget = true
		case gitHubSSHPrefix:
		default:
			return false, "broker git remote rewrite wrong target (want url.<broker>" + BrokerGitEntryPath + "insteadOf=https://github.com/; run: bridge cred refresh-lane)"
		}
	}
	if sawTarget {
		return true, "url.<broker>" + BrokerGitEntryPath + "insteadOf -> https://github.com/ present"
	}
	if len(vals) > 0 {
		return false, "broker git remote rewrite wrong target (want url.<broker>" + BrokerGitEntryPath + "insteadOf=https://github.com/; run: bridge cred refresh-lane)"
	}
	return false, "broker git remote rewrite missing (want url.<broker>" + BrokerGitEntryPath + "insteadOf=https://github.com/; run: bridge cred refresh-lane)"
}

func staticVarDetail(vars []string) string {
	if len(vars) == 0 {
		return "no static token variables"
	}
	return "static token variables set: " + strings.Join(vars, ",")
}

func stagedDetail(staged []string) string {
	if len(staged) == 0 {
		return "no staged PAT on disk"
	}
	return "static PAT still staged: " + strings.Join(staged, ",")
}

// tokenShapeProblem reports a shape problem with the capability token without
// ever including the token: only a fixed label is returned.
func tokenShapeProblem(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	if !strings.HasPrefix(tok, "cbt_") {
		return "not-a-capability"
	}
	if len(tok) < 16 {
		return "too-short"
	}
	return ""
}

// expiryProblem validates the two timestamp keys without echoing them.
func expiryProblem(expires, maxExpires string) string {
	exp := strings.TrimSpace(expires)
	if exp == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, exp)
	if err != nil {
		return "unparseable"
	}
	if !t.After(time.Now().Add(-time.Minute)) {
		return "expired"
	}
	if me := strings.TrimSpace(maxExpires); me != "" {
		m, err := time.Parse(time.RFC3339, me)
		if err != nil {
			return "max-unparseable"
		}
		if m.Before(t) {
			return "max-before-expires"
		}
	}
	return ""
}

func urlHost(raw string) string {
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return ""
	}
	rest := raw[strings.Index(raw, "//")+2:]
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func gitConfigValue(opts DoctorOptions, key string) ([]string, error) {
	if opts.GitConfig != nil {
		return opts.GitConfig(key)
	}
	cmd := exec.Command("git", "config", "--global", "--get-all", key)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	warn := strings.TrimSpace(stderr.String())
	if err != nil {
		// Exit code 1 from `git config --get-all` means "not set" ONLY when
		// stderr is empty. An unreadable config file (directory, permissions,
		// broken symlink) also exits 1 with stderr warnings; treating that as
		// "unset" hides the real fault and is exactly the fake-OK shape this
		// audit forbids.
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 && warn == "" {
			return nil, nil
		}
		if msg := flattenToolError(warn); msg != "" {
			return nil, fmt.Errorf("%s", msg)
		}
		return nil, err
	}
	if warn != "" {
		return nil, fmt.Errorf("%s", flattenToolError(warn))
	}
	var vals []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			vals = append(vals, s)
		}
	}
	return vals, nil
}

// flattenToolError folds an external tool's multi-line stderr into one bounded
// line so a doctor detail stays one line and can never leak a credential value.
func flattenToolError(raw string) string {
	var parts []string
	for _, line := range strings.Split(raw, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			parts = append(parts, s)
		}
	}
	out := RedactKeyish(strings.Join(parts, "; "))
	if len(out) > 240 {
		out = out[:240] + "..."
	}
	return out
}

// defaultCheckoutProbe verifies real checkout content: .git/HEAD must be
// readable and resolve to a commit. Directory existence alone is not enough.
func defaultCheckoutProbe(dir string) (bool, string) {
	dotGit := filepath.Join(dir, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil {
		if os.IsNotExist(err) {
			return false, "checkout .git missing in " + dir
		}
		return false, "checkout .git unreadable: " + toolErrText(err)
	}
	gitDir := dotGit
	if !fi.IsDir() {
		raw, err := os.ReadFile(dotGit)
		if err != nil {
			return false, "checkout .git unreadable: " + toolErrText(err)
		}
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "gitdir:") {
			return false, "checkout .git file has no gitdir pointer"
		}
		gitDir = strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(dir, gitDir)
		}
	}
	head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return false, "checkout .git/HEAD unreadable: " + toolErrText(err)
	}
	if strings.TrimSpace(string(head)) == "" {
		return false, "checkout .git/HEAD is empty"
	}
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--verify", "HEAD^{commit}")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := flattenToolError(stderr.String())
		if msg == "" {
			msg = toolErrText(err)
		}
		return false, "checkout HEAD has no commit (empty repo or invalid ref): " + msg
	}
	return true, "checkout HEAD resolves to a commit"
}

func toolErrText(err error) string {
	if os.IsPermission(err) {
		return "permission denied"
	}
	return flattenToolError(err.Error())
}

func checkCheckout(opts DoctorOptions) DoctorCheck {
	dir := strings.TrimSpace(opts.CheckoutDir)
	explicit := dir != ""
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return DoctorCheck{Name: "checkout", OK: false, Fatal: true,
				Detail: "checkout cwd unreadable: " + toolErrText(err)}
		}
		dir = wd
	}
	probe := opts.CheckoutProbe
	if probe == nil {
		probe = defaultCheckoutProbe
	}
	ok, detail := probe(dir)
	if !explicit && !ok && strings.Contains(detail, ".git missing") {
		return DoctorCheck{Name: "checkout", OK: true, Skipped: true,
			Detail: "skipped: not inside a git checkout"}
	}
	return DoctorCheck{Name: "checkout", OK: ok, Fatal: true, Detail: detail}
}

// gitHelperOK accepts the capability helper in either spelling (standalone
// binary or the single bridge binary), and rejects a plain credential store.
func gitHelperOK(helpers []string) (bool, string) {
	if len(helpers) == 0 {
		return false, "credential.helper unset (want !" + HelperName + ")"
	}
	var sawCapability, sawStore bool
	for _, h := range helpers {
		l := strings.ToLower(h)
		if strings.Contains(l, HelperName) || strings.Contains(l, "cred git-helper") {
			sawCapability = true
		}
		if strings.HasPrefix(strings.TrimSpace(h), "store") || strings.Contains(l, "git-credentials") {
			sawStore = true
		}
	}
	switch {
	case sawStore:
		return false, "credential.helper still points at a credential store"
	case !sawCapability:
		return false, "credential.helper does not name " + HelperName
	}
	return true, "credential.helper = capability helper"
}

// brokerHealthURLs are the two spellings the broker accepts: the bare data
// plane root, and the public prefix the tunnel/ingress uses
// (credbroker.DataPathPrefix). The lane env may carry either.
func brokerHealthURLs(brokerURL string) []string {
	base := strings.TrimRight(strings.TrimSpace(brokerURL), "/")
	if base == "" {
		return nil
	}
	out := []string{base + "/healthz"}
	prefix := credbroker.DataPathPrefix
	if !strings.HasSuffix(base, prefix) {
		out = append(out, base+prefix+"/healthz")
	}
	return out
}

func probeBroker(opts DoctorOptions, brokerURL string) DoctorCheck {
	targets := brokerHealthURLs(brokerURL)
	if len(targets) == 0 {
		return DoctorCheck{Name: "broker", OK: false, Detail: "empty BRIDGE_CRED_URL"}
	}
	to := opts.BrokerTimeout
	if to <= 0 {
		to = 5 * time.Second
	}
	get := opts.HTTPGet
	if get == nil {
		cl := &http.Client{Timeout: to}
		get = cl.Get
	}
	var last string
	for _, target := range targets {
		resp, err := get(target)
		if err != nil {
			last = "unreachable: " + RedactKeyish(err.Error())
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			last = fmt.Sprintf("healthz HTTP %d", resp.StatusCode)
			continue
		}
		// 2xx alone is not liveness: a proxy/landing page or a broker that
		// reports ok:false must not be audited as OK. Demand explicit JSON ok.
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			last = fmt.Sprintf("healthz HTTP %d body unreadable JSON", resp.StatusCode)
			continue
		}
		okv, hasOK := payload["ok"]
		if !hasOK {
			last = fmt.Sprintf("healthz HTTP %d body missing ok", resp.StatusCode)
			continue
		}
		if b, _ := okv.(bool); !b {
			last = fmt.Sprintf("healthz HTTP %d body ok=false", resp.StatusCode)
			continue
		}
		ds, _ := payload["data_source"].(string)
		if ds == "" {
			ds = "healthz-body"
		}
		return DoctorCheck{Name: "broker", OK: true,
			Detail: fmt.Sprintf("healthz HTTP %d ok=true data_source=%s", resp.StatusCode, RedactKeyish(ds))}
	}
	if last == "" {
		last = "healthz unreachable"
	}
	return DoctorCheck{Name: "broker", OK: false, Detail: last}
}

// capabilitySelfURLs mirrors brokerHealthURLs for /v1/capability/self.
func capabilitySelfURLs(brokerURL string) []string {
	base := strings.TrimRight(strings.TrimSpace(brokerURL), "/")
	if base == "" {
		return nil
	}
	suffix := "/v1/capability/self"
	out := []string{base + suffix}
	prefix := credbroker.DataPathPrefix
	if !strings.HasSuffix(base, prefix) {
		out = append(out, base+prefix+suffix)
	}
	return out
}

// probeCapabilityScope verifies the capability's real scope from
// /v1/capability/self: active status, a repo, at least one grant, and an id
// matching BRIDGE_CRED_ID. The token is sent only as a Bearer header and the
// detail reports id/repo/grant count through RedactKeyish, never the token.
func probeCapabilityScope(opts DoctorOptions, brokerURL string) DoctorCheck {
	targets := capabilitySelfURLs(brokerURL)
	token := strings.TrimSpace(opts.getenv(credbroker.EnvCredToken))
	if token == "" {
		return DoctorCheck{Name: "capability-scope", OK: false,
			Detail: "no BRIDGE_CRED_TOKEN; cannot verify capability scope"}
	}
	to := opts.BrokerTimeout
	if to <= 0 {
		to = 5 * time.Second
	}
	getAuth := opts.HTTPGetAuth
	if getAuth == nil {
		cl := &http.Client{Timeout: to}
		getAuth = func(u, tok string) (*http.Response, error) {
			req, err := http.NewRequest(http.MethodGet, u, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			return cl.Do(req)
		}
	}
	var last string
	for _, target := range targets {
		resp, err := getAuth(target, token)
		if err != nil {
			last = "capability-self unreachable: " + RedactKeyish(err.Error())
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			last = fmt.Sprintf("capability-self HTTP %d", resp.StatusCode)
			continue
		}
		var scope struct {
			ID     string            `json:"id"`
			Status string            `json:"status"`
			Repo   string            `json:"repo"`
			Grants []json.RawMessage `json:"grants"`
		}
		if err := json.Unmarshal(body, &scope); err != nil {
			last = "capability-self body unreadable JSON"
			continue
		}
		if strings.TrimSpace(scope.ID) == "" || strings.TrimSpace(scope.Repo) == "" {
			last = "capability-self scope incomplete (missing id or repo)"
			continue
		}
		if scope.Status != "active" {
			last = fmt.Sprintf("capability-self status %q != active", RedactKeyish(scope.Status))
			continue
		}
		if len(scope.Grants) == 0 {
			last = "capability-self scope missing grants"
			continue
		}
		if wantID := strings.TrimSpace(opts.getenv(credbroker.EnvCredID)); wantID != "" && scope.ID != wantID {
			last = fmt.Sprintf("capability-self id %q != BRIDGE_CRED_ID %q", RedactKeyish(scope.ID), RedactKeyish(wantID))
			continue
		}
		return DoctorCheck{Name: "capability-scope", OK: true,
			Detail: fmt.Sprintf("capability-self id=%s repo=%s grants=%d",
				RedactKeyish(scope.ID), RedactKeyish(scope.Repo), len(scope.Grants))}
	}
	if last == "" {
		last = "capability-self unreachable"
	}
	return DoctorCheck{Name: "capability-scope", OK: false, Detail: last}
}

// RunDoctor is the CLI entry point for `bridge cred doctor`.
func RunDoctor(args []string, version string, getenv func(string) string, stdout, stderr io.Writer) int {
	var (
		asJSON     bool
		strict     bool
		requireCap bool
		capOnly    bool
		skipBroke  bool
		reqVer     string
		checkout   string
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-json", "--json":
			asJSON = true
		case "-strict", "--strict":
			strict = true
		case "-require-capability", "--require-capability":
			requireCap = true
		case "-capability-only", "--capability-only":
			capOnly = true
		case "-no-broker", "--no-broker":
			skipBroke = true
		case "-checkout", "--checkout":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "cred doctor: -checkout needs a value")
				return 2
			}
			i++
			checkout = args[i]
		case "-require-version", "--require-version":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "cred doctor: -require-version needs a value")
				return 2
			}
			i++
			reqVer = args[i]
		case "-h", "--help":
			fmt.Fprint(stdout, doctorUsage)
			return 0
		default:
			fmt.Fprintf(stderr, "cred doctor: unknown flag %q\n", a)
			return 2
		}
	}
	// capability-only defaults to the env switch so a lane needs no flags.
	if !capOnly {
		if on, _ := parseCapabilityOnly(getenv(EnvCapabilityOnly)); on {
			capOnly = true
		}
	}
	rep := Doctor(DoctorOptions{
		Version: version, RequireVersion: reqVer,
		CapabilityOnly: capOnly, Strict: strict,
		RequireCapability: requireCap || strict,
		SkipBroker:        skipBroke, Getenv: getenv,
		CheckoutDir: checkout,
		ReadFile:    os.ReadFile, Stat: os.Stat,
	})
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(stderr, "cred doctor: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(stdout, "bridge %s credential plane mode=%s (ready=%t)\n", orDash(rep.Version), rep.Mode, rep.Ready)
		fmt.Fprintf(stdout, "  features: %s\n", strings.Join(rep.Features, ","))
		for _, c := range rep.Checks {
			mark := "ok  "
			if c.Skipped {
				mark = "skip"
			} else if !c.OK {
				mark = "FAIL"
			}
			fatal := ""
			if c.Fatal {
				fatal = " (required)"
			}
			fmt.Fprintf(stdout, "  [%s] %-10s %s%s\n", mark, c.Name, c.Detail, fatal)
		}
	}
	if !rep.OK {
		return 1
	}
	return 0
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

const doctorUsage = `usage: bridge cred doctor [-json] [-strict] [-require-capability] [-capability-only] [-no-broker] [-require-version V] [-checkout DIR]

  Reports whether this lane can do capability-only git right now:
  the seven BRIDGE_CRED_* keys, the credential helper + lease tools,
  git's global credential.helper, broker insteadOf rewrite, any leftover
  staged PAT, the checkout HEAD, the build version and (optionally) the
  broker health endpoint and capability scope.

  Modes: bootstrap (all six capability values absent, URL optional) checks
  helper/gitconfig/broker-remote and marks env skipped; full (any capability
  value present) requires all seven keys. Partial capability always fails.
  -require-capability (implied by -strict) disables bootstrap grading and
  requires the full seven-key contract.

  Exit 0 = ready, 1 = a required check failed, 2 = usage error.
  It never prints a credential value, only key names and paths.
`
