package agents

// 安装 / 认证 / 环境探测的底层原语。全部在隔离前缀内操作，不碰全局 npm、
// 不用 root、不改系统状态。

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// AgentPrefix 返回 agent 的隔离安装前缀：~/.local/share/bridge/agents/<id>/。
func AgentPrefix(id string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "bridge", "agents", id)
}

// installedBin 返回驱动 Bin 在前缀内的绝对路径。
func installedBin(prefix string, d Driver) string {
	return filepath.Join(prefix, filepath.FromSlash(d.Install.Bin))
}

// Installed 报告驱动在当前前缀是否已安装（Bin 存在即可执行）。
func Installed(prefix string, d Driver) bool {
	bin := installedBin(prefix, d)
	st, err := os.Stat(bin)
	return err == nil && !st.IsDir()
}

// InstalledVersion 尽力读出已安装版本（npm 类读 package.json 的 version）。
// 读不到返回空串、无错误（不影响判断“已安装”）。
func InstalledVersion(prefix string, d Driver) string {
	if d.Install.Kind != InstallNPM {
		return ""
	}
	// node_modules/<scope>/<name>/package.json
	pkgJSON := filepath.Join(prefix, "node_modules", filepath.FromSlash(installPkgDir(d.Install.Package)), "package.json")
	raw, err := os.ReadFile(pkgJSON)
	if err != nil {
		return ""
	}
	m := pkgVersionRe.FindSubmatch(raw)
	if m == nil {
		return ""
	}
	return string(m[1])
}

var pkgVersionRe = regexp.MustCompile(`"version"\s*:\s*"([^"]+)"`)

// installPkgDir 把 npm 包名转成 node_modules 下的相对目录：
// "@tencent-ai/codebuddy-code" -> "@tencent-ai/codebuddy-code"。
func installPkgDir(pkg string) string { return pkg }

// InstallOptions 是安装步骤的可调项（测试可注入假 npm）。
type InstallOptions struct {
	// NPMBin 是 npm 可执行文件（默认 "npm"）。
	NPMBin string
	// Timeout 是安装超时（默认 5 分钟）。
	Timeout time.Duration
	// Logf 接收进度输出（可为 nil）。
	Logf func(format string, args ...any)
}

func (o InstallOptions) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

// Install 按驱动的安装来源把 adapter 装进隔离前缀，返回可执行文件绝对路径。
//
// npm 类：`npm install --prefix <prefix> <pkg>@<pin>`，不碰全局、不 root。
// release/external 类在本 P0 只做校验与报错（CodeBuddy 走 npm）。
func Install(ctx context.Context, prefix string, d Driver, opts InstallOptions) (string, error) {
	if prefix == "" {
		return "", fmt.Errorf("安装前缀为空")
	}
	switch d.Install.Kind {
	case InstallNPM:
		return installNPM(ctx, prefix, d, opts)
	case InstallRelease:
		return "", fmt.Errorf("release 安装尚未在本 P0 落地（驱动 %s）", d.RegistryID)
	case InstallExternal:
		return lookupExternal(d)
	default:
		return "", fmt.Errorf("未知安装来源 %q", d.Install.Kind)
	}
}

func installNPM(ctx context.Context, prefix string, d Driver, opts InstallOptions) (string, error) {
	npm := strings.TrimSpace(opts.NPMBin)
	if npm == "" {
		npm = "npm"
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	spec := d.Install.Package
	if d.Install.Pin != "" {
		spec = spec + "@" + d.Install.Pin
	}
	if err := os.MkdirAll(prefix, 0o755); err != nil {
		return "", fmt.Errorf("创建安装前缀 %s: %w", prefix, err)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	opts.logf("安装 %s 到 %s", spec, prefix)
	cmd := exec.CommandContext(cctx, npm, "install", "--prefix", prefix, "--no-audit", "--no-fund", spec)
	cmd.Env = append(os.Environ(), "npm_config_update_notifier=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("安装 %s 超时（%s）", spec, timeout)
		}
		return "", fmt.Errorf("安装 %s 失败: %w\n%s", spec, err, tail(string(out), 1500))
	}
	bin := installedBin(prefix, d)
	if _, statErr := os.Stat(bin); statErr != nil {
		return "", fmt.Errorf("安装后找不到可执行文件 %s: %w", bin, statErr)
	}
	return bin, nil
}

// lookupExternal 只查找厂商安装器自装的二进制，不做安装。
func lookupExternal(d Driver) (string, error) {
	candidates := []string{}
	if d.Install.Bin != "" {
		candidates = append(candidates, d.Install.Bin)
	}
	for _, c := range candidates {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("找不到 %s；请先用厂商安装器安装（%s）", d.Install.Package, d.Install.Note)
}

// CheckNode 校验 Node 版本满足驱动要求（d.NeedsNode 形如 ">=18.20.0"）。
// NeedsNode 为空表示不要求；Node 缺失或版本不足都返回错误。
func CheckNode(ctx context.Context, d Driver) (string, error) {
	if strings.TrimSpace(d.NeedsNode) == "" {
		return "", nil
	}
	out, err := exec.CommandContext(ctx, "node", "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s 需要 Node %s，但没找到 node: %w", d.RegistryID, d.NeedsNode, err)
	}
	ver := strings.TrimSpace(string(out)) // 形如 v18.20.4
	if !nodeSatisfies(ver, d.NeedsNode) {
		return ver, fmt.Errorf("%s 需要 Node %s，当前 %s", d.RegistryID, d.NeedsNode, ver)
	}
	return ver, nil
}

// nodeSatisfies 只支持形如 ">=X.Y.Z" 的最小约束；空约束恒真。
func nodeSatisfies(version, constraint string) bool {
	constraint = strings.TrimSpace(constraint)
	if constraint == "" {
		return true
	}
	if !strings.HasPrefix(constraint, ">=") {
		// 未识别的约束不阻断（留给调用方人工判断），但不算严格通过。
		return true
	}
	want := parseSemver(strings.TrimSpace(constraint[2:]))
	have := parseSemver(version)
	if want == nil || have == nil {
		return true
	}
	for i := 0; i < 3; i++ {
		if have[i] != want[i] {
			return have[i] > want[i]
		}
	}
	return true
}

// parseSemver 把 "v18.20.4" / "18.20" 解析成 [major,minor,patch]。
func parseSemver(s string) []int {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	// 去掉可能的后缀（如 -beta.1）。
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || parts[0] == "" {
		return nil
	}
	out := make([]int, 3)
	for i := 0; i < 3; i++ {
		if i >= len(parts) {
			out[i] = 0
			continue
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return nil
		}
		out[i] = n
	}
	return out
}

// GatewayKey 解析驱动的认证：返回 (key, baseURL, 错误)。
//
// 优先级（gateway-key 类）：
//  1. 显式环境变量 d.Auth.EnvKey（如 CODEBUDDY_API_KEY）——运维直接 export。
//  2. 网关 env 文件（默认 ~/.config/bridge/acp-remote.env）里的 d.Auth.GatewayKeyVar。
//
// 两者都没有就返回错误，错误信息原样带上 Auth.Note（写清用户需要提供什么）。
// 绝不返回空 key 当成“通过”。
func GatewayKey(d Driver) (key, baseURL string, err error) {
	baseURL = d.Auth.BaseURL
	if v := strings.TrimSpace(os.Getenv(d.Auth.EnvKey)); v != "" {
		return v, baseURL, nil
	}
	envFile := expandHome(d.Auth.GatewayEnvFile)
	if envFile != "" && d.Auth.GatewayKeyVar != "" {
		if v := readEnvFileVar(envFile, d.Auth.GatewayKeyVar); v != "" {
			return v, baseURL, nil
		}
	}
	return "", baseURL, fmt.Errorf("缺少 %s 认证：%s", d.RegistryID, d.Auth.Note)
}

// readEnvFileVar 从 0600 env 文件里读某个 KEY=VALUE（支持 "export K=V" 写法）。
// 文件不存在/读不到/没有该键都返回空串。
func readEnvFileVar(path, key string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		return v
	}
	return ""
}

// expandHome 把前导 ~ 展开成用户主目录。
func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// tail 截取字符串末尾 max 个字节（用于把子进程输出塞进错误）。
func tail(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return "…" + s[len(s)-max:]
}
