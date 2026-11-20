// Package sessionlog 记录 shim 侧的会话生命周期事件，落盘为 JSONL。
//
// 它同时是 UI 两个视图的数据源：
//   - 失败事件列表：筛出 fail / FALLBACK / DISCONNECT 的事件；
//   - 会话生命周期可视化：按会话 ID 聚合出完整状态流转。
//
// 多 shim 进程并发写同一文件，Writer 每次写入用 flock 保证行不交错；
// 文件超过上限时自动裁剪，避免无限增长。
package sessionlog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 会话生命周期事件类型。
const (
	KindStart      = "START"      // shim 启动，准备分流
	KindRoute      = "ROUTE"      // 选定后端
	KindConnect    = "CONNECT"    // 与执行端建立会话连接
	KindRetry      = "RETRY"      // 断连后重试
	KindResume     = "RESUME"     // 重连成功，attach 到原会话
	KindDisconnect = "DISCONNECT" // 连接中断
	KindFallback   = "FALLBACK"   // 回落本地 agent
	KindEnd        = "END"        // 会话结束
)

const (
	maxFileBytes = 8 << 20 // 超过 8MB 裁剪
	keepBytes    = 4 << 20 // 裁剪后保留尾部 4MB
)

// Event 是一条会话事件。刻意不记录 argv/命令正文，避免把 PAT/API key
// 之类的敏感信息写进文件（历史上排队的命令里实测就有）。
type Event struct {
	TS      int64  `json:"ts"`
	ID      string `json:"id"`   // 会话 ID（一次 shim 调用）
	Kind    string `json:"kind"` // 事件类型
	Backend string `json:"backend,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
	Code    int    `json:"code,omitempty"` // END 事件的退出码
	Fail    bool   `json:"fail,omitempty"` // 是否为失败事件
	Reason  string `json:"reason,omitempty"`
	MS      int64  `json:"ms,omitempty"` // 距 START 的毫秒数
}

// Writer 追加写事件到 JSONL 文件。
type Writer struct {
	path  string
	start int64
	id    string
	mu    sync.RWMutex
	cwd   string
}

// DefaultPath 返回会话事件文件的默认路径（shim 与 dash 共用）。
func DefaultPath() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return "/tmp/bridge-sessions.jsonl"
	}
	return filepath.Join(dir, ".local", "state", "bridge", "sessions.jsonl")
}

// NewWriter 构造写入器；path 为空时禁用（No-op）。
func NewWriter(path, id, cwd string) *Writer {
	return &Writer{path: path, start: time.Now().UnixNano(), id: id, cwd: cwd}
}

// NewSessionID 生成一个会话 ID。
func NewSessionID() string {
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())
}

// SetCwd 更新会话工作目录（cwd 在 reader 初始化后才确定）。
func (w *Writer) SetCwd(cwd string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.cwd = cwd
	w.mu.Unlock()
}

// Emit 写一条事件。TS 与 MS 自动补全，ID/Cwd 自动带入。
func (w *Writer) Emit(kind, backend, reason string, code int, fail bool) {
	if w == nil || w.path == "" {
		return
	}
	now := time.Now().UnixNano()
	w.mu.RLock()
	cwd := w.cwd
	w.mu.RUnlock()
	e := Event{
		TS:      now / 1e9,
		ID:      w.id,
		Kind:    kind,
		Backend: backend,
		Cwd:     cwd,
		Code:    code,
		Fail:    fail,
		Reason:  reason,
		MS:      (now - w.start) / 1e6,
	}
	w.write(e)
}

func (w *Writer) write(e Event) {
	if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	// 跨进程互斥：flock 是咨询锁，所有写方都用它即可保证行原子。
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)

	if st, err := f.Stat(); err == nil && st.Size() > maxFileBytes {
		rotate(f)
	}
	buf, err := json.Marshal(e)
	if err != nil {
		return
	}
	_, _ = f.Write(append(buf, '\n'))
}

// rotate 在持锁状态下裁剪到尾部 keepBytes 字节，对齐到完整行。
func rotate(f *os.File) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return
	}
	if int64(len(data)) <= keepBytes {
		return
	}
	data = data[int64(len(data))-keepBytes:]
	// 丢掉可能不完整的首行。
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		data = data[i+1:]
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, io.SeekStart)
	_, _ = f.Write(data)
}

// ReadTail 读取文件最后 max 条有效事件，按时间正序返回。
func ReadTail(path string, max int) []Event {
	if path == "" || max <= 0 {
		return []Event{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return []Event{}
	}
	lines := bytes.Split(data, []byte("\n"))
	out := make([]Event, 0, max)
	// 从后往前扫，凑够 max 条。
	for i := len(lines) - 1; i >= 0 && len(out) < max; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	// 反转为时间正序。
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Session 是一次会话（按 ID 聚合）的生命周期视图。
type Session struct {
	ID       string  `json:"id"`
	Start    int64   `json:"start"`
	End      int64   `json:"end"`
	Backend  string  `json:"backend"`
	Cwd      string  `json:"cwd"`
	Code     int     `json:"code"`
	Retries  int     `json:"retries"`
	FellBack bool    `json:"fell_back"`
	State    string  `json:"state"` // running | success | failed | fallback
	Fail     bool    `json:"fail"`
	Reason   string  `json:"reason"`
	Events   []Event `json:"events"`
}

// BuildSessions 把事件按会话 ID 聚合成生命周期视图，按开始时间倒序。
func BuildSessions(events []Event) []Session {
	byID := make(map[string]*Session)
	var order []string
	for _, e := range events {
		s, ok := byID[e.ID]
		if !ok {
			s = &Session{ID: e.ID, Start: e.TS, State: "running"}
			byID[e.ID] = s
			order = append(order, e.ID)
		}
		if s.Start == 0 || e.TS < s.Start {
			s.Start = e.TS
		}
		if e.Backend != "" {
			s.Backend = e.Backend
		}
		if e.Cwd != "" {
			s.Cwd = e.Cwd
		}
		s.Events = append(s.Events, e)
		switch e.Kind {
		case KindRetry:
			s.Retries++
		case KindFallback:
			s.FellBack = true
			s.State = "fallback"
			s.Fail = true
			s.Reason = e.Reason
		case KindDisconnect:
			if s.State != "fallback" {
				s.Reason = e.Reason
			}
		case KindEnd:
			s.End = e.TS
			s.Code = e.Code
			if e.Fail || e.Code != 0 {
				s.Fail = true
				s.State = "failed"
				if e.Reason != "" {
					s.Reason = e.Reason
				}
			} else if s.State != "fallback" {
				s.State = "success"
			}
		}
	}
	sessions := make([]Session, 0, len(byID))
	for _, id := range order {
		sessions = append(sessions, *byID[id])
	}
	sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].Start > sessions[j].Start })
	return sessions
}

// FailureEvents 从事件中筛出失败相关事件，按时间倒序。
func FailureEvents(events []Event) []Event {
	out := make([]Event, 0)
	for _, e := range events {
		if e.Fail || e.Kind == KindFallback || e.Kind == KindDisconnect ||
			(e.Kind == KindEnd && e.Code != 0) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS > out[j].TS })
	return out
}

// ShortID 把会话 ID 缩短用于 UI 展示。
func ShortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// KindLabel 返回事件类型的中文标签。
func KindLabel(kind string) string {
	switch kind {
	case KindStart:
		return "启动"
	case KindRoute:
		return "分流"
	case KindConnect:
		return "连接"
	case KindRetry:
		return "重试"
	case KindResume:
		return "恢复"
	case KindDisconnect:
		return "断连"
	case KindFallback:
		return "回落本地"
	case KindEnd:
		return "结束"
	}
	return strings.ToUpper(kind)
}
