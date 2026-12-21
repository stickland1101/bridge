package lanequeue

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestNoDefaultQueueDepthCap(t *testing.T) {
	s, _ := testStore(t, 0)
	ctx := context.Background()
	// 旧默认 MaxDepth=26，第 27 个会 429。
	for i := 0; i < 40; i++ {
		if _, err := s.Enqueue(ctx, EnqueueRequest{
			DispatchID: "nodepth-" + time.Unix(int64(i), 0).Format("150405"),
			AgentType:  "pi", WorkingDir: "/work/x", TTL: time.Hour,
		}); err != nil {
			t.Fatalf("默认深度帽挡住了第 %d 个队列项: %v", i+1, err)
		}
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.MaxDepth != 0 {
		t.Fatalf("默认 MaxDepth 应为 0（不限），得到 %d", st.MaxDepth)
	}
}

func TestNoDefaultSettleBatchCap(t *testing.T) {
	s, now, st, inbox, tr := newSettleFixture(t)
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("d-nolimit-%02d", i)
		ext := fmt.Sprintf("ext-nolimit-%02d", i)
		dispatchSettleTicket(t, s, id, fmt.Sprintf("lane-nolimit-%02d", i), ext)
	}
	*now = now.Add(20 * time.Minute)
	for i := 0; i < 70; i++ {
		ext := fmt.Sprintf("ext-nolimit-%02d", i)
		writeSettleTranscript(t, tr, "pi-remote", ext, now.Add(-2*time.Minute),
			`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"read"}}`,
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"done"}}}`,
			`{"k":"turn_end","p":{"stopReason":"end_turn","model":"x"}}`)
		writeSettleInbox(t, inbox, fmt.Sprintf("lane-nolimit-%02d", i), "done", 1, now.Add(-time.Minute), ext)
	}
	runSettle(t, st) // baseline observation of all tickets
	res := runSettle(t, st)
	if res.Scanned != 70 || res.Completed != 70 {
		t.Fatalf("default settler scanned=%d completed=%d, details=%+v errors=%v, want all 70", res.Scanned, res.Completed, res.Details[:min(5, len(res.Details))], res.Errors)
	}
}
