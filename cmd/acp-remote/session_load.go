package main

// HIB-WAKE-FIX：session/load 的唤醒门。
//
// 挂起唤醒的失败是“静默降级”：codeg 发 session/load，远端 adapter 却拿不到
// 挂起前的 Pi 会话文件，于是新起一个空会话；ACP 应答看起来成功，external_id
// 和 transcript 却已经换了。这里在把 session/load 转发给 adapter 之前做两件事：
//
//  1. 如果本次进程没有真正 attach 回旧执行端会话（resumeAttached=false），
//     先把控制面的 Pi 会话文件同步到执行端 sessions 根下。Pi 的 session/load
//     只有在文件存在且 header id 与 sessionId 一致时才会恢复上下文；只把
//     进程拉起来（thaw）不等于恢复记忆。
//  2. 推不动 / 控制面根本没有这条会话的文件时，回一条明确的 JSON-RPC 错误
//     并丢弃该行——绝不把“空会话新建成功”当作恢复成功继续转发。
//
// 真正 attach 成功（持久 ResumeToken 生效、Welcome.Resumed=true）时不需要
// 推文件：旧 adapter 进程还在，进程内上下文就是真相。此时只记日志放行。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
)

type sessionLoadParams struct {
	ID     json.RawMessage
	Method string
	SID    string
	Cwd    string
}

// parseSessionLoad 解析 session/load 请求。只认 params.sessionId（ACP 规范）
// 与兼容的 params.session_id；不是 session/load 时 ok=false。
func parseSessionLoad(raw []byte) (sessionLoadParams, bool) {
	var out sessionLoadParams
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return out, false
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params *struct {
			SessionID  string `json:"sessionId"`
			SessionID2 string `json:"session_id"`
			Cwd        string `json:"cwd"`
		} `json:"params"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil || msg.Method != "session/load" || msg.Params == nil {
		return out, false
	}
	out.ID, out.Method = msg.ID, msg.Method
	out.SID = strings.TrimSpace(msg.Params.SessionID)
	if out.SID == "" {
		out.SID = strings.TrimSpace(msg.Params.SessionID2)
	}
	out.Cwd = strings.TrimSpace(msg.Params.Cwd)
	return out, true
}

// resumeClientWait 是等待 activeClient 就位的最长时间。setupIO 在
// runTargets 之前启动输入泵，极早到达的 session/load 可能比 client 赋值
// 快几毫秒；等一小会儿比误报“执行端不可达”好。
var (
	resumeClientWait       = 30 * time.Second
	resumeAttachWait       = 8 * time.Second
	sessionLoadPushTimeout = 45 * time.Second
)

func (r *acpRunner) waitActiveClient(ctx context.Context) *client.Client {
	if c := r.activeClient.Load(); c != nil {
		return c
	}
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if c := r.activeClient.Load(); c != nil {
				return c
			}
		}
	}
}

// prepareSessionLoad 在 session/load 转发前保证上下文可恢复。
// drop=true 表示调用方必须丢弃该行；errText 是回给 codeg 的原因。
func (r *acpRunner) prepareSessionLoad(raw []byte) (drop bool, errText string) {
	p, ok := parseSessionLoad(raw)
	if !ok {
		return false, ""
	}
	if p.SID == "" {
		return true, "resume_unavailable: session/load 缺少 sessionId，拒绝创建新会话冒充恢复"
	}
	// 记下 codeg 要恢复的 external_id：随后 Welcome 下发的新执行端 token
	// 会以这个 sid 持久化，下一次唤醒才有机会走真正的 thaw。
	r.dispatchMu.Lock()
	if r.resumeSID == "" {
		r.resumeSID = p.SID
	}
	r.dispatchMu.Unlock()
	// 目前只有 Pi 的 session/load 依赖控制面会话文件；其它 adapter 的行为
	// 保持原样，避免把 Claude 的既有 resume 路径改坏。
	if r.cfg == nil || sched.Class(r.cfg.agent) != "pi" {
		return false, ""
	}
	if r.resumeAttached.Load() {
		r.logf("SESSION-LOAD-ATTACHED sid=%s（持久凭据已接回旧 adapter，跳过文件推送）", p.SID)
		return false, ""
	}
	// 有持久凭据时先让 thaw 落定：attach 成功则旧 adapter 本来就有会话文件，
	// 不必在唤醒关键路径上推整份 workspace；attach 失败/超时才走冷恢复。
	if r.resumeWillAttach.Load() {
		t := time.NewTimer(resumeAttachWait)
		select {
		case <-r.resumeSettled:
			t.Stop()
		case <-t.C:
		}
		if r.resumeAttached.Load() {
			r.logf("SESSION-LOAD-ATTACHED sid=%s（thaw 完成，跳过文件推送）", p.SID)
			return false, ""
		}
	}
	wctx, cancel := context.WithTimeout(context.Background(), resumeClientWait)
	c := r.waitActiveClient(wctx)
	cancel()
	if c == nil {
		return true, fmt.Sprintf("resume_unavailable: 执行端连接未就绪，无法恢复会话 %s", p.SID)
	}
	s := r.currentSyncer()
	if s == nil || s.sid != p.SID {
		s = r.startSessionSync(p.SID)
	}
	if s == nil {
		return true, fmt.Sprintf("resume_unavailable: 无法为会话 %s 建立会话文件同步器", p.SID)
	}
	remoteCwd := p.Cwd
	if remoteCwd == "" {
		remoteCwd = r.cfg.remoteCwd
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionLoadPushTimeout)
	defer cancel()
	remote, degraded, err := s.pushSession(ctx, c, remoteCwd)
	if err != nil {
		r.logf("SESSION-LOAD-PUSH-ERR sid=%s cwd=%s err=%v", p.SID, remoteCwd, err)
		return true, fmt.Sprintf("resume_unavailable: 会话 %s 的上下文推送失败: %v", p.SID, err)
	}
	if degraded {
		r.logf("SESSION-LOAD-NO-CONTEXT sid=%s cwd=%s", p.SID, remoteCwd)
		return true, fmt.Sprintf("resume_context_missing: 控制面没有会话 %s 的 Pi 会话文件；拒绝以空会话恢复（远端占位 %s）", p.SID, remote)
	}
	r.logf("SESSION-LOAD-PUSH-OK sid=%s remote=%s（Pi 上下文已就位）", p.SID, remote)
	return false, ""
}

// rejectRequest 回一条 JSON-RPC 错误。codeg 会把它显示为 session/load 的
// 明确失败，而不是收到一个“成功但空”的会话。
func (r *acpRunner) rejectRequest(raw []byte, code int, message string) {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	id := []byte("null")
	if json.Unmarshal(raw, &req) == nil && len(req.ID) > 0 {
		id = req.ID
	}
	line := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"error\":{\"code\":%d,\"message\":%s}}\n",
		id, code, strconv.Quote(message))
	w := r.rawOutWriter
	if w == nil {
		w = r.outWriter
	}
	if w == nil {
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, _ = w.Write([]byte(line))
}
