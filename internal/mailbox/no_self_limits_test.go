package mailbox

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestNoDefaultMailboxRetryOrRateCap(t *testing.T) {
	ctx := context.Background()
	s, clock := newTestStore(t, nil)
	mustBind(t, s, Binding{LaneID: "lane-b", LeaseID: "lease-1"})
	mustBind(t, s, Binding{LaneID: "lane-a", LeaseID: "lease-a"})

	// 默认不设每分钟发送配额：超过旧默认 30 条的发送全部通过。
	for i := 0; i < 60; i++ {
		if _, err := s.Send(ctx, SendInput{
			FromLane: "lane-a", IdempotencyKey: fmt.Sprintf("rate-%d", i),
			ToLane: "lane-b", Kind: KindEvent, Body: "msg",
		}); err != nil {
			t.Fatalf("send %d rejected by default rate quota: %v", i+1, err)
		}
	}

	// 默认不设 poll 批上限：一次 Poll 返回全部 60 条（旧默认 20/上限 50）。
	first, err := s.Poll(ctx, PollInput{LaneID: "lane-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Messages) != 60 {
		t.Fatalf("default poll returned %d messages, want all 60", len(first.Messages))
	}
	// 默认不设 retry cap：超过旧默认 5 次仍可投递，Sweep 不强制 dead-letter。
	retry := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "retry-unlimited",
		ToLane: "lane-b", Kind: KindEvent, Body: "retry",
	}).Message
	for i := 1; i <= 6; i++ {
		p, err := s.Poll(ctx, PollInput{LaneID: "lane-b"})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Messages) == 0 {
			t.Fatalf("poll %d returned no messages", i)
		}
		clock.Advance(time.Second)
	}
	sr, err := s.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sr.DeadLettered != 0 {
		t.Fatalf("default sweep dead-lettered %d deliveries, want 0", sr.DeadLettered)
	}
	d, err := s.GetDelivery(ctx, retry.ID, "lane-b")
	if err != nil || d.State == DeliveryDead || d.DeadLetter {
		t.Fatalf("default retry cap dead-lettered delivery: %+v err=%v", d, err)
	}
}
