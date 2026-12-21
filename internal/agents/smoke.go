package agents

// 冒烟测试：起一个真实的 ACP stdio 会话，派一个只读任务，transcript 里
// 必须同时看到 tool_call 和正常的 prompt 结束（stopReason），才算通过。
//
// 这是「真实读文件任务」的最小实现：驱动定义 SmokeTest 文案，这里负责
// 走 ACP：initialize → session/new → session/prompt，边读 ndjson 边判断。
// 注意 CodeBuddy 的 ACP 结束信号是 session/prompt 请求的响应（带 stopReason），
// 不是单独的 turn_end 通知；通知里只有各种 session/update。
//
// 本冒烟直接跑「本地已安装的 adapter 二进制」（不是经 acp-remote 的远端链路）：
// P0 验收要求能验证驱动 + 认证 + ACP 通路；远端两端的真实链路冒烟由通用层的
// smoke 步骤在注册后执行（见 CreateOptions.SmokeRunner 接线点）。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SmokeResult 是一次冒烟的结构化结果（给 dash/状态页展示）。
type SmokeResult struct {
	OK         bool   `json:"ok"`
	ToolCalls  int    `json:"tool_calls"`
	TurnEnded  bool   `json:"turn_ended"`
	StopReason string `json:"stop_reason,omitempty"`
	Assistant  string `json:"assistant,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// SmokeOptions 控制冒烟的执行。
type SmokeOptions struct {
	// Bin 是本地已安装的 adapter 可执行文件。
	Bin string
	// Args 是启动 ACP 的参数（驱动的 ACPArgs）。
	Args []string
	// Env 是附加环境变量（认证 key / baseURL 等）。
	Env map[string]string
	// Prompt 是冒烟任务文本（驱动 SmokeTest）。
	Prompt string
	// Authenticate 非空时，在 initialize 之后调用 ACP authenticate(methodId)。
	// codex-acp 走 "api-key"（配合 CODEX_API_KEY）；CodeBuddy 留空。
	Authenticate string
	// Cwd 是会话工作目录（放一个已知内容的探针文件）。
	Cwd string
	// ExpectModel / ExpectProvider 非空时，断言 session/new 返回的模型列表
	// 含目标 model id / provider（适用于 pi/opencode/qoder/antigravity 等能
	// 在 session/new 里看到模型列表的 agent）。
	ExpectModel    string
	ExpectProvider string
	// Timeout 是整体超时（默认 3 分钟）。
	Timeout time.Duration
	// Logf 接收进度（可为 nil）。
	Logf func(format string, args ...any)
}

func (o SmokeOptions) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

// smokeProbeToken 是冒烟探针文件里的固定 token，用来判断模型真读到了文件。
const smokeProbeToken = "bridge-smoke-token-7f3a9"

// RunSmoke 走一遍 ACP 冒烟，返回结构化结果。OK=false 时 Error 一定有内容。
func RunSmoke(ctx context.Context, opts SmokeOptions) SmokeResult {
	start := time.Now()
	res := SmokeResult{}
	finish := func() SmokeResult {
		res.DurationMS = time.Since(start).Milliseconds()
		if !res.OK && res.Error == "" {
			res.Error = "冒烟未通过"
		}
		return res
	}

	if opts.Bin == "" {
		res.Error = "冒烟缺少可执行文件"
		return finish()
	}
	cwd := opts.Cwd
	if cwd == "" {
		var err error
		cwd, err = os.MkdirTemp("", "bridge-smoke-*")
		if err != nil {
			res.Error = "创建冒烟目录失败: " + err.Error()
			return finish()
		}
	}
	// 放一个探针文件，模型要读它并回报 token。
	probePath := filepath.Join(cwd, "bridge-smoke.txt")
	if err := os.WriteFile(probePath, []byte(smokeProbeToken+"\n"), 0o600); err != nil {
		res.Error = "写探针文件失败: " + err.Error()
		return finish()
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := append([]string{}, opts.Args...)
	cmd := exec.CommandContext(cctx, opts.Bin, args...)
	cmd.Dir = cwd
	env := os.Environ()
	for k, v := range opts.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		res.Error = "stdin pipe: " + err.Error()
		return finish()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		res.Error = "stdout pipe: " + err.Error()
		return finish()
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		res.Error = "启动 adapter 失败: " + err.Error()
		return finish()
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	prompt := opts.Prompt
	if prompt == "" {
		prompt = "Read the file bridge-smoke.txt in the working directory and reply with the exact token it contains, nothing else."
	}

	type acpMsg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Method  string          `json:"method,omitempty"`
		Params  json.RawMessage `json:"params,omitempty"`
		Result  json.RawMessage `json:"result,omitempty"`
		Error   json.RawMessage `json:"error,omitempty"`
	}

	send := func(v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(raw, '\n'))
		return err
	}

	// initialize
	if err := send(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": 1, "clientCapabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "bridge-smoke", "version": "1"},
		},
	}); err != nil {
		res.Error = "发送 initialize 失败: " + err.Error()
		return finish()
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)

	var sessionID string
	// id 分配：initialize 恒为 1；有 authenticate 时它为 2，session/new 顺延。
	authID := 0
	newID := 2
	if opts.Authenticate != "" {
		authID = 2
		newID = 3
	}
	promptID := newID + 1
	promptSent := false
	var assistant strings.Builder

	lineCh := make(chan string)
	errCh := make(chan error, 1)
	go func() {
		for sc.Scan() {
			lineCh <- sc.Text()
		}
		errCh <- sc.Err()
	}()

	for {
		select {
		case <-cctx.Done():
			res.Error = fmt.Sprintf("冒烟超时（%s）", timeout)
			if s := strings.TrimSpace(stderr.String()); s != "" {
				res.Error += "；stderr: " + tail(s, 300)
			}
			return finish()
		case err := <-errCh:
			if err != nil && err != io.EOF {
				res.Error = "读 stdout 失败: " + err.Error()
			} else if !res.TurnEnded {
				res.Error = "adapter 提前关闭 stdout"
			}
			if res.TurnEnded && res.ToolCalls > 0 {
				res.OK = true
			}
			return finish()
		case line := <-lineCh:
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var m acpMsg
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				continue // 非 JSON 行（adapter 的杂项输出）忽略
			}
			// 通知：统计 tool_call 与 assistant 文本。
			if m.Method == "session/update" {
				var p struct {
					Update struct {
						SessionUpdate string `json:"sessionUpdate"`
						Content       struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"content"`
					} `json:"update"`
				}
				if json.Unmarshal(m.Params, &p) == nil {
					switch p.Update.SessionUpdate {
					case "tool_call":
						res.ToolCalls++
						opts.logf("冒烟：见到 tool_call（#%d）", res.ToolCalls)
					case "agent_message_chunk":
						if p.Update.Content.Type == "text" {
							assistant.WriteString(p.Update.Content.Text)
						}
					}
				}
				continue
			}
			// 响应：按 id 分派。id 取决于是否插入 authenticate 步。
			if len(m.ID) > 0 && len(m.Result) > 0 {
				var idNum int
				if json.Unmarshal(m.ID, &idNum) != nil {
					continue
				}
				switch idNum {
				case 1: // initialize 完成 → authenticate（可选）或 session/new
					if authID > 0 {
						if err := send(map[string]any{
							"jsonrpc": "2.0", "id": authID, "method": "authenticate",
							"params": map[string]any{"methodId": opts.Authenticate},
						}); err != nil {
							res.Error = "发送 authenticate 失败: " + err.Error()
							return finish()
						}
					} else if err := send(map[string]any{
						"jsonrpc": "2.0", "id": newID, "method": "session/new",
						"params": map[string]any{"cwd": cwd, "mcpServers": []any{}},
					}); err != nil {
						res.Error = "发送 session/new 失败: " + err.Error()
						return finish()
					}
				case authID: // authenticate 完成 → session/new
					if err := send(map[string]any{
						"jsonrpc": "2.0", "id": newID, "method": "session/new",
						"params": map[string]any{"cwd": cwd, "mcpServers": []any{}},
					}); err != nil {
						res.Error = "发送 session/new 失败: " + err.Error()
						return finish()
					}
				case newID: // session/new 返回 sessionId → prompt
					var r struct {
						SessionID string `json:"sessionId"`
						Models    []struct {
							ModelID  string `json:"modelId"`
							ID       string `json:"id"`
							Name     string `json:"name"`
							Provider string `json:"provider"`
						} `json:"models"`
					}
					_ = json.Unmarshal(m.Result, &r)
					sessionID = r.SessionID
					if sessionID == "" {
						res.Error = "session/new 没返回 sessionId: " + tail(string(m.Result), 300)
						return finish()
					}
					if opts.ExpectModel != "" || opts.ExpectProvider != "" {
						if len(r.Models) == 0 {
							res.Error = fmt.Sprintf("session/new 未返回模型列表，无法断言 provider/model（期望 %s/%s）",
								opts.ExpectProvider, opts.ExpectModel)
							return finish()
						}
						var hay strings.Builder
						for _, mod := range r.Models {
							hay.WriteString(mod.ModelID + " " + mod.ID + " " + mod.Name + " " + mod.Provider + "\n")
						}
						list := hay.String()
						if opts.ExpectModel != "" && !strings.Contains(list, opts.ExpectModel) {
							res.Error = fmt.Sprintf("session/new 模型列表缺少 %q: %s", opts.ExpectModel, tail(list, 300))
							return finish()
						}
						if opts.ExpectProvider != "" && !strings.Contains(list, opts.ExpectProvider) {
							res.Error = fmt.Sprintf("session/new 模型列表缺少 provider %q: %s", opts.ExpectProvider, tail(list, 300))
							return finish()
						}
					}
					opts.logf("冒烟：session %s", sessionID)
					promptSent = true
					if err := send(map[string]any{
						"jsonrpc": "2.0", "id": promptID, "method": "session/prompt",
						"params": map[string]any{
							"sessionId": sessionID,
							"prompt":    []map[string]any{{"type": "text", "text": prompt}},
						},
					}); err != nil {
						res.Error = "发送 session/prompt 失败: " + err.Error()
						return finish()
					}
				case promptID: // prompt 结束 → 判定
					var r struct {
						StopReason string `json:"stopReason"`
					}
					_ = json.Unmarshal(m.Result, &r)
					res.StopReason = r.StopReason
					res.TurnEnded = true
					res.Assistant = strings.TrimSpace(assistant.String())
					if !promptSent {
						res.Error = "内部错误：prompt 未发送却收到响应"
						return finish()
					}
					if res.ToolCalls == 0 {
						res.Error = fmt.Sprintf("transcript 里没有 tool_call（模型未真正读文件）；stopReason=%q 回复=%q",
							r.StopReason, res.Assistant)
						return finish()
					}
					if !strings.Contains(res.Assistant, smokeProbeToken) {
						res.Error = fmt.Sprintf("模型未回报探针 token（可能没读到文件）；stopReason=%q 回复=%q",
							r.StopReason, res.Assistant)
						return finish()
					}
					res.OK = true
					return finish()
				}
			}
			// 错误响应：id 匹配时直接失败。
			if len(m.ID) > 0 && len(m.Error) > 0 {
				res.Error = "ACP 错误响应: " + tail(string(m.Error), 400)
				return finish()
			}
		}
	}
}
