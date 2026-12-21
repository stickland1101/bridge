package dispatch

// HIB-WAKE-FIX：外层超时杀掉 acp-remote 后，ledger 里的 started 行不能把
// 下一次唤醒永远卡在“已有进行中的派发”。PID 判活 + 自动 abandoned 是修复。

import (
	"os"
	"testing"
)

func TestClaimReapsDeadOwnerAndAllowsRetry(t *testing.T) {
	p := testLedger(t)
	first := testClaim("wake-1", "trace-dead")
	first.PID = 1 << 30 // 不可能存在的 pid
	res, err := Claim(p, first)
	if err != nil || res.Status != ClaimStarted {
		t.Fatalf("第一次 claim 应启动: %+v err=%v", res, err)
	}
	second := testClaim("wake-1", "trace-live")
	second.PID = os.Getpid()
	res, err = Claim(p, second)
	if err != nil {
		t.Fatalf("第二次 claim: %v", err)
	}
	if res.Status != ClaimStarted {
		t.Fatalf("死持有者不应阻塞下一次唤醒，实际 status=%q existing=%+v", res.Status, res.Existing)
	}
	events, err := ReadEvents(p, "wake-1")
	if err != nil {
		t.Fatal(err)
	}
	var abandoned, started int
	for _, e := range events {
		switch e.Kind {
		case KindAbandoned:
			abandoned++
		case KindStarted:
			started++
		}
	}
	if abandoned != 1 || started != 2 {
		t.Fatalf("期望 1 条自动 abandoned + 2 条 started，实际 abandoned=%d started=%d", abandoned, started)
	}
	// 重新 claim 之后，同一 dispatch 的重复 claim 仍应识别为 duplicate，
	// 不能被前面那条自动 abandoned 误判成终态。
	third := testClaim("wake-1", "trace-dup")
	third.PID = os.Getpid()
	res, err = Claim(p, third)
	if err != nil {
		t.Fatalf("第三次 claim: %v", err)
	}
	if res.Status != ClaimDuplicate {
		t.Fatalf("重试后应回到 duplicate 语义，实际 %q", res.Status)
	}
}

func TestExpireStaleIsIdempotent(t *testing.T) {
	p := testLedger(t)
	c := testClaim("wake-2", "trace")
	c.PID = 1 << 30
	if res, err := Claim(p, c); err != nil || res.Status != ClaimStarted {
		t.Fatalf("seed: %+v err=%v", res, err)
	}
	n, err := ExpireStale(p, nowForTest())
	if err != nil || n != 1 {
		t.Fatalf("第一次清理应写 1 行: n=%d err=%v", n, err)
	}
	n, err = ExpireStale(p, nowForTest())
	if err != nil || n != 0 {
		t.Fatalf("第二次清理应幂等: n=%d err=%v", n, err)
	}
}
