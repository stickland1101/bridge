package sessionlog

import (
	"path/filepath"
	"testing"
)

func TestWriterAndReadTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	w := NewWriter(path, "sess-1", "/work/okx")
	w.Emit(KindStart, "", "", 0, false)
	w.Emit(KindRoute, "agent-b", "", 0, false)
	w.Emit(KindRetry, "agent-b", "net reset", 0, false)
	w.Emit(KindEnd, "agent-b", "aborted", 137, true)

	events := ReadTail(path, 100)
	if len(events) != 4 {
		t.Fatalf("期望 4 条事件, 得到 %d", len(events))
	}
	if events[0].Kind != KindStart || events[3].Kind != KindEnd {
		t.Fatalf("事件顺序错误: first=%s last=%s", events[0].Kind, events[3].Kind)
	}
	if events[3].Code != 137 || !events[3].Fail {
		t.Fatalf("END 事件字段错误: %+v", events[3])
	}
	// MS 应随时间递增。
	if events[3].MS < events[0].MS {
		t.Fatal("MS 未递增")
	}
}

func TestBuildSessions(t *testing.T) {
	events := []Event{
		{TS: 1, ID: "a", Kind: KindStart},
		{TS: 2, ID: "a", Kind: KindRoute, Backend: "agent-b"},
		{TS: 3, ID: "a", Kind: KindRetry},
		{TS: 4, ID: "a", Kind: KindResume},
		{TS: 5, ID: "a", Kind: KindEnd, Code: 0},
		{TS: 6, ID: "b", Kind: KindStart},
		{TS: 7, ID: "b", Kind: KindFallback, Fail: true, Reason: "unreachable"},
	}
	sessions := BuildSessions(events)
	if len(sessions) != 2 {
		t.Fatalf("期望 2 个会话, 得到 %d", len(sessions))
	}
	// 按开始时间倒序：b 在前。
	if sessions[0].ID != "b" || sessions[1].ID != "a" {
		t.Fatalf("会话排序错误: %s, %s", sessions[0].ID, sessions[1].ID)
	}
	a := sessions[1]
	if a.State != "success" || a.Retries != 1 || a.Backend != "agent-b" {
		t.Fatalf("会话 a 聚合错误: %+v", a)
	}
	b := sessions[0]
	if b.State != "fallback" || !b.FellBack || !b.Fail {
		t.Fatalf("会话 b 聚合错误: %+v", b)
	}
}

func TestFailureEvents(t *testing.T) {
	events := []Event{
		{TS: 1, ID: "a", Kind: KindStart},
		{TS: 2, ID: "a", Kind: KindRoute},
		{TS: 3, ID: "a", Kind: KindDisconnect, Reason: "reset"},
		{TS: 4, ID: "a", Kind: KindRetry},
		{TS: 5, ID: "a", Kind: KindEnd, Code: 137},
		{TS: 6, ID: "b", Kind: KindStart},
		{TS: 7, ID: "b", Kind: KindEnd, Code: 0},
	}
	fails := FailureEvents(events)
	// 应有 2 条: DISCONNECT(ts3) 和 END code=137(ts5)，按时间倒序。
	if len(fails) != 2 {
		t.Fatalf("期望 2 条失败事件, 得到 %d", len(fails))
	}
	if fails[0].TS != 5 || fails[1].TS != 3 {
		t.Fatalf("失败事件排序错误: ts=%d,%d", fails[0].TS, fails[1].TS)
	}
}

func TestNilWriterNoop(t *testing.T) {
	var w *Writer
	w.Emit(KindStart, "", "", 0, false) // 不应 panic
}
