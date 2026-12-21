package server

import "testing"

func TestNoSelfImposedSessionOrJobCap(t *testing.T) {
	s := New(Config{})
	if s.cfg.MaxJobs != 0 || s.cfg.MaxSessions != 0 {
		t.Fatalf("默认不应自设并发帽: MaxJobs=%d MaxSessions=%d", s.cfg.MaxJobs, s.cfg.MaxSessions)
	}
	if s.sem != nil {
		t.Fatalf("MaxJobs=0 不应创建固定 semaphore: cap=%d", cap(s.sem))
	}
	// 旧默认会在第 5 路（回退 4）挡住；无自设上限时应放行 64 路。
	for i := 0; i < 64; i++ {
		if !s.tryAcquireSessionSlot() {
			t.Fatalf("第 %d 路被自行设定的会话帽挡住", i+1)
		}
	}
}
