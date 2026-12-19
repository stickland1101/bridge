package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/artifact"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathmap"
	"github.com/stickland1101/bridge/internal/remotepath"
)

// windowsArtifactEnsureScript installs one file artifact. Dynamic values are
// positional parameters, never interpolated into the script text.
const windowsArtifactEnsureScript = `param(
  [Parameter(Mandatory=$true)][string]$Url,
  [Parameter(Mandatory=$true)][string]$Sha,
  [Parameter(Mandatory=$true)][string]$Dest
)
$ErrorActionPreference = 'Stop'
$Sha = $Sha.ToLowerInvariant()
if (Test-Path -LiteralPath $Dest) {
  $have = (Get-FileHash -LiteralPath $Dest -Algorithm SHA256).Hash.ToLowerInvariant()
  if ($have -eq $Sha) { exit 0 }
}
$dir = Split-Path -Parent $Dest
if ($dir) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
$tmp = "$Dest.tmp.$PID"
try {
  Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $tmp
  $got = (Get-FileHash -LiteralPath $tmp -Algorithm SHA256).Hash.ToLowerInvariant()
  if ($got -ne $Sha) { throw "sha256 mismatch: expected $Sha got $got" }
  Move-Item -Force -LiteralPath $tmp -Destination $Dest
} finally {
  if (Test-Path -LiteralPath $tmp) { Remove-Item -Force -LiteralPath $tmp }
}
exit 0
`

// manifestSpelling maps an executor path back to the POSIX spelling used by
// the artifact manifest (all bundled dests are under /work).
func manifestSpelling(p string, h client.Health, rules map[string]string) string {
	if !targetIsWindows(h) || !remotepath.IsWindowsAbs(p) {
		return p
	}
	p = remotepath.Clean(p)
	root := pathmap.WindowsRoot(h.ChildHome, rules)
	if len(p) >= len(root) && strings.EqualFold(p[:len(root)], root) {
		rest := strings.TrimLeft(strings.ReplaceAll(p[len(root):], `\`, "/"), "/")
		if rest == "" {
			return "/work"
		}
		return "/work/" + rest
	}
	return p
}

// ensureWindowsArtifacts is the Windows counterpart of the POSIX artifact
// ensure path. It supports file artifacts (the pi ACP adapter) and fails
// closed with an actionable message for kinds that need a POSIX toolchain.
func ensureWindowsArtifacts(ctx context.Context, c *client.Client, m *artifact.Manifest, src, adapter, claudeExe string,
	h client.Health, rules map[string]string, trace string, verbose bool) error {
	adapterRemote := adapterForTarget(adapter, h, rules, trace)
	only := []string{adapterRemote}
	claudeRemote := ""
	if claudeExe != "" {
		claudeRemote = mapRemotePath(h, rules, trace, claudeExe)
		only = append(only, claudeRemote)
	}
	allPresent := true
	for _, p := range only {
		st, err := c.Stat(ctx, p)
		if err != nil {
			return fmt.Errorf("探测远端 %s: %w", p, err)
		}
		if !st.Exists {
			allPresent = false
			break
		}
	}
	if allPresent {
		return nil
	}
	lookup := manifestSpelling(adapter, h, rules)
	if !m.Covers(lookup) {
		st, err := c.Stat(ctx, adapterRemote)
		if err != nil {
			return fmt.Errorf("探测远端 adapter %s: %w", adapterRemote, err)
		}
		if st.Exists {
			return nil
		}
		return fmt.Errorf("远端 adapter %s 不存在，且清单 %s 未声明它", adapterRemote, src)
	}
	specs := m.SpecsFor([]string{lookup})
	if len(specs) == 0 {
		return fmt.Errorf("清单 %s 没有提供 %s 的工件", src, adapterRemote)
	}
	scriptPath := remotepath.Join(windowsSessionTemp(h, rules, trace), "artifact-ensure.ps1")
	scriptDir := scriptPath[:strings.LastIndexAny(scriptPath, `\/`)]
	if err := c.PutFile(ctx, scriptDir, remotepath.Base(scriptPath), []byte(windowsArtifactEnsureScript), 0o600); err != nil {
		return fmt.Errorf("写入 Windows artifact 安装脚本: %w", err)
	}
	for _, spec := range specs {
		kind := strings.ToLower(strings.TrimSpace(spec.Kind))
		if kind != "" && kind != "file" {
			return fmt.Errorf("Windows 暂不支持工件类型 %q (%s)，请在镜像/主机预装 %v", spec.Kind, spec.Name, spec.Provides)
		}
		if strings.TrimSpace(spec.URL) == "" || strings.TrimSpace(spec.SHA256) == "" {
			return fmt.Errorf("工件 %s 缺少 url/sha256", spec.Name)
		}
		dest := mapRemotePath(h, rules, trace, spec.Dest)
		if !remotepath.IsWindowsAbs(dest) {
			return fmt.Errorf("工件 %s 目标不是 Windows 绝对路径: %q", spec.Name, spec.Dest)
		}
		if verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] artifacts: windows install %s -> %s\n", spec.Name, dest)
		}
		code, err := c.Exec(ctx, client.ExecReq{
			Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
				"-File", scriptPath, spec.URL, spec.SHA256, dest},
			Cwd: windowsExistingRoot(dest), TimeoutS: int((20 * time.Minute) / time.Second),
		}, nil)
		if err != nil {
			return fmt.Errorf("Windows 安装工件 %s: %w", spec.Name, err)
		}
		if code != 0 {
			return fmt.Errorf("Windows 安装工件 %s 失败 (exit=%d)", spec.Name, code)
		}
		for _, p := range spec.Provides {
			remote := mapRemotePath(h, rules, trace, p)
			st, serr := c.Stat(ctx, remote)
			if serr != nil {
				return fmt.Errorf("探测远端 %s: %w", remote, serr)
			}
			if !st.Exists {
				return fmt.Errorf("artifact ensure 后仍缺少 %s（清单 %s）", remote, src)
			}
		}
	}
	if claudeRemote != "" {
		st, err := c.Stat(ctx, claudeRemote)
		if err != nil {
			return fmt.Errorf("探测远端 CLI %s: %w", claudeRemote, err)
		}
		if !st.Exists {
			return fmt.Errorf("远端 CLI %s 不存在", claudeRemote)
		}
	}
	return nil
}
