package session

import (
	"testing"
	"time"
)

func TestStateMachine(t *testing.T) {
	cases := []struct {
		from, to State
		want     bool
	}{
		{StateNew, StateActive, true},
		{StateNew, StateSuspended, false},
		{StateActive, StateSuspended, true},
		{StateActive, StateQueued, true},
		{StateActive, StateFallback, false}, // 必须先 detach
		{StateSuspended, StateActive, true},
		{StateSuspended, StateQueued, true},
		{StateSuspended, StateFallback, true},
		{StateQueued, StateActive, true},
		{StateQueued, StateFallback, true},
		{StateFallback, StateActive, true},
		{StateActive, StateDestroyed, true},
		{StateSuspended, StateDestroyed, true},
		{StateDestroyed, StateActive, false}, // 终态
	}
	for _, c := range cases {
		if got := CanTransition(c.from, c.to); got != c.want {
			t.Errorf("%s->%s: got %v want %v", c.from, c.to, got, c.want)
		}
	}
}

func TestSessionTransitionFlow(t *testing.T) {
	s := NewSession("s1", "agent", "/work", []string{"pi"}, 0)
	if s.State != StateNew {
		t.Fatalf("初始状态应为 NEW, got %s", s.State)
	}
	if err := s.Transition(StateActive); err != nil {
		t.Fatal(err)
	}
	if s.Attachments != 1 {
		t.Fatalf("ACTIVE 应有 1 个附件, got %d", s.Attachments)
	}
	if err := s.Transition(StateSuspended); err != nil {
		t.Fatal(err)
	}
	if s.Attachments != 0 || s.DetachAt.IsZero() {
		t.Fatalf("SUSPENDED 应清空附件并记录 detach 时间")
	}
	if err := s.Transition(StateActive); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(StateDestroyed); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(StateActive); err == nil {
		t.Fatal("DESTROYED 不应能转回 ACTIVE")
	}
}

func TestReplayBufferBasic(t *testing.T) {
	b := NewReplayBuffer(10)
	if b.Head() != 0 || b.Base() != 1 || b.Len() != 0 {
		t.Fatalf("空缓冲状态异常 head=%d base=%d len=%d", b.Head(), b.Base(), b.Len())
	}
	a := b.Append(0x02, []byte("a"))
	c := b.Append(0x02, []byte("b"))
	d := b.Append(0x03, []byte("c"))
	if a.Seq != 1 || c.Seq != 2 || d.Seq != 3 {
		t.Fatalf("seq 分配错误: %d %d %d", a.Seq, c.Seq, d.Seq)
	}
	// 从 0（什么都没收到）回放全部。
	frames, ok := b.Since(0)
	if !ok || len(frames) != 3 {
		t.Fatalf("Since(0) 应回放 3 帧: ok=%v n=%d", ok, len(frames))
	}
	// 从 1 回放 2 帧。
	frames, ok = b.Since(1)
	if !ok || len(frames) != 2 || frames[0].Seq != 2 || frames[1].Seq != 3 {
		t.Fatalf("Since(1) 异常: ok=%v frames=%+v", ok, frames)
	}
	// 已是最新：空但 ok。
	frames, ok = b.Since(3)
	if !ok || len(frames) != 0 {
		t.Fatalf("Since(head) 应空且 ok: ok=%v n=%d", ok, len(frames))
	}
	// 客户端超前：缺口。
	if _, ok = b.Since(4); ok {
		t.Fatal("Since(4>head) 应判缺口")
	}
}

func TestReplayBufferWraparound(t *testing.T) {
	b := NewReplayBuffer(3)
	for i := 0; i < 5; i++ {
		b.Append(0x02, []byte{byte('a' + i)})
	}
	// 容量 3，已产生 seq 1..5，窗口应只保留 seq 3,4,5。
	if b.Head() != 5 || b.Base() != 3 || b.Len() != 3 {
		t.Fatalf("环形状态异常 head=%d base=%d len=%d", b.Head(), b.Base(), b.Len())
	}
	frames, ok := b.Since(2) // 需要 seq 3,4,5 —— 恰好都在窗口
	if !ok || len(frames) != 3 || frames[0].Seq != 3 || frames[2].Seq != 5 {
		t.Fatalf("窗口边界回放错误: ok=%v frames=%+v", ok, frames)
	}
	// 需要 seq 2（已被淘汰）→ 缺口。
	if _, ok = b.Since(1); ok {
		t.Fatal("last_seen=1 需要 seq2 已被淘汰，应判缺口")
	}
}

func TestBackoffBounds(t *testing.T) {
	b := NewBackoff(100*time.Millisecond, time.Second, 2, 42)
	for i := 0; i < 50; i++ {
		d := b.Next()
		if d < 0 || d > time.Second {
			t.Fatalf("退避超出 [0,cap]: %v", d)
		}
	}
	if b.Attempt() != 50 {
		t.Fatalf("attempt 计数错误: %d", b.Attempt())
	}
	b.Reset()
	if b.Attempt() != 0 {
		t.Fatal("Reset 后 attempt 应为 0")
	}
}

func TestRegistryCapacity(t *testing.T) {
	r := NewRegistry(2)
	mk := func(id string) *Session {
		s := NewSession(id, "a", "/w", nil, 0)
		_ = s.Transition(StateActive)
		return s
	}
	_ = r.Add(mk("a"))
	_ = r.Add(mk("b"))
	if r.HasCapacity() {
		t.Fatal("2 个 ACTIVE 已满，应无容量")
	}
	// 一个转为 SUSPENDED 释放槽位。
	s := r.Get("a")
	_ = s.Transition(StateSuspended)
	if !r.HasCapacity() {
		t.Fatal("SUSPENDED 应释放 ACTIVE 槽位")
	}
	// 重复 id 拒绝。
	if err := r.Add(mk("b")); err == nil {
		t.Fatal("重复 id 应被拒绝")
	}
	if r.ActiveCount() != 1 || r.ByState(StateSuspended) != 1 {
		t.Fatalf("计数异常 active=%d suspended=%d", r.ActiveCount(), r.ByState(StateSuspended))
	}
	r.Remove("b")
	if r.Get("b") != nil {
		t.Fatal("Remove 后应取不到")
	}
}
