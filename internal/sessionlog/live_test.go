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
