package session

import (
	"testing"
	"time"
)

func TestStateMachine(t *testing.T) {
	all := []State{StateQueued, StateActive, StateSuspended, StateExited, StateDestroyed}
	allowed := map[[2]State]bool{
		{StateQueued, StateActive}:       true, // 拿到槽位，进程启动
		{StateQueued, StateDestroyed}:    true, // 排队超时 / 客户端离开
		{StateActive, StateSuspended}:    true, // 附件断开
		{StateActive, StateExited}:       true, // 进程退出
		{StateActive, StateDestroyed}:    true, // client close / kill / 旧式断开
		{StateSuspended, StateActive}:    true, // 重连
		{StateSuspended, StateExited}:    true, // 离线期间进程退出
		{StateSuspended, StateDestroyed}: true, // 宽限到期
		{StateExited, StateDestroyed}:    true, // 退出码已送达，或无人认领
	}
	for _, from := range all {
		for _, to := range all {
			if got, want := CanTransition(from, to), allowed[[2]State{from, to}]; got != want {
				t.Errorf("%s -> %s: got %v want %v", from, to, got, want)
			}
		}
	}
	// 关键的"不可能"：终态无出边；已退出的进程不会复活；排队中的会话没有进程可挂起。
	for _, bad := range [][2]State{
		{StateDestroyed, StateActive}, {StateExited, StateActive},
		{StateExited, StateSuspended}, {StateQueued, StateSuspended},
	} {
		if CanTransition(bad[0], bad[1]) {
			t.Errorf("%s -> %s 不应合法", bad[0], bad[1])
		}
	}
	if !StateDestroyed.Terminal() || StateExited.Terminal() {
		t.Error("只有 DESTROYED 是终态")
	}
	if !StateActive.Running() || !StateSuspended.Running() || StateExited.Running() || StateQueued.Running() {
		t.Error("只有 ACTIVE / SUSPENDED 占着进程")
	}
	if CanTransition("BOGUS", StateActive) {
		t.Error("未知状态不应有出边")
	}
}

func TestBackoffBounds(t *testing.T) {
	b := NewBackoff(100*time.Millisecond, time.Second, 2, 1)
	for i := 0; i < 50; i++ {
		d := b.Next()
		if d < 0 || d > time.Second {
			t.Fatalf("第 %d 次退避 %v 越界", i, d)
		}
	}
	if b.Attempt() != 50 {
		t.Fatalf("attempt=%d", b.Attempt())
	}
	b.Reset()
	// 重置后回到最小区间：full-jitter 的上界是 base。
	for i := 0; i < 20; i++ {
		b.Reset()
		if d := b.Next(); d >= 100*time.Millisecond {
			t.Fatalf("Reset 后首次退避 %v 应 < base", d)
		}
	}
}
