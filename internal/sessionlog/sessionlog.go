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
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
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
	KindHeartbeat  = "HEARTBEAT"  // 运行中活动心跳（长会话期间定期写，证明仍活着）
	KindPlace      = "PLACE"      // 放置规则命中（按面板拖拽决定运行位置）
	KindMigrate    = "MIGRATE"    // 跨租约会话迁移（ROOTFIX-L3：租约死亡后换租约续跑）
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
	// SID 是 pi 会话 id（来自 --session/--session-id 参数或运行时事件）。
	// 面板用它把放置规则精确绑定到某一条会话；新会话识别到之前为空。
	SID string `json:"sid,omitempty"`
	// Trace 是控制面生成的一次调用短 id；用于把 shim 日志、执行端日志与
	// 面板上的失败事件对上。旧版本没有该字段，读取方应容忍缺失。
	Trace string `json:"trace,omitempty"`
	// 7414 心跳工具状态扩展（仅 HEARTBEAT 事件填充；旧读取方忽略未知字段）。
	CurrentTool   string `json:"current_tool,omitempty"`
	ToolCallID    string `json:"tool_call_id,omitempty"`
	ToolElapsedMS int64  `json:"tool_elapsed_ms,omitempty"`
	WaitingToken  string `json:"waiting_token,omitempty"`
	Progress      bool   `json:"progress,omitempty"`
	TSMS          int64  `json:"ts_ms,omitempty"`
}

// HeartbeatState 是 runner 每次心跳携带的当前工具状态。
type HeartbeatState struct {
	ToolCallID    string
	CurrentTool   string
	ToolElapsedMS int64
	WaitingToken  string
	Progress      bool
}

// Writer 追加写事件到 JSONL 文件。
type Writer struct {
	path  string
	start int64
	id    string
	mu    sync.RWMutex
	cwd   string
	sid   string
	trace string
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

// SetSID 记录 pi 会话 id，之后的事件都会带上它。
func (w *Writer) SetSID(id string) {
	if w == nil || id == "" {
		return
	}
	w.mu.Lock()
	w.sid = id
	w.mu.Unlock()
}

// SetTrace 记录本次调用的 trace id，之后的事件都会带上它。
func (w *Writer) SetTrace(id string) {
	if w == nil || id == "" {
		return
	}
	w.mu.Lock()
	w.trace = id
	w.mu.Unlock()
}

// Emit 写一条事件。TS 与 MS 自动补全，ID/Cwd/SID/Trace 自动带入。
func (w *Writer) Emit(kind, backend, reason string, code int, fail bool) {
	if w == nil || w.path == "" {
		return
	}
	now := time.Now().UnixNano()
	w.mu.RLock()
	cwd, sid, trace := w.cwd, w.sid, w.trace
	w.mu.RUnlock()
	e := Event{
		TS:      now / 1e9,
		TSMS:    now / 1e6,
		ID:      w.id,
		Kind:    kind,
		Backend: backend,
		Cwd:     cwd,
		Code:    code,
		Fail:    fail,
		Reason:  reason,
		MS:      (now - w.start) / 1e6,
		SID:     sid,
		Trace:   trace,
	}
	w.write(e)
}

// EmitHeartbeat 写一条带工具状态的应用层心跳事件。
func (w *Writer) EmitHeartbeat(backend, reason string, st HeartbeatState) {
	if w == nil || w.path == "" {
		return
	}
	now := time.Now().UnixNano()
	w.mu.RLock()
	cwd, sid, trace := w.cwd, w.sid, w.trace
	w.mu.RUnlock()
	e := Event{
		TS: now / 1e9, TSMS: now / 1e6, ID: w.id, Kind: KindHeartbeat,
		Backend: backend, Cwd: cwd, Reason: reason,
		MS: (now - w.start) / 1e6, SID: sid, Trace: trace,
		CurrentTool: st.CurrentTool, ToolCallID: st.ToolCallID,
		ToolElapsedMS: st.ToolElapsedMS, WaitingToken: st.WaitingToken,
		Progress: st.Progress,
	}
	w.write(e)
}

func (w *Writer) write(e Event) {
	dir := filepath.Dir(w.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	// 跨进程互斥改用独立的 .lock 文件：rotate 会 rename 数据文件，
	// 继续锁旧 inode 会让并发写者往已被替换的文件里写，行就丢了。
	lock, err := os.OpenFile(w.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	defer lock.Close()
	if err := fslock.Lock(lock, true); err != nil {
		return
	}
	defer fslock.Unlock(lock)

	if st, err := os.Stat(w.path); err == nil && st.Size() > maxFileBytes {
		rotate(w.path)
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	buf, err := json.Marshal(e)
	if err != nil {
		return
	}
	_, _ = f.Write(append(buf, '\n'))
}

// rotate 在持锁状态下裁剪到尾部 keepBytes 字节，对齐到完整行。
//
// 用「临时文件 + rename」而不是 Truncate+Write：后者在裁剪中途崩溃会留下
// 半截文件，且读到一半的 dash 可能看到空文件。rename 是原子的，读者要么
// 看到旧文件、要么看到新文件。
func rotate(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if int64(len(data)) <= keepBytes {
		return
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	data = data[int64(len(data))-keepBytes:]
	// 丢掉可能不完整的首行。
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		data = data[i+1:]
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sessions-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(tmpName, path)
}

// ReadTail 读取文件最后 max 条有效事件，按时间正序返回。
//
// 性能：只从文件尾部读一小块（而非 os.ReadFile 整个文件）。会话事件文件
// 会持续增长到 8MB 才裁剪，dash 每 5s 采集一次；全量读取会让大文件下 UI
// 明显变慢。这里用 Seek 从尾部按 64KB 递增读取，凑够 max 条即停。
func ReadTail(path string, max int) []Event {
	events, _, _ := readTail(path, max, false)
	if events == nil {
		return []Event{}
	}
	return events
}

// ReadTailChecked is for observers that must distinguish an empty journal from
// missing data, an I/O failure or invalid records in the requested tail.
// The returned mtime is from the opened inode, not a second path lookup.
func ReadTailChecked(path string, max int) ([]Event, time.Time, error) {
	return readTail(path, max, true)
}

func readTail(path string, max int, strict bool) ([]Event, time.Time, error) {
	if max <= 0 {
		return nil, time.Time{}, fmt.Errorf("sessionlog: positive tail size required")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	if !st.Mode().IsRegular() {
		return nil, time.Time{}, fmt.Errorf("sessionlog: journal is not a regular file")
	}
	size := st.Size()
	if size == 0 {
		return []Event{}, st.ModTime(), nil
	}
	// Bound memory even on a shelf full of invalid/oversized records.
	const tailLimit = 8 << 20
	if max > 4096 {
		max = 4096
	}
	limit := min(size, tailLimit)

	// 从尾部按块读，直到凑够 max 条有效事件或读到文件头。
	// 单条事件上限远小于 64KB，按 max 估算需要的字节数并留足冗余。
	const chunk = 64 << 10
	want := int64(max) * 512 // 每条预留 512B；心跳/短事件实际小得多
	if want < chunk {
		want = chunk
	}
	want = min(want, limit)

	var data []byte
	var start int64
	for {
		// 读取窗口 [start, size)，长度 want，起始偏移 start=size-want。
		start = size - want
		buf := make([]byte, want)
		if _, err := f.ReadAt(buf, start); err != nil {
			return nil, time.Time{}, fmt.Errorf("sessionlog: read tail: %w", err)
		}
		data = buf
		// 丢掉可能不完整的首行（起点不是文件头时）。
		if start > 0 {
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				data = data[i+1:]
			} else {
				data = nil
			}
		}
		// 粗数有效行数，够用就停；不够再往前扩一块。
		lines := bytes.Count(data, []byte("\n"))
		if lines >= max || want == limit {
			break
		}
		want = min(want*2, limit)
	}

	lines := bytes.Split(data, []byte("\n"))
	out := make([]Event, 0, max)
	for i := len(lines) - 1; i >= 0 && len(out) < max; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(line, &e); err != nil || (strict && (e.ID == "" || e.Kind == "" || e.TS <= 0)) {
			if strict {
				return nil, time.Time{}, fmt.Errorf("sessionlog: invalid event at tail line %d", len(lines)-i)
			}
			continue
		}
		out = append(out, e)
	}
	if strict && start > 0 && len(out) < max {
		return nil, time.Time{}, fmt.Errorf("sessionlog: incomplete bounded tail (%d of %d events)", len(out), max)
	}
	// 反转为时间正序。
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, st.ModTime(), nil
}

// Session 是一次会话（按 ID 聚合）的生命周期视图。
type Session struct {
	ID         string  `json:"id"`
	Start      int64   `json:"start"`
	End        int64   `json:"end"`
	LastActive int64   `json:"last_active"` // 最近一次活动（心跳/事件）时间，运行中会话据此判断存活
	DurationS  int64   `json:"duration_s"`  // 已持续秒数：结束时为 End-Start，运行中取近似
	Backend    string  `json:"backend"`
	Cwd        string  `json:"cwd"`
	Code       int     `json:"code"`
	Retries    int     `json:"retries"`
	FellBack   bool    `json:"fell_back"`
	State      string  `json:"state"` // running | stale | success | failed | fallback | lost
	SID        string  `json:"sid,omitempty"`
	Fail       bool    `json:"fail"`
	Reason     string  `json:"reason"`
	Events     []Event `json:"events"`

	// 最近一次心跳携带的工具状态（7414 扩展）。
	CurrentTool   string `json:"current_tool,omitempty"`
	ToolCallID    string `json:"tool_call_id,omitempty"`
	ToolElapsedMS int64  `json:"tool_elapsed_ms,omitempty"`
	WaitingToken  string `json:"waiting_token,omitempty"`
	HeartbeatAt   int64  `json:"heartbeat_at,omitempty"` // unix ms
}

// StaleAfter：没有 END 的会话，最近活动早于这个时长才去核实 shim 是否还活着。
// 心跳默认 20s 一次，活着的 shim 不会安静这么久。
const StaleAfter = 90 * time.Second

// LostReason 是"失联"会话的说明文字。
const LostReason = "shim 进程已不存在且未记录结束（被强杀、OOM 或宿主重启）"

// BuildSessions 把事件按会话 ID 聚合成生命周期视图。
// 排序：运行中会话（有心跳、无 END）置顶，其余按开始时间倒序。
//
// 没有 END 事件的会话不一定还在跑：shim 被 SIGKILL / OOM / 机器重启时来不及写。
// 这类会话在活动停止 StaleAfter 之后按 shim 进程是否存活判定为 lost，
// 否则它会永远以"运行中"的样子钉在列表顶部。
func BuildSessions(events []Event) []Session {
	return BuildSessionsAt(events, time.Now(), ShimAlive)
}

// BuildSessionsAt 是 BuildSessions 的可注入版本。alive 返回 (存活, 能否判断)；
// 为 nil 时不做失联判定。
func BuildSessionsAt(events []Event, now time.Time, alive func(id string) (bool, bool)) []Session {
	byID := make(map[string]*Session)
	var order []string
	for _, e := range events {
		s, ok := byID[e.ID]
		if !ok {
			s = &Session{ID: e.ID, Start: e.TS, LastActive: e.TS, State: "running"}
			byID[e.ID] = s
			order = append(order, e.ID)
		}
		if s.Start == 0 || e.TS < s.Start {
			s.Start = e.TS
		}
		// 最近活动取最大时间戳（事件已按正序遍历）。心跳也据此刷新存活时间。
		if e.TS > s.LastActive {
			s.LastActive = e.TS
		}
		if e.Backend != "" {
			s.Backend = e.Backend
		}
		if e.Cwd != "" {
			s.Cwd = e.Cwd
		}
		if e.SID != "" {
			s.SID = e.SID
		}
		s.Events = append(s.Events, e)
		switch e.Kind {
		case KindStart:
			// 同一 ID 在 stale 后重新 START（重连/重启）时恢复 running。
			if s.End == 0 && s.State == "stale" {
				s.State = "running"
			}
		case KindHeartbeat:
			// 心跳本身不改变状态，只刷新 LastActive（上面已做）；同时快照
			// 最近一次工具状态，供看门狗/面板读取。
			s.CurrentTool = e.CurrentTool
			s.ToolCallID = e.ToolCallID
			s.ToolElapsedMS = e.ToolElapsedMS
			s.WaitingToken = e.WaitingToken
			if e.TSMS > 0 {
				s.HeartbeatAt = e.TSMS
			} else if e.TS > 0 {
				s.HeartbeatAt = e.TS * 1000
			}
		case KindPlace:
			// 放置决策本身不改变运行结果；原因写进 Reason 便于排障。
			if e.Reason != "" {
				s.Reason = e.Reason
			}
		case KindRetry:
			s.Retries++
			if s.End == 0 && s.State == "running" {
				s.State = "stale"
			}
		case KindConnect, KindResume:
			if s.End == 0 && s.State == "stale" {
				s.State = "running"
			}
		case KindMigrate:
			if s.End == 0 && s.State == "running" {
				s.State = "stale"
			}
		case KindFallback:
			s.FellBack = true
			s.State = "fallback"
			s.Fail = true
			s.Reason = e.Reason
		case KindDisconnect:
			if s.State != "fallback" {
				s.Reason = e.Reason
			}
			if s.End == 0 && s.State == "running" {
				s.State = "stale"
			}
		case KindEnd:
			s.End = e.TS
			s.LastActive = e.TS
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
		s := byID[id]
		// 持续秒数：结束会话取 End-Start；运行中会话取 LastActive-Start。
		end := s.End
		if end == 0 {
			end = s.LastActive
		}
		if end > s.Start {
			s.DurationS = end - s.Start
		}
		if s.State == "running" && alive != nil && now.Sub(time.Unix(s.LastActive, 0)) > StaleAfter {
			if ok, known := alive(s.ID); known && !ok {
				s.State, s.Fail, s.Reason = "lost", true, LostReason
			}
		}
		sessions = append(sessions, *s)
	}
	sort.SliceStable(sessions, func(i, j int) bool {
		ri := sessions[i].State == "running"
		rj := sessions[j].State == "running"
		if ri != rj {
			return ri // 运行中置顶
		}
		return sessions[i].Start > sessions[j].Start
	})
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
	case KindHeartbeat:
		return "活动"
	case KindPlace:
		return "放置"
	case KindMigrate:
		return "迁移"
	case KindEnd:
		return "结束"
	}
	return strings.ToUpper(kind)
}

// ShimAlive 判断会话 ID 对应的 shim 进程是否还在。
//
// ID 形如 "<启动时刻 unixnano>-<pid>"。只看 pid 存在不够（pid 会被复用），
// 所以还要求该进程的启动时间与 ID 里的时刻对得上。
// 返回 known=false 表示无法判断（ID 不是这个格式，或读不到 /proc）。
func ShimAlive(id string) (alive, known bool) {
	return shimAliveAt("/proc", id)
}

func shimAliveAt(procRoot, id string) (alive, known bool) {
	tsStr, pidStr, ok := strings.Cut(id, "-")
	if !ok {
		return false, false
	}
	startNS, err1 := strconv.ParseInt(tsStr, 10, 64)
	pid, err2 := strconv.Atoi(pidStr)
	if err1 != nil || err2 != nil || pid <= 0 || startNS <= 0 {
		return false, false
	}
	btime, ok := bootTime(procRoot)
	if !ok {
		return false, false
	}
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return false, true // 进程不存在
	}
	// comm 可能含空格和括号：从最后一个 ')' 之后开始数，starttime 是其后第 20 个字段。
	i := strings.LastIndexByte(string(raw), ')')
	if i < 0 {
		return false, false
	}
	fields := strings.Fields(string(raw[i+1:]))
	if len(fields) < 20 {
		return false, false
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return false, false
	}
	const clkTck = 100 // Linux 用户态可见的 USER_HZ 恒为 100
	procStart := btime + ticks/clkTck
	idStart := startNS / int64(time.Second)
	// shim 一启动就生成 ID：进程启动时间应在 ID 时刻之前不远处。
	// btime 只有秒级精度，留几秒余量。
	return idStart >= procStart-3 && idStart <= procStart+60, true
}

func bootTime(procRoot string) (int64, bool) {
	raw, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			v, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			return v, err == nil
		}
	}
	return 0, false
}
