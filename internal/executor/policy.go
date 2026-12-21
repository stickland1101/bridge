// Package executor 把「某个临时/常驻运行时接成 bridge 执行端」这件事收成一个
// 契约：外部（如 colab-lab）只交一份 policy JSON，说清自己有什么；bridge 负责
// 端口、backends.json、sched.json、relay 参数这些控制面的家务。
//
// 为什么要有这层：
//   - 之前接一个 Colab runtime 要同时改 backends.json（url/token_file/kind）、
//     sched.json（colab 段的一堆阈值）、再手写一条 relay 命令行，三处必须一致；
//   - 谁来写这三处的信息其实只有执行端自己知道（隧道地址、roots、会话上限、
//     token 文件、租约文件），控制面这边全是推导出来的；
//   - 于是漂移必然发生：relay 用了旧 token、backends.json 指向被占用的端口、
//     sched.json 的 reserve_slots 和实际槽位对不上。
//
// 现在的分工：
//
//	colab-lab    写 ~/.config/bridge/executors/colab.json（唯一策略）
//	bridge       bridge executor apply  → 同步 backends.json / sched.json
//	             bridge executor relay   → 用策略里的参数起 relay（token 实时读）
//
// 策略里只允许出现"执行端自己知道的事实"和少量明确让渡给运维的旋钮
// （priority / max_concurrent / sched 覆盖）；端口是 bridge 的领地，只在这里
// 校验冲突，不做二次分配。
package executor

import (
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Kind 取值。
//
// 策略 v2（plug-runtime 随接随用）：运行时分 resident（常驻，无租约）与
// leased（带租约 TTL）两类。leased 的具体池仍用 colab/kaggle/modelscope
// 三个既有值（与 sched/relay 组 B 共用同一套准入），新增 generic 值
// "leased" 表示"带租约但池由 provider 指明"。空 kind 是 legacy agent：
// 视为 resident 且走默认 register 路径（零回归，见 RegisterPath）。
//
// colab / kaggle / modelscope / leased 同属 leased-runtime（有租约 TTL 的
// 临时运行时），共享租约准入与池化调度语义，差异只在各自的 sched 段与默认端口。
const (
	KindPlain      = ""           // 常驻执行端（agent 这类，legacy 无 kind）
	KindResident   = "resident"   // 常驻型 provider（无租约服务器/厂商 VM）
	KindLeased     = "leased"     // 通用带租约型（具体池看 provider）
	KindColab      = "colab"      // 有租约 TTL 的临时运行时（Google Colab）
	KindKaggle     = "kaggle"     // 有租约 TTL 的临时运行时（Kaggle）
	KindModelScope = "modelscope" // 有租约 TTL 的临时运行时（魔搭 ModelScope）
)

// Bootstrap profile 取值（随接随用的 bootstrap 包渲染口径）。
const (
	BootstrapVMSystemd      = "vm-systemd"
	BootstrapKernelBlocking = "kernel-blocking"
	BootstrapDocker         = "docker"
	// BootstrapWindows 是原生 Windows 云桌面（无 WSL2/Docker）：
	// PowerShell 安装器 + 计划任务自启，serve 只做出站 WSS。
	BootstrapWindows = "windows"
)

// Bootstrap 是随接随用的启动包声明：执行端如何被拉起、装什么版本。
// 全部可选；缺失时按 vm-systemd 渲染默认包（见 onboard.go）。
type Bootstrap struct {
	Profile           string `json:"profile,omitempty"`            // vm-systemd | kernel-blocking | docker | windows
	PiVersion         string `json:"pi_version,omitempty"`         // 期望的 pi 版本（安装清单用）
	ArtifactsManifest string `json:"artifacts_manifest,omitempty"` // artifacts 清单路径/地址（安装列表用）
}

// OnboardMeta 是 onboard 时的人工/机器元数据（可选，不参与调度）。
type OnboardMeta struct {
	Provisioner string `json:"provisioner,omitempty"` // 谁/什么系统创建了这台执行端
	InstanceID  string `json:"instance_id,omitempty"` // 厂商侧实例 id
}

// DefaultPorts 是各类执行端的默认本地端口：控制面这一侧的 relay 后端端口，
// 以及执行端注册用的 relay 监听端口。两台不同机器上的同一类执行端会冲突，
// 所以一旦同机接第二个，必须在策略里显式写 listen。
const (
	DefaultColabBackendPort = 19002
	DefaultColabRelayPort   = 18881
	DefaultPlainBackendPort = 19001
	DefaultPlainRelayPort   = 18880
	// DefaultColabProxyPort 是热轮转稳定入口代理 colab_proxy 的监听端口。
	// backends.json 的 colab.url 指向它，而不是直连 relay 的 19002。
	DefaultColabProxyPort = 19000
	// DefaultLeasedRelayPort 是 leased-runtime 组 B（kaggle/modelscope）的
	// 注册入口：与 Colab 组 A（18881）并存，一条隧道一组后端。
	DefaultLeasedRelayPort = 18882
	// DefaultKaggleBackendPort / DefaultModelScopeBackendPort 是组 B 内各类
	// 执行端的默认本地转发口（避开 colab 组 A 的 19002–19005 与 plain 的 19001）。
	DefaultKaggleBackendPort     = 19006
	DefaultModelScopeBackendPort = 19007
)

// Policy 是一份执行端接入策略。
//
// 它只描述执行端的事实与让渡给运维的旋钮，不描述 bridge 的内部实现：
// 没有 backends.json 字段名、没有 sched.json 段名、没有 relay 命令行。
type Policy struct {
	Version int    `json:"version"`
	Name    string `json:"name"`           // 执行端名，也是 backends.json 里的 name
	Kind    string `json:"kind,omitempty"` // 空/resident=常驻；leased/colab/kaggle/modelscope=带租约 TTL
	// Provider 是厂商/供应商名（如 prized、kaggle）。非空时 register 路径
	// 按 provider 推导为 register-<provider>；空走默认 register（legacy）。
	Provider string `json:"provider,omitempty"`
	// Bootstrap 是随接随用启动包声明（可选）。
	Bootstrap Bootstrap `json:"bootstrap,omitempty"`
	// Onboard 是 onboard 元数据（可选）。Provisioner/InstanceID 是同一组
	// 元数据的顶层兼容写法：normalize 时与 Onboard 互相同步，两处可任写。
	Onboard     OnboardMeta `json:"onboard,omitempty"`
	Provisioner string      `json:"provisioner,omitempty"`
	InstanceID  string      `json:"instance_id,omitempty"`
	// Region/Size 是状态 schema 的可选展示字段（厂商侧区域/规格），不参与调度。
	Region string `json:"region,omitempty"`
	Size   string `json:"size,omitempty"`

	// Tunnel 是执行端自己要连的注册地址（wss://relay/v1/tunnel/register）。
	// bridge 只用它做校验与展示：真正拨号的是执行端，不是控制面。
	Tunnel string `json:"tunnel,omitempty"`
	// TokenFile 是执行端与控制面共享的 HMAC 密钥文件；必须由执行端侧写入。
	TokenFile string `json:"token_file"`
	// LeaseFile 是执行端/其管理面发布的租约元数据（只有 colab 这类有 TTL 的需要）。
	LeaseFile string `json:"lease_file,omitempty"`
	// Roots 是执行端允许访问的根目录，仅用于校验与展示。
	Roots []string `json:"roots,omitempty"`
	// Sessions 声明执行端的会话能力；max 必须与执行端 -max-sessions 一致。
	Sessions Sessions `json:"sessions,omitempty"`
	// PathMap 是控制面路径 → 执行端路径的映射（写进 backends.json）。
	PathMap map[string]string `json:"path_map,omitempty"`

	// Priority / MaxConcurrent / Agents 是明确让渡给运维的准入旋钮。
	Priority      int      `json:"priority,omitempty"`
	MaxConcurrent int      `json:"max_concurrent,omitempty"`
	Agents        []string `json:"agents,omitempty"`
	// Tier 是执行端档位（T1..T4），供广义成本派发（P3-H2，影子模式）折算
	// tier_weight。可选字段：缺失/未知一律按 1.0 处理（向后兼容旧文件）。
	Tier string `json:"tier,omitempty"`

	// Listen 是控制面本机端口。留空按 Kind 取默认值。
	Listen Listen `json:"listen,omitempty"`
	// ProxyPort 是 colab_proxy 稳定入口代理的端口（默认 19000，见
	// DefaultColabProxyPort）。>0 时 apply 把 backends.json 的 url 写成
	// 代理地址，直连地址留在 fallback_url 里（代理挂了 client 改拨直连）。
	// 0 表示不走代理（旧行为）。只对 kind=colab 生效。
	ProxyPort int `json:"proxy_port,omitempty"`
	// Sched 是调度策略覆盖（合并进 sched.json 对应段）。只有 leased-runtime
	// （colab/kaggle/modelscope）有对应段，其它 Kind 写了会被 apply 拒绝：
	// 宁可不生效，也不要写进一个没人读的地方。
	Sched map[string]any `json:"sched,omitempty"`

	// SourceDir 是这份策略从哪个目录读出来的（不写进文件）。
	// relay 用它做热加载：-policy-dir 指向它，就不用把后端名固化进命令行。
	SourceDir string `json:"-"`
}

// Sessions 是执行端的会话容量声明。
type Sessions struct {
	Max  int    `json:"max,omitempty"`
	Idle string `json:"idle,omitempty"`
}

// Listen 是控制面本机的端口分配。
type Listen struct {
	// Backend 是 relay 暴露后端给 shim/dash 的端口（backends.json 的 url 指向它）。
	Backend int `json:"backend,omitempty"`
	// Relay 是执行端注册的监听端口（serve -connect 里那个端口）。
	Relay int `json:"relay,omitempty"`
}

// BackendURL 返回直连 relay 后端端口的 url（不走代理时的 backends.json url）。
func (p Policy) BackendURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", p.Listen.Backend)
}

// ProxyURL 返回稳定入口代理地址（colab_proxy）：backends.json 的 colab.url
// 指向它而不是直连 relay 端口，租约轮转时新连接由代理按控制文件切到
// active/warm，不用改 bridge 配置。ProxyPort 为 0 时返回 ""（不走代理）。
func (p Policy) ProxyURL() string {
	if p.ProxyPort <= 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", p.ProxyPort)
}

// EffectiveBackendURL 是 backends.json 里实际要写的 url：有代理走代理，
// 否则直连 relay 后端端口。
func (p Policy) EffectiveBackendURL() string {
	if u := p.ProxyURL(); u != "" {
		return u
	}
	return p.BackendURL()
}

// RelayBackendArg 返回 relay 的 -backend 参数值（name=127.0.0.1:port）。
func (p Policy) RelayBackendArg() string {
	return fmt.Sprintf("%s=127.0.0.1:%d", p.Name, p.Listen.Backend)
}

// RelayListen 返回 relay 的 -listen 参数值。
func (p Policy) RelayListen() string {
	return fmt.Sprintf("127.0.0.1:%d", p.Listen.Relay)
}

// RelayArgs 返回启动该执行端 relay 所需的参数（不含程序名）。
//
// 关键点：密钥用 -token-file 而不是 -token-env。环境变量在进程启动时冻结，
// 租约重建轮换 token 后就永远验不过；文件源每轮验签前重读，自然跟住轮换。
func (p Policy) RelayArgs() []string {
	return []string{
		"relay",
		"-listen", p.RelayListen(),
		"-backend", p.RelayBackendArg(),
		"-token-file", p.TokenFile,
	}
}

// RelayGroup 返回与 relayPort 共用同一条隧道入口的全部执行端，按转发端口排序。
//
// 一个 relay 进程可以挂多个 backend：多账号场景下每个账号一个执行端，
// 它们共用同一个 register 端口（同一 hostname），只是 -backend name=port 不同。
// 所以“relay 端口与别人相同”不是冲突，反而是常态。
func RelayGroup(pols []Policy, relayPort int) []Policy {
	group := make([]Policy, 0, len(pols))
	for _, p := range pols {
		if p.Listen.Relay == relayPort {
			group = append(group, p)
		}
	}
	sort.Slice(group, func(i, j int) bool {
		if group[i].Listen.Backend != group[j].Listen.Backend {
			return group[i].Listen.Backend < group[j].Listen.Backend
		}
		return group[i].Name < group[j].Name
	})
	return group
}

// RelayPorts 返回策略集里出现的 relay 监听端口（升序）。
func RelayPorts(pols []Policy) []int {
	seen := map[int]bool{}
	ports := make([]int, 0, len(pols))
	for _, p := range pols {
		if p.Listen.Relay == 0 || seen[p.Listen.Relay] {
			continue
		}
		seen[p.Listen.Relay] = true
		ports = append(ports, p.Listen.Relay)
	}
	sort.Ints(ports)
	return ports
}

// RelayArgsFor 返回一个 relay 进程的完整参数。
//
// 首选 -policy-dir：relay 每次注册前重扫策略目录，新加的执行端立刻能挂上，
// 已经跑着的会话不受影响（不需要重启 relay，也就不会把在线会话掐断）。
// 只有策略来源未知（直接构造的 Policy，测试/内部调用）才退回静态 -backend 列表。
func RelayArgsFor(group []Policy) ([]string, error) {
	if len(group) == 0 {
		return nil, fmt.Errorf("空 relay 组")
	}
	tokenFile := group[0].TokenFile
	sharedToken := true
	args := []string{"relay", "-listen", group[0].RelayListen()}
	for _, p := range group {
		if p.Listen.Relay != group[0].Listen.Relay {
			return nil, fmt.Errorf("relay 组内监听端口不一致：%d / %d", group[0].Listen.Relay, p.Listen.Relay)
		}
		if p.TokenFile != tokenFile {
			// 2026-12-14 起 relay 支持按注册名取 token（-token-policy），
			// 同组可以每台设备一把钥匙；只有静态 -backend 列表（没有
			// -policy-dir 可查）才必须共用。
			sharedToken = false
		}
		if group[0].SourceDir != "" {
			continue // 静态列表退化成参数里的 -policy-dir
		}
		args = append(args, "-backend", p.RelayBackendArg())
	}
	if dir := group[0].SourceDir; dir != "" {
		args = append(args, "-policy-dir", dir,
			"-policy-relay-port", strconv.Itoa(group[0].Listen.Relay))
	}
	// provider 推导出的 register-<provider> 别名路径一并带上；组内全是
	// legacy（无 provider）时不加该参数，命令行逐字不变。
	if paths := RegisterPathsFor(group); len(paths) > 0 {
		args = append(args, "-register-paths", strings.Join(paths, ","))
	}
	if sharedToken {
		args = append(args, "-token-file", tokenFile)
	} else if group[0].SourceDir != "" {
		args = append(args, "-token-policy")
	} else {
		return nil, fmt.Errorf("relay 组 %d 内 token_file 不一致且没有 -policy-dir：无法按名取密钥",
			group[0].Listen.Relay)
	}
	return args, nil
}

// RegisterPathsFor 返回一组策略里非默认的 register 路径（去重、升序）。
func RegisterPathsFor(group []Policy) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range group {
		rp := p.RegisterPath()
		if rp == DefaultRegisterPath || seen[rp] {
			continue
		}
		seen[rp] = true
		out = append(out, rp)
	}
	sort.Strings(out)
	return out
}

// ColabRelayBackend 是热轮转里一个账号的 relay 后端：账号 slug → relay
// 后端名/端口。与 colab-lab harness/rotation_controller.py 的
// DEFAULT_BACKENDS 是同一张表，两边改动要同步。
// 部署时每个后端对应 executors 目录里一份策略文件（name=colab-a…d，
// listen.backend=19002…19005，同一 relay 18881 + 同一 token_file）；
// 运行中的 `bridge executor relay -all` 经 -policy-dir 热加载挂上它们，
// 不用重启 relay，现有会话不受影响。
type ColabRelayBackend struct {
	Account string
	Name    string
	Port    int
}

var ColabRelayBackends = []ColabRelayBackend{
	{Account: "primary", Name: "colab-a", Port: 19002},
	{Account: "cozzy1141", Name: "colab-b", Port: 19003},
	{Account: "cozzy1147", Name: "colab-c", Port: 19004},
	{Account: "cozzy1149", Name: "colab-d", Port: 19005},
}

// ColabRelayBackendArgs 返回热轮转 relay 的静态 -backend 参数
// （每项两项：-backend name=127.0.0.1:port）：relay 必须同时挂
// colab-a/b/c/d 四个后端，warm  standby 才成立；cozzy1149 的 colab-d
// 是第四个后端，代理的 --upstream 也要相应加上它（见 colab-lab
// harness/colab-proxy-keepalive.sh，目前只到 colab-c）。
func ColabRelayBackendArgs() []string {
	args := make([]string, 0, len(ColabRelayBackends)*2)
	for _, b := range ColabRelayBackends {
		args = append(args, "-backend", fmt.Sprintf("%s=127.0.0.1:%d", b.Name, b.Port))
	}
	return args
}

// IsLeasedRuntime 报告是否是带租约 TTL 的临时运行时
// （colab/kaggle/modelscope 及 generic leased）。
// 通用调度用它与 colab 专用判定区分：租约池准入、租约徽章、溢出层排位等
// 对所有 leased-runtime 一致；代理/热轮转/后端表仍只属于 Colab（见 IsColab）。
func (p Policy) IsLeasedRuntime() bool {
	switch p.Kind {
	case KindColab, KindKaggle, KindModelScope, KindLeased:
		return true
	}
	return false
}

// IsResidentRuntime 报告是否是常驻型（无租约）：kind=resident 或 legacy
// 空 kind。legacy agent（无 kind）按契约视为 resident。
func (p Policy) IsResidentRuntime() bool { return !p.IsLeasedRuntime() }

// RuntimeCategory 返回 "resident" | "leased" 两分法类别（展示/契约用）。
func (p Policy) RuntimeCategory() string {
	if p.IsLeasedRuntime() {
		return "leased"
	}
	return "resident"
}

// IsColab 报告是否是 Colab（热轮转、colab_proxy、ColabRelayBackends 专属）。
// generic leased 且 provider=colab 时也算 Colab（显式推导，不改变旧文件）。
func (p Policy) IsColab() bool {
	return p.Kind == KindColab || (p.Kind == KindLeased && strings.EqualFold(p.Provider, KindColab))
}

// SchedSection 返回该 kind 在 sched.json 里的策略段名（colab/kaggle/modelscope）。
// generic leased 按 provider 指明的池选段，provider 不是具体池时回落 colab 段
// （与 sched.Policy.LeasedRuntime 的未知回落一致）。
func (p Policy) SchedSection() string {
	if p.Kind == KindLeased {
		switch strings.ToLower(strings.TrimSpace(p.Provider)) {
		case KindKaggle:
			return KindKaggle
		case KindModelScope:
			return KindModelScope
		}
		return KindColab
	}
	switch p.Kind {
	case KindKaggle:
		return KindKaggle
	case KindModelScope:
		return KindModelScope
	default:
		return KindColab
	}
}

// DefaultRegisterPath 是 legacy 的默认注册路径。
const DefaultRegisterPath = "/v1/tunnel/register"

var providerRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// SanitizeProvider 把 provider 归一化（小写、去空白）；非法字符替换为 -。
// 只用于推导路径时兜底清洗，Validate 仍按 providerRe 严格拒绝非法值。
func SanitizeProvider(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// RegisterPathForProvider 按 provider 推导注册路径：非空 →
// /v1/tunnel/register-<provider>；空 → 默认 /v1/tunnel/register（legacy）。
func RegisterPathForProvider(provider string) string {
	p := SanitizeProvider(provider)
	if p == "" {
		return DefaultRegisterPath
	}
	return DefaultRegisterPath + "-" + p
}

// RegisterPath 返回这份策略的注册路径（按 provider 推导）。
// legacy agent 无 provider → 默认路径，逐字不变。
func (p Policy) RegisterPath() string { return RegisterPathForProvider(p.Provider) }

// EffectiveProvider 返回 provider；为空时对具体 leased kind 回落 kind 本身
// （仅展示用，RegisterPath 只认显式 provider 以保 legacy 零回归）。
func (p Policy) EffectiveProvider() string {
	if p.Provider != "" {
		return p.Provider
	}
	switch p.Kind {
	case KindColab, KindKaggle, KindModelScope:
		return p.Kind
	}
	return ""
}

// defaultBackendPort 按 kind 返回默认本地转发口。
func defaultBackendPort(kind string) int {
	switch kind {
	case KindColab:
		return DefaultColabBackendPort
	case KindKaggle:
		return DefaultKaggleBackendPort
	case KindModelScope:
		return DefaultModelScopeBackendPort
	}
	return DefaultPlainBackendPort
}

// defaultRelayPort 按 kind 返回默认注册入口：Colab 走组 A（18881），
// kaggle/modelscope/generic leased 走组 B（18882），常驻走 18880。
func defaultRelayPort(kind string) int {
	switch kind {
	case KindColab:
		return DefaultColabRelayPort
	case KindKaggle, KindModelScope, KindLeased:
		return DefaultLeasedRelayPort
	}
	return DefaultPlainRelayPort
}

// DefaultDir 返回策略目录（BRIDGE_EXECUTORS 可覆盖）。
func DefaultDir() string {
	if v := os.Getenv("BRIDGE_EXECUTORS"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/executors"
	}
	return filepath.Join(home, ".config", "bridge", "executors")
}

// Load 读取一份策略文件并补默认值。返回的策略已经过校验。
func Load(path string) (Policy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, err
	}
	var p Policy
	if err := json.Unmarshal(raw, &p); err != nil {
		return Policy{}, fmt.Errorf("%s: %w", path, err)
	}
	if p.Name == "" {
		p.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	p.normalize()
	if err := p.Validate(); err != nil {
		return Policy{}, fmt.Errorf("%s: %w", path, err)
	}
	p.SourceDir = filepath.Dir(path)
	return p, nil
}

// LoadDir 读取目录下全部 *.json 策略，按名字排序（apply 输出稳定）。
func LoadDir(dir string) ([]Policy, error) {
	// 绝对路径：SourceDir 会被 relay 写进命令行，relay 的工作目录未必和这里一样。
	if abs, aerr := filepath.Abs(expandHome(dir)); aerr == nil {
		dir = abs
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Policy
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if strings.HasPrefix(e.Name(), ".") || strings.Contains(e.Name(), ".bak") {
			continue
		}
		p, err := Load(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (p *Policy) normalize() {
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	p.Provider = strings.ToLower(strings.TrimSpace(p.Provider))
	p.Bootstrap.Profile = strings.ToLower(strings.TrimSpace(p.Bootstrap.Profile))
	p.Bootstrap.PiVersion = strings.TrimSpace(p.Bootstrap.PiVersion)
	p.Region = strings.TrimSpace(p.Region)
	p.Size = strings.TrimSpace(p.Size)
	p.Bootstrap.ArtifactsManifest = strings.TrimSpace(p.Bootstrap.ArtifactsManifest)
	// onboard 元数据双写同步：Onboard 与顶层 Provisioner/InstanceID 任写其一。
	if p.Onboard.Provisioner == "" {
		p.Onboard.Provisioner = strings.TrimSpace(p.Provisioner)
	}
	if p.Onboard.InstanceID == "" {
		p.Onboard.InstanceID = strings.TrimSpace(p.InstanceID)
	}
	p.Provisioner = p.Onboard.Provisioner
	p.InstanceID = p.Onboard.InstanceID
	p.TokenFile = expandHome(p.TokenFile)
	p.LeaseFile = expandHome(p.LeaseFile)
	if p.Listen.Backend == 0 {
		// generic leased 且 provider 指明具体池时，用该池默认口（仅缺省兜底）。
		if p.Kind == KindLeased {
			p.Listen.Backend = defaultBackendPort(p.Provider)
		} else {
			p.Listen.Backend = defaultBackendPort(p.Kind)
		}
	}
	if p.Listen.Relay == 0 {
		p.Listen.Relay = defaultRelayPort(p.Kind)
	}
	if p.Priority == 0 {
		if p.IsLeasedRuntime() {
			p.Priority = 50 // 临时运行时是溢出层，排在常驻执行端之后
		} else {
			p.Priority = 10
		}
	}
	if p.MaxConcurrent < 0 {
		p.MaxConcurrent = 0
	}
	if len(p.Agents) == 0 {
		p.Agents = []string{"pi"}
	}
	// roots 清洗/去重：读旧策略时容忍尾斜杠与重复（清洗后相同），
	// 非法值保持原样交给 Validate 报错，不在 normalize 里静默吞掉。
	if cleaned, err := NormalizeRoots(p.Roots); err == nil {
		p.Roots = cleaned
	}
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Validate 检查策略自身是否自洽。跨策略/跨配置的冲突在 Apply 阶段检查。
func (p Policy) Validate() error { return p.validate(true) }

// validateShape 只查形状不查 token 内容（onboard dry-run 在 token 生成前用）。
// isAbsPath 同时接受宿主平台绝对路径和 Windows 盘符/UNC 路径。
// 控制面是 Linux，但可以为 Windows 执行端生成策略；这里不能只用
// filepath.IsAbs，否则 C:\work 在 Linux 上会被误判为相对路径。
func isAbsPath(p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0]
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	}
	return strings.HasPrefix(p, `\\`)
}

// maxRoots 是一台设备可挂载根目录的数量上限：足够灵活，又防止把
// 策略文件写成一份路径清单。
const maxRoots = 32

// dangerousUnixPrefixes 是禁止直接挂载的系统目录（含其下路径）：
// 把 /etc 一类交给执行端读写等于整机交出。/tmp、/work、/content、
// /opt 等工作区不在此列。
var dangerousUnixPrefixes = []string{"/etc", "/proc", "/sys", "/dev", "/root", "/boot"}

func isWindowsAbsPathForm(p string) bool {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0]
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	}
	return strings.HasPrefix(p, `\\`)
}

// CleanRoot 清洗单个挂载根：必须是绝对路径（POSIX /…、Windows 盘符
// C:\… 或 UNC \\server\share），不含 .. 段与控制字符，清洗后不落在
// 危险根上。返回清洗后的规范形式（去尾斜杠、折叠 // 与 ./ 段；
// Windows 形式统一为 \ 分隔）。
func CleanRoot(r string) (string, error) {
	r = strings.TrimSpace(r)
	if r == "" {
		return "", fmt.Errorf("roots 不能为空项")
	}
	if strings.ContainsAny(r, "\x00\r\n") {
		return "", fmt.Errorf("root %q 含控制字符", r)
	}
	// .. 段（/ 或 \ 分隔）在任何平台形式下都拒绝：清洗不猜测意图。
	for _, seg := range strings.FieldsFunc(r, func(c rune) bool { return c == '/' || c == '\\' }) {
		if seg == ".." {
			return "", fmt.Errorf("root %q 含 .. 段", r)
		}
	}
	if isWindowsAbsPathForm(r) {
		return cleanWindowsRoot(r)
	}
	if !strings.HasPrefix(r, "/") {
		return "", fmt.Errorf("root %q 非法：必须是绝对路径", r)
	}
	cleaned := path.Clean(r)
	if cleaned == "/" || cleaned == "/run" {
		return "", fmt.Errorf("root %q 是危险根（不允许整机/系统目录挂载）", r)
	}
	for _, d := range dangerousUnixPrefixes {
		if cleaned == d || strings.HasPrefix(cleaned, d+"/") {
			return "", fmt.Errorf("root %q 是危险根（%s 不可挂载）", r, d)
		}
	}
	return cleaned, nil
}

func cleanWindowsRoot(r string) (string, error) {
	unified := strings.ReplaceAll(r, "/", `\`)
	var head string
	var rest string
	if strings.HasPrefix(unified, `\\`) {
		rest = strings.TrimPrefix(unified, `\\`)
		head = `\\`
	} else {
		head = unified[:2] + `\` // 盘符根，如 C:\
		rest = unified[2:]
	}
	segs := make([]string, 0)
	for _, s := range strings.Split(rest, `\`) {
		if s == "" || s == "." {
			continue
		}
		segs = append(segs, s)
	}
	if head == `\\` {
		if len(segs) < 2 {
			return "", fmt.Errorf("root %q 非法：UNC 路径至少需要 \\\\server\\share", r)
		}
		return head + strings.Join(segs, `\`), nil
	}
	// 盘符根（C:\，无段）是整机挂载，拒绝；C:\Windows 与 System32 同理。
	// 注意 C:\Windows\Temp 是 Windows 执行端的默认根之一，只拒绝精确匹配。
	if len(segs) == 0 {
		return "", fmt.Errorf("root %q 是危险根（不允许盘符根挂载）", r)
	}
	if len(segs) == 1 && strings.EqualFold(segs[0], "Windows") ||
		len(segs) == 2 && strings.EqualFold(segs[0], "Windows") && strings.EqualFold(segs[1], "System32") {
		return "", fmt.Errorf("root %q 是危险根（系统目录不可挂载）", r)
	}
	return head + strings.Join(segs, `\`), nil
}

// NormalizeRoots 清洗并去重一组 roots（保序，清洗后相同视为重复），
// 任一项非法即整组拒绝。空输入返回空（调用方决定是否必填）。
func NormalizeRoots(roots []string) ([]string, error) {
	if len(roots) > maxRoots {
		return nil, fmt.Errorf("roots 过多（最多 %d）", maxRoots)
	}
	out := make([]string, 0, len(roots))
	seen := map[string]bool{}
	for _, r := range roots {
		cleaned, err := CleanRoot(r)
		if err != nil {
			return nil, err
		}
		key := cleaned
		if isWindowsAbsPathForm(cleaned) {
			key = strings.ToLower(cleaned)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, cleaned)
	}
	return out, nil
}

func (p Policy) validateShape() error { return p.validate(false) }

func (p Policy) validate(checkSecret bool) error {
	if !nameRe.MatchString(p.Name) {
		return fmt.Errorf("name %q 非法：只允许小写字母、数字、- 和 _，最长 32", p.Name)
	}
	switch p.Kind {
	case KindPlain, KindResident, KindLeased, KindColab, KindKaggle, KindModelScope:
	default:
		return fmt.Errorf("kind %q 不支持（空、resident、leased、colab、kaggle 或 modelscope）", p.Kind)
	}
	if p.Provider != "" && !providerRe.MatchString(strings.ToLower(p.Provider)) {
		return fmt.Errorf("provider %q 非法：只允许小写字母开头、字母/数字/-/_，最长 32", p.Provider)
	}
	switch p.Bootstrap.Profile {
	case "", BootstrapVMSystemd, BootstrapKernelBlocking, BootstrapDocker, BootstrapWindows:
	default:
		return fmt.Errorf("bootstrap.profile %q 不支持（vm-systemd、kernel-blocking、docker 或 windows）", p.Bootstrap.Profile)
	}
	if p.TokenFile == "" {
		return fmt.Errorf("token_file 必填：bridge 不接受没有密钥的执行端")
	}
	if checkSecret {
		if n := p.SecretLen(); n < 24 {
			return fmt.Errorf("token_file %s 不可用（读到 %d 字符，至少要 24）：先由执行端侧写入密钥", p.TokenFile, n)
		}
	}
	if p.Tunnel != "" && !strings.HasPrefix(p.Tunnel, "ws://") && !strings.HasPrefix(p.Tunnel, "wss://") {
		return fmt.Errorf("tunnel 必须是 ws:// 或 wss:// 地址，收到 %q", p.Tunnel)
	}
	if p.IsLeasedRuntime() && p.LeaseFile == "" {
		return fmt.Errorf("kind=%s 必须给 lease_file（否则调度器无法知道租约何时到期）", p.Kind)
	}
	if p.IsResidentRuntime() && p.LeaseFile != "" {
		return fmt.Errorf("kind=%q 是常驻型，禁止 lease_file（健康走 relay 探活，无租约门控）", p.Kind)
	}
	if p.ProxyPort != 0 {
		if !p.IsColab() {
			return fmt.Errorf("proxy_port 只对 kind=colab 生效（colab_proxy 是 Colab 热轮转的稳定入口）")
		}
		if p.ProxyPort < 1 || p.ProxyPort > 65535 {
			return fmt.Errorf("proxy_port %d 越界", p.ProxyPort)
		}
		if p.ProxyPort == p.Listen.Backend || p.ProxyPort == p.Listen.Relay {
			return fmt.Errorf("proxy_port %d 不能与 listen.backend/listen.relay 相同", p.ProxyPort)
		}
	}
	// 端口只在不同时为 0 的情况下比较：直接构造的 Policy（测试/内部调用）
	// 还没走 normalize，这里不应该因此报错。
	if p.Listen.Backend != 0 && p.Listen.Backend == p.Listen.Relay {
		return fmt.Errorf("listen.backend 与 listen.relay 不能相同（%d）", p.Listen.Backend)
	}
	for _, port := range []int{p.Listen.Backend, p.Listen.Relay} {
		if port == 0 {
			continue
		}
		if port < 1 || port > 65535 {
			return fmt.Errorf("端口 %d 越界", port)
		}
	}
	seenRoots := map[string]bool{}
	for _, r := range p.Roots {
		cleaned, err := CleanRoot(r)
		if err != nil {
			return fmt.Errorf("roots 非法：%w", err)
		}
		key := cleaned
		if isWindowsAbsPathForm(cleaned) {
			key = strings.ToLower(cleaned) // Windows 路径大小写不敏感
		}
		if seenRoots[key] {
			return fmt.Errorf("roots 重复（清洗后相同）：%q", r)
		}
		seenRoots[key] = true
	}
	for k, v := range p.PathMap {
		if !isAbsPath(k) || !isAbsPath(v) {
			return fmt.Errorf("path_map 两端都必须是绝对路径：%q -> %q", k, v)
		}
	}
	if len(p.Sched) > 0 && !p.IsLeasedRuntime() {
		return fmt.Errorf("sched 覆盖只对带租约运行时（colab/kaggle/modelscope）生效；普通执行端请改 sched.json 的通用段")
	}
	return nil
}

// SecretLen 返回 token_file 里的密钥长度（0 表示读不到）。
func (p Policy) SecretLen() int {
	raw, err := os.ReadFile(p.TokenFile)
	if err != nil {
		return 0
	}
	return len(strings.TrimSpace(string(raw)))
}

// passwdHome is the last-resort home resolver. It is a variable only so the
// regression test can model a container where the process uid has no passwd
// entry; production uses os/user's platform lookup.
var passwdHome = func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.HomeDir)
}

// homeDir resolves the current user's home without depending on a passwd
// entry that may be absent for the runtime uid.
//
// Order matters for containers: the relay runs as uid 1000 with HOME set by
// compose, while that uid may be absent from /etc/passwd. $HOME is the
// authoritative mount view; passwd is only a fallback when HOME is empty.
func homeDir() string {
	if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
		return home
	}
	if home := passwdHome(); home != "" {
		return home
	}
	if home, err := os.UserHomeDir(); err == nil {
		return strings.TrimSpace(home)
	}
	return ""
}

func expandHome(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !strings.HasPrefix(s, "~") {
		return s
	}
	home := homeDir()
	if home == "" {
		return s
	}
	if s == "~" {
		return home
	}
	if strings.HasPrefix(s, "~/") {
		return filepath.Join(home, s[2:])
	}
	return s
}
