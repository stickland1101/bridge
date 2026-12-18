package main

import (
	"encoding/json"
	"fmt"

	"github.com/stickland1101/bridge/internal/sessionclient"
)

func (r *acpRunner) notePromptRequest(line []byte) {
	if method, id := parseDeferTarget(line); method == "session/prompt" {
		r.promptMu.Lock()
		r.pendingPrompt, r.pendingPromptSID = id, parseSessionSID(line)
		r.promptMu.Unlock()
	}
}

func (r *acpRunner) notePromptResponse(line []byte) {
	var msg struct {
		Method string          `json:"method"`
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(line, &msg) != nil || msg.Method != "" || (msg.Result == nil && msg.Error == nil) {
		return
	}
	r.promptMu.Lock()
	if string(msg.ID) == string(r.pendingPrompt) {
		r.pendingPrompt, r.pendingPromptSID = nil, ""
	}
	r.promptMu.Unlock()
}

func (r *acpRunner) surfaceFatal(code, backend, detail string) {
	r.surfaceFatalRecoverable(code, backend, detail, false)
}

// surfaceFatalRecoverable 与 surfaceFatal 相同，但额外在 error 帧的 data 里
// 标注 recoverable / stop_reason（FI-FIX-20261206 缺陷 3）。
//
// 为什么要这个：真实故障注入里，耗尽最终被下游读成 turn_end
// stopReason=auth_required（251575ms），与真的鉴权失败完全无法区分，监督层
// 于是把可恢复的迁移耗尽当成永久失败处理。bridge 不伪造下游的 turn_end，
// 但必须把「这是可恢复类」结构化地带出去：
//   - error.data.error_code：原 code（旧判读不变）；
//   - error.data.recoverable：true/false；
//   - error.data.stop_reason：migration_exhausted_recoverable 等可判读值。
//
// 文字保留原 code（旧日志 grep 不变）。
func (r *acpRunner) surfaceFatalRecoverable(code, backend, detail string, recoverable bool) {
	stopReason := ""
	if recoverable {
		if code == "" {
			code = "remote_session_failed"
		}
		stopReason = code + "_recoverable"
	}
	r.surfaceFatalFrame(code, backend, detail, recoverable, stopReason)
}

// surfaceFatalExhausted 只用于迁移预算真正耗尽：可恢复标记不再出现，
// 终局带结构化 code + *_blocked stop_reason，避免被下游归成 auth_required。
func (r *acpRunner) surfaceFatalExhausted(code, backend, detail string, recoverable bool) {
	if code == "" {
		code = "no_alternative_lease"
	}
	stopReason := code + "_blocked"
	if recoverable {
		stopReason = code + "_recoverable"
	}
	r.surfaceFatalFrame(code, backend, detail, recoverable, stopReason)
}

func (r *acpRunner) surfaceFatalFrame(code, backend, detail string, recoverable bool, stopReason string) {
	if code == "" {
		code = "remote_session_failed"
	}
	text := redactSecrets(fmt.Sprintf("会话中断 (error_code=%s backend=%s trace=%s): %s", code, backend, r.cfg.trace, detail))
	r.promptMu.Lock()
	id, sid := r.pendingPrompt, r.pendingPromptSID
	r.pendingPrompt, r.pendingPromptSID = nil, ""
	r.promptMu.Unlock()
	if sid == "" {
		sid = r.currentSID()
	}
	if sid != "" {
		r.writeUpstream(sessionclient.AgentMessageChunk(sid, text))
	}
	data := map[string]any{
		"error_code":  code,
		"recoverable": recoverable,
	}
	if stopReason != "" {
		data["stop_reason"] = stopReason
	}
	errorFrame := func(reqID json.RawMessage) {
		frame, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": reqID,
			"error": map[string]any{"code": -32000, "message": text, "data": data},
		})
		r.writeUpstream(frame)
	}
	if len(id) > 0 {
		errorFrame(id)
		return
	}
	// 握手完成前终局（spawn 阶段失败，还没有 prompt、没有 sid）：把冷启动
	// 窗口里未被应答的 initialize/session/new 等请求逐条回显式错误。
	// 不回的话进程退出只剩 EOF，codeg 的 /acp_connect 记成无原因的
	// cancelled 空壳（2026-12-15 lane spawn 事故）。已本地应答或已被
	// adapter 应答的 id 由 drainPendingForFatal 排除，不会双应答。
	if r.cold != nil {
		for _, pid := range r.cold.drainPendingForFatal() {
			errorFrame(json.RawMessage(pid))
		}
	}
}
