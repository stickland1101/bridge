package main

// bridge agent：codeg 自定义 agent 的热装载 / 热卸载 / 常驻对账。
//
// 背景见 docs/remote-agent-hotload-design.md：pi-remote 与 claude-remote 常驻，
// 其余按需。codeg 只暴露了三个注册表端点（list/save/delete），save 即热生效，
// 不需要重启 codeg-server 或重建容器。因此运维只需要这一组子命令：
//
//	bridge agent list                       清单 + 注册态 + 开启态 + 活会话
//	bridge agent load <id>                  注册（含 spec 校验、远端产物检查、核对、冒烟）
//	bridge agent unload [--drain] [--purge] <id>
//	                                        守卫活会话后注销，spec 归档不删除
//	bridge agent status <id>                单个 agent 的全量状态
//	bridge agent reconcile                  常驻 agent 的 spec 与注册表对账
//	bridge agent create <id> [flags]          自动创建：探环境→装 adapter→配认证→渲染 spec→注册→冒烟→登记（P0）
//
// 两条安全线：
//   - unload 必须先确认没有活会话。acp_list_connections 会漏报，因此再用
//     transcript 的最后一条记录兜底：不是 turn_end 且文件仍然新鲜即视为活。
//   - load 失败要回滚。原本不存在的就 delete 刚注册的；原本存在的就恢复旧 spec，
//     绝不能把一条已在工作的注册项删掉。

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/stickland1101/bridge/internal/agents"
	"github.com/stickland1101/bridge/internal/artifact"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

// agentUsage 是 bridge agent 子命令的用法说明：通用层热装载
// （list/load/unload/status/reconcile）+ P0 自动创建（create）。
const agentUsage = "用法: bridge agent create <id> [flags]|list|load <id>|unload [--drain] [--purge] <id>|status <id>|reconcile [-manifest PATH] [-config PATH] [-backend NAME] [-force] [-no-smoke] [-skip-remote-check] [-stale-after 15m] [-drain-timeout 30m] [-json]"

// remoteAgentEntry 是 remote-agents.yaml 里的一条。
type remoteAgentEntry struct {
	RegistryID          string `yaml:"registryId"`
	Resident            bool   `yaml:"resident"`
	Adapter             string `yaml:"adapter"`
	AutoUnloadAfterDays int    `yaml:"autoUnloadAfterDays"`
}

// remoteAgentManifest 是清单文件。
type remoteAgentManifest struct {
	Agents []remoteAgentEntry `yaml:"agents"`
}

func (m remoteAgentManifest) find(id string) (remoteAgentEntry, bool) {
	id = normalizeAgentID(id)
	for _, a := range m.Agents {
		if normalizeAgentID(a.RegistryID) == id {
			return a, true
		}
	}
	return remoteAgentEntry{}, false
}

// normalizeAgentID 去掉可选的 custom: 前缀，统一成 registry id。
func normalizeAgentID(id string) string {
	id = strings.TrimSpace(id)
	return strings.TrimPrefix(id, "custom:")
}

// normalizeAgentType 是 codeg 侧的 agent_type。
func normalizeAgentType(id string) string {
	return sched.AgentTypeForRegistry(normalizeAgentID(id))
}

// agentAPI 是 codeg 注册表的最小接口，单测注入假实现。
type agentAPI interface {
	ListCustomAgents(ctx context.Context) ([]sched.CodegCustomAgent, error)
	SaveCustomAgent(ctx context.Context, raw json.RawMessage) error
	DeleteCustomAgent(ctx context.Context, registryID string) error
	ListAgents(ctx context.Context) ([]sched.CodegAgent, error)
	SetAgentEnabled(ctx context.Context, agentType string, enabled bool) error
	ListConnections(ctx context.Context) ([]sched.CodegConnection, error)
}

// agentDeps 把路径、时钟、外部动作都收进来，方便单测。
type agentDeps struct {
	API agentAPI
	Now func() time.Time
	Out io.Writer

	Home           string
	StateDir       string
	ConfigDir      string
	ManifestPath   string
	DisabledDir    string
	TranscriptsDir string
	BinariesDir    string
	// OpsPath 是 dash 写入的意向队列（agent-ops.jsonl）。
	OpsPath string
	// StatusPath 是 reconcile/status 写回、dash 只读的运行态文件。
	StatusPath string

	// RemoteCheck 检查执行端上 adapter 是否存在。返回 exists / 描述 / 错误。
	RemoteCheck func(ctx context.Context, adapter string) (bool, string, error)
	// RemoteVerify 遍历全部远端后端，报告每个后端的 adapter 状态。
	RemoteVerify func(ctx context.Context, adapter string) ([]agents.RemoteStatus, error)
	// RemoteEnsure 在缺失时确保远端 adapter 存在（安装）。
	RemoteEnsure func(ctx context.Context, adapter string) error
	// Smoke 派一个只读小任务，确认新会话能跑完一轮。
	Smoke func(ctx context.Context, agentID string, timeout time.Duration) error
	// PurgeRemote 删除执行端上的 /work/<adapter>。
	PurgeRemote func(ctx context.Context, adapter string) error
	// Poll 是 drain 等待的轮询间隔。
	Poll time.Duration
}

// agentPaths 是 defaultAgentDeps 计算出的路径集合。
func agentPaths(home, stateDir, configDir string) (manifestPath, disabldDir, transcriptsDir, binariesDir string) {
	return filepath.Join(configDir, "remote-agents.yaml"),
		filepath.Join(stateDir, "disabled"),
		filepath.Join(home, ".local", "share", "codeg", "acp-transcripts"),
		filepath.Join(home, ".local", "share", "codeg", "acp-binaries")
}

func defaultAgentDeps() (*agentDeps, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("取 home 失败: %w", err)
	}
	stateDir := os.Getenv("BRIDGE_STATE_DIR")
	if stateDir == "" {
		stateDir = filepath.Join(home, ".local", "state", "bridge")
	}
	configDir := filepath.Join(home, ".config")
	if d, err := os.UserConfigDir(); err == nil && d != "" {
		configDir = d
	}
	configDir = filepath.Join(configDir, "bridge")
	manifestPath, disabledDir, transcriptsDir, binariesDir := agentPaths(home, stateDir, configDir)

	api, err := sched.NewCodegAPI(home)
	if err != nil {
		return nil, err
	}
	deps := &agentDeps{
		API:            api,
		Now:            time.Now,
		Out:            os.Stdout,
		Home:           home,
		StateDir:       stateDir,
		ConfigDir:      configDir,
		ManifestPath:   manifestPath,
		DisabledDir:    disabledDir,
		TranscriptsDir: transcriptsDir,
		BinariesDir:    binariesDir,
		OpsPath:        agents.DefaultOpsPath(),
		StatusPath:     agents.DefaultStatusPath(),
		Poll:           5 * time.Second,
	}
	deps.RemoteCheck = defaultRemoteCheck("", "", deps.Now)
	deps.RemoteVerify = defaultRemoteVerify("", "")
	deps.RemoteEnsure = defaultRemoteEnsure("", "")
	deps.Smoke = defaultSmoke
	deps.PurgeRemote = defaultPurgeRemote("", "")
	return deps, nil
}

// specPath 是活跃 spec 文件位置。
func (d *agentDeps) specPath(id string) string {
	return filepath.Join(d.StateDir, "custom-agent-"+normalizeAgentID(id)+".json")
}

// disabledPath 是卸载后归档位置。
func (d *agentDeps) disabledPath(id string) string {
	return filepath.Join(d.DisabledDir, "custom-agent-"+normalizeAgentID(id)+".json")
}

func (d *agentDeps) cachePath(id string) string {
	return filepath.Join(d.BinariesDir, normalizeAgentID(id))
}

func (d *agentDeps) transcriptPath(id string) string {
	return filepath.Join(d.TranscriptsDir, normalizeAgentID(id))
}

// opsPath 返回意向队列路径；测试只设 StateDir 时也能落到隔离目录。
func (d *agentDeps) opsPath() string {
	if d.OpsPath != "" {
		return d.OpsPath
	}
	return filepath.Join(d.StateDir, "agent-ops.jsonl")
}

// statusPath 返回 dash 只读的运行态文件路径。
func (d *agentDeps) statusPath() string {
	if d.StatusPath != "" {
		return d.StatusPath
	}
	return filepath.Join(d.StateDir, "agent-status.json")
}

// loadManifest 读取清单；不存在时返回空清单与 exists=false。
func loadManifest(path string) (remoteAgentManifest, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return remoteAgentManifest{}, false, nil
	}
	if err != nil {
		return remoteAgentManifest{}, false, fmt.Errorf("读取清单 %s: %w", path, err)
	}
	var m remoteAgentManifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return remoteAgentManifest{}, true, fmt.Errorf("解析清单 %s: %w", path, err)
	}
	return m, true, nil
}

// defaultManifest 是首次 reconcile 时写出的清单。
func defaultManifest() remoteAgentManifest {
	// 只列本会话负责的 agent。qoder-remote 由另一位协调员落地，这里不写，
	// 避免 reconcile 生成的默认清单碰到别人的工作。
	// adapter 根按平台取：Linux /work，Windows C:\work。
	work := defaultAgentWorkDir()
	return remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "pi-remote", Resident: true, Adapter: filepath.Join(work, "pi-acp-pkg.cjs")},
		{RegistryID: "claude-remote", Resident: true, Adapter: filepath.Join(work, "acp-bun", "claude-agent-acp")},
		{RegistryID: "opencode-remote", Resident: false, Adapter: filepath.Join(work, "opencode"), AutoUnloadAfterDays: 14},
	}}
}

func writeManifest(path string, m remoteAgentManifest) error {
	raw, err := yaml.Marshal(m)
	if err != nil {
		return fmt.Errorf("生成清单: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readSpec 读取并校验一份 spec 文件。
func readSpec(path string) (json.RawMessage, sched.CustomAgentSpecInfo, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, sched.CustomAgentSpecInfo{}, err
	}
	if !json.Valid(raw) {
		return nil, sched.CustomAgentSpecInfo{}, fmt.Errorf("%s 不是合法 JSON", path)
	}
	info, err := sched.SummarizeCustomAgentSpec(raw)
	if err != nil {
		return nil, sched.CustomAgentSpecInfo{}, fmt.Errorf("%s: %w", path, err)
	}
	return json.RawMessage(raw), info, nil
}

// resolveSpec 找 spec：优先活跃位置；不在则把 disabled/ 里的归档移回。
func (d *agentDeps) resolveSpec(id string) (json.RawMessage, sched.CustomAgentSpecInfo, string, error) {
	id = normalizeAgentID(id)
	if raw, info, err := readSpec(d.specPath(id)); err == nil {
		return raw, info, d.specPath(id), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, sched.CustomAgentSpecInfo{}, "", err
	}
	arc := d.disabledPath(id)
	raw, info, err := readSpec(arc)
	if err != nil {
		return nil, sched.CustomAgentSpecInfo{}, "", fmt.Errorf("未找到 %s 的 spec（活跃位置与 disabled/ 都没有）", id)
	}
	if err := os.MkdirAll(d.StateDir, 0o755); err != nil {
		return nil, sched.CustomAgentSpecInfo{}, "", err
	}
	if err := os.Rename(arc, d.specPath(id)); err != nil {
		return nil, sched.CustomAgentSpecInfo{}, "", fmt.Errorf("从 disabled/ 恢复 spec 失败: %w", err)
	}
	name := filepath.Base(d.specPath(id))
	fmt.Fprintf(d.Out, "已从 disabled/ 恢复 spec: %s\n", name)
	return raw, info, d.specPath(id), nil
}

func (d *agentDeps) archiveSpec(id string) (string, error) {
	id = normalizeAgentID(id)
	src := d.specPath(id)
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if err := os.MkdirAll(d.DisabledDir, 0o755); err != nil {
		return "", err
	}
	dst := d.disabledPath(id)
	if _, err := os.Stat(dst); err == nil {
		// 已有归档就留一份带时间戳的，绝不覆盖历史。
		dst = dst + ".bak-" + d.Now().Format("20060102-150405")
	}
	if err := os.Rename(src, dst); err != nil {
		return "", fmt.Errorf("归档 spec 失败: %w", err)
	}
	return dst, nil
}

// findRegistered 在注册表里按 registry id 查一项。
func findRegistered(list []sched.CodegCustomAgent, id string) (sched.CodegCustomAgent, bool) {
	id = normalizeAgentID(id)
	for _, a := range list {
		if normalizeAgentID(a.RegistryID) == id {
			return a, true
		}
	}
	return sched.CodegCustomAgent{}, false
}

// buildSaveBody 把一条已注册项还原成 save 需要的完整 body（回滚用）。
func buildSaveBody(a sched.CodegCustomAgent) (json.RawMessage, error) {
	body := map[string]any{
		"registryId":        a.RegistryID,
		"name":              a.Name,
		"description":       a.Description,
		"version":           a.Version,
		"distributionKind":  a.DistributionKind,
		"spec":              json.RawMessage(a.Spec),
		"iconUrl":           nil,
		"source":            "custom",
		"skillsSharedStore": false,
		"skillsDir":         nil,
		"supportsMcp":       a.SupportsMcp,
		"versionProbe":      nil,
	}
	if strings.TrimSpace(a.Source) != "" {
		body["source"] = a.Source
	}
	return json.Marshal(body)
}

// liveSession 是一条被判活着的会话。
type liveSession struct {
	ID     string
	Source string
}

// liveFromConnections 找出属于该 agent 的连接。
func liveFromConnections(conns []sched.CodegConnection, id string) []liveSession {
	var out []liveSession
	for _, c := range conns {
		if sched.ConnectionMatchesAgent(c, id) {
			out = append(out, liveSession{ID: c.ID, Source: "connection"})
		}
	}
	return out
}

// liveFromTranscripts 补 list 的漏报：最后一条记录不是 turn_end 且文件仍新鲜，
// 说明这一轮还没结束。`.jsonl.gz` 是保留治理（deploy/transcript-retention.py）
// 的已结算归档，绝不判活——与 keeper 的判活契约一致（归档存在=已结算）。
func liveFromTranscripts(dir string, now time.Time, staleAfter time.Duration) ([]liveSession, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []liveSession
	for _, e := range entries {
		// .jsonl.gz 已结算归档绝不判活（后缀检查本就跳过，这里显式写明契约，
		// 防日后改后缀判断时无意把归档当活会话）。
		if e.IsDir() || strings.HasSuffix(e.Name(), ".jsonl.gz") || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		st, err := e.Info()
		if err != nil {
			continue
		}
		if staleAfter > 0 && now.Sub(st.ModTime()) > staleAfter {
			continue
		}
		kind, ok := lastTranscriptKind(p)
		if !ok {
			continue
		}
		if kind == "turn_end" {
			continue
		}
		out = append(out, liveSession{ID: strings.TrimSuffix(e.Name(), ".jsonl"), Source: "transcript(" + kind + ")"})
	}
	return out, nil
}

// lastTranscriptKind 读 transcript 最后一条非空记录的 k/kind 字段。
func lastTranscriptKind(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", false
	}
	const window = 64 << 10
	start := st.Size() - window
	if start < 0 {
		start = 0
	}
	buf := make([]byte, st.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return "", false
	}
	lines := strings.Split(strings.TrimSpace(string(buf)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		// 窗口可能从一行中间开始，第一条不是合法 JSON 就放弃。
		var rec struct {
			K    string `json:"k"`
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return "", false
		}
		if rec.Kind != "" {
			return rec.Kind, true
		}
		return rec.K, true
	}
	return "", false
}

// collectLive 合并连接与 transcript 两路结果，按 id 去重。
func (d *agentDeps) collectLive(ctx context.Context, id string, staleAfter time.Duration) ([]liveSession, error) {
	conns, err := d.API.ListConnections(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询 codeg 连接失败: %w", err)
	}
	live := liveFromConnections(conns, id)
	seen := map[string]bool{}
	for _, s := range live {
		seen[s.ID] = true
	}
	fromTx, txErr := liveFromTranscripts(d.transcriptPath(id), d.Now(), staleAfter)
	if txErr != nil {
		return live, fmt.Errorf("检查 transcript 失败: %w", txErr)
	}
	for _, s := range fromTx {
		if !seen[s.ID] {
			live = append(live, s)
			seen[s.ID] = true
		}
	}
	sort.Slice(live, func(i, j int) bool { return live[i].ID < live[j].ID })
	return live, nil
}

func (d *agentDeps) lastUsed(id string) (time.Time, bool) {
	entries, err := os.ReadDir(d.transcriptPath(id))
	if err != nil {
		return time.Time{}, false
	}
	var newest time.Time
	for _, e := range entries {
		st, err := e.Info()
		if err != nil {
			continue
		}
		if st.ModTime().After(newest) {
			newest = st.ModTime()
		}
	}
	return newest, !newest.IsZero()
}

func (d *agentDeps) isEnabled(ctx context.Context, id string) (bool, bool, error) {
	agents, err := d.API.ListAgents(ctx)
	if err != nil {
		return false, false, err
	}
	at := normalizeAgentType(id)
	for _, a := range agents {
		if a.AgentType == at {
			return a.Enabled, true, nil
		}
	}
	return false, false, nil
}

// ---------------- 子命令 ----------------

// cmdAgent 解析并分派 bridge agent。
func cmdAgent(args []string) {
	const usage = agentUsage
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	// create 由 P0 的自动创建流水线处理：id 紧跟 create、其后才是 flag
	// （与通用层的 flag 解析约定不同，必须在通用解析之前分派）。
	if args[0] == "create" {
		cmdAgentCreate(args[1:])
		return
	}
	sub := args[0]
	fs := flag.NewFlagSet("agent "+sub, flag.ExitOnError)
	manifestPath := fs.String("manifest", "", "清单路径（默认 ~/.config/bridge/remote-agents.yaml）")
	cfgPath := fs.String("config", "", "后端配置文件")
	backend := fs.String("backend", "", "远端后端名（默认取 spec 的 -backend）")
	force := fs.Bool("force", false, "允许卸载常驻 agent")
	noSmoke := fs.Bool("no-smoke", false, "跳过 load 的冒烟")
	skipRemote := fs.Bool("skip-remote-check", false, "跳过远端产物检查")
	purge := fs.Bool("purge", false, "unload 时同时清本地缓存与远端产物")
	purgeRemote := fs.Bool("purge-remote", false, "unload 时清远端产物")
	drain := fs.Bool("drain", false, "先禁新建会话，等活会话结束后再卸")
	staleAfter := fs.Duration("stale-after", 15*time.Minute, "transcript 判活的时效窗口")
	drainTimeout := fs.Duration("drain-timeout", 30*time.Minute, "drain 最长等待")
	jsonOut := fs.Bool("json", false, "机器可读输出")
	flags, rest := splitFlags(args[1:], "force", "no-smoke", "skip-remote-check", "purge", "purge-remote", "drain", "json")
	fs.Parse(flags)

	deps, err := defaultAgentDeps()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bridge agent:", err)
		os.Exit(1)
	}
	if *manifestPath != "" {
		deps.ManifestPath = *manifestPath
	}
	if *cfgPath != "" || *backend != "" {
		deps.RemoteCheck = defaultRemoteCheck(*cfgPath, *backend, deps.Now)
		deps.RemoteVerify = defaultRemoteVerify(*cfgPath, *backend)
		deps.RemoteEnsure = defaultRemoteEnsure(*cfgPath, *backend)
		deps.PurgeRemote = defaultPurgeRemote(*cfgPath, *backend)
	}

	opts := agentOptions{
		Force:           *force,
		NoSmoke:         *noSmoke,
		SkipRemoteCheck: *skipRemote,
		Purge:           *purge,
		PurgeRemote:     *purgeRemote,
		Drain:           *drain,
		StaleAfter:      *staleAfter,
		DrainTimeout:    *drainTimeout,
		JSON:            *jsonOut,
		Backend:         *backend,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()

	switch sub {
	case "list":
		if err := agentList(ctx, deps, opts); err != nil {
			fmt.Fprintln(os.Stderr, "bridge agent list:", err)
			os.Exit(1)
		}
	case "load":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		if err := agentLoad(ctx, deps, rest[0], opts); err != nil {
			fmt.Fprintln(os.Stderr, "bridge agent load:", err)
			os.Exit(1)
		}
	case "unload":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		if err := agentUnload(ctx, deps, rest[0], opts); err != nil {
			fmt.Fprintln(os.Stderr, "bridge agent unload:", err)
			os.Exit(1)
		}
	case "status":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		if err := agentStatus(ctx, deps, rest[0], opts); err != nil {
			fmt.Fprintln(os.Stderr, "bridge agent status:", err)
			os.Exit(1)
		}
	case "reconcile":
		if err := agentReconcile(ctx, deps, opts); err != nil {
			fmt.Fprintln(os.Stderr, "bridge agent reconcile:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "未知 agent 子命令: %s\n%s\n", sub, usage)
		os.Exit(2)
	}
}

// agentOptions 是各子命令共用的开关。
type agentOptions struct {
	Force           bool
	NoSmoke         bool
	SkipRemoteCheck bool
	Purge           bool
	PurgeRemote     bool
	Drain           bool
	StaleAfter      time.Duration
	DrainTimeout    time.Duration
	JSON            bool
	Backend         string
}

func agentList(ctx context.Context, deps *agentDeps, opts agentOptions) error {
	m, haveManifest, err := loadManifest(deps.ManifestPath)
	if err != nil {
		return err
	}
	registered, regErr := deps.API.ListCustomAgents(ctx)
	agents, agentsErr := deps.API.ListAgents(ctx)
	if regErr != nil {
		fmt.Fprintf(os.Stderr, "警告: 读取 codeg 注册表失败: %v\n", regErr)
	}
	if agentsErr != nil {
		fmt.Fprintf(os.Stderr, "警告: 读取 codeg agent 开关失败: %v\n", agentsErr)
	}

	enabled := map[string]bool{}
	for _, a := range agents {
		enabled[a.AgentType] = a.Enabled
	}

	type row struct {
		ID         string `json:"id"`
		Resident   bool   `json:"resident"`
		Registered bool   `json:"registered"`
		Enabled    *bool  `json:"enabled"`
		SpecFile   bool   `json:"specFile"`
		Live       int    `json:"live"`
		LastUsed   string `json:"lastUsed"`
		Cache      bool   `json:"cache"`
	}
	var rows []row
	seen := map[string]bool{}
	add := func(id string, resident bool) {
		id = normalizeAgentID(id)
		if seen[id] {
			return
		}
		seen[id] = true
		r := row{ID: id, Resident: resident}
		_, r.Registered = findRegistered(registered, id)
		if v, ok := enabled[normalizeAgentType(id)]; ok {
			r.Enabled = &v
		}
		if _, err := os.Stat(deps.specPath(id)); err == nil {
			r.SpecFile = true
		}
		if live, err := deps.collectLive(ctx, id, opts.StaleAfter); err == nil {
			r.Live = len(live)
		}
		if t, ok := deps.lastUsed(id); ok {
			r.LastUsed = humanAge(deps.Now().Sub(t))
		} else {
			r.LastUsed = "-"
		}
		if _, err := os.Stat(deps.cachePath(id)); err == nil {
			r.Cache = true
		}
		rows = append(rows, r)
	}
	for _, a := range m.Agents {
		add(a.RegistryID, a.Resident)
	}
	for _, a := range registered {
		add(a.RegistryID, false)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Resident != rows[j].Resident {
			return rows[i].Resident
		}
		return rows[i].ID < rows[j].ID
	})

	if opts.JSON {
		enc := json.NewEncoder(deps.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	if !haveManifest {
		fmt.Fprintf(deps.Out, "清单: %s（不存在，按注册表现状列出）\n", deps.ManifestPath)
	} else {
		fmt.Fprintf(deps.Out, "清单: %s（%d 条）\n", deps.ManifestPath, len(m.Agents))
	}
	w := tabwriter.NewWriter(deps.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tRESIDENT\tREGISTERED\tENABLED\tSPEC\tLIVE\tLAST_USED\tCACHE")
	for _, r := range rows {
		en := "-"
		if r.Enabled != nil {
			en = fmt.Sprintf("%v", *r.Enabled)
		}
		fmt.Fprintf(w, "%s\t%v\t%v\t%s\t%s\t%d\t%s\t%s\n",
			r.ID, r.Resident, r.Registered, en, yesno(r.SpecFile), r.Live, r.LastUsed, yesno(r.Cache))
	}
	return w.Flush()
}

func yesno(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func humanAge(d time.Duration) string {
	if d < 0 {
		return "0s"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// agentLoad 热装载：校验 spec → 远端产物 → save → 核对 → 冒烟；失败回滚。
func agentLoad(ctx context.Context, deps *agentDeps, id string, opts agentOptions) error {
	id = normalizeAgentID(id)
	raw, info, specFile, err := deps.resolveSpec(id)
	if err != nil {
		return err
	}
	if err := validateSpecMatchesID(raw, id); err != nil {
		return fmt.Errorf("%s: %w", specFile, err)
	}
	fmt.Fprintf(deps.Out, "spec: %s（%s, sha=%s）\n", specFile, info.Platform, shortSHA(info.SHA256))

	if !opts.SkipRemoteCheck && info.Adapter != "" {
		if deps.RemoteEnsure != nil {
			if err := deps.RemoteEnsure(ctx, info.Adapter); err != nil {
				return fmt.Errorf("远端工件 ensure 失败（可用 -skip-remote-check 跳过）: %w", err)
			}
		}
		if deps.RemoteVerify != nil {
			stats, err := deps.RemoteVerify(ctx, info.Adapter)
			if err != nil {
				return fmt.Errorf("远端产物检查失败（可用 -skip-remote-check 跳过）: %w", err)
			}
			// 逐后端降级：只要存活的某个后端上有 adapter 就可装载，
			// 不可达/缺装的后端逐条列出，而不是一个远端 503 把整次 load 拖死。
			sum := summarizeRemote(stats)
			if sum.Present == 0 {
				return fmt.Errorf("远端产物不存在: %s（%s）；先跑 bridge artifacts ensure 或补装", info.Adapter, remoteSummaryText(stats))
			}
			fmt.Fprintf(deps.Out, "远端产物: %s 在 %d/%d 个后端存在\n", info.Adapter, sum.Present, sum.Total)
			for _, f := range sum.Failed {
				fmt.Fprintf(deps.Out, "远端后端降级（不影响其它后端）: %s\n", f)
			}
		} else {
			exists, detail, err := deps.RemoteCheck(ctx, info.Adapter)
			if err != nil {
				return fmt.Errorf("远端产物检查失败（可用 -skip-remote-check 跳过）: %w", err)
			}
			if !exists {
				return fmt.Errorf("远端产物不存在: %s（%s）；先跑 bridge artifacts ensure 或补装", info.Adapter, detail)
			}
			fmt.Fprintf(deps.Out, "远端产物: %s 存在（%s）\n", info.Adapter, detail)
		}
	}

	before, regErr := deps.API.ListCustomAgents(ctx)
	if regErr != nil {
		return fmt.Errorf("读取现有注册表失败: %w", regErr)
	}
	prior, existed := findRegistered(before, id)

	saved := false
	if existed && sameSpec(prior, info) {
		fmt.Fprintf(deps.Out, "%s 已注册且 sha/args 一致，跳过 save\n", id)
	} else {
		if err := deps.API.SaveCustomAgent(ctx, raw); err != nil {
			return err
		}
		saved = true
		fmt.Fprintf(deps.Out, "已 save %s（%s）\n", id, normalizeAgentType(id))
	}

	rollback := func(reason error) error {
		if !saved {
			return reason
		}
		if existed {
			body, berr := buildSaveBody(prior)
			if berr != nil {
				return fmt.Errorf("%w；回滚也失败（还原旧 spec）: %v", reason, berr)
			}
			if serr := deps.API.SaveCustomAgent(ctx, body); serr != nil {
				return fmt.Errorf("%w；回滚也失败（还原旧 spec）: %v", reason, serr)
			}
			return fmt.Errorf("%w；已回滚到原注册", reason)
		}
		if derr := deps.API.DeleteCustomAgent(ctx, id); derr != nil {
			return fmt.Errorf("%w；回滚也失败（delete）: %v", reason, derr)
		}
		return fmt.Errorf("%w；已回滚（删除刚注册的 %s）", reason, id)
	}

	after, err := deps.API.ListCustomAgents(ctx)
	if err != nil {
		return rollback(fmt.Errorf("核对注册结果失败: %w", err))
	}
	got, ok := findRegistered(after, id)
	if !ok {
		return rollback(fmt.Errorf("save 后注册表里仍看不到 %s", id))
	}
	gotInfo, err := sched.SummarizeCustomAgentSpec(got.Spec)
	if err != nil {
		return rollback(fmt.Errorf("解析已注册 spec 失败: %w", err))
	}
	if !gotInfo.SameRuntime(info) {
		return rollback(fmt.Errorf("注册后的 sha256/args 与 spec 文件不一致（远端 sha=%s args=%d，本地 sha=%s args=%d）",
			shortSHA(gotInfo.SHA256), len(gotInfo.Args), shortSHA(info.SHA256), len(info.Args)))
	}
	fmt.Fprintf(deps.Out, "核对通过: sha=%s args=%d\n", shortSHA(gotInfo.SHA256), len(gotInfo.Args))

	if !opts.NoSmoke {
		timeout := 3 * time.Minute
		if err := deps.Smoke(ctx, id, timeout); err != nil {
			return rollback(fmt.Errorf("冒烟失败: %w", err))
		}
		fmt.Fprintln(deps.Out, "冒烟通过: 新会话完成一轮")
	}
	fmt.Fprintf(deps.Out, "已装载 %s\n", id)
	return nil
}

func sameSpec(a sched.CodegCustomAgent, want sched.CustomAgentSpecInfo) bool {
	info, err := sched.SummarizeCustomAgentSpec(a.Spec)
	if err != nil {
		return false
	}
	return info.SameRuntime(want)
}

func validateSpecMatchesID(raw json.RawMessage, id string) error {
	var doc struct {
		RegistryID string `json:"registryId"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("解析 registryId 失败: %w", err)
	}
	if doc.RegistryID == "" {
		return fmt.Errorf("spec 缺少 registryId")
	}
	if normalizeAgentID(doc.RegistryID) != id {
		return fmt.Errorf("spec 的 registryId=%q 与请求的 %q 不一致", doc.RegistryID, id)
	}
	return nil
}

func shortSHA(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}

// agentUnload 热卸载：守卫活会话 → delete → 核对 → 归档 spec；--purge 才清缓存/远端。
func agentUnload(ctx context.Context, deps *agentDeps, id string, opts agentOptions) error {
	id = normalizeAgentID(id)
	m, haveManifest, err := loadManifest(deps.ManifestPath)
	if err != nil {
		return err
	}
	resident := false
	if haveManifest {
		if e, ok := m.find(id); ok {
			resident = e.Resident
		}
	}
	if resident && !opts.Force {
		return fmt.Errorf("%s 是常驻 agent，拒绝卸载（确需卸载请加 -force）", id)
	}
	if resident && opts.Force {
		fmt.Fprintf(os.Stderr, "警告: 正在卸载常驻 agent %s\n", id)
	}

	if opts.Drain {
		if err := drainAgent(ctx, deps, id, opts); err != nil {
			return err
		}
	}

	live, err := deps.collectLive(ctx, id, opts.StaleAfter)
	if err != nil {
		return err
	}
	if len(live) > 0 {
		return fmt.Errorf("拒绝卸载 %s：仍有 %d 条活会话 %s；等它们结束，或用 --drain",
			id, len(live), formatLive(live))
	}

	before, err := deps.API.ListCustomAgents(ctx)
	if err != nil {
		return fmt.Errorf("读取注册表失败: %w", err)
	}
	_, existed := findRegistered(before, id)
	if existed {
		if err := deps.API.DeleteCustomAgent(ctx, id); err != nil {
			return err
		}
		fmt.Fprintf(deps.Out, "已注销 %s\n", id)
	} else {
		fmt.Fprintf(deps.Out, "%s 未注册，跳过注销\n", id)
	}

	after, err := deps.API.ListCustomAgents(ctx)
	if err != nil {
		return fmt.Errorf("核对注销结果失败: %w", err)
	}
	if _, still := findRegistered(after, id); still {
		return fmt.Errorf("注销后 %s 仍在注册表中", id)
	}

	archived, err := deps.archiveSpec(id)
	if err != nil {
		return err
	}
	if archived != "" {
		fmt.Fprintf(deps.Out, "spec 已归档: %s（未删除）\n", archived)
	} else {
		fmt.Fprintln(deps.Out, "没有活跃 spec 可归档")
	}

	if opts.Purge || opts.PurgeRemote {
		var adapter string
		if _, info, serr := readSpec(deps.disabledPath(id)); serr == nil {
			adapter = info.Adapter
		}
		if opts.Purge {
			cache := deps.cachePath(id)
			if _, err := os.Stat(cache); err == nil {
				if err := os.RemoveAll(cache); err != nil {
					return fmt.Errorf("清理缓存 %s 失败: %w", cache, err)
				}
				fmt.Fprintf(deps.Out, "已清缓存: %s\n", cache)
			} else {
				fmt.Fprintf(deps.Out, "无缓存可清: %s\n", cache)
			}
		}
		if adapter != "" && (opts.Purge || opts.PurgeRemote) {
			if err := deps.PurgeRemote(ctx, adapter); err != nil {
				return fmt.Errorf("清理远端产物 %s 失败: %w", adapter, err)
			}
			fmt.Fprintf(deps.Out, "已清远端产物: %s\n", adapter)
		}
	}
	fmt.Fprintf(deps.Out, "已卸载 %s（重装: bridge agent load %s）\n", id, id)
	return nil
}

// drainAgent 先禁新建会话，轮询到没有活会话为止。
func drainAgent(ctx context.Context, deps *agentDeps, id string, opts agentOptions) error {
	if err := deps.API.SetAgentEnabled(ctx, normalizeAgentType(id), false); err != nil {
		return fmt.Errorf("禁新建会话失败: %w", err)
	}
	fmt.Fprintf(deps.Out, "已禁新建会话（%s），等待活会话结束…\n", normalizeAgentType(id))
	deadline := deps.Now().Add(opts.DrainTimeout)
	poll := deps.Poll
	if poll <= 0 {
		poll = 5 * time.Second
	}
	for {
		live, err := deps.collectLive(ctx, id, opts.StaleAfter)
		if err != nil {
			return err
		}
		if len(live) == 0 {
			return nil
		}
		if !deps.Now().Before(deadline) {
			return fmt.Errorf("drain 超时（%s）仍有活会话 %s；%s 仍处于禁新建状态，可稍后重试 unload --drain",
				opts.DrainTimeout, formatLive(live), id)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

func formatLive(live []liveSession) string {
	parts := make([]string, 0, len(live))
	for _, s := range live {
		parts = append(parts, fmt.Sprintf("%s[%s]", s.ID, s.Source))
	}
	return strings.Join(parts, ", ")
}

// agentStatus 打印一个 agent 的全量状态。
func agentStatus(ctx context.Context, deps *agentDeps, id string, opts agentOptions) error {
	id = normalizeAgentID(id)
	m, haveManifest, err := loadManifest(deps.ManifestPath)
	if err != nil {
		return err
	}
	entry, inManifest := remoteAgentEntry{}, false
	if haveManifest {
		entry, inManifest = m.find(id)
	}

	out := map[string]any{"id": id}
	specFile := deps.specPath(id)
	adapter := ""
	if _, info, serr := readSpec(specFile); serr == nil {
		out["specFile"] = specFile
		out["adapter"] = info.Adapter
		adapter = info.Adapter
		out["sha256"] = info.SHA256
		out["args"] = info.Args
	} else if _, info, derr := readSpec(deps.disabledPath(id)); derr == nil {
		out["specFile"] = deps.disabledPath(id) + "（已归档）"
		out["adapter"] = info.Adapter
		adapter = info.Adapter
		out["sha256"] = info.SHA256
	} else {
		out["specFile"] = nil
	}
	if adapter == "" {
		if d, ok := agents.Get(id); ok {
			adapter = d.AdapterPath
		}
	}
	if adapter != "" && deps.RemoteVerify != nil {
		if stats, verr := deps.RemoteVerify(ctx, adapter); verr == nil {
			// 行永远完整：不可达/超时的后端带 Error+Failure 单独列出，
			// 整体不再退化成一条 "error: 没有可用的远端后端（503）"。
			out["remote"] = stats
			sum := summarizeRemote(stats)
			out["remoteTotal"] = sum.Total
			out["remotePresent"] = sum.Present
			if len(sum.Failed) > 0 {
				out["remoteFailed"] = sum.Failed
			}
			if len(sum.Missing) > 0 {
				out["remoteMissing"] = sum.Missing
			}
		} else {
			// 只有配置层错误（无远端后端 / -backend 不存在）才走到这里。
			out["remote"] = "error: " + verr.Error()
		}
	}
	if inManifest {
		out["resident"] = entry.Resident
		if entry.AutoUnloadAfterDays > 0 {
			out["autoUnloadAfterDays"] = entry.AutoUnloadAfterDays
		}
	}
	reg, regErr := deps.API.ListCustomAgents(ctx)
	if regErr == nil {
		if _, ok := findRegistered(reg, id); ok {
			out["registered"] = true
		} else {
			out["registered"] = false
		}
	} else {
		out["registered"] = "unknown(" + regErr.Error() + ")"
	}
	if en, ok, eerr := deps.isEnabled(ctx, id); eerr == nil {
		if ok {
			out["enabled"] = en
		} else {
			out["enabled"] = nil
		}
	}
	if live, lerr := deps.collectLive(ctx, id, opts.StaleAfter); lerr == nil {
		ids := make([]string, 0, len(live))
		for _, s := range live {
			ids = append(ids, s.ID)
		}
		out["liveSessions"] = ids
	}
	if t, ok := deps.lastUsed(id); ok {
		out["lastUsed"] = t.UTC().Format(time.RFC3339)
		out["idle"] = humanAge(deps.Now().Sub(t))
	}
	if _, err := os.Stat(deps.cachePath(id)); err == nil {
		out["cache"] = deps.cachePath(id)
	} else {
		out["cache"] = nil
	}

	if opts.JSON {
		enc := json.NewEncoder(deps.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w := tabwriter.NewWriter(deps.Out, 0, 4, 2, ' ', 0)
	for _, k := range keys {
		fmt.Fprintf(w, "%s:\t%v\n", k, out[k])
	}
	return w.Flush()
}

// agentReconcile 先消费 dash 写入的意向队列，再核对常驻 agent：
// spec 文件是事实来源，注册表缺失或不一致就重写；最后把注册态写回 status 文件，
// 让 dash 的 Agents 页不必直接调 codeg API 也能显示真实安装/加载状态。
func agentReconcile(ctx context.Context, deps *agentDeps, opts agentOptions) error {
	// 1) 消费队列。文件不存在时 ReadOps 返回空，视为无操作。
	st, stErr := agents.LoadStatusFile(deps.statusPath())
	if stErr != nil {
		st = &agents.AgentStatusFile{}
	}
	problems := consumeAgentOps(ctx, deps, opts, st)
	if err := agents.SaveStatusFile(deps.statusPath(), st); err != nil {
		fmt.Fprintf(deps.Out, "写状态文件 %s 失败: %v\n", deps.statusPath(), err)
		problems++
	}

	// 2) 原有常驻对账。
	m, haveManifest, err := loadManifest(deps.ManifestPath)
	if err != nil {
		return err
	}
	if !haveManifest {
		m = defaultManifest()
		if err := writeManifest(deps.ManifestPath, m); err != nil {
			return fmt.Errorf("写入默认清单失败: %w", err)
		}
		fmt.Fprintf(deps.Out, "已生成默认清单: %s\n", deps.ManifestPath)
	}

	// 逐后端远端状态按 adapter 记忆化：同一 adapter 在一次 reconcile 里只探一遍，
	// 既给非 resident 的只读检查用，也给 resident 的展示列用。
	remoteCache := map[string][]agents.RemoteStatus{}
	remoteErrCache := map[string]error{}
	verifyRemote := func(adapter string) ([]agents.RemoteStatus, error) {
		adapter = strings.TrimSpace(adapter)
		if adapter == "" || deps.RemoteVerify == nil {
			return nil, nil
		}
		if stats, ok := remoteCache[adapter]; ok {
			return stats, remoteErrCache[adapter]
		}
		stats, verr := deps.RemoteVerify(ctx, adapter)
		remoteCache[adapter] = stats
		remoteErrCache[adapter] = verr
		return stats, verr
	}

	reg, err := deps.API.ListCustomAgents(ctx)
	if err != nil {
		return fmt.Errorf("读取注册表失败: %w", err)
	}
	agentList, err := deps.API.ListAgents(ctx)
	if err != nil {
		return fmt.Errorf("读取 agent 开关失败: %w", err)
	}
	enabled := map[string]bool{}
	for _, a := range agentList {
		enabled[a.AgentType] = a.Enabled
	}

	residentErrs := map[string]string{}
	remoteErrs := map[string]string{}
	for _, a := range m.Agents {
		if !a.Resident {
			// 非 resident：只做轻量 verify（adapter stat），只报不装，
			// 避免按需 agent 被 reconcile 意外拉起。
			id := normalizeAgentID(a.RegistryID)
			adapter := a.Adapter
			if adapter == "" {
				if d, ok := agents.Get(id); ok {
					adapter = d.AdapterPath
				}
			}
			if adapter == "" || deps.RemoteVerify == nil {
				continue
			}
			stats, verr := verifyRemote(adapter)
			if verr != nil {
				fmt.Fprintf(deps.Out, "%-16s REMOTE ERROR %v\n", id, verr)
				remoteErrs[id] = verr.Error()
				problems++
				continue
			}
			sum := summarizeRemote(stats)
			for _, f := range sum.Failed {
				fmt.Fprintf(deps.Out, "%-16s REMOTE DEGRADED %s\n", id, f)
			}
			if sum.Present == 0 {
				msg := fmt.Sprintf("远端 adapter 不可用: %s（%s）", adapter, remoteSummaryText(stats))
				fmt.Fprintf(deps.Out, "%-16s REMOTE %s\n", id, msg)
				remoteErrs[id] = msg
				problems++
			} else {
				fmt.Fprintf(deps.Out, "%-16s REMOTE ok（%d/%d 个后端）\n", id, sum.Present, sum.Total)
				if len(sum.Failed) > 0 {
					// 可达后端正常，不可达后端只在面板上标注，不算 reconcile 失败。
					remoteErrs[id] = "部分后端不可达: " + strings.Join(sum.Failed, "; ")
				}
			}
			upsertAgentStatus(st, id, func(r *agents.AgentStatusRec) { r.Remote = stats })
			continue
		}
		id := normalizeAgentID(a.RegistryID)
		registered, isReg := findRegistered(reg, id)

		raw, info, specFile, serr := deps.readSpecOrRestore(&registered, isReg, id)
		if serr != nil {
			fmt.Fprintf(deps.Out, "%-16s ERROR %v\n", id, serr)
			residentErrs[id] = serr.Error()
			problems++
			continue
		}

		action := ""
		switch {
		case !isReg:
			if err := deps.API.SaveCustomAgent(ctx, raw); err != nil {
				fmt.Fprintf(deps.Out, "%-16s ERROR save: %v\n", id, err)
				residentErrs[id] = "save: " + err.Error()
				problems++
				continue
			}
			action = "registered"
		default:
			gotInfo, perr := sched.SummarizeCustomAgentSpec(registered.Spec)
			if perr != nil || !gotInfo.SameRuntime(info) {
				if err := deps.API.SaveCustomAgent(ctx, raw); err != nil {
					fmt.Fprintf(deps.Out, "%-16s ERROR save: %v\n", id, err)
					residentErrs[id] = "save: " + err.Error()
					problems++
					continue
				}
				action = "updated"
			}
		}
		if !enabled[normalizeAgentType(id)] {
			if err := deps.API.SetAgentEnabled(ctx, normalizeAgentType(id), true); err != nil {
				fmt.Fprintf(deps.Out, "%-16s ERROR enable: %v\n", id, err)
				residentErrs[id] = "enable: " + err.Error()
				problems++
				continue
			}
			if action == "" {
				action = "enabled"
			} else {
				action += "+enabled"
			}
		}

		after, lerr := deps.API.ListCustomAgents(ctx)
		if lerr != nil {
			fmt.Fprintf(deps.Out, "%-16s ERROR verify: %v\n", id, lerr)
			residentErrs[id] = "verify: " + lerr.Error()
			problems++
			continue
		}
		got, ok := findRegistered(after, id)
		if !ok {
			fmt.Fprintf(deps.Out, "%-16s ERROR 核对失败：save 后仍不在注册表\n", id)
			residentErrs[id] = "核对失败：save 后仍不在注册表"
			problems++
			continue
		}
		gotInfo, perr := sched.SummarizeCustomAgentSpec(got.Spec)
		if perr != nil || !gotInfo.SameRuntime(info) {
			fmt.Fprintf(deps.Out, "%-16s ERROR 核对失败：sha/args 不一致\n", id)
			residentErrs[id] = "核对失败：sha/args 不一致"
			problems++
			continue
		}
		if action == "" {
			action = "ok"
		}
		fmt.Fprintf(deps.Out, "%-16s %-16s spec=%s sha=%s args=%d\n",
			id, action, filepath.Base(specFile), shortSHA(info.SHA256), len(info.Args))
		// 展示用：逐后端 adapter 状态（resident 只读探测、不 ensure），
		// 不可达后端单独标，不影响本次对账结论。
		if stats, verr := verifyRemote(info.Adapter); verr == nil && len(stats) > 0 {
			if sum := summarizeRemote(stats); len(sum.Failed) > 0 {
				fmt.Fprintf(deps.Out, "%-16s REMOTE DEGRADED %s\n", id, strings.Join(sum.Failed, "; "))
			}
			upsertAgentStatus(st, id, func(r *agents.AgentStatusRec) { r.Remote = stats })
		}
	}

	// 3) 用最新注册表刷新所有已知 agent 的注册态，dash 只读 status 文件。
	if finalReg, ferr := deps.API.ListCustomAgents(ctx); ferr == nil {
		for _, a := range m.Agents {
			id := normalizeAgentID(a.RegistryID)
			regState := agents.RegUnloaded
			if _, ok := findRegistered(finalReg, id); ok {
				regState = agents.RegLoaded
			}
			resident := a.Resident
			errMsg, hasErr := residentErrs[id]
			upsertAgentStatus(st, id, func(r *agents.AgentStatusRec) {
				r.Registration = regState
				if resident {
					if hasErr {
						r.Error = errMsg
					} else {
						r.Error = ""
					}
				} else if msg, bad := remoteErrs[id]; bad {
					r.Error = msg
				}
			})
		}
		for _, a := range finalReg {
			upsertAgentStatus(st, normalizeAgentID(a.RegistryID), func(r *agents.AgentStatusRec) {
				r.Registration = agents.RegLoaded
			})
		}
	} else {
		fmt.Fprintf(deps.Out, "刷新注册态失败: %v\n", ferr)
		problems++
	}
	if err := agents.SaveStatusFile(deps.statusPath(), st); err != nil {
		fmt.Fprintf(deps.Out, "写状态文件 %s 失败: %v\n", deps.statusPath(), err)
		problems++
	}

	if problems > 0 {
		return fmt.Errorf("reconcile 完成，%d 项失败", problems)
	}
	fmt.Fprintln(deps.Out, "reconcile 完成，常驻 agent 全部一致")
	return nil
}

// consumeAgentOps 按文件顺序消费所有 pending op；跳过其他状态以实现幂等。
// 返回失败条数（成功执行的 op 不影响 reconcile 的退出码）。
func consumeAgentOps(ctx context.Context, deps *agentDeps, opts agentOptions, st *agents.AgentStatusFile) int {
	path := deps.opsPath()
	ops, err := agents.ReadOps(path, 0)
	if err != nil {
		fmt.Fprintf(deps.Out, "读取 op 队列失败: %v\n", err)
		return 1
	}
	if len(ops) == 0 {
		return 0
	}
	// ReadOps 返回新在前；执行要按入队顺序。
	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}

	var problems int
	for _, op := range ops {
		if op.Status != agents.OpPending {
			continue
		}
		id := normalizeAgentID(op.RegistryID)
		found, err := agents.UpdateOpStatus(path, op.ID, agents.OpRunning, "", "")
		if err != nil {
			fmt.Fprintf(deps.Out, "%-16s op %s 标记 running 失败: %v\n", id, op.ID, err)
			problems++
			continue
		}
		if !found {
			// 队列被重写/该条已消失：跳过，保持幂等。
			continue
		}

		result, runErr := executeAgentOp(ctx, deps, opts, op)
		if runErr != nil {
			if _, uerr := agents.UpdateOpStatus(path, op.ID, agents.OpFailed, "", runErr.Error()); uerr != nil {
				fmt.Fprintf(deps.Out, "%-16s op %s 写回 failed 失败: %v\n", id, op.ID, uerr)
			}
			fmt.Fprintf(deps.Out, "%-16s op %s %s FAILED: %v\n", id, op.ID, op.Kind, runErr)
			upsertAgentStatus(st, id, func(r *agents.AgentStatusRec) { r.Error = runErr.Error() })
			problems++
			continue
		}
		if _, uerr := agents.UpdateOpStatus(path, op.ID, agents.OpDone, result, ""); uerr != nil {
			fmt.Fprintf(deps.Out, "%-16s op %s 写回 done 失败: %v\n", id, op.ID, uerr)
			problems++
		}
		regState := ""
		switch op.Kind {
		case agents.OpCreate, agents.OpLoad:
			regState = agents.RegLoaded
		case agents.OpUnload, agents.OpPurge:
			regState = agents.RegUnloaded
		}
		upsertAgentStatus(st, id, func(r *agents.AgentStatusRec) {
			if regState != "" {
				r.Registration = regState
			}
			r.Error = ""
		})
		fmt.Fprintf(deps.Out, "%-16s op %s %s done %s\n", id, op.ID, op.Kind, result)
	}
	return problems
}

// executeAgentOp 把一条 op 分派到既有实现；不另写安装/注册/卸载逻辑。
func executeAgentOp(ctx context.Context, deps *agentDeps, opts agentOptions, op agents.Op) (string, error) {
	id := normalizeAgentID(op.RegistryID)
	switch op.Kind {
	case agents.OpCreate:
		return runCreateOp(ctx, deps, op)
	case agents.OpLoad:
		if err := agentLoad(ctx, deps, id, opts); err != nil {
			return "", err
		}
		return "loaded", nil
	case agents.OpUnload:
		o := opts
		o.Drain = boolArg(op.Args, "drain")
		o.Purge = boolArg(op.Args, "purge")
		o.PurgeRemote = boolArg(op.Args, "purge_remote") || boolArg(op.Args, "purge-remote")
		if err := agentUnload(ctx, deps, id, o); err != nil {
			return "", err
		}
		return "unloaded", nil
	case agents.OpPurge:
		o := opts
		o.Drain = boolArg(op.Args, "drain")
		o.Purge = true // unload + 清本地缓存/远端产物
		if err := agentUnload(ctx, deps, id, o); err != nil {
			return "", err
		}
		return "purged", nil
	case agents.OpResident:
		want, ok := op.Args["resident"].(bool)
		if !ok {
			return "", fmt.Errorf("resident 操作需要 args.resident=true/false")
		}
		if err := deps.setResident(id, want); err != nil {
			return "", err
		}
		return fmt.Sprintf("resident=%v", want), nil
	default:
		return "", fmt.Errorf("未知操作类型 %q", op.Kind)
	}
}

// runCreateOp 走与 CLI 相同的自动创建流水线，并把 manifest 指向当前 deps。
func runCreateOp(ctx context.Context, deps *agentDeps, op agents.Op) (string, error) {
	resident, _ := op.Args["resident"].(bool)
	opts := agents.CreateOptions{
		Resident:     resident,
		ManifestPath: deps.ManifestPath,
		Logf:         func(format string, a ...any) { fmt.Fprintf(deps.Out, "  "+format+"\n", a...) },
	}
	// API key 可以由 op 显式提供（测试/排障），否则走既有的 env/文件解析。
	if key, ok := op.Args["api_key"].(string); ok {
		opts.AuthKey = key
	}
	res, err := runAgentCreate(ctx, normalizeAgentID(op.RegistryID), opts)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("adapter=%s spec=%s registered=%v", res.Installed, res.SpecPath, res.Registered), nil
}

// setResident 只改 manifest 的 resident 字段，保留 adapter/pin/note 等其他列。
func (d *agentDeps) setResident(id string, want bool) error {
	mf, err := agents.LoadManifest(d.ManifestPath)
	if err != nil {
		return err
	}
	entry, ok := mf.Get(id)
	if !ok {
		entry = agents.ManifestAgent{RegistryID: id}
		if _, info, serr := readSpec(d.specPath(id)); serr == nil {
			entry.Adapter = info.Adapter
		}
	}
	entry.Resident = want
	mf.Upsert(entry)
	return agents.SaveManifest(d.ManifestPath, mf)
}

// upsertAgentStatus 按 registry id 合并一条状态记录，保留未涉及的字段。
func upsertAgentStatus(st *agents.AgentStatusFile, id string, mutate func(*agents.AgentStatusRec)) {
	id = normalizeAgentID(id)
	for i := range st.Agents {
		if normalizeAgentID(st.Agents[i].RegistryID) == id {
			mutate(&st.Agents[i])
			return
		}
	}
	rec := agents.AgentStatusRec{RegistryID: id}
	mutate(&rec)
	st.Agents = append(st.Agents, rec)
}

// boolArg 读取 op.Args 里的布尔参数，缺失或类型不对都按 false。
func boolArg(args map[string]any, key string) bool {
	if args == nil {
		return false
	}
	v, ok := args[key].(bool)
	return ok && v
}

// readSpecOrRestore 读常驻 agent 的 spec；文件缺失时用注册表里的 spec 反写回文件。
func (d *agentDeps) readSpecOrRestore(registered *sched.CodegCustomAgent, isReg bool, id string) (json.RawMessage, sched.CustomAgentSpecInfo, string, error) {
	path := d.specPath(id)
	if raw, info, err := readSpec(path); err == nil {
		return raw, info, path, nil
	}
	if !isReg {
		return nil, sched.CustomAgentSpecInfo{}, "", fmt.Errorf("spec 文件与注册表都缺失")
	}
	body, err := buildSaveBody(*registered)
	if err != nil {
		return nil, sched.CustomAgentSpecInfo{}, "", fmt.Errorf("从注册表重建 spec 失败: %w", err)
	}
	info, err := sched.SummarizeCustomAgentSpec(registered.Spec)
	if err != nil {
		return nil, sched.CustomAgentSpecInfo{}, "", err
	}
	if err := os.MkdirAll(d.StateDir, 0o755); err != nil {
		return nil, sched.CustomAgentSpecInfo{}, "", err
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return nil, sched.CustomAgentSpecInfo{}, "", fmt.Errorf("回写 spec 文件失败: %w", err)
	}
	fmt.Fprintf(d.Out, "已从注册表恢复 spec 文件: %s\n", path)
	return json.RawMessage(body), info, path, nil
}

// codegCLITimeout 把 Go duration 转成 codeg-cli 接受的单一单位（秒）。
// 不要用 timeout.String()：3 分钟会输出 3m0s，被 codeg-cli 拒绝（exit 2）。
func codegCLITimeout(d time.Duration) string {
	if d <= 0 {
		d = 3 * time.Minute
	}
	secs := int64(d / time.Second)
	if secs < 1 {
		secs = 1
	}
	return strconv.FormatInt(secs, 10) + "s"
}

// defaultSmoke 用 codeg-cli 派一个只读小任务，确认新会话能跑完一轮。
func defaultSmoke(ctx context.Context, agentID string, timeout time.Duration) error {
	bin, err := exec.LookPath("codeg-cli")
	if err != nil {
		return fmt.Errorf("未找到 codeg-cli，无法冒烟（可用 -no-smoke 跳过）: %w", err)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "run",
		"-a", normalizeAgentType(agentID),
		"-w", os.TempDir(),
		"--timeout", codegCLITimeout(timeout),
		"--no-stdin", "--no-color", "-q",
		"-p", "Reply with exactly: OK")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("codeg-cli 退出失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// remoteProbeTimeout 是单个后端 adapter 探测的上限。status 表不能因为
// 一个后端挂死而无限等待：探测按后端并发、各自超时，失败只标自己那一行。
var remoteProbeTimeout = 8 * time.Second

// remoteStatFunc 探测单后端 adapter 是否存在（可注入，便于单测）。
type remoteStatFunc func(ctx context.Context, b client.Backend, adapter string) (bool, error)

// statAdapterOnBackend 是默认的单后端探测：直接打该后端 relay 的 /v1/fs/stat。
func statAdapterOnBackend(ctx context.Context, b client.Backend, adapter string) (bool, error) {
	st, err := client.New(b).Stat(ctx, adapter)
	if err != nil {
		return false, err
	}
	return st.Exists, nil
}

// probeRemoteAdapters 并发探测全部目标后端，返回与 backends 一一对应的行。
//
// 逐后端降级（本 lane 的核心保证）：任何后端失败只写进它自己那行
// （Error/Failure/StatusCode），本函数不因单个、部分甚至全部后端失败而返回
// 错误——整体视图始终按后端逐条展示，不会被一个 503 拖成一条总错误。
func probeRemoteAdapters(ctx context.Context, adapter string, backends []client.Backend, timeout time.Duration, stat remoteStatFunc) []agents.RemoteStatus {
	rows := make([]agents.RemoteStatus, len(backends))
	var wg sync.WaitGroup
	for i := range backends {
		b := backends[i]
		rows[i] = agents.RemoteStatus{Backend: b.Name, Adapter: adapter}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			exists, err := stat(cctx, b, adapter)
			if err != nil {
				cls := client.FailureOf(err)
				if cctx.Err() == context.DeadlineExceeded {
					cls = client.FailTimeout
				}
				markRemoteFailure(&rows[i], err.Error(), cls, statusCodeOf(err))
				return
			}
			rows[i].Exists = exists
			if !exists {
				rows[i].Error = "adapter 不存在"
			}
		}()
	}
	wg.Wait()
	return rows
}

// markRemoteFailure 把一次探测失败写进单行；超时单独标出来，便于面板/CLI
// 区分“后端回 503”和“后端根本不应答”两种完全不同的排障方向。
func markRemoteFailure(row *agents.RemoteStatus, reason, failure string, status int) {
	if strings.TrimSpace(reason) == "" {
		reason = "探测失败"
	}
	if failure == client.FailTimeout {
		reason = "探测超时: " + reason
	}
	row.Error = reason
	row.Failure = failure
	row.StatusCode = status
}

// statusCodeOf 取 HTTP 状态码；非 HTTP 错误（超时/拒连）返回 0。
func statusCodeOf(err error) int {
	var he *client.HTTPStatusError
	if errors.As(err, &he) {
		return he.Code
	}
	return 0
}

// configuredRemoteBackends 列出本次要用远端后端：全部配置里的远端后端（保持配置顺序），
// 可用 -backend 缩小到单个。
//
// 刻意不再走 preflight.Choose：预检是给“派活”用的，会把不健康/503/饱和的
// 后端从 Ordered 里剔掉。status 是展示，剔掉就等于让不可达后端消失，只剩
// 一条“没有可用的远端后端”的总错误——正是要修复的系统性展示缺陷。
func configuredRemoteBackends(cfg router.Config, want string) ([]client.Backend, error) {
	want = strings.TrimSpace(want)
	out := make([]client.Backend, 0, len(cfg.Backends))
	found := false
	for _, b := range cfg.Backends {
		if want != "" && b.Name != want {
			continue
		}
		found = true
		if b.Local {
			if want != "" {
				return nil, fmt.Errorf("后端 %q 是本机后端，remote 只探远端执行端", want)
			}
			continue
		}
		out = append(out, b)
	}
	if want != "" && !found {
		return nil, fmt.Errorf("未找到后端 %q", want)
	}
	if len(out) == 0 {
		return nil, errors.New("配置里没有远端后端")
	}
	return out, nil
}

// remoteSummary 汇总逐后端探测结果：Present 为 adapter 存在的后端数，
// Failed 为探测失败（不可达/超时/HTTP 错）的后端，Missing 为探测成功但
// adapter 不存在的后端。调用方据此“可达的正常展示，不可达的单独标注”，
// 不再用单个错误吞掉整张表。
type remoteSummary struct {
	Total   int
	Present int
	Failed  []string
	Missing []string
}

func summarizeRemote(stats []agents.RemoteStatus) remoteSummary {
	var s remoteSummary
	s.Total = len(stats)
	for _, r := range stats {
		switch {
		case r.Failure != "":
			s.Failed = append(s.Failed, r.Backend+": "+r.Error)
		case r.Exists:
			s.Present++
		default:
			s.Missing = append(s.Missing, r.Backend)
		}
	}
	return s
}

// remoteSummaryText 把逐后端结果压成一行人类可读的原因，供“一个都不可用”
// 的报错和面板的降级备注用：每个后端一条，可达后端显式标 ok。
func remoteSummaryText(stats []agents.RemoteStatus) string {
	parts := make([]string, 0, len(stats))
	for _, r := range stats {
		switch {
		case r.Error != "":
			parts = append(parts, r.Backend+": "+r.Error)
		case r.Exists:
			parts = append(parts, r.Backend+": ok")
		default:
			parts = append(parts, r.Backend+": adapter 不存在")
		}
	}
	if len(parts) == 0 {
		return "没有远端后端结果"
	}
	return strings.Join(parts, "; ")
}

// defaultRemoteVerify 逐后端探测 adapter，绝不因单个/部分后端失败而整体报错。
//
// 返回 error 只表示“配置层没法探”（没有远端后端 / -backend 不存在 / 本机后端），
// 后端不可达一律落在对应行的 Error+Failure 上，调用方按行展示。
func defaultRemoteVerify(cfgPath, backend string) func(context.Context, string) ([]agents.RemoteStatus, error) {
	return func(ctx context.Context, adapter string) ([]agents.RemoteStatus, error) {
		adapter = strings.TrimSpace(adapter)
		if adapter == "" {
			return nil, nil
		}
		rt := mustRouter(cfgPath)
		backends, err := configuredRemoteBackends(rt.Config(), backend)
		if err != nil {
			return nil, err
		}
		return probeRemoteAdapters(ctx, adapter, backends, remoteProbeTimeout, statAdapterOnBackend), nil
	}
}

// verifyAdapters 把多个后端的 stat 结果聚合成 RemoteStatus（纯函数便于单测）。
// defaultRemoteEnsure 按内嵌工件清单 ensure 远端 adapter；已存在时只 stat。
func defaultRemoteEnsure(cfgPath, backend string) func(context.Context, string) error {
	return func(ctx context.Context, adapter string) error {
		adapter = strings.TrimSpace(adapter)
		if adapter == "" {
			return nil
		}
		m, src, err := artifact.LoadOrDefault("")
		if err != nil {
			return fmt.Errorf("读取工件清单: %w", err)
		}
		specs := m.SpecsFor([]string{adapter})
		if len(specs) == 0 {
			return fmt.Errorf("%s 不在 agent 工件清单 %s 中；请把它加入 internal/artifact/agents.json 或修正 driver AdapterPath", adapter, src)
		}
		target, why, err := chooseArtifactBackend(cfgPath, backend, true)
		if err != nil {
			return fmt.Errorf("选择执行端失败: %w（%s）", err, why)
		}
		c := client.New(target.Backend)
		if st, serr := c.Stat(ctx, adapter); serr == nil && st.Exists {
			return nil
		}
		if _, err := artifact.Ensure(ctx, c, m.Subset(specs), artifact.EnsureOptions{Cwd: "/tmp", Timeout: 20 * time.Minute}); err != nil {
			return err
		}
		st, err := c.Stat(ctx, adapter)
		if err != nil {
			return fmt.Errorf("安装后探测 %s: %w", adapter, err)
		}
		if !st.Exists {
			return fmt.Errorf("安装后仍找不到 %s", adapter)
		}
		return nil
	}
}

// defaultRemoteCheck 用预检选端，再 stat 远端 adapter 路径。
func defaultRemoteCheck(cfgPath, backend string, now func() time.Time) func(context.Context, string) (bool, string, error) {
	return func(ctx context.Context, adapter string) (bool, string, error) {
		if strings.TrimSpace(adapter) == "" {
			return true, "spec 未声明 adapter", nil
		}
		target, why, err := chooseArtifactBackend(cfgPath, backend, true)
		if err != nil {
			return false, "", fmt.Errorf("选择执行端失败: %w（%s）", err, why)
		}
		c := client.New(target.Backend)
		st, err := c.Stat(ctx, adapter)
		if err != nil {
			return false, target.Backend.Name, fmt.Errorf("检查 %s 失败: %w", adapter, err)
		}
		return st.Exists, target.Backend.Name, nil
	}
}

// defaultPurgeRemote 删除执行端工作根下的 <adapter>；只允许该根下的路径。
// Unix 用 rm -rf /tmp；Windows 用 cmd.exe 的 rmdir，cwd 用工作根。
func defaultPurgeRemote(cfgPath, backend string) func(context.Context, string) error {
	return func(ctx context.Context, adapter string) error {
		adapter = strings.TrimSpace(adapter)
		target, why, err := chooseArtifactBackend(cfgPath, backend, true)
		if err != nil {
			return fmt.Errorf("选择执行端失败: %w（%s）", err, why)
		}
		work := "/work"
		win := target.Health.OS == "windows"
		if win {
			work = "C:\\work"
		}
		prefix := strings.TrimRight(work, `\/`) + "/"
		check := adapter
		if win {
			prefix = strings.TrimRight(work, `\/`) + `\`
			check = strings.ReplaceAll(adapter, "/", `\`)
		}
		if !strings.HasPrefix(strings.ToLower(check), strings.ToLower(prefix)) {
			return fmt.Errorf("拒绝删除 %q：只允许 %s 下的远端产物", adapter, prefix)
		}
		c := client.New(target.Backend)
		var code int
		if win {
			code, err = c.Exec(ctx, client.ExecReq{
				Argv: []string{"cmd.exe", "/d", "/s", "/c", "rmdir", "/s", "/q", adapter},
				Cwd:  work, TimeoutS: 60,
			}, nil)
		} else {
			code, err = c.Exec(ctx, client.ExecReq{Argv: []string{"rm", "-rf", adapter}, Cwd: "/tmp", TimeoutS: 60}, nil)
		}
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("删除 %s 退出码 %d", adapter, code)
		}
		return nil
	}
}

// cmdAgentCreate 执行自动创建流水线。
//
// 参数约定与 executor/session 一致：子命令之后第一个 token 是 agent id，
// 其余是 flag（`bridge agent create codebuddy-remote -dry-run`）。
// 不能用 "parse 全部再取 fs.Arg(0)"：Go flag 遇首个非 flag 即停，
// id 之后的 flag 会被静默吞掉（曾导致 -dry-run 失效、误注册到真实 codeg）。
func cmdAgentCreate(args []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "用法: bridge agent create <id> [flags]（id 必须紧跟 create）")
		os.Exit(2)
	}
	id := args[0]
	fs := flag.NewFlagSet("agent create", flag.ExitOnError)
	resident := fs.Bool("resident", false, "登记为常驻（默认按需）")
	skipRegister := fs.Bool("skip-register", false, "只渲染 spec，不注册")
	dryRun := fs.Bool("dry-run", false, "只探测与打印计划，不安装/不注册/不写盘")
	apiKey := fs.String("api-key", "", "直接提供网关 key（否则读环境或 env 文件）")
	prefix := fs.String("prefix", "", "隔离安装前缀（默认 ~/.local/share/bridge/agents/<id>）")
	manifest := fs.String("manifest", "", "manifest 路径")
	timeout := fs.Duration("timeout", 8*time.Minute, "整体超时")
	fs.Parse(args[1:])

	if _, err := agents.MustGet(id); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	opts := agents.CreateOptions{
		Prefix:       *prefix,
		AuthKey:      *apiKey,
		SkipRegister: *skipRegister,
		DryRun:       *dryRun,
		Resident:     *resident,
		ManifestPath: *manifest,
		Logf:         func(format string, a ...any) { fmt.Printf("  "+format+"\n", a...) },
	}
	// 远端工件：注册前 ensure，失败不注册。
	remoteEnsure := defaultRemoteEnsure("", "")
	opts.RemoteEnsure = func(ctx context.Context, d agents.Driver) error {
		return remoteEnsure(ctx, d.AdapterPath)
	}

	fmt.Printf("bridge agent create %s\n", id)
	res, err := runAgentCreate(ctx, id, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n创建失败: %v\n", err)
		os.Exit(1)
	}

	// 摘要。
	fmt.Printf("\n完成：\n")
	fmt.Printf("  adapter   : %s\n", res.Installed)
	if res.NodeVer != "" {
		fmt.Printf("  node      : %s\n", res.NodeVer)
	}
	fmt.Printf("  spec      : %s\n", res.SpecPath)
	if res.Registered {
		fmt.Printf("  注册      : 已注册（已在 acp_list_custom_agents 核对）\n")
	} else {
		fmt.Printf("  注册      : 跳过\n")
	}
	if res.Smoke.OK {
		fmt.Printf("  冒烟      : 通过（tool_calls=%d, stop=%s）\n", res.Smoke.ToolCalls, res.Smoke.StopReason)
	} else if res.Manifest != "" {
		fmt.Printf("  冒烟      : —\n")
	}
	if res.Manifest != "" {
		fmt.Printf("  manifest  : %s\n", res.Manifest)
	}
}

// runAgentCreate 是 CLI 与 reconcile 共用的创建入口：补上注册后端后跑完整流水线。
// 复用 agents.Create，绝不另写一套安装/注册逻辑。
func runAgentCreate(ctx context.Context, id string, opts agents.CreateOptions) (agents.CreateResult, error) {
	if _, err := agents.MustGet(id); err != nil {
		return agents.CreateResult{}, err
	}
	// 注册后端：dry-run / skip-register 不需要 codeg；需要时再发现（发现不了就报错）。
	if !opts.DryRun && !opts.SkipRegister && opts.Registrar == nil {
		reg, err := agents.DiscoverCodeg("/proc")
		if err != nil {
			return agents.CreateResult{}, fmt.Errorf("无法连接本地 codeg API（:3080 服务 token）：%w；提示：注册步骤需要 codeg-server 在本机运行，离线只想验证到 spec 可用 -skip-register", err)
		}
		opts.Registrar = reg
	}
	return agents.Create(ctx, id, opts)
}
