//go:build !windows

package main

// HIB-WAKE-RETEST：休眠-唤醒独立复测 harness（只加测试，不改实现）。
//
// 同一个测试二进制扮演三个角色，用 -test.run 选择：
//
//	TestWakeRetestParkWake     编排：起真实执行端 server、停放、唤醒、断言
//	TestWakeRetestAdapterHost  控制面 adapter 宿主（独立进程；跑真实 sessionclient
//	                           + cmd/acp-remote/resume_state.go 的持久化与唤醒门）
//	TestWakeRetestFakeAdapter  执行端假 Pi adapter（由执行端 server 拉起；
//	                           自己写/读 Pi 风格 JSONL 会话文件，持有暗号）
//
// 只有 WAKE_RETEST=1 时才运行，普通 go test ./... 全部 skip。
//
// 真/假边界（报告里如实写）：
//   - 真实代码：internal/server 执行端（detach grace / 冻结 SIGSTOP / thaw SIGCONT /
//     attach+resume token / /v1/fs/put）、internal/client、internal/sessionclient
//     的 pump（ResumeFrom / RebaseTo / OnHead / resume_expired）、
//     cmd/acp-remote 的 resumeStore / persistResumeState / persistResumeHead /
//     loadResumeState / prepareSessionLoad / pushSession。
//   - 模拟件：ACP adapter 本体（Pi 的真实实现是 node 程序）。它只负责“把暗号写进
//     Pi 风格会话文件、session/load 时从文件恢复”这一层，用来验证 bridge 侧的
//     停放→唤醒语义；不验证 Pi 自己的解析逻辑。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/sessionclient"
	"github.com/stickland1101/bridge/internal/sessionfile"
)

const wakeRetestSimToken = "wake-retest-token"

func wakeEnv(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func wakeAtoi(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

// lockedBuf 允许 pump 的读协程与测试协程并发读写。
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func waitContains(t *testing.T, b *lockedBuf, sub string, d time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if strings.Contains(b.String(), sub) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return strings.Contains(b.String(), sub)
}

// ---- 角色三：执行端假 Pi adapter ----

type fakeAdapterState struct {
	mu       sync.Mutex
	sid      string
	sessions map[string]*fakeSession
	dir      string // <PI_CODING_AGENT_SESSION_DIR>/<EncodeCwd(cwd)>
}

type fakeSession struct {
	codeword string
	lines    int
	path     string // 该会话的 Pi 会话文件（一个会话一个文件）
}

func (s *fakeAdapterState) file(sid string) string {
	return filepath.Join(s.dir, fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), sid))
}

func (s *fakeAdapterState) find(sid string) string {
	var hits []string
	_ = filepath.Walk(filepath.Dir(s.dir), func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		n := info.Name()
		if strings.HasSuffix(n, "_"+sid+".jsonl") || n == sid+".jsonl" {
			hits = append(hits, p)
		}
		return nil
	})
	sort.Strings(hits)
	if len(hits) == 0 {
		return ""
	}
	return hits[len(hits)-1]
}

// append 往该会话自己的那一个 Pi 会话文件里追加一条消息（一个会话一个文件）。
func (s *fakeAdapterState) append(role, text string) {
	s.mu.Lock()
	sess := s.sessions[s.sid]
	if sess == nil {
		sess = &fakeSession{}
		s.sessions[s.sid] = sess
	}
	path := sess.path
	if path == "" {
		path = s.file(s.sid)
		sess.path = path
		emitMarker(fmt.Sprintf("NEWFILE sid=%s path=%s（本进程首次落盘）", s.sid, filepath.Base(path)))
	}
	sid := s.sid
	s.mu.Unlock()
	data, _ := json.Marshal(map[string]any{"type": "message", "role": role, "content": text})
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	if st, _ := f.Stat(); st != nil && st.Size() == 0 {
		_, _ = f.Write(append(sessionfile.HeaderLine(sid, mustGetwd(), time.Now()), '\n'))
	}
	_, _ = f.Write(append(data, '\n'))
	_ = f.Close()
}

func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return "/"
	}
	return wd
}

func emitMarker(what string) {
	fmt.Fprintf(os.Stderr, "ADAPTER %s\n", what)
}

func TestWakeRetestFakeAdapter(t *testing.T) {
	if os.Getenv("WAKE_RETEST") != "1" || os.Getenv("WAKE_ADAPTER") != "1" {
		t.Skip("不是 fake adapter 角色")
	}
	wd := mustGetwd()
	root := wakeEnv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(os.Getenv("HOME"), ".pi", "agent", "sessions"))
	st := &fakeAdapterState{sessions: map[string]*fakeSession{}, dir: filepath.Join(root, sessionfile.EncodeCwd(wd))}
	_ = os.MkdirAll(st.dir, 0o755)
	emitMarker(fmt.Sprintf("START pid=%d cwd=%s sessions=%s", os.Getpid(), wd, st.dir))

	out := bufio.NewWriter(os.Stdout)
	reply := func(id json.RawMessage, result any, errObj map[string]any) {
		msg := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id)}
		if errObj != nil {
			msg["error"] = errObj
		} else {
			msg["result"] = result
		}
		b, _ := json.Marshal(msg)
		_, _ = out.Write(append(b, '\n'))
		_ = out.Flush()
	}
	notify := func(method string, params any) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
		_, _ = out.Write(append(b, '\n'))
		_ = out.Flush()
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 8<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			reply(req.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}, nil)
		case "session/new":
			st.mu.Lock()
			st.sid = wakeEnv("WAKE_ADAPTER_SID", "")
			if st.sid == "" {
				st.sid = fmt.Sprintf("pi-%d-%d", os.Getpid(), time.Now().UnixNano()%1e9)
			}
			st.sessions[st.sid] = &fakeSession{}
			sid := st.sid
			st.mu.Unlock()
			st.append("assistant", "session created "+sid)
			emitMarker("NEW sid=" + sid)
			reply(req.ID, map[string]any{"sessionId": sid}, nil)
		case "session/load":
			sid := req.Params.SessionID
			path := st.find(sid)
			if path == "" {
				emitMarker("LOAD-MISS sid=" + sid)
				reply(req.ID, nil, map[string]any{"code": -32000, "message": "session file not found: " + sid})
				continue
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				emitMarker("LOAD-ERR sid=" + sid + " err=" + err.Error())
				reply(req.ID, nil, map[string]any{"code": -32000, "message": err.Error()})
				continue
			}
			st.mu.Lock()
			st.sid = sid
			sess := &fakeSession{lines: sessionfile.LineCount(raw), path: path}
			if w := extractCodeword(string(raw)); w != "" {
				sess.codeword = w
			}
			st.sessions[sid] = sess
			st.mu.Unlock()
			emitMarker(fmt.Sprintf("RESTORE sid=%s file=%s lines=%d codeword=%s", sid, path, sess.lines, sess.codeword))
			reply(req.ID, map[string]any{"sessionId": sid}, nil)
		case "session/prompt":
			defer func() { emitMarker("IN prompt done sid=" + req.Params.SessionID) }()
			text := ""
			for _, p := range req.Params.Prompt {
				text += p.Text
			}
			st.mu.Lock()
			if req.Params.SessionID != "" {
				st.sid = req.Params.SessionID
			}
			sess := st.sessions[st.sid]
			if sess == nil {
				sess = &fakeSession{}
				st.sessions[st.sid] = sess
			}
			st.mu.Unlock()
			emitMarker("IN prompt text=" + text)
			st.append("user", text)
			if w := extractCodeword(text); w != "" {
				st.mu.Lock()
				sess.codeword = w
				st.mu.Unlock()
				answer := "STORED codeword " + w
				st.append("assistant", answer)
				notify("session/update", map[string]any{"sessionId": st.sid, "update": map[string]any{
					"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": answer}}})
				reply(req.ID, map[string]any{"stopReason": "end_turn"}, nil)
				emitMarker("STORED sid=" + st.sid + " codeword=" + w)
				continue
			}
			st.mu.Lock()
			have := sess.codeword
			st.mu.Unlock()
			answer := "CODEWORD UNAVAILABLE"
			if have != "" {
				answer = "codeword is " + have
			}
			st.append("assistant", answer)
			notify("session/update", map[string]any{"sessionId": st.sid, "update": map[string]any{
				"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": answer}}})
			reply(req.ID, map[string]any{"stopReason": "end_turn"}, nil)
			emitMarker("ANSWER sid=" + st.sid + " text=" + answer)
		default:
			if len(req.ID) > 0 && string(req.ID) != "null" {
				reply(req.ID, map[string]any{}, nil)
			}
		}
	}
	emitMarker("EOF")
}

// extractCodeword 从文本里提取 REPROxxxx 形式的暗号。
func extractCodeword(s string) string {
	up := strings.ToUpper(s)
	const p = "REPRO"
	for i := 0; ; {
		j := strings.Index(up[i:], p)
		if j < 0 {
			return ""
		}
		start := i + j
		k := start + len(p)
		for k < len(up) && (up[k] >= 'A' && up[k] <= 'Z' || up[k] >= '0' && up[k] <= '9' || up[k] == '-') {
			k++
		}
		if k > start+len(p) {
			return s[start:k]
		}
		i = start + len(p)
	}
}

// ---- 角色二：控制面 adapter 宿主（独立进程） ----

// hostReport 是宿主进程回给编排器的结构化结果。
type hostReport struct {
	Phase            string `json:"phase"`
	PID              int    `json:"pid"`
	Injected         bool   `json:"injected"`
	ResumeLoaded     bool   `json:"resume_loaded"`
	ResumeErr        string `json:"resume_err,omitempty"`
	WelcomeSessionID string `json:"welcome_session_id"`
	WelcomeToken     string `json:"welcome_token"`
	Resumed          bool   `json:"resumed"`
	StdinOff         uint64 `json:"stdin_off"`
	Head             uint64 `json:"head"`
	AttachMS         int64  `json:"attach_ms"`
	AnswerMS         int64  `json:"answer_ms"`
	CodeFound        bool   `json:"codeword_found"`
	Answer           string `json:"answer"`
	LoadDrop         bool   `json:"load_drop"`
	LoadMsg          string `json:"load_msg"`
	RunnerRes        string `json:"runner_result"`
	StateRecord      string `json:"state_record"`
	Error            string `json:"error,omitempty"`
}

func writeHostReport(rep *hostReport) {
	path := os.Getenv("WAKE_REPORT")
	if path == "" {
		return
	}
	rep.PID = os.Getpid()
	b, _ := json.MarshalIndent(rep, "", " ")
	_ = os.WriteFile(path, b, 0o644)
}

func TestWakeRetestAdapterHost(t *testing.T) {
	if os.Getenv("WAKE_RETEST") != "1" || os.Getenv("WAKE_ROLE") != "host" {
		t.Skip("不是 adapter 宿主角色")
	}
	rep := &hostReport{Phase: os.Getenv("WAKE_PHASE")}
	defer writeHostReport(rep)
	logf := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "[host] "+format+"\n", args...)
	}
	sid := strings.TrimSpace(os.Getenv("WAKE_SID"))
	remoteCwd := os.Getenv("WAKE_REMOTE_CWD")
	localCwd := os.Getenv("WAKE_LOCAL_CWD")
	stateDir := os.Getenv("WAKE_STATE_DIR")
	execURL := os.Getenv("WAKE_EXEC_URL")
	question := wakeEnv("WAKE_QUESTION", "what is the codeword?")
	injected := resumeSessionIDFromEnv() != ""
	rep.Injected = injected

	r := &acpRunner{
		cfg:         &acpConfig{agent: "pi", localCwd: localCwd, remoteCwd: remoteCwd, trace: "wake-" + rep.Phase},
		resumeStore: newResumeStore(stateDir),
		resumeSID:   resumeSessionIDFromEnv(),
		logf:        logf,
	}
	if r.resumeSID == "" {
		// 未注入 env 时，模拟 codeg 在 session/load 里给出 external_id 之前的形态。
		r.resumeSID = ""
	}
	cl := client.New(client.Backend{Name: "wake-sim", URL: execURL, Token: wakeRetestSimToken, Session: true})
	r.activeClient.Store(cl)

	var resumeFrom *sessionclient.ResumeState
	rec, err := r.loadResumeState()
	if err != nil {
		rep.ResumeErr = err.Error()
	} else if rec != nil {
		rep.ResumeLoaded = true
		resumeFrom = &sessionclient.ResumeState{SessionID: rec.ExecutorSessionID, ResumeToken: rec.ResumeToken, LastSeen: rec.LastSeen}
		rep.StateRecord = fmt.Sprintf("executor=%s token=%s last_seen=%d backend=%s", rec.ExecutorSessionID, shortHash(rec.ResumeToken), rec.LastSeen, rec.Backend)
	}

	var argv []string
	if err := json.Unmarshal([]byte(os.Getenv("WAKE_ADAPTER_ARGV")), &argv); err != nil || len(argv) == 0 {
		rep.Error = "WAKE_ADAPTER_ARGV 不是合法 JSON 数组: " + errText(err)
		return
	}
	in := sessionclient.NewInput(1 << 20)
	out := &lockedBuf{}
	inp := &InputWriter{in: in}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	welcomeCh := make(chan proto.Welcome, 8)
	done := make(chan sessionclient.Result, 1)
	started := time.Now()
	go func() {
		done <- sessionclient.Run(ctx, sessionclient.Config{
			Dial: func(dctx context.Context) (*websocket.Conn, error) {
				return cl.SessionResumableTraced(dctx, remoteCwd, argv, r.cfg.trace)
			},
			Resume:     true,
			ResumeFrom: resumeFrom,
			Backend:    "wake-sim",
			Input:      in,
			Stdout:     out,
			Stderr:     os.Stderr,
			Logf:       logf,
			OnWelcome: func(wel proto.Welcome) {
				r.resumeAttached.Store(wel.Resumed)
				r.dispatchMu.Lock()
				r.welcome = &wel
				r.dispatchMu.Unlock()
				r.persistResumeState(&wel)
				select {
				case welcomeCh <- wel:
				default:
				}
			},
			OnHead:        r.persistResumeHead,
			MaxAttempts:   1,
			FirstAttempts: 1,
			PingEvery:     20 * time.Second,
			Takeover:      nil,
		})
	}()

	var wel proto.Welcome
	select {
	case wel = <-welcomeCh:
		rep.AttachMS = time.Since(started).Milliseconds()
		rep.WelcomeSessionID, rep.WelcomeToken = wel.SessionID, shortHash(wel.ResumeToken)
		rep.Resumed, rep.StdinOff, rep.Head = wel.Resumed, wel.StdinOff, wel.Head
		logf("WELCOME sid=%s resumed=%v stdin_off=%d", wel.SessionID, wel.Resumed, wel.StdinOff)
	case <-time.After(90 * time.Second):
		rep.Error = "等待 Welcome 超时"
		cancel()
		return
	case res := <-done:
		rep.Error = "会话提前结束: " + res.ErrorCode + " " + res.Reason
		return
	}

	inp.Send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	// 生产路径：acp-remote 从 codeg 的 session/prompt、session/new 应答里解析
	// sessionId，再 noteSessionID → 用已收到的 Welcome 把执行端凭据落盘。
	// 这里直接调真实函数（等价于 parseSessionSID + noteSessionID）。
	r.noteSessionID(sid)
	// 只有全新会话阶段才发“记住暗号”；唤醒阶段 codeg 先 session/load 再提问。
	if remember := strings.TrimSpace(os.Getenv("WAKE_REMEMBER")); remember != "" && os.Getenv("WAKE_SEND_LOAD") != "1" {
		inp.Send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":%q}]}}`, sid, "remember CODEWORD "+remember))
		if !waitContains(t, out, "STORED codeword "+remember, 60*time.Second) {
			logf("记住暗号的应答没等到: %s", trimForReport(out.String(), 600))
		}
	}
	// 新会话阶段 codeg 发的是 session/new；带 sessionId 重连才发 session/load。
	if os.Getenv("WAKE_SEND_LOAD") == "1" {
		// 控制面副本路径由编排器从执行端真实拉回后给出（等同 session_sync 的 pull 结果）。
		if lf := strings.TrimSpace(os.Getenv("WAKE_LOCAL_FILE")); lf != "" {
			r.syncer = &sessionSyncer{
				r: r, sid: sid, localPath: lf,
				puller: &sessionfile.Puller{LocalPath: lf, LocalCwd: localCwd, MaxBytes: 32 << 20},
			}
		}
		loadLine := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":%q,"cwd":%q}}`, sid, remoteCwd)
		drop, msg := r.prepareSessionLoad([]byte(loadLine))
		rep.LoadDrop, rep.LoadMsg = drop, msg
		if drop {
			logf("session/load 被唤醒门拒绝: %s", msg)
		}
		inp.Send(loadLine)
	}
	askAt := time.Now()
	inp.Send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":%q}]}}`, sid, question))
	if waitContains(t, out, "codeword", 60*time.Second) || strings.Contains(strings.ToUpper(out.String()), "UNAVAILABLE") {
		rep.AnswerMS = time.Since(askAt).Milliseconds()
	}
	rep.Answer = trimForReport(out.String(), 4000)
	rep.CodeFound = extractCodeword(nonQuestionSpace(rep.Answer)) != ""
	// 核心场景是“宿主进程猝死”：真实休眠/掉电/被杀时不会发 WebSocket 关闭帧，
	// 执行端看到的就是 1006 异常断开 → 走 detach grace → 冻结。
	// os.Exit 直接把进程收掉、让内核关 socket，等价于被杀。
	if os.Getenv("WAKE_ABRUPT") == "1" {
		writeHostReport(rep)
		fmt.Fprintf(os.Stderr, "[host] ABRUPT EXIT pid=%d（模拟宿主进程猝死，不发关闭帧）\n", os.Getpid())
		_ = os.Stdout.Sync()
		os.Exit(0)
	}
	cancel()
	select {
	case res := <-done:
		rep.RunnerRes = fmt.Sprintf("code=%d exited=%v code_err=%s", res.Code, res.Exited, res.ErrorCode)
	case <-time.After(15 * time.Second):
		rep.RunnerRes = "run 未在 15s 内退出"
	}
}

// nonQuestionSpace 去掉宿主自己的提问行，避免把提问里的暗号当成回答。
func nonQuestionSpace(s string) string {
	var keep []string
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, `"method":"session/prompt"`) {
			continue
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n")
}

func trimForReport(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[max:]
}

// InputWriter 给测试发 ACP 行到 pump 的输入日志。
type InputWriter struct{ in *sessionclient.Input }

func (w *InputWriter) Send(line string) { w.in.Append([]byte(line + "\n")) }

// ---- 角色一：编排器 ----

// envClean 过滤掉调用方不希望继承的 WAKE_*/BRIDGE_RESUME_* 后追加 kv。
func envClean(kv ...string) []string {
	drop := func(k string) bool {
		return strings.HasPrefix(k, "WAKE_") || strings.HasPrefix(k, "BRIDGE_RESUME_")
	}
	out := make([]string, 0, len(os.Environ())+len(kv))
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if drop(k) {
			continue
		}
		out = append(out, e)
	}
	return append(out, kv...)
}

func findAdapterPid(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	me := os.Getpid()
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		fields := strings.Fields(string(stat))
		if len(fields) < 4 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[3])
		cmdline, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if strings.Contains(string(cmdline), "TestWakeRetestFakeAdapter") && (ppid == me || wakeAtoi(os.Getenv("WAKE_ANY_PID"), 0) == 1) {
			return pid
		}
	}
	return 0
}

// procState 返回 /proc/<pid>/stat 的状态字符：R/S/T(stopped)/Z。
func procState(pid int) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "?"
	}
	s := string(raw)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return "?"
	}
	return string(s[i+2])
}

// adapterProcs 列出所有 fake adapter 进程（诊断用，不限父进程）。
func adapterProcs(t *testing.T) string {
	ents, _ := os.ReadDir("/proc")
	var parts []string
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil || !strings.Contains(string(cmdline), "TestWakeRetestFakeAdapter") {
			continue
		}
		stat, _ := os.ReadFile("/proc/" + e.Name() + "/stat")
		ppid := -1
		if fs := strings.Fields(string(stat)); len(fs) > 3 {
			ppid, _ = strconv.Atoi(fs[3])
		}
		parts = append(parts, fmt.Sprintf("%d/ppid=%d/%s", pid, ppid, procState(pid)))
	}
	sort.Strings(parts)
	return "[" + strings.Join(parts, " ") + "]"
}

func piSessionFiles(t *testing.T, root string, sid string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		if strings.HasSuffix(info.Name(), ".jsonl") && strings.Contains(info.Name(), sid) {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func runHostPhase(t *testing.T, outDir, name string, kv ...string) (*hostReport, string) {
	t.Helper()
	repPath := filepath.Join(outDir, name+"-report.json")
	logPath := filepath.Join(outDir, name+".log")
	_ = os.Remove(repPath)
	cmd := exec.Command(os.Args[0], "-test.run=^TestWakeRetestAdapterHost$", "-test.timeout=0")
	cmd.Env = envClean(append([]string{
		"WAKE_RETEST=1", "WAKE_ROLE=host", "WAKE_REPORT=" + repPath,
	}, kv...)...)
	lf, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("创建宿主日志: %v", err)
	}
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动宿主: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		_ = lf.Close()
		if err != nil {
			t.Logf("[%s] 宿主退出: %v（日志 %s）", name, err, logPath)
		}
	case <-time.After(180 * time.Second):
		_ = cmd.Process.Kill()
		_ = lf.Close()
		t.Fatalf("[%s] 宿主 180s 未退出", name)
	}
	_ = lf.Close()
	rep := &hostReport{}
	raw, err := os.ReadFile(repPath)
	if err != nil {
		t.Fatalf("[%s] 读不到宿主报告 %s: %v", name, repPath, err)
	}
	if err := json.Unmarshal(raw, rep); err != nil {
		t.Fatalf("[%s] 宿主报告不是 JSON: %v", name, err)
	}
	return rep, logPath
}

type tierSummary struct {
	Tier            int      `json:"tier_s"`
	SID             string   `json:"sid"`
	Codeword        string   `json:"codeword"`
	ParkMethod      string   `json:"park_method"`
	Remember        string   `json:"remember"`
	ParkExecSession string   `json:"park_executor_session"`
	ParkFrozenState string   `json:"park_adapter_state"`
	ParkPiFiles     int      `json:"park_pi_files"`
	WakeInject      string   `json:"wake_inject"`
	WakeInjectMS    int64    `json:"wake_inject_attach_ms"`
	WakeCold        string   `json:"wake_cold"`
	WakeColdMS      int64    `json:"wake_cold_attach_ms"`
	NegativeControl string   `json:"negative_control"`
	NewSessionID    bool     `json:"silent_new_session"`
	Notes           []string `json:"notes"`
	Fail            []string `json:"failures"`
}

func (s *tierSummary) fail(why string) { s.Fail = append(s.Fail, why) }

func TestWakeRetestParkWake(t *testing.T) {
	if os.Getenv("WAKE_RETEST") != "1" || os.Getenv("WAKE_ROLE") != "orchestrator" {
		t.Skip("不是编排器角色")
	}
	tierS := wakeAtoi(os.Getenv("WAKE_TIER_S"), 0)
	if tierS <= 0 {
		t.Fatal("WAKE_TIER_S 必须是正整数秒")
	}
	park := time.Duration(tierS) * time.Second
	out := os.Getenv("WAKE_OUT")
	sid := os.Getenv("WAKE_SID")
	codeword := os.Getenv("WAKE_CODEWORD")
	sum := &tierSummary{Tier: tierS, SID: sid, Codeword: codeword}
	report := func() {
		b, _ := json.MarshalIndent(sum, "", " ")
		_ = os.WriteFile(filepath.Join(out, fmt.Sprintf("summary-%d.json", tierS)), b, 0o644)
		fmt.Fprintf(os.Stderr, "TIER-SUMMARY %d %s\n", tierS, string(b))
	}
	defer report()

	work := filepath.Join(out, "exec-work")
	home := filepath.Join(out, "child-home")
	local := filepath.Join(out, "control")
	stateDir := filepath.Join(out, "resume-state")
	for _, d := range []string{work, home, local, stateDir, filepath.Join(local, "sessions")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// 让执行端把这两个变量透传给 adapter 子进程。
	_ = os.Setenv("WAKE_ADAPTER", "1")
	_ = os.Setenv("WAKE_RETEST", "1")
	_ = os.Setenv("WAKE_ADAPTER_SID", sid)

	srvCfg := server.Config{
		Name: "wake-sim", Token: wakeRetestSimToken,
		AllowedRoots: []string{out, "/tmp"}, MaxJobs: 4, MaxSessions: 4,
		MaxOutput: 8 << 20, AllowSession: true, ChildHome: home,
		SessionDetachGrace: 8 * time.Second,
		SessionSuspendTTL:  park + 20*time.Minute,
		SessionReplayBytes: 4 << 20,
		OrphanScanInterval: -1,
		EnvPassthrough:     []string{"WAKE_RETEST", "WAKE_ADAPTER", "WAKE_ADAPTER_SID"},
	}
	srv := server.New(srvCfg)
	ts := httptest.NewServer(srv.Handler())
	defer func() { srv.Close(); ts.Close() }()
	cl := client.New(client.Backend{Name: "wake-sim", URL: ts.URL, Token: wakeRetestSimToken, Session: true})
	ctx := context.Background()
	health := cl.Health(ctx)
	t.Logf("executor health: sessions=%d suspended=%d pi_session_dir=%s resume=%v", health.Sessions, health.Suspended, health.PiSessionDir, health.SessionResume)
	sum.Notes = append(sum.Notes, fmt.Sprintf("executor pi_session_dir=%s grace=%s suspendTTL=%s", health.PiSessionDir, srvCfg.SessionDetachGrace, srvCfg.SessionSuspendTTL))

	adapterArgv := []string{os.Args[0], "-test.run=^TestWakeRetestFakeAdapter$", "-test.timeout=0"}
	commonKV := []string{
		"WAKE_SID=" + sid, "WAKE_REMOTE_CWD=" + work, "WAKE_LOCAL_CWD=" + local,
		"WAKE_STATE_DIR=" + stateDir, "WAKE_EXEC_URL=" + ts.URL,
		"WAKE_ADAPTER_ARGV=" + wakeJSON(adapterArgv),
		"WAKE_QUESTION=what is the codeword?", "WAKE_REMEMBER=" + codeword, "WAKE_ABRUPT=1",
	}

	// == 阶段 A：记住暗号（新会话）；随后宿主进程退出 = acp_disconnect 杀掉 adapter
	fmt.Fprintf(os.Stderr, "[tier %ds] 阶段 A：记住暗号\n", tierS)
	repA, _ := runHostPhase(t, out, "A-remember", commonKV...)
	sum.Remember = fmt.Sprintf("resumed=%v exec_session=%s found=%v attach_ms=%d", repA.Resumed, repA.WelcomeSessionID, repA.CodeFound, repA.AttachMS)
	if repA.Error != "" || !repA.CodeFound || repA.Resumed {
		sum.fail("阶段 A 记住暗号失败: " + repA.Error + " / found=" + strconv.FormatBool(repA.CodeFound) + " / resumed=" + strconv.FormatBool(repA.Resumed))
	}
	sum.ParkExecSession = repA.WelcomeSessionID
	if repA.Resumed {
		sum.fail("阶段 A 是全新会话，Welcome.Resumed 应为 false")
	}
	// 持久凭据必须是 0600 且带 token
	stateFile := newResumeStore(stateDir).file(sid)
	if st, err := os.Stat(stateFile); err != nil {
		sum.fail("没有落盘 resume 状态文件: " + err.Error())
	} else if st.Mode().Perm() != 0o600 {
		sum.fail(fmt.Sprintf("resume 状态文件权限 %v（应 0600）", st.Mode().Perm()))
	} else if rec, err := newResumeStore(stateDir).load(sid); err != nil || rec == nil {
		sum.fail("resume 状态文件读不回来: " + err.Error())
	} else {
		sum.Notes = append(sum.Notes, fmt.Sprintf("resume state: executor=%s token=%s last_seen=%d", rec.ExecutorSessionID, shortHash(rec.ResumeToken), rec.LastSeen))
	}

	// 控制面副本：用真实 client API 从执行端把 Pi 会话文件拉回控制面（等同 session_sync 的 pull）
	piRoot := health.PiSessionDir
	filesBefore := piSessionFiles(t, piRoot, sid)
	sum.ParkPiFiles = len(filesBefore)
	if len(filesBefore) != 1 {
		sum.fail(fmt.Sprintf("执行端 Pi 会话文件应恰好 1 个，实际 %d: %v", len(filesBefore), filesBefore))
	}
	var outBuf strings.Builder
	code, err := cl.Exec(ctx, client.ExecReq{
		Argv: []string{"/bin/sh", "-c", `d="$1"; id="$2"; find "$d" -maxdepth 3 -type f -name "*_$id.jsonl" -print 2>/dev/null | head -n1`, "sh", piRoot, sid},
		Cwd:  out, TimeoutS: 20,
	}, func(ev client.Event) {
		if ev.T == "out" {
			outBuf.Write(ev.Bytes())
		}
	})
	if err != nil || code != 0 {
		sum.fail(fmt.Sprintf("执行端 find 失败 code=%d err=%v", code, err))
	}
	remotePath := strings.TrimSpace(outBuf.String())
	if remotePath == "" {
		sum.fail("执行端找不到 Pi 会话文件")
	} else {
		data, err := cl.GetFile(ctx, remotePath)
		if err != nil {
			sum.fail("拉取 Pi 会话文件失败: " + err.Error())
		} else if !strings.Contains(string(data), codeword) {
			sum.fail("拉回的 Pi 会话文件里没有暗号")
		} else {
			localFile := filepath.Join(local, "sessions", filepath.Base(remotePath))
			if err := os.WriteFile(localFile, data, 0o644); err != nil {
				sum.fail("写控制面副本失败: " + err.Error())
			} else {
				sum.Notes = append(sum.Notes, "控制面副本 "+localFile+" ("+strconv.Itoa(len(data))+" bytes, header_id="+sessionfile.HeaderID(data)+")")
				_ = os.Setenv("WAKE_LOCAL_FILE", localFile)
			}
		}
	}
	// 宿主已退出：执行端侧只剩冻结会话，token 只活在状态文件里。
	if pid := findAdapterPid(t); pid != 0 && procState(pid) == "Z" {
		sum.Notes = append(sum.Notes, "宿主退出后 adapter 进程已回收")
	}

	// == 停放：真实等待；期间每 30s 采样执行端健康与 adapter 进程状态
	fmt.Fprintf(os.Stderr, "[tier %ds] 停放 %s（disconnect；adapter 宿主进程已退出）\n", tierS, park)
	parkStart := time.Now()
	frozenSeen := false
	for time.Since(parkStart) < park {
		time.Sleep(minDur(30*time.Second, park-time.Since(parkStart)))
		h := cl.Health(ctx)
		pid := findAdapterPid(t)
		st := procState(pid)
		if st == "T" {
			frozenSeen = true
		}
		files := piSessionFiles(t, piRoot, sid)
		if len(files) != 1 {
			sum.fail(fmt.Sprintf("停放期间 Pi 会话文件数变了: %d", len(files)))
		}
		fmt.Fprintf(os.Stderr, "[tier %ds] park t=%ds sessions=%d suspended=%d resumable=%d adapter_pid=%d state=%s procs=%s\n",
			tierS, int(time.Since(parkStart).Seconds()), h.Sessions, h.Suspended, h.ResumableSessions, pid, st, adapterProcs(t))
	}
	parkElapsed := time.Since(parkStart)
	pid := findAdapterPid(t)
	sum.ParkFrozenState = fmt.Sprintf("pid=%d state=%s frozen_observed=%v", pid, procState(pid), frozenSeen)
	sum.ParkMethod = "disconnect（adapter 宿主进程退出，token 仅存于状态文件）"
	if tierS >= 420 {
		// 额外做一次 OS 级 SIGSTOP，覆盖“适配器进程已退出 + 执行端会话被冻结”的叠加停放。
		if pid != 0 {
			_ = syscall.Kill(-pid, syscall.SIGSTOP)
			sum.ParkMethod += " + adapter 进程组 SIGSTOP"
			sum.ParkFrozenState += fmt.Sprintf(" after_sigstop=%s", procState(pid))
		}
	}
	sum.Notes = append(sum.Notes, fmt.Sprintf("实际停放 %s", parkElapsed.Round(time.Second)))
	if !frozenSeen && tierS >= 60 {
		sum.fail("停放期间没有观察到执行端冻结（SIGSTOP）状态")
	}
	if parkElapsed < park {
		sum.fail(fmt.Sprintf("停放时长不足: %s < %s", parkElapsed, park))
	}

	// == 唤醒 (a)：注入 BRIDGE_RESUME_SESSION_ID → 持久 token 跨进程 thaw
	fmt.Fprintf(os.Stderr, "[tier %ds] 唤醒 (a)：注入 BRIDGE_RESUME_SESSION_ID\n", tierS)
	repA2, logA2 := runHostPhase(t, out, "B-wake-injected", append(append([]string{}, commonKV...), "BRIDGE_RESUME_SESSION_ID="+sid, "WAKE_SEND_LOAD=1", "WAKE_LOCAL_FILE="+os.Getenv("WAKE_LOCAL_FILE"))...)
	sum.WakeInjectMS = repA2.AttachMS
	injectLog := readFileString(logA2)
	sum.WakeInject = fmt.Sprintf("injected=%v loaded=%v resumed=%v exec_session=%s(旧=%s) found=%v attach_ms=%d stdin_off=%d load_msg=%q",
		repA2.Injected, repA2.ResumeLoaded, repA2.Resumed, repA2.WelcomeSessionID, repA.WelcomeSessionID,
		repA2.CodeFound, repA2.AttachMS, repA2.StdinOff, repA2.LoadMsg)
	if !repA2.Injected || !repA2.ResumeLoaded {
		sum.fail("(a) 未从持久状态加载凭据")
	}
	if !repA2.Resumed {
		sum.fail("(a) Welcome.Resumed=false：没有 attach 回旧会话")
	}
	if repA2.WelcomeSessionID == "" || repA2.WelcomeSessionID != repA.WelcomeSessionID {
		sum.fail(fmt.Sprintf("(a) 执行端会话变了: %q -> %q", repA.WelcomeSessionID, repA2.WelcomeSessionID))
	}
	if !repA2.CodeFound {
		sum.fail("(a) 唤醒后暗号丢失")
	}
	if repA2.LoadDrop {
		sum.fail("(a) session/load 被拒: " + repA2.LoadMsg)
	}
	if !strings.Contains(injectLog, "SESSION-LOAD-ATTACHED") {
		sum.Notes = append(sum.Notes, "(a) 未见 SESSION-LOAD-ATTACHED 日志（唤醒门可能走了推送分支）")
	}
	if files := piSessionFiles(t, piRoot, sid); len(files) != 1 {
		sum.fail(fmt.Sprintf("(a) 唤醒后 Pi 会话文件数 %d（应仍为 1）", len(files)))
	}
	if pid := findAdapterPid(t); pid != 0 {
		sum.Notes = append(sum.Notes, fmt.Sprintf("(a) 唤醒后 adapter pid=%d state=%s", pid, procState(pid)))
	}

	// == 唤醒 (b)：未注入 → 无 token，走文件冷恢复；不得静默新建空会话
	fmt.Fprintf(os.Stderr, "[tier %ds] 唤醒 (b)：未注入 BRIDGE_RESUME_SESSION_ID（冷恢复）\n", tierS)
	localFile := os.Getenv("WAKE_LOCAL_FILE")
	if localFile == "" {
		sum.fail("(b) 没有控制面副本，无法测冷恢复")
		report()
		t.Fatalf("(b) 缺控制面副本")
	}
	_ = os.Setenv("WAKE_LOCAL_FILE", localFile)
	repB, logB := runHostPhase(t, out, "C-wake-cold", append(append([]string{}, commonKV...), "WAKE_SEND_LOAD=1", "WAKE_LOCAL_FILE="+localFile)...)
	sum.WakeColdMS = repB.AttachMS
	coldLog := readFileString(logB)
	sum.WakeCold = fmt.Sprintf("injected=%v loaded=%v resumed=%v exec_session=%s found=%v attach_ms=%d load_drop=%v restore=%v",
		repB.Injected, repB.ResumeLoaded, repB.Resumed, repB.WelcomeSessionID, repB.CodeFound, repB.AttachMS, repB.LoadDrop,
		strings.Contains(coldLog, "ADAPTER RESTORE"))
	if repB.Injected || repB.ResumeLoaded {
		sum.fail("(b) 未注入时不应加载凭据")
	}
	if repB.LoadDrop {
		sum.fail("(b) 冷恢复被唤醒门拒绝: " + repB.LoadMsg)
	}
	if !strings.Contains(coldLog, "ADAPTER RESTORE sid="+sid) {
		if strings.Contains(coldLog, "LOAD-MISS") {
			sum.fail("(b) adapter 报 LOAD-MISS：会话文件没就位")
		} else {
			sum.fail("(b) 没有观察到 adapter 的 RESTORE 标记（冷恢复未真正恢复上下文）")
		}
	}
	if !repB.CodeFound {
		sum.fail("(b) 冷恢复后暗号丢失")
	}
	if files := piSessionFiles(t, piRoot, sid); len(files) != 1 {
		sum.fail(fmt.Sprintf("(b) 冷恢复后 Pi 会话文件数 %d（>1 说明静默新建了会话）: %v", len(files), files))
		if len(files) > 1 {
			sum.NewSessionID = true
		}
	}
	// 冷恢复后必须把新的执行端凭据写下来（否则下次唤醒又只能冷恢复）
	if rec, err := newResumeStore(stateDir).load(sid); err != nil || rec == nil {
		sum.fail("(b) 冷恢复后没有回写持久凭据: " + errText(err))
	} else {
		sum.Notes = append(sum.Notes, fmt.Sprintf("(b) 冷恢复后状态文件: executor=%s（旧=%s）token=%s",
			rec.ExecutorSessionID, repA.WelcomeSessionID, shortHash(rec.ResumeToken)))
		if rec.ExecutorSessionID == repA.WelcomeSessionID {
			sum.Notes = append(sum.Notes, "(b) 注意：冷恢复仍落在旧执行端会话上")
		}
	}

	// == 负向控制：控制面没有会话文件时，唤醒门必须显式拒绝（不许空会话冒充）
	sum.NegativeControl = negativeControl(t, ts.URL, local)
	if !strings.Contains(sum.NegativeControl, "resume_context_missing") {
		sum.fail("负向控制失败：缺上下文时没有返回 resume_context_missing，实际 " + sum.NegativeControl)
	}

	// == 结论
	if len(sum.Fail) != 0 {
		for _, f := range sum.Fail {
			t.Errorf("TIER %ds FAIL: %s", tierS, f)
		}
		fmt.Fprintf(os.Stderr, "TIER-RESULT %d FAIL\n", tierS)
		return
	}
	fmt.Fprintf(os.Stderr, "TIER-RESULT %d PASS park=%s wake_inject=%dms wake_cold=%dms\n", tierS, parkElapsed.Round(time.Second), repA2.AttachMS, repB.AttachMS)
}

func wakeJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func errText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func readFileString(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

func minDur(a, b time.Duration) time.Duration {
	if b < a {
		return b
	}
	return a
}

// negativeControl 用真实 prepareSessionLoad 验证“控制面没有会话文件”时
// 必须回 resume_context_missing，而不是放行一个空会话。
func negativeControl(t *testing.T, execURL, localCwd string) string {
	t.Helper()
	fake := &acpRunner{
		cfg:  &acpConfig{agent: "pi", localCwd: localCwd, remoteCwd: "/work/x", trace: "neg"},
		logf: func(string, ...any) {},
	}
	cl := client.New(client.Backend{Name: "wake-sim", URL: execURL, Token: wakeRetestSimToken, Session: true})
	fake.activeClient.Store(cl)
	missing := filepath.Join(localCwd, "sessions", "never-existed.jsonl")
	fake.syncer = &sessionSyncer{
		r: fake, sid: "never-existed", localPath: missing,
		puller: &sessionfile.Puller{LocalPath: missing, LocalCwd: localCwd, MaxBytes: 32 << 20},
	}
	drop, msg := fake.prepareSessionLoad([]byte(`{"id":99,"method":"session/load","params":{"sessionId":"never-existed"}}`))
	return fmt.Sprintf("drop=%v msg=%s", drop, msg)
}

var _ = io.Discard

// ---- 角色四：预同步不可读文件快速失败（item 4）----

// TestWakeRetestPreSyncChild 以非 root 身份运行：root 不受 0000 权限限制，
// 必须降权才能真正触发 EACCES。它调用真实 archive 预同步入口并计时。
// 当前 main（2da69825 起）的 push/manifest 默认逐条跳过不可读条目并计数；
// 这里同时记录旧严格失败模式的字段，便于两种语义下都能判断。
func TestWakeRetestPreSyncChild(t *testing.T) {
	if os.Getenv("WAKE_RETEST") != "1" || os.Getenv("WAKE_ROLE") != "presync-child" {
		t.Skip("不是 pre-sync 子角色")
	}
	ws := os.Getenv("WAKE_WS")
	rep := map[string]any{"euid": os.Geteuid()}
	var mStats archive.SkipStats
	if man, err := archive.BuildWorkspaceManifest(ws, archive.Options{SkipStats: &mStats}); err != nil {
		rep["manifest_err"] = err.Error()
		rep["manifest_unreadable"] = archive.IsUnreadableFile(err)
		var ue *archive.UnreadableFileError
		if errors.As(err, &ue) {
			rep["manifest_err_path"] = ue.Path
		}
	} else {
		rep["manifest_entries"] = len(man.Manifest)
		rep["manifest_skip_unreadable"] = mStats.Unreadable
	}
	var buf bytes.Buffer
	var tStats archive.SkipStats
	start := time.Now()
	err := archive.TarGz(&buf, ws, archive.Options{SkipStats: &tStats})
	rep["targz_ms"] = time.Since(start).Milliseconds()
	rep["targz_bytes"] = buf.Len()
	rep["targz_skip_unreadable"] = tStats.Unreadable
	if err != nil {
		rep["targz_err"] = err.Error()
		rep["targz_unreadable"] = archive.IsUnreadableFile(err)
		var ue *archive.UnreadableFileError
		if errors.As(err, &ue) {
			rep["targz_err_path"] = ue.Path
		}
	}
	// 对照：一个完全可读的工作区必须成功（证明不是所有工作区都被判死）。
	if man, err := archive.BuildWorkspaceManifest(filepath.Join(ws, "..", "okws"), archive.Options{}); err != nil {
		rep["ok_manifest_err"] = err.Error()
	} else {
		rep["ok_manifest_entries"] = len(man.Manifest)
	}
	rep["unsafe_tmp"] = unsafeWorkspaceRoot("/tmp")
	rep["unsafe_home"] = unsafeWorkspaceRoot("/home")
	rep["unsafe_normal"] = unsafeWorkspaceRoot("/tmp/some/project")
	b, _ := json.MarshalIndent(rep, "", " ")
	_ = os.WriteFile(os.Getenv("WAKE_REPORT"), append(b, '\n'), 0o644)
	fmt.Fprintf(os.Stderr, "PRESYNC-CHILD %s\n", string(b))
}

// TestWakeRetestPreSyncFastFail 编排 item 4：降权跑子角色，测“不可读文件”
// 从预同步入口返回的上界时间。main 现行语义（2da69825）：不可读条目逐条
// 跳过并计数，正常文件照常打包；旧严格失败模式（带路径 UnreadableFileError）
// 也接受。两种情况都必须有限时间返回，不能静默挂住。
func TestWakeRetestPreSyncFastFail(t *testing.T) {
	if os.Getenv("WAKE_RETEST") != "1" || os.Getenv("WAKE_ROLE") != "presync-orch" {
		t.Skip("不是 pre-sync 编排角色")
	}
	out := os.Getenv("WAKE_OUT")
	ws := filepath.Join(out, "ws-locked")
	ok := filepath.Join(out, "okws")
	for _, d := range []string{ws, ok} {
		if err := os.MkdirAll(d, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "readable.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(ws, "locked.log")
	if err := os.WriteFile(locked, []byte("secret"), 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ok, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 让 uid 1000 能进目录（父目录 root:0755 即可）。
	_ = os.Chmod(out, 0o755)
	repPath := filepath.Join(out, "presync-report.json")
	if err := os.WriteFile(repPath, []byte("{}"), 0o666); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(repPath, 0o666)
	cmd := exec.Command("setpriv", "--reuid=1000", "--regid=1000", "--clear-groups",
		os.Args[0], "-test.run=^TestWakeRetestPreSyncChild$", "-test.timeout=0")
	cmd.Env = envClean("WAKE_RETEST=1", "WAKE_ROLE=presync-child", "WAKE_WS="+ws, "WAKE_REPORT="+repPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动降权子进程: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("不可读文件场景 60s 没有返回（就是被拖住的那个 bug）")
	}
	wallMS := time.Since(start).Milliseconds()
	raw, _ := os.ReadFile(repPath)
	t.Logf("PRESYNC-WALL %dms waitErr=%v", wallMS, waitErr)
	t.Logf("PRESYNC-STDERR %s", trimForReport(stderr.String(), 800))
	t.Logf("PRESYNC-REPORT %s", trimForReport(string(raw), 1200))
	var rep struct {
		EUID                   int    `json:"euid"`
		ManifestErr            string `json:"manifest_err"`
		ManifestUnreadable     bool   `json:"manifest_unreadable"`
		ManifestErrPath        string `json:"manifest_err_path"`
		ManifestEntries        int    `json:"manifest_entries"`
		ManifestSkipUnreadable int    `json:"manifest_skip_unreadable"`
		TarGzMS                int64  `json:"targz_ms"`
		TarGzBytes             int    `json:"targz_bytes"`
		TarGzErr               string `json:"targz_err"`
		TarGzUnreadable        bool   `json:"targz_unreadable"`
		TarGzErrPath           string `json:"targz_err_path"`
		TarGzSkipUnreadable    int    `json:"targz_skip_unreadable"`
		OKEntries              int    `json:"ok_manifest_entries"`
		UnsafeTmp              bool   `json:"unsafe_tmp"`
		UnsafeHome             bool   `json:"unsafe_home"`
		UnsafeNormal           bool   `json:"unsafe_normal"`
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("子进程报告不是 JSON: %v (%s)", err, string(raw))
	}
	if rep.EUID == 0 {
		t.Fatalf("子进程仍是 root（setpriv 没生效），权限测试无效")
	}
	// main 现行语义：不可读条目逐条跳过并计数，不是整次 abort；
	// 若未来回到严格失败模式，则必须带路径。两种都算 PASS。
	strictManifest := rep.ManifestUnreadable && rep.ManifestErrPath == locked
	skipManifest := rep.ManifestErr == "" && rep.ManifestSkipUnreadable > 0 && rep.ManifestEntries == 1
	if !strictManifest && !skipManifest {
		t.Errorf("清单：应跳过不可读文件并计数（或严格模式下报带路径错误），实际 entries=%d skip=%d unreadable=%v path=%q err=%s",
			rep.ManifestEntries, rep.ManifestSkipUnreadable, rep.ManifestUnreadable, rep.ManifestErrPath, rep.ManifestErr)
	}
	strictTar := rep.TarGzUnreadable && rep.TarGzErrPath == locked
	skipTar := rep.TarGzErr == "" && rep.TarGzSkipUnreadable > 0 && rep.TarGzBytes > 0
	if !strictTar && !skipTar {
		t.Errorf("打包：应跳过不可读文件并计数（或严格模式下报带路径错误），实际 skip=%d bytes=%d unreadable=%v path=%q err=%s",
			rep.TarGzSkipUnreadable, rep.TarGzBytes, rep.TarGzUnreadable, rep.TarGzErrPath, rep.TarGzErr)
	}
	if rep.OKEntries == 0 {
		t.Errorf("对照工作区应该能生成清单，实际 entries=%d err=%s", rep.OKEntries, rep.ManifestErr)
	}
	if !rep.UnsafeTmp || !rep.UnsafeHome || rep.UnsafeNormal {
		t.Errorf("unsafeWorkspaceRoot 判定不对: /tmp=%v /home=%v /tmp/some/project=%v",
			rep.UnsafeTmp, rep.UnsafeHome, rep.UnsafeNormal)
	}
	if wallMS > 5000 {
		t.Errorf("不可读文件在预同步入口耗时 %dms，超过 5s 上界（属“被拖住”）", wallMS)
	}
	fmt.Fprintf(os.Stderr, "PRESYNC-RESULT PASS wall_ms=%d targz_ms=%d\n", wallMS, rep.TarGzMS)
}
