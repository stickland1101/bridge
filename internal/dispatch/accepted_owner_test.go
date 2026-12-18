package dispatch

// 6240 §7.2 的回归：laneq serve 是短命进程（serve -once 每轮一个新 PID），
// 它写的 started 行一旦被同一派发的 accepted 行接管，所有权就归 ledger /
// receipt / 显式终结，不能再被下一个进程按 PID 判死补 abandoned。
// 仍保留：started 之后没有 accepted 的真崩溃可以被回收重派（HIB-WAKE-FIX）。

import (
	"os"
	"testing"
)

// accepted 之后，下一进程的 Claim 不得把旧派发补成 abandoned。
//
// 改前失败原文：accepted 行被写 abandoned（stale-owner pid=... seq=1）。
func TestClaimDoesNotReapAcceptedOwner(t *testing.T) {
	p := testLedger(t)
	first := testClaim("keep-accepted-1", "trace-acc")
	first.PID = 1 << 30 // 持有进程已不在
	if res, err := Claim(p, first); err != nil || res.Status != ClaimStarted {
		t.Fatalf("seed claim: %+v err=%v", res, err)
	}
	if _, err := AppendEvent(p, Event{
		DispatchID: "keep-accepted-1", Kind: KindAccepted, Trace: "trace-acc",
		Backend: "colab", ExternalID: "ext-1", Detail: "claim-adopted",
	}); err != nil {
		t.Fatalf("accepted seed: %v", err)
	}

	// 下一个短命 serve 进程 claim 另一张票。
	next := testClaim("keep-accepted-2", "trace-next")
	next.PID = os.Getpid()
	if res, err := Claim(p, next); err != nil || res.Status != ClaimStarted {
		t.Fatalf("next claim: %+v err=%v", res, err)
	}

	events, err := ReadEvents(p, "keep-accepted-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind == KindAbandoned {
			t.Fatalf("accepted 行被下一进程误判 abandoned：%+v", e)
		}
	}
	// accepted 行本身仍保留在 ledger（不被重写成 abandoned）。
	accepted := false
	for _, e := range events {
		if e.Kind == KindAccepted {
			accepted = true
		}
	}
	if !accepted {
		t.Fatalf("accepted 行应保留：events=%+v", events)
	}
}

// started 之后没有 accepted 的真崩溃仍然可以回收重派（不能因噎废食）。
func TestClaimStillReapsStartedWithoutAccepted(t *testing.T) {
	p := testLedger(t)
	crashed := testClaim("crash-no-accept-1", "trace-crash")
	crashed.PID = 1 << 30
	if res, err := Claim(p, crashed); err != nil || res.Status != ClaimStarted {
		t.Fatalf("seed claim: %+v err=%v", res, err)
	}
	retry := testClaim("crash-no-accept-1", "trace-retry")
	retry.PID = os.Getpid()
	res, err := Claim(p, retry)
	if err != nil || res.Status != ClaimStarted {
		t.Fatalf("真崩溃应允许重派：%+v err=%v", res, err)
	}
}

// 终结记录（settled）必须让 UnfinishedStarted 归零，否则 dispatch show /
// CheckLedgerConflict 会把已完成的派发当成进行中。
func TestSettledTerminatesStarted(t *testing.T) {
	p := testLedger(t)
	c := testClaim("settle-terminal-1", "trace-settle")
	c.PID = os.Getpid()
	if res, err := Claim(p, c); err != nil || res.Status != ClaimStarted {
		t.Fatalf("seed claim: %+v err=%v", res, err)
	}
	if _, err := AppendEvent(p, Event{
		DispatchID: "settle-terminal-1", Kind: "settled",
		Detail: "lanequeue: completed",
	}); err != nil {
		t.Fatalf("settled seed: %v", err)
	}
	if ev, err := UnfinishedStarted(p, "settle-terminal-1"); err != nil || ev != nil {
		t.Fatalf("settled 后不应再有未终结 started：ev=%+v err=%v", ev, err)
	}
}
