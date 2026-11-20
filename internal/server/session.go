package server

import (
	"context"
	"encoding/json"
	"fmt"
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
)

// handleSession 建立一条双工 stdio 会话（pi agent 走这里）。
//
// 生命周期约定：
//   - 客户端断开 -> 杀整个进程组（否则 pi 会变成孤儿常驻吃内存）
//   - 子进程退出 -> 发 exit 帧后正常关闭
//   - 任一侧写失败 -> 立即收敛，不做重连（重连由上层 shim 决定）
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
	// 会话韧性（R1）：client 显式请求 resume=1 且服务端配置了 detach 宽限期时，
	// 走「连接与进程解耦」的可恢复路径。未带参数或宽限期为 0 时保持旧行为，
	// 保证旧 client / 旧部署字节级兼容。
	if r.URL.Query().Get("resume") == "1" && s.cfg.SessionDetachGrace > 0 {
		s.handleResumableSession(w, r)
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
		return // Upgrade 已写好响应
	}
	defer conn.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// 槽位满时排队等待（P2）；onQueued 发 Welcome 帧反馈排队位置。
	// 旧 client 不认识 Welcome 帧会忽略，继续等待，行为兼容。
	queuedNotified := false
	if err := s.waitSessionSlot(ctx, func(pos int) {
		queuedNotified = true
		_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_ = conn.WriteMessage(websocket.BinaryMessage,
			proto.WelcomeFrame(proto.Welcome{Reason: fmt.Sprintf("queued:%d", pos)}))
	}); err != nil {
		writeAndClose(conn, websocket.CloseTryAgainLater, "busy")
		return
	}
	if queuedNotified {
		logf("session dequeued backend=%s cwd=%s", s.cfg.Name, cwd)
	}
	defer s.releaseSession()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = buildEnv(nil)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		writeAndClose(conn, websocket.CloseInternalServerErr, err.Error())
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		writeAndClose(conn, websocket.CloseInternalServerErr, err.Error())
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		writeAndClose(conn, websocket.CloseInternalServerErr, err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		writeAndClose(conn, websocket.CloseInternalServerErr, err.Error())
		return
	}

	// 写端单 goroutine：gorilla 不允许并发写。
	out := make(chan []byte, 256)
	closed := make(chan struct{})
	var closeOnce sync.Once
	shutdown := func() {
		closeOnce.Do(func() { close(closed) })
	}

	// 空闲回收：会话是长驻的，但「长驻」不等于「永久」。
	// 客户端被 kill -9、网络静默断开（NAT 超时、容器重启）时 TCP 不会发 FIN，
	// conn.ReadMessage 会永远阻塞，槽位和子进程一起泄漏——曾出现过 4/4 常驻饱和，
	// 所有新会话被迫退回本机。这里用 ping/pong 做活性探测，超时就当断线处理。
	idle := s.cfg.SessionIdle
	// extend 是统一的活性续命入口：pong、客户端 ping、以及子进程输出帧都会调用它。
	// 提到外层是为了让 send 闭包和输出 pump 也能复用——过去只读侧续命，
	// 长任务静默几十分钟后突然吐结果时，写侧的瞬间读 deadline 已超时，
	// 会被误判成断线而杀掉整组。
	extend := func() {}
	if idle > 0 {
		extend = func() { _ = conn.SetReadDeadline(time.Now().Add(idle)) }
		extend()
		conn.SetPongHandler(func(string) error { extend(); return nil })
		// 客户端主动 ping 时，除了回 pong 也要续命（ReadMessage 回来后 deadline 已被消费掉）。
		conn.SetPingHandler(func(appData string) error {
			if err := conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(5*time.Second)); err != nil {
				return err
			}
			extend()
			return nil
		})
		// 探测间隔取空闲上限的 1/3，夹在 [10s, 30s]：太密浪费帧，太疏回收慢。
		iv := idle / 3
		if iv < 10*time.Second {
			iv = 10 * time.Second
		}
		if iv > 30*time.Second {
			iv = 30 * time.Second
		}
		go func() {
			t := time.NewTicker(iv)
			defer t.Stop()
			for {
				select {
				case <-closed:
					return
				case <-t.C:
					if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
						return
					}
				}
			}
		}()
	}

	go func() {
		for {
			select {
			case b := <-out:
				conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if err := conn.WriteMessage(websocket.BinaryMessage, b); err != nil {
					shutdown()
					return
				}
			case <-closed:
				return
			}
		}
	}()

	send := func(b []byte) bool {
		select {
		case out <- b:
			extend() // 有输出即活跃，为静默中的长任务续命
			return true
		case <-closed:
			return false
		case <-time.After(10 * time.Second):
			// 客户端长期不读（背压），直接判死，避免内存无限堆积。
			shutdown()
			return false
		}
	}

	send(proto.MetaFrame(proto.Meta{
		PID:     cmd.Process.Pid,
		Backend: s.cfg.Name,
		Cwd:     cwd,
		Argv:    argv,
	}))

	var pumps sync.WaitGroup
	pumps.Add(2)
	pump := func(r io.Reader, kind byte) {
		defer pumps.Done()
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				if !send(proto.New(kind, buf[:n])) {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go pump(stdout, proto.TypeStdout)
	go pump(stderr, proto.TypeStderr)

	// 客户端 -> 子进程
	go func() {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				ne, isNetErr := err.(net.Error)
				timedOut := isNetErr && ne.Timeout()
				if timedOut && idle > 0 && groupIsActive(cmd.Process.Pid) {
					// 读侧超时，但进程组还有子进程在跑——这是静默执行的长管道
					// 命令（timeout 1500 python ... | tail -30）：上游算几十分钟、
					// 下游 tail 攒到最后才吐末尾行，全程零帧，被"消息间隔"误判。
					// 绝不杀进程：只退出读循环（gorilla 读超时后连接不可复用），
					// 写侧与输出 pump 继续工作，等命令自然结束并正常下发 exit 帧，
					// tail 因此有机会输出末尾 30 行。运行期本就不会有 stdin/Ctrl，
					// 故放弃读侧不影响命令执行。
					logf("session idle-detached backend=%s pid=%d idle=%s cwd=%s", s.cfg.Name, cmd.Process.Pid, idle, cwd)
					return
				}
				shutdown()
				if timedOut && idle > 0 {
					logf("session idle-reap backend=%s pid=%d idle=%s cwd=%s", s.cfg.Name, cmd.Process.Pid, idle, cwd)
				} else {
					logf("session disconnect backend=%s pid=%d err=%v cwd=%s", s.cfg.Name, cmd.Process.Pid, err, cwd)
				}
				terminateGroup(cmd.Process.Pid)
				return
			}
			if idle > 0 {
				_ = conn.SetReadDeadline(time.Now().Add(idle))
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
				if _, err := stdin.Write(f.Data); err != nil {
					return
				}
			case proto.TypeCtrl:
				var c proto.Ctrl
				if json.Unmarshal(f.Data, &c) != nil {
					continue
				}
				if c.EOF {
					stdin.Close()
					continue
				}
				if c.Signal != "" {
					if sig := signalByName(c.Signal); sig > 0 {
						_ = syscall.Kill(-cmd.Process.Pid, sig)
					}
				}
			}
		}
	}()

	waitErr := cmd.Wait()
	stdin.Close()
	pumps.Wait()

	code := exitCode(waitErr)
	send(proto.ExitFrame(code))
	// 留一点时间把 exit 帧刷出去，再关闭。
	time.Sleep(50 * time.Millisecond)
	shutdown()
	conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
		time.Now().Add(time.Second))
	logf("session end backend=%s pid=%d code=%d cwd=%s", s.cfg.Name, cmd.Process.Pid, code, cwd)
}

func writeAndClose(conn *websocket.Conn, code int, msg string) {
	conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(code, msg), time.Now().Add(time.Second))
}

// terminateGroup 先礼后兵地终止整个进程组：SIGTERM 让 timeout/python/tail
// 有机会 flush 并自己收尾（tail 得以输出末尾 N 行），宽限期内若进程正常退出
// 就不再升级；超时仍存活才 SIGKILL，杜绝孤儿常驻吃满槽位。
//
// 过去断联/空闲一律直接 SIGKILL 整组：tail 被硬杀，来不及吐出缓冲的末尾 30 行，
// 上游 python 也被拦腰截断，用户侧看到的就是 "Command aborted"。
func terminateGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	// 进程组里还有活跃子进程 = 正在跑的长管道命令，多给 5s 让 tail flush。
	grace := 2 * time.Second
	if groupIsActive(pgid) {
		grace = 5 * time.Second
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	go func() {
		time.Sleep(grace)
		if groupAlive(pgid) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	}()
}

func signalByName(name string) syscall.Signal {
	switch name {
	case "TERM", "SIGTERM":
		return syscall.SIGTERM
	case "INT", "SIGINT":
		return syscall.SIGINT
	case "KILL", "SIGKILL":
		return syscall.SIGKILL
	case "HUP", "SIGHUP":
		return syscall.SIGHUP
	}
	return 0
}
