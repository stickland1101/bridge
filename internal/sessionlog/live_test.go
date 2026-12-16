package sessionlog

import (
	"testing"
	"time"
)

func TestLiveSessionsAtExcludesStaleSIDs(t *testing.T) {
	now := time.Unix(1000, 0)
	events := []Event{
		// shim START 只有 trace，后续 acp-remote CONNECT 带 SID 与同 trace。
		{TS: 900, ID: "shim-1", Kind: KindStart, Trace: "tr-1"},
		{TS: 901, ID: "shim-1", Kind: KindRoute, Backend: "colab-a", Trace: "tr-1"},
		{TS: 910, ID: "acp-1", Kind: KindConnect, Backend: "colab-a", SID: "sid-live", Trace: "tr-1"},
		{TS: 995, ID: "acp-1", Kind: KindHeartbeat, Backend: "colab-a", SID: "sid-live", Trace: "tr-1"},

		// 被 DISCONNECT/RETRY/MIGRATE 淘汰的旧 SID，后续心跳不得复活。
		{TS: 920, ID: "old-d", Kind: KindConnect, Backend: "colab-b", SID: "sid-d", Trace: "tr-d"},
		{TS: 930, ID: "old-d", Kind: KindDisconnect, Backend: "colab-b", SID: "sid-d", Trace: "tr-d", Fail: true},
		{TS: 940, ID: "old-d", Kind: KindHeartbeat, Backend: "colab-b", SID: "sid-d", Trace: "tr-d"},
		{TS: 920, ID: "old-r", Kind: KindConnect, Backend: "kaggle-a", SID: "sid-r", Trace: "tr-r"},
		{TS: 931, ID: "old-r", Kind: KindRetry, Backend: "kaggle-a", SID: "sid-r", Trace: "tr-r"},
		{TS: 941, ID: "old-r", Kind: KindHeartbeat, Backend: "kaggle-a", SID: "sid-r", Trace: "tr-r"},
		{TS: 920, ID: "old-m", Kind: KindConnect, Backend: "colab-c", SID: "sid-m", Trace: "tr-m"},
		{TS: 932, ID: "old-m", Kind: KindMigrate, Backend: "colab-d", SID: "sid-m", Trace: "tr-m"},
		{TS: 942, ID: "old-m", Kind: KindHeartbeat, Backend: "colab-d", SID: "sid-m", Trace: "tr-m"},

		// 同 SID RETRY 后重新 CONNECT，只算一条 live。
		{TS: 950, ID: "re", Kind: KindConnect, Backend: "colab-a", SID: "sid-re", Trace: "tr-re"},
		{TS: 960, ID: "re", Kind: KindRetry, Backend: "colab-a", SID: "sid-re", Trace: "tr-re"},
		{TS: 970, ID: "re", Kind: KindConnect, Backend: "colab-a", SID: "sid-re", Trace: "tr-re"},
		{TS: 996, ID: "re", Kind: KindHeartbeat, Backend: "colab-a", SID: "sid-re", Trace: "tr-re"},
	}
	got := LiveSessionsAt(events, now, nil)
	live := map[string]LiveSession{}
	stale := map[string]bool{}
	for _, s := range got {
		if s.State == "running" {
			live[s.SID] = s
		}
		if s.State == "stale" {
			stale[s.SID] = true
		}
	}
	if len(live) != 2 || live["sid-live"].Backend != "colab-a" || live["sid-re"].Backend != "colab-a" {
		t.Fatalf("live 应只有 sid-live 与 sid-re: %+v", got)
	}
	for _, sid := range []string{"sid-d", "sid-r", "sid-m"} {
		if !stale[sid] {
			t.Fatalf("旧 SID %q 应标 stale: %+v", sid, got)
		}
		if _, ok := live[sid]; ok {
			t.Fatalf("旧 SID %q 不得计 live: %+v", sid, got)
		}
	}
}

func TestBuildSessionsMarksStaleUntilResume(t *testing.T) {
	events := []Event{
		{TS: 10, ID: "s", Kind: KindStart},
		{TS: 11, ID: "s", Kind: KindConnect, Backend: "colab-a"},
		{TS: 12, ID: "s", Kind: KindRetry},
	}
	s := BuildSessionsAt(events, time.Unix(13, 0), nil)
	if len(s) != 1 || s[0].State != "stale" {
		t.Fatalf("RETRY 后未重连应标 stale: %+v", s)
	}
	events = append(events, Event{TS: 14, ID: "s", Kind: KindConnect, Backend: "colab-a"})
	s = BuildSessionsAt(events, time.Unix(15, 0), nil)
	if len(s) != 1 || s[0].State != "running" {
		t.Fatalf("CONNECT 后应恢复 running: %+v", s)
	}
}

func TestLiveSessionsAtHeartbeatOnlyUsesAliveCheck(t *testing.T) {
	now := time.Unix(1000, 0)
	events := []Event{
		// START/CONNECT 已滚出 ReadTail 窗口，窗口里只剩旧心跳。没有
		// START 时也必须按最后活跃时间触发 alive 检查，不能默认算 running。
		{TS: 800, ID: "1000000000000-10", Kind: KindHeartbeat, Backend: "colab-a", SID: "sid-old", Trace: "tr-old"},
		// 窗口内新会话：心跳仍在 StaleAfter 内，即使 alive 返回 false 也不应因
		// 时间阈值被淘汰（alive 检查只在超过 StaleAfter 后触发）。
		{TS: 995, ID: "1000000000000-11", Kind: KindHeartbeat, Backend: "colab-a", SID: "sid-new", Trace: "tr-new"},
	}
	var checked []string
	got := LiveSessionsAt(events, now, func(id string) (bool, bool) {
		checked = append(checked, id)
		return false, true
	})
	bySID := map[string]LiveSession{}
	for _, s := range got {
		bySID[s.SID] = s
	}
	if s := bySID["sid-old"]; s.State != "lost" {
		t.Fatalf("旧心跳无 START 时应按 alive=false 标 lost，实际 %+v", s)
	}
	if s := bySID["sid-new"]; s.State != "running" {
		t.Fatalf("窗口内新心跳应保持 running，实际 %+v", s)
	}
	if len(checked) != 1 || checked[0] != "1000000000000-10" {
		t.Fatalf("alive 检查参数 = %v，只应检查超时的旧会话 START/事件 ID", checked)
	}
	if s := bySID["sid-old"]; s.ID != "1000000000000-10" {
		t.Fatalf("LiveSession.ID 应记录 shim 事件 ID，实际 %q", s.ID)
	}
}

func TestLiveSessionsAtHeartbeatOnlyAliveStaysRunning(t *testing.T) {
	now := time.Unix(1000, 0)
	events := []Event{
		{TS: 800, ID: "1000000000000-10", Kind: KindHeartbeat, Backend: "colab-a", SID: "sid-old", Trace: "tr-old"},
	}
	got := LiveSessionsAt(events, now, func(id string) (bool, bool) { return true, true })
	if len(got) != 1 || got[0].State != "running" {
		t.Fatalf("旧心跳但 shim 仍存活时应保持 running: %+v", got)
	}
}
