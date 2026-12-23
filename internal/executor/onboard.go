package executor

// onboard/offboard 是「随接随用」的生命周期面：给一台常驻服务器（或一个
// 厂商账号），一条命令完成策略生成、token、relay 组、注册路由、bootstrap
// 包渲染与验证门清单；摘除时完成排空、迁移等待、注销与吊销。
//
// 边界（与既有 executor apply 一致）：
//   - onboard 只写控制面文件（token 文件、策略文件）并跑一次 Apply 派生
//     backends.json；nginx 片段与 relay 重启由运维/监管按清单执行，
//     本包只渲染、不改宿主 nginx；
//   - token 值永远不进日志/输出：生成后只报路径与权限；
//   - dry-run（Plan* 的纯函数）不触盘：只算计划与渲染文本。
//
// resident 是默认形态：无 lease_file、健康以 relay 探活为准。给了
// LeaseFile 时走同一入口生成 generic leased 策略（kind=leased，
// provider 指明池，例如 instabox）；租约准入复用 colab 策略段。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ProviderDefaultPorts 是 onboard 的已知厂商默认端口（先到先得，显式
// -backend-port/-relay-port 可覆盖）。只有验收过的 prized 在表内；其它
// provider 按占用情况从同一基址顺延分配（见 allocatePort）。
var ProviderDefaultPorts = map[string]struct{ Backend, Relay int }{
	"prized": {Backend: 19021, Relay: 18883},
}

// OnboardOptions 是 PlanOnboard 的入参。零值字段按 provider 兜底（prized
// 有验收口径，其它 provider 用通用默认）。
type OnboardOptions struct {
	Provider string
	Name     string

	// BackendPort/RelayPort 为 0 时按 ProviderDefaultPorts 或顺延分配。
	BackendPort int
	RelayPort   int

	// TokenFile 为空时默认 ~/.config/bridge/<name>.token。
	TokenFile string
	// RelayHost 是执行端 -connect 的主机名（ws/wss 的 host），默认
	// code.stickland.top（canonical nginx 的 server_name）。
	RelayHost string

	Roots         []string
	Agents        []string
	MaxConcurrent int
	Priority      int
	SessionsIdle  string

	Bootstrap   Bootstrap
	Provisioner string
	InstanceID  string
	Region      string
	Size        string
	// Now 是计划时间戳（状态/日志 schema 的 ts/updated_at）；零值取 time.Now。
	Now       time.Time
	LeaseFile string // 仅 leased 时允许；resident 传了会 validateShape 拒绝
}

// OnboardPlan 是 PlanOnboard 的结果：策略 + 全部待办渲染。
type OnboardPlan struct {
	Policy             Policy   `json:"policy"`
	TokenFile          string   `json:"token_file"`
	BackendPort        int      `json:"backend_port"`
	RelayPort          int      `json:"relay_port"`
	RegisterPath       string   `json:"register_path"`
	RelayArgs          []string `json:"relay_args,omitempty"`
	NginxSnippet       string   `json:"nginx_snippet"`
	CanonicalChecklist []string `json:"canonical_checklist"`
	BootstrapPackage   string   `json:"bootstrap_package"`
	Steps              []string `json:"steps"`
	VerifyChecklist    []string `json:"verify_checklist"`
	// Status/Logs 是状态与日志 schema 的对齐面（见 lifecycle.go）：
	// 计划态 state=planned，真实执行由 CLI 追加 executed 事件并更新 state。
	Status StatusSnapshot `json:"status"`
	Logs   []LifecycleLog `json:"logs"`
}

// PortsAllocBase 是未知 provider 顺延分配的基址（避开既有 18880–18882、
// 19000–19007 已知段；prized 正好落在基址上）。
const (
	PortsAllocBaseBackend = 19021
	PortsAllocBaseRelay   = 18883
)

func allocatePort(want int, used map[int]bool, base int) int {
	if want != 0 {
		return want
	}
	for p := base; ; p++ {
		if !used[p] {
			return p
		}
	}
}

// PlanOnboard 按契约生成一份 resident 策略与全套接入渲染（不触盘）。
// existing 是目录里已加载的策略（端口分配/冲突检查用），可为 nil。
func PlanOnboard(o OnboardOptions, existing []Policy) (OnboardPlan, error) {
	provider := SanitizeProvider(o.Provider)
	name := strings.TrimSpace(o.Name)
	if name == "" {
		name = provider
	}
	if provider == "" {
		provider = SanitizeProvider(name)
	}
	if name == "" || provider == "" {
		return OnboardPlan{}, fmt.Errorf("onboard 需要 -provider 与 -name（至少其一非空）")
	}
	usedBackend := map[int]bool{}
	usedRelay := map[int]bool{}
	for _, p := range existing {
		if p.Name == name {
			return OnboardPlan{}, fmt.Errorf("执行端 %q 已有策略（%s.json）：先 offboard 或换名", name, name)
		}
		if p.Listen.Backend != 0 {
			usedBackend[p.Listen.Backend] = true
		}
		if p.Listen.Relay != 0 {
			usedRelay[p.Listen.Relay] = true
		}
		if p.ProxyPort != 0 {
			usedBackend[p.ProxyPort] = true
		}
	}
	backendPort, relayPort := o.BackendPort, o.RelayPort
	if def, ok := ProviderDefaultPorts[provider]; ok {
		if backendPort == 0 {
			backendPort = def.Backend
		}
		if relayPort == 0 {
			relayPort = def.Relay
		}
	}
	backendPort = allocatePort(backendPort, usedBackend, PortsAllocBaseBackend)
	relayPort = allocatePort(relayPort, usedRelay, PortsAllocBaseRelay)
	if usedBackend[backendPort] {
		return OnboardPlan{}, fmt.Errorf("后端端口 %d已被现有策略占用", backendPort)
	}

	// 口径默认（prized 验收值与通用默认一致）。
	maxConcurrent := o.MaxConcurrent
	if maxConcurrent < 0 {
		maxConcurrent = 0
	}
	priority := o.Priority
	if priority == 0 {
		priority = 100
	}
	agents := o.Agents
	if len(agents) == 0 {
		// codex 已是注册的 agent 类（sched.Class/codex 与 codex 内存预算），
		// 默认执行端清单必须能声明它，否则 backends.json 的 agents 里没有 codex。
		if provider == "prized" {
			agents = []string{"pi", "claude", "qoder", "codex"}
		} else {
			agents = []string{"pi", "claude", "codex"}
		}
	}
	bootstrap := o.Bootstrap
	if bootstrap.Profile == "" {
		bootstrap.Profile = BootstrapVMSystemd
	}
	roots := o.Roots
	if len(roots) == 0 {
		if bootstrap.Profile == BootstrapWindows {
			roots = []string{`C:\work`, `C:\Windows\Temp`}
		} else {
			roots = []string{"/work", "/tmp"}
		}
	}
	idle := o.SessionsIdle
	if idle == "" {
		idle = "45m"
	}
	tokenFile := o.TokenFile
	if tokenFile == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			home = "/root"
		}
		tokenFile = filepath.Join(home, ".config", "bridge", name+".token")
	} else {
		tokenFile = expandHome(tokenFile)
	}
	relayHost := strings.TrimSpace(o.RelayHost)
	if relayHost == "" {
		relayHost = "code.stickland.top"
	}

	kind := KindResident
	if strings.TrimSpace(o.LeaseFile) != "" {
		kind = KindLeased
	}
	p := Policy{
		Version:       2,
		Name:          name,
		Kind:          kind,
		Provider:      provider,
		Bootstrap:     bootstrap,
		TokenFile:     tokenFile,
		LeaseFile:     expandHome(o.LeaseFile),
		Roots:         append([]string(nil), roots...),
		Sessions:      Sessions{Max: maxConcurrent, Idle: idle},
		Priority:      priority,
		MaxConcurrent: maxConcurrent,
		Agents:        append([]string(nil), agents...),
		Listen:        Listen{Backend: backendPort, Relay: relayPort},
		Onboard:       OnboardMeta{Provisioner: strings.TrimSpace(o.Provisioner), InstanceID: strings.TrimSpace(o.InstanceID)},
		Region:        strings.TrimSpace(o.Region),
		Size:          strings.TrimSpace(o.Size),
	}
	p.Tunnel = "wss://" + relayHost + p.RegisterPath()
	p.normalize()
	if err := p.validateShape(); err != nil {
		return OnboardPlan{}, err
	}

	plan := OnboardPlan{
		Policy:             p,
		TokenFile:          p.TokenFile,
		BackendPort:        backendPort,
		RelayPort:          relayPort,
		RegisterPath:       p.RegisterPath(),
		NginxSnippet:       NginxRegisterSnippet(p),
		CanonicalChecklist: CanonicalSyncChecklist(p),
		BootstrapPackage:   RenderBootstrapPackage(p),
	}
	if args, err := RelayArgsFor([]Policy{p}); err == nil {
		plan.RelayArgs = args
	}
	plan.Steps = []string{
		fmt.Sprintf("生成 token 文件 %s（0600，值不回显；执行端用同一文件内容作 BRIDGE_TOKEN）", p.TokenFile),
		fmt.Sprintf("写策略文件 <executors>/%s.json 并 bridge executor apply -name %s（派生 backends.json 条目：%s，后端端口 %d）", p.Name, p.Name, p.EffectiveBackendURL(), backendPort),
		fmt.Sprintf("relay 组：listen 127.0.0.1:%d（register 路径 %s，验签 token_file 同上）；新建组端口由监管重启 relay 时一并生效（热加载只对既有组内的新后端生效）", relayPort, p.RegisterPath()),
		"nginx：把下方 location 片段加进 80 与 443 入口并三方同步 canonical（见清单），nginx -t 后 reload",
		"执行端：装 bootstrap 包（见下）并以 BRIDGE_TOKEN 起 bridge serve -connect " + p.Tunnel,
		"验证门：逐项打勾下方清单，全绿才算接入成功",
	}
	plan.VerifyChecklist = []string{
		fmt.Sprintf("curl -fs http://127.0.0.1:%d/v1/health —— relay 组 %d 存活（enabled）", relayPort, relayPort),
		fmt.Sprintf("curl -fs http://127.0.0.1:%d/v1/health —— 执行端 %s 经 relay 后端端口挂载（未挂载时为 503 空载）", backendPort, p.Name),
		"bridge executor check —— 策略与派生配置无漂移",
		"bridge sched why —— 本后端出现在候选里且结论为 resident ready（健康/槽位/负载/内存可读）",
		fmt.Sprintf("向后端 %s 发一条无害实测命令（如 true）验证往返（exec 或会话均可）", p.Name),
		fmt.Sprintf("stat %s 为 0600 且属主正确 —— token 未裸奔", p.TokenFile),
	}
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	event := p.NewStatusEvent(now, EventOnboard, fmt.Sprintf("planned: token %s backend=%d relay=%d register=%s", p.TokenFile, backendPort, relayPort, p.RegisterPath()))
	plan.Status = p.StatusSnapshotFor("planned", nil, now, []StatusEvent{event})
	plan.Logs = []LifecycleLog{p.NewLifecycleLog(now, "info", EventOnboard, event.Detail)}
	return plan, nil
}

// NginxRegisterSnippet 渲染一条 register-<provider> 的 nginx location。
// proxy_pass 带 URI 把请求路径重写回 relay 的默认 RegisterPath（老 relay
// 也能接），同时 relay 本身也注册了该别名路径，双路兼容。
func NginxRegisterSnippet(p Policy) string {
	return fmt.Sprintf(`# %s: %s 注册入口（onboard 生成，proxy_pass 重写到 relay 默认路径）
location = %s {
    proxy_pass http://127.0.0.1:%d/v1/tunnel/register;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_set_header Host $host;
    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;
    proxy_buffering off;
}`, p.Name, p.Provider, p.RegisterPath(), p.Listen.Relay)
}

// CanonicalSyncChecklist 是把新 register 入口同步进既有三方配置的清单。
// 注意宿主 live 版与仓库版 canonical 的 listen 段可能不同（2026-12-02
// 漂移事件教训）：只加 location，不用仓库版覆盖宿主的 listen 配置。
func CanonicalSyncChecklist(p Policy) []string {
	return []string{
		fmt.Sprintf("宿主 live nginx（/etc/nginx/sites-available/code.stickland.top）的每个 server 入口各加一条 location = %s（指到 127.0.0.1:%d）：80 与 443(stream proxy_protocol) 入口都要", p.RegisterPath(), p.Listen.Relay),
		"同步同样的 location 到宿主黄金副本 /opt/canonical/code.stickland.top（否则 config-guard 从黄金副本恢复时会冲掉新入口）",
		"同步同样的 location 到仓库 deploy/watchdog/canonical/code.stickland.top（三方一致）；只加 location——仓库版 listen 段可能落后于宿主，禁止整文件覆盖宿主配置",
		fmt.Sprintf("config-guard 的校验串要包含新路径 %s（缺了它恢复逻辑不认识这条入口）", p.RegisterPath()),
		"nginx -t 通过后 reload，并跑 bridge config check 确认无漂移",
	}
}

// ServeCommand 渲染执行端 bridge serve 命令行（token 只经环境变量）。
func ServeCommand(p Policy) string {
	maxJobs := p.MaxConcurrent
	idle := p.Sessions.Idle
	if idle == "" {
		idle = "45m"
	}
	tunnel := p.Tunnel
	if tunnel == "" {
		tunnel = "wss://code.stickland.top" + p.RegisterPath()
	}
	if p.Bootstrap.Profile == BootstrapWindows {
		roots := strings.Join(p.Roots, ",")
		if roots == "" {
			roots = `C:\work,C:\Windows\Temp`
		}
		// child-home 必须在第一个 root 下，否则 /v1/fs 与 exec 会被 403；
		// 安装器的默认值同样是 <first-root>\.home。
		childHome := `C:\work\.home`
		if len(p.Roots) > 0 {
			if root := strings.TrimRight(strings.TrimSpace(p.Roots[0]), `\/`); root != "" {
				childHome = root + `\.home`
			}
		}
		return fmt.Sprintf(`"C:\ProgramData\bridge\bridge.exe" serve -connect %s -name %s -roots "%s" -max-jobs %d -max-sessions %d -session-idle %s -reconnect-delay 1s -watchdog-timeout 3m -child-home "%s" -token-file "C:\ProgramData\bridge\bridge.token" -orphan-scan-interval 0`,
			tunnel, p.Name, roots, maxJobs, maxJobs, idle, childHome)
	}
	return fmt.Sprintf("bridge serve -connect %s -name %s -roots %s -max-jobs %d -max-sessions %d -session-idle %s -reconnect-delay 1s -watchdog-timeout 3m -child-home /work/.home -token-env BRIDGE_TOKEN",
		tunnel, p.Name, strings.Join(p.Roots, ","), maxJobs, maxJobs, idle)
}

// tunnelHost 从 wss URL 里取 host（渲染防火墙提示用）。
func tunnelHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

// Windows 安装脚本、二进制与校验和均来自公开仓 stickland1101/bridge-release
// v0.1.0 的 GitHub Release（匿名可下载；只发布 amd64 资产）。生成命令显式固定
// amd64 资产并带 -DownloadUrl/-Sha256，不依赖仓库内安装器的默认镜像源。
const (
	windowsReleaseBaseURL   = "https://github.com/stickland1101/bridge-release/releases/download/v0.1.0"
	windowsInstallScriptURL = windowsReleaseBaseURL + "/install-bridge.ps1"
	windowsBinaryURL        = windowsReleaseBaseURL + "/bridge-windows-amd64.exe"
	windowsBinarySHA256URL  = windowsBinaryURL + ".sha256"
)

// psSingleQuote 把任意字符串包成 PowerShell 单引号字面量（内部单引号双写），
// 避免设备名/roots/server 闭引号注入额外语句。
func psSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// windowsBootstrapCommand 生成与 dash Windows tab 同形态的管理员 PowerShell
// 单行安装命令：Bypass 进程级策略 → 导出 code/server → 从公开仓下载 ps1 →
// 取同名 .sha256 sidecar → 显式传 -DownloadUrl/-Sha256 执行。
func windowsBootstrapCommand(server, name string, roots []string) string {
	cmd := "Set-ExecutionPolicy -Scope Process Bypass -Force; " +
		"$ErrorActionPreference='Stop'; " +
		"$env:BRIDGE_ENROLL_CODE='brg1_...'; " +
		"$env:BRIDGE_ENROLL_SERVER=" + psSingleQuote(server) + "; " +
		"$p=Join-Path $env:TEMP 'install-bridge.ps1'; " +
		"Invoke-WebRequest " + psSingleQuote(windowsInstallScriptURL) + " -OutFile $p -UseBasicParsing; " +
		"$s=((Invoke-WebRequest " + psSingleQuote(windowsBinarySHA256URL) + " -UseBasicParsing).Content -split '\\s+')[0]; " +
		"& $p -Name " + psSingleQuote(name) +
		" -DownloadUrl " + psSingleQuote(windowsBinaryURL) + " -Sha256 $s"
	if len(roots) > 0 {
		cmd += " -Roots " + psSingleQuote(strings.Join(roots, ","))
	}
	return cmd
}

// RenderBootstrapPackage 按 bootstrap.profile 渲染启动包：serve 命令、
// 托管形态（systemd unit / 阻塞脚本 / docker）与 artifacts 安装列表。
func RenderBootstrapPackage(p Policy) string {
	profile := p.Bootstrap.Profile
	if profile == "" {
		profile = BootstrapVMSystemd
	}
	tunnel := p.Tunnel
	if tunnel == "" {
		tunnel = "wss://code.stickland.top" + p.RegisterPath()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# bootstrap 包：%s（provider=%s profile=%s）\n", p.Name, p.Provider, profile)
	fmt.Fprintf(&b, "# serve 命令（token 只走环境变量或 0600/ACL 文件，不回显）：\n%s\n\n", ServeCommand(p))
	switch profile {
	case BootstrapWindows:
		server := "https://" + tunnelHost(tunnel)
		winCmd := windowsBootstrapCommand(server, p.Name, p.Roots)
		fmt.Fprintf(&b, "# Windows 原生（管理员 PowerShell；无需 WSL2 / Docker）：\n")
		fmt.Fprintf(&b, "#   1) 在 dash 设备页生成 profile=windows 的一次性注册码（brg1_...）\n")
		fmt.Fprintf(&b, "#   2) 从公开仓 stickland1101/bridge-release v0.1.0 下载 install-bridge.ps1 并运行（把 brg1_... 换成注册码）：\n")
		fmt.Fprintf(&b, "#      %s\n", winCmd)
		fmt.Fprintf(&b, "#   脚本会：兑换 POST /api/device/enroll -> 下载 bridge-windows-amd64.exe 并校验 SHA-256\n")
		fmt.Fprintf(&b, "#           -> 写 C:\\ProgramData\\bridge\\bridge.token（仅 SYSTEM/Administrators）\n")
		fmt.Fprintf(&b, "#           -> 注册计划任务 bridge-serve（AtStartup，SYSTEM，失败重启）并启动 serve\n")
		fmt.Fprintf(&b, "#   日志：C:\\ProgramData\\bridge\\serve.log\n")
		fmt.Fprintf(&b, "#   出站防火墙：只需允许 TCP 443 到 relay（%s），不监听任何入站端口\n\n", tunnelHost(tunnel))
		fmt.Fprintf(&b, "# 手动排查用 serve 命令：\n%s\n\n", ServeCommand(p))
		fmt.Fprintf(&b, "# 卸载：从仓库 deploy/windows/uninstall-bridge.ps1 取得并执行（停任务、删自启、删 token）；再到 UI 删除设备吊销\n\n")
	case BootstrapDocker:
		ver := p.Bootstrap.PiVersion
		if ver == "" {
			ver = "latest"
		}
		fmt.Fprintf(&b, "# docker：\n")
		fmt.Fprintf(&b, "docker build -t bridge-%s:%s - <<'EOF'\nFROM bridge-runner:%s\nEOF\n", p.Name, ver, ver)
		fmt.Fprintf(&b, "docker run -d --name bridge-%s --restart unless-stopped --env-file /opt/bridge/bridge.env -v /work:/work %s\n\n", p.Name, ServeCommand(p))
	case BootstrapKernelBlocking:
		fmt.Fprintf(&b, "# kernel-blocking（无 systemd 时的前台阻塞+自拉脚本，配合 nohup/supervisor 使用）：\n")
		fmt.Fprintf(&b, "#!/bin/sh\n# bridge-runner-%s.sh\nwhile true; do\n  %s\n  sleep 3\ndone\n\n", p.Name, ServeCommand(p))
	default: // vm-systemd
		fmt.Fprintf(&b, "# systemd unit（/etc/systemd/system/bridge-runner-%s.service）：\n", p.Name)
		fmt.Fprintf(&b, "[Unit]\nDescription=Bridge Runner (%s, resident %s)\nAfter=network-online.target\nWants=network-online.target\n\n", p.Name, p.Provider)
		fmt.Fprintf(&b, "[Service]\nType=simple\nUser=runner\nUMask=0077\nWorkingDirectory=/work\nEnvironmentFile=/opt/bridge/bridge.env\nExecStart=/opt/bridge/%s\nRestart=always\nRestartSec=3\n", ServeCommand(p))
		fmt.Fprintf(&b, "\n[Install]\nWantedBy=multi-user.target\n\n")
		fmt.Fprintf(&b, "# 安装：install bridge -> /opt/bridge/bridge；token 文件内容写入 /opt/bridge/bridge.env 的 BRIDGE_TOKEN（0600）；systemctl daemon-reload && systemctl enable --now bridge-runner-%s\n\n", p.Name)
	}
	fmt.Fprintf(&b, "# artifacts 安装列表：\n")
	if p.Bootstrap.ArtifactsManifest != "" {
		fmt.Fprintf(&b, "#   清单来源: %s\n", p.Bootstrap.ArtifactsManifest)
	} else {
		fmt.Fprintf(&b, "#   清单来源: 按 bridge artifacts manifest 安装（未在策略中声明 artifacts_manifest）\n")
	}
	fmt.Fprintf(&b, "#   bridge serve 二进制: /opt/bridge/bridge\n")
	for _, a := range p.Agents {
		v := p.Bootstrap.PiVersion
		if a == "pi" && v != "" {
			fmt.Fprintf(&b, "#   pi: %s\n", v)
		} else {
			fmt.Fprintf(&b, "#   %s: 按清单安装到 PATH\n", a)
		}
	}
	return b.String()
}

// WriteTokenFile 生成一份新 token 文件（0600，已存在则拒绝覆盖，返回已存在错误）。
func WriteTokenFile(path string) error {
	if path == "" {
		return fmt.Errorf("token 文件路径为空")
	}
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("token 文件已存在：%s（拒绝覆盖；先 offboard 吊销或手工轮换）", path)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	val := hex.EncodeToString(buf) + "\n"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(val); err != nil {
		return err
	}
	return f.Chmod(0o600)
}

// WritePolicyFile 把策略写进目录（0600，原子替换 via 临时文件）。
// 写前先归一化并做形状校验（roots 绝对路径/去重/危险根在内；不查
// token 内容，所以 token 尚未落盘的流程也能写），校验不过不触盘；
// 覆盖已有策略时先留一份带时间戳的 .bak（同 writeBackup 口径），
// 备份命名含 .bak，LoadDir 会跳过、不会被当成策略读回。
func WritePolicyFile(dir string, p Policy) error {
	if dir == "" {
		return fmt.Errorf("策略目录为空")
	}
	p.normalize()
	roots, err := NormalizeRoots(p.Roots)
	if err != nil {
		return err
	}
	p.Roots = roots
	if err := p.validateShape(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	// 空 onboard {} 是 struct omitempty 的假象，落盘时剔掉（读回仍是零值）。
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil && string(m["onboard"]) == "{}" {
		delete(m, "onboard")
		if cleaned, cerr := json.MarshalIndent(m, "", "  "); cerr == nil {
			raw = cleaned
		}
	}
	path := filepath.Join(dir, p.Name+".json")
	if err := writeBackup(path); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// DeregisterBackend 从 backends.json 与 executors 状态文件摘掉一个后端。
// Apply 只做 upsert 不做删除，所以 offboard 的注销必须走这里。
// 返回是否真的移除了条目。
func DeregisterBackend(name string, o Options) (bool, error) {
	o = o.withDefaults()
	docs, err := loadBackends(o.BackendsPath)
	if err != nil {
		return false, err
	}
	list, _ := docs["backends"].([]any)
	kept := list[:0]
	removed := false
	for _, raw := range list {
		if m, ok := raw.(map[string]any); ok && str(m["name"]) == name {
			removed = true
			continue
		}
		kept = append(kept, raw)
	}
	// kept 与 list 共用底层数组时上面的过滤已就地完成；重新赋值保证文档一致。
	docs["backends"] = kept
	if removed {
		if err := writeBackup(o.BackendsPath); err != nil {
			return false, err
		}
		if err := writeJSONAtomic(o.BackendsPath, docs); err != nil {
			return false, err
		}
	}
	state, _ := loadState(o.StatePath)
	if _, ok := state.Executors[name]; ok {
		delete(state.Executors, name)
		state.Updated = o.Now.Unix()
		if err := writeJSONAtomic(o.StatePath, state); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// OffboardPlan 是 PlanOffboard 的结果（纯计划，不触盘）。
type OffboardPlan struct {
	Policy       Policy   `json:"policy"`
	Name         string   `json:"name"`
	Provider     string   `json:"provider,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	RegisterPath string   `json:"register_path"`
	BackendPort  int      `json:"backend_port"`
	RelayPort    int      `json:"relay_port"`
	TokenFile    string   `json:"token_file"`
	Steps        []string `json:"steps"`
	Checklist    []string `json:"checklist"`
	// Status/Logs 同 OnboardPlan：计划态 state=draining，三步事件依次
	// drain→migrate→offboard（真实执行由 CLI 回填 executed 明细）。
	Status StatusSnapshot `json:"status"`
	Logs   []LifecycleLog `json:"logs"`
}

// PlanOffboard 生成摘除计划：排空、迁移等待、注销、吊销。
func PlanOffboard(p Policy) OffboardPlan {
	plan := OffboardPlan{
		Policy:       p,
		Name:         p.Name,
		Provider:     p.Provider,
		Kind:         p.RuntimeCategory(),
		RegisterPath: p.RegisterPath(),
		BackendPort:  p.Listen.Backend,
		RelayPort:    p.Listen.Relay,
		TokenFile:    p.TokenFile,
	}
	plan.Steps = []string{
		fmt.Sprintf("排空：设置 %s 的 drain 控制（reason=offboard），停止新会话接入，在跑会话不受影响", p.Name),
		fmt.Sprintf("迁移等待：轮询 http://127.0.0.1:%d/v1/health 至会话数归零；超时未归零则强制摘除（在途会话会被切断，需人工确认）", p.Listen.Backend),
		fmt.Sprintf("注销后端：删策略文件并从 backends.json/executors 状态摘掉 %s（bridge executor apply 只做新增/更新，删除走本步）", p.Name),
		fmt.Sprintf("注销 relay 组：relay 端口 %d 无其它策略共用时在 relay-control 置 disabled；仍有共用策略时只摘本后端（relay 热加载自动关监听），不连坐", p.Listen.Relay),
		fmt.Sprintf("吊销 token：删除 token 文件 %s（控制面验签源消失即吊销；执行端侧 BRIDGE_TOKEN 同步作废/轮换）", p.TokenFile),
	}
	plan.Checklist = []string{
		fmt.Sprintf("nginx：移除 location = %s（80 与 443 入口及 /opt/canonical 黄金副本、仓库 canonical 三方同步），nginx -t 后 reload", p.RegisterPath()),
		"bridge executor check —— 无漂移且本后端不在列表",
		"bridge sched why —— 本后端不再是候选（已注销而非暂时离线）",
		fmt.Sprintf("curl http://127.0.0.1:%d/v1/health —— relay 组已 disabled 或本后端不在 agents", p.Listen.Relay),
		"执行端侧：停 bridge serve（systemd stop/disable 或容器 stop），确认不再重连注册",
	}
	now := time.Now()
	plan.Status = p.StatusSnapshotFor("draining", nil, now, []StatusEvent{
		p.NewStatusEvent(now, EventDrain, fmt.Sprintf("planned: drain %s reason=offboard（停新会话）", p.Name)),
		p.NewStatusEvent(now, EventMigrate, fmt.Sprintf("planned: wait sessions -> 0 on backend %d", p.Listen.Backend)),
		p.NewStatusEvent(now, EventOffboard, fmt.Sprintf("planned: deregister backend/relay %d, revoke token", p.Listen.Relay)),
	})
	plan.Logs = []LifecycleLog{
		p.NewLifecycleLog(now, "info", EventDrain, plan.Status.Events[0].Detail),
		p.NewLifecycleLog(now, "info", EventMigrate, plan.Status.Events[1].Detail),
		p.NewLifecycleLog(now, "info", EventOffboard, plan.Status.Events[2].Detail),
	}
	return plan
}

// WaitSessions 轮询后端健康直到会话数归零或超时。探不通视为已归零
// （后端已经不在了，等待无意义）。返回剩余会话数与是否超时强制。
func WaitSessions(ctx context.Context, backendURL string, timeout, poll time.Duration) (remaining int64, forced bool) {
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	for {
		n, ok := probeSessions(ctx, backendURL)
		if !ok || n == 0 {
			return 0, false
		}
		remaining = n
		if time.Now().After(deadline) {
			return remaining, true
		}
		select {
		case <-ctx.Done():
			return remaining, true
		case <-time.After(poll):
		}
	}
}

func probeSessions(ctx context.Context, backendURL string) (int64, bool) {
	url := strings.TrimRight(backendURL, "/") + "/v1/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, false
	}
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, false
	}
	var h struct {
		Sessions int64 `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return 0, false
	}
	return h.Sessions, true
}

// SortedNames 是 Plan/CLI 展示用的策略名排序辅助（保持输出稳定）。
func SortedNames(pols []Policy) []string {
	names := make([]string, 0, len(pols))
	for _, p := range pols {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	return names
}
