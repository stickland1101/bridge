// Package agents 实现「remote agent 驱动 + 自动创建流水线」的通用骨架。
//
// 设计来源：docs/remote-agent-multi-hotload-design-20261126.md 第三节。
// 热装载/卸载机制本身与 agent 无关（acp_save_custom_agent / acp_delete_custom_agent），
// 兼容性差异（ACP 形态、安装方式、认证、模型配置、权限模式、MCP 接法）全部收敛到
// 每个 agent 的一条 Driver 记录里。加一个 agent = 加一条驱动记录 + 走同一条流水线，
// 而不是 if-else 堆。
//
// 本包只负责驱动注册表、manifest / ops / status 的磁盘 schema、安装 / 渲染 spec /
// 冒烟这些可复用的原语，以及 create 流水线的骨架。load/unload/status/reconcile
// 这些通用层命令由另一条线实现，本包只提供它们需要的类型与接线点。
package agents

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// ConfigFile 描述一个远端配置文件：内容由 Render/Template 生成，写入前 Validate。
type ConfigFile struct {
	// RemotePath 是远端绝对路径；支持前导 ~（按执行端 HOME 展开）。
	RemotePath string
	// LocalName 是控制面 ~/.local/state/bridge/agent-configs/<id>/ 下的文件名。
	LocalName string
	// Format: json | jsonc | toml | yaml | text
	Format string
	// Mode: 默认 0600。
	Mode string
	// Validate 在写入前校验内容；错误只含 key 路径，不含值。
	Validate func([]byte) error
	// Render 可基于 auth/model 生成内容；nil 表示用静态 Template。
	Render func(auth AuthMaterial, d Driver) ([]byte, error)
	// Template 是静态模板（非密钥）。
	Template string
}

// Probe 是会话前的功能探针：在远端执行 Argv，要求退出码 0 且 ExpectAll 全命中。
type Probe struct {
	// Argv 在远端执行；空表示不做功能探针。
	Argv []string
	// ExpectAll 是必须全部出现的子串（大小写敏感）；空表示只看退出码。
	ExpectAll []string
	// Timeout 默认 30s。
	Timeout time.Duration
}

// ACP 形态。决定 ACP 进程是 agent 本身还是适配器。
const (
	ACPKindNative  = "native"  // agent 自带 --acp / acp 子命令
	ACPKindAdapter = "adapter" // 需要官方 ACP 适配器包
	ACPKindBridge  = "bridge"  // 经 bridge 自家 acp-remote 代理
)

// 安装来源。
const (
	InstallNPM      = "npm"      // npm 包装到隔离前缀
	InstallRelease  = "release"  // 发布包直下 + sha 校验
	InstallExternal = "external" // 厂商安装器自装，只查找不安装
)

// 认证方式。
const (
	// AuthGatewayKey：agent 接受自定义 OpenAI 兼容 endpoint，注入网关 baseURL + key。
	AuthGatewayKey = "gateway-key"
	// AuthCredentialStoreCopy：复制已有登录态（如 opencode.db 的行）。
	AuthCredentialStoreCopy = "credential-store-copy"
	// AuthAPIKeyEnv：只写一个 API key 环境变量，走厂商后端。
	AuthAPIKeyEnv = "api-key-env"
	// AuthOAuthInteractive：浏览器 OAuth，无法 headless——create 必须干净失败。
	AuthOAuthInteractive = "oauth-interactive"
)

// 默认模型设置方式。
const (
	ModelEnv    = "env"       // 走环境变量（如 CODEBUDDY_MODEL）
	ModelConfig = "config"    // 写配置文件
	ModelSetACP = "set_model" // ACP set_model 协议调用
)

// MCP 接法。
const (
	MCPWrapper           = "wrapper"            // -mcp-wrapper codeg-mcp 客户端
	MCPNativePassthrough = "native-passthrough" // ACP mcpServers 透传
	MCPNone              = "none"               // 不接受 MCP
)

// InstallSpec 描述 adapter 的安装来源与落点。
type InstallSpec struct {
	Kind    string // InstallNPM | InstallRelease | InstallExternal
	Package string // npm 包名，如 @tencent-ai/codebuddy-code
	Pin     string // 版本 pin（npm 固定版本 / release 版本号）
	Bin     string // 相对安装前缀的可执行文件路径，如 node_modules/.bin/codebuddy
	URL     string // release 直下地址
	SHA256  string // release tarball 校验
	Note    string // 人类可读备注（安装器名称等）
}

// ModelSpec 描述默认模型怎么设。
type ModelSpec struct {
	Kind   string // ModelEnv | ModelConfig | ModelSetACP
	Model  string // 默认模型 id
	EnvKey string // Kind=env 时用的环境变量名
	Note   string
}

// AuthSpec 描述认证方式与前置条件。
type AuthSpec struct {
	Kind string // AuthGatewayKey | ...
	// EnvKey 是 agent 读取 API key 的环境变量名（gateway-key / api-key-env）。
	EnvKey string
	// BaseURLEnv 是 agent 读取自定义 endpoint 的环境变量名（gateway-key）。
	BaseURLEnv string
	// BaseURL 是网关 OpenAI 兼容入口（gateway-key）。
	BaseURL string
	// GatewayEnvFile 是本机存放网关 key 的 0600 文件（gateway-key 的来源）。
	GatewayEnvFile string
	// GatewayKeyVar 是 GatewayEnvFile 里承载 key 的变量名。
	GatewayKeyVar string
	// ExtraKeyEnvs 是需要写入同一个网关 key 的额外环境变量名。
	// 例如 codex 同时读 CODEX_GPTLOAD_API_KEY（config.toml 的 env_key）和
	// CODEX_API_KEY（ACP authenticate 的 api-key）。仅 gateway-key 类生效。
	ExtraKeyEnvs []string
	// Note 写清前置条件，create 失败时原样报给用户。
	Note string
}

// Driver 是一个 remote agent 的全部兼容性差异。
type Driver struct {
	RegistryID  string // 如 codebuddy-remote
	DisplayName string
	Description string
	ACPKind     string            // native | adapter | bridge
	Install     InstallSpec       // 安装来源与落点
	NeedsNode   string            // 如 ">=18.20.0"，空表示不需要 Node
	AdapterPath string            // 远端落点，如 /work/codebuddy
	ACPArgs     []string          // 末尾传给 adapter 的参数（位置参数放末尾）
	Env         map[string]string // 额外下发的环境变量（非密钥）
	ModelConfig ModelSpec         // 默认模型怎么设
	Auth        AuthSpec          // 认证方式与前条件
	// Configs 是远端配置文件（providers.json / config.toml / settings.json 等）。
	Configs []ConfigFile
	// ExtraArgs 是 acp-remote 外壳参数（如 -config-dir/-config-manifest），
	// 放在 -fallback 与驱动 -set 之后、ACP 位置参数之前。
	ExtraArgs []string
	// DropCwd 让 rewriteArgs 丢弃模板外壳里的 -cwd 及其值（仅 pi 置位）。
	// 2026-11-24 事故：pi-remote spec 写死 -cwd /home/collin/bridge，
	// acp-remote 按它同步，会话真正的工作区反而没推。cwd 只应由
	// acp_connect 的 workingDir 决定，见 docs/acp-remote-sync-cwd-fix.md。
	DropCwd bool
	// Probe 是会话前的远端功能探针。
	Probe       Probe
	BypassProbe string // 如何探测权限模式（文档化）
	MCPMode     string // wrapper | native-passthrough | none
	// SmokeAuth 是本地冒烟在 initialize 之后要调用的 ACP authenticate methodId
	// （如 codex 的 "api-key"）。空表示不调用 authenticate。
	SmokeAuth string
	// SmokeEnv 是仅本地冒烟使用的额外环境变量（非密钥），在驱动 Env 之后覆盖。
	// 用于把远端路径类变量（如 CODEX_HOME=/work/.codex）改指到控制面可用的
	// 目录；值支持前导 ~ 展开。
	SmokeEnv   map[string]string
	HistoryDir string // agent 历史目录（如 ~/.codebuddy/projects/）
	SmokeTest  string // 冒烟任务描述
	// Resident 是 manifest 默认常驻标记（create 默认 false=按需）。
	Resident bool
}

var (
	driversMu sync.RWMutex
	drivers   = map[string]Driver{}
)

// Register 登记一条驱动。重复登记覆盖并 panic 前值不同视为编程错误。
func Register(d Driver) {
	if d.RegistryID == "" {
		panic("agents: driver 缺少 RegistryID")
	}
	driversMu.Lock()
	defer driversMu.Unlock()
	if prev, ok := drivers[d.RegistryID]; ok && prev.Install.Package != d.Install.Package {
		panic(fmt.Sprintf("agents: 重复登记驱动 %q 且安装来源冲突", d.RegistryID))
	}
	drivers[d.RegistryID] = d
}

// Get 按 id 取驱动。
func Get(id string) (Driver, bool) {
	driversMu.RLock()
	defer driversMu.RUnlock()
	d, ok := drivers[id]
	return d, ok
}

// MustGet 与 Get 相同，但缺失时返回错误（便于流水线早失败）。
func MustGet(id string) (Driver, error) {
	d, ok := Get(id)
	if !ok {
		return Driver{}, fmt.Errorf("未知 agent 驱动 %q（可用：%s）", id, IDs())
	}
	return d, nil
}

// All 返回全部驱动，按 RegistryID 稳定排序。
func All() []Driver {
	driversMu.RLock()
	defer driversMu.RUnlock()
	out := make([]Driver, 0, len(drivers))
	for _, d := range drivers {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RegistryID < out[j].RegistryID })
	return out
}

// IDs 返回全部驱动 id（逗号分隔），用于错误信息。
func IDs() string {
	all := All()
	ids := make([]string, len(all))
	for i, d := range all {
		ids[i] = d.RegistryID
	}
	sort.Strings(ids)
	s := ""
	for i, id := range ids {
		if i > 0 {
			s += ", "
		}
		s += id
	}
	return s
}
