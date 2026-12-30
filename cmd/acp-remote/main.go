package main

// acp-remote 把 ACP adapter 的 stdio 代理到 bridge 执行端。
//
// 用法示例：
//   acp-remote -backend colab -cwd /home/collin/bridge \
//     -adapter /work/acp-bun/claude-agent-acp \
//     -env ANTHROPIC_AUTH_TOKEN,ANTHROPIC_BASE_URL,... \
//     -set CLAUDE_CODE_EXECUTABLE=/work/acp-bun/claude
//
// 本地只保留一个 Go 进程和 WS 连接；adapter/CLI 全部在远端执行。
// 作为 codeg custom agent 的 command 使用时，codeg 的 agent 环境会进入本进程，
// 由 -env 列表白名单式转发到远端，避免把无关变量带过去。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stickland1101/bridge/internal/agents"
	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/artifact"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/laneinbox"
	"github.com/stickland1101/bridge/internal/mcpbridge"
	"github.com/stickland1101/bridge/internal/pathmap"
	"github.com/stickland1101/bridge/internal/pathrewrite"
	"github.com/stickland1101/bridge/internal/piauth"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/procsample"
	"github.com/stickland1101/bridge/internal/procutil"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/remotepath"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	sessiontmp "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

func redactSecrets(s string) string {
	return tasklog.RedactSecrets(s)
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// hasSecretEnv 判断一组 KEY=VALUE 里是否有需要避开 argv 的敏感项。
func hasSecretEnv(pairs []string) bool {
	for _, p := range pairs {
		if tasklog.HasSecretKV(p) {
			return true
		}
	}
	return false
}

// defaultEnvFrom 返回轮换 env 文件的默认路径。
//
// 优先级：ACP_REMOTE_ENV_FILE > ~/.config/bridge/acp-remote.env（存在时）。
// 这样运维只要替换这个 0600 文件即可轮换密钥，不用重写 codeg custom-agent
// spec；空值表示不启用。
func defaultEnvFrom() string {
	if v := strings.TrimSpace(os.Getenv("ACP_REMOTE_ENV_FILE")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	p := filepath.Join(home, ".config", "bridge", "acp-remote.env")
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

// collectEnvPairs 按白名单收集 KEY=VALUE。优先级：0600 env 文件 > settings.json
// 原配置 > 进程环境；-set 仍由调用方追加在最后，可做一次性覆盖。
func collectEnvPairs(keys []string, fileEnv map[string]string, settingsEnv map[string]string, lookup func(string) (string, bool)) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if v, ok := fileEnv[k]; ok {
			out = append(out, k+"="+v)
			continue
		}
		if v, ok := settingsEnv[k]; ok {
			out = append(out, k+"="+v)
			continue
		}
		if v, ok := lookup(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// settingsSecretKeys 是绝不从 settings.json 转发的键：密钥只走 0600 env 文件。
var settingsSecretKeys = map[string]bool{
	"ANTHROPIC_AUTH_TOKEN": true,
	"ANTHROPIC_API_KEY":    true,
}

// defaultSettingsPath 返回 claude 原配置 settings.json 的默认路径。
//
// 优先级：ACP_REMOTE_SETTINGS > ~/.claude/settings.json。空值表示不启用。
func defaultSettingsPath() string {
	if v := strings.TrimSpace(os.Getenv("ACP_REMOTE_SETTINGS")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// loadSettingsEnv 读取 claude 原配置 settings.json 的 env 块。
//
// 原配置配好后 remote 不用再配模型：这里读出的模型变量优先于 codeg spec 注入
// 的进程环境，但低于 0600 env 文件；密钥键永不转发（密钥只走 env 文件）。
// 文件不存在返回空 map（不报错，退回 spec 的进程环境）；空路径同理。
func loadSettingsEnv(path string) (map[string]string, error) {
	out := map[string]string{}
	path = strings.TrimSpace(path)
	if path == "" {
		return out, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	var doc struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	for k, v := range doc.Env {
		if !envNameRe.MatchString(k) || settingsSecretKeys[k] {
			continue
		}
		s, ok := v.(string)
		if !ok {
			continue
		}
		out[k] = s
	}
	return out, nil
}

// loadEnvFile 读取本地 KEY=VALUE 文件（组/其他用户可读即拒绝）。
//
// 目的不是“再造一个明文配置”，而是让轮换发生在 codeg custom-agent spec
// 之外：spec 里只留 non-secret 的 -set，密钥放 ~/.config/bridge/acp-remote.env
// （0600，可由 vault/部署工具生成）。空路径返回空 map。
func loadEnvFile(path string) (map[string]string, error) {
	out := map[string]string{}
	path = strings.TrimSpace(path)
	if path == "" {
		return out, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("权限必须是 0600（当前 %04o）", st.Mode().Perm())
	}
	if st.Size() > 64<<10 {
		return nil, fmt.Errorf("文件过大（%d bytes，上限 64KiB）", st.Size())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || !envNameRe.MatchString(k) {
			return nil, fmt.Errorf("第 %d 行不是合法 KEY=VALUE", i+1)
		}
		if strings.ContainsAny(v, "\n\r\x00") {
			return nil, fmt.Errorf("第 %d 行含换行/NUL", i+1)
		}
		out[k] = unquoteEnvValue(v)
	}
	return out, nil
}

// unquoteEnvValue 解析 env 文件里常见的 'single quoted' 形式。
// 与 renderEnvFile 的 `'\”` 转义对应；双引号只去掉外层，不做 shell 展开。
func unquoteEnvValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 2 {
		return v
	}
	switch {
	case v[0] == '\'' && v[len(v)-1] == '\'':
		return strings.ReplaceAll(v[1:len(v)-1], `'\''`, `'`)
	case v[0] == '"' && v[len(v)-1] == '"':
		return v[1 : len(v)-1]
	}
	return v
}

// renderEnvFile 生成可被 POSIX sh `source` 的 0600 env 文件。
//
// 单引号内的字面量最安全；值里的单引号按 shell 习惯写成 '\”。
// 拒绝换行/NUL：env 值不应包含它们，放进去会变成注入点。
func renderEnvFile(pairs []string) ([]byte, error) {
	var b strings.Builder
	b.WriteString("# generated by acp-remote; deleted by the wrapper after exit\n")
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || !envNameRe.MatchString(k) {
			return nil, fmt.Errorf("非法环境变量: %q", p)
		}
		if strings.ContainsAny(v, "\n\r\x00") {
			return nil, fmt.Errorf("环境变量 %s 含换行/NUL", k)
		}
		v = strings.ReplaceAll(v, "'", `'\''`)
		b.WriteString("export ")
		b.WriteString(k)
		b.WriteString("='")
		b.WriteString(v)
		b.WriteString("'\n")
	}
	return []byte(b.String()), nil
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func defaultConfigPath() string {
	if v := os.Getenv("BRIDGE_CONFIG"); v != "" {
		return v
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return filepath.Join(u.HomeDir, ".config", "bridge", "backends.json")
	}
	return "/etc/bridge/backends.json"
}

// pickRemote 在建立会话前做统一预检：健康、槽位、内存/负载、Colab 租约
// 临期/排空/冷却。过去这里只按名字取配置，relay 空载时直接 503，codeg 侧
// 只能看到一句 “Internal error”。
func pickRemote(rt *router.Router, ctx context.Context, want string,
	opts preflight.Options, fallback bool, trace string) (client.Backend, preflight.Target, error) {
	pol := acpPolicy()
	mgr := sched.NewManager(pol, sched.OpenStore(""))
	if opts.Routing == nil {
		opts.Routing = &pol.Routing
	}
	if isAutoBackend(want) {
		if strings.EqualFold(strings.TrimSpace(want), "auto") {
			opts.Want = ""
		}
		want = ""
	}
	if want != "" {
		plan, err := preflight.PreflightOne(ctx, rt, mgr, want, opts)
		if err != nil {
			return client.Backend{}, preflight.Target{}, err
		}
		if plan.OK() {
			logDispatchDecision(trace, plan)
			return plan.Target.Backend, plan.Target, nil
		}
		if !fallback {
			logDispatchDecision(trace, plan)
			return client.Backend{}, preflight.Target{}, fmt.Errorf(
				"%s 未通过预检：%s（trace=%s）", want, plan.Rejected[want], trace)
		}
		opts.Want = ""
		alt, aerr := preflight.Choose(ctx, rt, mgr, opts)
		if aerr != nil || !alt.OK() {
			reason := plan.RejectedText()
			if aerr != nil {
				reason = aerr.Error()
			}
			logDispatchDecision(trace, plan)
			return client.Backend{}, preflight.Target{}, fmt.Errorf(
				"%s 不可用（%s），且没有可回退的远端（trace=%s）", want, reason, trace)
		}
		logDispatchDecision(trace, alt)
		return alt.Target.Backend, alt.Target, nil
	}
	plan, err := preflight.Choose(ctx, rt, mgr, opts)
	if err != nil {
		return client.Backend{}, preflight.Target{}, err
	}
	logDispatchDecision(trace, plan)
	if !plan.OK() {
		return client.Backend{}, preflight.Target{}, fmt.Errorf(
			"无可用远端后端：%s（trace=%s）", plan.RejectedText(), trace)
	}
	return plan.Target.Backend, plan.Target, nil
}

// isAutoBackend 识别 -backend 自动模式（空或 "auto"）。
func isAutoBackend(backend string) bool {
	b := strings.TrimSpace(backend)
	return b == "" || strings.EqualFold(b, "auto")
}

func logDispatchDecision(trace string, plan preflight.Plan) {
	fmt.Fprintf(os.Stderr, "[acp-remote] %s\n", plan.DecisionLine(trace))
	for _, line := range plan.DynamicLines() {
		fmt.Fprintf(os.Stderr, "[acp-remote] %s\n", line)
	}
}

func acpPolicy() sched.Policy {
	p, err := sched.LoadPolicy(sched.DefaultPath())
	if err != nil {
		return sched.DefaultPolicy()
	}
	return p
}

// agentFromAdapter 从远端 adapter 路径推断 agent 类型（只用于能力和内存估算）。
func agentFromAdapter(path string) string {
	p := strings.ToLower(path)
	switch {
	case strings.Contains(p, "codex"):
		return "codex"
	case strings.Contains(p, "claude"):
		return "claude"
	case strings.Contains(p, "qoder"):
		return "qoder"
	case strings.Contains(p, "pi"):
		return "pi"
	}
	return "pi"
}

func syncOn(mode, want string) bool {
	return mode == want || mode == "both"
}

// syncModePushIfManifestMismatch 是会话级默认预同步：远端工作区存在但清单
// 与本地不一致时重推（见 workspaceNeedsSync）。
const syncModePushIfManifestMismatch = "push-if-manifest-mismatch"

// workspaceSyncClient 是预同步所需的最小 client 能力，便于单测替换。
type workspaceSyncClient interface {
	Stat(ctx context.Context, p string) (client.StatResp, error)
	GetFile(ctx context.Context, path string) ([]byte, error)
	PutFile(ctx context.Context, remoteDir, name string, data []byte, mode int64) error
	PushDirStream(ctx context.Context, localDir, remoteDir string, maxBytes int64) (int64, error)
	Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error)
}

// workspaceManifestMaxFileBytes 与 PushDirStream 的单文件上限一致，
// 保证 manifest 描述的就是实际会打包的文件集合。
const workspaceManifestMaxFileBytes = 256 << 20

func buildLocalWorkspaceManifest(localCwd string) (*archive.WorkspaceManifest, error) {
	stats := &archive.SkipStats{}
	m, err := archive.BuildWorkspaceManifest(localCwd, archive.Options{
		MaxFileSize: workspaceManifestMaxFileBytes,
		SkipStats:   stats,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "[acp-remote] "+format+"\n", args...)
		},
	})
	if stats.Any() {
		fmt.Fprintf(os.Stderr, "[acp-remote] WORKSPACE-SYNC-SKIP local=%s skipped=%s\n", localCwd, stats)
	}
	return m, err
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// workspaceNeedsSync 判断远端工作区是否必须重推。
//
// 上一版只看“目录是否存在 / 是否为空 / 本地顶层 marker 在不在”，远端只要
// 非空就当成已有；2026-11-24 的事故里，旧树缺 src/tests 却被静默复用。
// 现在以 manifest 为准：远端非空但清单对不上同样视为缺失。
//
// 返回本地 manifest 供推送后写回远端，结论原因用于 -log 诊断。
func workspaceNeedsSync(ctx context.Context, c workspaceSyncClient, localCwd, remoteCwd string) (bool, *archive.WorkspaceManifest, string, error) {
	st, err := c.Stat(ctx, remoteCwd)
	if err != nil {
		return false, nil, "", err
	}
	local, err := buildLocalWorkspaceManifest(localCwd)
	if err != nil {
		return false, nil, "", err
	}
	if !st.Exists || !st.IsDir || st.Entries == 0 {
		return true, local, "远端工作区不存在/为空", nil
	}
	if len(local.Manifest) == 0 {
		return false, local, "本地工作区为空，无需推送", nil
	}
	remoteManifestPath := path.Join(strings.TrimRight(remoteCwd, "/"), archive.WorkspaceManifestFile)
	raw, err := c.GetFile(ctx, remoteManifestPath)
	if err != nil {
		if errors.Is(err, client.ErrNotFound) {
			return true, local, "远端没有 workspace manifest（旧执行端或从未按清单推送）", nil
		}
		return false, nil, "", err
	}
	remote, err := archive.ParseWorkspaceManifest(raw)
	if err != nil {
		return true, local, "远端 workspace manifest 无效: " + err.Error(), nil
	}
	rh, err := remote.ComputeHash()
	if err != nil {
		return true, local, "远端 manifest 无法计算 hash: " + err.Error(), nil
	}
	if rh != local.Hash {
		return true, local, fmt.Sprintf("manifest 不一致（local=%s remote=%s）",
			shortHash(local.Hash), shortHash(rh)), nil
	}
	return false, local, "manifest 一致", nil
}

// syncSkipDir 是 workspace 同步的固定排除项，直接复用 archive 的排除表
// （BRIDGE-PUSH-FD-LEAK-20261223：原先这里另抄一份名单，build/ 只在 size
// 估算里被排除，tar/manifest 却照样打包，导致口径漂移）。
func syncSkipDir(name string) bool {
	if _, ok := archive.SkipDirs[name]; ok {
		return true
	}
	return archive.SkipPattern(name)
}

// unsafeWorkspaceRoot 判断本地目录是不是“把整个系统目录当工作区”。
// 只拦明确的系统根：/、/tmp、/var/tmp、/home、/root 和用户家目录本身；
// 家目录下的真实项目不受影响。
func unsafeWorkspaceRoot(local string) bool {
	return sched.UnsafeWorkspaceRoot(local)
}

// workspaceSyncSource 是一次工作区同步的「本地源 -> 远端目标」解析结果。
// session/new 的 cwd 可能是控制面拼写（/home/collin/bridge），也可能是
// 执行端租约拼写（/work/bridge）。后者在本机只是控制面镜像/占位，不能
// 当作权威同步源去覆盖租约上已 provision 的 checkout；只做反向映射用于
// 日志诊断，明确跳过推送。映射复用既有 pathrewrite reverse（同一个
// path_map），不另抄一份映射表。
type workspaceSyncSource struct {
	Raw            string
	Local          string
	Remote         string
	DeclaredRemote bool
}

func (r *acpRunner) resolveWorkspaceSyncSource(raw, forcedRemote string) workspaceSyncSource {
	raw = filepath.Clean(strings.TrimSpace(raw))
	src := workspaceSyncSource{Raw: raw}
	if raw == "" || raw == "." || raw == string(filepath.Separator) {
		return src
	}
	if r != nil && r.cfg != nil && r.cfg.rev != nil {
		if mapped, ok := r.cfg.rev.Path(raw); ok {
			src.Local = filepath.Clean(mapped)
			src.Remote = raw
			src.DeclaredRemote = true
			return src
		}
	}
	src.Local = raw
	src.Remote = raw
	if r != nil && r.cfg != nil {
		if r.cfg.fwd != nil {
			if mapped, ok := r.cfg.fwd.Path(raw); ok {
				src.Remote = filepath.Clean(mapped)
			}
		} else if r.cfg.rt != nil {
			src.Remote = filepath.Clean(pathmap.Map(raw, r.cfg.rt.Config().PathMap))
		}
	}
	if forced := strings.TrimSpace(forcedRemote); forced != "" {
		src.Remote = filepath.Clean(forced)
	}
	return src
}

// workspaceSyncSourceSkipReason 返回跳过推送的结构化原因；空串表示本地源
// 存在且可作为权威源推送。远端拼写（/work/...）一律非权威：租约 checkout
// 由 provisioning/cred clone 那一跳负责，绝不用控制面可能陈旧/partial 的
// checkout 盲推覆盖。
func (r *acpRunner) workspaceSyncSourceSkipReason(src workspaceSyncSource) string {
	if src.Local == "" || src.Local == "." {
		return "no-local-source"
	}
	if unsafeWorkspaceRoot(src.Local) {
		return "unsafe-root"
	}
	if src.DeclaredRemote {
		return "remote-spelled-non-authoritative"
	}
	fi, err := os.Stat(src.Local)
	if err != nil {
		if os.IsNotExist(err) {
			return "local-source-missing"
		}
		return "local-source-unreadable"
	}
	if !fi.IsDir() {
		return "local-source-not-dir"
	}
	return ""
}

func (r *acpRunner) logWorkspaceSyncSkip(stage, reason string, src workspaceSyncSource, extra string) {
	trace := ""
	if r != nil && r.cfg != nil {
		trace = r.cfg.trace
	}
	if extra != "" && !strings.HasPrefix(extra, " ") {
		extra = " " + extra
	}
	fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-SKIP stage=%s reason=%s raw=%s local=%s remote=%s declared_remote=%t%s\n",
		trace, stage, reason, src.Raw, src.Local, src.Remote, src.DeclaredRemote, extra)
	if r != nil {
		r.decisionf("sync", "skip", "-", "stage=%s reason=%s raw=%s local=%s remote=%s declared_remote=%t%s",
			stage, reason, src.Raw, src.Local, src.Remote, src.DeclaredRemote, extra)
	}
}

// localDirSize 统计待推送目录大小。口径与 tar/manifest 完全一致
// （archive.BuildWorkspaceComposition 同一次 walk）：.git、依赖、构建产物、
// 根 .gitignore、软链/非常规文件都按同一规则处理。
// 2026-12-03：不可读目录/非常规文件同样只跳过，不能因为 walk 的 EACCES
// 在 tar 之前就把整次预同步 abort 掉。
func localDirSize(root string) (int64, error) {
	stats := &archive.SkipStats{}
	comp, err := archive.BuildWorkspaceComposition(root, archive.Options{
		SkipStats: stats,
	})
	if err != nil {
		return 0, err
	}
	if stats.Any() {
		fmt.Fprintf(os.Stderr, "[acp-remote] WORKSPACE-SYNC-SKIP local=%s %s\n", root, stats)
	}
	return comp.TotalBytes, nil
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// atoiOrTolerant 把配置串转成整数；空串/非法值/负数都退回 def。
func atoiOrTolerant(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return def
	}
	return n
}

func defaultMCPSecretPath() string {
	if v := os.Getenv("BRIDGE_MCP_SECRET_FILE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/mcp-relay.secret"
	}
	return filepath.Join(home, ".local", "state", "bridge", "mcp-relay.secret")
}

// mcpWrapperFallbackPath 是主路径装不上时的回退安装路径。/work 归会话
// 用户所有、必然可写；调用方把生效路径存进 mcpWrapperEffective 后，
// session/new / session/load 里 codeg-mcp 的 command 会由 rewriteMCPServers
// 按 basename 改写到这个路径。
const mcpWrapperFallbackPath = "/work/.bridge/bin/codeg-mcp"

// mcpTunnelOps 是 ensureMCPTunnel 对执行端的最小依赖（单测注入 fake）。
type mcpTunnelOps struct {
	putFile func(ctx context.Context, remoteDir, name string, data []byte, mode int64) error
	exec    mcpExecFunc
}

func clientTunnelOps(c *client.Client) mcpTunnelOps {
	return mcpTunnelOps{putFile: c.PutFile, exec: c.Exec}
}

// ensureMCPTunnel 把 WebSocket codeg-mcp 客户端装到执行端，并下发 URL/secret。
//
// 远端 /usr/local/bin 不在 bridge 的 roots 白名单里，所以客户端用一次 exec
// 写入；secret/URL 仍走 fs/put（/tmp 在 roots 内）。
//
// 返回实际生效的 wrapper 路径：首选 wrapperPath；装不上、装完验不到
// 可执行文件、或首选路径上已有非 bridge 客户端（不覆盖）时，回退到
// 工作区下的可写路径并由调用方改写 mcpServers command 指向回退路径。
// 首选与回退都失败时返回可诊断错误（两头路径与原因都带上），调用方
// 必须显式失败、绝不静默降级成无 lane_notify 的会话——这正是
// 5268「迁移租约上 wrapper 与 /tmp/.bridge-mcp.* 全缺、首派发只记日志
// 继续会话」的 fail-open 整链。
// 未配置本地密钥文件时返回 ("", nil)，保持旧行为（隧道未配置）；真
// 配置了却上传/安装/校验失败则返回错误。
func ensureMCPTunnel(ctx context.Context, c *client.Client, url, secretPath, wrapperPath string, verbose bool, target ...client.Health) (string, error) {
	if c == nil {
		return "", fmt.Errorf("MCP tunnel: no executor client")
	}
	return ensureMCPTunnelWithOps(ctx, clientTunnelOps(c), url, secretPath, wrapperPath, verbose, target...)
}

func ensureMCPTunnelWithOps(ctx context.Context, ops mcpTunnelOps, url, secretPath, wrapperPath string, verbose bool, target ...client.Health) (string, error) {
	if ops.putFile == nil || ops.exec == nil {
		return "", fmt.Errorf("MCP tunnel: no executor client")
	}
	var h client.Health
	if len(target) > 0 {
		h = target[0]
	}
	fallbackPath := mcpWrapperFallbackPath
	stateDir := "/tmp"
	if targetIsWindows(h) {
		wrapperPath = windowsMCPWrapperPath(h, wrapperPath)
		fallbackPath = remotepath.Join(windowsCwdForFile(wrapperPath), "codeg-mcp-fallback.cmd")
		stateDir = windowsCwdForFile(wrapperPath)
	}
	secret, err := os.ReadFile(secretPath)
	if err != nil {
		if os.IsNotExist(err) {
			// 未配置隧道 secret：不在这里报错（允许显式 -mcp-tunnel=false
			// 或会话本身不用 wrapper），但必须留信号；调用方在 wrapper
			// 真正被请求时由 mcpReadyGate fail-closed。
			if verbose {
				fmt.Fprintf(os.Stderr, "[acp-remote] MCP-TUNNEL-SKIP reason=secret-missing secret=%s\n", secretPath)
			}
			return "", nil // 未配置 MCP 隧道，保持旧行为
		}
		return "", err
	}
	secret = bytes.TrimSpace(secret)
	if len(secret) < 16 {
		return "", fmt.Errorf("密钥 %s 太短", secretPath)
	}
	secretFile := remotepath.Join(stateDir, ".bridge-mcp.secret")
	urlFile := remotepath.Join(stateDir, ".bridge-mcp.url")
	if err := ops.putFile(ctx, stateDir, ".bridge-mcp.secret", append(secret, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("上传 secret (%s): %w", secretFile, err)
	}
	if err := ops.putFile(ctx, stateDir, ".bridge-mcp.url", []byte(url+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("上传 url (%s): %w", urlFile, err)
	}
	for _, p := range []string{secretFile, urlFile} {
		if err := chmodRemoteWithExec(ctx, ops.exec, p, 0o600); err != nil {
			return "", fmt.Errorf("收紧 %s 权限: %w", p, err)
		}
	}
	primaryErr := installVerifiedMCPWrapper(ctx, ops.exec, wrapperPath, true)
	if primaryErr == nil {
		if verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] mcp 客户端已安装 %s（url=%s）\n", wrapperPath, url)
		}
		return wrapperPath, nil
	}
	if wrapperPath == fallbackPath {
		return "", fmt.Errorf("MCP tunnel wrapper unavailable: primary %s failed: %v (fallback path is the same path); lane_notify (codeg-mcp) tools would be missing, refusing silent degrade", wrapperPath, primaryErr)
	}
	// 回退到工作区下的可写路径（/work 归会话用户所有；回退目录是 bridge
	// 专用的，不做“非 bridge 客户端”检查）。首选路径已有非 bridge 客
	// 户端时也走这里：保留不覆盖原文件，改用回退路径并由调用方改写。
	fallbackErr := installVerifiedMCPWrapper(ctx, ops.exec, fallbackPath, false)
	if fallbackErr != nil {
		return "", fmt.Errorf("MCP tunnel wrapper unavailable: primary %s: %v; fallback %s: %v; lane_notify (codeg-mcp) tools would be missing, refusing silent degrade", wrapperPath, primaryErr, fallbackPath, fallbackErr)
	}
	if verbose {
		fmt.Fprintf(os.Stderr, "[acp-remote] mcp 客户端回退安装到 %s（url=%s）\n", fallbackPath, url)
	}
	return fallbackPath, nil
}

// installVerifiedMCPWrapper 安装 wrapper 并在远端验它真的存在且可执行。
// 只看安装 exec 的退出码不够：迁移租约上「装成功」之后文件仍可能缺失
// （5268 实测），生效路径存给调用方后 adapter 起来才发现起不了
// codeg-mcp、会话无声降级。验不到即按失败处理，由上层回退或显式报错。
func installVerifiedMCPWrapper(ctx context.Context, exec mcpExecFunc, wrapperPath string, checkNonBridge bool) error {
	if remotepath.IsWindowsAbs(wrapperPath) {
		return installVerifiedWindowsMCPWrapper(ctx, exec, wrapperPath, checkNonBridge)
	}
	if checkNonBridge {
		// 不覆盖已有的非 bridge 客户端（例如用户自建的 codeg-mcp）。
		// 注入面：脚本里只有固定代码；wrapperPath（-mcp-wrapper flag，运维可控）
		// 两处出现都经 shQuote 转义，含空格/引号/分号也不会被 shell 解析。
		check := `if [ -f ` + shQuote(wrapperPath) + ` ] && ! grep -q bridge-ws-mcp-client ` +
			shQuote(wrapperPath) + `; then exit 3; fi`
		if code, err := exec(ctx, client.ExecReq{
			Argv: []string{"/bin/sh", "-c", check}, Cwd: "/tmp", TimeoutS: 10,
		}, nil); err == nil && code == 3 {
			return fmt.Errorf("%s 已存在且不是 bridge 客户端，保留不覆盖", wrapperPath)
		}
	}
	if err := installMCPWrapperWithExec(ctx, exec, wrapperPath); err != nil {
		return err
	}
	code, err := exec(ctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", "test -x " + shQuote(wrapperPath)}, Cwd: "/tmp", TimeoutS: 10,
	}, nil)
	if err != nil {
		return fmt.Errorf("验证 %s 可执行: %w", wrapperPath, err)
	}
	if code != 0 {
		return fmt.Errorf("验证 %s 可执行: exit=%d (wrapper missing or not executable after install)", wrapperPath, code)
	}
	return nil
}

// installMCPWrapper 把 bridge-ws-mcp-client 脚本写到远端 path 并 chmod 755。
// 包装脚本很小（几 KB），直接用 sh + base64 写入，避免依赖 roots 外的 fs/put。
//
// 注入面：目录、base64 载荷、目标路径、chmod 目标一律经 shQuote 转义后才
// 拼进 `sh -c`；base64 字母表本身不含 shell 元字符。禁止直接拼原始路径。
func installMCPWrapper(ctx context.Context, c *client.Client, wrapperPath string) error {
	return installMCPWrapperWithExec(ctx, c.Exec, wrapperPath)
}

func installMCPWrapperWithExec(ctx context.Context, exec mcpExecFunc, wrapperPath string) error {
	if remotepath.IsWindowsAbs(wrapperPath) {
		return installWindowsMCPWrapper(ctx, exec, wrapperPath)
	}
	script := mcpbridge.ClientScript()
	b64 := base64.StdEncoding.EncodeToString(script)
	cmd := `mkdir -p ` + shQuote(filepath.Dir(wrapperPath)) + `; printf %s ` + shQuote(b64) +
		` | base64 -d > ` + shQuote(wrapperPath) + `; chmod 755 ` + shQuote(wrapperPath)
	code, err := exec(ctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", cmd}, Cwd: "/tmp", TimeoutS: 30,
	}, nil)
	if err != nil {
		return fmt.Errorf("安装 %s: %w", wrapperPath, err)
	}
	if code != 0 {
		return fmt.Errorf("安装 %s: exit=%d", wrapperPath, code)
	}
	return nil
}

// installVerifiedWindowsMCPWrapper installs a .cmd launcher plus its .py body
// and verifies both exist. Windows has no Unix executable bit, so existence is
// the strongest check available.
func installVerifiedWindowsMCPWrapper(ctx context.Context, exec mcpExecFunc, wrapperPath string, checkNonBridge bool) error {
	pyPath := windowsMCPPyPath(wrapperPath)
	if checkNonBridge {
		const check = `$cmd=$args[0]; $py=$args[1]; if (Test-Path -LiteralPath $cmd) { if (-not (Test-Path -LiteralPath $py) -or -not (Select-String -LiteralPath $py -Pattern 'bridge-ws-mcp-client' -Quiet)) { exit 3 } }`
		if code, err := exec(ctx, client.ExecReq{
			Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", check, wrapperPath, pyPath},
			Cwd:  windowsExistingRoot(wrapperPath), TimeoutS: 10,
		}, nil); err == nil && code == 3 {
			return fmt.Errorf("%s 已存在且不是 bridge 客户端，保留不覆盖", wrapperPath)
		}
	}
	if err := installWindowsMCPWrapper(ctx, exec, wrapperPath); err != nil {
		return err
	}
	code, err := exec(ctx, client.ExecReq{
		Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"if ((Test-Path -LiteralPath $args[0]) -and (Test-Path -LiteralPath $args[1])) { exit 0 } else { exit 1 }", wrapperPath, pyPath},
		Cwd: windowsExistingRoot(wrapperPath), TimeoutS: 10,
	}, nil)
	if err != nil {
		return fmt.Errorf("验证 %s: %w", wrapperPath, err)
	}
	if code != 0 {
		return fmt.Errorf("验证 %s: exit=%d (wrapper missing after install)", wrapperPath, code)
	}
	// Existence is not enough on Windows: python may be absent from the
	// SYSTEM PATH while Test-Path passes, and the .cmd then dies at MCP
	// initialize. Execute --self-check and fail closed with the python hint.
	code, err = exec(ctx, client.ExecReq{
		Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"& $args[0] --self-check; exit $LASTEXITCODE", wrapperPath},
		Cwd: windowsExistingRoot(wrapperPath), TimeoutS: 15,
	}, nil)
	if err != nil {
		return fmt.Errorf("验证 %s --self-check: %w (python/py launcher may be missing from executor PATH)", wrapperPath, err)
	}
	if code != 0 {
		return fmt.Errorf("验证 %s --self-check: exit=%d (python/py launcher not found or wrapper cannot start; install python or the py launcher on the executor PATH)", wrapperPath, code)
	}
	return nil
}

// installWindowsMCPWrapper writes the embedded Python client and a .cmd
// launcher. Dynamic paths are positional arguments, never script text.
func installWindowsMCPWrapper(ctx context.Context, exec mcpExecFunc, wrapperPath string) error {
	b64 := base64.StdEncoding.EncodeToString([]byte(mcpbridge.ClientScript()))
	const ps = `$ErrorActionPreference='Stop'; $cmd=$args[0]; $b64=$args[1]; $dir=Split-Path -Parent $cmd; New-Item -ItemType Directory -Force -Path $dir | Out-Null; $py=Join-Path $dir ((Split-Path -Leaf $cmd) -replace '\.cmd$','.py'); [IO.File]::WriteAllBytes($py,[Convert]::FromBase64String($b64)); $nl=[Environment]::NewLine; $line='@echo off' + $nl + 'python "%~dp0' + (Split-Path -Leaf $py) + '" %*' + $nl + 'if %ERRORLEVEL% NEQ 9009 exit /b %ERRORLEVEL%' + $nl + 'py -3 -u "%~dp0' + (Split-Path -Leaf $py) + '" %*' + $nl + 'exit /b %ERRORLEVEL%' + $nl; [IO.File]::WriteAllText($cmd,$line,[Text.Encoding]::ASCII)`
	code, err := exec(ctx, client.ExecReq{
		Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", ps, wrapperPath, b64},
		Cwd:  windowsExistingRoot(wrapperPath), TimeoutS: 30,
	}, nil)
	if err != nil {
		return fmt.Errorf("安装 %s: %w", wrapperPath, err)
	}
	if code != 0 {
		return fmt.Errorf("安装 %s: exit=%d", wrapperPath, code)
	}
	return nil
}

// chmodRemote 显式收紧远端文件权限（旧执行端的 fs/put 会按 0644 落盘）。
func chmodRemote(ctx context.Context, c *client.Client, path string, mode os.FileMode) error {
	return chmodRemoteWithExec(ctx, c.Exec, path, mode)
}

func chmodRemoteWithExec(ctx context.Context, exec mcpExecFunc, path string, mode os.FileMode) error {
	if remotepath.IsWindowsAbs(path) {
		return chmodWindowsFile(ctx, exec, path, mode)
	}
	code, err := exec(ctx, client.ExecReq{
		Argv: []string{"/bin/chmod", fmt.Sprintf("%04o", mode), path},
		Cwd:  "/tmp", TimeoutS: 10,
	}, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("chmod exit=%d", code)
	}
	return nil
}

// shQuote 生成 POSIX sh 单引号字面量。
//
// 注入约定：凡是拼进远端 `sh -c` 脚本的动态值，一律先过 shQuote（或走
// $1/$@ 位置参数），禁止直接拼原始字符串；调用方须保证这一点。
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func setAcpTaskTarget(rec *tasklog.Record, t preflight.Target) {
	rec.Backend = t.Backend.Name
	rec.Mode = "remote"
	rec.Reason = t.Reason
	if t.RemainingS >= 0 {
		rec.LeaseRemainingS = t.RemainingS
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "acp-remote: "+format+"\n", args...)
	os.Exit(1)
}

// parseSessionNew 从一行原始 ACP JSON 里提取 session/new 请求的 mode/sid/cwd。
//
// 只认 method=="session/new" 且 params.cwd 非空；mode/sid 为空也认（create
// 不带 sid；mkdir 只需要 cwd）。返回的 cwd 是改写前的本地拼写。
func parseSessionNew(raw []byte) (mode, sid, cwd string, ok bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", "", "", false
	}
	var msg struct {
		Method string `json:"method"`
		Params *struct {
			Mode      string `json:"mode"`
			SessionID string `json:"sessionId"`
			Cwd       string `json:"cwd"`
		} `json:"params"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return "", "", "", false
	}
	if msg.Method != "session/new" || msg.Params == nil || msg.Params.Cwd == "" {
		return "", "", "", false
	}
	return msg.Params.Mode, msg.Params.SessionID, msg.Params.Cwd, true
}

// dispatchTokenRe 是 claim 绑定 token 的格式：8–32 位字母数字。
var dispatchTokenRe = regexp.MustCompile(`^[A-Za-z0-9]{8,32}$`)

// extractDispatchMarker 从 prompt 文本首行取 dispatch 标记；没有时返回 "",""。
// 标记形如 [dispatch:<id>] 或 [dispatch:<id>:<token>]。id 本身可含冒号，
// 所以 token 按最后一个冒号切分：后缀是 8–32 位 alnum 且前缀是合法
// dispatch_id 时才认 token，否则整段都是 id。
func extractDispatchMarker(text string) (id, token string) {
	first := strings.TrimSpace(text)
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	if !strings.HasPrefix(first, "[dispatch:") {
		return "", ""
	}
	end := strings.IndexByte(first, ']')
	if end < 0 {
		return "", ""
	}
	inner := first[len("[dispatch:"):end]
	if inner == "" {
		return "", ""
	}
	if i := strings.LastIndexByte(inner, ':'); i >= 0 {
		if head, tail := inner[:i], inner[i+1:]; dispatchTokenRe.MatchString(tail) && dispatch.CleanDispatchID(head) != "" {
			return head, tail
		}
	}
	if dispatch.CleanDispatchID(inner) == "" {
		return "", ""
	}
	return inner, ""
}

// parseSessionPrompt 从一行原始 ACP JSON 里提取 session/prompt 的文本
// （全部 text 块拼接）。不是 session/prompt 时返回 false。
// noteSessionID 记住 ACP sessionId 并启动持续同步（幂等）。
//
// sessionId 有两个来源：codeg 的 session/prompt（params.sessionId），以及
// adapter 对 session/new 的应答（result.sessionId）。后者先到，所以新会话
// 不必等首个 prompt 就开始同步 transcript。
// settleResume 关闭 attach 就绪信号（只关一次）。Welcome、会话结束、
// 以及冷启动路径都会调用；等待方据此决定“直接接回”还是“推文件冷恢复”。
func (r *acpRunner) settleResume() {
	if r.resumeSettled == nil {
		return
	}
	r.resumeSettleOnce.Do(func() { close(r.resumeSettled) })
}

func (r *acpRunner) noteSessionID(sid string) {
	if sid == "" {
		return
	}
	r.dispatchMu.Lock()
	first := r.dispatchExternalID == ""
	if first {
		r.dispatchExternalID = sid
	}
	agent := ""
	if r.cfg != nil {
		agent = r.cfg.agent
	}
	r.dispatchMu.Unlock()
	if r.sesslog != nil {
		r.sesslog.SetSID(sid)
		r.sesslog.SetExternalID(sid)
	}
	if sched.Class(agent) == "pi" {
		r.startSessionSync(sid)
	}
	r.dispatchMu.Lock()
	wel := r.welcome
	r.dispatchMu.Unlock()
	if wel != nil {
		r.persistResumeState(wel)
	}
}

// parseResultSessionID 从 adapter 应答里取 result.sessionId（session/new 的
// 应答就是它）。不是新会话应答时返回 ""。
func parseResultSessionID(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte("sessionId")) {
		return ""
	}
	var msg struct {
		Method string `json:"method"`
		Result *struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil || msg.Result == nil || msg.Method != "" {
		return ""
	}
	return strings.TrimSpace(msg.Result.SessionID)
}

// parseSessionSID 从 codeg 发来的请求行里取 sessionId（session/prompt、
// session/load、session/cancel 都带）。不是这些方法时返回 ""。
func parseSessionSID(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte("sessionId")) {
		return ""
	}
	var msg struct {
		Method string `json:"method"`
		Params *struct {
			SessionID string `json:"sessionId"`
		} `json:"params"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil || msg.Params == nil {
		return ""
	}
	switch msg.Method {
	case "session/prompt", "session/load", "session/cancel", "session/set_mode", "session/set_model":
		return strings.TrimSpace(msg.Params.SessionID)
	}
	return ""
}

func parseSessionPrompt(raw []byte) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	var msg struct {
		Method string `json:"method"`
		Params *struct {
			Prompt []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"prompt"`
		} `json:"params"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil || msg.Method != "session/prompt" || msg.Params == nil {
		return "", false
	}
	var b strings.Builder
	for _, blk := range msg.Params.Prompt {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
		}
	}
	return b.String(), true
}

// findTranscript 按 external_id 在全部 agent 的 transcript 目录里找文件
// （acp-remote 不知道 codeg 注册表 id，只能 glob 匹配；返回排序后的第一个）。
// 明文不存在时回退到 `<id>.jsonl.gz`（保留治理压缩后的已结算归档）：
// 调用方都走 dispatch.InspectTranscript 透明解压读，行为与明文一致。
func findTranscript(externalID string) string {
	if externalID == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	base := filepath.Join(home, ".local", "share", "codeg", "acp-transcripts", "*")
	matches, _ := filepath.Glob(filepath.Join(base, externalID+".jsonl"))
	if len(matches) == 0 {
		matches, _ = filepath.Glob(filepath.Join(base, externalID+".jsonl.gz"))
	}
	if len(matches) == 0 {
		return ""
	}
	return matches[0]
}

// gitHead 取工作区当前 HEAD（best-effort，失败返回 ""，5s 超时）。
func gitHead(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// checkStartupDispatch 是 runAcp 启动时（preflight 之前）的显式
// dispatch_id 检查：只在 BRIDGE_DISPATCH_ID 设置时才有事可做。
// 返回 (done, code)：done=true 表示 runAcp 应立即以 code 退出。
//   - 已完成有收据 → 复用收据退出（exit 0，不启动 agent，
//     tasks.jsonl 记 Phase receipt-reuse）；
//   - 已 claim 未完成 → 拒绝新派发（exit 2 + 文案 + ledger duplicate 行）；
//   - 其余（无 claim、无收据、收据不可复用）→ 返回 false，继续正常流程。
//
// ledger/receipts 读失败时 fail-open：只记日志、不拦截派发。
func checkStartupDispatch(cfg *acpConfig, dispID string, verbose bool) (bool, int) {
	logf := func(format string, args ...any) {
		if verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s "+format+"\n", append([]any{cfg.trace}, args...)...)
		}
	}
	// 1. 收据复用。
	if rcpt, err := dispatch.LookupReceipt(dispatch.DefaultReceiptsPath(), dispID); err == nil && rcpt != nil {
		info, ierr := dispatch.InspectTranscript(rcpt.TranscriptPath)
		if ierr == nil {
			_, reuseStatus := dispatch.FindReusableReceipt(dispatch.DefaultReceiptsPath(), dispID, info)
			if reuseStatus == "ok" {
				rec := tasklog.Record{
					Phase: "receipt-reuse", Trace: cfg.trace, Kind: "acp",
					Agent: cfg.agent, Cwd: cfg.remoteCwd,
					StartedAt: tasklog.NowMS(), EndedAt: tasklog.NowMS(),
					ExitCode: 0, DispatchID: rcpt.DispatchID, ReceiptID: rcpt.ReceiptID,
				}
				if cfg.tasksPath != "" {
					_ = tasklog.Append(cfg.tasksPath, rec)
				}
				fmt.Fprintf(os.Stderr, "acp-remote: 收据复用 dispatch_id=%s receipt_id=%s turn=%d（不启动 agent，trace=%s）\n",
					rcpt.DispatchID, rcpt.ReceiptID, rcpt.Turn, cfg.trace)
				return true, 0
			}
			logf("DISPATCH-RECEIPT-%s dispatch=%s（判未知，走正常派发）", reuseStatus, dispID)
		}
	}
	// 2. 未终结的 claim → 拒绝。
	st, err := dispatch.UnfinishedStarted(dispatch.DefaultLedgerPath(), dispID)
	if err != nil {
		logf("DISPATCH-STARTUP-CHECK-ERR dispatch=%s err=%v（fail-open，继续派发）", dispID, err)
		return false, 0
	}
	if st != nil {
		_, _ = dispatch.AppendEvent(dispatch.DefaultLedgerPath(), dispatch.Event{
			DispatchID: dispID, Kind: dispatch.KindDuplicate, Trace: cfg.trace,
			Agent: cfg.agent, WorkingDir: cfg.remoteCwd,
			Detail: fmt.Sprintf("已有进行中的派发 dispatch_id=%s trace=%s seq=%d", st.DispatchID, st.Trace, st.Seq),
		})
		// ledger duplicate 行之外补任务记录：runner 还没建，这条拒绝原先只
		// 在 stderr/ledger 里有，tasks.jsonl 按 trace 查不到、也无 error_code。
		if cfg.tasksPath != "" {
			now := tasklog.NowMS()
			_ = tasklog.Append(cfg.tasksPath, tasklog.Record{
				Phase: "end", Trace: cfg.trace, Kind: "acp", Agent: cfg.agent, Cwd: cfg.remoteCwd,
				StartedAt: now, EndedAt: now, ExitCode: 2,
				Error:     fmt.Sprintf("已有进行中的派发 dispatch_id=%s trace=%s", st.DispatchID, st.Trace),
				ErrorCode: "dispatch_duplicate", DispatchID: dispID,
			})
		}
		fmt.Fprintf(os.Stderr, "acp-remote: 拒绝派发：该任务已有进行中的派发 dispatch_id=%s trace=%s（trace=%s）\n",
			dispID, st.Trace, cfg.trace)
		return true, 2
	}
	return false, 0
}

// reusableReceipt 查某 dispatch 的收据是否可复用（调用方须已确认 dispatchID 非空）。
// 返回 (receipt, status)：status 见 dispatch.FindReusableReceipt。
func (r *acpRunner) reusableReceipt(dispID string) (*dispatch.Receipt, string) {
	rcpt, err := dispatch.LookupReceipt(dispatch.DefaultReceiptsPath(), dispID)
	if err != nil || rcpt == nil {
		return nil, "none"
	}
	info, err := dispatch.InspectTranscript(rcpt.TranscriptPath)
	if err != nil {
		return nil, "unverifiable"
	}
	rcpt2, status := dispatch.FindReusableReceipt(dispatch.DefaultReceiptsPath(), dispID, info)
	return rcpt2, status
}

// welcomeDetailLocked 返回已存 Welcome 的摘要（调用方须持 dispatchMu）。
func (r *acpRunner) welcomeDetailLocked() string {
	if r.welcome == nil {
		return ""
	}
	return fmt.Sprintf("welcome stdin_off=%d resumed=%v head=%d", r.welcome.StdinOff, r.welcome.Resumed, r.welcome.Head)
}

// checkDispatchFirstPrompt 在首个 session/prompt 到达时做 dispatch 检查。
// 调用时首个 prompt 还在 stdin 分帧回调里、尚未追加进 Input：
// 拒绝/复用时直接 os.Exit，prompt 永不送达 agent，也就不会产生重复工作。
// 只做一次（dispatchChecked guard）；ledger/receipts 写失败时 fail-open。
func (r *acpRunner) checkDispatchFirstPrompt(promptText string) {
	r.dispatchMu.Lock()
	defer r.dispatchMu.Unlock()
	if r.dispatchChecked {
		return
	}
	r.dispatchChecked = true
	markerID, markerToken := extractDispatchMarker(promptText)
	if markerID != "" {
		r.dispatchID = markerID
		r.dispatchToken = markerToken
		if r.sesslog != nil {
			r.sesslog.SetDispatchID(markerID)
		}
	}
	hash := dispatch.PromptSHA256(promptText)
	// 1. 收据复用（显式 dispatch_id 才有收据）。
	if r.dispatchID != "" {
		if rcpt, status := r.reusableReceipt(r.dispatchID); status == "ok" {
			r.reuseReceipt(rcpt) // os.Exit(0)，不返回
		} else if status == "unverifiable" || status == "stale-turn" {
			// 判“未知”：走正常派发，但在 ledger 留一笔（detail 带状态）。
			_, _ = dispatch.AppendEvent(dispatch.DefaultLedgerPath(), dispatch.Event{
				DispatchID: r.dispatchID, Kind: dispatch.KindAccepted, Trace: r.cfg.trace,
				Agent: r.cfg.agent, WorkingDir: r.cfg.remoteCwd,
				ExternalID: r.dispatchExternalID,
				Detail:     "receipt-" + status + " dispatch_id=" + r.dispatchID,
			})
			r.logf("DISPATCH-RECEIPT-%s dispatch=%s（判未知，走正常派发）", status, r.dispatchID)
		}
	}
	// 2. claim：check-then-claim 在同一把 flock 内原子完成。
	res, err := dispatch.Claim(dispatch.DefaultLedgerPath(), dispatch.ClaimRequest{
		DispatchID: r.dispatchID, ClaimToken: r.dispatchToken,
		Agent: r.cfg.agent, WorkingDir: r.cfg.remoteCwd, Backend: r.backend,
		ExternalID: r.dispatchExternalID, LaneID: laneInboxLaneID(),
		PromptSHA256: hash, Trace: r.cfg.trace,
		WelcomeDetail: r.welcomeDetailLocked(), PID: os.Getpid(),
	})
	if err != nil {
		// fail-open：ledger 写失败只观测、不拦截。
		r.logf("DISPATCH-CLAIM-ERR dispatch=%s err=%v（fail-open，继续派发）", r.dispatchID, err)
	} else if res.Status == dispatch.ClaimDuplicate {
		reason := fmt.Sprintf("该任务已有进行中的派发 dispatch_id=%s trace=%s", res.Existing.DispatchID, res.Existing.Trace)
		r.refuseDispatch(reason) // os.Exit(2)，不返回
	} else {
		r.logf("DISPATCH-CLAIM dispatch=%s status=%s", r.dispatchID, res.Status)
	}
	// 3. Welcome accepted 行（adopted 路径 Claim 已写 claim-adopted 行；
	// started 路径在这里补；Welcome 比 prompt 先到时 OnWelcome 已写过，
	// welcomeAccepted  guard 保证只写一行）。
	if r.welcome != nil && !r.welcomeAccepted {
		r.welcomeAccepted = true
		_, _ = dispatch.AppendEvent(dispatch.DefaultLedgerPath(), dispatch.Event{
			DispatchID: r.dispatchID, Kind: dispatch.KindAccepted, Trace: r.cfg.trace,
			Agent: r.cfg.agent, WorkingDir: r.cfg.remoteCwd, Backend: r.backend,
			ExternalID: r.dispatchExternalID,
			Detail:     r.welcomeDetailLocked(),
		})
	}
	// 4. TurnRetrier：从 ledger 恢复 attempts、装 unknown 清单。
	// 恢复只恢复次数，不恢复 held 响应；超过上限不再注入。
	if r.dispatchID != "" {
		if n, err := dispatch.TurnRetryCount(dispatch.DefaultLedgerPath(), r.dispatchID); err == nil && n > 0 {
			r.turnRetry.RestoreAttempts(n)
			r.logf("DISPATCH-RETRY-RESTORED dispatch=%s attempts=%d", r.dispatchID, n)
		}
		if items, err := dispatch.LatestUnknown(dispatch.DefaultLedgerPath(), r.dispatchID); err == nil && len(items) > 0 {
			r.turnRetry.SetUnknown(items)
			r.logf("DISPATCH-UNKNOWN dispatch=%s items=%d", r.dispatchID, len(items))
		}
	}
}

// refuseDispatch 拒绝本次派发：写 tasks end 记录（退出码 2），打印拒绝文案，
// 然后直接退出进程。直接 os.Exit 是故意的：此时首个 prompt 正在 stdin
// 分帧回调里，正常返回会让它继续流向 agent——只有立刻退出才能保证
// prompt 永不送达 agent，也就不会产生重复工作。远端 0600 env 文件
// 来不及清理（小泄漏，随 Colab 轮转消失），ledger duplicate 行已落盘。
// 调用方须持 dispatchMu（锁在退出时丢弃，无需解锁）。
func (r *acpRunner) refuseDispatch(reason string) {
	r.dispatchRefused = true
	r.rec.Phase = "end"
	r.rec.EndedAt = tasklog.NowMS()
	r.rec.DurMS = time.Since(r.startedAt).Milliseconds()
	r.rec.ExitCode = 2
	r.rec.Error = reason
	r.rec.ErrorCode = "dispatch_duplicate"
	r.decisionf("spawn", "refuse", "dispatch_duplicate", "reason=%s", reason)
	r.appendTask(r.rec)
	fmt.Fprintf(os.Stderr, "acp-remote: 拒绝派发：%s（trace=%s）\n", reason, r.cfg.trace)
	os.Exit(2)
}

// reuseReceipt 复用收据退出：写 tasks.jsonl Phase receipt-reuse 记录，
// 打印复用信息，退出码 0，不启动 agent。调用方须持 dispatchMu。
func (r *acpRunner) reuseReceipt(rcpt *dispatch.Receipt) {
	rec := r.rec
	rec.Phase = "receipt-reuse"
	rec.EndedAt = tasklog.NowMS()
	rec.DurMS = time.Since(r.startedAt).Milliseconds()
	rec.ExitCode = 0
	rec.DispatchID = rcpt.DispatchID
	rec.ReceiptID = rcpt.ReceiptID
	r.appendTask(rec)
	fmt.Fprintf(os.Stderr, "acp-remote: 收据复用 dispatch_id=%s receipt_id=%s turn=%d（不启动 agent，trace=%s）\n",
		rcpt.DispatchID, rcpt.ReceiptID, rcpt.Turn, r.cfg.trace)
	os.Exit(0)
}

// maybeWriteReceipt 在会话结束时尝试写完成收据与 turn_end 事件。
// 写入条件（A §3.5，缺一不可）：transcript 最后一行是 turn_end 且
// stopReason 为 end_turn；turn 序号为该 dispatch 的累计 turn 数。
// 只有显式 dispatch_id 才写（为空时不享受幂等，只记观测）。
// codeg 写 transcript 可能比 acp-remote 退出慢半拍：transcript 已有
// turn 但最后一行还不是 turn_end 时，最多等 2 秒再看一次；
// 仍不满足就放弃（fail-open，不产生收据、不拦截任何东西）。
func (r *acpRunner) maybeWriteReceipt() {
	r.dispatchMu.Lock()
	dispID, extID := r.dispatchID, r.dispatchExternalID
	backend := r.backend
	r.dispatchMu.Unlock()
	if dispID == "" || extID == "" {
		return
	}
	txPath := findTranscript(extID)
	if txPath == "" {
		return
	}
	info, err := dispatch.InspectTranscript(txPath)
	if err != nil || !info.Exists {
		return
	}
	if info.Turns > 0 && !(info.LastKind == "turn_end" && info.LastStop == "end_turn") {
		// codeg 可能还没把最后的 turn_end 刷进 transcript：等一等再看。
		for i := 0; i < 2; i++ {
			time.Sleep(time.Second)
			if info2, err := dispatch.InspectTranscript(txPath); err == nil && info2.Exists {
				info = info2
				if info.LastKind == "turn_end" && info.LastStop == "end_turn" {
					break
				}
			}
		}
	}
	if info.LastKind == "turn_end" {
		_, _ = dispatch.AppendEvent(dispatch.DefaultLedgerPath(), dispatch.Event{
			DispatchID: dispID, Kind: dispatch.KindTurnEnd, Trace: r.cfg.trace,
			Agent: r.cfg.agent, WorkingDir: r.cfg.remoteCwd, Backend: backend,
			ExternalID: extID, Detail: "stopReason=" + info.LastStop,
		})
	}
	if info.LastStop != "end_turn" {
		return
	}
	rcpt, status, err := dispatch.TryWriteReceipt(dispatch.DefaultLedgerPath(), dispatch.DefaultReceiptsPath(), dispatch.ReceiptRequest{
		DispatchID: dispID, Trace: r.cfg.trace, Agent: r.cfg.agent, Backend: backend,
		ExternalID: extID, TranscriptPath: txPath,
		WorkingDir: r.cfg.remoteCwd, GitHead: gitHead(r.cfg.localCwd),
	})
	if err != nil {
		r.logf("DISPATCH-RECEIPT-ERR dispatch=%s err=%v", dispID, err)
		return
	}
	if status == "written" && rcpt != nil {
		r.logf("DISPATCH-RECEIPT dispatch=%s receipt=%s turn=%d", dispID, rcpt.ReceiptID, rcpt.Turn)
	} else {
		r.logf("DISPATCH-RECEIPT dispatch=%s status=%s", dispID, status)
	}
}

// maybeWriteUnknown 在 accepted 后因 outcome unknown 结束时记 unknown 行。
// 判定（A §3.6）：Welcome 已收到且至少一个 prompt 已转发（accepted），
// 结束原因是 resume_expired / transport_abnormal_close / 1006 预算耗尽。
// 未 accepted 时不记（not accepted 可安全重发，不是 unknown）。
// detail 为 transcript 尾部未闭合 turn 的 tool_call 清单。
func (r *acpRunner) maybeWriteUnknown(res sessionclient.Result) {
	r.dispatchMu.Lock()
	dispID, extID := r.dispatchID, r.dispatchExternalID
	accepted := r.welcome != nil && r.promptForwarded
	backend := r.backend
	r.dispatchMu.Unlock()
	if dispID == "" || !accepted || !isOutcomeUnknown(res.Reason) {
		return
	}
	items := []string(nil)
	if tx := findTranscript(extID); tx != "" {
		if info, err := dispatch.InspectTranscript(tx); err == nil {
			items = info.UnclosedToolCalls
		}
	}
	_, _ = dispatch.AppendEvent(dispatch.DefaultLedgerPath(), dispatch.Event{
		DispatchID: dispID, Kind: dispatch.KindUnknown, Trace: r.cfg.trace,
		Agent: r.cfg.agent, WorkingDir: r.cfg.remoteCwd, Backend: backend,
		ExternalID: extID,
		Detail:     dispatch.UnknownDetail(items, res.Reason),
	})
	r.logf("DISPATCH-UNKNOWN dispatch=%s reason=%s items=%d", dispID, res.Reason, len(items))
}

// isOutcomeUnknown 判断会话结束原因是否属于“已接受、结果未知”
// （grace 过 / 冻结过 / resume_expired / 1006 预算耗尽）。
func isOutcomeUnknown(reason string) bool {
	r := strings.ToLower(reason)
	return strings.Contains(r, "resume_expired") ||
		strings.Contains(r, "transport_abnormal_close") ||
		strings.Contains(r, "abnormal close (1006)")
}

// ensureRemoteDir 在执行端建好 session/new 的远端 cwd（best-effort）。
//
// -cwd 同步只覆盖 -cwd 那个目录；codeg -w 指的全新工作区从未被推送，
// adapter 收到 session/new 会因 cwd 不存在而拒绝（Invalid params）。
// 建好后按父目录的属主 chown（exec 常以 root 跑，目录须归会话用户所有
// 才能写文件）；chown 失败不影响结果（exec 本身以会话用户跑时，
// 目录属主本来就是对的）。
//
// 注入面：脚本是常量，remoteCwd（session/new 的 cwd，经 path_map 改写，
// 来自 codeg/用户输入）只以 $1 位置参数传入，从不拼进脚本；
// mkdir/chown 的参数都加了双引号。
func ensureRemoteDir(ctx context.Context, c *client.Client, remoteCwd string) error {
	if c == nil {
		return fmt.Errorf("no active client")
	}
	return ensureRemoteDirWithExec(ctx, c.Exec, remoteCwd)
}

func ensureRemoteDirWithExec(ctx context.Context, exec mcpExecFunc, remoteCwd string) error {
	if remoteCwd == "" {
		return fmt.Errorf("empty cwd")
	}
	mctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if remotepath.IsWindowsAbs(remoteCwd) {
		// Windows serve has no /bin/sh. New-Item -Force is idempotent and
		// creates intermediate directories; the path stays a positional
		// argument, never part of the script text.
		remoteCwd = remotepath.Clean(remoteCwd)
		code, err := exec(mctx, client.ExecReq{
			Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
				"New-Item -ItemType Directory -Force -LiteralPath $args[0] | Out-Null", remoteCwd},
			Cwd: windowsExistingRoot(remoteCwd), TimeoutS: 15,
		}, nil)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("mkdir exit=%d", code)
		}
		return nil
	}
	const script = `d="$1"; mkdir -p "$d" || exit 1; chown --reference="$(dirname "$d")" "$d" 2>/dev/null || true`
	code, err := exec(mctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", script, "sh", remoteCwd}, Cwd: "/tmp", TimeoutS: 15,
	}, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("mkdir exit=%d", code)
	}
	return nil
}

// claudeTranscriptReady 确保执行端能 --resume 到这条会话：把控制面的
// transcript 推到执行端（deploy/claude-transcript-sync.py 的 push-session）。
//
// 从 cmd/bridge/agentwrap.go 的同名函数复制，签名按 acp-remote 的 logf 改写。
// 推不动就返回 false：没安装/执行端不可达/没有本地 transcript 都算“未就绪”。
// stdin 保持断开（nil 即 /dev/null）；30s 超时。
func claudeTranscriptReady(sid, cwd string, logf func(format string, args ...any)) bool {
	if sid == "" || cwd == "" {
		return false
	}
	bin := envOr("BRIDGE_CLAUDE_TRANSCRIPT_SYNC", "/home/collin/.local/bin/claude-transcript-sync")
	if st, err := os.Stat(bin); err != nil || st.IsDir() {
		logf("WRAP-TRANSCRIPT-SYNC-MISSING bin=%s err=%v", bin, err)
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "push-session", sid, cwd).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		logf("WRAP-TRANSCRIPT-PUSH-ERR sid=%s err=%v out=%s", sid, err, msg)
		return false
	}
	logf("WRAP-TRANSCRIPT-PUSH-OK sid=%s", sid)
	return true
}

// rewriteMCPCommand 把 session/new 里 MCP 服务的启动命令从 from 改到 to。
// 按 basename 匹配：codeg 在 session/new 里写的是本机 codeg-mcp 客户端
// （/usr/local/bin/codeg-mcp，连本机 UDS），远端根本跑不起来；必须把它
// 换成生效的 wrapper 路径（to），不管本机客户端装在哪个目录。
// 不是 session/new、没有匹配的 command、或解析失败时，原样返回 raw
// （不碰其它消息一个字节）；command 已是 to 时也不动。
//
// 保留旧入口/旧语义；mcp.json 全量路径改写见 rewriteMCPServers。
func rewriteMCPCommand(raw []byte, from, to string) []byte {
	out, _ := rewriteMCPServers(raw, nil, from, to, nil)
	return out
}

// sessionNewHook 返回 stdin 行钩子，在 session/new 被转发到远端之前做三件事：
//  1. 保证远端 cwd 存在（全新工作区从未被 -cwd 同步推送，adapter 会因
//     cwd 不存在而拒绝 session/new）；
//  2. mode=resume 时，先把控制面的 transcript 推过去（方案 A）；
//  3. 把 sessionId（codeg external_id）交给 onSession（可为 nil）：
//     dispatch claim 的 v1 回退键要靠它。
//
// 前两步都是 best-effort、同步执行（mkdir ≤15s、push ≤30s）；失败只记日志、
// 继续转发。调用时不持任何锁，只延迟后续行的投递，不卡 stdout/websocket 泵。
func sessionNewHook(logf func(format string, args ...any), fwd *pathrewrite.Mapper, mkdir func(context.Context, string) error, onSession func(mode, sid string)) func([]byte) {
	return func(raw []byte) {
		mode, sid, localCwd, ok := parseSessionNew(raw)
		if !ok {
			// 调试用：session/new 到了但没认出结构时，留一条脱敏记录，
			// 便于按实际报文校对字段名。
			var probe struct {
				Method string `json:"method"`
			}
			if json.Unmarshal(bytes.TrimSpace(raw), &probe) == nil && probe.Method == "session/new" {
				dump := redactSecrets(string(raw))
				if len(dump) > 500 {
					dump = dump[:500]
				}
				logf("ACP-SESSION-NEW-UNEXPECTED raw=%s", dump)
			}
			return
		}
		if onSession != nil {
			onSession(mode, sid)
		}
		remoteCwd := localCwd
		if fwd != nil {
			remoteCwd, _ = fwd.Path(localCwd)
		}
		if mkdir != nil {
			mctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if err := mkdir(mctx, remoteCwd); err != nil {
				logf("ACP-REMOTE-MKDIR-ERR cwd=%s err=%v（继续转发）", remoteCwd, err)
			} else {
				logf("ACP-REMOTE-MKDIR-OK cwd=%s", remoteCwd)
			}
			cancel()
		}
		if mode == "resume" && sid != "" {
			if claudeTranscriptReady(sid, localCwd, logf) {
				logf("ACP-TRANSCRIPT-PUSH-OK sid=%s", sid)
			} else {
				logf("ACP-TRANSCRIPT-PUSH-ERR sid=%s（继续转发）", sid)
			}
		}
	}
}

// acpFlags 是 acp-remote 的全部命令行参数。parseAcpFlags 只做解析，
// 不读配置、不建连接，便于单测。
type acpFlags struct {
	backend       string
	cfgPath       string
	cwd           string
	adapter       string
	adapterArgs   []string
	envKeys       string
	sets          []string
	verbose       bool
	fallback      bool
	waitMax       time.Duration
	waitSet       bool // -wait 是否被显式指定（未指定时用连接期默认排队上限）
	queuePriority int
	queueDeadline time.Duration
	syncMode      string
	syncMaxMB     int64
	syncIfMissing bool
	estMB         int64
	traceFlag     string
	tasksFlag     string
	envFile       bool
	envFrom       string
	// fileEnv is the parsed -env-from file. It is the same source used for
	// the lane environment, so credential-plane switches in that file are not
	// silently ignored just because they are absent from the process env.
	fileEnv         map[string]string
	settingsPath    string
	artifactsPath   string
	configDir       string
	configManifest  string
	ensure          bool
	localAdapter    string
	noLocalFallback bool
	pathRewrite     bool
	mcpTunnel       bool
	mcpURL          string
	mcpSecret       string
	mcpWrapper      string
	// PIN-1 lease pin：-pin-lease/-pin-mode flag，缺省回落 env
	// BRIDGE_PIN_LEASE/BRIDGE_PIN_MODE/BRIDGE_PIN_AFFINITY（flag 优先于 env）。
	pinLease    string
	pinMode     string
	pinAffinity string
	// §2.3 session-git 自检入口（session_git_cas_entry.go）：canary /
	// CAS sweep，不需 -adapter，不改 snapshot dedup flag 默认 off。
	sessionGitCanary         bool
	sessionGitCasSweep       string
	sessionGitRoot           string
	sessionGitCasGrace       time.Duration
	sessionGitCasRetentionV3 bool
	sessionGitCasDryRunClean bool
}

// lookupEnv resolves a setting from the 0600 env file first, then the process
// environment. The file is the documented rotation entry point; reading only
// os.Getenv here would make BRIDGE_CRED_* file-only configuration invisible to
// the dispatch/refresh/lease-end wiring.
func (f *acpFlags) lookupEnv(key string) string {
	if f != nil && f.fileEnv != nil {
		if v, ok := f.fileEnv[key]; ok {
			return v
		}
	}
	return os.Getenv(key)
}

var errNoAdapter = errors.New("acp-remote: 缺少 -adapter")

// flagParseError 包装 flag 包的解析错误与它已输出的用法文本。
type flagParseError struct {
	err   error
	usage string
}

func (e *flagParseError) Error() string { return e.err.Error() }
func (e *flagParseError) Unwrap() error { return e.err }

// parseAcpFlags 解析命令行。flag 包用 ContinueOnError + 捕获输出，
// 这样解析失败的文案与原来 ExitOnError 时一致（错误行 + 用法），
// 只是退出由调用方决定，便于单测。
func parseAcpFlags(args []string) (*acpFlags, error) {
	fs := flag.NewFlagSet("acp-remote", flag.ContinueOnError)
	var usage bytes.Buffer
	fs.SetOutput(&usage)
	backend := fs.String("backend", "", "远端后端名；auto 或空=合并候选按 resident>colab>kaggle 选择")
	cfgPath := fs.String("config", "", "backends.json 路径")
	cwd := fs.String("cwd", "", "本地工作目录（会按 path_map 映射到远端）")
	adapter := fs.String("adapter", "", "远端 adapter 可执行文件路径")
	envKeys := fs.String("env", "ANTHROPIC_AUTH_TOKEN,ANTHROPIC_BASE_URL,ANTHROPIC_API_KEY,ANTHROPIC_MODEL,ANTHROPIC_DEFAULT_FABLE_MODEL,ANTHROPIC_DEFAULT_HAIKU_MODEL,ANTHROPIC_DEFAULT_OPUS_MODEL,ANTHROPIC_DEFAULT_SONNET_MODEL,ANTHROPIC_REASONING_MODEL,CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC,CLAUDE_CODE_ATTRIBUTION_HEADER,CLAUDE_CODE_EXECUTABLE,CLAUDE_CONFIG_DIR,NODE_OPTIONS,UV_THREADPOOL_SIZE,PI_ACPINATOR_PI_BIN,PI_ACPINATOR_APPROVAL,PI_ACP_APPROVAL_MODE,BRIDGE_EST_MB,BRIDGE_LANE,BRIDGE_CRED_DIRECT_FETCH", "逗号分隔的本地环境变量白名单")
	var sets multiFlag
	fs.Var(&sets, "set", "额外下发 KEY=VALUE，可重复（覆盖 -env）")
	verbose := fs.Bool("log", false, "把 session 生命周期日志写到 stderr")
	fallback := fs.Bool("fallback", false, "指定后端未通过预检时改选其它远端")
	waitMax := fs.Duration("wait", 0, "无可用远端时最多排队等待多久（0=不等待）")
	queuePriority := fs.Int("queue-priority", 0, "排队优先级（越大越先）")
	queueDeadline := fs.Duration("queue-deadline", 0, "排队截止时间（从启动起算；0=只用 -wait）")
	syncMode := fs.String("sync", syncModePushIfManifestMismatch, "工作区同步：none|push|pull|both|push-if-manifest-mismatch（默认会话级按 manifest 判断）")
	syncMaxMB := fs.Int64("sync-max-mb", 0, "push 前本地目录大小上限（MB，0=不限；默认不限）")
	syncIfMissing := fs.Bool("sync-if-missing", true, "远端 cwd 不存在时先把本地工作区推上去（新 runtime 自愈）")
	estMB := fs.Int64("est-mb", 0, "远端进程预估常驻内存 MB（0=读 BRIDGE_EST_MB，再按 agent 策略值）")
	traceFlag := fs.String("trace", "", "trace id（默认随机生成）")
	tasksFlag := fs.String("tasks", tasklog.DefaultPath(), "任务历史 JSONL（off=关闭）")
	envFile := fs.Bool("env-file", true, "敏感环境变量写入远端 0600 临时文件，不进 argv")
	envFrom := fs.String("env-from", defaultEnvFrom(), "本地 0600 KEY=VALUE 密钥文件（默认 ~/.config/bridge/acp-remote.env；文件值优先于进程环境）")
	settingsPath := fs.String("settings", defaultSettingsPath(), "本地 claude 原配置 settings.json（默认 ~/.claude/settings.json；其 env 块里的模型变量优先于 spec 注入的进程环境，密钥除外；空=禁用）")
	artifactsPath := fs.String("artifacts", "", "工件清单路径（默认 ~/.config/bridge/artifacts.json，缺省用内置清单）")
	configDir := fs.String("config-dir", "", "控制面 agent 配置目录（含 agent-configs.json manifest；空=不推送）")
	configManifest := fs.String("config-manifest", "agent-configs.json", "配置 manifest 文件名")
	ensure := fs.Bool("ensure", true, "启动前确保远端 adapter/CLI 存在（幂等，只做校验时很快）")
	localAdapter := fs.String("local-adapter", os.Getenv("ACP_REMOTE_LOCAL_ADAPTER"), "远端不可用时可改跑的本地 adapter（空=不回落本地）")
	noLocalFallback := fs.Bool("no-local-fallback", false, "禁用本地 adapter 回退")
	pathRewrite := fs.Bool("path-rewrite", true, "按 path_map 改写 ACP 消息里的绝对路径")
	mcpTunnel := fs.Bool("mcp-tunnel", true, "在远端安装 codeg-mcp WebSocket 客户端并上传共享密钥")
	mcpURL := fs.String("mcp-url", envOr("CODEG_MCP_WS_URL", "wss://colab.uglycat.cc/v1/mcp"), "codeg-mcp WebSocket 入口")
	mcpSecret := fs.String("mcp-secret-file", defaultMCPSecretPath(), "控制面 mcp-relay 共享密钥文件（0600）")
	mcpWrapper := fs.String("mcp-wrapper", "/usr/local/bin/codeg-mcp", "远端 codeg-mcp 客户端安装路径")
	// PIN-1：flag 缺省取同名 env，显式给 flag 时 flag 优先（flag 包默认行为）。
	pinLease := fs.String("pin-lease", envOr("BRIDGE_PIN_LEASE", ""), "pin 目标租约 backend:runtime_id:generation（代次必填；空=不 pin；env BRIDGE_PIN_LEASE）")
	pinMode := fs.String("pin-mode", envOr("BRIDGE_PIN_MODE", ""), "pin 模式 strict|prefer|probe（env BRIDGE_PIN_MODE）")
	pinAffinity := fs.String("pin-affinity", envOr("BRIDGE_PIN_AFFINITY", ""), "prefer 亲和奖励量级（分钟等价，空=保守默认；env BRIDGE_PIN_AFFINITY）")
	sgCanary := fs.Bool("session-git-canary", false, "只跑 session-git snapshot dedup/zstd canary 自检后退出（不需 -adapter）")
	sgSweep := fs.String("session-git-cas-sweep", "", "全局 CAS sweep 自检：dry-run（零删）|apply（须双断言过 enable check）；空=不跑")
	sgRoot := fs.String("session-git-root", "", "session-git 根目录（默认 ~/.local/state/bridge/session-git；仅自检入口用）")
	sgGrace := fs.Duration("session-git-cas-grace", 24*time.Hour, "CAS sweep 孤儿宽限期（mtime 太新不删）")
	sgRetentionV3 := fs.Bool("session-git-cas-retention-v3", false, "断言已部署 retention 认 v3/objects（sweep apply 前置）")
	sgDryRunClean := fs.Bool("session-git-cas-dry-run-clean", false, "断言 dry-run 孤儿清单已核过（sweep apply 前置）")
	if err := fs.Parse(args); err != nil {
		return nil, &flagParseError{err: err, usage: usage.String()}
	}

	adapt := *adapter
	if adapt == "" && fs.NArg() > 0 {
		adapt = fs.Arg(0)
	}
	if adapt == "" && !*sgCanary && *sgSweep == "" {
		return nil, errNoAdapter
	}
	adapterArgs := fs.Args()
	if len(adapterArgs) > 0 && adapterArgs[0] == adapt {
		adapterArgs = adapterArgs[1:]
	}
	cfg := *cfgPath
	if cfg == "" {
		cfg = defaultConfigPath()
	}
	return &acpFlags{
		backend: *backend, cfgPath: cfg, cwd: *cwd, adapter: adapt,
		adapterArgs: adapterArgs, envKeys: *envKeys, sets: []string(sets),
		verbose: *verbose, fallback: *fallback, waitMax: *waitMax,
		queuePriority: *queuePriority, queueDeadline: *queueDeadline,
		waitSet:  waitExplicit(fs),
		syncMode: *syncMode, syncMaxMB: *syncMaxMB, syncIfMissing: *syncIfMissing,
		estMB: *estMB, traceFlag: *traceFlag, tasksFlag: *tasksFlag,
		envFile: *envFile, envFrom: *envFrom, settingsPath: *settingsPath,
		artifactsPath: *artifactsPath, ensure: *ensure,
		configDir: *configDir, configManifest: *configManifest,
		localAdapter: *localAdapter, noLocalFallback: *noLocalFallback,
		pathRewrite: *pathRewrite, mcpTunnel: *mcpTunnel, mcpURL: *mcpURL,
		mcpSecret: *mcpSecret, mcpWrapper: *mcpWrapper,
		pinLease: *pinLease, pinMode: *pinMode, pinAffinity: *pinAffinity,
		sessionGitCanary: *sgCanary, sessionGitCasSweep: *sgSweep,
		sessionGitRoot: *sgRoot, sessionGitCasGrace: *sgGrace,
		sessionGitCasRetentionV3: *sgRetentionV3,
		sessionGitCasDryRunClean: *sgDryRunClean,
	}, nil
}

// resolvePinOptions 把 flag/env 解析成 preflight.Options 的 pin 字段。
// flag 与 env 同填时 flag 优先（parseAcpFlags 里 flag 缺省值就是 env，显式
// flag 覆盖）；pin-lease 非法（格式/代次）直接报错，不静默忽略。
func resolvePinOptions(f *acpFlags) (lease sched.PinLease, mode string, affinity float64, err error) {
	lease, err = sched.ParsePinLease(f.pinLease)
	if err != nil {
		return lease, "", 0, fmt.Errorf("-pin-lease/BRIDGE_PIN_LEASE: %w", err)
	}
	mode = strings.ToLower(strings.TrimSpace(f.pinMode))
	switch mode {
	case "", sched.PinModeStrict, sched.PinModePrefer, sched.PinModeProbe:
	default:
		return lease, "", 0, fmt.Errorf("-pin-mode/BRIDGE_PIN_MODE 非法 %q（应为 strict|prefer|probe）", f.pinMode)
	}
	if strings.TrimSpace(f.pinAffinity) != "" {
		v, perr := strconv.ParseFloat(strings.TrimSpace(f.pinAffinity), 64)
		if perr != nil || v < 0 {
			return lease, mode, 0, fmt.Errorf("-pin-affinity/BRIDGE_PIN_AFFINITY 必须是非负浮点，得到 %q", f.pinAffinity)
		}
		affinity = v
	}
	return lease, mode, affinity, nil
}

func main() {
	// 不预设 GOMEMLIMIT/GOGC 自设帽；需要边界时由部署/驱动显式注入 env。
	f, err := parseAcpFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, errNoAdapter) {
			fmt.Fprintln(os.Stderr, "用法: acp-remote -backend NAME -adapter /remote/path [adapter args...] [-env K1,K2] [-set K=V]...")
			os.Exit(2)
		}
		var fe *flagParseError
		if errors.As(err, &fe) {
			fmt.Fprint(os.Stderr, fe.usage)
			if errors.Is(fe.err, flag.ErrHelp) {
				os.Exit(0)
			}
		}
		os.Exit(2)
	}
	if f.sessionGitSelfCheck() {
		os.Exit(runSessionGitSelfCheck(f, os.Stdout))
	}
	code, fatalMsg := runAcp(f)
	if fatalMsg != "" {
		fail("%s", fatalMsg)
	}
	os.Exit(code)
}

// acpConfig 是运行一次会话所需的派生配置：路由、路径映射、trace、
// 任务记录路径、agent 类型与内存预算。
type acpConfig struct {
	rt        *router.Router
	localCwd  string
	remoteCwd string
	fwd       *pathrewrite.Mapper
	rev       *pathrewrite.Mapper
	trace     string
	tasksPath string
	agent     string
	policy    sched.Policy
	estMB     int64
	lane      string
	// pushMode 是启动时校验过的 BRIDGE_WORKSPACE_PUSH_MODE（on|shadow|off）。
	// 空值只出现在单测/嵌入式 runner，由 workspacePushMode() 按默认 on 解析。
	pushMode workspacePushMode
}

// loadAcpConfig 加载路由并派生本地/远端工作目录、路径映射与 trace。
func loadAcpConfig(f *acpFlags) (*acpConfig, error) {
	rt, err := router.Load(f.cfgPath)
	if err != nil {
		return nil, fmt.Errorf("加载配置 %s: %w", f.cfgPath, err)
	}
	localCwd := f.cwd
	if localCwd == "" {
		localCwd, _ = os.Getwd()
	}
	localCwd = filepath.Clean(localCwd)
	if localCwd == string(filepath.Separator) {
		// “加载配置项”等无会话操作派生 adapter 时，codeg 把子进程 cwd
		// 设为自身的 "/"（容器根），它不是工作区：path_map 映不出去，
		// 远端 resolvePath 会以 403 拒绝 Stat 与 session/new，describe
		// 因此失败；"/" 下也没有可同步的工程。用 $HOME 作本地占位目录
		//（path_map 会把它映成 /work），拿不到可用 HOME 时远端仍钳到
		// /work（与 relay 空 cwd 的默认值一致），绝不把 "/" 发往远端。
		if home, err := os.UserHomeDir(); err == nil {
			if clean := filepath.Clean(home); clean != string(filepath.Separator) {
				if fi, err := os.Stat(clean); err == nil && fi.IsDir() {
					localCwd = clean
				}
			}
		}
	}
	remoteCwd := pathmap.Map(localCwd, rt.Config().PathMap)
	if remoteCwd == string(filepath.Separator) {
		// path_map 没有任何规则能覆盖 "/"：钳到 /work。
		remoteCwd = "/work"
	}
	cfg := &acpConfig{
		rt:        rt,
		localCwd:  localCwd,
		remoteCwd: remoteCwd,
	}
	cfg.fwd = pathrewrite.New(rt.Config().PathMap, false)
	cfg.rev = pathrewrite.New(rt.Config().PathMap, true)
	cfg.trace = f.traceFlag
	if cfg.trace == "" {
		cfg.trace = preflight.NewTraceID()
	}
	tlPath := strings.TrimSpace(f.tasksFlag)
	if tlPath == "off" || tlPath == "0" {
		tlPath = ""
	}
	cfg.tasksPath = tlPath
	cfg.agent = agentFromAdapter(f.adapter)
	cfg.policy = acpPolicy()
	cfg.estMB = f.estMB
	// MEM-1 声明通道：派发侧经 BRIDGE_EST_MB 声明 est_mb（优先级高于策略默认，
	// 低于显式 -est-mb）；BRIDGE_LANE 声明 lane 类，准入用画像 p90。
	if cfg.estMB <= 0 {
		if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("BRIDGE_EST_MB")), 10, 64); err == nil && v > 0 {
			cfg.estMB = v
		}
	}
	if cfg.estMB <= 0 {
		cfg.estMB = cfg.policy.RemoteCost(cfg.agent)
	}
	cfg.lane = strings.TrimSpace(os.Getenv("BRIDGE_LANE"))
	return cfg, nil
}

// collectAcpEnv 收集要下发到远端的环境变量。
// 0600 env 文件是轮换入口：文件里的值优先于 codeg spec 注入的进程环境，
// 这样替换文件即可轮换密钥，不用重新创建/下发 custom agent。
// settings.json 是原配置：模型变量以它为准，优先于 spec 的进程环境，
// 但低于 env 文件；读不到/解析失败时告警并退回 spec 值，不致命。
func collectAcpEnv(f *acpFlags, trace string) ([]string, error) {
	fileEnv, ferr := loadEnvFile(f.envFrom)
	if ferr != nil {
		return nil, fmt.Errorf("读取 %s 失败: %w", f.envFrom, ferr)
	}
	f.fileEnv = fileEnv
	settingsEnv, serr := loadSettingsEnv(f.settingsPath)
	if serr != nil {
		fmt.Fprintf(os.Stderr, "[acp-remote] 读原配置 %s 失败（%v），模型变量退回 spec 值\n", f.settingsPath, serr)
		settingsEnv = map[string]string{}
	}
	envPairs := collectEnvPairs(strings.Split(f.envKeys, ","), fileEnv, settingsEnv, os.LookupEnv)
	envPairs = append(envPairs, f.sets...)
	// 远端 adapter/CLI 的日志里带上同一个 trace；它不含密钥。
	envPairs = append(envPairs, "BRIDGE_TRACE_ID="+trace, "BRIDGE_TASK_ID="+trace)
	return envPairs, nil
}

// waitExplicit 判断 -wait 是否被显式指定。
//
// 未指定时走连接期默认排队（dispatchWaitDefault）：派发时没有健康租约
// 不再立刻失败（codeg 上会留下一条 Initialize 4s Error、external_id 为空
// 的 cancelled 空壳），而是在连接阶段排队等租约，最长 10 分钟。
func waitExplicit(fs *flag.FlagSet) bool {
	set := false
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "wait" {
			set = true
		}
	})
	return set
}

// dispatchWaitDefault 是连接期排队上限（可用 BRIDGE_DISPATCH_WAIT 覆盖）。
func dispatchWaitDefault() time.Duration {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_DISPATCH_WAIT")); v != "" {
		if v == "0" || v == "off" {
			return 0
		}
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return 10 * time.Minute
}

// dispatchWaitBudget 返回连接期排队上限：显式 -wait 用它，否则用默认 10 分钟。
// 不依赖 acpRunner，runAcp 在构造 runner 之前也要用它判定是否值得排队。
func dispatchWaitBudget(f *acpFlags) time.Duration {
	if f.waitSet {
		return f.waitMax
	}
	if f.waitMax > 0 {
		return f.waitMax
	}
	return dispatchWaitDefault()
}

// waitBudget 返回连接期排队上限（dispatchWaitBudget 的方法形式）。
func (r *acpRunner) waitBudget(f *acpFlags) time.Duration {
	return dispatchWaitBudget(f)
}

// setQueueStarted 记录排队开始时间（任务记录 queued_ms 用）。
func (r *acpRunner) setQueueStarted(t time.Time) {
	r.queueStarted = t
	if !t.IsZero() {
		r.rec.QueuedMS = time.Since(t).Milliseconds()
	}
}

// fastFailWait 返回确定不可用候选集的排队上限；0 表示不快速失败。
func fastFailWait(rejected string) time.Duration {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_DISPATCH_FASTFAIL")); v != "" {
		if v == "0" || v == "off" {
			return 0
		}
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	r := strings.ToLower(rejected)
	for _, k := range []string{"saturated", "503", "cooldown", "空载", "unhealthy", "disabled"} {
		if strings.Contains(r, k) {
			return 60 * time.Second
		}
	}
	return 0
}

// dispatchRecheck 是排队期间重新准入的周期（spec：15s）。
func dispatchRecheck() time.Duration {
	if d := durationEnv("BRIDGE_DISPATCH_RECHECK"); d > 0 {
		return d
	}
	return 15 * time.Second
}

// effectiveWait 是 -wait 与 -queue-deadline 的实际等待上限（取较小者）。
func effectiveWait(waitMax, queueDeadline time.Duration) time.Duration {
	waitFor := waitMax
	if queueDeadline > 0 && queueDeadline < waitFor {
		waitFor = queueDeadline
	}
	return waitFor
}

// waitForTargets 实现 -wait：无可用远端时排队等待。返回排队开始时间
// （零值表示没排过队，供任务记录填 QueuedMS）与更新后的 targets/rejected。
//
// 与 exec 共用同一个跨进程 FIFO 票据队列。只有队首能跑预检，
// 避免多个等待者每 2s 一起抢刚释放的槽位；执行端 max_sessions 仍是最终闸门。
func waitForTargets(rt *router.Router, ctx context.Context, f *acpFlags, opts preflight.Options, agent string, estMB int64, trace string, targets []preflight.Target, rejected string, waitMax time.Duration) (time.Time, []preflight.Target, string) {
	if len(targets) > 0 || waitMax <= 0 {
		return time.Time{}, targets, rejected
	}
	if f == nil {
		f = &acpFlags{}
	}
	// Empty-backend plan (empty_backend.go): all candidates empty is a
	// determined supply exhaustion, not a queue wait. Return immediately
	// with machine rows instead of burning the queue budget (and never
	// dereference a nil router re-checking candidates that cannot appear).
	plan := planCandidateWait(rejected, false)
	if plan.SupplyExhausted {
		out := rejected
		if len(plan.SkipRows) > 0 {
			out += "; " + strings.Join(plan.SkipRows, "; ")
		}
		return time.Time{}, nil, supplyExhaustedRejected(out)
	}
	if rt == nil {
		// No router to re-admit from: queueing cannot change the outcome.
		return time.Time{}, targets, rejected
	}
	queueStarted := time.Now()
	queue := taskqueue.Open("")
	waitFor := effectiveWait(waitMax, f.queueDeadline)
	if plan.WaitKnown && plan.Wait > 0 && plan.Wait < waitFor {
		// True-failure cooldown / saturated: wait once, capped by the plan,
		// never roll the full queue budget.
		waitFor = plan.Wait
	}
	// 快速失败：候选全为 saturated/空载/cooldown 等确定不可用类时不占满
	// 10m 排队预算（queue_exhausted 63 次真杀路）；60s 内无候选转 ready
	// 即终局，successor 由上层带退避重派。env BRIDGE_DISPATCH_FASTFAIL 可调，0 关闭。
	if ff := fastFailWait(rejected); ff > 0 && ff < waitFor {
		waitFor = ff
	}
	recheck := dispatchRecheck()
	ticket := taskqueue.Ticket{
		ID: trace, PID: os.Getpid(), StartTicks: taskqueue.SelfStartTicks(),
		EstMB: estMB, Want: f.backend, Agent: agent,
		Priority: f.queuePriority,
	}
	if f.queueDeadline > 0 {
		ticket.DeadlineMS = queueStarted.Add(f.queueDeadline).UnixMilli()
	}
	queued := false
	if _, qerr := queue.Enqueue(ticket); qerr != nil {
		if f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] 排队 trace=%s：队列不可用（%v），退化为独立轮询；%s；最多等 %s\n",
				trace, qerr, rejected, waitFor.String())
		}
	} else {
		queued = true
		if f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] 排队 trace=%s：%s；最多等 %s（priority=%d）\n",
				trace, rejected, waitFor.String(), f.queuePriority)
		}
	}
	deadline := time.Now().Add(waitFor)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	lastPos := -2
	lastAdmit := time.Now().Add(-recheck)
	for len(targets) == 0 && time.Now().Before(deadline) {
		<-tick.C
		if queued {
			head, pos, total, herr := queue.Head(trace)
			if herr != nil {
				if _, e := queue.Enqueue(ticket); e != nil {
					queued = false
				}
				continue
			}
			if !head {
				if pos != lastPos && f.verbose {
					lastPos = pos
					fmt.Fprintf(os.Stderr, "[acp-remote] 排队 trace=%s：前面还有 %d 个（共 %d）\n",
						trace, pos, total)
				}
				continue
			}
			lastPos = -1
		}
		// 重新准入每 15s 一次：预检要探执行端，2s 一轮会把租约压垮；
		// 队列位置仍然 2s 一刷，队首才能进预检。
		if time.Since(lastAdmit) < recheck {
			continue
		}
		lastAdmit = time.Now()
		for _, b := range rt.Config().Backends {
			rt.Invalidate(b.Name)
		}
		targets, rejected = remoteTargets(rt, ctx, f.backend, opts, f.fallback, trace)
		if len(targets) > 0 {
			// Half-open: a previously empty endpoint that re-registered
			// gets exactly one canary slot this round.
			targets, _ = filterHalfOpenCanary(plan.EmptyNames, targets)
		}
		if len(targets) > 0 && queued {
			_ = queue.Leave(trace)
		}
	}
	if queued && len(targets) == 0 {
		_ = queue.Leave(trace)
	}
	if len(targets) > 0 && f.verbose {
		fmt.Fprintf(os.Stderr, "[acp-remote] 排队结束 trace=%s：backend=%s reason=%s\n",
			trace, targets[0].Backend.Name, targets[0].Reason)
	}
	return queueStarted, targets, rejected
}

// acpRunner 是一次 acp-remote 运行的共享状态：参数、派生配置、
// 任务记录、可重放输入与远端会话句柄。runTargets 的各步骤是它的方法，
// 共享同一份任务记录与日志，避免 main 里层层传参。
type acpRunner struct {
	f        *acpFlags
	cfg      *acpConfig
	ctx      context.Context
	mgr      *sched.Manager
	envPairs []string
	// piCredEnv 是本次同步从 cred:// 引用解出的密钥环境变量（只进 0600
	// env 文件 / 子进程环境，不写配置、不进日志）。
	piCredEnv           []string
	logf                func(format string, args ...any)
	decision            *dispatchDecisionLog
	appendTask          func(tasklog.Record)
	rec                 tasklog.Record
	startedAt           time.Time
	peakRSS             atomic.Int64
	remotePID           atomic.Int64
	errTail             *tasklog.TailBuffer
	stderrRedactor      *tasklog.RedactingWriter
	queueStarted        time.Time
	in                  *sessionclient.Input
	outWriter           io.Writer
	rawOutWriter        io.Writer // turn 重试 writer 下游：放弃重试时扣住的响应绕开重试 writer 从这里放行
	flushOut            func() error
	turnRetry           *sessionclient.TurnRetrier
	activeClient        atomic.Pointer[client.Client]
	mcpWrapperEffective atomic.Value
	mcpCanonical        string
	// mcpExecOverride 仅供测试注入：非 nil 时 mcpReadyGate 用它代替
	// activeClient.Exec 做探活（wrapper 存在性 + 原生 initialize）。
	mcpExecOverride mcpExecFunc
	mcpPathMap      map[string]string
	pathMapMu       sync.RWMutex
	targetHealth    atomic.Pointer[client.Health]
	// pushedThisProcess 记录本进程已成功推过的 (local, remote, manifest hash)：
	// spawn 重试会再次进入预同步，显式 -sync push / checkout 修复路径若不查这里
	// 就会每轮重压整包（BRIDGE-PUSH-FD-LEAK-20261223 的重试放大面）。
	pushedMu          sync.Mutex
	pushedThisProcess map[string]struct{}
	baseRemoteCwd     string
	backend           string // 当前落点后端名（runSession 设置）
	// nowFn/sleepFn 仅供测试注入虚拟时钟（nil = time.Now / 真实等待）。
	// 迁移选路的分钟级冷却预算场景需要它才能确定性复现（见 migrate.go）。
	nowFn   func() time.Time
	sleepFn func(time.Duration) bool
	// Stage4：派发时能力票接线（默认关闭；见 cred_dispatch.go）。
	credDispatch     *credDispatchIssuer
	credSpawnRefused bool // do not downgrade after an executor credential rejection
	// 派发能力票的仓绑定探测（见 cred_repo_probe.go）：adapter spawn 后对
	// 目标仓 info/refs 做一次真实探测，失败按结构化 blocked 终局。
	credRepoProbeMu       sync.Mutex
	credRepoProbeTarget   *credRepoProbeTarget
	credRepoProbeDone     string
	credRepoProbeFailure  *credRepoProbeFailure
	credRepoProbeRetries  int
	credRepoProbeDeadline time.Time
	// credRepoProbeKnown remembers broker+repo bindings already verified by a
	// real probe in this process. A migration re-issues the capability on a
	// new lease but does not change the repository binding, so a transient
	// probe there may degrade explicitly instead of ending the lane.
	credRepoProbeKnown     map[string]time.Time
	credRepoProbeEvidence  func(context.Context, string) (bool, string)
	credRepoProbeDegraded  string
	credRepoProbeMigration bool
	repoProbeFn            credRepoProbeFunc
	// checkoutOriginNegative is a short negative cache for pre-capability
	// origin probes whose result is credential-indeterminate. Without it a
	// missing/expired token is re-probed (and denied) on every placement.
	checkoutOriginNegativeMu sync.Mutex
	checkoutOriginNegative   map[string]checkoutOriginNegativeEntry
	// attemptCancel cancels only the current session attempt (transient probe
	// retry must not poison r.ctx for the replacement lease).
	attemptCancelMu sync.Mutex
	attemptCancel   context.CancelFunc
	// 心跳驱动的滑动续期（与 credDispatch 同时创建；见 credHeartbeat）。
	credRenew *credHeartbeat
	// 派发路径上的租约凭据刷新（见 cred_refresh.go）。
	credRefresh credRefreshConfig
	// Stage7b：租约非正常死亡时的 cred-lease end 钩子（默认关闭；见
	// cred_lease_end.go）。
	leaseEnd *leaseEndSupervisor
	// dispatch 幂等状态（A-v1）。首个 prompt 到达前不知道 external_id 与
	// prompt 文本，claim 只能在那时做；启动时只查显式 BRIDGE_DISPATCH_ID。
	// OnWelcome（pump goroutine）与 OnRawLine（Feed goroutine）都会碰
	// 这些字段，用 dispatchMu 串行化；ledger/receipts 文件本身另有 flock。
	dispatchMu         sync.Mutex
	migrationInit      []byte
	migrationMCP       json.RawMessage
	dispatchID         string // prompt 首行 [dispatch:id:token] 标记里的 id
	dispatchToken      string // 同标记里的 token（绑定派发脚本那次调用）
	dispatchExternalID string // session/new 的 sessionId（codeg external_id）
	// sessionCwd 是 codeg 在 session/new（或 session/load）里声明的真实工作区。
	// 生产 -cwd 可能是 "/tmp" 占位符，因此它比 r.cfg.localCwd 更可信；
	// 只在 repo 选择时使用，不改变工作区同步/路径映射。
	sessionCwdMu    sync.Mutex
	sessionCwd      string
	dispatchChecked bool           // 首个 prompt 的 claim 已做
	dispatchRefused bool           // 已拒绝（duplicate/收据复用），进程即将退出
	promptForwarded bool           // 至少一个 session/prompt 已到达（accepted 判定用）
	lastPromptText  string         // 最近一次 session/prompt 的文本（迁移后继续时给 agent 定位）
	welcome         *proto.Welcome // 首个 Welcome（OnWelcome 存）
	welcomeAccepted bool           // Welcome accepted 行已写

	// —— ROOTFIX-L3：会话状态持续同步 + 跨租约迁移 ——
	opts preflight.Options // 预检选项（迁移时复用它重新准入）
	// —— ROOTFIX-L3FIX2：池内在途预留 ——
	// 一次派发最多持有一笔（preflight 保证一次 Choose 只记一笔）；
	// 绑定成功/失败/换端/迁移/退出都交还，不能只靠 60s TTL。
	inflight *inflightHold
	// admitFn 仅供测试注入：迁移时的租约准入。线上为 nil（走 preflight）。
	admitFn func(preflight.Options) []preflight.Target
	sesslog *sessionlog.Writer // 会话事件（迁移/同步可见性）
	// END 事件恰好一次守卫（dash 完成率口径）：emitEndOnce 前置，
	// endEmitted 置位后任何路径不再写 END（coldstart/queue 与正常终局
	// 互斥）。sesslog 为 nil 时不消费该守卫。
	endMu      sync.Mutex
	endEmitted bool
	syncMu     sync.Mutex     //
	syncer     *sessionSyncer // 当前会话的同步器（session/new 后启动）
	migrated   atomic.Int64   // 已完成的跨租约迁移次数

	// —— HIB-WAKE-FIX：跨进程执行端会话凭据 ——
	resumeStore     *resumeStore
	resumeSID       string // codeg 显式要求恢复的 external_id（BRIDGE_RESUME_SESSION_ID）
	resumePersistMu sync.Mutex
	resumeLastSaved string
	resumeHeadAt    time.Time
	resumeHeadSeq   uint64
	// 跨进程 attach 的就绪信号：setupIO 可能早于 runTargets 收到
	// session/load，先等 token attach 落定，避免把会话文件预同步压在
	// thaw 之前（唤醒关键路径）。
	resumeWillAttach atomic.Bool
	resumeSettled    chan struct{}
	resumeSettleOnce sync.Once
	// resumeAttached 表示本次 Run 已经用持久凭据真正 attach 回旧会话
	//（Welcome.Resumed=true）。此时 session/load 不再依赖控制面的文件推送，
	// 旧 adapter 的进程内上下文还在。
	resumeAttached atomic.Bool

	// —— ROOTFIX-L3FIX5：连接期排队 + 延迟绑定 ——
	// dh 非空表示本次运行走「无租约→本地握手→租约到位再绑定」路径
	// （见 deferred.go）。租约一来 markLeased，之后字节全部原样交给远端。
	dh *deferredHandshake
	// requeueWanted 由 runTargets 在「所有远端都没绑定成功」时置位：
	// 延迟绑定模式下这意味着会话还没在任何租约上跑过，可以回到排队态。
	requeueWanted bool
	// transientDeadline 是瞬时后端失败（503 busy 等）退避重试的预算终点；
	// 首次命中瞬时失败时按 waitBudget 初始化（0 预算表示不限）。
	transientDeadline time.Time
	// artifactBypassBackoff is set by the artifact backoff retry so the next
	// ensure really re-probes the endpoint (see artifact.EnsureOptions).
	artifactBypassBackoff bool
	// writeMu 串行化我们自己写给 codeg 的应答（排队期本地握手），
	// 避免与 pump 的输出交错成半行。
	credDeployWindowExhausted bool
	spawnTargets              []preflight.Target
	pendingTransientAlts      []preflight.Target
	transientExpandFn         func(tried []preflight.Target) []preflight.Target
	writeMu                   sync.Mutex
	promptMu                  sync.Mutex
	pendingPrompt             json.RawMessage
	pendingPromptSID          string

	// —— ROOTFIX-L5R5-ITEM4：冷启动分级预算 ——
	// cold 非空表示本次派发有可准入租约、按「冷启动预算 + 就绪 deadline」
	// 处理 adapter 慢启动（见 coldstart.go）。
	cold *coldStart
	// preBind 非空表示多仓派发时进程 cwd 无法解析任务仓（例如 /tmp 占位符），
	// 且真实 workspace 只会在 codeg 的 session/new/load 里到达：先本地应答
	// initialize，等真实 cwd 后再签发 capability 并启动 adapter（见
	// dispatch_cwd_gate.go）。默认关闭，不影响单仓/进程 cwd 可解析的部署。
	preBind *dispatchCwdGate
	// cancelRun 取消根 ctx：冷启动预算耗尽时用它让 sessionclient 立刻
	// 回收远端会话，而不是把会话挂在槽上等 codeg 60s 超时。
	cancelRun context.CancelFunc
}

// openTurnRetryLog 给 TurnRetrier 的判定日志开一个落盘通道（B 层可观测性，2026-11-27）。
//
// 背景：TurnRetrier 的日志之前只走 r.logf，而 r.logf 只在 -log（verbose）
// 时写 stderr；生产 spec 不带 -log，于是判定日志在生产上完全不可见，
// 11-27 的可控 504 实测因此无法区分“prompt 没被跟踪”与“sessionId 为空”。
// 本函数返回的 logf 把每一行同时写进落盘文件与 stderr（不再受 verbose 门控）：
// 文件与 tasks JSONL 同目录（turn-retry.log），tasks 关掉时退回
// $HOME/.local/state/bridge/turn-retry.log；写文件失败时只写 stderr，不致命。
// 每行带 trace，便于多会话并发时按会话区分；内容只含判定字段，不含 prompt 文本。
func openTurnRetryLog(tasksPath, trace string) func(string, ...any) {
	path := ""
	if tl := strings.TrimSpace(tasksPath); tl != "" {
		if dir := filepath.Dir(tl); dir != "." && dir != "" {
			path = filepath.Join(dir, "turn-retry.log")
		}
	}
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, ".local", "state", "bridge", "turn-retry.log")
		}
	}
	var mu sync.Mutex
	var f *os.File
	if path != "" {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if fh, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			f = fh
		}
	}
	return func(format string, args ...any) {
		line := fmt.Sprintf("[turn-retry] %s trace=%s %s\n", time.Now().Format(time.RFC3339), trace, fmt.Sprintf(format, args...))
		mu.Lock()
		if f != nil {
			_, _ = f.WriteString(line)
		}
		mu.Unlock()
		_, _ = fmt.Fprint(os.Stderr, line)
	}
}

// newAcpRunner 建 runner 并写 start 任务记录。
func newAcpRunner(f *acpFlags, cfg *acpConfig, mgr *sched.Manager, envPairs []string, queueStarted time.Time, targets []preflight.Target) *acpRunner {
	rootCtx, cancelRun := coldStartContext()
	r := &acpRunner{
		f: f, cfg: cfg, ctx: rootCtx, cancelRun: cancelRun, mgr: mgr,
		envPairs: envPairs, queueStarted: queueStarted,
		errTail:     tasklog.NewTail(4096),
		startedAt:   time.Now(),
		inflight:    newInflightHold(mgr),
		resumeStore: newResumeStore(""),
		resumeSID:   resumeSessionIDFromEnv(),
	}
	r.stderrRedactor = tasklog.NewRedactingWriter(io.MultiWriter(os.Stderr, r.errTail))
	if cfg != nil {
		r.decision = openDispatchDecisionLog(cfg.tasksPath, cfg.trace)
	}
	r.resumeSettled = make(chan struct{})
	if r.resumeSID != "" {
		if rec, err := r.resumeStore.load(r.resumeSID); err == nil && rec != nil {
			r.resumeWillAttach.Store(true)
		}
	}
	r.logf = func(format string, args ...any) {
		// Credential-plane audit lines are operational state, not debug noise:
		// keep them visible without -log so a skipped derive is never silent.
		if f.verbose || strings.HasPrefix(format, "CRED-") {
			// 远端 Meta 帧会带完整 argv（含环境变量）；日志必须脱敏。
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s %s\n", cfg.trace, redactSecrets(fmt.Sprintf(format, args...)))
		}
	}
	// Stage4 dispatch-time capability wiring. newCredDispatchIssuer returns nil
	// when BRIDGE_CRED_DISPATCH is unset/off, so the default path is identical.
	// Credential-plane settings use the same env-file-first source as the lane
	// environment; process-env-only lookup silently ignored production config.
	r.credRefresh = parseCredRefreshConfig(f.lookupEnv)
	r.credDispatch = newCredDispatchIssuer(f.lookupEnv, f.envFile, r.logf)
	if r.credDispatch != nil {
		// Sliding renewal rides the session heartbeat (same ticker as ping):
		// near-expiry only, single flight, broker retry_after backoff.
		r.credRenew = newCredHeartbeat(r.activeDispatchCred, r.renewDispatchCredHandle, r.credDispatch.cfg.Spec.TTL, r.logf)
	}
	if r.credDispatch == nil {
		if raw := strings.TrimSpace(f.lookupEnv(envCredDispatch)); raw != "" {
			r.logf("CRED-DISPATCH-SKIP trace=%s reason=dispatch-%s", cfg.trace, raw)
		}
	} else if r.credDispatch.err == nil {
		r.logf("CRED-DISPATCH-ENABLED trace=%s socket=%s mode=%s", cfg.trace, r.credDispatch.cfg.AdminSocket, r.credDispatch.cfg.Mode)
	} else {
		r.logf("CRED-DISPATCH-CONFIG-ERR trace=%s err=%v", cfg.trace, r.credDispatch.err)
	}
	// Stage7b lease-death hook. Off unless BRIDGE_CRED_LEASE_END=on.
	if sup, lerr := newLeaseEndSupervisor(f.lookupEnv, r.logf); lerr != nil {
		r.logf("CRED-LEASE-END-OFF trace=%s err=%v", cfg.trace, lerr)
	} else if sup != nil {
		r.leaseEnd = sup
		r.logf("CRED-LEASE-END-ENABLED trace=%s socket=%s", cfg.trace, f.lookupEnv(envCredAdminSocket))
	}
	tlPath := cfg.tasksPath
	r.appendTask = func(rec tasklog.Record) {
		if tlPath == "" {
			return
		}
		if rec.LaneID == "" {
			rec.LaneID = laneInboxLaneID()
		}
		if rec.ExternalID == "" {
			r.dispatchMu.Lock()
			rec.ExternalID = r.dispatchExternalID
			r.dispatchMu.Unlock()
		}
		_ = tasklog.Append(tlPath, rec)
	}
	// 会话事件文件：acp-remote 以前不写 sessionlog，迁移/同步的可见性
	// 全靠 stderr；写入后 dash/排障都能按 trace 对上同一条会话。
	if cfg != nil && cfg.tasksPath != "" {
		r.sesslog = sessionlog.NewWriter(sessionlog.DefaultPath(), sessionlog.NewSessionID(), cfg.localCwd)
		r.sesslog.SetTrace(cfg.trace)
		// Identity is only recorded when the launcher actually provided it.
		// A missing BRIDGE_LANE_ID stays empty (UNKNOWN downstream), never a
		// guessed lane.
		r.sesslog.SetLaneID(laneInboxLaneID())
	}
	r.rec = tasklog.Record{
		Phase: "start", Trace: cfg.trace, Kind: "acp", Agent: cfg.agent,
		Cwd: cfg.remoteCwd, Adapter: filepath.Base(f.adapter), EstMB: cfg.estMB,
		LaneID: laneInboxLaneID(), StartedAt: tasklog.NowMS(),
	}
	if !queueStarted.IsZero() {
		r.rec.QueuedMS = time.Since(queueStarted).Milliseconds()
	}
	if len(targets) > 0 {
		setAcpTaskTarget(&r.rec, targets[0])
	}
	r.appendTask(r.rec)
	// turn 级重试（B 层，2026-11-25）：默认开启，预算走 BRIDGE_TURN_RETRY_*。
	// 注入回调把“继续”prompt 追加到 stdin 日志，由发送协程发给远端；
	// 只有同一 agent 上的继续，不走换后端/本地回落（见 turnretry.go）。
	r.turnRetry = sessionclient.NewTurnRetrier(
		sessionclient.TurnRetryConfigFromEnv(os.LookupEnv),
		openTurnRetryLog(cfg.tasksPath, cfg.trace),
		func(line []byte) {
			if r.in != nil {
				r.in.Append(line)
			}
		},
	)
	// 决策日志带 run 级 trace=，便于按 run 归因（F §4.3(a)）。
	r.turnRetry.SetTraceID(cfg.trace)
	// 静默 length：控制面会话文件尾确认（本机 ~/.pi/agent/sessions/--tmp--/）。
	r.turnRetry.SetLocalCwd(cfg.localCwd)
	r.turnRetry.SetOnSilentLengthBlocked(func(sessionID, detail string) {
		lane := strings.TrimSpace(cfg.lane)
		if lane == "" {
			r.logf("TURN-RETRY-INBOX-SKIP no BRIDGE_LANE session=%s detail=%s", sessionID, detail)
			return
		}
		ext := strings.TrimSpace(os.Getenv("CODEG_SESSION_ID"))
		if ext == "" {
			ext = strings.TrimSpace(cfg.trace)
		}
		if _, err := laneinbox.NotifyBlocked("", lane, ext, detail, cfg.trace, "", ""); err != nil {
			r.logf("TURN-RETRY-INBOX-ERR lane=%s err=%v", lane, err)
			return
		}
		r.logf("TURN-RETRY-INBOX-BLOCKED lane=%s session=%s", lane, sessionID)
	})
	// A-v1：注入前查收据（已有收据不注入）与注入后落盘 turn_retry 事件。
	// 回调在 TurnRetrier 状态机锁内调用，只读 ledger/receipts 文件，
	// 不再调 TurnRetrier 的方法；读失败时 fail-open（允许注入）。
	r.turnRetry.SetOnBeforeInject(func(attempt int) bool {
		r.dispatchMu.Lock()
		dispID := r.dispatchID
		r.dispatchMu.Unlock()
		if dispID == "" {
			return true
		}
		if _, status := r.reusableReceipt(dispID); status == "ok" {
			r.logf("TURN-RETRY-VETOED dispatch=%s（已有完成收据，不注入）", dispID)
			return false
		}
		return true
	})
	r.turnRetry.SetOnRetryScheduled(func(attempt int, cause string) {
		r.dispatchMu.Lock()
		dispID, extID := r.dispatchID, r.dispatchExternalID
		r.dispatchMu.Unlock()
		if dispID == "" {
			return
		}
		// 落盘先于注入（A §3.4）：崩溃后恢复能查到这次排期。
		// 写失败只记日志、不拦截注入（fail-open）。
		if _, err := dispatch.AppendEvent(dispatch.DefaultLedgerPath(), dispatch.Event{
			DispatchID: dispID, Kind: dispatch.KindTurnRetry, Trace: cfg.trace,
			Agent: cfg.agent, WorkingDir: cfg.remoteCwd, ExternalID: extID,
			Attempt: attempt, Detail: cause,
		}); err != nil {
			r.logf("DISPATCH-TURN-RETRY-ERR dispatch=%s err=%v", dispID, err)
		}
	})
	r.mcpCanonical = f.mcpWrapper
	if cfg != nil {
		r.baseRemoteCwd = cfg.remoteCwd
	}
	if cfg != nil && cfg.rt != nil {
		r.setMCPPathMap(cfg.rt.Config().PathMap)
	}
	return r
}

// setupIO 接 stdin/stdout：pathrewrite 分帧 + session/new 钩子 + MCP 改写。
// stdin/stdout 以参数传入（生产传 os.Stdin/os.Stdout），便于单测。
func (r *acpRunner) setupIO(stdin io.Reader, stdout io.Writer) {
	f := r.f
	// 多仓 + 进程 cwd 无法解析任务仓：在 feed 之前装好 cwd 门，确保
	// initialize 可以本地应答，而 capability 签发等 session/new 的真实 cwd。
	r.enableDispatchCwdGateIfNeeded(r.ctx)
	// stdin 只能有一个读者：跨候选/本地回退共用同一份可重放输入。
	r.in = sessionclient.NewInput(8 << 20)
	// session/new 钩子：拦截 codeg -> 远端方向的 session/new，在转发前
	// (1) 保证远端 cwd 存在（全新工作区从未被 -cwd 同步推送），
	// (2) mode=resume 时把控制面的 transcript 推到执行端（方案 A）。
	// 始终走 pathrewrite.Reader：它按行分帧，映射为空时原样透传；
	// 钩子拿到的是改写前的原始行（本地拼写的 cwd），正好是 push-session 要的。
	// -path-rewrite 关掉时传空映射，只分帧、不改写路径。
	// mkdir 要的 client 在落点循环里才有：用 runner 上的原子指针跨过这个时差；
	// session/new 只在 Initialize 应答后才到，那时 client 早已就位。
	fwd := r.cfg.fwd
	if !f.pathRewrite {
		fwd = nil
	}
	rwReader := pathrewrite.NewReader(stdin, fwd)
	sessionHook := sessionNewHook(r.logf, fwd, r.mkdirRemote, func(mode, sid string) {
		if sid == "" {
			return
		}
		r.dispatchMu.Lock()
		r.dispatchExternalID = sid
		r.dispatchMu.Unlock()
		if r.sesslog != nil {
			r.sesslog.SetSID(sid)
		}
		// 会话一建立就开持续同步：之后每个 turn_end / 20s / 断线接回都会
		// 增量拉远端会话文件（迁移的真相源）。
		if sched.Class(r.cfg.agent) == "pi" {
			r.startSessionSync(sid)
		}
	})
	rwReader.OnRawLine = func(line []byte) {
		// 记录 codeg 声明的真实工作区，供 capability 的 per-task repo 选择。
		// session/new 与 session/load 都带 cwd；进程 -cwd 可能只是占位符。
		if cwd := sessionCwdFromLine(line); cwd != "" {
			r.noteSessionCwd(cwd)
		}
		// ROOTFIX-L5R5-ITEM4：冷启动窗口内记录 codeg 的未应答请求（只读观测），
		// 到预算点本地应答 initialize、超预算逐条回显式错误。
		if r.cold != nil {
			r.cold.observeClientLine(line)
		}
		// 多仓 cwd 门：进程 cwd 无法解析任务仓时，本地替远端应答 initialize，
		// 让 codeg 继续发 session/new；session/new 本身仍原样留给 adapter。
		if r.preBind != nil {
			r.preBind.observeClientLine(line)
		}
		// ROOTFIX-L3FIX5：排队期先在本地替远端应答握手（initialize /
		// session/new），并把 prompt id 记下来（预算耗尽时回显式错误）。
		// 只观察不改写：所有字节仍然留在可重放输入里，绑定后原样发给 adapter。
		if r.deferHandshakeOn() {
			r.observeDeferred(line)
		}
		if sessionHook != nil && !r.deferHandshakeOn() {
			// 延迟绑定：远端 cwd / transcript 推送都要 client，排队期没有，
			// 改在绑定前做（runDeferredSession）；这里跳过避免无效重试。
			sessionHook(line)
		}
		// MCP 改写预览：只按原始行算一遍留日志（哪个 server/字段/旧值→新值），
		// 不消费结果。真正转发的行在 pathrewrite 之后由 Transform 幂等改写；
		// 这样 pathrewrite 先改掉 command/args/cwd 时，日志仍能看到原始值。
		if bytes.Contains(line, []byte("session/new")) || bytes.Contains(line, []byte(`"session/load"`)) {
			eff, _ := r.mcpWrapperEffective.Load().(string)
			_, _ = rewriteMCPServers(line, r.mcpPathMapSnapshot(), r.mcpCanonical, eff, r.logf)
		}
		// turn 级重试：记 prompt 请求 id/sessionId；cancel 或新 prompt 到达
		// 时若有待重试，先把扣住的 rejected 响应放行。放行必须绕开重试
		// writer（写 rawOutWriter），否则它会被再次扣住。
		if fwd := r.turnRetry.ObserveClientLine(line); fwd != nil && r.rawOutWriter != nil {
			r.writeUpstream(fwd)
			r.notePromptResponse(fwd)
		}
		r.notePromptRequest(line)
		// 会话 id：codeg 的 session/prompt / session/load 都带 sessionId，
		// 这是唯一可靠的来源（session/new 的响应我们不解析）。拿到就开
		// 持续同步——每个 turn_end、20s、断线接回都会增量拉会话文件。
		if sid := parseSessionSID(line); sid != "" {
			r.noteSessionID(sid)
		}
		// dispatch 幂等（A-v1）：首个 session/prompt 到达时才能 claim——
		// external_id 来自 session/new，prompt 哈希要看 prompt 文本，
		// 两者在此之前都不知道。
		if text, ok := parseSessionPrompt(line); ok {
			r.dispatchMu.Lock()
			r.promptForwarded = true
			r.lastPromptText = text
			checked := r.dispatchChecked
			r.dispatchMu.Unlock()
			if !checked {
				r.checkDispatchFirstPrompt(text)
			}
		}
	}
	// MCP 改写（mcp.json 全量路径）：command/args/cwd/env 里的控制面绝对
	// 路径按 path_map 改为运行时路径；wrapper 生效时再做 codeg-mcp basename
	// 替换。wrapper 未生效也要做路径改写（Pi 原生 MCP 不经过 wrapper）。
	// session/new 与 session/load（恢复）都要改写+过就绪门：恢复只放行
	// 原文件、不改写时，远端 adapter 拿控制面路径起不了 codeg-mcp，恢复后
	// 工具清单没有 lane_notify、模型落回 bash（5242/5244）。就绪门失败回
	// 一条 JSON-RPC 错误并丢弃该行，绝不静默退回 bash。
	r.mcpWrapperEffective.Store("")
	rwReader.Transform = func(line []byte) []byte {
		// HIB-WAKE-FIX：session/load 先保证 Pi 上下文可恢复；推不到就回
		// 显式错误并丢弃该行，绝不静默放行成新会话。
		if !r.deferHandshakeOn() && bytes.Contains(line, []byte(`"session/load"`)) {
			if drop, msg := r.prepareSessionLoad(line); drop {
				r.rejectRequest(line, -32010, msg)
				return []byte{}
			}
		}
		// 只按真正的 JSON-RPC method 判定 session/new|session/load；绝不能用
		// 子串匹配——prompt 文本里出现 "session/new" 时旧逻辑会误触发就绪门，
		// 把无 mcpServers 的 prompt 当 0 server 拒掉（2026-12-17 生产误杀）。
		method, _ := parseDeferTarget(line)
		isSessionStart := isSessionStartMethod(method)
		if isSessionStart && !r.deferHandshakeOn() {
			// cwd 门路径：Feed 可能早于 runTargets/ensureMCPTunnel 收到
			// session/new；先有界等待 wrapper 晚落位，再按生效路径改写，
			// 保证下发到 adapter 的 mcpServers/command 与真实隧道一致。
			r.waitMCPGatePrepared()
		}
		eff, _ := r.mcpWrapperEffective.Load().(string)
		out, changed := rewriteMCPServers(line, r.mcpPathMapSnapshot(), r.mcpCanonical, eff, nil)
		if changed > 0 {
			line = out
		}
		isLoad := method == "session/load"
		if isSessionStart && !r.deferHandshakeOn() {
			// 延迟绑定：session/new 已经由本地应答，且绑定后从 session/new 之后
			// 重放，这一行根本不会发给 adapter，不需要走 MCP 就绪门（排队期也
			// 没有 client 可探；MCP 配置在绑定时的 session/load 里下发，届时已
			// 按目标租约的生效 wrapper 重写，见 migrate.go takeoverMCP）。
			// 上面已经执行过 waitMCPGatePrepared，这里不重复消耗等待预算。
			if err := r.mcpReadyGateWithWait(line, false); err != nil {
				if isLoad {
					r.rejectRequest(line, -32603, "MCP initialize not ready: "+err.Error())
				} else {
					r.rejectSessionNew(line, err)
				}
				return []byte{}
			}
		}
		r.rememberMigrationRequest(line)
		if changed == 0 {
			return nil
		}
		return line
	}
	// stdout 链：pump -> turn 重试 writer（看改写前的行）-> pathrewrite writer -> 真实 stdout。
	// 重试 writer 在最外层：扣住/改写 prompt 响应；残行与会话结束时扣住的
	// 响应由 Flush 放行。先建链再起 Feed，stdin 钩子用到的 rawOutWriter 已就绪。
	var inner io.Writer = stdout
	var innerFlush func() error
	if f.pathRewrite && !r.cfg.rev.Empty() {
		w := pathrewrite.NewWriter(stdout, r.cfg.rev)
		inner = w
		innerFlush = w.Flush
	}
	r.rawOutWriter = inner
	// 行观察器：只读不改，看下游字节流里的 turn_end/stopReason，触发一次
	// 会话文件同步（失败只记日志，不影响转发）。
	// ROOTFIX-L5R5-ITEM4：冷启动重复 initialize 应答抑制放在 tap 之下、真实
	// stdout 之上：tap 先看到 adapter 的原帧（仍然缓存真实 profile），再由
	// 冷启动过滤器决定是否丢弃「已被本地应答过的 id」的重复应答。
	var preBindW *dispatchCwdWriter
	if r.preBind != nil {
		preBindW = newDispatchCwdWriter(inner, r.preBind)
		inner = preBindW
	}
	var coldW *coldStartWriter
	if r.cold != nil {
		coldW = newColdStartWriter(inner, r.cold)
		inner = coldW
	}
	tap := newLineTap(inner, r.onSessionLine)
	trw := sessionclient.NewTurnRetryWriter(tap, r.turnRetry)
	r.outWriter = trw
	r.flushOut = func() error {
		if err := trw.Flush(); err != nil {
			return err
		}
		if err := tap.Flush(); err != nil {
			return err
		}
		if coldW != nil {
			if err := coldW.Flush(); err != nil {
				return err
			}
		}
		if preBindW != nil {
			if err := preBindW.Flush(); err != nil {
				return err
			}
		}
		if innerFlush != nil {
			return innerFlush()
		}
		return nil
	}
	go r.in.Feed(rwReader)
}

// mkdirRemote 是 session/new 钩子的远端建目录回调。
func (r *acpRunner) mkdirRemote(ctx context.Context, remoteCwd string) error {
	return ensureRemoteDir(ctx, r.activeClient.Load(), remoteCwd)
}

// stderrSink returns the shared redacted sink for subprocess/session stderr.
// It tees into os.Stderr (live logs) and r.errTail (tasks.jsonl stderr_tail).
func (r *acpRunner) stderrSink() io.Writer {
	if r.errTail == nil {
		r.errTail = tasklog.NewTail(4096)
	}
	if r.stderrRedactor == nil {
		r.stderrRedactor = tasklog.NewRedactingWriter(io.MultiWriter(os.Stderr, r.errTail))
	}
	return r.stderrRedactor
}

func (r *acpRunner) flushStderr() {
	if r.stderrRedactor != nil {
		_ = r.stderrRedactor.Flush()
	}
}

func (r *acpRunner) stderrTailText() string {
	r.flushStderr()
	if r.errTail == nil {
		return ""
	}
	return tasklog.TailText(tasklog.RedactSecrets(r.errTail.String()), 4096)
}

func (r *acpRunner) mergeStderrTail(tail string) {
	if r.errTail == nil {
		r.errTail = tasklog.NewTail(4096)
	}
	if strings.TrimSpace(r.stderrTailText()) == "" && tail != "" {
		_, _ = r.errTail.Write([]byte(tail))
	}
}

// endAttempt 结束当前落点但允许继续换端。
func (r *acpRunner) endAttempt(code int, errText, errCode string) {
	r.flushStderr()
	tail := r.stderrTailText()
	// 所有非 0 终局都必须带稳定 error_code：即使调用方没显式分类，也从
	// stderr/errText 推断 model_503 / path_env / adapter_exited 等。
	if errCode == "" && code != 0 {
		errCode = sessionclient.ClassifyExitError(code, tail+"\n"+errText)
	}
	cleanErr := tasklog.RedactSecrets(errText)
	r.rec.Phase = "end"
	r.rec.EndedAt = tasklog.NowMS()
	r.rec.DurMS = time.Since(r.startedAt).Milliseconds()
	r.rec.ExitCode = code
	errCode = normalizeFailureCode(code, errCode, r.rec.Backend)
	r.rec.Error = cleanErr
	r.rec.ErrorCode = errCode
	r.rec.PeakRSSMB = r.peakRSS.Load()
	r.rec.RemotePID = int(r.remotePID.Load())
	r.rec.StderrTail = tail
	if cleanErr == "" && code != 0 && tail != "" {
		r.rec.Error = "exit=" + strconv.Itoa(code) + " stderr: " + tail
	}
	if code != 0 || errCode != "" {
		trace := ""
		if r.cfg != nil {
			trace = r.cfg.trace
		}
		// 直接错误日志（不受 -log 门控）：Initialize/退出失败时控制面日志里
		// 必须有一行能直接看到 error_code 和 stderr 尾部。
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s SESSION-END error_code=%s exit=%d stderr=%s\n",
			trace, errCode, code, strings.TrimSpace(tail))
	}
	r.appendTask(r.rec)
}

// endTask 结束后退出。
func (r *acpRunner) endTask(code int, errText string) {
	r.endTaskWithCode(code, errText, "")
}

// endTaskWithCode 同 endTask，但把错误分类写进任务记录的 error_code。
// handleStepError 终局用它：终局记录原先只有 Error 全文、error_code 为空，
// 面板侧只能靠全文猜分类；把已传给 surfaceFatal 的 errCode 一并落账。
func (r *acpRunner) endTaskWithCode(code int, errText, errCode string) {
	r.stopSessionSync()
	r.maybeWriteReceipt()
	r.endAttempt(code, errText, errCode)
}

// markLocal 把任务记录切换到本地回退：结束远端落点，再写一条本地 start 记录。
func (r *acpRunner) markLocal(reason string) {
	r.stopSessionSync()
	prev := r.rec.Backend
	r.endAttempt(1, reason, "remote_fallback")
	r.rec.Backend = "local"
	r.rec.Mode = "local"
	r.rec.Reason = reason
	r.rec.FallbackFrom = prev
	r.rec.Phase = "start"
	r.rec.ExitCode = 0
	r.rec.Error = ""
	r.rec.ErrorCode = ""
	r.rec.PeakRSSMB = 0
	r.rec.RemotePID = 0
	r.rec.StderrTail = ""
	r.peakRSS.Store(0)
	r.remotePID.Store(0)
	r.appendTask(r.rec)
}

// pullWorkspace 按 -sync 把远端工作区拉回本地（只在 pull/both 时）。
func (r *acpRunner) pullWorkspace(c *client.Client) {
	if !syncOn(r.f.syncMode, "pull") {
		return
	}
	sctx, cancel := context.WithTimeout(r.ctx, 10*time.Minute)
	defer cancel()
	n, err := c.PullDir(sctx, r.cfg.remoteCwd, r.cfg.localCwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s workspace pull 失败: %v\n", r.cfg.trace, err)
		return
	}
	if r.f.verbose {
		fmt.Fprintf(os.Stderr, "[acp-remote] workspace pulled <- %s (%d files, trace=%s)\n",
			r.cfg.remoteCwd, n, r.cfg.trace)
	}
}

// recordEarlySpawnFailure 给 runner/IO 建起来之前的早期 spawn-gate 终局
// 留痕：写一条 phase=end 的任务记录（带 error_code）并打一行结构化
// SPAWN-GATE-FAIL stderr。5245（bbba6d4）已把凭据面两步改走
// handleStepError，但 loadAcpConfig/collectAcpEnv/capability-only 校验/
// pin 解析这几处仍在 newAcpRunner+setupIO 之前裸 return，codeg 只看到
// EOF 记成 cancelled 空壳，任务历史里连原因码都没有。写盘失败 fail-open
// （stderr 行仍在），不改变原退出码与 fatal 文案（调用方照常返回）。
// tasks 路径口径与 loadAcpConfig/runner 一致：off/0 关闭、cfg 已归一化时
// 以 cfg.tasksPath 为准。
func recordEarlySpawnFailure(f *acpFlags, cfg *acpConfig, errCode string, exitCode int, err error) tasklog.Record {
	if f == nil {
		f = &acpFlags{}
	}
	trace := strings.TrimSpace(f.traceFlag)
	tasksPath := strings.TrimSpace(f.tasksFlag)
	if tasksPath == "off" || tasksPath == "0" {
		tasksPath = ""
	}
	agent := agentFromAdapter(f.adapter)
	cwd := strings.TrimSpace(f.cwd)
	if cfg != nil {
		trace = cfg.trace
		tasksPath = cfg.tasksPath
		agent = cfg.agent
		cwd = cfg.remoteCwd
	}
	if trace == "" {
		trace = preflight.NewTraceID()
	}
	errCode = strings.TrimSpace(errCode)
	if errCode == "" {
		errCode = "spawn_gate_failed"
	}
	openDispatchDecisionLog(tasksPath, trace).recordf("spawn", "fail", errCode,
		"backend=spawn exit=%d err=%s", exitCode, redactSecrets(err.Error()))
	now := tasklog.NowMS()
	rec := tasklog.Record{
		Phase: "end", Trace: trace, Kind: "acp", Agent: agent, Cwd: cwd,
		StartedAt: now, EndedAt: now, ExitCode: exitCode,
		Error: err.Error(), ErrorCode: errCode,
	}
	if f.adapter != "" {
		rec.Adapter = filepath.Base(f.adapter)
	}
	if tasksPath != "" {
		_ = tasklog.Append(tasksPath, rec)
	}
	fmt.Fprintf(os.Stderr, "[acp-remote] SPAWN-GATE-FAIL trace=%s error_code=%s exit=%d err=%s\n",
		trace, errCode, exitCode, redactSecrets(err.Error()))
	return rec
}

// runAcp 是 main 的可测试主体。返回进程退出码；fatalMsg 非空时调用方
// 用 fail() 打印并以 1 退出（与原来 fatal() 的文案一致）。
func runAcp(f *acpFlags) (code int, fatalMsg string) {
	cfg, err := loadAcpConfig(f)
	if err != nil {
		recordEarlySpawnFailure(f, nil, "config_load_failed", 1, err)
		return 1, err.Error()
	}
	envPairs, err := collectAcpEnv(f, cfg.trace)
	if err != nil {
		recordEarlySpawnFailure(f, cfg, "env_collect_failed", 1, err)
		return 1, err.Error()
	}
	// Validate after the env file is parsed: capability-only may live only in
	// the 0600 file (the production rotation shape), so os.Getenv alone would
	// silently bypass the fail-closed startup check.
	if err := validateCapabilityOnlyEnv(f.lookupEnv); err != nil {
		recordEarlySpawnFailure(f, cfg, "capability_only_invalid", 1, err)
		return 1, err.Error()
	}
	// 工作区推送模式在 0600 env 文件解析之后再校验：on|shadow|off，非法值
	// 点名变量和值直接拒绝启动，绝不静默回落到 on。
	if mode, merr := parseWorkspacePushMode(f.lookupEnv(envWorkspacePushMode)); merr != nil {
		recordEarlySpawnFailure(f, cfg, "workspace_push_mode_invalid", 1, merr)
		return 1, merr.Error()
	} else {
		cfg.pushMode = mode
	}
	// A-v1 启动时 dispatch 检查（preflight 之前）：只有显式
	// BRIDGE_DISPATCH_ID 才能查——首个 prompt 到达前不知道 external_id
	// 与 prompt 文本，完整的 claim 检查在首个 prompt 处做
	//（见 checkDispatchFirstPrompt）。ledger/receipts 读失败时
	// fail-open：只记日志、不拦截派发。
	// HIB-WAKE-FIX：启动时先清理被外层超时杀掉的旧派发留下的 started 行。
	// 失败 fail-open（旧行仍会按 PID 判活被当成已过期）。
	if n, err := dispatch.ExpireStale(dispatch.DefaultLedgerPath(), time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s dispatch 过期清理失败: %v\n", cfg.trace, err)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s dispatch 过期清理: %d 行\n", cfg.trace, n)
	}
	if dispID := dispatch.CleanDispatchID(os.Getenv("BRIDGE_DISPATCH_ID")); dispID != "" {
		if done, code := checkStartupDispatch(cfg, dispID, f.verbose); done {
			return code, ""
		}
	}
	ctx := context.Background()
	mgr := sched.NewManager(cfg.policy, sched.OpenStore(""))
	opts := preflight.Options{NeedSession: true, Agent: cfg.agent, EstMB: cfg.estMB, Lane: cfg.lane, RemoteOnly: true,
		Routing: &cfg.policy.Routing, AdapterPath: f.adapter,
		ExecutorsDir: filepath.Join(filepath.Dir(f.cfgPath), "executors")}
	// PIN-1：flag/env 填充 pin 字段（flag 优先于 env，见 resolvePinOptions）。
	if pinLease, pinMode, pinAffinity, perr := resolvePinOptions(f); perr != nil {
		recordEarlySpawnFailure(f, cfg, "pin_options_invalid", 1, perr)
		return 1, perr.Error()
	} else if pinLease.Valid() || strings.TrimSpace(f.pinMode) != "" {
		opts.PinLease = pinLease
		opts.PinMode = pinMode
		opts.PinAffinity = pinAffinity
		if f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s pin lease=%s mode=%s affinity=%.2f\n",
				cfg.trace, pinLease.String(), pinMode, pinAffinity)
		}
	}
	targets, rejected := remoteTargets(cfg.rt, ctx, f.backend, opts, f.fallback, cfg.trace)
	// ROOTFIX-L5FIX F1：预检给了目标不代表它们此刻能接客。draining/full/
	// cooldown/不可达的租约可能在预检之后才落盘（或在池路径里被当成候选），
	// 旧实现只在 len(targets)==0 时才启延迟绑定，于是「targets 非空但一条
	// 都不能用」会走老路静默排队，codeg 60s 后得到 external_id=NULL 的空壳。
	// 这里按真实可准入性过滤，并把被剔除的原因追加到 rejected（旧文案不动）。
	targets, deferQueue, dropped := dispatchPlan(targets, dispatchDeferEnabled(), dispatchWaitBudget(f), time.Now())
	if dropped != "" {
		if rejected == "" {
			rejected = dropped
		} else {
			rejected = rejected + "; " + dropped
		}
	}
	// LANE-SESSION-SUSPEND-NOALT-DONE：挂起会话数达到阈值时，新派发排队等待
	// （延迟绑定握手），不再继续拉起新远端会话，避免 13+ 挂起进程把内存吃满。
	if !deferQueue && dispatchDeferEnabled() && suspendCapReached() {
		deferQueue = true
		detail := fmt.Sprintf("挂起会话达到阈值（suspended=%d cap=%d），新派发排队等待", liveSuspendedCount(), suspendMaxSessions())
		if rejected == "" {
			rejected = detail
		} else {
			rejected = rejected + "; " + detail
		}
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s DISPATCH-SUSPEND-CAP-QUEUE suspended=%d cap=%d\n",
			cfg.trace, liveSuspendedCount(), suspendMaxSessions())
	}
	// 先建好与 codeg 的字节流管道，再进连接期排队：排队期间 codeg 仍然
	// 保持连接（不退出、不报 Initialize 失败），租约一到就继续建会话。
	r := newAcpRunner(f, cfg, mgr, envPairs, time.Time{}, targets)
	// Stage4 safety net: any exit path (including a panic-free early return)
	// revokes the active capability. Normal settlement happens earlier, so this
	// is idempotent and only covers the paths that never reached it.
	defer func() { r.revokeDispatchCred("run-exit", r.ctx.Err() != nil) }()
	// END 事件兜底（恰好一次由 emitEndOnce 保证）：handleStepError 致命、
	// 迁移耗尽、无可用后端等未走显式 emitEnd 的终止路径，抵达这里时按
	// 最终退出码补一条 END；已写过的路径（正常退出/coldstart/queue）
	// 不会重复。延迟绑定排队重入（runQueuedDispatch）在本函数内循环，
	// 不触发此 defer，会话未终局前不会误写 END。
	defer func() {
		r.emitEnd(code, fatalMsg, code != 0)
	}()
	r.opts = opts
	// ROOTFIX-L3FIX5：一开始就没有可用租约时，不再沉默排队等 codeg 60s
	// 超时（那会得到 external_id=NULL 的空壳 cancelled）。先建延迟绑定态：
	// 排队期本地应答 initialize/session/new，租约到位再 session/load 绑定。
	// 开关：BRIDGE_DISPATCH_DEFER=0 退回老语义；等待预算为 0 时也没得等。
	// 部署重建容器窗：cred-broker 暂时不在时，把有租约的派发也转成延迟
	// 绑定排队，由 awaitAdmission 的部署门等 broker 回来；否则会像 6246
	// 那样在每条租约上烧 capability_unavailable，最后 fail-closed 丢 spawn。
	if !deferQueue {
		if reason := r.credPlaneUnavailableReason(); reason != "" && dispatchDeferEnabled() && r.waitBudget(f) > 0 {
			deferQueue = true
			hold := "credential plane deploy window: " + reason
			if rejected == "" {
				rejected = hold
			} else {
				rejected = rejected + "; " + hold
			}
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s DISPATCH-CRED-DEPLOY-HOLD %s\n", cfg.trace, reason)
		}
	}
	if deferQueue {
		r.enableDeferredHandshake()
	} else {
		// ROOTFIX-L5R5-ITEM4：有可准入租约时走普通路径，但 adapter 可能正在
		// 冷启动（qoder 载模型）。这里开分级预算：到点先本地应答 initialize，
		// 超预算主动收场，不把 codeg 的 60s 硬截止暴露给冷启动耗时。
		r.enableColdStart()
	}
	r.setupIO(os.Stdin, os.Stdout)
	if len(targets) > 0 {
		r.applyTarget(targets[0])
	}
	if r.deferHandshakeOn() {
		// 排队 + 延迟绑定：预算、再准入周期与 -wait 完全同一套语义
		// （waitForTargets / BRIDGE_DISPATCH_RECHECK），只是握手已提前完成。
		return r.runQueuedDispatch(targets, rejected)
	}
	queueStarted, targets, rejected := waitForTargets(cfg.rt, ctx, f, opts, cfg.agent, cfg.estMB, cfg.trace, targets, rejected, r.waitBudget(f))
	r.setQueueStarted(queueStarted)
	return r.runTargets(targets, rejected)
}

// dispatchTargetUndispatchable 判断一个预检目标此刻是否**不能**接手新会话，
// 返回不可用原因（空串=可准入）。
//
// 预检理应在选路阶段就拒掉这些目标；但租约状态在预检之后还会变化（drain
// 刚生效、执行端刚丢租约、租约刚过期），池路径也可能把“活着但已排空”的
// 租约留进 Ordered。派发前再核一次，避免把会话拨到只会 60s 超时的租约上。
func dispatchTargetUndispatchable(t preflight.Target, now time.Time) string {
	l := t.Lease
	if l.Backend != "" {
		switch strings.ToLower(strings.TrimSpace(l.Status)) {
		case "", "active", "starting":
		default:
			return "lease " + l.Status
		}
		if l.Degraded {
			return "lease degraded"
		}
		if l.Draining {
			return "lease draining"
		}
		if l.ExpiresAt > 0 && l.ExpiresAt <= now.Unix() {
			return "lease expired"
		}
	}
	// Lease 元数据可能不完整（非 colab 后端、旧路径只填了 Reason）：
	// 只把明确表示“现在接不了”的词当硬信号，避免误伤正常目标。
	reason := strings.ToLower(t.Reason)
	for _, needle := range []string{
		"draining", "saturated", "cooldown", "lease expired", "lease expiring",
		"lease degraded", "lease unknown", "unhealthy", "no lease", "min_serving_unmet",
	} {
		if strings.Contains(reason, needle) {
			return t.Reason
		}
	}
	return ""
}

// dispatchAdmissible 过滤出真正可准入的目标，并返回被剔除目标的原因
// （形如 "colab-e: lease draining"，按名字排序保证日志可复现）。
func dispatchAdmissible(targets []preflight.Target, now time.Time) ([]preflight.Target, []string) {
	out := make([]preflight.Target, 0, len(targets))
	var dropped []string
	for _, t := range targets {
		if why := dispatchTargetUndispatchable(t, now); why != "" {
			name := t.Backend.Name
			if name == "" {
				name = t.Lease.Backend
			}
			dropped = append(dropped, name+": "+why)
			continue
		}
		out = append(out, t)
	}
	sort.Strings(dropped)
	return out, dropped
}

// dispatchPlan 是首轮派发的准入结论（ROOTFIX-L5FIX F1）：
//   - admissible 只保留真正可准入的目标；draining/full/cooldown/不可达的
//     目标被剔除，原因进 dropped；
//   - 没有任何可准入目标时，若延迟绑定开关打开且有等待预算，就进入连接期
//     排队（deferQueue=true）——不再要求 targets 严格为空。
//
// 开关关闭（BRIDGE_DISPATCH_DEFER=0）或预算为 0 时完全保持老语义：不过滤、
// 不排队，targets 原样交给 runTargets（一条 60s 空壳的老路径也没被改写）。
func dispatchPlan(targets []preflight.Target, deferEnabled bool, budget time.Duration, now time.Time) ([]preflight.Target, bool, string) {
	if !deferEnabled || budget <= 0 {
		return targets, false, ""
	}
	admissible, dropped := dispatchAdmissible(targets, now)
	detail := ""
	if len(dropped) > 0 {
		detail = "无任何可准入租约（" + strings.Join(dropped, "; ") + "）"
	}
	if len(admissible) == 0 {
		return nil, true, detail
	}
	return admissible, false, detail
}

// noTargets 处理“一个可用远端都没有”：本地回退，否则致命。
func (r *acpRunner) allowLocalFallback() bool {
	return r.f.localAdapter != "" && !r.f.noLocalFallback &&
		r.credDispatch == nil && !r.credRefresh.Enabled && !r.credSpawnRefused
}

func (r *acpRunner) noTargets(rejected string) (int, string) {
	f := r.f
	if r.allowLocalFallback() {
		r.decisionf("spawn", "local_fallback", "no_available_backend", "reason=%s adapter=%s", rejected, f.localAdapter)
		if f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] remote unavailable (%s); local fallback trace=%s adapter=%s\n",
				rejected, r.cfg.trace, f.localAdapter)
		}
		r.markLocal("remote unavailable")
		code := r.runLocalFallbackCaptured()
		r.endTask(code, "")
		return code, ""
	}
	r.decisionf("spawn", "fail", "no_available_backend", "reason=%s", rejected)
	msg := fmt.Sprintf("无可用远端后端：%s（trace=%s）", rejected, r.cfg.trace)
	// 与 handleStepError 终局同款落盘（5245 补齐凭据面时漏了这条）：回给
	// codeg 显式错误帧（含冷启动窗口未答握手请求的 drain）、任务记录带
	// error_code，而不是只写 endTask 空码后 EOF 成 cancelled 空壳。
	// 延迟绑定模式不走这里的终局语义（预算耗尽由 queueExhausted 回显式
	// 错误），故只在非 defer 时 surfaceFatal；本地回退分支不变。
	if !r.deferHandshakeOn() {
		r.surfaceFatal("no_available_backend", "", msg)
	}
	r.endTaskWithCode(1, msg, "no_available_backend")
	return 1, msg
}

// stepOutcome 是 runTargets 里每一步失败后的处置。
type stepOutcome int

const (
	stepNext    stepOutcome = iota // 换下一个远端
	stepExit                       // 直接退出（本地回退已跑完或会话已退出）
	stepFatal                      // 致命：end 任务记录已写，返回 fatal 文案
	stepMigrate                    // 租约死亡：跨租约迁移（见 migrate.go）
	stepRetry                      // 瞬时失败：退避后重试同一/全部候选
)

// stepResult 是 handleStepError / handleSessionResult 的返回值。
type stepResult struct {
	action stepOutcome
	code   int    // action==stepExit 时的进程退出码；stepFatal 时为 1
	fatal  string // action==stepFatal 时的文案
}

// stepSpec 描述 artifacts/push/buildArgv 三步各自的失败文案。
type stepSpec struct {
	stage       string // 决策日志阶段：spawn/capability/sync
	nextLabel   string // 换下一个远端时的日志标签
	localReason string // 本地回退时记到任务记录里的原因
	localLog    string // 本地回退时的 stderr 日志（空=不打）
	fatalFormat string // 致命文案格式（%v=错误，%s=后端，%s=trace）
	// adapterStep 表示这一步失败属于 adapter/工件类（清单未声明、二进制
	// 缺失、工件下载失败），不能说明后端本身连不上。计进 backend 连续
	// 失败会把整个 Colab 后端指数冷却，冷却期内所有 agent 的新拨号都被
	// preflight 0ms 拒掉（2026-11-27 事故）。
	adapterStep bool
	// noLocalFallback 表示终局时不许本地回退：凭据面失败（刷新/校验/
	// capability 下发）走本地 adapter 等于绕过 fail-closed 用静态 PAT
	// 起会话——这正是 Stage8 要拒绝的。保留原裸返回的拒绝语义，但把
	// 「拒绝」从静默退出改成换租约重试 + 显式终局错误（见 credRefreshStep）。
	noLocalFallback bool
}

var artifactStep = stepSpec{
	stage:       "spawn",
	nextLabel:   "工件准备失败",
	localReason: "artifact ensure failed",
	localLog:    "工件准备失败；本地回退",
	fatalFormat: "远端工件准备失败: %v (backend=%s trace=%s)",
	adapterStep: true,
}

var configStep = stepSpec{
	stage:       "spawn",
	nextLabel:   "配置推送失败",
	localReason: "agent config failed",
	localLog:    "agent 配置校验/推送失败；本地回退",
	fatalFormat: "agent 配置校验/推送失败: %v (backend=%s trace=%s)",
	adapterStep: true,
}

var probeStep = stepSpec{
	stage:       "spawn",
	nextLabel:   "功能探针失败",
	localReason: "agent probe failed",
	localLog:    "agent 功能探针失败；本地回退",
	fatalFormat: "agent 功能探针失败: %v (backend=%s trace=%s)",
	adapterStep: true,
}

var pushStep = stepSpec{
	stage:       "sync",
	nextLabel:   "workspace push 失败",
	localReason: "workspace push failed",
	fatalFormat: "workspace push 失败: %v (backend=%s trace=%s)",
}

var argvStep = stepSpec{
	stage:       "spawn",
	nextLabel:   "环境下发失败",
	localReason: "env upload failed",
	fatalFormat: "下发环境变量失败: %v (backend=%s trace=%s)",
}

// credRefreshStep / capabilityStep 是派发前凭据面两步的失败处置。
//
// 2026-12-15 事故（lane spawn 约 14s cancelled、无转录、无 session）：
// 这两步原先失败时直接 `return 1`——不换租约、不写任务记录、不回任何
// JSON-RPC 错误，acp-remote 在 codeg 的 initialize/session/new 还没应答
// 时就 EOF，codeg 只能把会话记成 cancelled 空壳。切换窗口里旧租约
// （无 updater 的 version_stale_no_updater）或 broker derive 抖动会让
// 一批 lane 同时这样静默死亡。走 handleStepError 后：当前租约不行就换
// 下一条（旧租约问题是租约局部的）、延迟绑定模式回排队等预算、终局时
// surfaceFatal 把可诊断错误回给 codeg 并写任务记录。两步都禁止本地
// 回退（fail-closed 语义不变），都算 adapterStep（broker 全局故障不应
// 把每个后端都计成连续失败冷却）。
var credRefreshStep = stepSpec{
	stage:           "capability",
	nextLabel:       "凭据刷新失败",
	localReason:     "credential refresh failed",
	fatalFormat:     "credential refresh failed: %v (backend=%s trace=%s); refusing static-PAT fallback",
	adapterStep:     true,
	noLocalFallback: true,
}

var capabilityStep = stepSpec{
	stage:           "capability",
	nextLabel:       "capability 下发失败",
	localReason:     "capability unavailable",
	fatalFormat:     "no capability could be issued: %v (backend=%s trace=%s); refusing static-PAT fallback",
	adapterStep:     true,
	noLocalFallback: true,
}

var credSpawnStep = stepSpec{
	stage:           "capability",
	nextLabel:       "执行端拒绝凭据",
	fatalFormat:     "executor credential spawn rejected: %v (backend=%s trace=%s); refusing static-PAT fallback",
	adapterStep:     true,
	noLocalFallback: true,
}

// mcpTunnelStep 是派发前 MCP 隧道（codeg-mcp wrapper 安装/secret 下发/
// 可执行校验）失败的处置。5268 起：这一步原先失败只记「会话继续」日志
// 并把 eff 置空，远端 adapter 照常起会话却拿不到 lane_notify 等工具，
// 整链静默降级成纯原生工具。改为与凭据面同款 fail-closed：当前租约
// 不行就换租约（装不上多半是租约局部的写权限/落盘问题）、延迟绑定
// 模式回排队、耗尽终局时 surfaceFatal 给 session/new 回显式可诊断
// 错误。禁止本地回退：本地 adapter 虽能跑，但落点已变、且隧道仍坏，
// 这正是要拒绝的静默降级。adapterStep 不把后端计成连续失败冷却。
var mcpTunnelStep = stepSpec{
	stage:           "spawn",
	nextLabel:       "MCP 隧道准备失败",
	localReason:     "mcp tunnel failed",
	fatalFormat:     "MCP tunnel (codeg-mcp wrapper) prepare failed: %v (backend=%s trace=%s); refusing to start session without lane_notify tools (no silent degrade, no local fallback)",
	adapterStep:     true,
	noLocalFallback: true,
}

// Pre-session per-step time budgets. Each candidate gets its own short bound
// per bounded operation so a hung first candidate fails over quickly instead
// of consuming the caller's total spawn budget. These are time budgets only,
// never capacity/slot caps.
const (
	spawnPrepStepTimeout     = 30 * time.Second  // artifact/config/cred/env prep
	spawnProbeStepTimeout    = 12 * time.Second  // adapter functional probe
	spawnMCPTunnelTimeout    = 15 * time.Second  // wrapper upload/install/verify
	spawnCheckoutStepTimeout = 150 * time.Second // checkout probe + partial clone repair
	// workspace push 是数据面操作（580MB 级包在现网是分钟级），30s 只会
	// 造出“超时 -> 重试 -> 整包重压”的循环；与 migrate 的 forcePush 同为
	// 10 分钟，外层仍受 spawn 总预算约束。
	workspacePushStepTimeout = 10 * time.Minute
)

// handleStepError 是 artifacts/push/buildArgv 三步共用的失败处置：
// 记一次远端失败；还有下一个远端就换端；否则本地回退（跑完即退出）；
// 否则致命。调用方按返回值继续循环 / 退出 / 返回 fatal。
func (r *acpRunner) handleStepError(target preflight.Target, err error, errCode string, i, ntargets int, spec stepSpec) stepResult {
	backend := target.Backend.Name
	if errCode == proto.CredSpawnRejected || client.IsCredSpawnRejected(err) {
		r.credSpawnRefused = true
		errCode, spec = proto.CredSpawnRejected, credSpawnStep
	}
	if strings.TrimSpace(errCode) == "" {
		errCode = "dispatch_step_failed"
	}
	stage := spec.stage
	if stage == "" {
		stage = "spawn"
	}
	if cause := r.spawnBudgetCause(); cause != nil {
		return r.spawnBudgetExhaustedResult(stage, backend, spec.nextLabel, cause, "spawn_budget_exhausted")
	}
	if isTransientSpawnError(err) {
		return r.handleTransientSpawnFailure(target, err, errCode, stage, i, ntargets, spec)
	}
	if !spec.adapterStep {
		r.mgr.NoteRemoteFailureFor(migrationTargetName(target), targetInstanceID(target), err.Error())
	}
	// ROOTFIX-L3FIX5：延迟绑定模式下既不能本地回退（codeg 已经拿到我们生成
	// 的 sid，本地 adapter 对不上），也不能直接终局（租约还会再来）。建会话
	// 之前的任一步失败都只是「这条租约不行」，交回排队态继续等，直到预算
	// 耗尽才由 queueExhausted 显式收场。
	if r.deferHandshakeOn() {
		r.decisionf(stage, "next", errCode, "backend=%s step=%s err=%v", backend, spec.nextLabel, err)
		r.endAttempt(1, err.Error(), errCode)
		if r.f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] %s %s：%v；换下一个远端 (trace=%s)\n",
				backend, spec.nextLabel, err, r.cfg.trace)
		}
		r.inflight.releaseAll()
		return stepResult{action: stepNext}
	}
	if i < ntargets-1 {
		r.decisionf(stage, "next", errCode, "backend=%s step=%s err=%v", backend, spec.nextLabel, err)
		r.endAttempt(1, err.Error(), errCode)
		if r.f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] %s %s：%v；换下一个远端 (trace=%s)\n",
				backend, spec.nextLabel, err, r.cfg.trace)
		}
		return stepResult{action: stepNext}
	}
	if !spec.noLocalFallback && r.allowLocalFallback() {
		r.decisionf(stage, "local_fallback", errCode, "backend=%s step=%s reason=%s err=%v",
			backend, spec.nextLabel, spec.localReason, err)
		if spec.localLog != "" && r.f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] %s (trace=%s)\n", spec.localLog, r.cfg.trace)
		}
		r.markLocal(spec.localReason)
		code := r.runLocalFallbackCaptured()
		r.endTask(code, "")
		return stepResult{action: stepExit, code: code}
	}
	r.decisionf(stage, "fatal", errCode, "backend=%s step=%s err=%v", backend, spec.nextLabel, err)
	msg := fmt.Sprintf(spec.fatalFormat, err, backend, r.cfg.trace)
	r.surfaceFatal(errCode, backend, msg)
	r.endTaskWithCode(1, msg, errCode)
	return stepResult{action: stepFatal, code: 1, fatal: msg}
}

// syncPiCredRefs synchronizes pi configs and resolves any cred:// provider
// key references. It is a no-op outside pi sessions / when SyncPiAuth is off.
// Failures are fail-closed: the caller must not start a session whose remote
// models.json still expects a key env var that was never delivered.
func (r *acpRunner) syncPiCredRefs(ctx context.Context, c *client.Client, h client.Health) ([]string, error) {
	if r.cfg.rt == nil || !r.cfg.rt.Config().SyncPiAuth || sched.Class(r.cfg.agent) != "pi" {
		return nil, nil
	}
	remoteDir := piauth.RemoteAgentDir(h)
	var env []string
	var err error
	if remotepath.IsWindowsAbs(remoteDir) {
		if merr := ensureRemoteDir(ctx, c, remoteDir); merr != nil {
			return nil, fmt.Errorf("创建 Windows pi 配置目录 %s: %w", remoteDir, merr)
		}
		// SyncAll would push the Windows target directory to every leased
		// Linux runtime too; a resident target is a single destination.
		env, err = piauth.SyncWithLookup(ctx, c, remoteDir, r.f.lookupEnv, r.logf)
	} else {
		env, err = piauth.SyncAllWithLookup(ctx, c, remoteDir, "", r.f.lookupEnv, r.logf)
	}
	if err != nil {
		r.logf("CRED-PI-REF-REFUSE trace=%s err=%v", r.cfg.trace, err)
		return nil, err
	}
	if len(env) > 0 {
		r.logf("CRED-PI-REF-INJECT trace=%s refs=%d", r.cfg.trace, len(env))
	}
	return env, nil
}

// releaseUnusedInflightTargets discards reservations attached to targets that
// were filtered out before the candidate loop (for example deterministic
// spawn-breaker skips), unless another kept target still owns the same handle.
func (r *acpRunner) releaseUnusedInflightTargets(all, kept []preflight.Target) {
	if r == nil || r.inflight == nil {
		return
	}
	used := map[string]bool{}
	for _, t := range kept {
		if h := strings.TrimSpace(t.Inflight); h != "" {
			used[h] = true
		}
	}
	seen := map[string]bool{}
	for _, t := range all {
		h := strings.TrimSpace(t.Inflight)
		if h == "" || used[h] || seen[h] {
			continue
		}
		seen[h] = true
		r.discardInflight(h)
	}
}

// runTargets 按预检顺序尝试各远端；返回 (退出码, fatal 文案)。
func (r *acpRunner) runTargets(targets []preflight.Target, rejected string) (int, string) {
	now := time.Now()
	kept, skipped := filterArtifactBreakerTargets(targets, now)
	for _, sk := range skipped {
		r.logf("ARTIFACT-BREAKER-SKIP trace=%s %s", r.cfg.trace, sk)
		if rejected == "" {
			rejected = sk
		} else {
			rejected += "; " + sk
		}
	}
	if len(skipped) > 0 && len(kept) == 0 {
		// 显式目标或被熔断目标被剔除后，仍尝试从完整候选池换后端。
		alts := r.resolveArtifactAlternatives(targets)
		for _, alt := range alts {
			r.logf("ARTIFACT-BREAKER-SWITCH trace=%s to=%s", r.cfg.trace, alt.Backend.Name)
		}
		kept = alts
	}
	targets = kept
	if len(targets) == 0 {
		return r.noTargets(rejected)
	}
	// 确定性 checkout/probe 失败后的短熔断：短路该后端；若列表里没有其它
	// 候选，则从完整候选池重选，避免显式单后端被熔断后直接终局。
	{
		original := targets
		keptDet, skippedDet := filterDeterministicSpawnBreakerTargets(targets, time.Now())
		for _, sk := range skippedDet {
			r.logf("SPAWN-BREAKER-SKIP trace=%s %s", r.cfg.trace, sk)
			if rejected == "" {
				rejected = sk
			} else {
				rejected += "; " + sk
			}
		}
		if len(skippedDet) > 0 {
			if len(keptDet) > 0 {
				targets = keptDet
			} else {
				for _, alt := range r.resolveSpawnAlternatives(targets) {
					r.logf("SPAWN-BREAKER-SWITCH trace=%s to=%s", r.cfg.trace, alt.Backend.Name)
					keptDet = append(keptDet, alt)
				}
				targets = keptDet
			}
			r.releaseUnusedInflightTargets(original, targets)
			if len(targets) == 0 {
				if r.deferHandshakeOn() {
					r.requeueWanted = true
					r.logf("DISPATCH-DEFER-ALLFAILED trace=%s spawn_breaker_open reason=%s", r.cfg.trace, rejected)
					return 1, rejected
				}
				return r.noTargets(rejected)
			}
		}
	}
	// 短时瞬时熔断：有健康候选就跳过瞬时失败后端；全部都被熔断时
	// 不 fatal、不 burn，退避后按原候选列表重试（单候选 503 busy 的
	// 路径）。延迟绑定模式交回排队预算等待。
	{
		now := time.Now()
		keptSpawn, skippedSpawn := filterSpawnBreakerTargets(targets, now)
		for _, sk := range skippedSpawn {
			r.logf("SPAWN-BREAKER-SKIP trace=%s %s", r.cfg.trace, sk)
			if rejected == "" {
				rejected = sk
			} else {
				rejected += "; " + sk
			}
		}
		if len(skippedSpawn) > 0 {
			if len(keptSpawn) > 0 {
				targets = keptSpawn
			} else {
				backend := targets[0].Backend.Name
				failures := 1
				if e, ok := spawnBreakerOpen(backend, now); ok {
					failures = e.Failures
				}
				wait := spawnRetryBackoff(failures)
				r.decisionf("spawn", "queue", "spawn_breaker_open", "backend=%s reason=transient_backoff failures=%d wait=%s", backend, failures, wait)
				r.endAttempt(1, rejected, "spawn_breaker_open")
				if !r.waitSpawnBackoff(wait, "spawn", "spawn_breaker_open", backend, errors.New(rejected)) {
					if r.deferHandshakeOn() {
						r.requeueWanted = true
						return 1, rejected
					}
					s := r.transientRetryExhausted("spawn", "spawn_breaker_open", backend, errors.New(rejected))
					return s.code, s.fatal
				}
				// 退避后忽略熔断重试原列表（没有其它候选可换，不能把候选烧掉）。
			}
		}
	}
	// ROOTFIX-L3FIX2：无论从哪条路退出（绑定成功/失败/换端/本地回退/取消/
	// 致命），都不把池内在途预留丢给 60s TTL 兜底。
	defer r.inflight.releaseAll()
	// ROOTFIX-L5R5-ITEM4：冷启动看门狗随本次运行结束一起收掉。
	defer r.stopColdStart()
	// 多仓真实 workspace：等 codeg 的 session/new/load 把 cwd 送到后再签发
	// capability；超时/取消仍按原来的显式拒绝报错，绝不猜仓或回退声明。
	r.awaitDispatchCwd()
	f := r.f
	ctx := r.ctx
	// 预检拒绝的候选只做 decision log，不进入 attempt/breaker/退避预算。
	var precheckDefects []*spawnCandidateDefect
	precheckPassed := false
	// 用索引循环：artifact_failed 换端时会把重新选出的后端追加到 targets。
	for i := 0; ; i++ {
		if len(r.pendingTransientAlts) > 0 {
			targets = append(targets, r.pendingTransientAlts...)
			r.pendingTransientAlts = nil
		}
		if i >= len(targets) {
			break
		}
		r.spawnTargets = targets
		target := targets[i]
		if skip, reason := poisonCandidateSkip(targets, i, time.Now()); skip {
			r.logf("POISON-CANDIDATE-SKIP trace=%s %s next=%s", r.cfg.trace, reason, targets[i+1].Backend.Name)
			r.decisionf("spawn", "next", "poison_candidate_skip", "backend=%s reason=%s next=%s", target.Backend.Name, reason, targets[i+1].Backend.Name)
			continue
		}
		// Budget-exhausted/canceled run must not select another candidate:
		// classify as queue/spawn_budget_exhausted instead of continuing.
		if cause := r.spawnBudgetCause(); cause != nil {
			s := r.spawnBudgetExhaustedResult("spawn", target.Backend.Name, "prepare", cause, "spawn_budget_exhausted")
			return s.code, s.fatal
		}
		r.applyTarget(target)
		r.inflight.releaseAll()
		b := target.Backend
		// 租约直连：准入已把本次运行绑定到具体租约（target.Lease.Backend，
		// 如 colab-d），把它解析到该租约的 relay 直连端口，本次运行的
		// 全部远端调用（env 文件下发、工作区推送、会话）都走这一个地址，
		// 不再经 colab_proxy（:19000）按连接独立选路——否则 PUT 与
		// session/new 可能落到不同租约，adapter 找不到 env 文件而 exit 2。
		// 解析失败时退回代理行为（旧路径），只记日志，不阻塞建会话。
		if direct, ok := leaseDirectURL(r.f.cfgPath, target.Lease.Backend); ok && direct != b.URL {
			if f.verbose {
				fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s backend=%s 租约直连 %s -> %s\n",
					r.cfg.trace, b.Name, target.Lease.Backend, direct)
			}
			b.URL = direct
			// 直连已是确定租约：不再静默回退到共享的 19002（colab 与
			// colab-a 共用该端口，回退会重新引入“PUT 与会话落不同租约”的分裂）。
			b.FallbackURL = ""
		}
		c := client.New(b)
		// 候选预检：checkout 无法修复、或该仓的 parent lease token 缺失，
		// 对这条候选就是永久不可用。直接跳过，不记 attempt、不写 spawn
		// breaker、不消耗 transient 退避预算。
		if defect := r.precheckSpawnCandidate(ctx, c, target); defect != nil {
			precheckDefects = append(precheckDefects, defect)
			r.logSpawnCandidatePrecheck(defect, true)
			continue
		}
		precheckPassed = true
		// 接手本轮落点自带的预留（一次 Choose 最多一笔），并交还上一轮的：
		// 换端/重选不得在交还前重复记账。绑定成功后会在首个 Welcome 处
		// 提前交还（会话已由执行端的 sessions 计数）。
		r.inflight.holdTarget(target)
		r.decisionf("spawn", "select", "-", "backend=%s est_mb=%d reason=%s",
			b.Name, r.cfg.estMB, target.Reason)
		if f.verbose {
			// reason 可能包含租约剩余时间；不打印 argv，避免环境变量泄漏。
			fmt.Fprintf(os.Stderr, "[acp-remote] preflight trace=%s backend=%s reason=%s est_mb=%d\n",
				r.cfg.trace, b.Name, target.Reason, r.cfg.estMB)
		}
		// 粘性：同一派发的 env PUT 与 session/new 经 proxy 落同一租约。
		// trace 即 env 文件名里的 acp-<trace>（envFileTrace 已清洗为
		// 请求头安全字符）；代理以该头为键 pin 租约。直连时该头无用
		// （直连本就是确定租约），但带上也无害。
		c.StickyTrace = envFileTrace(r.cfg.trace)
		r.activeClient.Store(c)

		if f.ensure {
			stepCtx, stepCancel := context.WithTimeout(ctx, spawnPrepStepTimeout)
			bypass := r.artifactBypassBackoff
			r.artifactBypassBackoff = false
			err := ensureArtifacts(stepCtx, c, f.artifactsPath, f.adapter,
				envValue(r.envPairs, "CLAUDE_CODE_EXECUTABLE"), f.verbose,
				target.Health, r.pathRules(), r.cfg.trace, bypass)
			stepCancel()
			if err != nil {
				// Canceled/deadline budget exhaustion is not an artifact
				// defect: classify as queue/budget without marking the
				// artifact breaker.
				if cause := r.spawnBudgetCause(); cause != nil {
					s := r.spawnBudgetExhaustedResult("spawn", b.Name, artifactStep.nextLabel, cause, "spawn_budget_exhausted")
					return s.code, s.fatal
				}
				info := classifyArtifactFailure(err)
				r.logf("ARTIFACT-FAIL-CLASS trace=%s backend=%s class=%s exit=%d code=%s detail=%s",
					r.cfg.trace, b.Name, info.Class, info.Exit, info.Code, info.Detail)
				if info.Global {
					// Global manifest/config mistakes are deterministic and
					// must stay a named fatal; backend-local failures never
					// reach this branch.
					r.logf("ARTIFACT-CONFIG-FATAL trace=%s backend=%s code=%s err=%v",
						r.cfg.trace, b.Name, info.Code, err)
					r.decisionf("spawn", "fatal", info.Code,
						"backend=%s step=%s class=%s exit=%d err=%v",
						b.Name, artifactStep.nextLabel, info.Class, info.Exit, err)
					msg := fmt.Sprintf("远端工件配置无效: %v (backend=%s trace=%s)", err, b.Name, r.cfg.trace)
					r.surfaceFatal(info.Code, b.Name, msg)
					r.endTaskWithCode(1, msg, info.Code)
					return 1, msg
				}
				var s stepResult
				targets, s = r.handleArtifactSpawnFailure(target, err, info, targets, i)
				if s.action == stepNext {
					continue
				}
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
		}

		if f.configDir != "" {
			stepCtx, stepCancel := context.WithTimeout(ctx, spawnPrepStepTimeout)
			err := ensureAgentConfig(stepCtx, c, f.configDir, f.configManifest,
				target.Health, r.pathRules(), r.cfg.trace)
			stepCancel()
			if err != nil {
				if s := r.handleStepError(target, err, "agent_config_invalid", i, len(targets), configStep); s.action != stepNext {
					if s.action == stepRetry {
						if i == len(targets)-1 {
							i = -1
						} else {
							i--
						}
						continue
					}
					return s.code, s.fatal
				}
				continue
			}
		}

		if drv, ok := driverForAdapter(f.adapter); ok && len(drv.Probe.Argv) > 0 {
			stepCtx, stepCancel := context.WithTimeout(ctx, spawnProbeStepTimeout)
			err := runAgentProbe(stepCtx, c, f.adapter, drv.Probe,
				target.Health, r.pathRules(), r.cfg.trace)
			stepCancel()
			if err != nil {
				if r.spawnBudgetCause() == nil && !isTransientSpawnError(err) {
					var s stepResult
					targets, s = r.handleDeterministicSpawnFailure(target, err, "agent_probe_failed",
						"spawn", "probe_backoff", "probe_failover", "PROBE", probeStep.nextLabel, targets, i)
					if s.action == stepNext {
						continue
					}
					if s.action == stepRetry {
						if i == len(targets)-1 {
							i = -1
						} else {
							i--
						}
						continue
					}
					return s.code, s.fatal
				}
				if s := r.handleStepError(target, err, "agent_probe_failed", i, len(targets), probeStep); s.action != stepNext {
					if s.action == stepRetry {
						if i == len(targets)-1 {
							i = -1
						} else {
							i--
						}
						continue
					}
					return s.code, s.fatal
				}
				continue
			}
		}

		if f.mcpTunnel {
			stepCtx, stepCancel := context.WithTimeout(ctx, spawnMCPTunnelTimeout)
			eff, err := ensureMCPTunnel(stepCtx, c, f.mcpURL, f.mcpSecret, f.mcpWrapper, f.verbose, target.Health)
			stepCancel()
			if err != nil {
				r.mcpWrapperEffective.Store("")
				fmt.Fprintf(os.Stderr, "[acp-remote] MCP-TUNNEL-FAIL trace=%s %v\n", r.cfg.trace, err)
				var s stepResult
				targets, s = r.handleMCPTunnelFailure(target, err, targets, i)
				if s.action == stepNext {
					continue
				}
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			r.mcpWrapperEffective.Store(eff)
		}

		stepCtx, stepCancel := context.WithTimeout(ctx, workspacePushStepTimeout)
		err := r.maybePushWorkspace(stepCtx, c)
		stepCancel()
		if err != nil {
			errCode := "sync_failed"
			if archive.IsUnreadableFile(err) {
				errCode = "workspace_unreadable"
			}
			if s := r.handleStepError(target, err, errCode, i, len(targets), pushStep); s.action != stepNext {
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			continue
		}

		// 放置前 checkout 就绪门（2026-12-16 P0）：工作区推上去不等于目标
		// 目录是可用 checkout。空仓/缺 origin/HEAD 无效/origin 不可达时不
		// 绑定，先重推一次修复；仍坏就隔离该租约并换下一个。推送失败仍走
		// 上面的 handleStepError，绑定被阻断。
		stepCtx, stepCancel = context.WithTimeout(ctx, spawnCheckoutStepTimeout)
		err = r.ensureCheckoutReadyFor(stepCtx, c, b.Name, targetInstanceID(target), r.cfg.remoteCwd)
		stepCancel()
		if err != nil {
			if errors.Is(err, errCheckoutQuarantined) && r.spawnBudgetCause() == nil {
				var s stepResult
				targets, s = r.handleDeterministicSpawnFailure(target, err, "checkout_not_ready",
					"checkout", "checkout_backoff", "checkout_failover", "CHECKOUT", "checkout 就绪门", targets, i)
				if s.action == stepNext {
					continue
				}
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			if s := r.handleStepError(target, err, "sync_failed", i, len(targets), pushStep); s.action != stepNext {
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			continue
		}

		// ACP 会话不走 shim：轮转后的全新运行时上没有 pi 认证时，建会话前
		// 在这里同步一次，否则 Pi 在 session/new 报 authRequired 起不来。
		// 与 shim 的 prepareBackend 同款门控。cred:// 引用解析/审计失败
		// 必须 fail-closed（绝不带着未解析的占位符或明文回退起会话）。
		r.piCredEnv = nil
		stepCtx, stepCancel = context.WithTimeout(ctx, spawnPrepStepTimeout)
		piCredEnv, piCredErr := r.syncPiCredRefs(stepCtx, c, target.Health)
		stepCancel()
		if piCredErr != nil {
			r.revokeDispatchCred("pi-cred-ref-failed", false)
			if s := r.handleStepError(target, piCredErr, "pi_cred_ref_failed", i, len(targets), credRefreshStep); s.action != stepNext {
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			continue
		}
		r.piCredEnv = piCredEnv

		// Real dispatch-path refresh: verify/repair the lease credential
		// plane before building/uploading the per-lane env file. Failure is
		// fail-closed (never falls back to a staged PAT).
		stepCtx, stepCancel = context.WithTimeout(ctx, spawnPrepStepTimeout)
		refreshCode, refreshErr := r.refreshBeforeDispatch(stepCtx, c, &target)
		stepCancel()
		if errCode, err := refreshCode, refreshErr; err != nil {
			r.revokeDispatchCred("cred-refresh-failed", false)
			if s := r.handleStepError(target, err, errCode, i, len(targets), credRefreshStep); s.action != stepNext {
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			continue
		} else if r.credRefresh.Enabled || r.credDispatch != nil {
			r.decisionf("capability", "refresh_ok", "-", "backend=%s lease=%s", b.Name, target.Lease.ID)
		}
		envPairs := piauth.MergeEnvPairs(r.envPairsForSessionTmp(ctx, c, target.Health), piCredEnv)
		// Stage4: issue right before the env file is uploaded. The token only
		// exists in the 0600 env file (and later the adapter's environment).
		// Configured dispatch refuses any issuance failure rather than passing
		// a pre-staged credential through to the adapter.
		stepCtx, stepCancel = context.WithTimeout(ctx, spawnPrepStepTimeout)
		envPairs, cerr := r.issueDispatchCredential(stepCtx, target, envPairs)
		stepCancel()
		if cerr != nil {
			r.revokeDispatchCred("capability-unavailable", false)
			if cause := r.spawnBudgetCause(); cause != nil {
				s := r.spawnBudgetExhaustedResult("capability", b.Name, capabilityStep.nextLabel, cause, "spawn_budget_exhausted")
				return s.code, s.fatal
			}
			r.logf("CRED-DISPATCH-REFUSE trace=%s err=%v", r.cfg.trace, cerr)
			r.decisionf("capability", "refuse", "capability_unavailable", "backend=%s lease=%s err=%v",
				b.Name, target.Lease.ID, cerr)
			// 同上：lane-stale/lease-token 问题是租约局部的，先换租约；
			// broker 全局故障则逐条试完后显式终局，不静默 EOF 成空壳 cancelled。
			if s := r.handleStepError(target, cerr, "capability_unavailable", i, len(targets), capabilityStep); s.action != stepNext {
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			continue
		}
		r.decisionf("capability", "ok", "-", "backend=%s lease=%s", b.Name, target.Lease.ID)
		stepCtx, stepCancel = context.WithTimeout(ctx, spawnPrepStepTimeout)
		argv, envPath, err := r.buildArgvForTarget(stepCtx, c, envPairs)
		stepCancel()
		if err != nil {
			r.revokeDispatchCred("env-upload-failed", false)
			if s := r.handleStepError(target, err, "env_upload_failed", i, len(targets), argvStep); s.action != stepNext {
				if s.action == stepRetry {
					if i == len(targets)-1 {
						i = -1
					} else {
						i--
					}
					continue
				}
				return s.code, s.fatal
			}
			continue
		}

		// 所有前置步骤（含 MCP 隧道）成功：清除该后端的短时瞬时熔断，
		// 并重置本轮退避预算，避免成功恢复的候选在下次 spawn 被误跳过。
		clearSpawnBreaker(b.Name)
		r.transientDeadline = time.Time{}
		// Each candidate's cold-start ready budget starts only now, at its
		// own session entry. Pre-session prep above never consumes it, and a
		// later candidate gets a fresh budget via arm().
		if r.cold != nil {
			r.cold.arm()
		}
		var res sessionclient.Result
		if r.deferHandshakeOn() {
			// 任务记录的落点：延迟绑定没有「启动时的 targets[0]」，绑定到哪
			// 条就记哪条（否则 end 记录 Backend 为空，看日志不知道跑在哪）。
			setAcpTaskTarget(&r.rec, targets[i])
			// ROOTFIX-L3FIX5：codeg 的握手已经在排队期由我们应答过，这里
			// 只做「把这条会话绑到该租约」：推会话文件 + initialize +
			// session/load(sid) + 从 prompt 偏移重放 stdin。
			var bound bool
			res, bound = r.runDeferredSession(ctx, c, argv, envPath, b.Name)
			// runDeferredSession can return before the adapter's own shell
			// cleanup runs (unbound lease, bind failure). Delete the env file
			// explicitly so a capability never survives on the remote disk.
			cleanupEnvFile(c, envPath)
			if pf := r.takeRepoProbeFailure(); pf != nil {
				if pf.transient() {
					r.revokeDispatchCred("probe-transient", false)
					attempt, maxAttempts, wait, retry := r.beginRepoProbeRetry(pf, b.Name)
					if retry {
						next := 0
						if i+1 < len(targets) {
							next = i + 1
						}
						// The aborted attempt has no live adapter; stop its
						// cold-start clock while the probe backoff sleeps, and
						// let the next candidate arm a fresh budget.
						r.cold.disarmForRetry()
						r.logf("CRED-DISPATCH-PROBE-SWITCH trace=%s from_backend=%s to_backend=%s from_lease=%s repo=%s class=%s attempt=%d/%d wait=%s status=%d",
							r.cfg.trace, b.Name, targets[next].Backend.Name, target.Lease.ID, pf.Repo, pf.FailureClass,
							attempt, maxAttempts, wait.Round(time.Millisecond), pf.StatusCode)
						if !r.migrationSleep(wait) {
							return 1, "cancelled"
						}
						i = next - 1
						continue
					}
				}
				s := r.repoProbeBlockedResult(pf, b.Name)
				return s.code, s.fatal
			}
			if !bound {
				// 这条租约上根本没建起会话：换下一条；全部用完就回排队态。
				// 不本地回退（codeg 已经拿到我们生成的 sid，本地 adapter
				// 对不上），也不判死（租约还会再来）。
				r.revokeDispatchCred("deferred-unbound", false)
				errCode := resultErrorCode(res)
				r.logf("DISPATCH-DEFER-NEXT trace=%s backend=%s code=%s reason=%s",
					r.cfg.trace, b.Name, errCode, res.Reason)
				r.decisionf("spawn", "next", errCode, "backend=%s step=deferred_bind reason=%s", b.Name, res.Reason)
				r.recordStepNext(b.Name, i+1, targets, res.Code, res.Reason, errCode)
				r.inflight.releaseAll()
				continue
			}
		} else {
			res = r.runSession(ctx, c, argv, envPath, b.Name)
		}
		if pf := r.takeRepoProbeFailure(); pf != nil {
			if pf.transient() {
				r.revokeDispatchCred("probe-transient", false)
				attempt, maxAttempts, wait, retry := r.beginRepoProbeRetry(pf, b.Name)
				if retry {
					next := 0
					if i+1 < len(targets) {
						next = i + 1
					}
					r.cold.disarmForRetry()
					r.logf("CRED-DISPATCH-PROBE-SWITCH trace=%s from_backend=%s to_backend=%s from_lease=%s repo=%s class=%s attempt=%d/%d wait=%s status=%d",
						r.cfg.trace, b.Name, targets[next].Backend.Name, target.Lease.ID, pf.Repo, pf.FailureClass,
						attempt, maxAttempts, wait.Round(time.Millisecond), pf.StatusCode)
					if !r.migrationSleep(wait) {
						return 1, "cancelled"
					}
					i = next - 1
					continue
				}
			}
			s := r.repoProbeBlockedResult(pf, b.Name)
			return s.code, s.fatal
		}
		// A migratable transport interruption is not settlement. Keep the
		// source handle until destination prep succeeds or migration finishes.
		if res.Exited || !r.shouldMigrate(res) || r.ctx.Err() != nil {
			r.revokeDispatchCred("session-settled", r.ctx.Err() != nil)
		}
		// ROOTFIX-L5R5-ITEM4：冷启动预算耗尽的终局。此时 codeg 已经收到逐条
		// JSON-RPC 错误（不是沉默 60s 的空壳），这里只做记账与快速回收：
		// 交还在途预留、按 coldstart_timeout 结束，不再换端/本地回退。
		if r.cold != nil && r.cold.timedOut() {
			r.revokeDispatchCred("coldstart-timeout", false)
			msg := r.cold.timeoutMessage()
			r.inflight.releaseAll()
			if r.flushOut != nil {
				_ = r.flushOut()
			}
			s := r.spawnBudgetExhaustedResult("spawn", b.Name, "coldstart", errors.New(msg), "coldstart_timeout")
			return s.code, s.fatal
		}
		// 绑定阶段结束（成功时 OnWelcome 已提前交还）：本轮的池内在途预留
		// 到此使命结束，失败/取消同样交还。
		r.inflight.releaseAll()
		for {
			s := r.handleSessionResult(c, res, i, targets)
			if s.action != stepMigrate {
				if s.action != stepNext {
					return s.code, s.fatal
				}
				break
			}
			mres, mc, bound, fatal := r.migrateSession(c, res, targets, i)
			r.revokeDispatchCred("migration-settled", r.ctx.Err() != nil)
			if fatal != nil {
				return fatal.code, fatal.fatal
			}
			c, res = mc, mres
			// Settle health and results on the replacement, not the startup lease.
			targets[i] = bound
			r.migrated.Add(1)
		}
	}
	// 全部候选都在预检被永久拒绝：给出点名终局，绝不落回
	// dispatch_queue_exhausted / 延迟绑定 requeue 的空转。
	if !precheckPassed && len(precheckDefects) > 0 {
		if r.deferHandshakeOn() {
			// Deferred binding: no lease ever ran this session and the
			// prompt is still replayable, so a precheck refusal (e.g. a
			// credential config error) returns to the queue like every
			// other pre-session refusal; the queue budget bounds the loop
			// and queueExhausted is the named terminal. A bare terminal
			// here would strand the already-answered handshake.
			detail := summarizeSpawnCandidateDefects(precheckDefects)
			msg := fmt.Sprintf("spawn_candidate_unavailable: no usable spawn candidate (trace=%s): %s", r.cfg.trace, detail)
			r.requeueWanted = true
			r.decisionf("spawn", "queue", "spawn_candidate_unavailable", "%s", detail)
			r.logf("DISPATCH-DEFER-ALLFAILED trace=%s spawn_candidate_unavailable reason=%s", r.cfg.trace, detail)
			r.endAttempt(1, msg, "spawn_candidate_unavailable")
			return 1, msg
		}
		s := r.spawnCandidateUnavailable(precheckDefects)
		return s.code, s.fatal
	}
	msg := fmt.Sprintf("所有远端后端均不可用（trace=%s）", r.cfg.trace)
	// 延迟绑定模式下「全部没绑定成功」不等于会话结束：prompt 还在可重放的
	// 输入里，一条租约都没跑过。交给 runQueuedDispatch 回到排队态，预算内
	// 继续等（否则还是空壳 cancelled）。
	if r.deferHandshakeOn() {
		r.requeueWanted = true
		r.logf("DISPATCH-DEFER-ALLFAILED trace=%s %s", r.cfg.trace, msg)
		return 1, msg
	}
	// 防御性终局（正常路径各步已在循环内显式终局）：与 noTargets 同款，
	// surfaceFatal 回错误帧 + endTaskWithCode 带码落盘，不静默 EOF。
	r.decisionf("spawn", "fail", "all_backends_unavailable", "reason=%s", msg)
	r.surfaceFatal("all_backends_unavailable", "", msg)
	r.endTaskWithCode(1, msg, "all_backends_unavailable")
	return 1, msg
}

// maybePushWorkspace 决定是否推送并执行推送；返回 error（nil=不用推或推成功）。
//
// 会话前把本地 workspace 推到远端（排除 .git/node_modules 等）。
// -sync push 显式强制；会话级默认只按 manifest 判断：远端缺失/为空，或
// 远端非空但清单与本地不一致时才推（不再“非空即已有”）。
//
// 推送成功后把本地 manifest 写回远端，并以远端 ls + 读回清单做核对；
// 这是租约就绪、接会话前的预同步入口（runTargets 在 preflight 通过后调用）。
func (r *acpRunner) maybePushWorkspace(ctx context.Context, c workspaceSyncClient) error {
	// HIB-WAKE-FIX：-cwd 指向系统临时目录/家目录根时，预同步会把整个 /tmp
	//（含 certbot 日志、socket、别人的 0600 文件）当工作区扫描。这类目录
	// 不是可同步的工作区：明确跳过并留下日志，避免一次唤醒被无关文件拖死。
	if unsafeWorkspaceRoot(r.cfg.localCwd) {
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-SKIP unsafe-root local=%s（预同步源不是工作区）\n",
			r.cfg.trace, r.cfg.localCwd)
		r.decisionf("sync", "skip", "-", "stage=pre-sync reason=unsafe-root local=%s remote=%s",
			r.cfg.localCwd, r.cfg.remoteCwd)
		return nil
	}
	src := r.resolveWorkspaceSyncSource(r.cfg.localCwd, r.cfg.remoteCwd)
	if reason := r.workspaceSyncSourceSkipReason(src); reason != "" {
		r.logWorkspaceSyncSkip("pre-sync", reason, src, "")
		return nil
	}
	mode, merr := r.workspacePushMode()
	if merr != nil {
		r.decisionf("sync", "fail", "workspace_push_mode_invalid", "stage=mode local=%s remote=%s err=%v",
			src.Local, src.Remote, merr)
		return merr
	}
	if mode == workspacePushModeOff {
		// off 是移除链终点形态：不再探测/比较/打包，只留一行事件。
		r.logWorkspacePushModeEvent(mode, "pre-sync", src.Local, src.Remote, "")
		return nil
	}
	explicitPush := syncOn(r.f.syncMode, "push")
	pushWorkspace := explicitPush
	manifestMode := r.f.syncMode == syncModePushIfManifestMismatch
	var local *archive.WorkspaceManifest
	if !pushWorkspace && (r.f.syncIfMissing || manifestMode) {
		need, lman, reason, merr := workspaceNeedsSync(ctx, c, src.Local, src.Remote)
		switch {
		case merr != nil:
			// 权限类错误必须显式失败：静默 fail-open 会让唤醒路径反复重建
			// 清单/换后端，最后只剩一个没有路径的 420s 超时。
			if archive.IsUnreadableFile(merr) {
				r.decisionf("sync", "fail", "workspace_unreadable", "stage=probe local=%s remote=%s err=%v",
					src.Local, src.Remote, merr)
				return merr
			}
			r.decisionf("sync", "fail", "sync_probe_failed", "stage=probe local=%s remote=%s err=%v",
				src.Local, src.Remote, merr)
			if r.f.verbose {
				fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s 探测远端工作区失败: %v\n", r.cfg.trace, merr)
			}
		case need:
			pushWorkspace, local = true, lman
			r.decisionf("sync", "need", "-", "reason=%s local=%s remote=%s", reason, src.Local, src.Remote)
			if r.f.verbose {
				fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s 需要预同步（%s）：%s -> %s\n",
					r.cfg.trace, reason, src.Local, src.Remote)
			}
		default:
			r.decisionf("sync", "skip", "-", "reason=%s local=%s remote=%s", reason, src.Local, src.Remote)
			if r.f.verbose {
				fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s 跳过预同步（%s）\n", r.cfg.trace, reason)
			}
		}
	}
	if !pushWorkspace {
		return nil
	}
	// 只有“按 manifest 自动判定”的路径允许等锁后复用；显式 -sync push 必须真推。
	err := r.pushWorkspaceNowFromTrigger(ctx, c, src.Local, src.Remote, local, "pre-sync", !explicitPush)
	if err != nil {
		errCode := "sync_failed"
		if archive.IsUnreadableFile(err) {
			errCode = "workspace_unreadable"
		}
		class, why := classifySyncFailure(err)
		r.decisionf("sync", "fail", errCode, "class=%s reason=%s local=%s remote=%s err=%v", class, why, src.Local, src.Remote, err)
	}
	return err
}

// pushWorkspaceNow 无条件把本地工作区推到远端并核对（调用方已经决定要推）。
// 放置前 checkout 就绪门的“修复一次”也复用它：manifest 一致也可能缺
// .git，只有真跑一次推送才能确认修不好。
func (r *acpRunner) pushWorkspaceNow(ctx context.Context, c workspaceSyncClient, local *archive.WorkspaceManifest) error {
	src := r.resolveWorkspaceSyncSource(r.cfg.localCwd, r.cfg.remoteCwd)
	if reason := r.workspaceSyncSourceSkipReason(src); reason != "" {
		r.logWorkspaceSyncSkip("push-now", reason, src, "")
		return nil
	}
	return r.pushWorkspaceNowFrom(ctx, c, src.Local, src.Remote, local, false)
}

// pushWorkspaceNowFrom 以显式 local/remote 推送：checkout 门拿到的真实
// session cwd 可能不同于进程 -cwd（后者常是 /tmp 占位符），修复重推必须
// 推真实工作区，不能用占位目录。
//
// reuse=true 时（只有“按 manifest 自动判定”的预同步路径）会在拿到跨进程锁后
// 再看一眼远端 manifest：等锁期间另一路已经推完就不再重压整包。显式
// -sync push / checkout 修复 / 迁移强制推送传 false（manifest 一致也可能
// 缺 .git，必须真推一次）。
func (r *acpRunner) pushWorkspaceNowFrom(ctx context.Context, c workspaceSyncClient,
	localCwd, remoteCwd string, local *archive.WorkspaceManifest, reuse bool) error {
	return r.pushWorkspaceNowFromTrigger(ctx, c, localCwd, remoteCwd, local, "push-now", reuse)
}

// pushWorkspaceNowFromTrigger 是带触发来源的推送入口（pre-sync / push-now /
// checkout-repair）。它只负责前置检查、跨进程单飞与 on 模式的既有大小上限；
// 三模式分流、manifest 前后落盘都在 pushWorkspaceWithMode。
func (r *acpRunner) pushWorkspaceNowFromTrigger(ctx context.Context, c workspaceSyncClient,
	localCwd, remoteCwd string, local *archive.WorkspaceManifest, trigger string, reuse bool) error {
	localCwd = filepath.Clean(strings.TrimSpace(localCwd))
	remoteCwd = filepath.Clean(strings.TrimSpace(remoteCwd))
	if unsafeWorkspaceRoot(localCwd) {
		r.logWorkspaceSyncSkip(trigger, "unsafe-root", workspaceSyncSource{Local: localCwd, Remote: remoteCwd, Raw: localCwd}, "")
		return nil
	}
	if fi, err := os.Stat(localCwd); err != nil {
		reason := "local-source-unreadable"
		if os.IsNotExist(err) {
			reason = "local-source-missing"
		}
		r.logWorkspaceSyncSkip(trigger, reason, workspaceSyncSource{Local: localCwd, Remote: remoteCwd, Raw: localCwd}, "")
		return nil
	} else if !fi.IsDir() {
		r.logWorkspaceSyncSkip(trigger, "local-source-not-dir", workspaceSyncSource{Local: localCwd, Remote: remoteCwd, Raw: localCwd}, "")
		return nil
	}
	mode, merr := r.workspacePushMode()
	if merr != nil {
		r.decisionf("sync", "fail", "workspace_push_mode_invalid", "local=%s remote=%s err=%v", localCwd, remoteCwd, merr)
		return merr
	}
	if mode == workspacePushModeOff {
		r.logWorkspacePushModeEvent(mode, trigger, localCwd, remoteCwd, "")
		return nil
	}
	// 只有 on 模式会在传输后写远端 manifest 并核对，需要本地清单；
	// shadow 只由 pushWorkspaceWithMode 落 inventory manifest，不再多扫一遍。
	if mode == workspacePushModeOn && local == nil {
		lman, err := buildLocalWorkspaceManifest(localCwd)
		if err != nil {
			return err
		}
		local = lman
	}
	// 同一 workspace+remote 跨进程串行化：等锁期间不建暂存文件、不压缩。
	// 锁失败是同步面的真实故障（状态目录不可写等），显式报错而不是并发重写。
	lock, lerr := acquireSyncLock(ctx, localCwd, remoteCwd)
	if lerr != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("等待同步锁: %w", ctx.Err())
		}
		return fmt.Errorf("取同步锁 %s: %w", remoteCwd, lerr)
	}
	defer releaseSyncLock(lock)
	syncKey := ""
	if local != nil {
		syncKey = localCwd + "\x00" + remoteCwd + "\x00" + local.Hash
	}
	// 只有 on 模式会传输并回写远端 manifest；shadow 的 manifest 只落本地记录，
	// 不能把“远端已一致”当成复用而跳过 shadow 记录。
	if reuse && mode == workspacePushModeOn {
		if ok, rerr := remoteManifestMatches(ctx, c, remoteCwd, local); rerr == nil && ok {
			if verr := verifyRemoteWorkspace(ctx, c, remoteCwd, local); verr == nil {
				fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-REUSE local=%s remote=%s hash=%s（等锁期间另一路已推完并核对）\n",
					r.cfg.trace, localCwd, remoteCwd, shortHash(local.Hash))
				r.decisionf("sync", "reuse", "-", "local=%s remote=%s hash=%s", localCwd, remoteCwd, shortHash(local.Hash))
				return nil
			}
			r.decisionf("sync", "reuse_miss", "-", "local=%s remote=%s stage=verify", localCwd, remoteCwd)
		}
	} else if syncKey != "" && r.alreadyPushed(syncKey) {
		// spawn 重试：本进程已把这个 manifest 推到过这个远端，且远端仍是
		// 同一份内容，不再重压整包（显式 -sync push 的一次性语义在首推已满足）。
		if ok, rerr := remoteManifestMatches(ctx, c, remoteCwd, local); rerr == nil && ok {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-REUSE local=%s remote=%s hash=%s（本进程重试，跳过重压）\n",
				r.cfg.trace, localCwd, remoteCwd, shortHash(local.Hash))
			r.decisionf("sync", "reuse", "-", "local=%s remote=%s hash=%s retry=true", localCwd, remoteCwd, shortHash(local.Hash))
			return nil
		}
	}
	// 构成诊断与大小估算共用同一次遍历（排除口径与 tar/manifest 一致）；
	// shadow 不造 tar，不需要为上限再走一遍目录。
	var sizeBytes int64
	var max int64
	if mode == workspacePushModeOn {
		stats := &archive.SkipStats{}
		comp, szErr := archive.BuildWorkspaceComposition(localCwd, archive.Options{
			Context:   ctx,
			SkipStats: stats,
			Logf: func(format string, args ...any) {
				if r.f != nil && r.f.verbose {
					fmt.Fprintf(os.Stderr, format+"\n", args...)
				}
			},
		})
		if szErr == nil {
			sizeBytes = comp.TotalBytes
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-COMPOSE local=%s %s\n",
				r.cfg.trace, localCwd, archive.FormatComposition(comp))
			r.decisionf("sync", "compose", "-", "local=%s %s", localCwd, archive.FormatComposition(comp))
		}
		if stats.Any() {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-SKIP local=%s %s\n", r.cfg.trace, localCwd, stats)
		}
		// -sync-max-mb 是 MB，必须换算成 bytes 后再比较。
		if r.f.syncMaxMB > 0 {
			max = r.f.syncMaxMB << 20
			if szErr == nil && sizeBytes > max {
				szErr = fmt.Errorf("本地目录 %dMB 超过 -sync-max-mb=%d",
					(sizeBytes+(1<<20)-1)>>20, r.f.syncMaxMB)
			}
		}
		if szErr != nil {
			r.decisionf("sync", "fail", "sync_failed", "local=%s remote=%s err=%v", localCwd, remoteCwd, szErr)
			return szErr
		}
	}

	sctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if mode == workspacePushModeOn {
		r.decisionf("sync", "start", "-", "local=%s remote=%s bytes=%d max=%d", localCwd, remoteCwd, sizeBytes, max)
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-START local=%s remote=%s bytes=%d max=%d\n",
			r.cfg.trace, localCwd, remoteCwd, sizeBytes, max)
	}
	tarBytes, transferred, szErr := r.pushWorkspaceWithMode(sctx, c, trigger, localCwd, remoteCwd, max)
	if szErr != nil {
		szErr = fmt.Errorf("预同步 %s -> %s 失败: %w", localCwd, remoteCwd, szErr)
	} else if transferred {
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-OK local=%s bytes=%d tar_bytes=%d\n",
			r.cfg.trace, localCwd, sizeBytes, tarBytes)
	}
	if szErr != nil {
		r.decisionf("sync", "fail", "sync_failed", "local=%s remote=%s err=%v", localCwd, remoteCwd, szErr)
		return szErr
	}
	if !transferred {
		// shadow：manifest 已落，但没有 tar/远端写入，不能再做远端 manifest 与 ls 核对。
		r.decisionf("sync", "ok", "-", "mode=%s local=%s remote=%s", mode, localCwd, remoteCwd)
		return nil
	}
	if err := publishWorkspaceManifest(ctx, c, remoteCwd, local); err != nil {
		r.decisionf("sync", "fail", "sync_failed", "local=%s remote=%s stage=manifest err=%v", localCwd, remoteCwd, err)
		return err
	}
	if err := verifyRemoteWorkspace(ctx, c, remoteCwd, local); err != nil {
		r.decisionf("sync", "fail", "sync_failed", "local=%s remote=%s stage=verify err=%v", localCwd, remoteCwd, err)
		return err
	}
	r.decisionf("sync", "ok", "-", "local=%s remote=%s bytes=%d", localCwd, remoteCwd, sizeBytes)
	if syncKey != "" {
		r.markPushed(syncKey)
	}
	if r.f.verbose {
		fmt.Fprintf(os.Stderr, "[acp-remote] workspace pushed -> %s (trace=%s)\n", remoteCwd, r.cfg.trace)
	}
	return nil
}

// publishWorkspaceManifest 把本地清单写到远端工作区根目录，供下次预同步比对。
func publishWorkspaceManifest(ctx context.Context, c workspaceSyncClient, remoteCwd string, m *archive.WorkspaceManifest) error {
	raw, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return fmt.Errorf("序列化 workspace manifest: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := c.PutFile(pctx, remoteCwd, archive.WorkspaceManifestFile, raw, 0o644); err != nil {
		return fmt.Errorf("写远端 workspace manifest: %w", err)
	}
	return nil
}

// verifyRemoteWorkspace 推送后在远端核对：ls 能看到条目，且读回的清单整体
// hash 与刚推的一致。脚本是常量，remoteCwd 只经 "$1" 传入，不拼接。
func verifyRemoteWorkspace(ctx context.Context, c workspaceSyncClient, remoteCwd string, local *archive.WorkspaceManifest) error {
	vctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	code, err := c.Exec(vctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", `ls -A "$1"`, "sh", remoteCwd},
		Cwd:  "/tmp", TimeoutS: 15,
	}, func(ev client.Event) {
		if ev.T == "out" {
			out.Write(ev.Bytes())
		}
	})
	if err != nil {
		return fmt.Errorf("远端 ls 核对失败: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("远端 ls 核对失败 exit=%d", code)
	}
	if strings.TrimSpace(out.String()) == "" {
		return fmt.Errorf("远端工作区 ls 为空: %s", remoteCwd)
	}
	raw, err := c.GetFile(vctx, path.Join(remoteCwd, archive.WorkspaceManifestFile))
	if err != nil {
		return fmt.Errorf("读回远端 workspace manifest: %w", err)
	}
	remote, err := archive.ParseWorkspaceManifest(raw)
	if err != nil {
		return fmt.Errorf("远端 workspace manifest 校验失败: %w", err)
	}
	rh, err := remote.ComputeHash()
	if err != nil {
		return err
	}
	if local != nil && rh != local.Hash {
		return fmt.Errorf("远端清单读回不一致（local=%s remote=%s）", shortHash(local.Hash), shortHash(rh))
	}
	return nil
}

// —— 放置前 checkout 就绪门（2026-12-16 P0）——
//
// 根因：workspace_sync 只推会话 HOME（/tmp），/work 下的仓库从未被推过；
// 放置时也不校验目标目录是不是可用 checkout，导致多 lane 反复 blocked。
// 门只在“绑定前”做只读探测 + 一次修复重推，修不好就隔离租约，不绑定。

// errCheckoutQuarantined 表示该租约的 checkout 修不好、已隔离，应换下一条。
var errCheckoutQuarantined = errors.New("checkout 未就绪，租约已隔离")

// checkoutProbeScript 只读探测目标目录，输出 key=value 行，永远 exit 0。
// 不在此脚本里做网络操作：origin 可达性单独一次短超时 Exec，避免拖死基本探测。
const checkoutProbeScript = `dir=$1
if [ -L "$dir" ]; then echo exists=1; echo symlink=1; exit 0; fi
if [ ! -d "$dir" ]; then echo exists=0; exit 0; fi
echo exists=1
if [ -e "$dir/.git" ]; then echo gitdir=1; fi
if [ -n "$(ls -A "$dir" 2>/dev/null)" ]; then echo physical=1; fi
# 忽略 bridge/agent 自己写入的元数据；只有项目内容才算非空，避免把
# 空工作区上发布过 manifest 误判成“已证实损坏”。
if ls -A "$dir" 2>/dev/null | grep -v -E '^(\.pi|\.bridge-workspace-manifest\.json)$' | grep -q .; then echo entries=1; fi
if git -C "$dir" rev-parse --verify HEAD >/dev/null 2>&1; then echo head=1; fi
origin=$(git -C "$dir" config --local --get remote.origin.url 2>/dev/null)
if [ -n "$origin" ]; then printf 'origin=%s\n' "$origin"; fi
exit 0
`

// checkoutOriginReachableScript 用短超时探一次 origin，并分别保留 rc、
// refs 数、有效 URL（insteadOf 改写后）和 stderr 原文；总是 exit 0 让 Go
// 侧做失败分型。空载（rc=0 refs=0）也显式输出，不能与可达混淆。
const checkoutOriginReachableScript = `dir=$1
cd "$dir" || { echo probe_rc=3; echo err=cd_failed; exit 0; }
# Pre-capability probe: a capability helper that has no token cannot
# authenticate the broker request, so contacting it only produces a
# token-missing deny event and a retry. Short-circuit locally instead.
need_token=1
while IFS= read -r h; do
  case "$h" in
    ""|*cred-git-helper*|*"cred git-helper"*) ;;
    *) need_token=0 ;;
  esac
done <<EOF
$(git config --get-all credential.helper 2>/dev/null)
EOF
if [ "$need_token" = 1 ] && [ -z "${BRIDGE_CRED_TOKEN:-}" ] && [ -z "${GIT_ASKPASS:-}" ] && [ -z "${SSH_ASKPASS:-}" ]; then
  echo probe_rc=0
  echo refs=0
  echo skipped=no-credential
  echo "err=no-credential: origin probe skipped (capability helper installed but BRIDGE_CRED_TOKEN/GIT_ASKPASS empty)"
  exit 0
fi
out=$(mktemp "${TMPDIR:-/tmp}/bridge-checkout-origin-out.XXXXXX") || { echo probe_rc=125; echo err=mktemp_failed; exit 0; }
err=$(mktemp "${TMPDIR:-/tmp}/bridge-checkout-origin-err.XXXXXX") || { rm -f "$out"; echo probe_rc=125; echo err=mktemp_failed; exit 0; }
trap 'rm -f "$out" "$err"' EXIT HUP INT TERM
# Self-inject the capability helper when a token is present: an empty/stale
# lease-global gitconfig must not make the probe go out unauthenticated
# (clone repair self-injects for the same reason). Only when the helper
# binary actually exists, so a public origin on a helper-less lease keeps
# the plain unauthenticated probe.
if [ -n "${BRIDGE_CRED_TOKEN:-}" ] && command -v cred-git-helper >/dev/null 2>&1; then
  n=${GIT_CONFIG_COUNT:-0}
  eval "GIT_CONFIG_KEY_$n=credential.helper GIT_CONFIG_VALUE_$n='' export GIT_CONFIG_KEY_$n GIT_CONFIG_VALUE_$n"
  n=$((n+1))
  eval "GIT_CONFIG_KEY_$n=credential.helper GIT_CONFIG_VALUE_$n='!cred-git-helper' export GIT_CONFIG_KEY_$n GIT_CONFIG_VALUE_$n"
  GIT_CONFIG_COUNT=$((n+1))
  export GIT_CONFIG_COUNT
fi
GIT_TERMINAL_PROMPT=0 git ls-remote --heads origin >"$out" 2>"$err"
rc=$?
refs=$(wc -l < "$out" 2>/dev/null | tr -d ' ')
[ -n "$refs" ] || refs=0
echo probe_rc=$rc
echo refs=$refs
effective=$(git ls-remote --get-url origin 2>/dev/null)
if [ -n "$effective" ]; then printf 'effective=%s\n' "$effective"; fi
sed -n '1,12{s/^/err=/;p;}' "$err" 2>/dev/null
exit 0
`

type checkoutOriginProbeResult struct {
	structured bool
	rc         int
	refs       int
	effective  string
	skipped    string
	stderr     string
}

// parseCheckoutOriginProbe 解析 origin 探测脚本输出。旧版脚本/测试假实现
// 无输出时 structured=false，由调用方保留向后兼容的成功语义。
func parseCheckoutOriginProbe(out string) checkoutOriginProbeResult {
	var res checkoutOriginProbeResult
	var errs []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "probe_rc":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				res.rc = n
				res.structured = true
			}
		case "refs":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				res.refs = n
			}
		case "effective":
			res.effective = v
		case "skipped":
			res.skipped = strings.TrimSpace(v)
		case "err":
			errs = append(errs, v)
		}
	}
	res.stderr = strings.Join(errs, "\n")
	return res
}

// parseCheckoutProbe 解析 checkoutProbeScript 的 key=value 输出。
func parseCheckoutProbe(out string) sched.CheckoutProbe {
	var p sched.CheckoutProbe
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "exists":
			p.Exists = v == "1"
		case "gitdir":
			p.GitDir = v == "1"
		case "entries":
			p.HasEntries = v == "1"
		case "physical":
			p.HasPhysicalEntries = v == "1"
		case "symlink":
			p.Symlink = v == "1"
		case "head":
			p.HeadOK = v == "1"
		case "origin":
			p.Origin = v
		}
	}
	return p
}

// probeCheckout 在远端工作目录上做一次只读 checkout 探测。
// probeCheckoutFacts runs the read-only checkout facts probe without the
// origin reachability check. Migration evidence only needs to know that the
// workspace is an existing checkout bound to the same repo; it must not turn a
// probe into another network dependency.
func (r *acpRunner) probeCheckoutFacts(ctx context.Context, c workspaceSyncClient, dir string) sched.CheckoutProbe {
	var out bytes.Buffer
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	code, err := c.Exec(pctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", checkoutProbeScript, "sh", dir},
		Cwd:  "/tmp", TimeoutS: 15,
	}, func(ev client.Event) {
		if ev.T == "out" {
			out.Write(ev.Bytes())
		}
	})
	if err != nil {
		return sched.CheckoutProbe{ProbeIndeterminate: true, Detail: "探测执行失败: " + err.Error()}
	}
	if code != 0 {
		return sched.CheckoutProbe{ProbeIndeterminate: true, Detail: fmt.Sprintf("探测脚本 exit=%d", code)}
	}
	return parseCheckoutProbe(out.String())
}

// probeCheckout 在远端工作目录上做一次只读 checkout 探测。
func (r *acpRunner) probeCheckout(ctx context.Context, c workspaceSyncClient, dir string) sched.CheckoutProbe {
	p := r.probeCheckoutFacts(ctx, c, dir)
	if p.Exists && p.GitDir && p.HeadOK && strings.TrimSpace(p.Origin) != "" {
		reachable, kind, detail := r.checkoutOriginProbe(ctx, c, dir, p.Origin)
		p.OriginReachable = reachable
		if !reachable {
			p.OriginFailureKind = kind
			p.Detail = detail
		}
	}
	return p
}

const checkoutOriginNegativeTTL = 2 * time.Minute

type checkoutOriginNegativeEntry struct {
	kind  string
	until time.Time
}

func checkoutOriginNegativeKey(dir, origin string) string {
	return dir + "\x00" + origin
}

// checkoutOriginNegativeHit reports a cached credential-indeterminate probe.
func (r *acpRunner) checkoutOriginNegativeHit(key string) (string, time.Time, bool) {
	r.checkoutOriginNegativeMu.Lock()
	defer r.checkoutOriginNegativeMu.Unlock()
	e, ok := r.checkoutOriginNegative[key]
	if !ok || time.Now().After(e.until) {
		return "", time.Time{}, false
	}
	return e.kind, e.until, true
}

func (r *acpRunner) rememberCheckoutOriginNegative(key, kind string) {
	r.checkoutOriginNegativeMu.Lock()
	defer r.checkoutOriginNegativeMu.Unlock()
	if r.checkoutOriginNegative == nil {
		r.checkoutOriginNegative = map[string]checkoutOriginNegativeEntry{}
	}
	r.checkoutOriginNegative[key] = checkoutOriginNegativeEntry{kind: kind, until: time.Now().Add(checkoutOriginNegativeTTL)}
}

func (r *acpRunner) clearCheckoutOriginNegative(key string) {
	r.checkoutOriginNegativeMu.Lock()
	defer r.checkoutOriginNegativeMu.Unlock()
	delete(r.checkoutOriginNegative, key)
}

// checkoutOriginCacheable is the credential-indeterminate subset: a repeated
// probe with the same environment cannot succeed, so back off briefly. DNS /
// timeout / empty are not cached; they go through the quarantine path.
func checkoutOriginCacheable(kind string) bool {
	switch kind {
	case sched.OriginFailureAuth, sched.OriginFailureNoInsteadOf,
		sched.OriginFailureRepoNotAllowed, sched.OriginFailureNoCredential,
		"http-401", "http-403":
		return true
	}
	return false
}

// checkoutOriginProbe 短超时探 origin；返回是否可达及可分型失败信息。
func (r *acpRunner) checkoutOriginProbe(ctx context.Context, c workspaceSyncClient, dir, configuredOrigin string) (bool, string, string) {
	key := checkoutOriginNegativeKey(dir, configuredOrigin)
	if kind, until, ok := r.checkoutOriginNegativeHit(key); ok {
		return false, kind, fmt.Sprintf("origin 探测负缓存（%s，至 %s）：本轮不再联系 broker",
			sched.OriginFailureLabel(kind), until.UTC().Format(time.RFC3339))
	}
	pctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var stdout bytes.Buffer
	code, err := c.Exec(pctx, client.ExecReq{
		Argv:     []string{"/bin/sh", "-c", checkoutOriginReachableScript, "sh", dir},
		Cwd:      "/tmp",
		TimeoutS: 10,
		Env:      map[string]string{"GIT_TERMINAL_PROMPT": "0"},
	}, func(ev client.Event) {
		if ev.T == "out" {
			stdout.Write(ev.Bytes())
		}
	})
	if err != nil {
		return false, sched.OriginFailureExec, "origin 探测执行失败: " + sched.SanitizeOriginDetail(err.Error())
	}
	if code != 0 {
		return false, sched.OriginFailureExec, fmt.Sprintf("origin 探测脚本 exit=%d", code)
	}
	raw := stdout.String()
	res := parseCheckoutOriginProbe(raw)
	if !res.structured {
		if strings.TrimSpace(raw) == "" {
			// 兼容旧版脚本/测试假实现：无非结构化输出且 exit 0 视为旧语义成功。
			return true, "", ""
		}
		return false, sched.OriginFailureExec, "origin 探测输出无效: " + sched.SanitizeOriginDetail(raw)
	}
	if res.skipped != "" {
		kind := sched.OriginFailureNoCredential
		r.rememberCheckoutOriginNegative(key, kind)
		return false, kind, "origin 探测本地短路（" + res.skipped + "）：未联系 broker"
	}
	if res.rc == 0 && res.refs > 0 {
		r.clearCheckoutOriginNegative(key)
		return true, "", ""
	}
	kind, detail := sched.ClassifyCheckoutOriginFailure(res.rc, res.refs, configuredOrigin, res.effective, res.stderr)
	if checkoutOriginCacheable(kind) {
		r.rememberCheckoutOriginNegative(key, kind)
	} else {
		r.clearCheckoutOriginNegative(key)
	}
	return false, kind, detail
}

// checkoutOriginReachable 保留旧的 bool 探针签名供兼容调用。
func (r *acpRunner) checkoutOriginReachable(ctx context.Context, c workspaceSyncClient, dir string) bool {
	reachable, _, _ := r.checkoutOriginProbe(ctx, c, dir, "")
	return reachable
}

// checkoutGateTargets 解析 checkout 门要检查的真实工作区：
// 优先使用 codeg 在 session/new（或 load）里声明的 session cwd，并映射为
// 远端路径；进程 -cwd 常是 /tmp 占位符，绝不能用它探测或隔离。拿不到
// 可信路径（或落在 unsafe-root）就跳过本门并留日志，不 quarantine。
func (r *acpRunner) checkoutGateTargets(fallbackRemote string) (workspaceSyncSource, bool) {
	if r == nil || r.cfg == nil {
		return workspaceSyncSource{}, false
	}
	session := ""
	if cur := strings.TrimSpace(r.currentSessionCwd()); cur != "" {
		session = filepath.Clean(cur)
	}
	raw := session
	forcedRemote := ""
	if raw == "" || raw == "." {
		raw = filepath.Clean(strings.TrimSpace(r.cfg.localCwd))
		forcedRemote = strings.TrimSpace(fallbackRemote)
		if forcedRemote == "" {
			forcedRemote = filepath.Clean(strings.TrimSpace(r.cfg.remoteCwd))
		}
	}
	if raw == "" || raw == "." {
		r.logf("DISPATCH-CHECKOUT-SKIP trace=%s backend-path-missing reason=no-local-cwd", r.cfg.trace)
		r.decisionf("checkout", "skip", "-", "reason=no-local-cwd")
		return workspaceSyncSource{}, false
	}
	src := r.resolveWorkspaceSyncSource(raw, forcedRemote)
	if unsafeWorkspaceRoot(src.Local) {
		r.logf("DISPATCH-CHECKOUT-SKIP trace=%s local=%s reason=unsafe-root（不检查也不隔离）",
			r.cfg.trace, src.Local)
		r.decisionf("checkout", "skip", "-", "local=%s reason=unsafe-root", src.Local)
		return workspaceSyncSource{}, false
	}
	if src.Remote == "" || unsafeWorkspaceRoot(src.Remote) || !sched.ValidCheckoutQuarantinePath(src.Remote) {
		r.logf("DISPATCH-CHECKOUT-SKIP trace=%s local=%s remote=%s reason=invalid-mapped-path（不检查也不隔离）",
			r.cfg.trace, src.Local, src.Remote)
		r.decisionf("checkout", "skip", "-", "local=%s remote=%s reason=invalid-mapped-path", src.Local, src.Remote)
		return workspaceSyncSource{}, false
	}
	return src, true
}

// checkoutDamageReason 返回可进行重推/隔离的确证原因；空工作区或无法
// 证实损坏时返回 ""，调用方降级放行。
func checkoutDamageReason(p sched.CheckoutProbe) string {
	reason := p.ConfirmedDamageReason()
	if reason != "" && p.Detail != "" && !strings.Contains(reason, p.Detail) {
		reason += ": " + p.Detail
	}
	return reason
}

// repairCheckout 做一次无条件重推（manifest 一致也可能缺 .git，不能只信
// 清单）；用 gate 的真实 local/remote，避免推错占位目录。
func (r *acpRunner) repairCheckout(ctx context.Context, c workspaceSyncClient, src workspaceSyncSource) (bool, error) {
	if !sched.ValidCheckoutQuarantinePath(src.Remote) {
		return true, nil
	}
	// 缺 .git 的租约不能靠 workspace_sync 修：同步恒排除 .git，重推只会留下
	// 非 checkout 目录。先在租约侧用 capability 做 partial clone / 增量
	// fetch（双 URL：github fetch + broker pushurl），修好后再由调用方复探。
	if r.repairCheckoutByClone(ctx, c, src) {
		return false, nil
	}
	if reason := r.workspaceSyncSourceSkipReason(src); reason != "" {
		r.logWorkspaceSyncSkip("checkout-repair", reason, src, "")
		return true, nil
	}
	local, err := buildLocalWorkspaceManifest(src.Local)
	if err != nil {
		return false, err
	}
	if len(local.Manifest) == 0 {
		return false, nil
	}
	if err := r.pushWorkspaceNowFromTrigger(ctx, c, src.Local, src.Remote, local, "checkout-repair", false); err != nil {
		return false, fmt.Errorf("checkout 修复重推失败: %w", err)
	}
	return false, nil
}

// ensureCheckoutReady 是放置前门：就绪放行；空工作区/无法确证损坏降级放行
// 并留日志（不写隔离）；只有正确路径且确证损坏才先重推一次修复，仍坏才
// 写隔离标记并返回 errCheckoutQuarantined。修复重推失败按普通推送失败返回。
func targetInstanceID(t preflight.Target) string {
	if id := strings.TrimSpace(t.Health.RuntimeID); id != "" {
		return id
	}
	return strings.TrimSpace(t.Lease.ID)
}

// ensureCheckoutReady is the legacy wrapper without an explicit instance id.
func (r *acpRunner) ensureCheckoutReady(ctx context.Context, c workspaceSyncClient, backend, remoteCwd string) error {
	instanceID := ""
	if st := r.colabState(); st != nil {
		if l, ok := st.Leases[backend]; ok {
			instanceID = strings.TrimSpace(l.ID)
		}
	}
	return r.ensureCheckoutReadyFor(ctx, c, backend, instanceID, remoteCwd)
}

// ensureCheckoutReadyFor is the pre-placement checkout gate keyed by
// (backend instance, repo). A quarantine for this instance+repo blocks while
// its TTL is active; after TTL expiry the gate re-probes/repairs and clears
// only this repo's record when ready. Other repos/instances are untouched.
func (r *acpRunner) ensureCheckoutReadyFor(ctx context.Context, c workspaceSyncClient, backend, instanceID, remoteCwd string) error {
	src, ok := r.checkoutGateTargets(remoteCwd)
	if !ok {
		return nil
	}
	gateRemote := src.Remote
	instanceID = strings.TrimSpace(instanceID)
	r.maybeProvisionWorkspaces(ctx, c, backend, instanceID, gateRemote)
	now := time.Now()
	expiredReprobe := false
	if st := r.colabState(); st != nil {
		if h, ok := st.Health[backend]; ok {
			if instanceID != "" {
				if rec, blocked := sched.ActiveCheckoutQuarantine(h, instanceID, gateRemote, now); blocked {
					r.logf("DISPATCH-CHECKOUT-QUARANTINED trace=%s backend=%s instance=%s path=%s reason=%s",
						r.cfg.trace, backend, instanceID, gateRemote, rec.Reason)
					return fmt.Errorf("%w: %s", errCheckoutQuarantined, rec.Reason)
				}
			}
			expiredReprobe = sched.CheckoutQuarantineExpiredFor(h, instanceID, gateRemote, now)
		}
	}
	probe := r.probeCheckout(ctx, c, gateRemote)
	if probe.OriginIndeterminate() {
		reason := probe.NotReadyReason()
		if reason == "" {
			reason = "origin probe UNKNOWN"
		}
		r.clearCheckoutQuarantineFor(backend, instanceID, gateRemote)
		r.decisionf("checkout", "allow_unknown", "-", "backend=%s path=%s reason=%s", backend, gateRemote, reason)
		r.logf("DISPATCH-CHECKOUT-ALLOW-UNKNOWN trace=%s backend=%s instance=%s path=%s reason=%s（预探测无 capability/缺凭据/403 属 UNKNOWN，不隔离；真实 capability clone 为门）",
			r.cfg.trace, backend, instanceID, gateRemote, reason)
		return nil
	}
	if probe.Ready() {
		r.decisionf("checkout", "ok", "-", "backend=%s path=%s", backend, gateRemote)
		r.clearCheckoutQuarantineFor(backend, instanceID, gateRemote)
		if expiredReprobe {
			r.logf("DISPATCH-CHECKOUT-REPROBE-CLEARED trace=%s backend=%s path=%s（TTL 到期只读复探：origin 可达，解除隔离）",
				r.cfg.trace, backend, gateRemote)
		}
		return nil
	}
	// Empty-workspace split: a physically empty dir with a resolvable repo
	// is a missing checkout and goes through clone repair below; a
	// metadata-only dir (.pi/manifest, physically non-empty) and an empty
	// dir with no repo binding keep the allow_empty status quo. A symlink
	// is never empty: it is confirmed damage (repair refuses to follow it).
	emptyRepairable := false
	if probe.PhysicalEmptyWorkspace() {
		if _, ok := r.checkoutRepoForPath(gateRemote); ok {
			emptyRepairable = true
		}
	}
	if probe.EmptyWorkspace() && !emptyRepairable {
		r.clearCheckoutQuarantineFor(backend, instanceID, gateRemote)
		r.decisionf("checkout", "allow_empty", "-", "backend=%s path=%s", backend, gateRemote)
		r.logf("DISPATCH-CHECKOUT-ALLOW-EMPTY trace=%s backend=%s path=%s（空工作区缺 .git，降级放行）",
			r.cfg.trace, backend, gateRemote)
		return nil
	}
	reason := checkoutDamageReason(probe)
	if reason == "" && emptyRepairable {
		reason = probe.NotReadyReason()
	}
	if reason == "" {
		r.decisionf("checkout", "skip", "-", "backend=%s path=%s reason=not-confirmed-damage", backend, gateRemote)
		r.logf("DISPATCH-CHECKOUT-SKIP trace=%s backend=%s path=%s reason=not-confirmed-damage（不隔离）",
			r.cfg.trace, backend, gateRemote)
		return nil
	}
	r.decisionf("checkout", "not_ready", "checkout_not_ready", "backend=%s path=%s reason=%s", backend, gateRemote, reason)
	r.logf("DISPATCH-CHECKOUT-NOT-READY trace=%s backend=%s path=%s reason=%s",
		r.cfg.trace, backend, gateRemote, reason)

	// quarantineOrRenew is the single terminal for a confirmed-not-ready
	// checkout: a fresh quarantine, or—after TTL expiry— a renew carrying
	// the new evidence with attempts+1 and backed-off expiry (since and
	// cooldown preserved by sched). Always wraps errCheckoutQuarantined so
	// the caller switches candidate instead of terminally failing.
	quarantineOrRenew := func(reason string) error {
		if !sched.ValidCheckoutQuarantinePath(gateRemote) {
			r.decisionf("checkout", "skip", "-", "backend=%s path=%s reason=unsafe-path", backend, gateRemote)
			r.logf("DISPATCH-CHECKOUT-SKIP trace=%s backend=%s path=%s reason=unsafe-path（不隔离）",
				r.cfg.trace, backend, gateRemote)
			return nil
		}
		if expiredReprobe {
			if st := r.colabState(); st != nil {
				if err := st.RenewCheckoutQuarantineWithEvidenceFor(backend, instanceID, gateRemote, reason, time.Now()); err != nil {
					r.logf("DISPATCH-CHECKOUT-REPROBE-RENEW-ERR trace=%s backend=%s err=%v",
						r.cfg.trace, backend, err)
				}
			}
			r.decisionf("checkout", "quarantine", "checkout_not_ready", "backend=%s path=%s reason=%s", backend, gateRemote, reason)
			r.logf("DISPATCH-CHECKOUT-REPROBE-RENEWED trace=%s backend=%s path=%s reason=%s（TTL 到期先 repair 再复探仍未就绪，带新证据续期隔离）",
				r.cfg.trace, backend, gateRemote, reason)
			return fmt.Errorf("%w: %s", errCheckoutQuarantined, reason)
		}
		if st := r.colabState(); st != nil {
			if err := st.QuarantineCheckoutFor(backend, instanceID, gateRemote, reason, time.Now()); err != nil {
				r.decisionf("checkout", "quarantine_write_err", "checkout_quarantine_write_failed",
					"backend=%s path=%s err=%v", backend, gateRemote, err)
				r.logf("DISPATCH-CHECKOUT-QUARANTINE-WRITE-ERR trace=%s backend=%s err=%v",
					r.cfg.trace, backend, err)
			}
		}
		r.decisionf("checkout", "quarantine", "checkout_not_ready", "backend=%s path=%s reason=%s", backend, gateRemote, reason)
		r.logf("DISPATCH-CHECKOUT-QUARANTINE trace=%s backend=%s instance=%s path=%s reason=%s",
			r.cfg.trace, backend, instanceID, gateRemote, reason)
		return fmt.Errorf("%w: %s", errCheckoutQuarantined, reason)
	}

	// One repair attempt, including after quarantine TTL expiry: an expired
	// quarantine must self-heal (clone repair / re-push) before it may renew,
	// otherwise a repairable checkout stays quarantined forever.
	skipped, err := r.repairCheckout(ctx, c, src)
	if err != nil {
		// Repair itself failed on a confirmed-damaged checkout: quarantine
		// and switch candidate. A bare error here terminally fails the
		// dispatch because the caller only switches on errCheckoutQuarantined.
		r.decisionf("checkout", "fail", "sync_failed", "backend=%s path=%s stage=repair err=%v", backend, gateRemote, err)
		return quarantineOrRenew(fmt.Sprintf("%s; checkout repair failed: %v", reason, err))
	}
	if skipped {
		r.logf("DISPATCH-CHECKOUT-REPAIR-SKIP trace=%s backend=%s path=%s reason=sync-source-skipped（跳过重推，按确定性失败隔离换端）",
			r.cfg.trace, backend, gateRemote)
		return quarantineOrRenew(reason)
	}
	probe = r.probeCheckout(ctx, c, gateRemote)
	if probe.OriginIndeterminate() {
		reason := probe.NotReadyReason()
		if reason == "" {
			reason = "origin probe UNKNOWN"
		}
		r.clearCheckoutQuarantineFor(backend, instanceID, gateRemote)
		r.decisionf("checkout", "allow_unknown", "-", "backend=%s path=%s stage=after_repair reason=%s", backend, gateRemote, reason)
		r.logf("DISPATCH-CHECKOUT-ALLOW-UNKNOWN trace=%s backend=%s instance=%s path=%s stage=after_repair reason=%s",
			r.cfg.trace, backend, instanceID, gateRemote, reason)
		return nil
	}
	if probe.Ready() {
		r.decisionf("checkout", "ok", "-", "backend=%s path=%s stage=after_repair", backend, gateRemote)
		r.clearCheckoutQuarantineFor(backend, instanceID, gateRemote)
		if expiredReprobe {
			r.logf("DISPATCH-CHECKOUT-REPROBE-CLEARED trace=%s backend=%s path=%s（TTL 到期 repair 后复探就绪，解除隔离）",
				r.cfg.trace, backend, gateRemote)
		}
		return nil
	}
	if probe.EmptyWorkspace() && !probe.PhysicalEmptyWorkspace() {
		r.clearCheckoutQuarantineFor(backend, instanceID, gateRemote)
		r.decisionf("checkout", "allow_empty", "-", "backend=%s path=%s stage=after_repair", backend, gateRemote)
		r.logf("DISPATCH-CHECKOUT-ALLOW-EMPTY trace=%s backend=%s path=%s（修复后为仅元数据空工作区，降级放行）",
			r.cfg.trace, backend, gateRemote)
		return nil
	}
	reason = checkoutDamageReason(probe)
	if reason == "" {
		// Still physically empty / not-ready after repair with no confirmed
		// damage classification: the repair did not land a checkout, so
		// quarantine with the not-ready evidence instead of allowing empty.
		reason = probe.NotReadyReason()
	}
	if reason == "" {
		r.decisionf("checkout", "skip", "-", "backend=%s path=%s stage=after_repair reason=not-confirmed-damage", backend, gateRemote)
		r.logf("DISPATCH-CHECKOUT-SKIP trace=%s backend=%s path=%s stage=after_repair reason=not-confirmed-damage（不隔离）",
			r.cfg.trace, backend, gateRemote)
		return nil
	}
	return quarantineOrRenew(reason)
}

// colabState 返回当前调度器的 Colab 状态面（可能为 nil）。
func (r *acpRunner) colabState() *sched.ColabRuntimeState {
	if r == nil || r.mgr == nil {
		return nil
	}
	return r.mgr.Colab
}

// clearCheckoutQuarantineFor only clears the ready repo's quarantine; other
// repo records on the same backend/instance remain blocked.
func (r *acpRunner) clearCheckoutQuarantineFor(backend, instanceID, path string) {
	st := r.colabState()
	if st == nil {
		return
	}
	h, ok := st.Health[backend]
	if !ok || (!h.CheckoutQuarantined && len(h.CheckoutQuarantines) == 0) {
		return
	}
	if err := st.ClearCheckoutQuarantineFor(backend, instanceID, path); err != nil {
		r.logf("DISPATCH-CHECKOUT-CLEAR-ERR trace=%s backend=%s path=%s err=%v",
			r.cfg.trace, backend, path, err)
		return
	}
	r.logf("DISPATCH-CHECKOUT-CLEARED trace=%s backend=%s instance=%s path=%s",
		r.cfg.trace, backend, instanceID, path)
}

// runSession 启动一次远端会话并返回其结果；采样与 env 文件清理在此收尾。
//
// 会话走可恢复路径（resume=1 + Resume: true）：执行端 grace 90s 内保活，
// 传输层 1006 异常断开时 sessionclient 用专用预算（默认 3 次，5s/15s/30s）
// 重拨接回，不丢 transcript、不重发已发出的 prompt。旧执行端（无 grace）
// 会回 legacy 首帧，pump 自动降级为直通，行为与改动前一致。
// MaxAttempts 仍为 1：非 1006 的失败（拨号失败、读超时、服务端拒绝等）
// 不在这里重试，交给 handleSessionResult 的换后端/本地回落逻辑。
func (r *acpRunner) runSession(ctx context.Context, c *client.Client, argv []string, envPath string, backend string) sessionclient.Result {
	runCtx, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()
	r.attemptCancelMu.Lock()
	r.attemptCancel = cancelAttempt
	r.attemptCancelMu.Unlock()
	defer func() {
		r.attemptCancelMu.Lock()
		r.attemptCancel = nil
		r.attemptCancelMu.Unlock()
	}()
	r.dispatchMu.Lock()
	r.backend = backend
	r.dispatchMu.Unlock()
	r.peakRSS.Store(0)
	r.remotePID.Store(0)
	stopSample := make(chan struct{})
	pidCh := make(chan int, 1)
	go procsample.Sample(runCtx, c, pidCh, stopSample, 10*time.Second, r.f.verbose,
		func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s "+format+"\n",
				append([]any{r.cfg.trace}, args...)...)
		}, &r.peakRSS)
	var resumeFrom *sessionclient.ResumeState
	if rec, err := r.loadResumeState(); err != nil {
		r.logf("RESUME-STATE-LOAD-ERR sid=%s err=%v（按新会话处理）", r.resumeSID, err)
	} else if rec != nil {
		switch {
		case rec.Backend != "" && backend != "" && rec.Backend != backend:
			r.logf("RESUME-STATE-SKIP sid=%s reason=backend-changed old=%s new=%s", r.resumeSID, rec.Backend, backend)
		case rec.RemoteCwd != "" && r.cfg.remoteCwd != "" && rec.RemoteCwd != r.cfg.remoteCwd:
			r.logf("RESUME-STATE-SKIP sid=%s reason=cwd-changed old=%s new=%s", r.resumeSID, rec.RemoteCwd, r.cfg.remoteCwd)
		default:
			resumeFrom = &sessionclient.ResumeState{
				SessionID: rec.ExecutorSessionID, ResumeToken: rec.ResumeToken, LastSeen: rec.LastSeen,
			}
			r.logf("RESUME-STATE-LOAD sid=%s executor=%s backend=%s last_seen=%d",
				r.resumeSID, rec.ExecutorSessionID, rec.Backend, rec.LastSeen)
		}
	}
	res := sessionclient.Run(runCtx, sessionclient.Config{
		Dial: func(dctx context.Context) (*websocket.Conn, error) {
			return c.SessionResumableTraced(dctx, r.cfg.remoteCwd, argv, r.cfg.trace)
		},
		Resume:      true,
		ResumeFrom:  resumeFrom,
		Backend:     backend,
		Input:       r.in,
		Stdout:      r.outWriter,
		Stderr:      r.stderrSink(),
		Logf:        r.logf,
		TermDisplay: termDisplayPolicyFromEnv(),
		// 会话生命周期事件：迁移/同步排障与 dash 都看这些。
		Event: r.sessionEvent,
		// 断线接回后立刻补一次会话文件同步（断线期间可能落了 turn_end）。
		OnResume: func() { r.onResume("resume") },
		// 输出水位前进时持久化 LastSeen：跨进程 attach 才能从最近的位置
		// 续传，而不是让执行端从很多轮之前开始重放。
		OnHead: r.persistResumeHead,
		OnMeta: func(pid int) {
			r.remotePID.Store(int64(pid))
			select {
			case pidCh <- pid:
			default:
			}
		},
		// A-v1：Welcome 收到即 accepted 的一部分——首个 Welcome 的
		// stdin_off/resumed 记进 ledger accepted 行（首个 prompt 到达后
		// 才知道 dispatch_id，所以 Welcome 比 prompt 先到时只存下来，
		// 等 claim 时再写；prompt 已先到时在这里直接写）。
		OnWelcome: func(wel proto.Welcome) {
			// After spawn, verify the capability is actually allowed to reach
			// the exact repository bound into this dispatch. Failure cancels
			// the run and is surfaced as structured blocked by runTargets.
			r.verifyDispatchRepoAccess(runCtx, backend)
			if runCtx.Err() != nil {
				return
			}
			// HIB-WAKE-FIX：把执行端会话凭据写到进程外，下一次 acp_connect
			// 才能用 ResumeFrom 真正 attach（而不是新建会话）。
			r.resumeAttached.Store(wel.Resumed)
			if wel.Resumed {
				r.logf("RESUME-ATTACH-OK executor=%s head=%d backend=%s", wel.SessionID, wel.Head, backend)
			}
			r.persistResumeState(&wel)
			r.settleResume()
			// ROOTFIX-L3FIX2：首个 Welcome 即绑定成功——会话从此由执行端健康里
			// 的 sessions 计数，池内在途预留的使命结束，立即交还（否则同一
			// 派发会在 60s 窗口里双重占槽）。
			r.inflight.releaseAll()
			r.dispatchMu.Lock()
			r.welcome = &wel
			claimed := r.dispatchChecked
			already := r.welcomeAccepted
			dispID, extID := r.dispatchID, r.dispatchExternalID
			r.dispatchMu.Unlock()
			if !claimed || already {
				return
			}
			r.dispatchMu.Lock()
			r.welcomeAccepted = true
			r.dispatchMu.Unlock()
			_, _ = dispatch.AppendEvent(dispatch.DefaultLedgerPath(), dispatch.Event{
				DispatchID: dispID, Kind: dispatch.KindAccepted, Trace: r.cfg.trace,
				Agent: r.cfg.agent, WorkingDir: r.cfg.remoteCwd, Backend: backend,
				ExternalID: extID,
				Detail:     fmt.Sprintf("welcome stdin_off=%d resumed=%v head=%d", wel.StdinOff, wel.Resumed, wel.Head),
			})
		},
		MaxAttempts:   1,
		FirstAttempts: 1,
		// ws 1006 异常断开的专用重连预算（见 sessionclient.Config）。
		// 2026-11-25 Wave 3/4：同后端多会话毫秒级同时 1006 全死，之前
		// MaxAttempts=1 让 acp-remote 一断就 exit，只能人工重派。
		// 0 关闭（回旧行为）；退避 5s/15s/30s 合计 50s < 执行端 90s grace。
		AbnormalCloseRetries: atoiOrTolerant(envOr("BRIDGE_ABNORMAL_CLOSE_RETRIES", "3"), 3),
		// 执行端拒绝启动、但原因是“暂时性”的（cwd 属主抖动 → chdir EACCES、
		// fd 用光、ENOSPC……）时多等几秒，而不是立刻换后端/回落本地。
		// 2026-11-23：/work/bridge 属主被临时改掉，执行端 chdir 返回 EACCES，
		// 一次抖动把会话判死；这条路径和 shim 用的是同一个 sessionclient。
		// 0 = 关闭（保持旧的“立即让位”行为）。
		StartRetryAttempts: atoiOrTolerant(envOr("BRIDGE_START_RETRY_ATTEMPTS", "10"), 10),
		PingEvery:          25 * time.Second,
		// 凭据滑动续期与心跳同节拍（默认关闭时 credRenew 为 nil，tick 无操作）。
		OnHeartbeat: r.onCredHeartbeat,
	})
	close(stopSample)
	if res.ErrorCode != "stdin_offset_gap" {
		r.activeClient.Store(nil)
	}
	if r.flushOut != nil {
		_ = r.flushOut()
	}
	cleanupEnvFile(c, envPath)
	r.settleResume()
	if resumeFrom != nil && res.ErrorCode == "resume_expired" {
		// 执行端已经不认识这条会话（销毁/执行端重启）：删掉失效凭据，
		// 下一次连接走冷恢复（session/load 前由唤醒门推 Pi 会话文件），
		// 不能用同一份死 token 反复撞墙。
		if err := r.resumeStore.remove(r.resumeSID); err != nil {
			r.logf("RESUME-STATE-DROP-ERR sid=%s err=%v", r.resumeSID, err)
		} else {
			r.logf("RESUME-STATE-DROP sid=%s reason=resume_expired", r.resumeSID)
		}
	}
	return res
}

// recordStepNext 记一次「本落点没成，换下一个远端」的任务记录：先结束当前
// 落点（失败码/原因），再为下一个落点开一条 start 记录，dash 才能按落点
// 归因（不然只有第一条落点有记录）。
func (r *acpRunner) recordStepNext(prev string, nextIndex int, targets []preflight.Target, code int, reason, errCode string) {
	if code <= 0 {
		code = 1
	}
	if strings.TrimSpace(errCode) == "" {
		errCode = remoteFailureFallback
	}
	r.endAttempt(code, reason, errCode)
	r.rec.Backend = ""
	r.rec.Reason = ""
	if nextIndex >= 0 && nextIndex < len(targets) {
		r.rec.Backend = targets[nextIndex].Backend.Name
		r.rec.Reason = targets[nextIndex].Reason
	}
	r.rec.Mode = "remote"
	r.rec.FallbackFrom = prev
	r.rec.Phase = "start"
	r.rec.ExitCode = 0
	r.rec.Error = ""
	r.rec.ErrorCode = ""
	r.rec.PeakRSSMB = 0
	r.rec.RemotePID = 0
	r.appendTask(r.rec)
}

func (r *acpRunner) shouldMigrate(res sessionclient.Result) bool {
	return res.Migratable && (res.ErrorCode == "stdin_offset_gap" || r.migrationOn())
}

// resultErrorCode 保证会话结果带稳定错误码：优先用 pump 分类，缺失时用
// ClassifyError 兜底，始终非空。
func resultErrorCode(res sessionclient.Result) string {
	if c := strings.TrimSpace(res.ErrorCode); c != "" {
		return c
	}
	if reason := strings.TrimSpace(res.Reason); reason != "" {
		return sessionclient.ClassifyError(reason, res.NeverConnected)
	}
	return remoteFailureFallback
}

// handleSessionResult 处理一次 sessionclient.Run 的结果：
// 成功退出 -> stepExit；可换端 -> stepNext；可本地回退 -> stepExit；
// 否则 endAttempt + fatal 文案。
//
// Fallback 只有在远端没有产生任何输出、且输入从第 0 字节仍完整时才为真。
// 这种情况下换后端/本地重跑不会重复副作用；否则只能报错。
// finishSettledMigrationSkip 收尾一个已结算会话：写 skip 日志、健康成功、
// 拉回工作区并输出正常 end 帧。已经历成功迁移的会话不再写终局 end 任务
// 记录，避免把挂起恢复路径标成终结（恢复后仍可继续 resume）。
func (r *acpRunner) finishSettledMigrationSkip(target preflight.Target, c *client.Client, healthName, reason string) {
	from := migrationTargetName(target)
	r.migrateEvent("skip", from, "-", 0, reason, false)
	r.logf("MIGRATE-SKIP trace=%s from=%s reason=%s", r.cfg.trace, from, reason)
	r.revokeDispatchCred("settled-migration-skip", r.ctx.Err() != nil)
	r.mgr.NoteRemoteSuccess(healthName)
	if c != nil {
		r.pullWorkspace(c)
	}
	r.emitEnd(0, "settled transcript: "+reason, false)
	if r.migrated.Load() == 0 {
		r.endTask(0, "")
		return
	}
	r.stopSessionSync()
	r.maybeWriteReceipt()
}

func (r *acpRunner) handleSessionResult(c *client.Client, res sessionclient.Result, i int, targets []preflight.Target) stepResult {
	b := targets[i].Backend
	healthName := migrationTargetName(targets[i])
	instanceID := targetInstanceID(targets[i])
	if cause := r.spawnBudgetCause(); cause != nil && !(res.Exited && res.Code == 0) {
		return r.spawnBudgetExhaustedResult("spawn", b.Name, "session", cause, "spawn_budget_exhausted")
	}
	if res.Exited {
		errCode := strings.TrimSpace(res.ErrorCode)
		if res.Code != 0 {
			if errCode == "" {
				errCode = sessionclient.ClassifyExitError(res.Code, r.stderrTailText()+"\n"+res.StderrTail+"\n"+res.Reason)
			}
			errCode = normalizeFailureCode(res.Code, errCode, r.rec.Backend)
		} else {
			errCode = "-"
		}
		r.decisionf("spawn", "exit", errCode, "backend=%s exit=%d reason=%s", b.Name, res.Code, res.Reason)
		if res.Code != 0 && (errCode == "memory_overflow" || sched.IsOverflowFailure(res.Reason, res.Code, res.StderrTail, errCode)) {
			r.mgr.NoteRemoteFailureFor(healthName, instanceID,
				fmt.Sprintf("exit_code=%d memory_overflow: %s %s", res.Code, res.Reason, res.StderrTail))
		} else {
			r.mgr.NoteRemoteSuccessFor(healthName, instanceID)
		}
		r.pullWorkspace(c)
		r.mergeStderrTail(res.StderrTail)
		if res.Code != 0 {
			errCode := res.ErrorCode
			if errCode == "" {
				errCode = sessionclient.ClassifyExitError(res.Code, r.stderrTailText()+"\n"+res.StderrTail+"\n"+res.Reason)
			}
			r.emitEnd(res.Code, res.Reason, true)
			r.endTaskWithCode(res.Code, res.Reason, errCode)
			return stepResult{action: stepExit, code: res.Code}
		}
		r.emitEnd(res.Code, res.Reason, false)
		r.endTask(res.Code, "")
		return stepResult{action: stepExit, code: res.Code}
	}
	errCode := resultErrorCode(res)
	// Migration charges the source once per interruption. Do not clear its
	// previous failures just because the broken transport had connected.
	if res.ErrorCode == proto.CredSpawnRejected {
		n := len(targets)
		if !res.Fallback {
			n = i + 1 // no safe input replay to an alternative
		}
		return r.handleStepError(targets[i], errors.New(res.Reason), res.ErrorCode, i, n, credSpawnStep)
	}
	// 租约级传输死亡（1006 预算耗尽 / resume_expired）：不判死，先迁移。
	// 会话文件已在控制面持续同步，换一条健康租约 session/load 就能续跑；
	// codeg 侧的 ACP 会话不中断（acp-remote 不退出）。
	//
	// 已正常结算（turn_end/end_turn + 转录停长 + 无在飞 prompt）的会话
	// 不进入迁移候选：否则会白烧预算并刷 no_alternative_lease 噪音。该结算
	// 门在迁移开关关闭时也适用（例如恢复后远端被拆线/停机）：已完成的 turn
	// 应正常收尾，而不是把残留的 1006 当致命错误；若本会话已经历成功迁移
	// （migrated>0），也不再补写终局 end 任务记录（挂起恢复路径保持可续跑）。
	if res.Migratable && (res.ErrorCode == "stdin_offset_gap" || r.migrationOn()) {
		if settled, reason := r.migrationSettledSkipReason(); settled {
			r.finishSettledMigrationSkip(targets[i], c, healthName, reason)
			return stepResult{action: stepExit, code: 0}
		}
		r.decisionf("spawn", "migrate", errCode, "backend=%s reason=%s", b.Name, res.Reason)
		if r.f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] %s 租约死亡，转入会话迁移 (trace=%s code=%s): %s\n",
				b.Name, r.cfg.trace, errCode, res.Reason)
		}
		return stepResult{action: stepMigrate}
	}
	if res.Migratable && !r.migrationOn() && r.migrated.Load() > 0 {
		if settled, reason := r.migrationSettledSkipReason(); settled {
			r.finishSettledMigrationSkip(targets[i], c, healthName, reason)
			return stepResult{action: stepExit, code: 0}
		}
		// 会话已经成功跨租约续跑过（migrated>0）后在迁移关闭时再次掉线：
		// 仍保持可恢复语义，不把它结算成终局 fatal/end。
		from := migrationTargetName(targets[i])
		r.logf("MIGRATE-POST-RESUME-IDLE trace=%s from=%s reason=%s", r.cfg.trace, from, res.Reason)
		r.revokeDispatchCred("post-resume-idle", r.ctx.Err() != nil)
		r.cold.disarmForRetry()
		r.emitEnd(0, "migrated session transport idle: "+res.Reason, false)
		r.stopSessionSync()
		r.maybeWriteReceipt()
		return stepResult{action: stepExit, code: 0}
	}
	if res.NeverConnected || res.Migratable || sched.IsOverflowFailure(res.Reason, res.Code, res.StderrTail, errCode) {
		reason := res.Reason
		if sched.IsOverflowFailure(res.Reason, res.Code, res.StderrTail, errCode) {
			reason = fmt.Sprintf("exit_code=%d memory_overflow: %s %s", res.Code, res.Reason, res.StderrTail)
		}
		r.mgr.NoteRemoteFailureFor(healthName, instanceID, reason)
	} else {
		r.mgr.NoteRemoteSuccessFor(healthName, instanceID)
	}
	if res.Fallback && i < len(targets)-1 {
		r.decisionf("spawn", "next", errCode, "backend=%s reason=%s", b.Name, res.Reason)
		r.recordStepNext(b.Name, i+1, targets, res.Code, res.Reason, errCode)
		if r.f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] %s 未建立/未产出，换下一个远端 (trace=%s code=%s): %s\n",
				b.Name, r.cfg.trace, errCode, res.Reason)
		}
		return stepResult{action: stepNext}
	}
	if res.Fallback && r.allowLocalFallback() {
		r.decisionf("spawn", "local_fallback", errCode, "backend=%s reason=%s", b.Name, res.Reason)
		if r.f.verbose {
			fmt.Fprintf(os.Stderr, "[acp-remote] %s 不可用；本地回退 (trace=%s code=%s): %s\n",
				b.Name, r.cfg.trace, errCode, res.Reason)
		}
		r.markLocal("session start failed: " + errCode)
		code := r.runLocalFallbackCaptured()
		r.emitEndOnce(code, "local", "local fallback: "+errCode, code != 0)
		r.endTask(code, "")
		return stepResult{action: stepExit, code: code}
	}
	if !res.Fallback {
		r.pullWorkspace(c)
	}
	// 会话异常结束也可能已完成工作（turn_end 已写 transcript、exit 帧没回来）：
	// 收据按 transcript 判定，不按退出码。accepted 后 outcome unknown 时记 unknown 行。
	r.maybeWriteReceipt()
	r.maybeWriteUnknown(res)
	// 传输死亡/重连耗尽（含不可回退的异常结束）：END 记 code=1、fail=true
	//（res.Code 此时是 pump 的未知哨兵 255，不进 END 的 code 字段）。
	r.emitEnd(1, res.Reason, true)
	r.decisionf("spawn", "fatal", errCode, "backend=%s reason=%s", b.Name, res.Reason)
	r.endAttempt(res.Code, res.Reason, errCode)
	msg := fmt.Sprintf("远端会话异常结束: %s (error_code=%s code=%d backend=%s trace=%s)",
		res.Reason, errCode, res.Code, b.Name, r.cfg.trace)
	r.surfaceFatal(errCode, r.currentBackend(targets, i), msg)
	return stepResult{action: stepFatal, code: 1, fatal: msg}
}

// remoteTargets 返回按预检顺序排列的可用远端；Want 为空或 "auto" 时合并全部候选。
// 显式 -backend 只有在 -fallback 时才追加其它远端。
func remoteTargets(rt *router.Router, ctx context.Context, want string,
	opts preflight.Options, fallback bool, trace string) ([]preflight.Target, string) {
	pol := acpPolicy()
	mgr := sched.NewManager(pol, sched.OpenStore(""))
	if opts.Routing == nil {
		opts.Routing = &pol.Routing
	}
	if isAutoBackend(want) {
		// -backend auto：合并全部候选并按 resident > colab > kaggle 严格分层；
		// 控制平面在 Choose 内硬排除。
		if strings.EqualFold(strings.TrimSpace(want), "auto") {
			opts.Want = ""
		}
		want = ""
	}
	if want != "" {
		plan, err := preflight.PreflightOne(ctx, rt, mgr, want, opts)
		if err != nil {
			return nil, err.Error()
		}
		rejected := plan.RejectedText()
		var out []preflight.Target
		if plan.OK() {
			out = append(out, plan.Target)
		}
		if fallback {
			opts.Want = ""
			alt, aerr := preflight.Choose(ctx, rt, mgr, opts)
			if aerr == nil {
				for _, t := range alt.Ordered {
					if t.Backend.Name != want {
						out = append(out, t)
					}
				}
				if len(out) == 0 {
					rejected = alt.RejectedText()
				}
			}
			if len(out) > 0 && (aerr != nil || len(alt.Ordered) == 0) {
				logDispatchDecision(trace, plan)
			} else if aerr == nil {
				logDispatchDecision(trace, alt)
			} else {
				logDispatchDecision(trace, plan)
			}
		} else {
			logDispatchDecision(trace, plan)
		}
		out, skipped := filterArtifactBreakerTargets(out, time.Now())
		for _, sk := range skipped {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s %s\n", trace, sk)
			if rejected == "" {
				rejected = sk
			} else {
				rejected += "; " + sk
			}
		}
		if len(out) == 0 && len(skipped) > 0 {
			// 显式 -backend 命中短熔断：自动换到其它可用后端。
			opts.Want = ""
			alt, aerr := preflight.Choose(ctx, rt, mgr, opts)
			if aerr == nil {
				altOrdered, askipped := filterArtifactBreakerTargets(alt.Ordered, time.Now())
				for _, sk := range askipped {
					fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s %s\n", trace, sk)
				}
				out = altOrdered
			}
		}
		out, dskipped := filterDeterministicSpawnBreakerTargets(out, time.Now())
		for _, sk := range dskipped {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s %s\n", trace, sk)
			if rejected == "" {
				rejected = sk
			} else {
				rejected += "; " + sk
			}
		}
		if len(out) == 0 && len(dskipped) > 0 {
			opts.Want = ""
			alt, aerr := preflight.Choose(ctx, rt, mgr, opts)
			if aerr == nil {
				altOrdered, askipped := filterArtifactBreakerTargets(alt.Ordered, time.Now())
				for _, sk := range askipped {
					fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s %s\n", trace, sk)
				}
				altOrdered, _ = filterDeterministicSpawnBreakerTargets(altOrdered, time.Now())
				out = altOrdered
			}
		}
		return out, rejected
	}
	plan, err := preflight.Choose(ctx, rt, mgr, opts)
	if err != nil {
		return nil, err.Error()
	}
	logDispatchDecision(trace, plan)
	ordered, skipped := filterArtifactBreakerTargets(plan.Ordered, time.Now())
	rejected := plan.RejectedText()
	for _, sk := range skipped {
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s %s\n", trace, sk)
		if rejected == "" {
			rejected = sk
		} else {
			rejected += "; " + sk
		}
	}
	ordered, dskipped := filterDeterministicSpawnBreakerTargets(ordered, time.Now())
	for _, sk := range dskipped {
		fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s %s\n", trace, sk)
		if rejected == "" {
			rejected = sk
		} else {
			rejected += "; " + sk
		}
	}
	return ordered, rejected
}

// tailText 截取末尾 max 字节（探针输出进错误用）。
func tailText(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return "…" + s[len(s)-max:]
}

// driverForAdapter 按远端 adapter 路径找驱动（探针/配置只对已知驱动生效）。
func driverForAdapter(adapter string) (agents.Driver, bool) {
	for _, d := range agents.All() {
		if d.AdapterPath == adapter {
			return d, true
		}
	}
	return agents.Driver{}, false
}

// remoteHome 读取执行端 HOME（配置文件的 ~ 按它展开）。
func remoteHome(ctx context.Context, c *client.Client) (string, error) {
	var out strings.Builder
	code, err := c.Exec(ctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", `printf %s "$HOME"`}, Cwd: "/tmp", TimeoutS: 30,
	}, func(ev client.Event) {
		if ev.T == "out" {
			out.Write(ev.Bytes())
		}
	})
	if err != nil {
		return "", err
	}
	if code != 0 || strings.TrimSpace(out.String()) == "" {
		return "", fmt.Errorf("读取远端 HOME 失败 (exit=%d)", code)
	}
	return strings.TrimSpace(out.String()), nil
}

type agentConfigEntry struct {
	Remote string `json:"remote"`
	File   string `json:"file"`
	Mode   string `json:"mode"`
	SHA256 string `json:"sha256"`
}

// ensureAgentConfig 把控制面 agent-configs 目录里的配置推送到远端：
// 校验本地 sha256 → 比较远端内容 → 临时名 + chmod + mv 原子替换 → 回读校验。
func ensureAgentConfig(ctx context.Context, c *client.Client, localDir, manifestName string,
	h client.Health, rules map[string]string, trace string) error {
	if strings.TrimSpace(localDir) == "" {
		return nil
	}
	if manifestName == "" {
		manifestName = agents.AgentConfigManifest
	}
	raw, err := os.ReadFile(filepath.Join(localDir, manifestName))
	if err != nil {
		return fmt.Errorf("读配置清单: %w", err)
	}
	var entries []agentConfigEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("解析配置清单 %s: %w", manifestName, err)
	}
	if len(entries) == 0 {
		return nil
	}
	var home string
	if targetIsWindows(h) {
		home = childHomeForTarget(h, rules)
	} else {
		home, err = remoteHome(ctx, c)
		if err != nil {
			return fmt.Errorf("展开远端 ~: %w", err)
		}
	}
	windows := targetIsWindows(h)
	for _, e := range entries {
		remote := e.Remote
		if windows {
			if strings.HasPrefix(remote, "~/") {
				remote = remotepath.Join(home, strings.ReplaceAll(remote[2:], "/", `\`))
			} else if remote == "~" {
				remote = home
			}
			remote = mapRemotePath(h, rules, trace, remote)
			if !remotepath.IsWindowsAbs(remote) || strings.ContainsAny(remote, "\x00\n\r") {
				return fmt.Errorf("非法的远端配置路径 %q", e.Remote)
			}
		} else {
			if strings.HasPrefix(remote, "~/") {
				remote = path.Join(home, remote[2:])
			} else if remote == "~" {
				remote = home
			}
			if !path.IsAbs(remote) || strings.ContainsAny(remote, "\x00\n\r") {
				return fmt.Errorf("非法的远端配置路径 %q", e.Remote)
			}
		}
		local := filepath.Join(localDir, filepath.Base(e.File))
		data, err := os.ReadFile(local)
		if err != nil {
			return fmt.Errorf("读本地配置 %s: %w", local, err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != e.SHA256 {
			return fmt.Errorf("%s 本地 sha256 不匹配（期望 %s 得到 %s），先重跑 bridge agent create", e.File, e.SHA256, got)
		}
		if cur, gerr := c.GetFile(ctx, remote); gerr == nil {
			curSum := sha256.Sum256(cur)
			if hex.EncodeToString(curSum[:]) == e.SHA256 {
				continue
			}
		}
		mode := int64(0o600)
		if e.Mode != "" {
			if m, perr := strconv.ParseInt(strings.TrimPrefix(e.Mode, "0o"), 8, 32); perr == nil {
				mode = m
			}
		}
		if windows {
			i := strings.LastIndexAny(remote, `\/`)
			if i <= 0 {
				return fmt.Errorf("远端配置没有父目录: %s", remote)
			}
			dir := remote[:i]
			if err := ensureRemoteDirWithExec(ctx, c.Exec, dir); err != nil {
				return fmt.Errorf("创建远端配置目录 %s 失败: %w", dir, err)
			}
			tmpName := "." + remotepath.Base(remote) + ".tmp"
			tmp := remotepath.Join(dir, tmpName)
			if err := c.PutFile(ctx, dir, tmpName, data, mode); err != nil {
				return fmt.Errorf("写入远端配置 %s: %w", remote, err)
			}
			if err := chmodRemote(ctx, c, tmp, os.FileMode(mode)); err != nil {
				return fmt.Errorf("收紧远端配置权限 %s: %w", remote, err)
			}
			code, xerr := c.Exec(ctx, client.ExecReq{
				Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
					"Move-Item -Force -LiteralPath $args[0] -Destination $args[1]", tmp, remote},
				Cwd: windowsExistingRoot(remote), TimeoutS: 30,
			}, nil)
			if xerr != nil || code != 0 {
				return fmt.Errorf("原子替换远端配置 %s 失败: %v (exit=%d)", remote, xerr, code)
			}
		} else {
			dir := path.Dir(remote)
			if code, xerr := c.Exec(ctx, client.ExecReq{
				Argv: []string{"/bin/sh", "-c", `mkdir -p "$1"`, "cfg-mkdir", dir}, Cwd: "/tmp", TimeoutS: 30,
			}, nil); xerr != nil || code != 0 {
				return fmt.Errorf("创建远端配置目录 %s 失败: %v (exit=%d)", dir, xerr, code)
			}
			tmpName := "." + path.Base(remote) + ".tmp"
			if err := c.PutFile(ctx, dir, tmpName, data, mode); err != nil {
				return fmt.Errorf("写入远端配置 %s: %w", remote, err)
			}
			if err := chmodRemote(ctx, c, path.Join(dir, tmpName), os.FileMode(mode)); err != nil {
				return fmt.Errorf("收紧远端配置权限 %s: %w", remote, err)
			}
			if code, xerr := c.Exec(ctx, client.ExecReq{
				Argv: []string{"/bin/sh", "-c", `mv -f "$1" "$2"`, "cfg-mv", path.Join(dir, tmpName), remote},
				Cwd:  "/tmp", TimeoutS: 30,
			}, nil); xerr != nil || code != 0 {
				return fmt.Errorf("原子替换远端配置 %s 失败: %v (exit=%d)", remote, xerr, code)
			}
		}
		got, gerr := c.GetFile(ctx, remote)
		if gerr != nil {
			return fmt.Errorf("回读远端配置 %s: %w", remote, gerr)
		}
		gotSum := sha256.Sum256(got)
		if hex.EncodeToString(gotSum[:]) != e.SHA256 {
			return fmt.Errorf("远端配置 %s 推送后 sha256 不匹配", remote)
		}
	}
	return nil
}

// runAgentProbe 在远端执行只读功能探针；退出码 0 且 ExpectAll 全命中才通过。
func runAgentProbe(ctx context.Context, c *client.Client, adapter string, p agents.Probe,
	h client.Health, rules map[string]string, trace string) error {
	if len(p.Argv) == 0 {
		return nil
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	base := []string{adapter}
	cwd := "/tmp"
	if targetIsWindows(h) {
		cmd, leading := adapterExecForTarget(adapter, h, rules, trace)
		base = append([]string{cmd}, leading...)
		cwd = pathmap.WindowsRoot(h.ChildHome, rules)
	}
	argv := append(base, p.Argv...)
	var out strings.Builder
	code, err := c.Exec(ctx, client.ExecReq{
		Argv: argv, Cwd: cwd, TimeoutS: int(timeout / time.Second),
	}, func(ev client.Event) {
		if ev.T == "out" || ev.T == "err" {
			out.Write(ev.Bytes())
		}
	})
	if err != nil {
		return fmt.Errorf("执行探针 %v: %w", p.Argv, err)
	}
	text := out.String()
	if code != 0 {
		return fmt.Errorf("探针 %v 退出码 %d: %s", p.Argv, code, tailText(redactSecrets(text), 300))
	}
	for _, want := range p.ExpectAll {
		if !strings.Contains(text, want) {
			return fmt.Errorf("探针输出缺少 %q: %s", want, tailText(redactSecrets(text), 300))
		}
	}
	return nil
}

// ensureArtifacts 在会话启动前确保 adapter/CLI 存在。清单没声明的 adapter
// 不擅自下载，只做存在性检查，避免把用户自建路径覆盖掉。
func ensureArtifacts(ctx context.Context, c *client.Client, manifestPath, adapter, claudeExe string, verbose bool,
	h client.Health, rules map[string]string, trace string, bypassFetchBackoff bool) error {
	m, src, err := artifact.LoadOrDefault(manifestPath)
	if err != nil {
		return fmt.Errorf("artifact config invalid: %w", err)
	}
	if adapter == "" {
		return nil
	}
	if targetIsWindows(h) {
		return ensureWindowsArtifacts(ctx, c, m, src, adapter, claudeExe, h, rules, trace, verbose)
	}
	only := []string{adapter}
	if claudeExe != "" {
		only = append(only, claudeExe)
	}
	if !m.Covers(adapter) {
		st, err := c.Stat(ctx, adapter)
		if err != nil {
			return fmt.Errorf("探测远端 adapter %s: %w", adapter, err)
		}
		if !st.Exists {
			return fmt.Errorf("artifact config invalid: 远端 adapter %s 不存在，且清单 %s 未声明它", adapter, src)
		}
		return nil
	}
	specs := m.SpecsFor(only)
	if len(specs) == 0 {
		return fmt.Errorf("artifact config invalid: 清单 %s 没有提供 %s 的工件", src, adapter)
	}
	// 快路径：adapter/CLI 都在就只做 stat，不进远端 exec。每次会话启动都对
	// 215MB 的 Bun 包做 sha256 没必要；完整校验留给 `bridge artifacts ensure`。
	present := true
	for _, p := range only {
		st, serr := c.Stat(ctx, p)
		if serr != nil {
			return fmt.Errorf("探测远端 %s: %w", p, serr)
		}
		if !st.Exists {
			present = false
			break
		}
	}
	if present {
		return nil
	}
	opts := artifact.EnsureOptions{Cwd: "/tmp", Timeout: 20 * time.Minute, BypassFetchBackoff: bypassFetchBackoff}
	if verbose {
		opts.Logf = func(format string, a ...any) {
			fmt.Fprintf(os.Stderr, "[acp-remote] artifacts: "+format+"\n", a...)
		}
	}
	if _, err := artifact.Ensure(ctx, c, m.Subset(specs), opts); err != nil {
		return err
	}
	// required=false 的工件失败只告警，Ensure 仍返回 nil；这里复核 provides，
	// 缺一个就 fail-closed，不能让会话带着缺失的 adapter 启动。
	for _, s := range specs {
		for _, p := range s.Provides {
			st, err := c.Stat(ctx, p)
			if err != nil {
				return fmt.Errorf("探测远端 %s: %w", p, err)
			}
			if !st.Exists {
				return fmt.Errorf("artifact ensure 后仍缺少 %s（清单 %s 声明 required=%v）", p, src, s.Required == nil || *s.Required)
			}
		}
	}
	if claudeExe != "" && !m.Covers(claudeExe) {
		st, err := c.Stat(ctx, claudeExe)
		if err != nil {
			return fmt.Errorf("探测远端 CLI %s: %w", claudeExe, err)
		}
		if !st.Exists {
			return fmt.Errorf("artifact config invalid: 远端 CLI %s 不存在，且清单 %s 未声明它", claudeExe, src)
		}
	}
	return nil
}

// leaseBackendRe 校验租约后端名：只允许进策略文件名的安全字符，
// 拒绝含 "/" 或 ".." 的输入穿越出 executors 目录。
var leaseBackendRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// executorPolicy 是 relay 策略文件的最小子集：只需要直连端口。
type executorPolicy struct {
	Listen struct {
		Backend int `json:"backend"`
	} `json:"listen"`
}

// leaseDirectURL 把准入绑定的租约后端名（如 colab-d）解析成该租约的
// relay 直连地址（http://127.0.0.1:<port>），供本次运行全程使用。
//
// 背景：通用 colab 后端的 URL 是 colab_proxy（:19000），它是 colab-lab 的
// TCP 层转发，按连接独立选路。env 文件 PUT 与随后的 session/new 是两次
// 独立连接，池里多租约健康时可能落到不同租约，文件与 adapter 不在同一处，
// adapter 的 sh `. "$envf"` 失败 exit 2（2026-11-29 14:21 起全败，
// 0.50.0 回归是误判）。直连绕过代理：PUT、工作区推送与会话都发往同一
// 租约的 relay 端口，从构造上消除分裂。
//
// 失败时返回 false，调用方退回代理行为（旧路径）：
//   - 租约名为空/非法/就是通用名且端口被共用；
//   - 策略文件缺失、JSON 非法、端口非法；
//   - 该端口被多个策略文件共用（relay 按连接逐个解析，如 19002 由
//     colab 与 colab-a 共用，直连同样无法保证亲和性）。
//
// 策略目录是 backends.json 的同级 executors/（与 relay 共用同一份事实源）。
func leaseDirectURL(cfgPath, leaseBackend string) (string, bool) {
	if !leaseBackendRe.MatchString(leaseBackend) {
		return "", false
	}
	dir := filepath.Join(filepath.Dir(cfgPath), "executors")
	pol, err := readExecutorPolicy(filepath.Join(dir, leaseBackend+".json"))
	if err != nil || pol.Listen.Backend <= 0 || pol.Listen.Backend > 65535 {
		return "", false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	shared := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		other, err := readExecutorPolicy(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if other.Listen.Backend == pol.Listen.Backend {
			shared++
			if shared > 1 {
				return "", false
			}
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d", pol.Listen.Backend), true
}

func readExecutorPolicy(path string) (executorPolicy, error) {
	var pol executorPolicy
	raw, err := os.ReadFile(path)
	if err != nil {
		return pol, err
	}
	if err := json.Unmarshal(raw, &pol); err != nil {
		return pol, err
	}
	return pol, nil
}

// buildArgv 构造远端命令。敏感环境变量走 0600 文件，避免出现在 argv/进程表；

// 非敏感变量走 `sh -c` 的 export 脚本（见 envExportScript）。
//
// 注入约定：两条分支的 `sh -c` 脚本都是常量；动态值（env 文件路径、
// adapter、adapterArgs）一律以 $1/$@ 位置参数传入，禁止拼进脚本正文。
// env 文件名里的 trace 先经 envFileTrace 收敛，禁止含 "/" 的 trace
// 让 tar 名穿越出 /tmp/.acp-env。
func buildArgv(ctx context.Context, c *client.Client, adapter string, adapterArgs, envPairs []string,
	envFile bool, trace string, target ...client.Health) (argv []string, envPath string, err error) {
	var h client.Health
	if len(target) > 0 {
		h = target[0]
	}
	if targetIsWindows(h) {
		return buildWindowsArgv(ctx, c, adapter, adapterArgs, envPairs, trace, h)
	}
	// cred:// provider keys must never fall back to export-in-argv even when
	// the operator disabled -env-file for other variables.
	if (envFile || hasPiCredEnv(envPairs)) && hasSecretEnv(envPairs) {
		remoteDir := "/tmp/.acp-env"
		name := "acp-" + envFileTrace(trace) + ".env"
		payload, rerr := renderEnvFile(envPairs)
		if rerr != nil {
			return nil, "", fmt.Errorf("生成远端 env 文件: %w", rerr)
		}
		if err := c.PutFile(ctx, remoteDir, name, payload, 0o600); err != nil {
			// 写不进去就失败，而不是退回到把密钥塞进 argv。
			return nil, "", fmt.Errorf("写入远端 env 文件: %w", err)
		}
		envPath = remoteDir + "/" + name
		// 旧执行端的 tar 解包会忽略 mode（实测 0644）；密钥文件必须显式 chmod。
		if err := chmodRemote(ctx, c, envPath, 0o600); err != nil {
			// The file may already contain the capability. Remove it before
			// failing so a failed permission tightening cannot leave a token on
			// the remote disk.
			cleanupEnvFile(c, envPath)
			return nil, "", fmt.Errorf("收紧远端 env 文件权限: %w", err)
		}
		// 子 shell source 后执行 adapter；正常退出时删掉 env 文件。
		// 脚本是常量：envf/adapter/args 都是 $1/$@ 位置参数；env 文件内容
		// 由 renderEnvFile 生成（键过白名单、值单引号转义、拒绝换行/NUL）。
		script := `envf="$1"; shift; set -a; . "$envf"; set +a; "$@"; rc=$?; rm -f "$envf"; exit $rc`
		argv = append(argv, "/bin/sh", "-c", script, "acp-env", envPath, adapter)
		argv = append(argv, adapterArgs...)
		return argv, envPath, nil
	}
	// 不用 /usr/bin/env（部分执行端镜像里是 busybox 软链，权限异常时报
	// `fork/exec /usr/bin/env: permission denied`）；用 /bin/sh export 后 exec。
	script, serr := envExportScript(envPairs)
	if serr != nil {
		return nil, "", fmt.Errorf("生成远端 env 脚本: %w", serr)
	}
	argv = append(argv, "/bin/sh", "-c", script, "acp-env", adapter)
	argv = append(argv, adapterArgs...)
	return argv, "", nil
}

// hasPiCredEnv reports whether envPairs carries a resolved cred:// provider
// key injected by piauth (PI_CRED_KEY_*). These always go through the 0600
// remote env file.
func hasPiCredEnv(pairs []string) bool {
	for _, p := range pairs {
		if strings.HasPrefix(p, "PI_CRED_KEY_") {
			return true
		}
	}
	return false
}

// envPairsForSessionTmp 把 TMPDIR 指向当前落点的会话专属目录。
// ACP 会话不走 shim，envPairs 是唯一能覆盖执行端 buildEnvHome 写死 /tmp 的入口；
// 目录创建失败只记日志并退回默认环境，不阻塞建会话。
func (r *acpRunner) envPairsForSessionTmp(ctx context.Context, c *client.Client, h client.Health) []string {
	// Windows 原生 serve 已给本进程注入 BRIDGE_SESSION_TMP（目录已建好），
	// 不能再覆盖回共享的 sessions/tmp。
	if dir := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_TMP")); dir != "" {
		return sessiontmp.MergeEnv(r.envPairs, dir)
	}
	dir := sessiontmp.Dir(sessiontmp.Root(h))
	if dir == "" || !sessiontmp.Ensure(ctx, c, dir, r.logf) {
		return r.envPairs
	}
	return sessiontmp.MergeEnv(r.envPairs, dir)
}

// envExportScript 生成 `export K='V'; ...; exec "$@"` 的 POSIX sh 片段，
// 让远端只依赖一定存在的 /bin/sh，而不是可能缺失/不可执行的 env。
//
// 注入面（本文件唯一的未转义插值点，已修复）：变量名 K 是直接拼进脚本的
// （export 后不能加引号），旧代码只跳过空键，不校验——-set/-env 键名若含
// `;`、`$()`、空格等 shell 元字符就会注入。现 K 必须过 envNameRe 白名单
// （^[A-Za-z_][A-Za-z0-9_]*$），非法键直接报错失败，不静默跳过（静默丢
// 变量会让远端 adapter 在缺配置的情况下继续跑）。值 V 一律经 shSingleQuote
// 转义。K 的来源是 -env 键名与 -set K=V（均出自 codeg custom-agent spec，
// 运维可控），以及 BRIDGE_TRACE_ID/BRIDGE_TASK_ID（常量键）；settings.json
// 与 0600 env 文件的键在读入时已校验过（loadSettingsEnv/loadEnvFile）。
// 调用方禁止把未经白名单校验的键拼进这里。
func envExportScript(envPairs []string) (string, error) {
	var b strings.Builder
	for _, kv := range envPairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !envNameRe.MatchString(k) {
			return "", fmt.Errorf("非法环境变量名: %q", k)
		}
		b.WriteString("export ")
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(shSingleQuote(v))
		b.WriteString("; ")
	}
	b.WriteString(`exec "$@"`)
	return b.String(), nil
}

// envFileTrace 把 trace 收敛成可安全拼进远端文件名的片段：只留
// [A-Za-z0-9._-]，其余字符折成 '-'；结果为空/"."/".." 时回退到随机 id。
// trace 来自 -trace flag（运维可控，默认是 8 位 hex）；不收敛时含 "/"
// 的 trace 会让 PutFile 的 tar 名穿越出 /tmp/.acp-env（远端解包虽有
// ".." 拦截，仍不在此赌第二道防线）。
func envFileTrace(trace string) string {
	var b strings.Builder
	for _, r := range trace {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	s := b.String()
	if s == "" || s == "." || s == ".." {
		return preflight.NewTraceID()
	}
	return s
}

// shSingleQuote 把值安全地放进 POSIX sh 的单引号里（' -> '\”）。
// 凡是拼进 `sh -c` 脚本的值都须过它；禁止直接拼原始值。
func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cleanupEnvFile 在会话没有走到子 shell 清理时兜底删除 env 文件。
//
// 注入面：脚本是常量 `rm -f -- "$1"`，path 只以 $1 位置参数传入；
// "--" 防止以 "-" 开头的路径被当成选项。
func cleanupEnvFile(c *client.Client, path string) {
	if path == "" || c == nil {
		return
	}
	if remotepath.IsWindowsAbs(path) {
		removeWindowsFile(c.Exec, path)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = c.Exec(ctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", `rm -f -- "$1"`, "cleanup", path},
		Cwd:  "/tmp", TimeoutS: 8,
	}, nil)
}

// runLocalFallback 把输入从第 0 字节交给本地 adapter。只有远端没有产生任何
// 输出时调用方才会走到这里（sessionclient.Result.Fallback）。
func runLocalFallback(localAdapter, localCwd string, adapterArgs, envPairs []string,
	in *sessionclient.Input, trace string) int {
	rw := tasklog.NewRedactingWriter(os.Stderr)
	code := runLocalFallbackTo(localAdapter, localCwd, adapterArgs, envPairs, in, trace, rw)
	_ = rw.Flush()
	return code
}

// runLocalFallbackCaptured 是 runner 用的版本：stderr 同时进入统一脱敏 sink
// （os.Stderr + errTail），退出码非 0 时 endAttempt 据此写 error_code。
func (r *acpRunner) runLocalFallbackCaptured() int {
	capTail := tasklog.NewTail(4096)
	capRed := tasklog.NewRedactingWriter(capTail)
	sink := r.stderrSink()
	code := runLocalFallbackTo(r.f.localAdapter, r.cfg.localCwd, r.f.adapterArgs,
		piauth.MergeEnvPairs(r.envPairs, r.piCredEnv),
		r.in, r.cfg.trace, io.MultiWriter(sink, capRed))
	r.flushStderr()
	_ = capRed.Flush()
	r.mergeStderrTail(capTail.String())
	return code
}

func runLocalFallbackTo(localAdapter, localCwd string, adapterArgs, envPairs []string,
	in *sessionclient.Input, trace string, stderr io.Writer) int {
	if stderr == nil {
		stderr = io.Discard
	}
	if in == nil {
		in = sessionclient.NewInput(8 << 20)
		go in.Feed(os.Stdin)
	}
	cmd := exec.Command(localAdapter, adapterArgs...)
	cmd.Dir = localCwd
	cmd.Env = append(os.Environ(), envPairs...)
	cmd.Stdout, cmd.Stderr = os.Stdout, stderr
	// adapter 的本进程就是 codeg 的 ACP 端。本地回退子进程如果继承了 stdout，
	// acp-remote 被 kill 后它会继续持有 codeg 的管道，导致 acp-conn 僵尸线程。
	// Pdeathsig 保证父进程一死子进程就被内核回收。
	cmd.SysProcAttr = procutil.ChildSysProcAttr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		fmt.Fprintf(stderr, "acp-remote: 本地回退 stdin: %v (trace=%s)\n", err, trace)
		return 1
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "acp-remote: 本地回退启动 %s: %v (trace=%s)\n", localAdapter, err, trace)
		return 1
	}
	procutil.AttachJob(cmd)
	go func() {
		_ = in.CopyFrom(0, stdin)
		_ = stdin.Close()
	}()
	err = cmd.Wait()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	fmt.Fprintf(stderr, "acp-remote: 本地回退失败: %v (trace=%s)\n", err, trace)
	return 1
}

func envValue(pairs []string, key string) string {
	val := ""
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if ok && k == key {
			val = v
		}
	}
	return val
}
