package server

import (
	"testing"
	"time"
)

// 宽限期过后，进程还活着就必须冻住而不是杀掉：否则"执行端掉线"就等于用户的工作白做。
func TestDetachFreezesLiveSession(t *testing.T) {
	ts, srv := newResumableTestServer(t, Config{
		AllowSession:       true,
		MaxSessions:        1,
		SessionDetachGrace: 150 * time.Millisecond,
		SessionSuspendTTL:  10 * time.Second,
	})
	conn := dialResumable(t, ts.URL, t.TempDir(), "", "", 0)
	w := readWelcome(t, conn)
	_ = conn.Close()

	sess := waitSession(t, srv, w.SessionID)
	if !waitFrozen(t, sess) {
		t.Fatal("宽限期过后会话应被冻结（SIGSTOP），而不是销毁")
	}
	// frozen 标记由管理器先置位，内核 SIGSTOP 生效稍晚；轮询进程组状态，
	// 避免繁忙宿主上偶发读到 'R'（曾因 150ms 宽限期内调度延迟误报）。
	if !waitProcState(t, sess.p.pid, 'T') {
		t.Fatalf("冻结后进程应为 stopped(T)，实际 %q", stateOf(t, sess.p.pid))
	}
	// 冻结的会话不占槽位：新会话能进来。
	if used := sessionsUsed(srv); used != 0 {
		t.Fatalf("冻结后应归还槽位，slots=%d", used)
	}

	// 重连：解冻 + 拿回槽位，输出接着往下走。
	conn2 := dialResumable(t, ts.URL, sess.cwd, w.SessionID, w.ResumeToken, 0)
	w2 := readWelcome(t, conn2)
	if !w2.Resumed {
		t.Fatalf("冻结中的会话重连应恢复原会话: %+v", w2)
	}
	if !waitProcState(t, sess.p.pid, 'S', 'R') {
		t.Fatalf("重连后进程应恢复运行，实际 %q", stateOf(t, sess.p.pid))
	}
	if used := sessionsUsed(srv); used != 1 {
		t.Fatalf("恢复后应重新占槽位，slots=%d", used)
	}
}

// 冻结 TTL 到期才真的销毁：这是"掉线很久确实回不来"的兜底。
func TestFrozenSessionDestroyedAfterTTL(t *testing.T) {
	ts, srv := newResumableTestServer(t, Config{
		AllowSession:       true,
		MaxSessions:        2,
		SessionDetachGrace: 100 * time.Millisecond,
		SessionSuspendTTL:  250 * time.Millisecond,
	})
	conn := dialResumable(t, ts.URL, t.TempDir(), "", "", 0)
	w := readWelcome(t, conn)
	_ = conn.Close()

	sess := waitSession(t, srv, w.SessionID)
	pid := sess.p.pid
	if !waitFrozen(t, sess) {
		t.Fatal("会话应先被冻结")
	}
	deadline := time.Now().Add(5 * time.Second)
	for srv.smgr.count() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("冻结 TTL 到期后会话应被销毁")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if groupAlive(pid) {
		t.Fatalf("销毁后进程组不应还活着: pid=%d", pid)
	}
}

// 没有开启冻结（suspend-ttl=0）时保持旧行为：宽限期一到就销毁。
func TestDetachWithoutSuspendKills(t *testing.T) {
	ts, srv := newResumableTestServer(t, Config{
		AllowSession:       true,
		MaxSessions:        2,
		SessionDetachGrace: 100 * time.Millisecond,
	})
	conn := dialResumable(t, ts.URL, t.TempDir(), "", "", 0)
	_ = readWelcome(t, conn)
	_ = conn.Close()
	waitManagerCount(t, srv, 0)
}

func waitSession(t *testing.T, srv *Server, id string) *session {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if sess := srv.smgr.get(id); sess != nil {
			return sess
		}
		if time.Now().After(deadline) {
			t.Fatalf("会话 %s 不存在", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitFrozen(t *testing.T, sess *session) bool {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		sess.mu.Lock()
		f := sess.frozen
		destroyed := sess.destroyed
		sess.mu.Unlock()
		if f {
			return true
		}
		if destroyed || time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitProcState(t *testing.T, pgid int, want ...byte) bool {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := stateOf(t, pgid)
		for _, b := range want {
			if got == b {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func stateOf(t *testing.T, pgid int) byte {
	t.Helper()
	_, st, ok := readPgrpState(pgid)
	if !ok {
		return '?'
	}
	return st
}

func sessionsUsed(s *Server) int {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	return s.slotsUsed
}
