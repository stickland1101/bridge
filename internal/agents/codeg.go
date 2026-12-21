package agents

// codeg 本地 HTTP API 的最小客户端：只做 custom agent 的 save / list / delete。
//
// 认证信息从 codeg-server 的 /proc/<pid>/environ 读取（同 uid 即可读），
// 与 internal/sched 的 DiscoverCodegAPI 同一思路；这里自包含了 custom agent
// 相关端点，避免与别的模块耦合。
//
// Registrar 抽成接口，是为了 create 流水线的注册步骤可以用假 codeg 做单测，
// 不必碰真实 codeg-server（红线：注册测试只用一次性 TEST- 注册号）。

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

// CustomAgent 是 acp_list_custom_agents 的一项（仅取用到的字段）。
type CustomAgent struct {
	RegistryID string `json:"registryId"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	Spec       struct {
		Binary map[string]struct {
			Args   []string `json:"args"`
			SHA256 string   `json:"sha256"`
		} `json:"binary"`
	} `json:"spec"`
}

// Registrar 是 create 流水线依赖的注册后端。
type Registrar interface {
	SaveCustomAgent(ctx context.Context, spec Spec) error
	ListCustomAgents(ctx context.Context) ([]CustomAgent, error)
	DeleteCustomAgent(ctx context.Context, registryID string) error
}

// CodegRegistrar 是 codeg-server 本地 API 的实现。
type CodegRegistrar struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

// DiscoverCodeg 扫描 /proc 找 codeg-server，读出它的 token 与监听端口。
// 找不到或读不到 token 都失败——绝不回退到“无认证调用”。
func DiscoverCodeg(procRoot string) (*CodegRegistrar, error) {
	if procRoot == "" {
		procRoot = "/proc"
	}
	pid, err := findCodegPID(procRoot)
	if err != nil {
		return nil, err
	}
	env, err := procEnviron(procRoot, pid)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(env["CODEG_TOKEN"])
	if token == "" {
		return nil, fmt.Errorf("codeg-server(pid %d) 环境里没有 CODEG_TOKEN", pid)
	}
	port := strings.TrimSpace(env["CODEG_PORT"])
	if port == "" {
		port = "3080"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, fmt.Errorf("非法 CODEG_PORT %q", port)
	}
	host := strings.TrimSpace(env["CODEG_HOST"])
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return &CodegRegistrar{
		BaseURL: "http://" + net.JoinHostPort(host, port),
		Token:   token,
		Client:  &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// findCodegPID 在 /proc 里找一个 cmdline 含 codeg-server 的进程。
func findCodegPID(procRoot string) (int, error) {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return 0, fmt.Errorf("读 %s: %w", procRoot, err)
	}
	// 优先 PPID=1 的根进程（supervisor），否则取最老的一个。
	best, bestPPID := 0, -1
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		argv, err := procArgv(procRoot, pid)
		if err != nil || len(argv) == 0 {
			continue
		}
		if filepath.Base(argv[0]) != "codeg-server" {
			continue
		}
		if best == 0 {
			best, bestPPID = pid, procPPID(procRoot, pid)
			continue
		}
		if ppid := procPPID(procRoot, pid); ppid == 1 && bestPPID != 1 {
			best, bestPPID = pid, ppid
		}
	}
	if best == 0 {
		return 0, fmt.Errorf("未找到 codeg-server 进程")
	}
	return best, nil
}

func procArgv(procRoot string, pid int) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range strings.Split(string(raw), "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

func procEnviron(procRoot string, pid int) (map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "environ"))
	if err != nil {
		return nil, fmt.Errorf("读 codeg environ: %w", err)
	}
	out := map[string]string{}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out, nil
}

func procPPID(procRoot string, pid int) int {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return -1
	}
	// stat: pid (comm) state ppid ...；comm 可能含空格/括号，取最后一个 ')' 之后。
	s := string(raw)
	if i := strings.LastIndexByte(s, ')'); i >= 0 && i+2 < len(s) {
		fields := strings.Fields(s[i+2:])
		if len(fields) >= 2 {
			if ppid, err := strconv.Atoi(fields[1]); err == nil {
				return ppid
			}
		}
	}
	return -1
}

func (c *CodegRegistrar) endpoint(path string) string {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = "http://127.0.0.1:3080"
	}
	return base + "/api/" + strings.TrimLeft(path, "/")
}

func (c *CodegRegistrar) post(ctx context.Context, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(path), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("codeg %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("codeg %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 || string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

// SaveCustomAgent 保存（注册/热更新）一个 custom agent。
// body 形状为 {"params": <spec>}，与 codeg 官方 API 一致。
func (c *CodegRegistrar) SaveCustomAgent(ctx context.Context, spec Spec) error {
	return c.post(ctx, "acp_save_custom_agent", map[string]any{"params": spec}, nil)
}

// ListCustomAgents 列出已注册的 custom agent。
func (c *CodegRegistrar) ListCustomAgents(ctx context.Context) ([]CustomAgent, error) {
	var out []CustomAgent
	if err := c.post(ctx, "acp_list_custom_agents", struct{}{}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteCustomAgent 注销一个 custom agent（registryId 是 camelCase）。
func (c *CodegRegistrar) DeleteCustomAgent(ctx context.Context, registryID string) error {
	err := c.post(ctx, "acp_delete_custom_agent", map[string]any{"registryId": registryID}, nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "not found") {
		return nil // 幂等：已不存在视为成功
	}
	return err
}
