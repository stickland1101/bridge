// Package artifact 管理执行端上的外部工件（ACP adapter / CLI 等）。
//
// 背景：Colab runtime 是临时的，重启后 /work 之外的进程和临时文件都会丢；
// 过去 claude-agent-acp（Bun 单文件，约 215MB）、pi-acpinator、npm 包和
// /home/collin/bridge 符号链接都靠手工 curl/tar/ln。漏装一个的后果不是
// “启动慢”，而是 adapter 根本起不来，而调用方只看到一句泛化的 ACP 错误。
//
// 这里把“执行端应该有什么”收敛成一份声明式清单：
//
//	artifact spec = name + url + sha256 + dest + kind(file|tar) + mode
//	cache        = <cache_dir>/sha256/<sha256>   按内容寻址，换版本不覆盖旧缓存
//
// ensure 时先校验 dest，再复用缓存，最后才下载；下载后必须校验 sha256。
// 整个流程是幂等的：重复执行只做 stat/sha256，不会重复下载。
package artifact

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

//go:embed colab.json
var embeddedManifest []byte

//go:embed agents.json
var embeddedAgentsManifest []byte

// Spec 是一个需要存在于执行端的工件。
type Spec struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Dest   string `json:"dest"`
	// Kind: file（单个文件）或 tar（.tar.gz）或 npm 或 script。空值按 file 处理。
	Kind string `json:"kind,omitempty"`
	// Kind=npm 时使用；Package/Pin/Prefix/Bin 均为远端语义。
	Package string `json:"package,omitempty"`
	Pin     string `json:"pin,omitempty"`
	Prefix  string `json:"prefix,omitempty"`
	Bin     string `json:"bin,omitempty"`
	// Kind=script 时使用：Script 是内联 POSIX sh 片段（不得含密钥）。
	Script string `json:"script,omitempty"`
	// Mode 是 file 工件的权限（八进制字符串，默认 "0755"）。
	Mode string `json:"mode,omitempty"`
	// Chmod 是 tar 解包后需要 chmod 0755 的相对路径。
	Chmod []string `json:"chmod,omitempty"`
	// StripComponents 传给 tar --strip-components。
	StripComponents int `json:"strip_components,omitempty"`
	// Provides 是安装后应存在的文件（绝对路径）；用于按需安装和校验。
	Provides []string `json:"provides,omitempty"`
	// Requires 是安装该工件前必须已存在的路径（如 pi CLI）。
	Requires []string `json:"requires,omitempty"`
	// Required=false 时，安装失败只告警。默认 true。
	Required *bool `json:"required,omitempty"`
}

// Link 是执行端上的符号链接（例如 /home/collin/bridge -> /work/bridge）。
type Link struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

// Manifest 是完整的工件清单。
type Manifest struct {
	Version   int    `json:"version"`
	CacheDir  string `json:"cache_dir,omitempty"`
	Artifacts []Spec `json:"artifacts"`
	Links     []Link `json:"links,omitempty"`
	// Require 是不需要下载、但必须存在的路径（如 /usr/local/bin/pi、node）。
	// ensure 时逐个 stat，缺一个就失败，避免 adapter 起来了却跑不动。
	Require []string `json:"require,omitempty"`
}

// Step 是一次 ensure/gc 的逐条结果。
type Step struct {
	State  string `json:"state"` // ok | installed | link | removed | kept | warning
	Name   string `json:"name,omitempty"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Result 是一次 ensure/gc 的汇总。
type Result struct {
	Backend string `json:"backend,omitempty"`
	Steps   []Step `json:"steps"`
	Output  string `json:"output,omitempty"`
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Load 从文件读取清单。
func Load(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", path, err)
	}
	if err := m.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &m, nil
}

// Default 返回随二进制打包的 Colab 兼容清单（预烘空清单）。
func Default() (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(embeddedManifest, &m); err != nil {
		return nil, fmt.Errorf("内置清单损坏: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, fmt.Errorf("内置清单无效: %w", err)
	}
	return &m, nil
}

// DefaultAgents 返回内嵌的 agent 工件权威清单（会话前按需 ensure）。
func DefaultAgents() (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(embeddedAgentsManifest, &m); err != nil {
		return nil, fmt.Errorf("内置 agent 清单损坏: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, fmt.Errorf("内置 agent 清单无效: %w", err)
	}
	return &m, nil
}

// DefaultManifestPath 是运维覆盖清单的默认位置。
func DefaultManifestPath() string {
	if v := os.Getenv("BRIDGE_ARTIFACTS"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/artifacts.json"
	}
	return home + "/.config/bridge/artifacts.json"
}

// LoadOrDefault 优先读取显式路径；否则读默认路径；都不存在时用内置清单。
// 显式指定的路径不存在是错误，不能悄悄退回内置清单（改错一个路径却
// 以为自己在用自定义清单，排查时会浪费很久）。
func LoadOrDefault(path string) (*Manifest, string, error) {
	explicit := strings.TrimSpace(path) != ""
	if !explicit {
		path = DefaultManifestPath()
	}
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		m, lerr := Load(path)
		return m, path, lerr
	} else if err != nil && !os.IsNotExist(err) {
		return nil, path, err
	}
	if explicit {
		return nil, path, fmt.Errorf("清单 %s 不存在", path)
	}
	// 顺序：覆盖文件 > agents.json > colab.json。agents.json 是权威清单；
	// colab.json 只在没有内嵌 agents 清单时兜底（当前始终有）。
	if m, err := DefaultAgents(); err == nil {
		return m, "(embedded agents)", nil
	}
	m, err := Default()
	return m, "(embedded)", err
}

func (m *Manifest) validate() error {
	if m.Version != 0 && m.Version != 1 {
		return fmt.Errorf("不支持的清单版本 %d", m.Version)
	}
	if strings.TrimSpace(m.CacheDir) == "" {
		m.CacheDir = "/work/.cache/bridge/artifacts"
	}
	if !isAbsClean(m.CacheDir) {
		return fmt.Errorf("cache_dir 必须是绝对路径: %q", m.CacheDir)
	}
	seen := map[string]bool{}
	for i := range m.Artifacts {
		s := &m.Artifacts[i]
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" {
			return fmt.Errorf("artifacts[%d]: 缺少 name", i)
		}
		if seen[s.Name] {
			return fmt.Errorf("artifact %q 重复", s.Name)
		}
		seen[s.Name] = true
		switch s.Kind {
		case "", "file", "tar":
			if s.URL == "" {
				return fmt.Errorf("artifact %q: 缺少 url", s.Name)
			}
			if !strings.HasPrefix(s.URL, "https://") && !strings.HasPrefix(s.URL, "http://") &&
				!strings.HasPrefix(s.URL, "file://") {
				return fmt.Errorf("artifact %q: 不支持的 url 协议", s.Name)
			}
			s.SHA256 = strings.ToLower(strings.TrimSpace(s.SHA256))
			if !shaRe.MatchString(s.SHA256) {
				return fmt.Errorf("artifact %q: sha256 必须是 64 位十六进制", s.Name)
			}
			if !isAbsClean(s.Dest) {
				return fmt.Errorf("artifact %q: dest 必须是绝对路径: %q", s.Name, s.Dest)
			}
		case "npm":
			if strings.TrimSpace(s.Package) == "" {
				return fmt.Errorf("artifact %q: npm 工件缺少 package", s.Name)
			}
			if !isAbsClean(s.Prefix) {
				return fmt.Errorf("artifact %q: npm prefix 必须是绝对路径: %q", s.Name, s.Prefix)
			}
			if !isRelClean(s.Bin) || s.Bin == "" {
				return fmt.Errorf("artifact %q: npm bin 必须是相对路径: %q", s.Name, s.Bin)
			}
			if len(s.Provides) == 0 {
				s.Provides = []string{cleanSlash(s.Prefix + "/" + s.Bin)}
			}
		case "script":
			if !isAbsClean(s.Dest) {
				return fmt.Errorf("artifact %q: script dest 必须是绝对路径: %q", s.Name, s.Dest)
			}
			if strings.TrimSpace(s.Script) == "" {
				return fmt.Errorf("artifact %q: script 工件缺少 script", s.Name)
			}
			if len(s.Provides) == 0 {
				return fmt.Errorf("artifact %q: script 工件必须声明 provides", s.Name)
			}
		default:
			return fmt.Errorf("artifact %q: 未知 kind %q", s.Name, s.Kind)
		}
		switch s.Kind {
		case "", "file":
			s.Kind = "file"
			if s.Mode == "" {
				s.Mode = "0755"
			}
			if _, err := parseMode(s.Mode); err != nil {
				return fmt.Errorf("artifact %q: %w", s.Name, err)
			}
			if len(s.Provides) == 0 {
				s.Provides = []string{s.Dest}
			}
		case "tar":
			if s.StripComponents < 0 {
				return fmt.Errorf("artifact %q: strip_components 不能为负", s.Name)
			}
		}
		for _, c := range s.Chmod {
			if !isRelClean(c) {
				return fmt.Errorf("artifact %q: chmod 路径必须相对且不能越界: %q", s.Name, c)
			}
		}
		for _, p := range s.Provides {
			if !isAbsClean(p) {
				return fmt.Errorf("artifact %q: provides 必须是绝对路径: %q", s.Name, p)
			}
		}
		for _, p := range s.Requires {
			if !isAbsClean(p) {
				return fmt.Errorf("artifact %q: requires 必须是绝对路径: %q", s.Name, p)
			}
		}
	}
	for _, l := range m.Links {
		if !isAbsClean(l.Path) || !isAbsClean(l.Target) {
			return fmt.Errorf("link 必须是绝对路径: %+v", l)
		}
	}
	for _, p := range m.Require {
		if !isAbsClean(p) {
			return fmt.Errorf("require 必须是绝对路径: %q", p)
		}
	}
	return nil
}

func (s Spec) mode() uint32 {
	m, err := parseMode(s.Mode)
	if err != nil {
		return 0o755
	}
	return m
}

func (s Spec) required() bool { return s.Required == nil || *s.Required }

func parseMode(v string) (uint32, error) {
	n, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(v), "0o"), 8, 32)
	if err != nil {
		return 0, fmt.Errorf("mode %q 不是八进制权限", v)
	}
	return uint32(n), nil
}

func isAbsClean(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.ContainsAny(p, "\x00\n\r") && p == cleanSlash(p)
}

func isRelClean(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\n\r") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// cleanSlash 做路径规范化但不依赖 filepath（清单里的路径一律是远端 POSIX 路径）。
func cleanSlash(p string) string {
	parts := strings.Split(p, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, part)
		}
	}
	return "/" + strings.Join(out, "/")
}

// Covers 报告清单是否声明了某个绝对路径。
func (m *Manifest) Covers(path string) bool {
	path = cleanSlash(path)
	for _, s := range m.Artifacts {
		for _, p := range s.Provides {
			if cleanSlash(p) == path {
				return true
			}
		}
	}
	return false
}

// SpecsFor 返回提供了任意给定路径的工件（去重，保持清单顺序）。
func (m *Manifest) SpecsFor(paths []string) []Spec {
	want := map[string]bool{}
	for _, p := range paths {
		if p != "" {
			want[cleanSlash(p)] = true
		}
	}
	var out []Spec
	seen := map[string]bool{}
	for _, s := range m.Artifacts {
		for _, p := range s.Provides {
			if want[cleanSlash(p)] && !seen[s.Name] {
				seen[s.Name] = true
				out = append(out, s)
				break
			}
		}
	}
	return out
}

// Subset 返回只包含指定工件（以及全部 links）的清单，供按需 ensure。
func (m *Manifest) Subset(specs []Spec) *Manifest {
	out := &Manifest{Version: m.Version, CacheDir: m.CacheDir, Links: m.Links, Require: m.Require}
	out.Artifacts = append(out.Artifacts, specs...)
	return out
}

// EnsureOptions 控制一次远端安装。
type EnsureOptions struct {
	Cwd      string        // 远端工作目录；默认 /tmp
	Timeout  time.Duration // 默认 15 分钟（215MB Bun 包在慢链路上可能较久）
	Logf     func(string, ...any)
	OnlyPath []string // 只安装提供这些路径的工件（空=全部）
}

// Ensure 在远端执行幂等安装，返回逐条结果。
func Ensure(ctx context.Context, c *client.Client, m *Manifest, opts EnsureOptions) (Result, error) {
	if c == nil {
		return Result{}, errors.New("client 未初始化")
	}
	if opts.Cwd == "" {
		opts.Cwd = "/tmp"
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 15 * time.Minute
	}
	script, err := EnsureScript(m, opts.OnlyPath)
	if err != nil {
		return Result{}, err
	}
	var out strings.Builder
	if opts.Logf != nil {
		opts.Logf("artifact ensure backend=%s artifacts=%d", c.B.Name, len(m.Artifacts))
	}
	code, err := c.Exec(ctx, client.ExecReq{
		Argv:     []string{"/bin/sh", "-c", script},
		Cwd:      opts.Cwd,
		TimeoutS: int(opts.Timeout / time.Second),
	}, func(ev client.Event) {
		switch ev.T {
		case "out", "err":
			out.Write(ev.Bytes())
			if opts.Logf != nil {
				for _, line := range strings.Split(strings.TrimRight(string(ev.Bytes()), "\n"), "\n") {
					if line != "" {
						opts.Logf("%s", line)
					}
				}
			}
		}
	})
	res := Result{Backend: c.B.Name, Output: out.String(), Steps: parseSteps(out.String())}
	if err != nil {
		return res, err
	}
	if code != 0 {
		if detail := ensureFailureDetail(out.String()); detail != "" {
			return res, fmt.Errorf("artifact ensure 失败 (exit=%d): %s", code, detail)
		}
		return res, fmt.Errorf("artifact ensure 失败 (exit=%d)", code)
	}
	return res, nil
}

var artifactDetailURLRe = regexp.MustCompile(`https?://[^\s"']+`)

// ensureFailureDetail extracts the useful stderr lines from an ensure run
// (dropping progress lines), redacts URLs, and caps the result so dispatch
// decisions stay readable without leaking signed query strings.
func ensureFailureDetail(output string) string {
	var lines []string
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "artifact ensure backend=") ||
			strings.HasPrefix(line, "ok ") ||
			strings.HasPrefix(line, "installed ") ||
			strings.HasPrefix(line, "link ") ||
			strings.HasPrefix(line, "removed self-referential link ") ||
			strings.HasPrefix(line, "warning ") {
			continue
		}
		lines = append(lines, artifactDetailURLRe.ReplaceAllString(line, "<url>"))
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	detail := strings.Join(lines, "; ")
	if r := []rune(detail); len(r) > 240 {
		detail = string(r[:240]) + "…"
	}
	return detail
}

// GC 清理不再被清单引用的缓存、陈旧临时文件和过期 env 文件。
func GC(ctx context.Context, c *client.Client, m *Manifest, ttl time.Duration, opts EnsureOptions) (Result, error) {
	if c == nil {
		return Result{}, errors.New("client 未初始化")
	}
	if opts.Cwd == "" {
		opts.Cwd = "/tmp"
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 2 * time.Minute
	}
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	script := GCScript(m, ttl)
	var out strings.Builder
	code, err := c.Exec(ctx, client.ExecReq{
		Argv:     []string{"/bin/sh", "-c", script},
		Cwd:      opts.Cwd,
		TimeoutS: int(opts.Timeout / time.Second),
	}, func(ev client.Event) {
		switch ev.T {
		case "out", "err":
			out.Write(ev.Bytes())
			if opts.Logf != nil {
				for _, line := range strings.Split(strings.TrimRight(string(ev.Bytes()), "\n"), "\n") {
					if line != "" {
						opts.Logf("%s", line)
					}
				}
			}
		}
	})
	res := Result{Backend: c.B.Name, Output: out.String(), Steps: parseSteps(out.String())}
	if err != nil {
		return res, err
	}
	if code != 0 {
		return res, fmt.Errorf("artifact gc 失败 (exit=%d)", code)
	}
	return res, nil
}

// EnsureScript 生成 POSIX sh 脚本。清单字段在 validate 时已限制为安全值，
// 这里仍统一用单引号转义，避免 URL/路径里的特殊字符改变脚本语义。
func EnsureScript(m *Manifest, only []string) (string, error) {
	if err := m.validate(); err != nil {
		return "", err
	}
	specs := m.Artifacts
	if len(only) > 0 {
		specs = m.SpecsFor(only)
		if len(specs) == 0 {
			return "", fmt.Errorf("清单中没有工件提供 %s", strings.Join(only, ", "))
		}
	}
	var b strings.Builder
	b.WriteString(`#!/bin/sh
set -eu
CACHE=`)
	b.WriteString(sq(m.CacheDir))
	b.WriteString(`
mkdir -p "$CACHE/sha256"
hash_of() { sha256sum "$1" 2>/dev/null | awk '{print $1}'; }
verify() {
  [ -f "$1" ] || return 1
  [ "$(hash_of "$1")" = "$2" ]
}
fetch() {
  url=$1; sha=$2
  entry="$CACHE/sha256/$sha"
  if verify "$entry" "$sha"; then return 0; fi
  mkdir -p "$CACHE/sha256"
  tmp="$CACHE/.tmp.$$"
  rm -f "$tmp"
  curl -fsSL --retry 3 --connect-timeout 20 -o "$tmp" "$url" || {
    rc=$?
    rm -f "$tmp"
    echo "artifact download failed (curl exit=$rc)" >&2
    return 3
  }
  got=$(hash_of "$tmp")
  if [ "$got" != "$sha" ]; then
    rm -f "$tmp"
    echo "sha256 mismatch: expected $sha got ${got:-none}" >&2
    return 3
  fi
  chmod 600 "$tmp"
  mv -f "$tmp" "$entry"
}
ensure_file() {
  name=$1; url=$2; sha=$3; dest=$4; mode=$5
  if verify "$dest" "$sha"; then
    # 内容命中不等于安装完成：旧版本/带外 staging 可能落盘成 0644。
    # 每次 ensure 都按声明 mode 校正权限，避免可执行工件继续 code=126。
    want=${mode#0}
    have=$(stat -c %a "$dest" 2>/dev/null || echo "")
    if [ "$have" != "$want" ]; then chmod "$mode" "$dest"; fi
    echo "ok $name $dest"
    return 0
  fi
  fetch "$url" "$sha" || return $?
  mkdir -p "$(dirname "$dest")"
  cp -f "$CACHE/sha256/$sha" "$dest.tmp.$$"
  chmod "$mode" "$dest.tmp.$$"
  mv -f "$dest.tmp.$$" "$dest"
  echo "installed $name $dest"
}
ensure_tar() {
  name=$1; url=$2; sha=$3; dest=$4; strip=$5; chmod_list=$6
  marker="$dest/.bridge-artifact-$name.sha256"
  if [ -f "$marker" ] && [ "$(cat "$marker")" = "$sha" ]; then
    # 与 ensure_file 同理：解包标记命中也要重新落实可执行位。
    for rel in $chmod_list; do
      [ -e "$dest/$rel" ] || { echo "missing after unpack: $dest/$rel" >&2; return 4; }
      chmod 0755 "$dest/$rel"
    done
    echo "ok $name $dest"
    return 0
  fi
  fetch "$url" "$sha" || return $?
  mkdir -p "$dest"
  work="$CACHE/.unpack.$$"
  rm -rf "$work"; mkdir -p "$work"
  if [ "$strip" -gt 0 ]; then
    tar -xzf "$CACHE/sha256/$sha" -C "$work" --strip-components="$strip"
  else
    tar -xzf "$CACHE/sha256/$sha" -C "$work"
  fi
  cp -a "$work"/. "$dest"/
  rm -rf "$work"
  for rel in $chmod_list; do
    [ -e "$dest/$rel" ] || { echo "missing after unpack: $dest/$rel" >&2; return 4; }
    chmod 0755 "$dest/$rel"
  done
  printf '%s\n' "$sha" > "$marker"
  echo "installed $name $dest"
}
ensure_npm() {
  name=$1; pkg=$2; pin=$3; prefix=$4; bin=$5
  pkgdir="$prefix/node_modules/$pkg"
  if [ -x "$prefix/$bin" ] && [ -f "$pkgdir/package.json" ]; then
    ver=$(grep -o '"version"[[:space:]]*:[[:space:]]*"[^"]*"' "$pkgdir/package.json" | head -n 1 | sed 's/.*"\([^"]*\)"$/\1/')
    if [ -z "$pin" ] || [ "$ver" = "$pin" ]; then echo "ok $name $prefix/$bin"; return 0; fi
  fi
  command -v npm >/dev/null 2>&1 || { echo "missing tool npm" >&2; return 4; }
  mkdir -p "$prefix"
  spec="$pkg"; [ -n "$pin" ] && spec="$pkg@$pin"
  npm install --prefix "$prefix" --no-audit --no-fund "$spec" >/dev/null 2>&1 || { echo "npm install $spec failed" >&2; return 4; }
  [ -x "$prefix/$bin" ] || { echo "missing $prefix/$bin after npm install" >&2; return 4; }
  echo "installed $name $prefix/$bin"
}
`)
	b.WriteString("ensure_link() {\n  path=$1; target=$2\n  pd=$(dirname \"$path\"); mkdir -p \"$pd\"\n  pp=$(cd \"$pd\" && pwd -P) || pp=\"\"\n  td=$(dirname \"$target\")\n  tp=$(cd \"$td\" 2>/dev/null && pwd -P) || tp=\"\"\n  if [ -n \"$tp\" ] && [ \"$pp\" = \"$tp\" ] && [ \"$(basename \"$path\")\" = \"$(basename \"$target\")\" ]; then\n    if [ -L \"$path\" ]; then rm -f \"$path\"; echo \"removed self-referential link $path -> $target\"; else echo \"warning $path and $target are the same entry; skipped\" >&2; fi\n    return 0\n  fi\n  if [ -L \"$path\" ] && [ \"$(readlink \"$path\")\" = \"$target\" ]; then echo \"ok link $path\"; return 0; fi\n  if [ -L \"$path\" ] || [ ! -e \"$path\" ]; then\n    ln -sfn \"$target\" \"$path\"\n    echo \"link $path -> $target\"\n  else\n    echo \"warning $path exists and is not a symlink; skipped\" >&2\n  fi\n}\n")
	for _, p := range m.Require {
		b.WriteString("if [ ! -e ")
		b.WriteString(sq(p))
		b.WriteString(" ]; then echo ")
		b.WriteString(sq("missing required path " + p))
		b.WriteString(" >&2; exit 4; fi\n")
	}
	for _, tool := range []string{"curl", "sha256sum", "tar", "awk"} {
		b.WriteString("command -v ")
		b.WriteString(tool)
		b.WriteString(" >/dev/null 2>&1 || { echo ")
		b.WriteString(sq("missing required tool " + tool))
		b.WriteString(" >&2; exit 4; }\n")
	}
	for _, s := range specs {
		b.WriteString("\n# ")
		b.WriteString(strings.ReplaceAll(s.Name, "\n", " "))
		b.WriteString("\n")
		for _, p := range s.Requires {
			b.WriteString("if [ ! -e ")
			b.WriteString(sq(p))
			b.WriteString(" ]; then echo ")
			b.WriteString(sq("missing required path " + p + " for " + s.Name))
			b.WriteString(" >&2; exit 4; fi\n")
		}
		var body strings.Builder
		switch s.Kind {
		case "tar":
			body.WriteString("ensure_tar ")
			body.WriteString(sq(s.Name))
			body.WriteString(" ")
			body.WriteString(sq(s.URL))
			body.WriteString(" ")
			body.WriteString(sq(s.SHA256))
			body.WriteString(" ")
			body.WriteString(sq(s.Dest))
			body.WriteString(" ")
			body.WriteString(strconv.Itoa(s.StripComponents))
			body.WriteString(" ")
			body.WriteString(sq(strings.Join(s.Chmod, " ")))
			body.WriteString("\n")
		case "npm":
			body.WriteString("ensure_npm ")
			body.WriteString(sq(s.Name))
			body.WriteString(" ")
			body.WriteString(sq(s.Package))
			body.WriteString(" ")
			body.WriteString(sq(s.Pin))
			body.WriteString(" ")
			body.WriteString(sq(s.Prefix))
			body.WriteString(" ")
			body.WriteString(sq(s.Bin))
			body.WriteString("\n")
		case "script":
			body.WriteString("(\n")
			body.WriteString(s.Script)
			if !strings.HasSuffix(s.Script, "\n") {
				body.WriteString("\n")
			}
			body.WriteString(")\n")
		default:
			body.WriteString("ensure_file ")
			body.WriteString(sq(s.Name))
			body.WriteString(" ")
			body.WriteString(sq(s.URL))
			body.WriteString(" ")
			body.WriteString(sq(s.SHA256))
			body.WriteString(" ")
			body.WriteString(sq(s.Dest))
			body.WriteString(fmt.Sprintf(" %04o\n", s.mode()))
		}
		// 每个工件安装后校验 provides：dest 写得对但解包缺文件时不能算成功。
		for _, p := range s.Provides {
			body.WriteString("if [ ! -e ")
			body.WriteString(sq(p))
			body.WriteString(" ]; then echo ")
			body.WriteString(sq("missing " + p))
			body.WriteString(" >&2; exit 4; fi\n")
		}
		if s.required() {
			b.WriteString(body.String())
		} else {
			// required=false：失败只告警，不整体退出（与 colab-lab 对齐）。
			b.WriteString("if (\n")
			b.WriteString(body.String())
			b.WriteString("); then :; else echo ")
			b.WriteString(sq("warning artifact " + s.Name + " failed (required=false)"))
			b.WriteString(" >&2; fi\n")
		}
	}
	for _, l := range m.Links {
		b.WriteString("ensure_link ")
		b.WriteString(sq(l.Path))
		b.WriteString(" ")
		b.WriteString(sq(l.Target))
		b.WriteString("\n")
	}
	b.WriteString("echo \"ensure done\"\n")
	return b.String(), nil
}

// GCScript 生成远端清理脚本。
func GCScript(m *Manifest, ttl time.Duration) string {
	if err := m.validate(); err != nil {
		return "echo " + sq("invalid manifest: "+err.Error()) + " >&2; exit 2\n"
	}
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	var keep []string
	for _, s := range m.Artifacts {
		keep = append(keep, s.SHA256)
	}
	hours := int(ttl / time.Hour)
	if hours < 1 {
		hours = 1
	}
	var b strings.Builder
	b.WriteString("set -eu\nCACHE=")
	b.WriteString(sq(m.CacheDir))
	b.WriteString("\nKEEP=")
	b.WriteString(sq(strings.Join(keep, " ")))
	b.WriteString("\nTTL_H=")
	b.WriteString(strconv.Itoa(hours))
	b.WriteString(`
now=$(date +%s)
for f in "$CACHE"/sha256/*; do
  [ -f "$f" ] || continue
  sha=$(basename "$f")
  case " $KEEP " in *" $sha "*) echo "kept cache $sha (referenced)"; continue ;; esac
  mtime=$(stat -c %Y "$f" 2>/dev/null || echo 0)
  if [ $((now - mtime)) -gt $((TTL_H * 3600)) ]; then
    rm -f "$f"
    echo "removed cache $sha"
  else
    echo "kept cache $sha (unreferenced, not expired)"
  fi
done
find "$CACHE" -maxdepth 1 -name '.tmp.*' -type f -mmin +60 -delete 2>/dev/null || true
find "$CACHE" -maxdepth 1 -name '.unpack.*' -type d -mmin +60 -exec rm -rf {} + 2>/dev/null || true
find /tmp/.acp-env -maxdepth 1 -name '*.env' -type f -mmin +60 -delete 2>/dev/null || true
# Go/npm 的构建缓存也挂在 /tmp（bridge exec 固定 HOME=/tmp），不清理会在
# 临时 runtime 里越积越大；只删超过 TTL 的普通文件，保留目录结构和活跃构建。
if [ -d /tmp/.cache/go-build ]; then
  find /tmp/.cache/go-build -type f -mmin +$((TTL_H * 60)) -delete 2>/dev/null || true
  find /tmp/.cache/go-build -type d -empty -delete 2>/dev/null || true
  echo "removed tmp go-build cache older than ${TTL_H}h"
fi
find /tmp -maxdepth 1 -name 'go-build*' -type d -mmin +60 -exec rm -rf {} + 2>/dev/null || true
if [ -d /tmp/.npm/_cacache ]; then
  find /tmp/.npm/_cacache -type f -mmin +$((TTL_H * 60)) -delete 2>/dev/null || true
  echo "removed tmp npm cache older than ${TTL_H}h"
fi
echo "gc done"
`)
	return b.String()
}

// sq 把字符串变成 POSIX shell 单引号字面量。
func sq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func parseSteps(out string) []Step {
	var steps []Step
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "ok", "installed":
			st := Step{State: fields[0], Name: fields[1]}
			if len(fields) > 2 {
				st.Path = fields[2]
			}
			steps = append(steps, st)
		case "link":
			st := Step{State: "link", Path: fields[1]}
			if len(fields) > 3 {
				st.Detail = "-> " + fields[3]
			}
			steps = append(steps, st)
		case "removed", "kept":
			st := Step{State: fields[0], Name: fields[1]}
			if len(fields) > 2 {
				st.Path = fields[2]
			}
			steps = append(steps, st)
		case "warning":
			steps = append(steps, Step{State: "warning", Detail: strings.TrimSpace(sc.Text())})
		}
	}
	return steps
}
