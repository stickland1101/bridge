package main

// 先失败验收 C：startSessionSync 在换同步器时不能在持有 syncMu 的情况下
// 等旧同步器 stop 完成。
//
// 现状（cmd/acp-remote/session_sync.go startSessionSync）在 syncMu 内调用
// r.syncer.stop()，stop 又要 wg.Wait 等 loop。loop 可能正卡在一轮 syncOnce：
// runMu 被 turn_end/resume 触发的同步占着，而该轮又可能在 pullMu 上等迁移
// push（push 用无 deadline 的 r.ctx）。一旦这条链卡住，syncMu 永久不释放：
//   - prepareSessionLoad 调 startSessionSync 时永远转不发 session/load；
//   - 泵读循环的 onSessionLine → currentSyncer 也卡住，输出环背压 → detach/freeze。
//
// 本测试用 wg 计数模拟“旧 loop 还没退出”，验证 startSessionSync 必须立即返回。
// 当前代码会阻塞在 syncMu 内超过 1s，测试失败。

import (
	"testing"
	"time"
)

func TestStartSessionSyncDoesNotBlockOnSlowStop(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.cfg.localCwd = t.TempDir()
	s := r.startSessionSync("sid-a")
	if s == nil {
		t.Fatal("startSessionSync 返回 nil")
	}
	// 模拟 loop 尚未退出（真实场景：正卡在 syncOnce → pullMu）。
	s.wg.Add(1)
	t.Cleanup(func() {
		s.wg.Done()
		r.stopSessionSync()
	})

	done := make(chan *sessionSyncer, 1)
	go func() { done <- r.startSessionSync("sid-b") }()
	select {
	case s2 := <-done:
		if s2 == nil {
			t.Fatal("换会话时 startSessionSync 返回 nil")
		}
	case <-time.After(time.Second):
		t.Fatal("startSessionSync 在旧同步器 stop 未完成时阻塞（syncMu 被跨 stop 持有）")
	}
}
