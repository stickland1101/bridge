package sessionclient

import (
	"strings"
	"testing"
	"time"
)

func TestHeartbeatToolStateAndWaitingToken(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	tr := NewTurnRetrier(TurnRetryConfig{Attempts: 0}, nil, nil)
	tr.nowFn = func() time.Time { return now }
	tr.SetTraceID("trace-hb")

	open := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"tc-1","title":"go test ./..."}}}`
	tr.ObserveServerLine([]byte(open))
	now = now.Add(90 * time.Second)
	tool, id, elapsed, waiting, _ := tr.HeartbeatFields()
	if tool != "go test ./..." || id != "tc-1" || elapsed != 90000 || waiting != "" {
		t.Fatalf("tool state want go test/tc-1/90000, got %q %q %d %q", tool, id, elapsed, waiting)
	}

	wait := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"tc-1","status":"in_progress"},"waitingToken":"wait-abc"}}`
	tr.ObserveServerLine([]byte(wait))
	_, _, _, waiting, _ = tr.HeartbeatFields()
	if waiting != "wait-abc" {
		t.Fatalf("waiting_token not extracted: %q", waiting)
	}

	done := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"tc-1","status":"completed"}}}`
	tr.ObserveServerLine([]byte(done))
	tool, id, _, waiting, _ = tr.HeartbeatFields()
	if tool != "" || id != "" || waiting != "" {
		t.Fatalf("completed tool must clear state, got %q %q %q", tool, id, waiting)
	}
	if got := tr.SessionID(); !strings.Contains(got, "s1") {
		t.Fatalf("session id not captured: %q", got)
	}
}

func TestExtractWaitingTokenNested(t *testing.T) {
	line := []byte(`{"p":{"_meta":{"bridge":{"waiting_token":"tok-nested"}}}}`)
	if got := extractWaitingToken(line); got != "tok-nested" {
		t.Fatalf("want tok-nested, got %q", got)
	}
	if got := extractWaitingToken([]byte(`{"p":{"waitingToken":"tok-2"}}`)); got != "tok-2" {
		t.Fatalf("want tok-2, got %q", got)
	}
}
