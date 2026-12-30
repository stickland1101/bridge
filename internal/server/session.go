package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/metrics"
	"github.com/stickland1101/bridge/internal/platform"
	"github.com/stickland1101/bridge/internal/procutil"
	"github.com/stickland1101/bridge/internal/proto"
	lifecycle "github.com/stickland1101/bridge/internal/session"
	sessiontmp "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/sysprobe"
)

// 会话引擎：一个长驻子进程（pi agent）+ 零或一条 WebSocket 附件。
//
// 核心是把「进程」和「连接」彻底分开：
//
//	子进程 stdout/stderr ──► 输出环（按字节封顶）──► 当前附件的写协程 ──► WS
//	WS ──► 附件的读循环 ──► stdin 队列（有界）──► stdin 写协程 ──► 子进程
//
// 进程只和环/队列打交道，从不直接碰网络；连接可以断、可以换，环里的数据还在。
//
// 无损与有界同时成立靠的是「确认」：环只淘汰已确认的帧，环满且队首未确认时
// 暂停读管道——背压一路传回子进程，而不是丢数据或无限堆内存。
//   - 协议 2 的客户端显式发 Ack：确认 = 对方真的输出了。
//   - 协议 1 / 旧式客户端不会发 Ack：写进 WS 即视为确认（与旧实现等价）。
//
// 两种客户端共用这一套实现，差别只有三个开关：
//
//	旧式（无 resume=1 或未配置 grace）：首帧 Meta，不发 Seq，断开即回收。
//	可恢复：Hello/Welcome 握手，每帧带 Seq，断开后保活 grace 等待重连。

const (
	defaultReplayBytes = 2 << 20 // 每会话输出环上限
	minReplayBytes     = 64 << 10
	maxStdinQueue      = 1 << 20 // 每会话 stdin 队列上限

	helloTimeout = 15 * time.Second
	wsWriteWait  = 30 * time.Second
)

type outFrame struct {
	kind byte
	data []byte
}

type session struct {
	srv       *Server
	id        string
	token     string
	commandID string // 创建该会话的 command_id；用于 Welcome 丢失后的幂等重试
	cwd       string
	cmdline   string // 脱敏后的命令行，仅用于展示
	trace     string // 控制面提交时带的短 trace id（可空）
	created   time.Time
	p         *proc
	resumable bool
	grace     time.Duration
	capBytes  int
	pumps     sync.WaitGroup

	mu   sync.Mutex
	cond *sync.Cond // 任何状态变化都 Broadcast：新帧、确认、附件更替、退出、销毁

	// 输出环：frames[start:] 是保留的帧，frames[start] 的序号是 base。
	frames []outFrame
	start  int
	base   uint64
	head   uint64 // 最后分配的序号
	acked  uint64 // 客户端已确认的最大序号
	bytes  int

	att       *attachment
	detachGen uint64 // 每次 detach 自增，让过期的回收定时器自己作废

	// 冻结（SIGSTOP）相关：宽限期过后进程还活着就冻住而不是杀掉。
	// 冻结期间不占会话槽位，重连时 SIGCONT 续传——执行端掉线半小时回来，
	// 命令还在原来的进度上，而不是"会话没了"。
	frozen   bool
	frozenAt time.Time
	slotHeld bool // 是否占着会话槽位（冻结时归还，重连时再要）

	exited    bool // 进程已退出且两条输出管道都已读完
	code      int
	delivered bool // exit 帧已送达某个客户端
	destroyed bool

	stdinQ     [][]byte
	stdinBytes int
	stdinOff   uint64 // 已收下的 stdin 总字节数
	stdinEOF   bool

	// 生命周期记账。state 不是独立存储的：它由上面的事实（destroyed / exited / att）
	// 推导，last 只是"上次记录到的状态"，用来发现并校验每一次转换。
	last       lifecycle.State
	attaches   int // 累计接入次数
	detachedAt time.Time
	endReason  string
}

// illegalTransitions 统计违反状态机的转换。正常永远是 0；测试结束时会断言这一点。
var illegalTransitions atomic.Int64

// stateLocked 由事实推导当前状态。
func (s *session) stateLocked() lifecycle.State {
	switch {
	case s.destroyed:
		return lifecycle.StateDestroyed
	case s.exited:
		return lifecycle.StateExited
	case s.att != nil:
		return lifecycle.StateActive
	default:
		return lifecycle.StateSuspended
	}
}

// noteLocked 在任何可能改变状态的修改之后调用：记录转换并按状态机校验。
func (s *session) noteLocked(why string) {
	now := s.stateLocked()
	if now == s.last {
		return
	}
	if !lifecycle.CanTransition(s.last, now) {
		illegalTransitions.Add(1)
		logf("BUG session illegal transition backend=%s id=%s %s -> %s (%s)", s.srv.cfg.Name, s.id, s.last, now, why)
	}
	switch now {
	case lifecycle.StateSuspended:
		s.detachedAt = time.Now()
	case lifecycle.StateActive:
		s.detachedAt = time.Time{}
	case lifecycle.StateDestroyed:
		if s.endReason == "" {
			s.endReason = why
		}
	}
	s.last = now
}

// info 返回生命周期快照。
func (s *session) info() proto.SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	in := proto.SessionInfo{
		ID: s.id, State: string(s.stateLocked()), Resumable: s.resumable,
		PID: s.p.pid, Cwd: s.cwd, Cmd: s.cmdline,
		CreatedAt: s.created.Unix(), AgeS: int64(now.Sub(s.created).Seconds()),
		Attached: s.att != nil, Attaches: s.attaches,
		OutSeq: s.head, OutAcked: s.acked, OutBytes: s.bytes, StdinOff: s.stdinOff,
	}
	if s.att == nil && !s.detachedAt.IsZero() && !s.destroyed {
		d := now.Sub(s.detachedAt)
		in.DetachedS = int64(d.Seconds())
		in.Frozen = s.frozen
		if s.frozen {
			// 冻结的会话不再有 grace 倒计时，等的是 suspend TTL。
			if left := s.srv.cfg.SessionSuspendTTL - now.Sub(s.frozenAt); left > 0 {
				in.GraceLeftS = int64(left.Seconds()) + 1
			}
		} else if left := s.grace - d; left > 0 {
			in.GraceLeftS = int64(left.Seconds()) + 1
		}
	}
	if s.exited {
		code := s.code
		in.ExitCode = &code
	}
	return in
}

// attachment 是会话当前的那条连接。
type attachment struct {
	conn     *websocket.Conn
	ackMode  bool   // 客户端会发 Ack（协议 2）
	seqMode  bool   // 数据帧前发 Seq 帧（可恢复路径）
	preamble []byte // 写协程启动后先发的帧（旧式路径的 Meta）
	next     uint64 // 下一个要发的序号；由 session.mu 保护
	closed   bool   // 已被替换或断开；由 session.mu 保护

	wmu      sync.Mutex // 串行化 WriteMessage（写协程 + 心跳应答）
	extend   func()     // 续命：收到帧/pong、发出数据时调用
	done     chan struct{}
	shutOnce sync.Once
	written  chan struct{} // 写协程退出时关闭

	// lastActive 是最近一次“对端还活着”的 UnixNano（收到帧/pong 时由 extend 刷新）。
	// detach 日志用它算 last_active_ago：与客户端的 last_frame_ago 对照，
	// 就能判断 1006 是“两端同时死”（共享传输断了）还是“只有一端先看到断开”。
	lastActive atomic.Int64
}

func newAttachment(conn *websocket.Conn) *attachment {
	return &attachment{
		conn:    conn,
		next:    1,
		extend:  func() {},
		done:    make(chan struct{}),
		written: make(chan struct{}),
	}
}

func (a *attachment) write(b []byte) error {
	a.wmu.Lock()
	defer a.wmu.Unlock()
	_ = a.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
	return a.conn.WriteMessage(websocket.BinaryMessage, b)
}

func (a *attachment) shut() {
	a.shutOnce.Do(func() {
		close(a.done)
		_ = a.conn.Close()
	})
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// ---- 输出环 ----

// appendOutput 由管道泵调用。环满且队首未确认时阻塞（背压）；会话销毁后丢弃。
func (s *session) appendOutput(kind byte, p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.destroyed && !s.makeRoomLocked(len(p)) {
		s.cond.Wait()
	}
	if s.destroyed {
		return
	}
	s.frames = append(s.frames, outFrame{kind: kind, data: append([]byte(nil), p...)})
	s.head++
	s.bytes += len(p)
	s.cond.Broadcast()
}

// makeRoomLocked 淘汰已确认的旧帧，直到放得下 need 字节。放不下返回 false。
func (s *session) makeRoomLocked(need int) bool {
	for s.bytes+need > s.capBytes && s.start < len(s.frames) && s.base <= s.acked {
		s.bytes -= len(s.frames[s.start].data)
		s.frames[s.start] = outFrame{}
		s.start++
		s.base++
	}
	if s.start > 64 && s.start*2 >= len(s.frames) {
		n := copy(s.frames, s.frames[s.start:])
		for i := n; i < len(s.frames); i++ {
			s.frames[i] = outFrame{}
		}
		s.frames = s.frames[:n]
		s.start = 0
	}
	// 环空时总能放下一帧，哪怕它比上限还大。
	return s.bytes+need <= s.capBytes || s.start == len(s.frames)
}

func (s *session) ack(a *attachment, seq uint64) {
	s.mu.Lock()
	if s.att == a && seq > s.acked {
		if seq > s.head {
			seq = s.head
		}
		s.acked = seq
		s.cond.Broadcast()
	}
	s.mu.Unlock()
}

// ---- stdin ----

// pushStdin 收下一块输入。队列满时阻塞读循环（背压到客户端）；
// 只有当前附件的输入才算数，保证 stdinOff 与"谁在发"严格对应。
func (s *session) pushStdin(a *attachment, p []byte) (uint64, bool) {
	if len(p) == 0 {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.att == a && !s.exited && !s.destroyed && !s.stdinEOF &&
		s.stdinBytes > 0 && s.stdinBytes+len(p) > maxStdinQueue {
		s.cond.Wait()
	}
	if s.att != a || s.exited || s.destroyed || s.stdinEOF {
		return 0, false
	}
	s.stdinQ = append(s.stdinQ, p)
	s.stdinBytes += len(p)
	s.stdinOff += uint64(len(p))
	s.cond.Broadcast()
	return s.stdinOff, true
}

func (s *session) closeStdin() {
	s.mu.Lock()
	s.stdinEOF = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

// stdinLoop 是唯一向子进程 stdin 写数据的协程：子进程不读时只有它被卡住，
// 读循环照常处理 ping/pong 与控制帧。
func (s *session) stdinLoop() {
	defer s.p.stdin.Close()
	for {
		s.mu.Lock()
		for len(s.stdinQ) == 0 && !s.stdinEOF && !s.exited && !s.destroyed {
			s.cond.Wait()
		}
		if len(s.stdinQ) == 0 || s.exited || s.destroyed {
			s.mu.Unlock()
			return
		}
		chunk := s.stdinQ[0]
		s.stdinQ[0] = nil
		s.stdinQ = s.stdinQ[1:]
		s.stdinBytes -= len(chunk)
		s.cond.Broadcast()
		s.mu.Unlock()

		if _, err := s.p.stdin.Write(chunk); err != nil {
			// 子进程关了 stdin：后续输入没有去处，停止接收。
			s.mu.Lock()
			s.stdinEOF = true
			s.stdinQ, s.stdinBytes = nil, 0
			s.cond.Broadcast()
			s.mu.Unlock()
			return
		}
	}
}

// ---- 生命周期 ----

// run 等待进程退出并收尾。每个会话恰好一个。
func (s *session) run() {
	waitErr := s.p.cmd.Wait()
	s.releaseSlot() // 槽位跟进程走：进程没了才还（冻结期间可能已经还过）
	s.p.expireAfterExit()
	s.pumps.Wait()

	s.mu.Lock()
	s.exited = true
	s.code = exitCode(waitErr)
	s.noteLocked("process exited")
	s.cond.Broadcast()
	s.mu.Unlock()
	// 冻结会话可能刚被 thaw 重新拿回槽位；进程已退出，必须归还。
	s.releaseSlot()
	s.mu.Lock()
	// 等 exit 帧送达，或会话被销毁（无人认领直到 grace 到期）。
	// 不变式：没有附件时必有回收定时器在走，所以这里不会永远等下去。
	for !s.delivered && !s.destroyed {
		s.cond.Wait()
	}
	att := s.att
	s.att = nil
	why := "exit unclaimed"
	if s.delivered {
		why = "exit delivered"
	}
	s.destroyed = true
	s.noteLocked(why)
	reason, attaches := s.endReason, s.attaches
	s.cond.Broadcast()
	s.mu.Unlock()
	// 进程可能恰好在这时被 thaw：thaw 先看到未销毁并抢到一个槽位，
	// 而 run 的第一次 releaseSlot 已经执行过。这里再还一次（幂等），
	// 否则被解冻的已退出会话会永久占着槽位。
	s.releaseSlot()

	if att != nil {
		att.shut()
	}
	_ = s.p.stdin.Close()
	// 墓碑：进程退出时给进程树拍快照，供孤儿扫描复查（见 orphan.go）。
	// 必须在 terminateGroup 之前：杀完之后后代要么死了、要么被重挂到 PID 1。
	s.srv.smgr.recordTombstone(s.id, s.p.pid, snapshotSessionTree(s.p.pid))
	if groupAlive(s.p.pid) {
		terminateGroup(s.p.pid) // 进程走了但组里还有遗留的子孙
	}
	s.srv.smgr.remove(s)
	metrics.SessionEnded()
	logf("session end backend=%s pid=%d code=%d cwd=%s id=%s reason=%q attaches=%d age=%s trace=%s",
		s.srv.cfg.Name, s.p.pid, s.code, s.cwd, s.id, reason, attaches,
		time.Since(s.created).Round(time.Second), s.trace)
}

// destroy 终止会话：进程组先 TERM 后 KILL，环与队列作废。
// A 级直接销毁（见 orphan.go destroyEscaped）：拍完墓碑、terminateGroup 杀完
// leader 进程组后，同步按快照逐 pid 补杀逃出 leader 进程组的进程，不等 60 秒扫描。
// 8787 预检：共享 8787 的 pgid 若与本会话的 pgid 碰上，说明快照错了，
// 整单销毁中止并告警——宁可泄漏本会话的进程，也不杀共享 8787。
// B 级文件删除不在此列（归属命名契约未落地，见 orphan.go 文件头）。
func (s *session) destroy(why string) {
	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		return
	}
	s.destroyed = true
	s.noteLocked(why)
	exited := s.exited
	frozen := s.frozen
	s.frozen = false
	att := s.att
	s.att = nil
	s.cond.Broadcast()
	s.mu.Unlock()

	if att != nil {
		att.shut()
	}
	// 墓碑：destroy 时刻给进程树拍快照，供孤儿扫描复查（见 orphan.go）。
	// 必须在 terminateGroup 之前；与 run() 的埋点幂等（同一 sessionID 只记一次）。
	// 快照留下来给 destroyEscaped 用（识别逃出 leader 进程组的进程）。
	snap := snapshotSessionTree(s.p.pid)
	s.srv.smgr.recordTombstone(s.id, s.p.pid, snap)
	if !exited {
		logf("session destroy backend=%s pid=%d id=%s reason=%s", s.srv.cfg.Name, s.p.pid, s.id, why)
		if frozen {
			// 停住的进程收不到 TERM（信号会挂着），先 CONT 让它能退出。
			_ = procutil.ResumeGroup(s.p.pid)
		}
		// 8787 预检：共享 8787 的 pgid 永远不应出现在本会话的快照里；
		// 一旦出现，说明快照错了，整单销毁中止并告警。
		table := scanProcTable()
		aborted := false
		if table != nil && snap != nil {
			pgids := shared8787Pgids(table, snap)
			if pgids[s.p.pid] {
				aborted = true
			} else {
				for pgid := range pgids {
					if snap.pgids[pgid] {
						aborted = true
						break
					}
				}
			}
			if aborted {
				logf("destroy abort: shared 8787 pgid collision backend=%s id=%s leader=%d", s.srv.cfg.Name, s.id, s.p.pid)
			}
		}
		if !aborted {
			terminateGroup(s.p.pid)
			killed, skipped, truncated := s.srv.destroyEscaped(s.id, s.p.pid, snap, table)
			// 审计日志：每条 destroy 必记，结构化一行。
			logf("destroy cleanup backend=%s id=%s leader=%d reason=%s dry_run=%v escaped_killed=%d escaped_skipped=%d truncated=%v", s.srv.cfg.Name, s.id, s.p.pid, why, s.srv.cfg.DestroyDryRun, killed, skipped, truncated)
		}
		// 预检中止也记一次：中止本身就是需要被看见的销毁事件。
		// 残留已记入墓碑，60 秒扫描会按原判定复查（8787 组会被跳过）。
		metrics.DestroyTotal()
	}
	s.releaseSlot()
	_ = s.p.stdin.Close()
}

// attach 把 a 设为当前附件，顶替旧的。会话已销毁时返回 false。
func (s *session) attach(a *attachment) bool {
	s.mu.Lock()
	if s.destroyed {
		s.mu.Unlock()
		return false
	}
	old := s.att
	if old != nil {
		old.closed = true
	}
	s.att = a
	s.attaches++
	s.detachGen++ // 作废在途的回收定时器
	s.noteLocked("attach")
	wasFrozen := s.frozen
	s.cond.Broadcast()
	s.mu.Unlock()
	if wasFrozen {
		s.thaw()
	} else {
		// 冻结标记可能与真实进程状态脱节：freeze 置位解锁后才发 SIGSTOP，
		// 期间 attach 的 thaw 先发 SIGCONT（空操作）再被 STOP 追上；外部
		// Ctrl-Z/调试器 SIGSTOP 也不经过 frozen 标记。SIGCONT 对运行中的
		// 进程幂等，attach 时以真实进程状态为准，不再只看 frozen 布尔。
		_ = procutil.ResumeGroup(s.p.pid)
	}
	if old != nil {
		old.shut()
	}
	return true
}

// detach 断开附件 a。只有 a 仍是当前附件时才影响会话——
// 旧连接的协程晚退出，不能把后来接上的新连接踢掉。
func (s *session) detach(a *attachment, why string) {
	s.mu.Lock()
	a.closed = true
	current := s.att == a
	if current {
		s.att = nil
		s.noteLocked("detach: " + why)
	}
	done := s.delivered || s.destroyed
	var gen uint64
	if current && !done {
		s.detachGen++
		gen = s.detachGen
	}
	s.cond.Broadcast()
	s.mu.Unlock()
	a.shut()

	if !current || done {
		return
	}
	if s.grace <= 0 {
		s.destroy(why)
		return
	}
	// reason 里已带原始错误（含 "close 1006 (abnormal closure)" 这类文本）；
	// trace 用于与控制面 tasks.jsonl / acp-remote 日志对上同一条会话。
	ago := "n/a"
	if v := a.lastActive.Load(); v != 0 {
		ago = time.Since(time.Unix(0, v)).Round(time.Millisecond).String()
	}
	logf("session detached backend=%s pid=%d id=%s reason=%s grace=%s trace=%s last_active_ago=%s", s.srv.cfg.Name, s.p.pid, s.id, why, s.grace, s.trace, ago)
	go s.reclaim(gen)
}

// releaseSlot 归还会话槽位，幂等：冻结与进程退出都可能走到这里。
func (s *session) releaseSlot() {
	s.mu.Lock()
	held := s.slotHeld
	s.slotHeld = false
	s.mu.Unlock()
	if held {
		s.srv.releaseSession()
	}
}

// reclaim 在宽限期结束时决定这条会话的下场：
//
//   - 已经重连/销毁/进程退出：什么都不做（detachGen 变了）；
//   - 进程还活着且允许冻结：SIGSTOP 冻住、归还槽位，再等一个更长的 TTL；
//   - 否则：销毁（TERM→KILL）。
//
// 冻结而不是杀，是因为"执行端掉线"多数是网络问题：进程本身没事，杀掉等于用户的
// 工作白做。冻住既省 CPU，又让出槽位给新会话。
func (s *session) reclaim(gen uint64) {
	timer := time.NewTimer(s.grace)
	defer timer.Stop()
	<-timer.C

	s.mu.Lock()
	stale := s.att != nil || s.detachGen != gen || s.destroyed
	exited := s.exited
	s.mu.Unlock()
	if stale {
		return
	}

	ttl := s.srv.cfg.SessionSuspendTTL
	if ttl > 0 && !exited && s.srv.canFreeze() {
		s.freeze(gen)
		return
	}
	s.destroy("detach grace expired")
}

// freeze 冻结会话：SIGSTOP 整个进程组，归还槽位，起一个 TTL 定时器。
func (s *session) freeze(gen uint64) {
	s.mu.Lock()
	if s.frozen || s.destroyed || s.att != nil || s.exited || s.detachGen != gen {
		s.mu.Unlock()
		return
	}
	s.frozen = true
	s.frozenAt = time.Now()
	s.mu.Unlock()

	if err := procutil.SuspendGroup(s.p.pid); err != nil {
		// 进程刚走：不算冻结，让 run() 正常收尾。
		s.mu.Lock()
		s.frozen = false
		s.mu.Unlock()
		return
	}
	// 置 frozen 解锁到 SIGSTOP 落地之间，attach 可能已经接进来并 thaw：
	// 那次 SIGCONT 发生在 STOP 之前，是空操作。STOP 落地后必须复核；
	// 若会话已重新 attach / 标记已清除 / 已销毁，立即 SIGCONT 撤销冻结，
	// 且不归还槽位，避免留下 attached + stopped + frozen=false 的僵尸。
	s.mu.Lock()
	aborted := s.att != nil || s.destroyed || s.exited || !s.frozen || s.detachGen != gen
	if aborted {
		s.frozen = false
	}
	s.mu.Unlock()
	if aborted {
		_ = procutil.ResumeGroup(s.p.pid)
		return
	}
	s.releaseSlot() // 冻住的会话不占槽位：新会话可以进来
	ttl := s.srv.cfg.SessionSuspendTTL
	logf("session frozen backend=%s pid=%d id=%s grace=%s ttl=%s（进程保活，槽位已归还）",
		s.srv.cfg.Name, s.p.pid, s.id, s.grace, ttl)
	time.AfterFunc(ttl, func() {
		s.mu.Lock()
		stale := s.att != nil || s.detachGen != gen || s.destroyed || !s.frozen
		s.mu.Unlock()
		if stale {
			return
		}
		logf("session thaw-timeout backend=%s pid=%d id=%s ttl=%s", s.srv.cfg.Name, s.p.pid, s.id, ttl)
		s.destroy("suspend ttl expired")
	})
}

// thaw 解冻会话（重连时调用）：SIGCONT 并尽力要回一个槽位。
func (s *session) thaw() {
	s.mu.Lock()
	if !s.frozen {
		s.mu.Unlock()
		return
	}
	s.frozen = false
	needSlot := !s.slotHeld
	s.mu.Unlock()

	_ = procutil.ResumeGroup(s.p.pid)
	if needSlot {
		if s.srv.tryAcquireSessionSlot() {
			s.mu.Lock()
			// 拿槽位期间进程可能已经退出/会话被销毁；此时不能再把
			// slotHeld 设回 true，否则 run() 的 releaseSlot 已经跑过，
			// 这个槽位就永远回不来了。
			if s.destroyed || s.exited {
				s.mu.Unlock()
				s.srv.releaseSession()
			} else {
				s.slotHeld = true
				s.mu.Unlock()
			}
		} else {
			// 容量不够也让原主回来：把在跑的会话挡在门外，比多占一点内存更糟。
			logf("session thaw-noslot backend=%s pid=%d id=%s（已恢复，暂不计入槽位）",
				s.srv.cfg.Name, s.p.pid, s.id)
		}
	}
	logf("session thawed backend=%s pid=%d id=%s", s.srv.cfg.Name, s.p.pid, s.id)
}

// writeLoop 把环里的帧按序发给附件 a，进程结束后补发 exit 帧。
func (s *session) writeLoop(a *attachment) {
	defer close(a.written)
	if a.preamble != nil {
		if err := a.write(a.preamble); err != nil {
			s.detach(a, "write: "+err.Error())
			return
		}
	}
	for {
		s.mu.Lock()
		for !a.closed && !s.destroyed && a.next > s.head && !s.exited {
			s.cond.Wait()
		}
		if a.closed || s.destroyed {
			s.mu.Unlock()
			return
		}
		if a.next > s.head { // 已退出且全部发完
			code := s.code
			s.mu.Unlock()
			s.finish(a, code)
			return
		}
		if a.next < s.base {
			a.next = s.base // 不发 Ack 的客户端落后太多，缺口内的帧已被淘汰
		}
		seq := a.next
		f := s.frames[s.start+int(seq-s.base)]
		s.mu.Unlock()

		var err error
		if a.seqMode {
			err = a.write(proto.SeqFrame(seq))
		}
		if err == nil {
			err = a.write(proto.New(f.kind, f.data))
		}
		if err != nil {
			s.detach(a, "write: "+err.Error())
			return
		}
		a.extend() // 有输出即活跃，为静默后突然吐结果的长任务续命

		s.mu.Lock()
		a.next = seq + 1
		if !a.ackMode && seq > s.acked {
			s.acked = seq
			s.cond.Broadcast()
		}
		s.mu.Unlock()
	}
}

// finish 发 exit 帧并正常关闭连接。
func (s *session) finish(a *attachment, code int) {
	if err := a.write(proto.ExitFrame(code)); err != nil {
		s.detach(a, "write exit: "+err.Error())
		return
	}
	s.mu.Lock()
	s.delivered = true
	a.closed = true
	if s.att == a {
		s.att = nil // 由这里自己体面地关连接，run 不必再来关
		s.noteLocked("exit delivered")
	}
	s.cond.Broadcast()
	s.mu.Unlock()
	_ = a.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	// 留一点时间让 exit 帧与 close 帧穿过中间层再断开。
	time.Sleep(50 * time.Millisecond)
	a.shut()
}

// ---- 注册表 ----

type sessionManager struct {
	mu       sync.Mutex
	sessions map[string]*session
	// tombs 是已销毁会话的墓碑（destroy 时刻的进程树快照），供孤儿扫描复查。
	// 只保留最近 64 条、TTL 24h；serve 重启即丢（v1 不持久化）。见 orphan.go。
	tombs map[string]*tombstone
}

func newSessionManager() *sessionManager {
	return &sessionManager{sessions: make(map[string]*session)}
}

func (m *sessionManager) get(id string) *session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

func (m *sessionManager) remove(s *session) {
	m.mu.Lock()
	if m.sessions[s.id] == s {
		delete(m.sessions, s.id)
	}
	m.mu.Unlock()
}

// count 返回存活的可恢复会话数（health 的 resumable_sessions）。
func (m *sessionManager) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sessions {
		if s.resumable {
			n++
		}
	}
	return n
}

// countState 返回处于某个状态的会话数。
func (m *sessionManager) countState(st lifecycle.State) int {
	n := 0
	for _, s := range m.all() {
		s.mu.Lock()
		if s.stateLocked() == st {
			n++
		}
		s.mu.Unlock()
	}
	return n
}

func (m *sessionManager) all() []*session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s)
	}
	return out
}

var errDuplicate = errors.New("duplicate session")

// startSession 启动子进程并登记会话，first 是它的第一条附件——会话一出生就是
// ACTIVE，不存在"有进程但还没人接"的中间态。调用方必须已经拿到会话槽位；
// 失败时槽位由本函数归还，成功后由 run 在进程退出时归还。
func (s *Server) startSession(id, token, commandID, cwd string, argv []string, trace string, resumable bool, env map[string]string, first *attachment) (*session, error) {
	if id == "" {
		id = newID()
	}
	// 会话专属临时目录：Windows 原生 serve 没有 POSIX wrapper，只能在这里
	// 直接写进子进程环境；同机多会话不再共用 %TEMP%。建目录失败只降级。
	extraEnv := mergeSessionEnv(s.sessionTmpEnv(id), env)
	// Real credential spawn gate at session start. It runs before the session
	// manager lock and before startProc; a rejection releases the slot and
	// returns an explicit start error (never falls back to a static PAT).
	spawnEnv, cerr := s.prepareSpawnEnv(context.Background(), credgate.SpawnRequest{
		Kind: "session", Lane: trace, Argv: argv, ExtraEnv: extraEnv,
	})
	if cerr != nil {
		s.releaseSession()
		return nil, cerr
	}
	s.smgr.mu.Lock()
	if s.smgr.sessions[id] != nil {
		// 必须先放掉 smgr.mu 再还槽位：releaseSession 会拿 qmu，而
		// tryAcquireSessionSlot 持有 qmu 时会调用 effectiveMaxSessions()，
		// 后者要拿 smgr.mu 遍历会话。两把锁反向持有就是死锁。
		s.smgr.mu.Unlock()
		s.releaseSession()
		return nil, errDuplicate
	}
	p, err := startProc(argv, cwd, spawnEnv)
	if err != nil {
		s.smgr.mu.Unlock()
		s.releaseSession()
		return nil, err
	}
	if token == "" {
		token = newID()
	}
	cmdline := sysprobe.SanitizeCmd(strings.Join(argv, " "))
	if len(cmdline) > 160 {
		cmdline = cmdline[:160] + "…"
	}
	sess := &session{
		srv: s, id: id, token: token, commandID: commandID, cwd: cwd, p: p,
		cmdline: cmdline, trace: trace, created: time.Now(),
		resumable: resumable,
		capBytes:  s.cfg.SessionReplayBytes,
		base:      1,
		last:      lifecycle.StateQueued,
		att:       first,
		attaches:  1,
		slotHeld:  true, // 调用方已经拿到槽位
	}
	if resumable {
		sess.grace = s.cfg.SessionDetachGrace
	}
	sess.cond = sync.NewCond(&sess.mu)
	sess.mu.Lock()
	sess.noteLocked("start")
	sess.mu.Unlock()
	s.smgr.sessions[id] = sess
	s.smgr.mu.Unlock()
	metrics.SessionStarted() // 与 run() 终点的 SessionEnded 严格配对
	logf("session start backend=%s pid=%d id=%s resumable=%v cwd=%s trace=%s",
		s.cfg.Name, p.pid, id, resumable, cwd, trace)

	sess.pumps.Add(2)
	go func() {
		defer sess.pumps.Done()
		// 工具结果 wire 侧截断：入环/上隧道前有界化（wirecap.go，env 默认开）。
		wc := newWireCapper(id)
		if wc == nil {
			pumpPipe(p.stdout, func(b []byte) { sess.appendOutput(proto.TypeStdout, b) })
			return
		}
		pumpPipe(p.stdout, func(b []byte) {
			if out := wc.feed(b); len(out) > 0 {
				sess.appendOutput(proto.TypeStdout, out)
			}
		})
		if out := wc.flush(); len(out) > 0 {
			sess.appendOutput(proto.TypeStdout, out)
		}
		st := wc.stats()
		logf("wirecap session=%s lines=%d tool_lines=%d truncated=%d omitted=%d in=%d out=%d overflow=%d",
			id, st.Lines, st.ToolLines, st.Truncated, st.OmittedBytes, st.InBytes, st.OutBytes, wc.overflow)
		wc.proc.Close()
	}()
	go func() {
		defer sess.pumps.Done()
		pumpPipe(p.stderr, func(b []byte) { sess.appendOutput(proto.TypeStderr, b) })
	}()
	go sess.stdinLoop()
	go sess.run()
	return sess, nil
}

// mergeSessionEnv 合并会话专属 env 与嵌套 env：会话专属 TMP/TEMP/TMPDIR
// 优先，调用方同名键不覆盖隔离目录。
func mergeSessionEnv(base, env map[string]string) map[string]string {
	clean := sanitizeSessionEnv(env)
	if len(clean) == 0 {
		return base
	}
	if base == nil {
		base = map[string]string{}
	}
	for k, v := range clean {
		if _, reserved := base[k]; !reserved {
			base[k] = v
		}
	}
	return base
}

// sanitizeSessionEnv 过滤嵌套 env：只接受合法变量名/无 NUL 值，并限制
// 键数与总字节，避免异常 Hello 把子进程环境污染或撑爆。
func sanitizeSessionEnv(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	total := 0
	for k, v := range in {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, '\x00') {
			continue
		}
		valid := true
		for i, r := range k {
			if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9')) {
				valid = false
				break
			}
		}
		if !valid || len(out) >= 64 || total+len(k)+len(v) > 32<<10 {
			continue
		}
		out[k] = v
		total += len(k) + len(v)
	}
	return out
}

// sessionTmpEnv 返回会话专属的 TMP/TEMP/TMPDIR。目录建在 pi sessions 根下，
// 与其他会话隔离；失败返回 nil，让子进程继续用平台默认临时目录。
func (s *Server) sessionTmpEnv(id string) map[string]string {
	home := s.cfg.ChildHome
	if home == "" {
		home = defaultChildHome()
	}
	dir := sessiontmp.DirFor(piSessionDirFor(piAgentDirFor(home)), id)
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		logf("SESSION-TMP-MKDIR-FAIL dir=%s err=%v（TEMP 保持执行端默认，继续建会话）", dir, err)
		return nil
	}
	return sessiontmp.Env(dir)
}

// Close 终止所有会话（执行端退出时调用），避免把子进程留成孤儿。
func (s *Server) Close() {
	s.stopOrphanSweeper()
	for _, sess := range s.smgr.all() {
		sess.destroy("server shutdown")
	}
}

// LiveSessions 返回尚未销毁的会话数（含冻结、断线保活、已退出待回收）。
// serve 的 watchdog 用它判断“现在退出会不会丢会话”：只要还有一条，就继续
// 重连而不是让 systemd 杀死整个 cgroup。
func (s *Server) LiveSessions() int {
	n := 0
	for _, sess := range s.smgr.all() {
		sess.mu.Lock()
		dead := sess.destroyed
		sess.mu.Unlock()
		if !dead {
			n++
		}
	}
	return n
}

// ---- HTTP 入口 ----

// handleSession 建立一条双工 stdio 会话（pi agent 走这里）。
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.AllowSession {
		http.Error(w, "sessions disabled", http.StatusForbidden)
		return
	}
	// 会话就是持久的命令执行：只读模式必须一并拒绝，否则 -read-only 形同虚设。
	if s.cfg.ReadOnly {
		http.Error(w, "read-only backend", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	cwd, err := s.resolvePath(q.Get("cwd"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	// 轮转后的全新运行时 /work 可能为空：目录不存在时就地创建，而不是 400。
	// resolvePath 已把路径限定在 AllowedRoots 内；只读/会话禁用检查在前。
	// 与 handleFSPut 的 MkdirAll 同款语义；建失败才 400；已存在文件仍 400。
	if st, err := os.Stat(cwd); err != nil {
		if os.IsNotExist(err) {
			if mkerr := os.MkdirAll(cwd, 0o755); mkerr != nil {
				http.Error(w, mkerr.Error(), http.StatusBadRequest)
				return
			}
			logf("session cwd created: %s", cwd)
		} else {
			http.Error(w, "cwd not a directory", http.StatusBadRequest)
			return
		}
	} else if !st.IsDir() {
		http.Error(w, "cwd not a directory", http.StatusBadRequest)
		return
	}
	argv := q["arg"]
	if len(argv) == 0 {
		http.Error(w, "arg required", http.StatusBadRequest)
		return
	}
	// 可恢复路径需要双方同意：客户端带 resume=1，服务端配置了 grace。
	// 否则走旧式帧序列，旧 client / 旧部署字节级兼容。
	resumable := q.Get("resume") == "1" && s.cfg.SessionDetachGrace > 0
	trace := cleanTrace(q.Get("trace"))

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade 已写好响应
	}
	defer conn.Close()
	conn.SetReadLimit(proto.MaxFrame + 1024)

	if resumable {
		s.serveResumable(conn, cwd, argv, trace)
	} else {
		s.serveLegacy(conn, cwd, argv, trace)
	}
}

// waitSlot 排队等会话槽位，期间用 notify 向客户端反馈位置（notify 可为 nil）。
func (s *Server) waitSlot(conn *websocket.Conn, notify bool, id, cwd string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var onQueued func(int)
	if notify {
		onQueued = func(pos int) {
			_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if conn.WriteMessage(websocket.BinaryMessage,
				proto.WelcomeFrame(proto.Welcome{Reason: fmt.Sprintf("queued:%d", pos)})) != nil {
				cancel() // 客户端已经走了，不必再替它排队
			}
		}
	}
	if !notify {
		// 不能发反馈帧的客户端，靠 ping 发现它已经走了（否则它会一直占着队列位置）。
		onQueued = func(int) {
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(2*time.Second)) != nil {
				cancel()
			}
		}
	}
	return s.waitSessionSlotFor(ctx, id, cwd, onQueued)
}

func (s *Server) serveLegacy(conn *websocket.Conn, cwd string, argv []string, trace string) {
	// 旧 client 不认识 Welcome 帧会直接忽略，所以排队反馈对它无害。
	if err := s.waitSlot(conn, true, "", cwd); err != nil {
		writeAndClose(conn, websocket.CloseTryAgainLater, "busy")
		return
	}
	a := newAttachment(conn)
	sess, err := s.startSession("", "", "", cwd, argv, trace, false, nil, a)
	if err != nil {
		writeAndClose(conn, websocket.CloseInternalServerErr, err.Error())
		return
	}
	a.preamble = proto.MetaFrame(proto.Meta{PID: sess.p.pid, Backend: s.cfg.Name, Cwd: cwd, Argv: argv})
	s.serve(sess, a, s.cfg.SessionIdle, s.legacyPingEvery(), true, false)
}

// legacyPingEvery：探测间隔取空闲上限的 1/3，夹在 [10s, 30s]。
func (s *Server) legacyPingEvery() time.Duration {
	idle := s.cfg.SessionIdle
	if idle <= 0 {
		return 0
	}
	iv := idle / 3
	if iv < 10*time.Second {
		iv = 10 * time.Second
	}
	if iv > 30*time.Second {
		iv = 30 * time.Second
	}
	return iv
}

// maxRejectReasonBytes 限制回传的原因长度。原因会进 Welcome 的 reason 字段、
// 客户端日志和任务错误分类，过长的 exec 错误会把日志冲垮。
const maxRejectReasonBytes = 512

// clipRejectReason 把原因压成单行并按 rune 边界截断：文件路径可能是中文，
// 按字节切会切出半个字符。
func clipRejectReason(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= maxRejectReasonBytes {
		return s
	}
	cut := maxRejectReasonBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func (s *Server) serveResumable(conn *websocket.Conn, cwd string, argv []string, trace string) {
	reject := func(reason string) {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = conn.WriteMessage(websocket.BinaryMessage,
			proto.WelcomeFrame(proto.Welcome{Resync: true, Reason: reason, Protocol: proto.ProtocolVersion}))
	}

	// 第一帧必须是 Hello。
	_ = conn.SetReadDeadline(time.Now().Add(helloTimeout))
	mt, data, err := conn.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage {
		return
	}
	f, err := proto.Parse(data)
	if err != nil || f.Type != proto.TypeHello {
		reject("hello_required")
		return
	}
	hello, err := proto.ParseHello(f.Data)
	if err != nil {
		reject("hello_required")
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	v2 := hello.Protocol >= 2
	a := newAttachment(conn)
	a.seqMode, a.ackMode = true, v2
	var sess *session
	if hello.SessionID != "" {
		sess = s.smgr.get(hello.SessionID)
	}
	created := false
	switch {
	case sess != nil:
		// 会话已存在：凭令牌接回去。新建请求撞上已有会话（Welcome 丢了之后的重试）
		// 也走这里——令牌由客户端在首次 Hello 里给出，所以重试是幂等的。
		if !sess.resumable {
			reject("duplicate_session")
			return
		}
		switch {
		case hello.ResumeToken != "":
			if subtle.ConstantTimeCompare([]byte(hello.ResumeToken), []byte(sess.token)) != 1 {
				reject("bad_resume_token")
				return
			}
		case hello.CommandID != "" && sess.commandID != "" &&
			subtle.ConstantTimeCompare([]byte(hello.CommandID), []byte(sess.commandID)) == 1:
			// Welcome 丢了之后的幂等重试：同一个 command_id 且没有令牌，
			// 说明就是它自己刚刚创建的会话，接回去而不是报重复。
		default:
			reject("duplicate_session")
			return
		}
	case hello.ResumeToken != "" && hello.CommandID == "":
		// 纯恢复请求但会话不在了（grace 已过，或执行端重启过）。
		reject("unknown_session")
		return
	default:
		// 新建。CommandID 非空表示"不存在就创建"，此时客户端可以自带令牌。
		if err := s.waitSlot(conn, v2, hello.SessionID, cwd); err != nil {
			writeAndClose(conn, websocket.CloseTryAgainLater, "busy")
			return
		}
		sess, err = s.startSession(hello.SessionID, hello.ResumeToken, hello.CommandID, cwd, argv, trace, true, proto.DecodeHelloEnv(hello.Env), a)
		if errors.Is(err, errDuplicate) {
			reject("duplicate_session")
			return
		}
		if err != nil {
			logf("session start failed backend=%s cwd=%s err=%v", s.cfg.Name, cwd, err)
			// 不要只回一个 "start_failed"：真正的原因（chdir EACCES 被 Go 报成
			// `fork/exec /usr/bin/env: permission denied`、二进制缺失等）只在执行端
			// 日志里，控制面侧完全看不到，排查代价极高（2026-11-23 就靠人工 ssh 定位）。
			// 客户端只用子串匹配 start_failed，前缀保留即兼容；原因单独裁剪长度。
			reject("start_failed: " + clipRejectReason(err.Error()))
			return
		}
		created = true
	}

	sess.mu.Lock()
	wel := proto.Welcome{
		SessionID: sess.id, ResumeToken: sess.token, Head: sess.head,
		Resumed: !created, Protocol: proto.ProtocolVersion, StdinOff: sess.stdinOff,
	}
	switch {
	case hello.LastSeen > sess.head, hello.LastSeen+1 < sess.base:
		// 客户端的恢复点不在环里：只能从现存最老的帧接着发，中间的缺口补不回来。
		wel.Resync, wel.Reason = true, "replay_gap"
		a.next = sess.base
	default:
		a.next = hello.LastSeen + 1
		if hello.LastSeen > sess.acked {
			sess.acked = hello.LastSeen
			sess.cond.Broadcast()
		}
	}
	sess.mu.Unlock()

	// attach 先于 Welcome：stdin_off 一经读出，旧附件就不能再往里塞输入。
	// （上面读 stdinOff 与这里换附件之间旧附件仍可能收下输入，所以换完再读一次。）
	// 新建的会话出生时就带着这条附件，不必再接。
	if !created && !sess.attach(a) {
		reject("unknown_session")
		return
	}
	sess.mu.Lock()
	wel.StdinOff = sess.stdinOff
	sess.mu.Unlock()
	wel.StdinAck = v2 && hello.StdinAck
	if err := a.write(proto.WelcomeFrame(wel)); err != nil {
		sess.detach(a, "write welcome: "+err.Error())
		return
	}
	if wel.Resync {
		_ = a.write(proto.SnapshotFrame(proto.Snapshot{SessionID: sess.id, Head: wel.Head}))
	}
	if !created {
		logf("session resumed backend=%s pid=%d id=%s last_seen=%d head=%d resync=%v",
			s.cfg.Name, sess.p.pid, sess.id, hello.LastSeen, wel.Head, wel.Resync)
	}
	s.serve(sess, a, s.attachTimeout, s.attachPing, false, wel.StdinAck)
}

// serve 驱动一条附件直到它断开：起写协程与探活，自己跑读循环。
//
// idle>0 时启用读超时：超过 idle 没收到任何帧（含 pong）即判定客户端失联。
func (s *Server) serve(sess *session, a *attachment, idle, pingEvery time.Duration, legacy, stdinAck bool) {
	conn := a.conn
	a.lastActive.Store(time.Now().UnixNano())
	if idle > 0 {
		a.extend = func() {
			a.lastActive.Store(time.Now().UnixNano())
			_ = conn.SetReadDeadline(time.Now().Add(idle))
		}
		a.extend()
	}
	conn.SetPongHandler(func(string) error { a.extend(); return nil })
	conn.SetPingHandler(func(data string) error {
		if err := conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(5*time.Second)); err != nil {
			return err
		}
		a.extend()
		return nil
	})

	go sess.writeLoop(a)
	if pingEvery > 0 {
		go func() {
			t := time.NewTicker(pingEvery)
			defer t.Stop()
			for {
				select {
				case <-a.done:
					return
				case <-t.C:
					if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
						return
					}
				}
			}
		}()
	}

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			var ne net.Error
			timedOut := errors.As(err, &ne) && ne.Timeout()
			if legacy && timedOut && groupIsActive(sess.p.pid) {
				// 读侧超时，但进程组里还有子进程在跑——静默执行的长管道命令
				// （timeout 1500 python ... | tail -30）：全程零帧，不能按"消息间隔"
				// 判死。只放弃读侧，写协程继续工作，等命令自然结束并下发 exit 帧。
				logf("session idle-detached backend=%s pid=%d idle=%s cwd=%s", s.cfg.Name, sess.p.pid, idle, sess.cwd)
				<-a.written
				return
			}
			why := "disconnect: " + err.Error()
			if timedOut {
				why = "idle timeout"
				if legacy {
					logf("session idle-reap backend=%s pid=%d idle=%s cwd=%s", s.cfg.Name, sess.p.pid, idle, sess.cwd)
				}
			}
			sess.detach(a, why)
			<-a.written
			return
		}
		a.extend()
		if mt != websocket.BinaryMessage {
			continue
		}
		f, err := proto.Parse(data)
		if err != nil {
			continue
		}
		switch f.Type {
		case proto.TypeStdin:
			off, accepted := sess.pushStdin(a, f.Data)
			if stdinAck && accepted {
				if err := a.write(proto.StdinAckFrame(off)); err != nil {
					sess.detach(a, "write stdin ack: "+err.Error())
					<-a.written
					return
				}
			}
			a.extend() // pushStdin 可能阻塞了很久；客户端显然还活着
		case proto.TypeAck:
			if seq, ok := proto.ParseSeq(f.Data); ok {
				sess.ack(a, seq)
			}
		case proto.TypeCtrl:
			var c proto.Ctrl
			if json.Unmarshal(f.Data, &c) != nil {
				continue
			}
			if c.EOF {
				sess.closeStdin()
			}
			if c.Signal != "" {
				if sig, ok := signalByName(c.Signal); ok {
					_ = platform.Current().Process().Signal(sess.p.pid, sig, true)
				}
			}
			if c.Close {
				// 客户端明确表示不会再回来：不必等 grace。
				sess.destroy("client close")
				<-a.written
				return
			}
		case proto.TypeHeartbeat:
			if hb, err := proto.ParseHeartbeat(f.Data); err == nil {
				_ = a.write(proto.HeartbeatFrame(proto.Heartbeat{TS: hb.TS, RTT: time.Now().UnixNano() - hb.TS}))
			}
		}
	}
}

func writeAndClose(conn *websocket.Conn, code int, msg string) {
	_ = conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(code, msg), time.Now().Add(time.Second))
}

// ---- 生命周期的观察与管理 ----

// sessionsSnapshot 列出全部会话：排队中的在前（按位置），其余按创建时间。
func (s *Server) sessionsSnapshot() proto.Sessions {
	out := proto.Sessions{
		OK: true, Name: s.cfg.Name, Host: hostname(), TS: time.Now().Unix(),
		Max: s.effectiveMaxSessions(), GraceS: int(s.cfg.SessionDetachGrace.Seconds()),
		List: []proto.SessionInfo{},
	}
	now := time.Now()
	s.qmu.Lock()
	out.Running = s.slotsUsed
	out.Queued = len(s.waiters)
	for i, w := range s.waiters {
		out.List = append(out.List, proto.SessionInfo{
			ID: w.id, State: string(lifecycle.StateQueued), Cwd: w.cwd,
			CreatedAt: w.since.Unix(), AgeS: int64(now.Sub(w.since).Seconds()), QueuePos: i + 1,
		})
	}
	s.qmu.Unlock()

	live := s.smgr.all()
	infos := make([]proto.SessionInfo, 0, len(live))
	for _, sess := range live {
		in := sess.info()
		if in.State == string(lifecycle.StateDestroyed) {
			continue // 正在收尾，马上出表
		}
		infos = append(infos, in)
	}
	sort.Slice(infos, func(i, j int) bool {
		if infos[i].CreatedAt != infos[j].CreatedAt {
			return infos[i].CreatedAt < infos[j].CreatedAt
		}
		return infos[i].ID < infos[j].ID
	})
	out.List = append(out.List, infos...)
	return out
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.sessionsSnapshot())
}

// handleSessionKill 按 id 销毁一条会话（先 TERM 后 KILL 整个进程组）。
//
// 与 /v1/kill 的区别：那个按 pid 杀单个进程，会话还留在表里等宽限期；
// 这个是生命周期操作——会话立即进入 DESTROYED，槽位随进程退出归还。
func (s *Server) handleSessionKill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.ReadOnly {
		http.Error(w, "read-only backend", http.StatusForbidden)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.ID == "" {
		http.Error(w, "bad json: id required", http.StatusBadRequest)
		return
	}
	sess := s.smgr.get(req.ID)
	if sess == nil {
		http.Error(w, "unknown session", http.StatusNotFound)
		return
	}
	sess.destroy("killed via api")
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"ok": true, "id": sess.id, "pid": sess.p.pid})
}
