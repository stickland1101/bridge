package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/session"
)

// 本文件实现 R1（client 断开、host 存活）的可恢复会话。
//
// 与旧 handleSession 的本质区别：把「WS 连接」与「子进程会话」解耦。
// 旧模型一条连接 = 一个进程，断开即 SIGKILL；新模型进程是独立的 liveSession，
// 连接只是当前的 attachment，可断开、可重连、可用 resume_token + last_seen 续传。
//
// 默认关闭：只有 client 握手带 resume=1 且服务端 SessionDetachGrace>0 时才走本路径，
// 旧 client 的字节流完全不受影响（分派在 handleSession 开头）。

// outputSink 是当前 attachment 的写出器。所有写（数据帧/Seq/控制帧）经同一把锁串行，
// 避免 gorilla 的并发写 panic；写失败把 alive 置 false，后续写直接跳过。
type outputSink struct {
	mu    sync.Mutex
	conn  *websocket.Conn
	alive bool
}

func newOutputSink(conn *websocket.Conn) *outputSink {
	return &outputSink{conn: conn, alive: true}
}

func (s *outputSink) send(b []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.alive {
		return false
	}
	if err := s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		s.alive = false
		return false
	}
	if err := s.conn.WriteMessage(websocket.BinaryMessage, b); err != nil {
		s.alive = false
		return false
	}
	return true
}

func (s *outputSink) sendSeq(seq uint64) bool { return s.send(proto.SeqFrame(seq)) }

func (s *outputSink) ping() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.alive {
		_ = s.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
	}
}

func (s *outputSink) kill() {
	s.mu.Lock()
	s.alive = false
	s.mu.Unlock()
}

// liveSession 是一条与连接解耦的会话进程实体。
type liveSession struct {
	id      string
	token   string
	backend string

	mu        sync.Mutex
	state     session.State
	sink      *outputSink
	detachAt  time.Time
	exitCode  int
	exited    bool
	reaper    *time.Timer
	cleanupAt time.Duration // 进程退出后保留在 manager 中的时长，供重连查看结果
	grace     time.Duration // client 断开后的保活宽限期

	replay *session.ReplayBuffer
	cmd    *exec.Cmd
	stdin  io.WriteCloser

	onGone func() // 从 manager 移除的回调（幂等）

	doneCh chan struct{}
	once   sync.Once
}

type attachResult struct {
	Welcome proto.Welcome
	Frames  []session.SeqFrame
}

func newToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return hex.EncodeToString(b)
}

// newLiveSession 创建并启动一条会话进程。onGone 在进程退出后被延迟调用以清理注册表。
func newLiveSession(id, backend string, cfg Config, cwd string, argv []string, onGone func()) (*liveSession, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = buildEnv(nil)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	cleanup := cfg.SessionDetachGrace
	if cleanup <= 0 {
		cleanup = time.Second
	}
	ls := &liveSession{
		id:        id,
		token:     newToken(),
		backend:   backend,
		state:     session.StateActive,
		replay:    session.NewReplayBuffer(cfg.SessionReplayCap),
		cmd:       cmd,
		stdin:     stdin,
		onGone:    onGone,
		cleanupAt: cleanup,
		doneCh:    make(chan struct{}),
	}

	// 输出泵：先写 replay（有界、永不阻塞），若有 attachment 再写 WS。
	pump := func(r io.Reader, kind byte) {
		buf := make([]byte, 32<<10)
		for {
			n, readErr := r.Read(buf)
			if n > 0 {
				frame := ls.replay.Append(kind, buf[:n])
				ls.mu.Lock()
				sink := ls.sink
				ls.mu.Unlock()
				if sink != nil {
					if !sink.sendSeq(frame.Seq) || !sink.send(proto.New(kind, frame.Data)) {
						// 写失败由 attach 循环的 Read 错误收敛；这里不阻塞输出泵。
					}
				}
			}
			if readErr != nil {
				return
			}
		}
	}
	go pump(stdout, proto.TypeStdout)
	go pump(stderr, proto.TypeStderr)

	// 进程退出收敛：发 exit 帧、标记、延迟从注册表清理。
	go func() {
		waitErr := cmd.Wait()
		stdin.Close()
		code := exitCode(waitErr)
		ls.mu.Lock()
		ls.exitCode = code
		ls.exited = true
		sink := ls.sink
		ls.mu.Unlock()
		if sink != nil {
			sink.send(proto.ExitFrame(code))
		}
		ls.once.Do(func() { close(ls.doneCh) })
		// 若退出时还有 attachment（client 在线看到了 exit 帧），快速清理；
		// 若 detach 期间进程自然退出（无 attachment），保留 grace 供重连查看结果。
		delay := 200 * time.Millisecond
		if sink == nil {
			delay = ls.cleanupAt
		}
		time.Sleep(delay)
		if ls.onGone != nil {
			ls.onGone()
		}
	}()
	return ls, nil
}

// attach 把一个新连接挂到会话上，返回续传决策。
func (ls *liveSession) attach(hello proto.Hello) attachResult {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	w := proto.Welcome{SessionID: ls.id, ResumeToken: ls.token, Head: ls.replay.Head()}
	res := attachResult{Welcome: w}

	tokenOK := hello.ResumeToken == ls.token || hello.ResumeToken == "" && hello.LastSeen == 0
	frames, ok := ls.replay.Since(hello.LastSeen)
	switch {
	case !tokenOK:
		w.Resync, w.Reason = true, "bad_resume_token"
	case ls.exited:
		w.Resync, w.Reason = true, "already_exited"
	case !ok:
		w.Resync, w.Reason = true, "replay_gap"
	default:
		w.Resumed = hello.LastSeen > 0
		res.Frames = frames
	}
	res.Welcome = w
	ls.state = session.StateActive
	ls.detachAt = time.Time{}
	if ls.reaper != nil {
		ls.reaper.Stop()
		ls.reaper = nil
	}
	return res
}

func (ls *liveSession) setSink(s *outputSink) {
	ls.mu.Lock()
	old := ls.sink
	ls.sink = s
	ls.mu.Unlock()
	if old != nil {
		old.kill()
	}
}

// detach 断开 attachment：进程保活、输出进 replay、启动 grace 回收定时器。
func (ls *liveSession) detach() {
	ls.mu.Lock()
	if ls.state == session.StateDestroyed || ls.exited {
		ls.mu.Unlock()
		return
	}
	ls.state = session.StateSuspended
	ls.detachAt = time.Now()
	if ls.sink != nil {
		ls.sink.kill()
		ls.sink = nil
	}
	grace := ls.grace
	ls.mu.Unlock()

	if grace <= 0 {
		ls.destroy()
		return
	}
	ls.mu.Lock()
	if ls.reaper != nil {
		ls.reaper.Stop()
	}
	ls.reaper = time.AfterFunc(grace, func() { ls.destroy() })
	ls.mu.Unlock()
}

// grace 从配置派生，存一份便于 detach 使用。
func (ls *liveSession) setGrace(d time.Duration) { ls.grace = d }

func (ls *liveSession) writeStdin(p []byte) {
	ls.mu.Lock()
	stdin, exited := ls.stdin, ls.exited
	ls.mu.Unlock()
	if exited || stdin == nil {
		return
	}
	_, _ = stdin.Write(p)
}

func (ls *liveSession) sendCtrl(c proto.Ctrl) {
	if c.EOF {
		ls.mu.Lock()
		stdin := ls.stdin
		ls.mu.Unlock()
		if stdin != nil {
			_ = stdin.Close()
		}
	}
	if c.Signal != "" {
		if sig := signalByName(c.Signal); sig > 0 && ls.cmd.Process != nil {
			_ = syscall.Kill(-ls.cmd.Process.Pid, sig)
		}
	}
}

func (ls *liveSession) destroy() {
	ls.mu.Lock()
	if ls.state == session.StateDestroyed {
		ls.mu.Unlock()
		return
	}
	ls.state = session.StateDestroyed
	if ls.reaper != nil {
		ls.reaper.Stop()
		ls.reaper = nil
	}
	if ls.sink != nil {
		ls.sink.kill()
		ls.sink = nil
	}
	proc := ls.cmd.Process
	ls.mu.Unlock()
	if proc != nil {
		_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
	}
}

// sessionManager 按 id 管理所有 liveSession。
type sessionManager struct {
	mu       sync.Mutex
	sessions map[string]*liveSession
}

func newSessionManager() *sessionManager {
	return &sessionManager{sessions: make(map[string]*liveSession)}
}

func (m *sessionManager) put(ls *liveSession) {
	m.mu.Lock()
	m.sessions[ls.id] = ls
	m.mu.Unlock()
}
func (m *sessionManager) get(id string) *liveSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}
func (m *sessionManager) remove(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}
func (m *sessionManager) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

// handleResumableSession 是可恢复会话的 WS handler。
func (s *Server) handleResumableSession(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.AllowSession {
		http.Error(w, "sessions disabled", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	cwd, err := s.resolvePath(q.Get("cwd"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		http.Error(w, "cwd not a directory", http.StatusBadRequest)
		return
	}
	argv := q["arg"]
	if len(argv) == 0 {
		http.Error(w, "arg required", http.StatusBadRequest)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	sink := newOutputSink(conn)

	// 会话槽位（超容量排队）。静默等待，避免 queued 帧干扰 Hello 握手。
	// 旧路径通过 Welcome 帧反馈排队位置；此处 client 会重连，无需位置反馈。
	if err := s.waitSessionSlot(r.Context(), nil); err != nil {
		writeAndClose(conn, websocket.CloseTryAgainLater, "busy")
		return
	}
	defer s.releaseSession()

	// 第一条帧必须是 Hello；15s 握手超时防挂起。
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	mt, data, err := conn.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage {
		return
	}
	f, err := proto.Parse(data)
	if err != nil || f.Type != proto.TypeHello {
		sink.send(proto.WelcomeFrame(proto.Welcome{Resync: true, Reason: "hello_required"}))
		return
	}
	hello, err := proto.ParseHello(f.Data)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	var ls *liveSession
	var res attachResult

	if hello.SessionID != "" && hello.ResumeToken != "" && hello.CommandID == "" {
		// 重连：attach 到既有会话。
		ls = s.smgr.get(hello.SessionID)
		if ls == nil {
			sink.send(proto.WelcomeFrame(proto.Welcome{Resync: true, Reason: "unknown_session"}))
			return
		}
		res = ls.attach(hello)
	} else {
		// 新建会话。
		id := hello.SessionID
		if id == "" {
			id = newToken()[:16]
		}
		if s.smgr.get(id) != nil {
			sink.send(proto.WelcomeFrame(proto.Welcome{Resync: true, Reason: "duplicate_session"}))
			return
		}
		ls, err = newLiveSession(id, s.cfg.Name, s.cfg, cwd, argv, func() { s.smgr.remove(id) })
		if err != nil {
			sink.send(proto.WelcomeFrame(proto.Welcome{Resync: true, Reason: "start_failed"}))
			return
		}
		ls.setGrace(s.cfg.SessionDetachGrace)
		res = ls.attach(hello)
		s.smgr.put(ls)
	}

	if !sink.send(proto.WelcomeFrame(res.Welcome)) {
		return
	}
	for _, fr := range res.Frames {
		if !sink.sendSeq(fr.Seq) || !sink.send(proto.New(fr.Type, fr.Data)) {
			return
		}
	}
	if res.Welcome.Resync {
		if !sink.send(proto.SnapshotFrame(proto.Snapshot{SessionID: ls.id, Head: res.Welcome.Head})) {
			return
		}
	}
	ls.mu.Lock()
	exited, code := ls.exited, ls.exitCode
	ls.mu.Unlock()
	if exited {
		sink.send(proto.ExitFrame(code))
		return
	}

	ls.setSink(sink)
	defer ls.detach()

	// 保活 ping（25s < nginx proxy_read_timeout）。
	pingStop := make(chan struct{})
	defer close(pingStop)
	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-pingStop:
				return
			case <-t.C:
				sink.ping()
			}
		}
	}()

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				logf("resumable session idle-reap id=%s", ls.id)
			}
			return
		}
		if mt != websocket.BinaryMessage {
			continue
		}
		f, err := proto.Parse(data)
		if err != nil {
			continue
		}
		switch f.Type {
		case proto.TypeStdin:
			ls.writeStdin(f.Data)
		case proto.TypeCtrl:
			var c proto.Ctrl
			if json.Unmarshal(f.Data, &c) == nil {
				ls.sendCtrl(c)
			}
		case proto.TypeHeartbeat:
			hb, err := proto.ParseHeartbeat(f.Data)
			if err == nil {
				sink.send(proto.HeartbeatFrame(proto.Heartbeat{TS: hb.TS, RTT: time.Now().UnixNano() - hb.TS}))
			}
		}
	}
}
