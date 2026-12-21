package sched

// codeg 本地 HTTP API 的最小客户端。
//
// 用途只有一个：把“adapter 已被杀、但 codeg 的 acp-conn 线程仍挂着”的连接
// 通过官方 /api/acp_disconnect 主动断掉。codeg 没有提供 kill 线程的接口，
// 但实测 acp_disconnect 能立刻结束对应的 acp-conn 线程并移出连接表。
//
// 认证信息直接从 codeg-server 的 /proc/<pid>/environ 读取：
//   - 同一个 uid 的进程即可读；
//   - 不需要把 token 再复制到 bridge 配置里；
//   - 读不到就 fail-closed，不做任何断连。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// CodegConnection 是 /api/acp_list_connections 的一项。
type CodegConnection struct {
	ID        string `json:"id"`
	AgentType string `json:"agent_type"`
	Status    string `json:"status"`
	// WaitingToken 由 codeg 标记：连接在等模型/令牌配额，不是死进程，
	// 僵尸回收必须豁免，避免把正常的等待误当残留断开。
	WaitingToken bool `json:"waiting_token,omitempty"`
	// WaitPhase 可选：waiting_token | waiting_exec | executing。空时按 Status
	// 前缀/值兜底分类，旧执行端字段缺失保持原有判定。
	WaitPhase string `json:"wait_phase,omitempty"`
}

// CodegSessionSnapshot 是 /api/acp_get_session_snapshot 的最小子集：
// 只要“这条连接是否挂了会话、有没有消耗过 token”。
type CodegSessionSnapshot struct {
	ConversationID *int64 `json:"conversation_id"`
	Usage          struct {
		Used int64 `json:"used"`
	} `json:"usage"`
}

// CodegConnectionAPI 让单测可以注入假的 codeg API。
type CodegConnectionAPI interface {
	ListConnections(ctx context.Context) ([]CodegConnection, error)
	DisconnectConnection(ctx context.Context, connectionID string) error
	GetSessionSnapshot(ctx context.Context, connectionID string) (*CodegSessionSnapshot, error)
}

// CodegHTTPAPI 是 codeg-server 本地 API 的 HTTP 实现。
type CodegHTTPAPI struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

// DiscoverCodegAPI 从 codeg-server 的进程环境读取 token 与监听端口。
//
// CODEG_HOST 常见为 0.0.0.0；此时从本机回环调用，避免把 API 暴露到外网。
func DiscoverCodegAPI(procRoot string, codegPID int) (*CodegHTTPAPI, error) {
	if codegPID <= 0 {
		return nil, fmt.Errorf("invalid codeg pid %d", codegPID)
	}
	env, err := reapEnvironAt(procRoot, codegPID)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(env["CODEG_TOKEN"])
	if token == "" {
		return nil, fmt.Errorf("CODEG_TOKEN not found in codeg pid %d", codegPID)
	}
	port := strings.TrimSpace(env["CODEG_PORT"])
	if port == "" {
		port = "3080"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, fmt.Errorf("invalid CODEG_PORT %q: %w", port, err)
	}
	host := strings.TrimSpace(env["CODEG_HOST"])
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return &CodegHTTPAPI{
		BaseURL: "http://" + net.JoinHostPort(host, port),
		Token:   token,
		Client:  &http.Client{Timeout: 8 * time.Second},
	}, nil
}

func reapEnvironAt(procRoot string, pid int) (map[string]string, error) {
	p := filepath.Join(procRoot, strconv.Itoa(pid), "environ")
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read codeg environ %s: %w", p, err)
	}
	out := map[string]string{}
	for _, kv := range strings.Split(string(raw), "\x00") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		out[k] = v
	}
	return out, nil
}

func (c *CodegHTTPAPI) endpoint(path string) string {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = "http://127.0.0.1:3080"
	}
	return base + "/api/" + strings.TrimLeft(path, "/")
}

func (c *CodegHTTPAPI) post(ctx context.Context, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal codeg request %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(path), bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("new codeg request %s: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("codeg api %s: %w", path, err)
	}
	defer resp.Body.Close()
	const maxResponse = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return fmt.Errorf("read codeg api %s: %w", path, err)
	}
	if len(data) > maxResponse {
		return fmt.Errorf("codeg api %s: response too large", path)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("codeg api %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 || string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode codeg api %s: %w", path, err)
	}
	return nil
}

// ListConnections 返回 codeg 当前内存里的 ACP 连接。
func (c *CodegHTTPAPI) ListConnections(ctx context.Context) ([]CodegConnection, error) {
	var out []CodegConnection
	if err := c.post(ctx, "acp_list_connections", struct{}{}, &out); err != nil {
		return nil, fmt.Errorf("list codeg connections: %w", err)
	}
	if out == nil {
		return nil, fmt.Errorf("list codeg connections: expected JSON array, not an empty or null response")
	}
	return out, nil
}

// GetSessionSnapshot 返回一条连接的会话快照（conversation/usage）。
func (c *CodegHTTPAPI) GetSessionSnapshot(ctx context.Context, connectionID string) (*CodegSessionSnapshot, error) {
	var out CodegSessionSnapshot
	if err := c.post(ctx, "acp_get_session_snapshot", map[string]string{"connectionId": connectionID}, &out); err != nil {
		return nil, fmt.Errorf("get session snapshot %s: %w", connectionID, err)
	}
	return &out, nil
}

// DisconnectConnection 关闭一条连接。连接已经不存在时视为成功（幂等）。
func (c *CodegHTTPAPI) DisconnectConnection(ctx context.Context, connectionID string) error {
	err := c.post(ctx, "acp_disconnect", map[string]string{"connectionId": connectionID}, nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "connection not found") {
		return nil
	}
	if err != nil {
		return fmt.Errorf("disconnect codeg connection %s: %w", connectionID, err)
	}
	return nil
}

// CodegConversationSummary 是 /api/list_all_conversations 返回的会话行字段子集。
// 字段名按 codeg-server 的 serde 序列化（snake_case；时间为 RFC3339）。
type CodegConversationSummary struct {
	ID         int64     `json:"id"`
	FolderID   int       `json:"folder_id"`
	Title      string    `json:"title"`
	AgentType  string    `json:"agent_type"`
	Status     string    `json:"status"`
	GitBranch  string    `json:"git_branch"`
	ExternalID string    `json:"external_id"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ListAllConversations 列出 codeg 会话摘要。status 非空时由服务端按状态过滤；
// 返回 null/非数组时按失败处理（fail-closed，避免把"读坏"当成"零僵尸"）。
func (c *CodegHTTPAPI) ListAllConversations(ctx context.Context, status string) ([]CodegConversationSummary, error) {
	body := map[string]any{"includeChildren": true}
	if strings.TrimSpace(status) != "" {
		body["status"] = status
	}
	var out []CodegConversationSummary
	if err := c.post(ctx, "list_all_conversations", body, &out); err != nil {
		return nil, fmt.Errorf("list codeg conversations: %w", err)
	}
	if out == nil {
		return nil, fmt.Errorf("list codeg conversations: expected JSON array, not an empty or null response")
	}
	return out, nil
}

// UpdateConversationStatus 通过 codeg 官方端点修改会话状态。
// 僵尸收口只用它把 in_progress 置为 cancelled，绝不直接改 SQLite。
func (c *CodegHTTPAPI) UpdateConversationStatus(ctx context.Context, conversationID int64, status string) error {
	status = strings.TrimSpace(status)
	if status == "" {
		return fmt.Errorf("update conversation status %d: empty status", conversationID)
	}
	body := map[string]any{"conversationId": conversationID, "status": status}
	if err := c.post(ctx, "update_conversation_status", body, nil); err != nil {
		return fmt.Errorf("update conversation %d status to %s: %w", conversationID, status, err)
	}
	return nil
}
