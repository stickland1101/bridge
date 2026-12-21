package main

// HIB-WAKE-FIX：执行端会话凭据的跨进程持久化。
//
// 背景（2026-12-02 挂起唤醒）：执行端的 thaw/attach 需要客户端在同一条
// WebSocket 握手 Hello 里带 SessionID + ResumeToken。token 原来只活在
// sessionclient 的 pump 结构体里（p.token），而 acp_disconnect 会杀掉
// acp-remote 进程——token 随进程一起消失。下一次 acp_connect 起来时没有
// 任何凭据，只能新建会话；codeg 的 session/load 于是“成功”在一个空会话上，
// 看起来像恢复了，实际 external_id/transcript 全丢。
//
// 这个文件把 Welcome 下发的 {sessionId, resumeToken, backend, lastSeen}
// 以 0600 原子写到控制面：
//
//	$BRIDGE_RESUME_STATE_DIR/<sha256(sid)>.json   （默认 ~/.local/state/bridge/resume）
//
// 新进程只有在 codeg 显式传入 BRIDGE_RESUME_SESSION_ID（= 要恢复的
// codeg external_id）时才加载并作为 Hello 凭据；否则仍走全新会话。
// 这样不会凭 cwd/agent 猜会话，避免把 A 的 token 喂给 B。
//
// 若 codeg 侧尚未注入该环境变量，本文件只写不读——需要 codeg 在
// reconnect/session_load 时把 external_id 传下来（报告里给了确切改法）。
// bridge 侧兜底见 session_load.go：拿不到凭据时先推 Pi 会话文件，推不到
// 就回显式 JSON-RPC 错误，绝不静默放行成新会话。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/proto"
)

const resumeStateVersion = 1

// resumeRecord 是一条可持久化的执行端会话凭据。
type resumeRecord struct {
	Version int    `json:"version"`
	SID     string `json:"session_id"` // codeg external_id（ACP sessionId）
	Backend string `json:"backend,omitempty"`
	// ExecutorSessionID/ResumeToken 是执行端 server/session.go 的会话身份。
	ExecutorSessionID string `json:"executor_session_id"`
	ResumeToken       string `json:"resume_token"`
	LastSeen          uint64 `json:"last_seen,omitempty"`
	RemoteCwd         string `json:"remote_cwd,omitempty"`
	UpdatedAt         int64  `json:"updated_at"`
	PID               int    `json:"pid,omitempty"`
}

type resumeStore struct {
	dir string
}

func newResumeStore(dir string) *resumeStore {
	if strings.TrimSpace(dir) == "" {
		dir = strings.TrimSpace(os.Getenv("BRIDGE_RESUME_STATE_DIR"))
	}
	if dir == "" {
		dir = filepath.Join(dispatch.DefaultStateDir(), "resume")
	}
	return &resumeStore{dir: dir}
}

// resumeSessionIDFromEnv 返回 codeg 显式要求恢复的 ACP sessionId。
// 只接受经过基本长度/字符约束的值，避免被当成路径或日志注入。
func resumeSessionIDFromEnv() string {
	for _, key := range []string{"BRIDGE_RESUME_SESSION_ID", "BRIDGE_EXTERNAL_SESSION_ID"} {
		v := strings.TrimSpace(os.Getenv(key))
		if v == "" {
			continue
		}
		if len(v) > 128 || strings.ContainsAny(v, "/\\\x00\n\r\t ") {
			continue
		}
		return v
	}
	return ""
}

// file 返回某 sid 的状态文件（用 sha256 命名，sid 本身不进路径）。
func (s *resumeStore) file(sid string) string {
	sum := sha256.Sum256([]byte("bridge-resume-v1:" + sid))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:16])+".json")
}

func (s *resumeStore) load(sid string) (*resumeRecord, error) {
	if s == nil || sid == "" {
		return nil, fmt.Errorf("resume: empty session id")
	}
	raw, err := os.ReadFile(s.file(sid))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(raw) > 64<<10 {
		return nil, fmt.Errorf("resume: 状态文件过大 (%d bytes)", len(raw))
	}
	var rec resumeRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("resume: 解析状态文件: %w", err)
	}
	if rec.SID != sid {
		return nil, fmt.Errorf("resume: 状态文件 sid=%q 与请求 %q 不一致", rec.SID, sid)
	}
	if rec.ExecutorSessionID == "" || rec.ResumeToken == "" {
		return nil, fmt.Errorf("resume: 状态文件缺少执行端凭据")
	}
	return &rec, nil
}

// remove 删除某 sid 的持久凭据（会话已销毁/令牌失效时调用）。
func (s *resumeStore) remove(sid string) error {
	if s == nil || sid == "" {
		return nil
	}
	if err := os.Remove(s.file(sid)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *resumeStore) save(rec resumeRecord) error {
	if s == nil || rec.SID == "" {
		return nil
	}
	if rec.ExecutorSessionID == "" || rec.ResumeToken == "" {
		return fmt.Errorf("resume: 拒绝写入不完整凭据 sid=%s", rec.SID)
	}
	rec.Version = resumeStateVersion
	rec.UpdatedAt = time.Now().Unix()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return err
	}
	path := s.file(rec.SID)
	tmp := path + ".tmp-" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// persistResumeState 把最近一次 Welcome 的凭据写到进程外。
// sid 为空时用 BRIDGE_RESUME_SESSION_ID 或已记录的 dispatchExternalID。
// 同一 (sid, executor, token, head) 只写一次，避免每个 prompt 都落盘。
func (r *acpRunner) persistResumeState(wel *proto.Welcome) {
	if r == nil || wel == nil || wel.SessionID == "" || wel.ResumeToken == "" {
		return
	}
	r.dispatchMu.Lock()
	sid := r.dispatchExternalID
	if sid == "" {
		sid = r.resumeSID
	}
	backend := r.backend
	remoteCwd := ""
	if r.cfg != nil {
		remoteCwd = r.cfg.remoteCwd
	}
	r.dispatchMu.Unlock()
	if sid == "" {
		return
	}
	key := fmt.Sprintf("%s|%s|%s|%d", sid, wel.SessionID, wel.ResumeToken, wel.Head)
	rec := resumeRecord{
		SID: sid, Backend: backend,
		ExecutorSessionID: wel.SessionID, ResumeToken: wel.ResumeToken,
		LastSeen: wel.Head, RemoteCwd: remoteCwd, PID: os.Getpid(),
	}
	r.resumePersistMu.Lock()
	defer r.resumePersistMu.Unlock()
	if key == r.resumeLastSaved {
		return
	}
	// OnHead 可能已经写了更新的水位；不能用手上较旧的 Welcome.Head 覆盖。
	if old, _ := r.resumeStore.load(sid); old != nil && old.LastSeen > rec.LastSeen {
		rec.LastSeen = old.LastSeen
	}
	if err := r.resumeStore.save(rec); err != nil {
		r.logf("RESUME-STATE-SAVE-ERR sid=%s err=%v", sid, err)
		return
	}
	r.resumeLastSaved = key
	if rec.LastSeen > r.resumeHeadSeq {
		r.resumeHeadSeq = rec.LastSeen
	}
	r.logf("RESUME-STATE-SAVE sid=%s executor=%s backend=%s head=%d", sid, wel.SessionID, backend, rec.LastSeen)
}

// persistResumeHead 更新已持久化凭据的 LastSeen（输出水位）。
// 输出帧可能很密，最多每 2 秒落盘一次；只改 LastSeen，不碰 token。
func (r *acpRunner) persistResumeHead(head uint64) {
	if r == nil || r.resumeStore == nil || head == 0 {
		return
	}
	r.dispatchMu.Lock()
	sid := r.dispatchExternalID
	if sid == "" {
		sid = r.resumeSID
	}
	r.dispatchMu.Unlock()
	if sid == "" {
		return
	}
	r.resumePersistMu.Lock()
	defer r.resumePersistMu.Unlock()
	if head <= r.resumeHeadSeq || time.Since(r.resumeHeadAt) < 2*time.Second {
		return
	}
	r.resumeHeadAt, r.resumeHeadSeq = time.Now(), head
	rec, err := r.resumeStore.load(sid)
	if err != nil || rec == nil {
		return
	}
	if rec.LastSeen >= head {
		return
	}
	rec.LastSeen = head
	rec.PID = os.Getpid()
	if err := r.resumeStore.save(*rec); err != nil {
		r.logf("RESUME-STATE-HEAD-ERR sid=%s head=%d err=%v", sid, head, err)
	}
}

// loadResumeState 在启动时按 BRIDGE_RESUME_SESSION_ID 读回凭据。
// 返回 nil 表示没有可用凭据（仍走新会话）；错误只用于日志，不阻断启动。
func (r *acpRunner) loadResumeState() (*resumeRecord, error) {
	if r == nil || r.resumeSID == "" {
		return nil, nil
	}
	rec, err := r.resumeStore.load(r.resumeSID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, nil
	}
	return rec, nil
}
