package dash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

type fakeCodegConns struct {
	conns []sched.CodegConnection
	err   error
	calls int
}

func (f *fakeCodegConns) ListConnections(ctx context.Context) ([]sched.CodegConnection, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.conns, nil
}

func (f *fakeCodegConns) DisconnectConnection(ctx context.Context, id string) error { return nil }

func (f *fakeCodegConns) GetSessionSnapshot(ctx context.Context, id string) (*sched.CodegSessionSnapshot, error) {
	return &sched.CodegSessionSnapshot{}, nil
}

func writeTranscriptFile(t *testing.T, path string, mtime time.Time, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestScanTranscriptSessionsRulesDedupeAndPools(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	fresh := now.Add(-time.Minute)
	stale := now.Add(-2 * time.Hour)

	colabID := "aaaaaaaa-1111-4111-8111-111111111111"
	kaggleID := "bbbbbbbb-2222-4222-8222-222222222222"
	extraID := "cccccccc-3333-4333-8333-333333333333"
	settledID := "dddddddd-4444-4444-8444-444444444444"
	usageID := "eeeeeeee-5555-4555-8555-555555555555"
	usageAltID := "ffffffff-6666-4666-8666-666666666666"
	staleID := "12121212-7777-4777-8777-777777777777"
	archiveID := "34343434-8888-4888-8888-888888888888"

	// 嵌套 agent 子目录 + 同 UUID 重复文件（必须按 UUID 去重）。
	writeTranscriptFile(t, filepath.Join(root, "pi", colabID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	writeTranscriptFile(t, filepath.Join(root, "pi-remote", colabID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)
	writeTranscriptFile(t, filepath.Join(root, "pi", kaggleID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	// 无事件映射的转录 UUID 默认归 local 池。
	writeTranscriptFile(t, filepath.Join(root, "pi", extraID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	// turn_end 结尾 = 回合已收敛，不算 live。
	writeTranscriptFile(t, filepath.Join(root, "pi", settledID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	// 尾部只有 usage_update，不算 live（两种常见 JSON 形状都要覆盖）。
	writeTranscriptFile(t, filepath.Join(root, "pi", usageID+".jsonl"), fresh,
		`{"k":"usage_update","used":1,"size":100}`)
	writeTranscriptFile(t, filepath.Join(root, "pi", usageAltID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"usage_update","used":1,"size":100}}`)
	// turn_end 后跟尾随 usage_update 仍应判为已收敛（跳过尾部 usage 找最后有效事件）。
	writeTranscriptFile(t, filepath.Join(root, "pi", settledID+"-u.jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
		`{"k":"usage_update","used":1,"size":100}`)
	// mtime 过期 = 不在增长，不算 live。
	writeTranscriptFile(t, filepath.Join(root, "pi", staleID+".jsonl"), stale,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	// 已结算归档 .jsonl.gz 永不判活。
	writeTranscriptFile(t, filepath.Join(root, "pi", archiveID+".jsonl.gz"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)

	poolByID := map[string]string{
		colabID:  OverviewPoolColab,
		kaggleID: OverviewPoolKaggle,
	}
	tr := scanTranscriptSessions(root, now, time.Hour, poolByID)
	if !tr.Known || tr.Status != DataSourceStatusOK {
		t.Fatalf("转录目录可读应为 ok: %+v", tr)
	}
	if tr.Live != 3 {
		t.Fatalf("live 应=3（colab/kaggle/local 各 1），got %d: %+v", tr.Live, tr)
	}
	if tr.LiveByPool[OverviewPoolColab] != 1 || tr.LiveByPool[OverviewPoolKaggle] != 1 ||
		tr.LiveByPool[OverviewPoolLocal] != 1 {
		t.Fatalf("按池拆分不对: %+v", tr.LiveByPool)
	}
	if tr.Deduped != 1 {
		t.Fatalf("重复 UUID 应去重 1 条: %+v", tr)
	}
	if tr.Settled != 2 || tr.UsageOnly != 2 || tr.StaleSkipped != 1 || tr.ArchiveSkipped != 1 {
		t.Fatalf("排除计数不对（settled=2 usage=2 stale=1 archive=1）: %+v", tr)
	}
	if tr.UpdatedAt <= 0 || tr.AgeS == nil {
		t.Fatalf("转录统计必须带新鲜度: %+v", tr)
	}

	// 目录缺失 = No Data，不能当 0 live。
	missing := scanTranscriptSessions(filepath.Join(root, "nope"), now, time.Hour, nil)
	if missing.Known || missing.Status != DataSourceStatusNoData || missing.AgeS != nil {
		t.Fatalf("缺失目录应为 no_data 且无伪年龄: %+v", missing)
	}
	if missing.LiveByPool != nil {
		t.Fatalf("缺失目录不得发布 live_by_pool 的 0（会被误读成观测到 0）: %+v", missing.LiveByPool)
	}
}

func TestMergeTranscriptsWithRegistryDedupesAndKeepsStaleExcluded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	colabID := "aaaaaaaa-1111-4111-8111-111111111111"
	localExtra := "bbbbbbbb-2222-4222-8222-222222222222"
	events := []sessionlog.Event{
		{TS: now.Unix() - 100, ID: "acp-1", Kind: sessionlog.KindStart, Trace: "tr-1"},
		{TS: now.Unix() - 90, ID: "acp-1", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: colabID, Trace: "tr-1"},
		{TS: now.Unix() - 5, ID: "acp-1", Kind: sessionlog.KindHeartbeat, Backend: "colab-a", SID: colabID, Trace: "tr-1"},
		// 被 DISCONNECT 淘汰的旧 SID 不得因转录文件存在而复活或重复计数。
		{TS: now.Unix() - 80, ID: "acp-old", Kind: sessionlog.KindStart, Trace: "tr-old"},
		{TS: now.Unix() - 79, ID: "acp-old", Kind: sessionlog.KindConnect, Backend: "kaggle-a", SID: "old-sid", Trace: "tr-old"},
		{TS: now.Unix() - 40, ID: "acp-old", Kind: sessionlog.KindDisconnect, Backend: "kaggle-a", SID: "old-sid", Trace: "tr-old", Fail: true},
		{TS: now.Unix() - 30, ID: "acp-old", Kind: sessionlog.KindHeartbeat, Backend: "kaggle-a", SID: "old-sid", Trace: "tr-old"},
	}
	reg := buildSessionRegistry(events, now, nil)
	if reg.Live != 1 || reg.Stale != 1 {
		t.Fatalf("事件流基线 live=1 stale=1: %+v", reg)
	}
	tr := &SessionTranscripts{
		Known: true, Status: DataSourceStatusOK, Live: 2, LiveByPool: map[string]int64{
			OverviewPoolColab: 0, OverviewPoolKaggle: 1, OverviewPoolLocal: 1, OverviewPoolDevice: 0,
		},
		LiveIDs: []string{colabID, localExtra},
		poolIDs: map[string]string{
			strings.ToLower(colabID):    OverviewPoolColab,
			strings.ToLower(localExtra): OverviewPoolLocal,
		},
		UpdatedAt: now.Unix() - 1,
	}
	merged := mergeTranscriptsIntoRegistry(reg, tr, now.Unix())
	if merged.Live != 2 {
		t.Fatalf("重叠按 UUID 只计一次，新增 1 条后 live=2: %+v", merged)
	}
	if merged.EventLive != 1 || merged.TranscriptLive != 2 || merged.TranscriptAdded != 1 || merged.TranscriptOverlap != 1 {
		t.Fatalf("去重账本不对: %+v", merged)
	}
	if merged.LiveByPool[OverviewPoolColab] != 1 || merged.LiveByPool[OverviewPoolLocal] != 1 ||
		merged.LiveByPool[OverviewPoolKaggle] != 0 {
		t.Fatalf("合并后按池拆分不对（stale kaggle 不得计入）: %+v", merged.LiveByPool)
	}
	if merged.Stale != 1 {
		t.Fatalf("stale 计数不应被转录改动: %+v", merged)
	}
}

func TestCodegConnectionsDeduplicateAndDistinguishErrors(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	connID := "aaaaaaaa-1111-4111-8111-111111111111"
	api := &fakeCodegConns{conns: []sched.CodegConnection{
		{ID: connID, AgentType: "pi-remote", Status: "connected"},
		{ID: strings.ToUpper(connID), AgentType: "pi-remote", Status: "connected"},
	}}
	cg := collectCodegConnections(context.Background(), api, now.Unix())
	if !cg.Known || cg.Status != DataSourceStatusOK {
		t.Fatalf("codeg 列表成功应为 ok: %+v", cg)
	}
	if cg.Count == nil || *cg.Count != 1 || cg.Deduped != 1 || cg.RawRows != 2 {
		t.Fatalf("expected one unique connection from two API rows: %+v", cg)
	}
	if cg.AgeS == nil || *cg.AgeS != 0 {
		t.Fatalf("新采集 codeg 连接年龄应为 0: %+v", cg)
	}

	// 调用失败 = Error，不伪装 0 连接。
	failed := collectCodegConnections(context.Background(), &fakeCodegConns{err: errors.New("boom")}, now.Unix())
	if failed.Known || failed.Status != DataSourceStatusError || failed.Error != "boom" || failed.Count != nil || failed.AgeS != nil {
		t.Fatalf("codeg 调用失败应为 error 保留原因: %+v", failed)
	}
	malformed := collectCodegConnections(context.Background(), &fakeCodegConns{conns: []sched.CodegConnection{{}}}, now.Unix())
	if malformed.Status != DataSourceStatusError || malformed.Count != nil {
		t.Fatalf("missing ID was treated as a count: %+v", malformed)
	}
	empty := collectCodegConnections(context.Background(), &fakeCodegConns{}, now.Unix())
	if empty.Status != DataSourceStatusOK || empty.Count == nil || *empty.Count != 0 {
		t.Fatalf("successful empty response should be observed zero: %+v", empty)
	}
}

func TestSessionReconciliationThreeSources(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ptr := func(v int64) *int64 { return &v }
	reg := &SessionRegistry{
		Known: true, Live: 2, EventLive: 2, LiveByPool: map[string]int64{
			OverviewPoolColab: 1, OverviewPoolKaggle: 1, OverviewPoolLocal: 0, OverviewPoolDevice: 0,
		},
		UpdatedAt: now.Unix() - 2, AgeS: ptr(2),
	}
	relay := &RelayState{
		Reported: true, Updated: now.Unix() - 1,
		Groups: []RelayGroup{{ID: "18881", Agents: 2}},
	}
	codegOK := &CodegConnections{
		Known: true, Status: DataSourceStatusOK, Count: ptr(2), UpdatedAt: now.Unix(), AgeS: ptr(0),
	}

	rc := buildSessionReconciliation(reg, "", relay, codegOK, now.Unix())
	if rc == nil || !rc.OK || rc.Mismatch || rc.Degraded {
		t.Fatalf("三源一致时不应失配/降级: %+v", rc)
	}
	if len(rc.Sources) != 3 || len(rc.Checks) != 3 {
		t.Fatalf("必须固定输出三源三检: %+v", rc)
	}
	if len(rc.Sources[0].ByPool) == 0 {
		t.Fatalf("会话源必须带按池拆分: %+v", rc.Sources[0])
	}

	// registry=2 vs codeg=0（codeg 源明确 ok）→ 数值失配必须显式 mismatch/红标。
	codegZero := &CodegConnections{Known: true, Status: DataSourceStatusOK, Count: ptr(0), UpdatedAt: now.Unix(), AgeS: ptr(0)}
	rc = buildSessionReconciliation(reg, "", relay, codegZero, now.Unix())
	if !rc.Mismatch || rc.OK {
		t.Fatalf("registry≠codeg 应显式失配: %+v", rc)
	}
	if c := rc.Checks[0]; c.Key != "registry_vs_codeg" || c.Status != "mismatch" || c.Delta == nil || *c.Delta != 2 {
		t.Fatalf("registry_vs_codeg 检查不对: %+v", c)
	}

	// relay=0 但 registry/codeg 有会话 → 存在性失配（口径不同不混加）。
	relayZero := &RelayState{Reported: true, Updated: now.Unix() - 1, Groups: []RelayGroup{{ID: "18881", Agents: 0}}}
	rc = buildSessionReconciliation(reg, "", relayZero, codegOK, now.Unix())
	if !rc.Mismatch {
		t.Fatalf("relay 与 registry 存在性应失配: %+v", rc)
	}
	if c := rc.Checks[1]; c.Key != "registry_vs_relay" || c.Status != "mismatch" {
		t.Fatalf("registry_vs_relay 应 mismatch: %+v", c)
	}

	// codeg 缺失 = No Data：Count 必须 nil（不是 0），检查降级且 UI 有据可标。
	codegMissing := &CodegConnections{Status: DataSourceStatusNoData, Detail: "未配置 codeg API"}
	rc = buildSessionReconciliation(reg, "", relay, codegMissing, now.Unix())
	if !rc.Degraded || rc.OK || rc.Mismatch {
		t.Fatalf("缺 codeg 源应为 degraded 而非可信一致/失配: %+v", rc)
	}
	if rc.Sources[2].Status != DataSourceStatusNoData || rc.Sources[2].Count != nil {
		t.Fatalf("No Data 源 Count 必须为 nil 而不是 0: %+v", rc.Sources[2])
	}
	if rc.Checks[0].Status != "degraded" || !strings.Contains(rc.Summary, "No Data") {
		t.Fatalf("缺源检查应 degraded 并在 summary 标出: %+v", rc)
	}

	// registry 缺失也不能当 0：Count=nil 且降级。
	rc = buildSessionReconciliation(nil, "", nil, codegMissing, now.Unix())
	if rc.Sources[0].Count != nil || rc.Sources[0].Status != DataSourceStatusNoData {
		t.Fatalf("缺 registry 必须以 No Data/nil 显示: %+v", rc.Sources[0])
	}
	if rc.Sources[1].Count != nil || rc.Sources[1].Status != DataSourceStatusNoData {
		t.Fatalf("缺 relay 必须以 No Data/nil 显示: %+v", rc.Sources[1])
	}

	// 过期 relay 即使数值在也降级。
	relayStale := &RelayState{Reported: true, Updated: now.Unix() - 120, Stale: true, Groups: []RelayGroup{{ID: "18881", Agents: 2}}}
	rc = buildSessionReconciliation(reg, "", relayStale, codegOK, now.Unix())
	if !rc.Degraded || !strings.Contains(rc.Summary, "过期") {
		t.Fatalf("过期 relay 应降级并标过期: %+v", rc)
	}
}

// cloneSessionReconciliation 是概览与 /api/state 的必经深拷贝：by_pool 必须
// 原样保留（含 0 值池），count 不丢，no_data 源不得被补成 0 或空聚合。
func TestCloneSessionReconciliationKeepsByPool(t *testing.T) {
	count := int64(3)
	rc := &SessionReconciliation{
		Sources: []ReconcileSource{
			{
				Key: "session_registry", Status: DataSourceStatusOK, Count: &count,
				ByPool: map[string]int64{
					OverviewPoolColab: 1, OverviewPoolKaggle: 1,
					OverviewPoolLocal: 1, OverviewPoolDevice: 0,
				},
			},
			{Key: "codeg_connections", Status: DataSourceStatusNoData},
		},
	}
	out := cloneSessionReconciliation(rc)
	if out == nil || len(out.Sources) != 2 {
		t.Fatalf("克隆结果不完整: %+v", out)
	}
	got := out.Sources[0].ByPool
	if got[OverviewPoolColab] != 1 || got[OverviewPoolKaggle] != 1 ||
		got[OverviewPoolLocal] != 1 || got[OverviewPoolDevice] != 0 || len(got) != 4 {
		t.Fatalf("深拷贝后 by_pool 丢失或错位: %+v", got)
	}
	if out.Sources[0].Count == nil || *out.Sources[0].Count != count {
		t.Fatalf("深拷贝后 count 必须保留: %+v", out.Sources[0])
	}
	if nd := out.Sources[1]; nd.Count != nil || nd.ByPool != nil {
		t.Fatalf("no_data 源不得被补成 0 或空聚合: %+v", nd)
	}
	got[OverviewPoolColab] = 99
	if rc.Sources[0].ByPool[OverviewPoolColab] != 1 {
		t.Fatalf("克隆与原对象共享 by_pool map: %+v", rc.Sources[0].ByPool)
	}
}

// 多池会话输入夹具：事件聚合 -> buildSessionReconciliation -> 快照深拷贝 ->
// /api/state JSON 全链路必须保留 by_pool（含 0 值池），且缺失源保持 no_data，
// 不把缺失补成 0；freshness 随源透传。
func TestSessionReconcileMultiPoolFixtureByPoolSurvivesCloneAndAPI(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	nowUnix := now.Unix()
	colabA := "11111111-1111-4111-8111-111111111111"
	colabB := "22222222-2222-4222-8222-222222222222"
	kaggleA := "33333333-3333-4333-8333-333333333333"
	localA := "44444444-4444-4444-8444-444444444444"
	events := []sessionlog.Event{
		{TS: nowUnix - 30, ID: "acp-c1", Kind: sessionlog.KindStart, Trace: "tr-c1"},
		{TS: nowUnix - 29, ID: "acp-c1", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: colabA, Trace: "tr-c1"},
		{TS: nowUnix - 2, ID: "acp-c1", Kind: sessionlog.KindHeartbeat, Backend: "colab-a", SID: colabA, Trace: "tr-c1"},
		{TS: nowUnix - 30, ID: "acp-c2", Kind: sessionlog.KindStart, Trace: "tr-c2"},
		{TS: nowUnix - 29, ID: "acp-c2", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: colabB, Trace: "tr-c2"},
		{TS: nowUnix - 2, ID: "acp-c2", Kind: sessionlog.KindHeartbeat, Backend: "colab-a", SID: colabB, Trace: "tr-c2"},
		{TS: nowUnix - 28, ID: "acp-k1", Kind: sessionlog.KindStart, Trace: "tr-k1"},
		{TS: nowUnix - 27, ID: "acp-k1", Kind: sessionlog.KindConnect, Backend: "kaggle-a", SID: kaggleA, Trace: "tr-k1"},
		{TS: nowUnix - 2, ID: "acp-k1", Kind: sessionlog.KindHeartbeat, Backend: "kaggle-a", SID: kaggleA, Trace: "tr-k1"},
		{TS: nowUnix - 26, ID: "acp-l1", Kind: sessionlog.KindStart, Trace: "tr-l1"},
		{TS: nowUnix - 25, ID: "acp-l1", Kind: sessionlog.KindConnect, Backend: "local-a", SID: localA, Trace: "tr-l1"},
		{TS: nowUnix - 2, ID: "acp-l1", Kind: sessionlog.KindHeartbeat, Backend: "local-a", SID: localA, Trace: "tr-l1"},
	}
	pools := map[string]string{
		"colab-a":  OverviewPoolColab,
		"kaggle-a": OverviewPoolKaggle,
		"local-a":  OverviewPoolLocal,
	}
	reg := buildSessionRegistry(events, now, nil, pools)
	reg.Source = "fixture:multi-pool-events"
	reg.UpdatedAt = nowUnix - 1
	reg.AgeS = dataSourceAge(nowUnix, reg.UpdatedAt)
	relay := &RelayState{
		Observed: true, Reported: true, Updated: nowUnix - 2,
		Groups: []RelayGroup{
			{ID: "18881", Enabled: true, Agents: 2, Members: []string{"colab-a"}},
			{ID: "18882", Enabled: true, Agents: 1, Members: []string{"kaggle-a"}},
			{ID: "18883", Enabled: true, Agents: 1, Members: []string{"local-a"}},
		},
	}
	rc := buildSessionReconciliation(reg, "", relay, nil, nowUnix)
	if rc == nil {
		t.Fatal("buildSessionReconciliation returned nil")
	}
	cloned := cloneSessionReconciliation(rc)
	if cloned == nil {
		t.Fatal("cloneSessionReconciliation returned nil")
	}
	regSrc := reconcileSourceByKey(cloned.Sources, "session_registry")
	if regSrc.Status != DataSourceStatusOK || regSrc.Count == nil || *regSrc.Count != 4 {
		t.Fatalf("多池 registry 源计数应为 4: %+v", regSrc)
	}
	wantPools := map[string]int64{
		OverviewPoolColab: 2, OverviewPoolKaggle: 1,
		OverviewPoolLocal: 1, OverviewPoolDevice: 0,
	}
	for pool, want := range wantPools {
		if got, ok := regSrc.ByPool[pool]; !ok || got != want {
			t.Fatalf("多池 registry 源深拷贝后 %s by_pool=%d (ok=%t) 期望 %d: %+v", pool, got, ok, want, regSrc.ByPool)
		}
	}
	var sum int64
	for _, n := range regSrc.ByPool {
		sum += n
	}
	if sum != *regSrc.Count {
		t.Fatalf("by_pool 求和 %d 与 count %d 不一致: %+v", sum, *regSrc.Count, regSrc.ByPool)
	}
	if regSrc.UpdatedAt != nowUnix-1 || regSrc.AgeS == nil || *regSrc.AgeS != 1 {
		t.Fatalf("registry 源 freshness 丢失: updated_at=%d age_s=%v", regSrc.UpdatedAt, regSrc.AgeS)
	}
	relaySrc := reconcileSourceByKey(cloned.Sources, "relay_agents")
	if relaySrc.Status != DataSourceStatusOK || relaySrc.Count == nil || *relaySrc.Count != 4 {
		t.Fatalf("多池 relay 源计数应为 4: %+v", relaySrc)
	}
	if relaySrc.ByPool[OverviewPoolColab] != 2 || relaySrc.ByPool[OverviewPoolKaggle] != 1 || relaySrc.ByPool[OverviewPoolLocal] != 1 {
		t.Fatalf("多池 relay 源 by_pool 丢失: %+v", relaySrc.ByPool)
	}
	raw, err := json.Marshal(cloned)
	if err != nil {
		t.Fatalf("marshal session_reconcile: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal session_reconcile: %v", err)
	}
	srcs, _ := decoded["sources"].([]any)
	if len(srcs) == 0 {
		t.Fatalf("JSON 缺 sources: %s", raw)
	}
	first, _ := srcs[0].(map[string]any)
	bp, _ := first["by_pool"].(map[string]any)
	if bp[OverviewPoolColab] != float64(2) || bp[OverviewPoolKaggle] != float64(1) || bp[OverviewPoolLocal] != float64(1) {
		t.Fatalf("JSON 序列化后 by_pool 丢失: %s", raw)
	}
	missing := cloneSessionReconciliation(buildSessionReconciliation(nil, "", nil, nil, nowUnix))
	for _, src := range missing.Sources {
		if src.Count != nil || src.ByPool != nil || src.AgeS != nil {
			t.Fatalf("缺失源 %s 必须 no_data 且不带 count/by_pool/age_s: %+v", src.Key, src)
		}
	}
}

func TestRefreshReconcilesRegistryTranscriptsRelayAndCodeg(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now()
	nowUnix := now.Unix()
	evPath := filepath.Join(dir, "sessions.jsonl")
	trDir := filepath.Join(dir, "acp-transcripts")
	statusDir := filepath.Join(dir, "provider-status")

	colabID := "aaaaaaaa-1111-4111-8111-111111111111"
	kaggleID := "bbbbbbbb-2222-4222-8222-222222222222"
	localID := "cccccccc-3333-4333-8333-333333333333"
	staleID := "dddddddd-4444-4444-8444-444444444444"

	writeSessionEvents(t, evPath, []sessionlog.Event{
		{TS: nowUnix - 30, ID: "acp-1", Kind: sessionlog.KindStart, Trace: "tr-1"},
		{TS: nowUnix - 29, ID: "acp-1", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: colabID, Trace: "tr-1"},
		{TS: nowUnix - 2, ID: "acp-1", Kind: sessionlog.KindHeartbeat, Backend: "colab-a", SID: colabID, Trace: "tr-1"},
		{TS: nowUnix - 28, ID: "acp-2", Kind: sessionlog.KindStart, Trace: "tr-2"},
		{TS: nowUnix - 27, ID: "acp-2", Kind: sessionlog.KindConnect, Backend: "kaggle-a", SID: kaggleID, Trace: "tr-2"},
		{TS: nowUnix - 2, ID: "acp-2", Kind: sessionlog.KindHeartbeat, Backend: "kaggle-a", SID: kaggleID, Trace: "tr-2"},
		// stale SID 被淘汰；即便盘上留着同名转录也不得复活。
		{TS: nowUnix - 26, ID: "acp-old", Kind: sessionlog.KindStart, Trace: "tr-old"},
		{TS: nowUnix - 25, ID: "acp-old", Kind: sessionlog.KindConnect, Backend: "colab-b", SID: staleID, Trace: "tr-old"},
		{TS: nowUnix - 20, ID: "acp-old", Kind: sessionlog.KindDisconnect, Backend: "colab-b", SID: staleID, Trace: "tr-old", Fail: true},
	})
	fresh := now.Add(-time.Minute)
	writeTranscriptFile(t, filepath.Join(trDir, "pi", colabID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	writeTranscriptFile(t, filepath.Join(trDir, "pi", kaggleID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	// 事件流未覆盖的活跃转录补入 local。
	writeTranscriptFile(t, filepath.Join(trDir, "pi", localID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"tool_call"}}`)
	writeTranscriptFile(t, filepath.Join(trDir, "pi", staleID+".jsonl"), fresh,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)

	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":9,"max":10}}],"events":[]}`, nowUnix))
	writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"kaggle-a","state":"active","health_ok":true,"sessions":{"active":9,"max":10}}],"events":[]}`, nowUnix))

	relayStatus := filepath.Join(dir, "relay-status.json")
	writeFile(t, relayStatus, fmt.Sprintf(`{"version":1,"pid":1,"updated":%d,"groups":[
		{"id":"18881","enabled":true,"agents":3,"members":["colab"],"updated":%d}]}`, nowUnix, nowUnix))

	codegAPI := &fakeCodegConns{conns: []sched.CodegConnection{
		{ID: colabID, AgentType: "pi-remote", Status: "connected"},
		{ID: kaggleID, AgentType: "pi-remote", Status: "connected"},
		{ID: localID, AgentType: "pi-remote", Status: "connected"},
		{ID: colabID, AgentType: "pi-remote", Status: "connected"},
	}}
	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ProviderStatusDir: statusDir,
		SessionEventsPath: evPath,
		TranscriptsDir:    trDir,
		RelayControlPath:  filepath.Join(dir, "relay-control.json"),
		RelayStatusPath:   relayStatus,
		CodegAPI:          codegAPI,
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	snap := c.Refresh(context.Background())

	if snap.SessionRegistry == nil || !snap.SessionRegistry.Known {
		t.Fatalf("registry 应已知: %+v", snap.SessionRegistry)
	}
	if snap.SessionRegistry.Live != 3 || snap.SessionRegistry.EventLive != 2 ||
		snap.SessionRegistry.TranscriptAdded != 1 || snap.SessionRegistry.TranscriptOverlap != 2 {
		t.Fatalf("事件+转录去重并集应为 3（事件 2 + 新增 1，重叠 2）: %+v", snap.SessionRegistry)
	}
	if snap.SessionRegistry.LiveByPool[OverviewPoolColab] != 1 ||
		snap.SessionRegistry.LiveByPool[OverviewPoolKaggle] != 1 ||
		snap.SessionRegistry.LiveByPool[OverviewPoolLocal] != 1 {
		t.Fatalf("按池拆分 colab/kaggle/local 应各 1（stale 被转录复活属于错误）: %+v", snap.SessionRegistry.LiveByPool)
	}
	if snap.SessionTranscripts == nil || !snap.SessionTranscripts.Known {
		t.Fatalf("转录源应已知: %+v", snap.SessionTranscripts)
	}
	if snap.CodegConnections == nil || !snap.CodegConnections.Known || snap.CodegConnections.Count == nil || *snap.CodegConnections.Count != 3 {
		t.Fatalf("codeg 连接按 UUID 去重后应 3: %+v", snap.CodegConnections)
	}
	if snap.SessionReconcile == nil || snap.SessionReconcile.OK ||
		!snap.SessionReconcile.Mismatch || snap.SessionReconcile.Degraded {
		t.Fatalf("transcript-enriched overview agrees with Codeg but independent event count does not: %+v", snap.SessionReconcile)
	}
	if got := snap.SessionReconcile.Sources[0].ByPool; got[OverviewPoolColab] != 1 || got[OverviewPoolKaggle] != 1 {
		t.Fatalf("快照深拷贝后 by_pool 应保留事件源多池拆分: %+v", got)
	}
	if d := snap.SessionReconcile.Checks[0].Delta; d == nil || *d != -1 {
		t.Fatalf("expected event count 2 - API count 3 = -1: %+v", snap.SessionReconcile.Checks[0])
	}
	if snap.Overview == nil || snap.Overview.SessionReconcile == nil {
		t.Fatalf("overview 必须透传三源对账: %+v", snap.Overview)
	}
	ov := snap.Overview
	checkOverviewSums(t, ov)
	if ov.Sessions != 3 {
		t.Fatalf("概览 live 会话总数应为 3: %+v", ov)
	}
	for pool, want := range map[string]int64{
		OverviewPoolColab: 1, OverviewPoolKaggle: 1, OverviewPoolLocal: 1,
	} {
		if got := overviewPoolByName(t, ov, pool).Sessions; got != want {
			t.Fatalf("池 %s 会话=%d 期望 %d", pool, got, want)
		}
	}
	if ov.SessionsAgeS == nil {
		t.Fatalf("概览会话数必须带新鲜度 age_s: %+v", ov)
	}

	// The event envelope remains independent of the transcript union.
	trEnv := envelopeBySource(t, snap.DataSources, "session_transcripts")
	if trEnv.Status != DataSourceStatusOK || trEnv.Scope == "" || trEnv.AgeS == nil {
		t.Fatalf("session_transcripts 信封应为 ok 带口径/年龄: %+v", trEnv)
	}
	cgEnv := envelopeBySource(t, snap.DataSources, "codeg_connections")
	if cgEnv.Status != DataSourceStatusOK || cgEnv.Scope == "" {
		t.Fatalf("codeg_connections 信封应为 ok 带口径: %+v", cgEnv)
	}
	regEnv := envelopeBySource(t, snap.DataSources, "session_registry")
	if regEnv.Status != DataSourceStatusOK || !strings.Contains(regEnv.Detail, "event_live=2") {
		t.Fatalf("session_registry envelope should describe 2 observed event sessions: %+v", regEnv)
	}

	// API/UI backtest：/api/state 带 session_reconcile，页面有渲染锚点。
	h := c.Handler("")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state?full=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d: %s", rec.Code, rec.Body.String())
	}
	var apiPayload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &apiPayload); err != nil {
		t.Fatalf("api state JSON invalid: %v", err)
	}
	raw := rec.Body.String()
	for _, want := range []string{`"session_reconcile"`, `"session_transcripts"`, `"codeg_connections"`, `"registry_vs_codeg"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("/api/state 缺 %s", want)
		}
	}
	sr, _ := apiPayload["session_reconcile"].(map[string]any)
	srcs, _ := sr["sources"].([]any)
	if len(srcs) == 0 {
		t.Fatalf("/api/state 缺 session_reconcile.sources: %v", sr)
	}
	first, _ := srcs[0].(map[string]any)
	bp, _ := first["by_pool"].(map[string]any)
	if bp[OverviewPoolColab] != float64(1) || bp[OverviewPoolKaggle] != float64(1) {
		t.Fatalf("/api/state session_reconcile.sources[0].by_pool 丢失: %v", first)
	}
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `id="sessionRecon"`) {
		t.Fatalf("页面缺会话三源对账锚点: code=%d", page.Code)
	}

	// codeg 连接数失配时必须显式 mismatch（供 UI 红标），而不是静默吞掉。
	codegAPI.conns = codegAPI.conns[:1]
	cfgMismatch := cfg
	cfgMismatch.TranscriptsDir = filepath.Join(dir, "empty-transcripts")
	if err := os.MkdirAll(cfgMismatch.TranscriptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	c2 := New(loadRouter(t, ""), cfgMismatch)
	snap2 := c2.Refresh(context.Background())
	if snap2.SessionReconcile == nil || !snap2.SessionReconcile.Mismatch {
		t.Fatalf("codeg 少报时应显式 mismatch: %+v", snap2.SessionReconcile)
	}
	if snap2.Overview == nil || snap2.Overview.SessionReconcile == nil || !snap2.Overview.SessionReconcile.Mismatch {
		t.Fatalf("overview 也必须透传 mismatch 供红标: %+v", snap2.Overview)
	}
}

func TestBackendPoolAttributionUsesMetadataNotNamePrefix(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	idColab := "11111111-1111-4111-8111-111111111111"
	idKaggle := "22222222-2222-4222-8222-222222222222"
	idLocal := "33333333-3333-4333-8333-333333333333"
	events := []sessionlog.Event{
		{TS: now.Unix() - 30, ID: "s1", Kind: sessionlog.KindStart, Trace: "tr1"},
		{TS: now.Unix() - 29, ID: "s1", Kind: sessionlog.KindConnect, Backend: "gpu-x", SID: idColab, Trace: "tr1"},
		{TS: now.Unix() - 2, ID: "s1", Kind: sessionlog.KindHeartbeat, Backend: "gpu-x", SID: idColab, Trace: "tr1"},
		{TS: now.Unix() - 28, ID: "s2", Kind: sessionlog.KindStart, Trace: "tr2"},
		{TS: now.Unix() - 27, ID: "s2", Kind: sessionlog.KindConnect, Backend: "gpu-y", SID: idKaggle, Trace: "tr2"},
		{TS: now.Unix() - 2, ID: "s2", Kind: sessionlog.KindHeartbeat, Backend: "gpu-y", SID: idKaggle, Trace: "tr2"},
		{TS: now.Unix() - 26, ID: "s3", Kind: sessionlog.KindStart, Trace: "tr3"},
		{TS: now.Unix() - 25, ID: "s3", Kind: sessionlog.KindConnect, Backend: "workstation", SID: idLocal, Trace: "tr3"},
		{TS: now.Unix() - 2, ID: "s3", Kind: sessionlog.KindHeartbeat, Backend: "workstation", SID: idLocal, Trace: "tr3"},
	}

	// 这些 backend 名都不含 colab/kaggle 前缀：必须按配置/卡片元数据归池。
	cards := []Backend{
		{Name: "gpu-x", RuntimeKind: "colab"},
		{Name: "gpu-y", Provider: "kaggle"},
		{Name: "workstation", Local: true},
	}
	pools := backendPoolsOf(cards)
	reg := buildSessionRegistry(events, now, nil, pools)
	if reg.Live != 3 {
		t.Fatalf("应归并 3 条 live: %+v", reg)
	}
	if reg.LiveByPool[OverviewPoolColab] != 1 || reg.LiveByPool[OverviewPoolKaggle] != 1 ||
		reg.LiveByPool[OverviewPoolLocal] != 1 || reg.LiveByPool[OverviewPoolDevice] != 0 {
		t.Fatalf("按元数据归池错位: %+v", reg.LiveByPool)
	}
	if got := poolOfBackend("GPU-X", pools); got != OverviewPoolColab {
		t.Fatalf("backend 名大小写/映射异常: %q", got)
	}

	// 事件 SID → 池映射同样走元数据，不靠 backend 名猜。
	sidPool := map[string]string{}
	for _, e := range events {
		if e.Backend == "" {
			continue
		}
		p := poolOfBackend(e.Backend, pools)
		for _, id := range []string{e.SID, e.Trace} {
			if key := normalizeSessionID(id); key != "" {
				sidPool[key] = p
			}
		}
	}
	dir := t.TempDir()
	writeTranscriptFile(t, filepath.Join(dir, "pi", idColab+".jsonl"), now.Add(-time.Minute),
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	tr := scanTranscriptSessions(dir, now, time.Hour, sidPool)
	if tr.Live != 1 || tr.LiveByPool[OverviewPoolColab] != 1 || tr.poolIDs[strings.ToLower(idColab)] != OverviewPoolColab {
		t.Fatalf("转录应继承事件 backend 元数据归 colab 池: %+v poolIDs=%+v", tr, tr.poolIDs)
	}
}

func TestRefreshRegistryPoolAttributionFromConfiguredBackends(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			_, _ = w.Write([]byte(`{"ok":true,"max_jobs":4,"max_sessions":4}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now()
	nowUnix := now.Unix()
	evPath := filepath.Join(dir, "sessions.jsonl")
	idColab := "44444444-4444-4444-8444-444444444444"
	idKaggle := "55555555-5555-4555-8555-555555555555"
	idLocal := "66666666-6666-4666-8666-666666666666"
	writeSessionEvents(t, evPath, []sessionlog.Event{
		{TS: nowUnix - 30, ID: "s1", Kind: sessionlog.KindStart, Trace: "tr1"},
		{TS: nowUnix - 29, ID: "s1", Kind: sessionlog.KindConnect, Backend: "gpu-x", SID: idColab, Trace: "tr1"},
		{TS: nowUnix - 2, ID: "s1", Kind: sessionlog.KindHeartbeat, Backend: "gpu-x", SID: idColab, Trace: "tr1"},
		{TS: nowUnix - 28, ID: "s2", Kind: sessionlog.KindStart, Trace: "tr2"},
		{TS: nowUnix - 27, ID: "s2", Kind: sessionlog.KindConnect, Backend: "gpu-y", SID: idKaggle, Trace: "tr2"},
		{TS: nowUnix - 2, ID: "s2", Kind: sessionlog.KindHeartbeat, Backend: "gpu-y", SID: idKaggle, Trace: "tr2"},
		{TS: nowUnix - 26, ID: "s3", Kind: sessionlog.KindStart, Trace: "tr3"},
		{TS: nowUnix - 25, ID: "s3", Kind: sessionlog.KindConnect, Backend: "workstation", SID: idLocal, Trace: "tr3"},
		{TS: nowUnix - 2, ID: "s3", Kind: sessionlog.KindHeartbeat, Backend: "workstation", SID: idLocal, Trace: "tr3"},
	})
	backends := fmt.Sprintf(
		`{"name":"gpu-x","url":%q,"kind":"colab","session":true,"exec":true},`+
			`{"name":"gpu-y","url":%q,"provider":"kaggle","session":true,"exec":true},`+
			`{"name":"workstation","local":true,"session":true,"exec":true}`, srv.URL, srv.URL)
	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		SessionEventsPath: evPath,
		TranscriptsDir:    filepath.Join(dir, "no-transcripts"),
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, backends), cfg)
	snap := c.Refresh(context.Background())
	if snap.SessionRegistry == nil || snap.SessionRegistry.Live != 3 {
		t.Fatalf("registry 应归并 3 条 live: %+v", snap.SessionRegistry)
	}
	if got := snap.SessionRegistry.LiveByPool; got[OverviewPoolColab] != 1 ||
		got[OverviewPoolKaggle] != 1 || got[OverviewPoolLocal] != 1 || got[OverviewPoolDevice] != 0 {
		t.Fatalf("配置 backend 名不含前缀时必须按 kind/provider/local 归池: %+v", got)
	}
	if snap.Overview == nil {
		t.Fatal("Refresh 应生成 overview")
	}
	for pool, want := range map[string]int64{
		OverviewPoolColab: 1, OverviewPoolKaggle: 1, OverviewPoolLocal: 1,
	} {
		if p := overviewPoolByName(t, snap.Overview, pool); p.Sessions != want {
			t.Fatalf("overview 池 %s sessions=%d 期望 %d", pool, p.Sessions, want)
		}
	}
}

// 聚合 age 必须反映最旧的有数源；不能用 now 伪造成 0，也不能让新鲜源
// 掩盖过期源。任一有数源年龄未知时整体年龄未知（省略）。
func TestSessionReconciliationAggregateAgeUsesOldestSource(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ptr := func(v int64) *int64 { return &v }
	reg := &SessionRegistry{
		Known: true, Live: 1, EventLive: 1,
		LiveByPool: map[string]int64{OverviewPoolColab: 1},
		UpdatedAt:  now.Unix() - 10, AgeS: ptr(10),
	}
	relay := &RelayState{
		Reported: true, Updated: now.Unix() - 120, Stale: true,
		Groups: []RelayGroup{{ID: "18881", Agents: 1}},
	}
	codeg := &CodegConnections{
		Known: true, Status: DataSourceStatusOK, Count: ptr(1),
		UpdatedAt: now.Unix() - 5, AgeS: ptr(5),
	}
	rc := buildSessionReconciliation(reg, "", relay, codeg, now.Unix())
	if rc.AgeS == nil || *rc.AgeS != 120 {
		t.Fatalf("聚合 age 应取最旧源 120s，得到 %+v", rc.AgeS)
	}

	// 有数但年龄未知的源不能被当作新鲜。
	codeg.AgeS = nil
	rc = buildSessionReconciliation(reg, "", relay, codeg, now.Unix())
	if rc.AgeS != nil {
		t.Fatalf("任一有数源年龄未知时聚合年龄必须未知，得到 %d", *rc.AgeS)
	}

	// 没有任何数字（全部缺源）时不得输出 0 岁。
	rc = buildSessionReconciliation(nil, "", nil, nil, now.Unix())
	if rc.AgeS != nil {
		t.Fatalf("无任何数字时聚合年龄必须省略，得到 %d", *rc.AgeS)
	}
}
func TestSessionReconciliationRelayByPool(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	relay := &RelayState{
		Reported: true, Updated: now.Unix() - 2,
		Groups: []RelayGroup{
			{ID: "18881", Agents: 2, Members: []string{"colab-a", "colab-b"}},
			{ID: "18882", Agents: 2, Members: []string{"kaggle-a", "ms-cn-a"}},
			{ID: "18883", Agents: 0, Members: []string{"ms-ai-a"}},
			{ID: "18884", Agents: 3, Members: []string{"colab-c", "mystery-x"}},
			{ID: "18885", Agents: 1, Members: []string{"local-a"}},
		},
	}
	rc := buildSessionReconciliation(nil, "", relay, nil, now.Unix())
	src := reconcileSourceByKey(rc.Sources, "relay_agents")
	if src.Status != DataSourceStatusOK || src.Count == nil || *src.Count != 8 {
		t.Fatalf("relay source=%+v want ok count=8", src)
	}
	if src.ByPool == nil {
		t.Fatal("relay source must carry by_pool")
	}
	if got := src.ByPool["colab"]; got != 2 {
		t.Fatalf("colab by_pool=%d want 2 (%v)", got, src.ByPool)
	}
	if _, ok := src.ByPool["kaggle"]; ok {
		t.Fatalf("mixed group must not be attributed to kaggle: %v", src.ByPool)
	}
	if got, ok := src.ByPool["modelscope"]; !ok || got != 0 {
		t.Fatalf("observed zero modelscope must be present as 0, got %v", src.ByPool)
	}
	if got := src.ByPool[OverviewPoolLocal]; got != 1 {
		t.Fatalf("local by_pool=%d want 1 (%v)", got, src.ByPool)
	}
	if !strings.Contains(src.Detail, "unattributed=5") {
		t.Fatalf("detail must expose unattributed agents (cross-pool and unknown members): %q", src.Detail)
	}

	// No relay groups -> no per-pool map at all; missing is not zero.
	rc = buildSessionReconciliation(nil, "", nil, nil, now.Unix())
	src = reconcileSourceByKey(rc.Sources, "relay_agents")
	if src.ByPool != nil || src.Count != nil || src.Status != DataSourceStatusNoData {
		t.Fatalf("missing relay must stay no_data/nil: %+v", src)
	}
}
