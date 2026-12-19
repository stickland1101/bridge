package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathmap"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/remotepath"
)

// targetPathSpec describes the executor shape for path adaptation. The
// control plane is Linux; a resident Windows executor needs every path that
// crosses the wire in Windows spelling.
func targetPathSpec(h client.Health, rules map[string]string, trace string) pathmap.Target {
	return pathmap.Target{
		Windows: pathmap.IsWindows(h.OS),
		Root:    pathmap.WindowsRoot(h.ChildHome, rules),
		Session: envFileTrace(trace),
	}
}

func targetIsWindows(h client.Health) bool { return pathmap.IsWindows(h.OS) }

// mapRemotePath maps a control-plane path for an executor. On Windows the
// result is always absolute Windows for absolute input, even when the
// operator path_map only mentions Linux paths.
func mapRemotePath(h client.Health, rules map[string]string, trace, p string) string {
	if p == "" {
		return p
	}
	return pathmap.MapTarget(p, rules, targetPathSpec(h, rules, trace))
}

// effectivePathMap returns the path map actually used for a target. It is fed
// to both pathrewrite directions so ACP JSON path fields agree with Exec cwd.
func effectivePathMap(h client.Health, rules map[string]string, trace string) map[string]string {
	return pathmap.EffectiveRules(rules, targetPathSpec(h, rules, trace))
}

// remoteCwdForTarget maps acp-remote's local -cwd to the executor. A Linux
// /tmp must never reach a Windows serve: it is not under an allowed root and
// is not an absolute Windows path, so resolvePath returns 403.
func remoteCwdForTarget(h client.Health, rules map[string]string, trace, local string) string {
	if !targetIsWindows(h) {
		return pathmap.Map(local, rules)
	}
	mapped := mapRemotePath(h, rules, trace, local)
	if !remotepath.IsWindowsAbs(mapped) || mapped == "" {
		root := pathmap.WindowsRoot(h.ChildHome, rules)
		mapped = remotepath.Join(root, "lanes", envFileTrace(trace))
	}
	return remotepath.Clean(mapped)
}

// windowsSessionTemp returns the per-session temp dir. The resident Windows
// serve already injects BRIDGE_SESSION_TMP; reuse it so artifacts, the env file
// and the adapter all agree on one directory.
func windowsSessionTemp(h client.Health, rules map[string]string, trace string) string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_TMP")); remotepath.IsWindowsAbs(v) {
		return remotepath.Clean(v)
	}
	root := pathmap.WindowsRoot(h.ChildHome, rules)
	return remotepath.Join(root, "lanes", envFileTrace(trace), "tmp")
}

// windowsAcpEnvDir is the Windows equivalent of /tmp/.acp-env. It must match
// credgate's spawn-gate allowlist, which is a single directory (not nested).
func windowsAcpEnvDir(h client.Health, rules map[string]string, trace string) string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_CRED_ENV_FILE_DIR")); remotepath.IsWindowsAbs(v) {
		return remotepath.Clean(v)
	}
	return remotepath.Join(pathmap.WindowsRoot(h.ChildHome, rules), ".acp-env")
}

// adapterExecForTarget maps the adapter path and returns the command that can
// actually start it on the executor. Node scripts (.cjs/.js/.mjs) have no
// Windows executable association: they must be launched through node.exe.
func adapterExecForTarget(adapter string, h client.Health, rules map[string]string, trace string) (string, []string) {
	if !targetIsWindows(h) {
		return adapter, nil
	}
	p := mapRemotePath(h, rules, trace, adapter)
	switch strings.ToLower(filepath.Ext(p)) {
	case ".cjs", ".js", ".mjs":
		return "node.exe", []string{p}
	case ".cmd", ".bat":
		return "cmd.exe", []string{"/d", "/s", "/c", p}
	case ".ps1":
		return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", p}
	default:
		return p, nil
	}
}

// adapterForTarget only maps the path; it keeps the driver lookup spelling
// (drivers are registered with Linux /work paths on the control plane).
func adapterForTarget(adapter string, h client.Health, rules map[string]string, trace string) string {
	if !targetIsWindows(h) {
		return adapter
	}
	return mapRemotePath(h, rules, trace, adapter)
}

func childHomeForTarget(h client.Health, rules map[string]string) string {
	if remotepath.IsWindowsAbs(h.ChildHome) {
		return remotepath.Clean(h.ChildHome)
	}
	return remotepath.Join(pathmap.WindowsRoot(h.ChildHome, rules), ".home")
}

// envPairsForTarget rewrites the environment that crosses to a Windows
// executor. It deliberately only touches known path-shaped keys; PATH (a list)
// and URLs are left alone.
func envPairsForTarget(h client.Health, rules map[string]string, trace string, pairs []string) []string {
	if !targetIsWindows(h) {
		return pairs
	}
	home := childHomeForTarget(h, rules)
	tmp := windowsSessionTemp(h, rules, trace)
	out := make([]string, 0, len(pairs)+4)
	seen := map[string]bool{}
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			out = append(out, kv)
			continue
		}
		switch k {
		case "HOME", "USERPROFILE":
			v = home
		case "TMPDIR", "TMP", "TEMP":
			v = tmp
		case "PI_ACP_PI_COMMAND":
			// The codeg spec's Linux pi path is meaningless on Windows.
			// npm installs the launcher as pi.cmd; CreateProcess cannot run a
			// .cmd directly, so the adapter's win32 shell handling needs the
			// extension.
			if !remotepath.IsWindowsAbs(v) {
				v = "pi.cmd"
			}
		default:
			if isPathShapedEnv(k) && v != "" && (strings.HasPrefix(v, "/") || remotepath.IsWindowsAbs(v)) {
				v = mapRemotePath(h, rules, trace, v)
			}
		}
		seen[k] = true
		out = append(out, k+"="+v)
	}
	for _, kv := range []struct{ k, v string }{
		{"HOME", home},
		{"TMPDIR", tmp},
		{"TMP", tmp},
		{"TEMP", tmp},
	} {
		if !seen[kv.k] {
			out = append(out, kv.k+"="+kv.v)
		}
	}
	return out
}

func isPathShapedEnv(k string) bool {
	switch k {
	case "PATH", "PSModulePath", "PATHEXT", "BRIDGE_CRED_URL":
		return false
	}
	if k == "PI_CODING_AGENT_DIR" || k == "PI_CODING_AGENT_SESSION_DIR" ||
		k == "CLAUDE_CODE_EXECUTABLE" || k == "GIT_CONFIG_GLOBAL" {
		return true
	}
	for _, suffix := range []string{"_DIR", "_FILE", "_HOME", "_ROOT", "_PATH"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func (r *acpRunner) setMCPPathMap(m map[string]string) {
	r.pathMapMu.Lock()
	r.mcpPathMap = m
	r.pathMapMu.Unlock()
}

func (r *acpRunner) mcpPathMapSnapshot() map[string]string {
	r.pathMapMu.RLock()
	defer r.pathMapMu.RUnlock()
	return r.mcpPathMap
}

func (r *acpRunner) pathRules() map[string]string {
	if r.cfg != nil && r.cfg.rt != nil {
		return r.cfg.rt.Config().PathMap
	}
	return nil
}

func (r *acpRunner) currentTargetHealth() client.Health {
	if p := r.targetHealth.Load(); p != nil {
		return *p
	}
	return client.Health{}
}

// applyTarget switches every path adapter to the executor shape of t. It is
// called before the first setupIO (so the ACP stream starts with the right
// mapper) and again for every retry/migration target.
func (r *acpRunner) applyTarget(t preflight.Target) {
	h := t.Health
	cp := h
	r.targetHealth.Store(&cp)
	var rules map[string]string
	if r.cfg != nil && r.cfg.rt != nil {
		rules = r.cfg.rt.Config().PathMap
		eff := effectivePathMap(h, rules, r.cfg.trace)
		if r.cfg.fwd != nil {
			r.cfg.fwd.Replace(eff, false)
		}
		if r.cfg.rev != nil {
			r.cfg.rev.Replace(eff, true)
		}
		r.setMCPPathMap(eff)
	}
	if targetIsWindows(h) {
		base := r.baseRemoteCwd
		if base == "" {
			base = r.cfg.localCwd
		}
		r.cfg.remoteCwd = remoteCwdForTarget(h, rules, r.cfg.trace, base)
	} else {
		// Keep the configured remote spelling. It may be an explicit lease path
		// (migration fixtures) rather than pathmap(localCwd).
		linux := r.baseRemoteCwd
		if linux == "" {
			linux = r.cfg.remoteCwd
		}
		if linux == "" || remotepath.IsWindowsAbs(linux) {
			linux = pathmap.Map(r.cfg.localCwd, rules)
		}
		r.cfg.remoteCwd = linux
	}
}

// buildArgvForTarget adapts the adapter command, environment and path spelling
// of the current target, then reuses buildArgv for the actual env-file argv.
func (r *acpRunner) buildArgvForTarget(ctx context.Context, c *client.Client, envPairs []string) ([]string, string, error) {
	h := r.currentTargetHealth()
	var rules map[string]string
	if r.cfg.rt != nil {
		rules = r.cfg.rt.Config().PathMap
	}
	adapter, leading := adapterExecForTarget(r.f.adapter, h, rules, r.cfg.trace)
	args := append(append([]string{}, leading...), r.f.adapterArgs...)
	env := envPairsForTarget(h, rules, r.cfg.trace, envPairs)
	return buildArgv(ctx, c, adapter, args, env, r.f.envFile, r.cfg.trace, h)
}

// buildWindowsArgv starts the adapter through a PowerShell env wrapper. The
// env file keeps secrets out of argv, just like the POSIX /bin/sh source path;
// the wrapper is a constant script and receives all dynamic values as
// positional parameters.
func buildWindowsArgv(ctx context.Context, c *client.Client, adapter string, adapterArgs, envPairs []string,
	trace string, h client.Health) ([]string, string, error) {
	remoteDir := windowsAcpEnvDir(h, nil, trace)
	name := "acp-" + envFileTrace(trace) + ".env"
	payload, err := renderEnvFile(envPairs)
	if err != nil {
		return nil, "", fmt.Errorf("生成远端 env 文件: %w", err)
	}
	envPath := remotepath.Join(remoteDir, name)
	wrapperPath := remotepath.Join(remoteDir, "acp-"+envFileTrace(trace)+".ps1")
	if c != nil {
		if err := c.PutFile(ctx, remoteDir, name, payload, 0o600); err != nil {
			return nil, "", fmt.Errorf("写入远端 env 文件: %w", err)
		}
		if err := chmodRemote(ctx, c, envPath, 0o600); err != nil {
			cleanupEnvFile(c, envPath)
			return nil, "", fmt.Errorf("收紧远端 env 文件权限: %w", err)
		}
		if err := c.PutFile(ctx, remoteDir, remotepath.Base(wrapperPath), []byte(windowsEnvWrapperScript), 0o600); err != nil {
			cleanupEnvFile(c, envPath)
			return nil, "", fmt.Errorf("写入远端 env wrapper: %w", err)
		}
	}
	argv := []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-File", wrapperPath, envPath, adapter}
	argv = append(argv, adapterArgs...)
	return argv, envPath, nil
}

// windowsEnvWrapperScript mirrors `. envf; exec adapter "$@"` for Windows.
// renderEnvFile emits `export K='V'` with POSIX quote escaping; the parser
// below understands exactly that format and nothing else.
const windowsEnvWrapperScript = `param(
  [Parameter(Mandatory=$true)][string]$EnvFile,
  [Parameter(Mandatory=$true)][string]$Adapter,
  [Parameter(ValueFromRemainingArguments=$true)][string[]]$Rest
)
$ErrorActionPreference = 'Stop'
Get-Content -LiteralPath $EnvFile | ForEach-Object {
  if ($_ -match "^export ([A-Za-z_][A-Za-z0-9_]*)=(.*)$") {
    $k = $Matches[1]
    $v = $Matches[2]
    if ($v.Length -ge 2 -and $v.StartsWith("'") -and $v.EndsWith("'")) {
      $v = $v.Substring(1, $v.Length - 2).Replace("'\''", "'")
    }
    [Environment]::SetEnvironmentVariable($k, $v, 'Process')
  }
}
$rc = 0
try {
  & $Adapter @Rest
  if ($null -ne $LASTEXITCODE) { $rc = $LASTEXITCODE }
} finally {
  Remove-Item -LiteralPath $EnvFile -Force -ErrorAction SilentlyContinue
}
exit $rc
`

// windowsCwdForFile returns an existing ancestor suitable as Exec cwd for
// operations on p (the parent directory created by PutFile).
func windowsCwdForFile(p string) string {
	p = strings.TrimRight(remotepath.Clean(p), `\/`)
	if i := strings.LastIndexAny(p, `\/`); i > 0 {
		if parent := strings.TrimRight(p[:i], `\/`); parent != "" {
			return parent
		}
	}
	return `C:\work`
}

func windowsMCPWrapperPath(h client.Health, wrapper string) string {
	if remotepath.IsWindowsAbs(wrapper) {
		p := remotepath.Clean(wrapper)
		if !strings.HasSuffix(strings.ToLower(p), ".cmd") {
			p += ".cmd"
		}
		return p
	}
	root := pathmap.WindowsRoot(h.ChildHome, nil)
	return remotepath.Join(root, ".bridge", "bin", "codeg-mcp.cmd")
}

func windowsMCPPyPath(cmdPath string) string {
	if strings.HasSuffix(strings.ToLower(cmdPath), ".cmd") {
		return cmdPath[:len(cmdPath)-4] + ".py"
	}
	return cmdPath + ".py"
}

// windowsExistingRoot returns the drive plus first path component, which is
// the allowed root the Windows serve was configured with (C:\work).
func windowsExistingRoot(p string) string {
	p = remotepath.Clean(p)
	if len(p) < 3 || p[1] != ':' {
		return `C:\work`
	}
	vol := p[:2]
	rest := strings.TrimLeft(p[2:], `\/`)
	if i := strings.IndexAny(rest, `\/`); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" {
		return vol + `\`
	}
	return vol + `\` + rest
}

func chmodWindowsFile(ctx context.Context, exec mcpExecFunc, path string, mode os.FileMode) error {
	if mode.Perm()&0o077 != 0 {
		// Windows has no Unix execute bit; a shared read mode needs no ACL
		// tightening here. The private env file is the security-critical case.
		return nil
	}
	code, err := exec(ctx, client.ExecReq{
		Argv: []string{"icacls.exe", path, "/inheritance:r",
			"/grant:r", "*S-1-5-18:F", "*S-1-5-32-544:F"},
		Cwd: windowsCwdForFile(path), TimeoutS: 10,
	}, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("icacls exit=%d", code)
	}
	return nil
}

func removeWindowsFile(exec mcpExecFunc, path string) {
	if path == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = exec(ctx, client.ExecReq{
		Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"Remove-Item -LiteralPath $args[0] -Force -ErrorAction SilentlyContinue", path},
		Cwd: windowsCwdForFile(path), TimeoutS: 8,
	}, nil)
}
