package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

func writeSessionEvents(t *testing.T, path string, events []sessionlog.Event) {
	t.Helper()
	var sb strings.Builder
	for _, e := range events {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(raw)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sessionEventsFixture(now int64) []sessionlog.Event {
	return []sessionlog.Event{
		// live 远程会话：shim START 只有 trace，acp-remote 的 CONNECT/HEARTBEAT
		// 带 SID 与同一 trace，应归并成一条 live（colab）。
		{TS: now - 100, ID: "1700000000000000000-111", Kind: sessionlog.KindStart, Trace: "tr-live"},
		{TS: now - 99, ID: "1700000000000000000-111", Kind: sessionlog.KindRoute, Backend: "colab-a", Trace: "tr-live"},
		{TS: now - 90, ID: "acp-live", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: "sid-live", Trace: "tr-live"},
		{TS: now - 5, ID: "acp-live", Kind: sessionlog.KindHeartbeat, Backend: "colab-a", SID: "sid-live", Trace: "tr-live"},

		// 旧 SID 被 DISCONNECT 淘汰，后续心跳不能让它复活。
		{TS: now - 80, ID: "old-disconnect", Kind: sessionlog.KindStart, Trace: "tr-disconnect"},
		{TS: now - 79, ID: "old-disconnect", Kind: sessionlog.KindConnect, Backend: "colab-b", SID: "sid-disconnect", Trace: "tr-disconnect"},
		{TS: now - 40, ID: "old-disconnect", Kind: sessionlog.KindDisconnect, Backend: "colab-b", SID: "sid-disconnect", Trace: "tr-disconnect", Reason: "reset", Fail: true},
		{TS: now - 30, ID: "old-disconnect", Kind: sessionlog.KindHeartbeat, Backend: "colab-b", SID: "sid-disconnect", Trace: "tr-disconnect"},

		// 旧 SID 被 RETRY 淘汰。
		{TS: now - 75, ID: "old-retry", Kind: sessionlog.KindStart, Trace: "tr-retry"},
		{TS: now - 74, ID: "old-retry", Kind: sessionlog.KindConnect, Backend: "kaggle-a", SID: "sid-retry", Trace: "tr-retry"},
		{TS: now - 35, ID: "old-retry", Kind: sessionlog.KindRetry, Backend: "kaggle-a", SID: "sid-retry", Trace: "tr-retry", Reason: "net reset"},
		{TS: now - 25, ID: "old-retry", Kind: sessionlog.KindHeartbeat, Backend: "kaggle-a", SID: "sid-retry", Trace: "tr-retry"},

		// 旧 SID 被 MIGRATE 淘汰，没有后续 CONNECT/RESUME。
		{TS: now - 70, ID: "old-migrate", Kind: sessionlog.KindStart, Trace: "tr-migrate"},
		{TS: now - 69, ID: "old-migrate", Kind: sessionlog.KindConnect, Backend: "colab-c", SID: "sid-migrate", Trace: "tr-migrate"},
		{TS: now - 20, ID: "old-migrate", Kind: sessionlog.KindMigrate, Backend: "colab-d", SID: "sid-migrate", Trace: "tr-migrate", Reason: "phase=done result=resumed"},
		{TS: now - 15, ID: "old-migrate", Kind: sessionlog.KindHeartbeat, Backend: "colab-d", SID: "sid-migrate", Trace: "tr-migrate"},

		// 同 SID 被 RETRY 后重新 CONNECT：仍是一条 live，不重复计数。
		{TS: now - 60, ID: "reconnect", Kind: sessionlog.KindStart, Trace: "tr-reconnect"},
		{TS: now - 59, ID: "reconnect", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: "sid-reconnect", Trace: "tr-reconnect"},
		{TS: now - 50, ID: "reconnect", Kind: sessionlog.KindRetry, Backend: "colab-a", SID: "sid-reconnect", Trace: "tr-reconnect"},
		{TS: now - 45, ID: "reconnect", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: "sid-reconnect", Trace: "tr-reconnect"},
		{TS: now - 10, ID: "reconnect", Kind: sessionlog.KindHeartbeat, Backend: "colab-a", SID: "sid-reconnect", Trace: "tr-reconnect"},

		// 已 END 的 SID 不计 live。
		{TS: now - 55, ID: "ended", Kind: sessionlog.KindStart, Trace: "tr-ended"},
		{TS: now - 54, ID: "ended", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: "sid-ended", Trace: "tr-ended"},
		{TS: now - 44, ID: "ended", Kind: sessionlog.KindEnd, Backend: "colab-a", SID: "sid-ended", Trace: "tr-ended"},

		// 本地会话：只有 shim 事件（无 backend），归 local 池。
		{TS: now - 50, ID: "1700000000000000000-222", Kind: sessionlog.KindStart, Trace: "tr-local"},
		{TS: now - 4, ID: "1700000000000000000-222", Kind: sessionlog.KindHeartbeat, Trace: "tr-local"},
	}
}

func TestOverviewSessionCountExcludesStaleSIDsFromSessionLog(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	evPath := filepath.Join(dir, "sessions.jsonl")
	now := time.Now()
	writeSessionEvents(t, evPath, sessionEventsFixture(now.Unix()))

	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":5,"max":10}},`+
			`{"name":"colab-b","state":"active","health_ok":true,"sessions":{"active":5,"max":10}},`+
			`{"name":"colab-c","state":"active","health_ok":true,"sessions":{"active":5,"max":10}}`+
			`],"events":[]}`, now.Unix()))

	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ProviderStatusDir: statusDir,
		SessionEventsPath: evPath,
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	ov := snap.Overview
	checkOverviewSums(t, ov)
	if snap.SessionRegistry == nil || !snap.SessionRegistry.Known {
		t.Fatalf("session registry 应已知: %+v", snap.SessionRegistry)
	}
	reg := snap.SessionRegistry
	if reg.Live != 3 || reg.Stale != 3 {
		t.Fatalf("live=3（colab-a 两条+local 一条）, stale=3（disconnect/retry/migrate）: %+v", reg)
	}
	for _, sid := range []string{"sid-disconnect", "sid-retry", "sid-migrate"} {
		found := false
		for _, got := range reg.StaleSIDs {
			if got == sid {
				found = true
			}
		}
		if !found {
			t.Fatalf("stale SID %q 未进入排除列表: %+v", sid, reg.StaleSIDs)
		}
	}
	// 卡片/provider 上报各 5 条（共 15），live 口径应只认 registry 的 2 条 colab。
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Sessions != 2 {
		t.Fatalf("Colab live 会话应为 2（旧 SID 不得计入，也不应沿用卡片 5/10）: %+v", colab)
	}
	if ov.Sessions != 3 || ov.Sessions != reg.Live {
		t.Fatalf("总 live 会话应为 3（colab 2 + local 1）: ov=%+v reg=%+v", ov, reg)
	}
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.Sessions != 0 {
		t.Fatalf("被 RETRY 淘汰的 kaggle SID 不得计入: %+v", kaggle)
	}
	local := overviewPoolByName(t, ov, OverviewPoolLocal)
	if local.Sessions != 1 {
		t.Fatalf("无 backend 的本地 shim 会话应归 local 池: %+v", local)
	}
}

func TestOverviewPerPoolAggregationUsesLiveRegistry(t *testing.T) {
	cards := []Backend{
		{Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19101", OK: true, Sessions: 9, MaxSessions: 12},
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19102", OK: true, Sessions: 9, MaxSessions: 8},
		{Name: "local", Local: true, OK: true, Sessions: 9, MaxSessions: 8},
		{Name: "edge-1", Kind: "server", URL: "http://127.0.0.1:19103", OK: true, Sessions: 9, MaxSessions: 8},
	}
	reg := &SessionRegistry{
		Known: true,
		Live:  10,
		LiveByPool: map[string]int64{
			OverviewPoolColab:  1,
			OverviewPoolKaggle: 2,
			OverviewPoolLocal:  3,
			OverviewPoolDevice: 4,
		},
	}
	ov := aggregateOverviewWith(cards, overviewSources{Registry: reg})
	checkOverviewSums(t, ov)
	for pool, want := range map[string]int64{
		OverviewPoolColab: 1, OverviewPoolKaggle: 2, OverviewPoolLocal: 3, OverviewPoolDevice: 4,
	} {
		if got := overviewPoolByName(t, ov, pool).Sessions; got != want {
			t.Fatalf("池 %s live 会话=%d 期望 %d", pool, got, want)
		}
	}
	if ov.Sessions != 10 {
		t.Fatalf("总 live 会话=%d 期望 10", ov.Sessions)
	}
}

func TestOverviewMarksColabDataSourceMissing(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"cozy","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		time.Now().Unix()+3600))
	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[],"events":[]}`, time.Now().Unix()))

	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ColabLeasePath:    leasePath,
		ProviderStatusDir: statusDir,
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	snap := c.Refresh(context.Background())
	ov := snap.Overview
	if ov == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	checkOverviewSums(t, ov)
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Sessions != 0 || !colab.DataSourceMissing || !colab.Incomplete {
		t.Fatalf("缺 colab.json 时必须显式标数据源缺失而不是静默 0: %+v", colab)
	}
	if !strings.Contains(colab.IncompleteNote, "数据源缺失") || !strings.Contains(colab.IncompleteNote, "data source missing") {
		t.Fatalf("缺源原因应中英可读: %q", colab.IncompleteNote)
	}
	if !ov.DataSourceMissing || len(ov.DataSourceMissingPools) != 1 || ov.DataSourceMissingPools[0] != OverviewPoolColab {
		t.Fatalf("总览应暴露缺源池: %+v", ov)
	}
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.DataSourceMissing {
		t.Fatalf("已有 kaggle.json 的池不应误标缺源: %+v", kaggle)
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"data_source_missing":true`) {
		t.Fatalf("overview JSON 应带 data_source_missing 标记: %s", raw)
	}

	// 补上 colab.json 后同一路径不应再标缺源。
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[],"events":[]}`, time.Now().Unix()))
	c2 := New(loadRouter(t, ""), cfg)
	snap2 := c2.Refresh(context.Background())
	colab2 := overviewPoolByName(t, snap2.Overview, OverviewPoolColab)
	if colab2.DataSourceMissing || strings.Contains(colab2.IncompleteNote, "数据源缺失") {
		t.Fatalf("colab.json 存在时不应标缺源: %+v", colab2)
	}
}

// TestOverviewTranscriptOnlyRegistryKeepsCardSessions 覆盖事件源不可读、
// registry 仅由磁盘转录构成的情况：转录只观测到 local 时，不得把其它池
// 卡片上报的会话数覆盖成 0（overview 注释承诺此时回退卡片槽数）。
func TestOverviewTranscriptOnlyRegistryKeepsCardSessions(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	sid := "aaaaaaaa-1111-4111-8111-111111111111"
	tr := &SessionTranscripts{
		Known: true, Status: DataSourceStatusOK, Live: 1,
		LiveByPool: map[string]int64{
			OverviewPoolColab: 0, OverviewPoolKaggle: 0, OverviewPoolLocal: 1, OverviewPoolDevice: 0,
		},
		LiveIDs:   []string{sid},
		poolIDs:   map[string]string{strings.ToLower(sid): OverviewPoolLocal},
		UpdatedAt: now.Unix(),
	}
	reg := mergeTranscriptsIntoRegistry(nil, tr, now.Unix())
	if reg == nil || !reg.Known {
		t.Fatalf("转录已知时应得到 known registry: %+v", reg)
	}
	cards := []Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, Sessions: 5, MaxSessions: 10},
	}
	ov := aggregateOverviewWith(cards, overviewSources{Registry: reg})
	checkOverviewSums(t, ov)
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.Sessions != 5 {
		t.Fatalf("事件源不可读时不得用仅转录口径把 Kaggle 卡片 5 覆盖成 %d: %+v", kaggle.Sessions, kaggle)
	}
	if kaggle.LiveSessions == nil || *kaggle.LiveSessions != 0 {
		t.Fatalf("实活对账字段仍应保留 registry 真值 0: %+v", kaggle)
	}
	local := overviewPoolByName(t, ov, OverviewPoolLocal)
	if local.Sessions != 1 {
		t.Fatalf("转录新增的 local 会话仍应计入: %+v", local)
	}
}
