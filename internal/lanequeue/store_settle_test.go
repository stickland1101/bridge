package lanequeue

// 6240 §7.2 的回归：Complete 必须在共享 dispatch ledger 留下终结记录，
// 否则 accepted 行永远是「进行中」，dispatch show 误判、跨进程幂等叙述
// 也缺一环。终结写失败不能假成功。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/dispatch"
)

// seedAcceptedClaim 模拟一次成功的派发：started + accepted，PID 是当前
// （短命 serve）进程。
func seedAcceptedClaim(t *testing.T, s *Store, dispatchID string) {
	t.Helper()
	if res, err := dispatch.Claim(s.LedgerPath(), dispatch.ClaimRequest{
		DispatchID: dispatchID, ClaimToken: "tok-" + dispatchID,
		Agent: "pi", WorkingDir: "/work/x", Backend: "colab-a",
		PID: os.Getpid(),
	}); err != nil || res.Status != dispatch.ClaimStarted {
		t.Fatalf("seed claim %s: %+v err=%v", dispatchID, res, err)
	}
	if _, err := dispatch.AppendEvent(s.LedgerPath(), dispatch.Event{
		DispatchID: dispatchID, Kind: dispatch.KindAccepted, Backend: "colab-a",
		Detail: "claim-adopted",
	}); err != nil {
		t.Fatalf("seed accepted %s: %v", dispatchID, err)
	}
}

func TestCompleteWritesLedgerSettlement(t *testing.T) {
	s, _ := testStore(t, 2)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-settle-1", 1)
	seedAcceptedClaim(t, s, "d-settle-1")
	if _, err := s.ClaimTicket(ctx, enq.Ticket.TicketID); err != nil {
		t.Fatalf("ClaimTicket: %v", err)
	}
	if _, err := s.Complete(ctx, "d-settle-1", "done by operator"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	events, err := dispatch.ReadEvents(s.LedgerPath(), "d-settle-1")
	if err != nil {
		t.Fatal(err)
	}
	settled := false
	for _, e := range events {
		if e.Kind == "settled" {
			settled = true
		}
	}
	if !settled {
		t.Fatalf("Complete 应写 ledger 终结记录，实际 events=%+v", events)
	}
	if ev, err := dispatch.UnfinishedStarted(s.LedgerPath(), "d-settle-1"); err != nil || ev != nil {
		t.Fatalf("Complete 后不应再有未终结 started：ev=%+v err=%v", ev, err)
	}
	// 重复 enqueue 同一 dispatch_id 必须返回原票（已终结也不重派）。
	dup := enqueueTest(t, s, "d-settle-1", 1)
	if !dup.Dedup || dup.Ticket.TicketID != enq.Ticket.TicketID {
		t.Fatalf("重复 enqueue 应返回原票：dup=%+v want=%s", dup, enq.Ticket.TicketID)
	}
}

// 终结记录写不进去时必须报错（不能假装成功），票据本身仍已 completed。
func TestCompleteSettlementFailureIsReported(t *testing.T) {
	s, _ := testStore(t, 2)
	ctx := context.Background()
	enq := enqueueTest(t, s, "d-settle-err", 1)
	seedAcceptedClaim(t, s, "d-settle-err")
	if _, err := s.ClaimTicket(ctx, enq.Ticket.TicketID); err != nil {
		t.Fatalf("ClaimTicket: %v", err)
	}
	// ledger 路径换成目录：AppendEvent 必然失败。
	bad := filepath.Join(t.TempDir(), "ledger-is-a-dir")
	if err := os.MkdirAll(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	s.opts.LedgerPath = bad
	if _, err := s.Complete(ctx, "d-settle-err", "done"); err == nil {
		t.Fatal("终结记录写失败时 Complete 必须返回错误，不能假成功")
	}
	tk, err := s.Get(ctx, "d-settle-err")
	if err != nil {
		t.Fatal(err)
	}
	if tk.State != StateCompleted {
		t.Fatalf("票据应已完成（只是终结记录失败），实际 %s", tk.State)
	}
}
