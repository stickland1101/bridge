package sessionlog

import (
	"path/filepath"
	"testing"
	"time"
)

func TestEmitHeartbeatCarriesToolStateIntoSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	w := NewWriter(path, "acp-hb-test", "/work/x")
	w.SetTrace("trace-hb")
	w.Emit(KindStart, "agent", "", 0, false)
	w.EmitHeartbeat("agent", "heartbeat", HeartbeatState{
		ToolCallID: "tc-1", CurrentTool: "go test", ToolElapsedMS: 12000,
		WaitingToken: "wait-1", Progress: true,
	})
	events, _, err := ReadTailChecked(path, 100)
	if err != nil || len(events) != 2 {
		t.Fatalf("read events=%d err=%v", len(events), err)
	}
	if events[1].TSMS == 0 || events[1].CurrentTool != "go test" || events[1].WaitingToken != "wait-1" || !events[1].Progress {
		t.Fatalf("heartbeat event missing tool state: %+v", events[1])
	}
	sessions := BuildSessionsAt(events, time.Now(), nil)
	if len(sessions) != 1 {
		t.Fatalf("want 1 session, got %d", len(sessions))
	}
	s := sessions[0]
	if s.CurrentTool != "go test" || s.ToolCallID != "tc-1" || s.ToolElapsedMS != 12000 || s.WaitingToken != "wait-1" || s.HeartbeatAt == 0 {
		t.Fatalf("session missing heartbeat tool state: %+v", s)
	}
}
