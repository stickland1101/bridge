package sched

// codeg 自定义 agent 注册表的最小客户端。
//
// 背景：pi-remote / claude-remote 这类“把 ACP adapter 代理到执行端”的自定义
// agent 注册在 codeg.db 的 custom_agent 表里。codeg 只公开了三个相关端点：
//
//	POST /api/acp_list_custom_agents    列出注册项（含完整 spec）
//	POST /api/acp_save_custom_agent    {"params": <完整 spec body>} 新增/覆盖
//	POST /api/acp_delete_custom_agent  {"registryId": "<id>", "deleteTranscripts": false}
//
// save 是热生效的：save 之后新会话立刻可用，不需要重启 codeg-server 或
// 重建容器。因此 bridge 的 agent load / reconcile 只需要调这三个端点。
//
// 另外两个端点是“是否允许新建会话”的唯一开关：
//
//	POST /api/acp_list_agents             读取 agent 的 enabled/env
//	POST /api/acp_update_agent_preferences {agentType, env, enabled}
//
// 注意 update_agent_preferences 会把整个 env 一起覆盖，所以必须先 list 拿到
// 当前 env 再原样写回，否则会把已有配置清空。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CodegCustomAgent 是 /api/acp_list_custom_agents 的一项。
type CodegCustomAgent struct {
	RegistryID       string          `json:"registryId"`
	AgentType        string          `json:"agentType"`
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	Version          string          `json:"version"`
	DistributionKind string          `json:"distributionKind"`
	Spec             json.RawMessage `json:"spec"`
	Source           string          `json:"source"`
	SupportsMcp      bool            `json:"supportsMcp"`
	Launchable       bool            `json:"launchable"`
}

// CodegAgent 是 /api/acp_list_agents 的一项（只取本文件用到的字段）。
type CodegAgent struct {
	AgentType        string            `json:"agent_type"`
	RegistryID       string            `json:"registry_id"`
	Name             string            `json:"name"`
	Enabled          bool              `json:"enabled"`
	Env              map[string]string `json:"env"`
	InstalledVersion *string           `json:"installed_version"`
}

// CustomAgentSpecInfo 是 spec 里与“是否一致”相关的部分。
type CustomAgentSpecInfo struct {
	Platform string
	Archive  string
	Cmd      string
	SHA256   string
	Args     []string
	Env      map[string]string
	Adapter  string
}

// SameRuntime 判断两个 spec 的执行参数是否一致。
//
// 只比 args 与 sha256：这正是设计文档里 reconcile 的判据。env 里含密钥，
// 且 codeg 可能对同一份 spec 做规范化，用 env 比较会制造无意义的重写。
func (s CustomAgentSpecInfo) SameRuntime(other CustomAgentSpecInfo) bool {
	if s.SHA256 != other.SHA256 {
		return false
	}
	if len(s.Args) != len(other.Args) {
		return false
	}
	for i := range s.Args {
		if s.Args[i] != other.Args[i] {
			return false
		}
	}
	return true
}

// SummarizeCustomAgentSpec 从原始 spec 里提取平台相关的运行参数。
//
// 两种输入形状都要支持：
//   - spec 文件：{"registryId":..., "spec":{"binary":{...}}}（完整 body）
//   - 注册表项：{"binary":{...}}（codeg 只回内层 spec）
func SummarizeCustomAgentSpec(raw []byte) (CustomAgentSpecInfo, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return CustomAgentSpecInfo{}, fmt.Errorf("spec 为空")
	}
	type binaryPlatform struct {
		Archive string            `json:"archive"`
		Cmd     string            `json:"cmd"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
		SHA256  string            `json:"sha256"`
	}
	var doc struct {
		Spec   json.RawMessage           `json:"spec"`
		Binary map[string]binaryPlatform `json:"binary"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return CustomAgentSpecInfo{}, fmt.Errorf("解析 spec: %w", err)
	}
	bin := doc.Binary
	if len(bin) == 0 && len(doc.Spec) > 0 {
		var inner struct {
			Binary map[string]binaryPlatform `json:"binary"`
		}
		if err := json.Unmarshal(doc.Spec, &inner); err != nil {
			return CustomAgentSpecInfo{}, fmt.Errorf("解析 spec.spec: %w", err)
		}
		bin = inner.Binary
	}
	if len(bin) == 0 {
		return CustomAgentSpecInfo{}, fmt.Errorf("spec 里没有 binary 段")
	}
	platform := preferredPlatformOf(bin)
	b := bin[platform]
	return CustomAgentSpecInfo{
		Platform: platform,
		Archive:  b.Archive,
		Cmd:      b.Cmd,
		SHA256:   b.SHA256,
		Args:     append([]string(nil), b.Args...),
		Env:      b.Env,
		Adapter:  adapterFromArgs(b.Args),
	}, nil
}

// preferredPlatformOf 选当前平台的键；没有就按字典序取第一个，保证结果稳定。
func preferredPlatformOf[T any](bin map[string]T) string {
	if len(bin) == 1 {
		for k := range bin {
			return k
		}
	}
	want := runtime.GOOS + "-" + runtime.GOARCH
	if _, ok := bin[want]; ok {
		return want
	}
	// Go 的 GOARCH 用 amd64/arm64，spec 里写的是 x86_64/aarch64。
	alt := runtime.GOOS + "-" + map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if _, ok := bin[alt]; ok {
		return alt
	}
	keys := make([]string, 0, len(bin))
	for k := range bin {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys[0]
}

// adapterFromArgs 取 -adapter 的值：远端产物检查就查这个路径。
func adapterFromArgs(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-adapter" {
			return args[i+1]
		}
	}
	return ""
}

// ListCustomAgents 返回 codeg 当前注册的全部自定义 agent。
func (c *CodegHTTPAPI) ListCustomAgents(ctx context.Context) ([]CodegCustomAgent, error) {
	var out []CodegCustomAgent
	if err := c.post(ctx, "acp_list_custom_agents", struct{}{}, &out); err != nil {
		return nil, fmt.Errorf("list codeg custom agents: %w", err)
	}
	return out, nil
}

// SaveCustomAgent 注册或覆盖一个自定义 agent。raw 是完整的 spec body
// （即 custom-agent-<id>.json 的内容）。
func (c *CodegHTTPAPI) SaveCustomAgent(ctx context.Context, raw json.RawMessage) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return fmt.Errorf("save codeg custom agent: 空 spec")
	}
	body := struct {
		Params json.RawMessage `json:"params"`
	}{Params: raw}
	if err := c.post(ctx, "acp_save_custom_agent", body, nil); err != nil {
		return fmt.Errorf("save codeg custom agent: %w", err)
	}
	return nil
}

// DeleteCustomAgent 注销一个自定义 agent。删除不存在的 id 视为成功（幂等），
// 这样重复 unload 与 reconcile 的兜底逻辑都能直接调用。
func (c *CodegHTTPAPI) DeleteCustomAgent(ctx context.Context, registryID string) error {
	body := map[string]any{"registryId": registryID, "deleteTranscripts": false}
	err := c.post(ctx, "acp_delete_custom_agent", body, nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "custom agent not found") {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete codeg custom agent %s: %w", registryID, err)
	}
	return nil
}

// ListAgents 返回 codeg 全部 agent（内置 + 自定义）的开关与环境变量。
func (c *CodegHTTPAPI) ListAgents(ctx context.Context) ([]CodegAgent, error) {
	var out []CodegAgent
	if err := c.post(ctx, "acp_list_agents", struct{}{}, &out); err != nil {
		return nil, fmt.Errorf("list codeg agents: %w", err)
	}
	return out, nil
}

// SetAgentEnabled 打开/关闭一个 agent 的“允许新建会话”。env 原样写回，
// 避免把已有配置清空。agent 未注册时直接报错，不制造悬空的 agent_setting 行。
func (c *CodegHTTPAPI) SetAgentEnabled(ctx context.Context, agentType string, enabled bool) error {
	agents, err := c.ListAgents(ctx)
	if err != nil {
		return err
	}
	var env map[string]string
	found := false
	for _, a := range agents {
		if a.AgentType == agentType {
			found = true
			env = a.Env
			break
		}
	}
	if !found {
		return fmt.Errorf("agent %s 未在 codeg 中注册", agentType)
	}
	if env == nil {
		env = map[string]string{}
	}
	body := map[string]any{"agentType": agentType, "env": env, "enabled": enabled}
	if err := c.post(ctx, "acp_update_agent_preferences", body, nil); err != nil {
		return fmt.Errorf("set codeg agent %s enabled=%v: %w", agentType, enabled, err)
	}
	return nil
}

// AgentTypeForRegistry 把 registry id 转成 codeg 里的 agent_type。
func AgentTypeForRegistry(registryID string) string {
	registryID = strings.TrimSpace(registryID)
	if strings.HasPrefix(registryID, "custom:") {
		return registryID
	}
	return "custom:" + registryID
}

// ConnectionMatchesAgent 判断一条连接是否属于某个自定义 agent。
func ConnectionMatchesAgent(conn CodegConnection, registryID string) bool {
	agentType := AgentTypeForRegistry(registryID)
	if conn.AgentType == agentType {
		return true
	}
	// 兼容 codeg 早期只回 agent_type 前缀或直接回 registry id 的情况。
	return conn.AgentType == registryID || strings.HasSuffix(conn.AgentType, ":"+registryID)
}

// LoadCodegToken 依次从环境变量、<home>/codeg/.env 读取 CODEG_TOKEN。
func LoadCodegToken(home string) (string, error) {
	if t := strings.TrimSpace(os.Getenv("CODEG_TOKEN")); t != "" {
		return t, nil
	}
	for _, p := range []string{
		filepath.Join(home, "codeg", ".env"),
		"/home/collin/codeg/.env",
	} {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "CODEG_TOKEN=") {
				continue
			}
			if v := strings.Trim(strings.TrimPrefix(line, "CODEG_TOKEN="), `"'`); v != "" {
				return v, nil
			}
		}
	}
	return "", fmt.Errorf("未找到 CODEG_TOKEN（环境变量与 %s 均不可用）", filepath.Join(home, "codeg", ".env"))
}

// NewCodegAPI 构造指向本机 codeg-server 的客户端。
//
// 端口默认 3080：save/delete 只在 3080 的路由表里存在（:44313 会 404）。
func NewCodegAPI(home string) (*CodegHTTPAPI, error) {
	token, err := LoadCodegToken(home)
	if err != nil {
		return nil, err
	}
	port := strings.TrimSpace(os.Getenv("CODEG_PORT"))
	if port == "" {
		port = "3080"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, fmt.Errorf("invalid CODEG_PORT %q: %w", port, err)
	}
	host := strings.TrimSpace(os.Getenv("CODEG_HOST"))
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return &CodegHTTPAPI{
		BaseURL: "http://" + net.JoinHostPort(host, port),
		Token:   token,
		Client:  &http.Client{Timeout: 20 * time.Second},
	}, nil
}
