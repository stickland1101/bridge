package lanequeue

import (
	"context"
	"testing"
	"time"
)

// P0 优先级（数值更高）后来入队也必须排在队首，普通任务位置顺延。
func TestP0PriorityStaysAtQueueHead(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	normal, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-normal", AgentType: "pi", WorkingDir: "/work/x",
		Priority: 10, TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	p0, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "d-p0", AgentType: "pi", WorkingDir: "/work/x",
		Priority: 100, TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p0.Position != 1 {
		t.Fatalf("P0 enqueue position = %d, want 1 (head)", p0.Position)
	}
	if normal.Position != 1 {
		t.Fatalf("normal initial position = %d, want 1", normal.Position)
	}
	next, err := s.PeekNext(ctx)
	if err != nil || next == nil || next.TicketID != p0.Ticket.TicketID {
		t.Fatalf("PeekNext = %+v err=%v, want P0 %s", next, err, p0.Ticket.TicketID)
	}
	view, err := ReadView(s.Path(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Tickets) < 2 || view.Tickets[0].TicketID != p0.Ticket.TicketID || view.Tickets[1].TicketID != normal.Ticket.TicketID {
		t.Fatalf("ReadView order = %+v", view.Tickets)
	}
	claimed, err := s.ClaimTicket(ctx, p0.Ticket.TicketID)
	if err != nil || claimed == nil || claimed.TicketID != p0.Ticket.TicketID {
		t.Fatalf("claim P0 = %+v err=%v", claimed, err)
	}
}
