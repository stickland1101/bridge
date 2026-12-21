package server

// 先失败验收 A：进程已经处于 stopped(T)、但 frozen 标记为 false 时，
// 重新 attach 也必须把它解冻。
//
// 这个状态是 freeze/thaw 竞态的真实终态：freeze 在置 frozen=true 并解锁之后
// 才发 SIGSTOP；此时 attach 可以插进来读到 wasFrozen=true → thaw 先发
// SIGCONT（进程尚未停，空操作）→ freeze 的 SIGSTOP 后到。结果就是
// att != nil、frozen = false、进程 T。之后的任何 resume 都不会再 SIGCONT。
//
// 这里直接用 procutil.SuspendGroup 造出同一终态（也覆盖 Ctrl-Z、调试器、
// 外部 STOP 等未登记的停住），不依赖微秒级竞态窗口。

import (
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/procutil"
)

func TestAttachRevivesUntrackedStoppedSession(t *testing.T) {
	ts, srv := newResumableTestServer(t, Config{
		AllowSession:       true,
		MaxSessions:        2,
		SessionDetachGrace: 30 * time.Second,
		SessionSuspendTTL:  60 * time.Second,
	})
	conn := dialResumable(t, ts.URL, t.TempDir(), "", "", 0)
	w := readWelcome(t, conn)
	sess := waitSession(t, srv, w.SessionID)
	pid := sess.p.pid
	// 等启动期的 exec/IO 结束，进程进入可中断睡眠再停：D 状态下 SIGSTOP
	// 要等内核返回用户态才生效，会让断言等错对象。
	if !waitProcState(t, pid, 'S', 'R') {
		t.Fatalf("进程启动后应可运行/可中断睡眠，实际 %q", stateOf(t, pid))
	}

	if err := procutil.SuspendGroup(pid); err != nil {
		t.Fatalf("SIGSTOP 进程组 %d: %v", pid, err)
	}
	t.Cleanup(func() { _ = procutil.ResumeGroup(pid) })
	if !waitProcState(t, pid, 'T') {
		t.Fatalf("进程组应先进入 stopped(T)，实际 %q", stateOf(t, pid))
	}

	// 第二次 attach：会话仍存在，凭据合法。期望服务端在任何 frozen 标记
	// 之外核对真实进程状态并解冻。
	conn2 := dialResumable(t, ts.URL, sess.cwd, w.SessionID, w.ResumeToken, w.Head)
	w2 := readWelcome(t, conn2)
	if !w2.Resumed {
		t.Fatalf("应恢复原会话: %+v", w2)
	}
	if !waitProcState(t, pid, 'S', 'R') {
		t.Fatalf("attach 后进程应恢复运行，实际 %q（frozen 标记与实际 stop 状态脱节，且无人再发 SIGCONT）",
			stateOf(t, pid))
	}
}
