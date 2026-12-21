package agents

// Antigravity 的 spec 渲染：以现有 remote spec（qoder-remote 模板）为准，
// 只替换驱动差异部分。密钥绝不进 spec：AGY_LLM_GATEWAY_API_KEY 只出现在
// -env 转发名单里，值只活在控制面 ~/.config/bridge/acp-remote.env 中。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// remoteSpec 是 codeg 自定义 agent 注册用的完整 spec body 形状
// （与 ~/.local/state/bridge/custom-agent-*.json 一致）。
type remoteSpec struct {
	RegistryID        string         `json:"registryId"`
	Name              string         `json:"name"`
	Description       string         `json:"description"`
	Version           string         `json:"version"`
	DistributionKind  string         `json:"distributionKind"`
	Spec              remoteSpecCore `json:"spec"`
	IconURL           *string        `json:"iconUrl"`
	Source            string         `json:"source"`
	SkillsSharedStore bool           `json:"skillsSharedStore"`
	SkillsDir         *string        `json:"skillsDir"`
	SupportsMcp       bool           `json:"supportsMcp"`
	VersionProbe      *string        `json:"versionProbe"`
}

type remoteSpecCore struct {
	Binary map[string]remoteSpecPlatform `json:"binary"`
}

type remoteSpecPlatform struct {
	Archive string            `json:"archive"`
	Cmd     string            `json:"cmd"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	SHA256  string            `json:"sha256"`
}

// RenderAntigravitySpec 按驱动渲染指定 registryID 的 spec JSON。
// registryID 为 antigravity-remote 时是正式注册；其它值（如一次性
// test-antigravity-20261126）是验证注册，名字与 BRIDGE_MARK 会带 test
// 标记以免与正式项混淆，adapter 与认证配置完全相同。
func RenderAntigravitySpec(registryID string) ([]byte, error) {
	d, err := MustGet("antigravity-remote")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(registryID) == "" {
		return nil, fmt.Errorf("registryID 为空")
	}
	name, desc := d.DisplayName, d.Description
	markBase := strings.TrimSuffix(registryID, "-remote")
	if registryID != d.RegistryID {
		name += " (test)"
		desc += "（一次性验证注册：" + registryID + "，验证后删除）"
	}
	// -set 按 key 排序，保证渲染稳定。
	setKeys := make([]string, 0, len(d.Env))
	for k := range d.Env {
		setKeys = append(setKeys, k)
	}
	sort.Strings(setKeys)
	args := []string{
		"-backend", "agent",
		"-adapter", d.AdapterPath,
		"-env", driverEnvWhitelist(d),
	}
	for _, k := range setKeys {
		args = append(args, "-set", k+"="+d.Env[k])
	}
	// 注意：这里故意不写 -mcp-url。acp-remote 的默认值是公网 relay
	// wss://colab.uglycat.cc/v1/mcp，远端 wrapper（bridge-ws-mcp-client）
	// 拨它才能通。之前模板里的 ws://127.0.0.1:18996/v1/mcp 是控制面
	// 回环地址，远端根本没人在听：Antigravity 的 harness 会在 MCP
	// 连接上卡 5 分钟然后整个 turn 失败（2026-11-26 Colab 实测），
	// 而 Pi（丢弃 MCP）/ Qoder（不阻塞）碰巧不受影响。不要把它加回来。
	args = append(args,
		"-log",
		"-mcp-wrapper", "/work/.bridge/bin/codeg-mcp",
		"-fallback",
		"-no-local-fallback",
		"--",
	)
	args = append(args, d.ACPArgs...)
	spec := remoteSpec{
		RegistryID:        registryID,
		Name:              name,
		Description:       desc,
		Version:           "0.1.28",
		DistributionKind:  "binary",
		Source:            "registry",
		SkillsSharedStore: false,
		SupportsMcp:       true,
		Spec: remoteSpecCore{
			Binary: map[string]remoteSpecPlatform{
				"linux-x86_64": {
					Archive: "http://127.0.0.1:18766/acp-remote.tar.gz",
					Cmd:     "./acp-remote",
					Args:    args,
					Env: map[string]string{
						"ACP_REMOTE_ENV_FILE":  "/home/collin/.config/bridge/acp-remote.env",
						"BRIDGE_CONFIG":        "/home/collin/.config/bridge/backends.json",
						"BRIDGE_HEARTBEAT":     "20",
						"BRIDGE_MARK":          "/home/collin/.local/state/ecs-router/" + markBase + "_active_sessions",
						"BRIDGE_SHIM_RESUME":   "1",
						"CODEG_ACP_HOST_TOOLS": "agent",
					},
					SHA256: antigravityACPRemoteSHA256,
				},
			},
		},
	}
	// 现有 spec 文件用 1 格缩进，保持一致。
	return json.MarshalIndent(spec, "", " ")
}

// spec 渲染：以控制面现成的 custom-agent-<id>.json 为模板，只替换「驱动差异」部分。
//
// 设计（§四第 4 步）：acp-remote tarball + -backend agent + -mcp-url + -mcp-wrapper
// + -fallback 这些是通用外壳，agent 之间不变的；驱动只改 -adapter、末尾 ACP 参数、
// -env/-set 白名单与 env 块。这样新 agent 不用从零拼 spec，也不会漂移通用外壳。
// Spec 是 codeg custom agent spec（与 acp_save_custom_agent 的 body 对齐）。
// 字段名沿用 codeg 的 camelCase。
type Spec struct {
	RegistryID        string   `json:"registryId"`
	Name              string   `json:"name"`
	Description       string   `json:"description,omitempty"`
	Version           string   `json:"version"`
	DistributionKind  string   `json:"distributionKind"`
	Spec              SpecBody `json:"spec"`
	IconURL           *string  `json:"iconUrl"`
	Source            string   `json:"source"`
	SkillsSharedStore bool     `json:"skillsSharedStore"`
	SkillsDir         *string  `json:"skillsDir"`
	SupportsMcp       bool     `json:"supportsMcp"`
	VersionProbe      *string  `json:"versionProbe"`
}

// SpecBody 是 spec 里的二进制分发描述。
type SpecBody struct {
	Binary map[string]BinaryTarget `json:"binary"`
}

// BinaryTarget 是单平台二进制启动描述。
type BinaryTarget struct {
	Archive string            `json:"archive"`
	Cmd     string            `json:"cmd"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
	SHA256  string            `json:"sha256"`
}

// DefaultTemplatePath 返回 opencode-remote spec 模板路径。
func DefaultTemplatePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "custom-agent-opencode-remote.json")
}

// templatePath 是 Create 读取模板的路径来源；测试可临时覆盖（见 create_test.go）。
var templatePath = DefaultTemplatePath

// SpecStatePath 返回给定 agent 的 spec 持久化路径（custom-agent-<id>.json）。
func SpecStatePath(registryID string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "custom-agent-"+registryID+".json")
}

// RenderSpec 读取模板，按驱动重写差异部分，返回新的 Spec。
//
// 替换清单（其余原样保留，确保通用外壳不漂移）：
//   - registryId / name / description / version
//   - 目标平台 args：-adapter 的值改成驱动 AdapterPath；末尾位置参数换成驱动 ACPArgs
//   - -env 白名单：并入驱动的认证 env 键（gateway-key）
//   - -set K=V：并入驱动的非密钥 Env；模型走 ModelEnv 时补 -set CODEBUDDY_MODEL=...
//   - env 块：写入认证 key + baseURL（来自 GatewayKey），以及驱动 Env
//   - archive / sha256：沿用模板（acp-remote tarball 不变）
func RenderSpec(template Spec, d Driver, authKey string) (Spec, error) {
	out := template
	out.RegistryID = d.RegistryID
	out.Name = d.DisplayName
	out.Description = d.Description
	if out.Version == "" {
		out.Version = "0.1.28"
	}
	if out.DistributionKind == "" {
		out.DistributionKind = "binary"
	}
	if out.Source == "" {
		out.Source = "custom"
	}
	out.SupportsMcp = d.MCPMode != MCPNone

	if out.Spec.Binary == nil || len(out.Spec.Binary) == 0 {
		return Spec{}, fmt.Errorf("模板 spec 没有 binary 目标，无法渲染")
	}
	// 只渲染模板里出现的平台（当前只有 linux-x86_64），不新增平台。
	platforms := make([]string, 0, len(out.Spec.Binary))
	for p := range out.Spec.Binary {
		platforms = append(platforms, p)
	}
	sort.Strings(platforms)
	for _, plat := range platforms {
		tgt := out.Spec.Binary[plat]
		tgt.Args = rewriteArgs(tgt.Args, d)
		tgt.Env = mergeEnv(tgt.Env, d, authKey)
		out.Spec.Binary[plat] = tgt
	}
	return out, nil
}

// rewriteArgs 把模板 args 里驱动相关部分替换掉，通用外壳保持原样。
//
// 模板约定（pi/claude/opencode/qoder 一致）：通用外壳以 `-fallback`（bool）收尾，
// 之后是 adapter 的位置参数。因此切开点明确：
//   - 外壳 = 到最后一个 `-fallback`（含）为止；其后的旧位置参数全部丢弃。
//   - 外壳里 "-adapter" 的值改成 d.AdapterPath。
//   - 外壳里 "-env" 的值改成驱动的认证 env 白名单（逗号分隔）。
//   - 外壳里的 "-set"（及其值）整段丢弃：那是模板 agent（opencode）专属的配置，
//     属于驱动差异，改由驱动自己的 -set 提供。
//   - 外壳里的 "-cwd"（及其值）：仅 d.DropCwd（pi）时丢弃，避免写死工作目录。
//   - 末尾追加驱动的 -set K=V（非密钥静态 env），再追加 ACPArgs；若首个 ACP 参数
//     以 '-' 开头，先补 "--"，让 acp-remote 的 flag 解析在此停止。
func rewriteArgs(args []string, d Driver) []string {
	cut := len(args)
	for i := len(args) - 1; i >= 0; i-- {
		if args[i] == "-fallback" {
			cut = i + 1
			break
		}
	}
	shell := args[:cut]

	out := make([]string, 0, len(shell)+len(d.ACPArgs)+2*len(d.Env)+4)
	sawEnv := false
	for i := 0; i < len(shell); i++ {
		a := shell[i]
		switch a {
		case "-adapter":
			out = append(out, a, d.AdapterPath)
			i++ // 跳过旧值
		case "-env":
			if wl := driverEnvWhitelist(d); wl != "" {
				out = append(out, a, wl)
				sawEnv = true
			}
			i++ // 跳过旧值（即使没写新值也不保留旧值）
		case "-set":
			// 丢弃模板专属的 -set 及其值。
			i++
		case "-cwd":
			// 仅 pi 丢弃：模板写死的工作目录会让 acp-remote 同步错目录，
			// cwd 必须由 acp_connect 的 workingDir 决定。其它驱动保持原样。
			if d.DropCwd {
				i++ // 丢弃值
				continue
			}
			out = append(out, a)
		default:
			out = append(out, a)
		}
	}
	// 2026-12-09 工具路由修复：远端 agent 禁止本地 adapter 回退。本地回退
	// 在 codeg 沙箱文件系统运行 adapter（无 /work、非租约 host），pi 的
	// bash 落点错误且证据不可信；无租约时应走延迟绑定排队而非沙箱运行。
	sawNoLocalFallback := false
	for _, a := range out {
		if a == "-no-local-fallback" {
			sawNoLocalFallback = true
			break
		}
	}
	if !sawNoLocalFallback {
		out = append(out, "-no-local-fallback")
	}
	// 模板没有 -env 时补上驱动的认证白名单：acp-remote 只转发 -env 列出的键，
	// 缺了它认证 key 永远到不了远端 adapter（opencode 模板正好没有 -env）。
	if !sawEnv {
		if wl := driverEnvWhitelist(d); wl != "" {
			out = append(out, "-env", wl)
		}
	}
	// 驱动的非密钥静态 env（-set，不进 argv 密钥）。
	for _, kv := range sortedSets(d) {
		out = append(out, "-set", kv)
	}
	// acp-remote 外壳参数（如 -config-dir/-config-manifest），必须在 ACP
	// 位置参数之前，否则会被 flag 解析当成 adapter 参数。
	out = append(out, d.ExtraArgs...)
	// 驱动的位置参数（放末尾）。
	if len(d.ACPArgs) > 0 {
		if strings.HasPrefix(d.ACPArgs[0], "-") {
			out = append(out, "--")
		}
		out = append(out, d.ACPArgs...)
	}
	return out
}

// sortedSets 返回驱动的非密钥 -set 键值（按 key 排序，保证渲染稳定）。
func sortedSets(d Driver) []string {
	if len(d.Env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(d.Env))
	for k := range d.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+d.Env[k])
	}
	return out
}

// driverEnvWhitelist 返回要从 acp-remote 本地环境转发到远端的变量名（逗号分隔）。
// 只含认证相关的键；密钥本身由 acp-remote 写进远端 0600 env 文件，不进 argv。
func driverEnvWhitelist(d Driver) string {
	seen := map[string]bool{}
	var keys []string
	add := func(k string) {
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		keys = append(keys, k)
	}
	if d.Auth.Kind == AuthGatewayKey {
		add(d.Auth.EnvKey)
		for _, k := range d.Auth.ExtraKeyEnvs {
			add(k)
		}
		add(d.Auth.BaseURLEnv)
	}
	// MEM-1 声明通道：派发侧的 est_mb / lane 声明经这两个 env 转发到远端。
	add("BRIDGE_EST_MB")
	add("BRIDGE_LANE")
	return strings.Join(keys, ",")
}

// mergeEnv 合并模板 env 块与驱动的认证/env 差异。
func mergeEnv(base map[string]string, d Driver, authKey string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	// 驱动固定 env（如 CODEBUDDY_CONFIG_DIR）。
	for k, v := range d.Env {
		out[k] = v
	}
	// 认证（gateway-key）：写 key 与 baseURL。
	if d.Auth.Kind == AuthGatewayKey {
		if authKey != "" {
			if d.Auth.EnvKey != "" {
				out[d.Auth.EnvKey] = authKey
			}
			for _, k := range d.Auth.ExtraKeyEnvs {
				if k != "" {
					out[k] = authKey
				}
			}
		}
		if d.Auth.BaseURLEnv != "" && d.Auth.BaseURL != "" {
			out[d.Auth.BaseURLEnv] = d.Auth.BaseURL
		}
	}
	// 模型走 env 时补上。
	if d.ModelConfig.Kind == ModelEnv && d.ModelConfig.EnvKey != "" && d.ModelConfig.Model != "" {
		out[d.ModelConfig.EnvKey] = d.ModelConfig.Model
	}
	// 不预设 GOMEMLIMIT/线程池等资源帽；保留模板/驱动显式 env。
	return out
}

// LoadSpec 读取并解析一个 spec 文件。
func LoadSpec(path string) (Spec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, err
	}
	var s Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return Spec{}, fmt.Errorf("解析 spec %s: %w", path, err)
	}
	return s, nil
}

// SaveSpec 原子写 spec 文件（0600）。spec 含密钥，权限必须收紧。
func SaveSpec(path string, s Spec) error {
	raw, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".spec-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
