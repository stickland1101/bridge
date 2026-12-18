package dash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func envelopeBySource(t *testing.T, envs []DataSourceEnvelope, source string) DataSourceEnvelope {
	t.Helper()
	for _, env := range envs {
		if env.Source == source {
			return env
		}
	}
	t.Fatalf("缺数据源信封 %q: %+v", source, envs)
	return DataSourceEnvelope{}
}

func TestDataSourceEnvelopeStatesAndAge(t *testing.T) {
	now := int64(1_800_000_000)
	ok := newDataSourceEnvelope("x", "X", "测试口径", true, true, now-300, now, nil, "detail")
	if ok.Status != DataSourceStatusOK || !ok.Observed || ok.UpdatedAt != now-300 {
		t.Fatalf("观测到应为 ok: %+v", ok)
	}
	if ok.AgeS == nil || *ok.AgeS != 300 {
		t.Fatalf("age 应为 300 秒: %+v", ok.AgeS)
	}
	if ok.Scope != "测试口径" || ok.Detail != "detail" {
		t.Fatalf("口径/明细丢失: %+v", ok)
	}
	// 缺失 = no_data，绝不能伪装成可信的 0；年龄未知时 AgeS 为 nil。
	missing := newDataSourceEnvelope("x", "X", "口径", true, false, 0, now, nil, "")
	if missing.Status != DataSourceStatusNoData || missing.Observed || missing.AgeS != nil || missing.Error != "" {
		t.Fatalf("缺失源应为 no_data 且不带伪年龄: %+v", missing)
	}
	// 读取/解析失败 = error，保留错误原因与已有观测的年龄。
	failed := newDataSourceEnvelope("x", "X", "口径", true, false, now-10, now, errors.New("boom"), "")
	if failed.Status != DataSourceStatusError || failed.Error != "boom" {
		t.Fatalf("失败源应为 error 并保留原因: %+v", failed)
	}
	if failed.AgeS == nil || *failed.AgeS != 10 {
		t.Fatalf("error 信封若有时间戳仍应算年龄: %+v", failed.AgeS)
	}
	// 未来时间戳（时钟偏差）钳到 0，不产生负年龄。
	future := newDataSourceEnvelope("x", "X", "口径", true, true, now+60, now, nil, "")
	if future.AgeS == nil || *future.AgeS != 0 {
		t.Fatalf("未来时间戳年龄应钳到 0: %+v", future.AgeS)
	}
	if dataSourceAge(0, now) != nil || dataSourceAge(now, 0) != nil {
		t.Fatal("缺 now/updated_at 时年龄应未知（nil），不能伪造 0")
	}
}

func TestOverviewFailingPoolIsErrorNotZero(t *testing.T) {
	ov := aggregateOverview([]Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: false},
	})
	checkOverviewSums(t, ov)
	p := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if p.Sessions != 0 || p.SessionsStatus != DataSourceStatusError || p.SessionsError == "" {
		t.Fatalf("整池探活失败必须显式 Error 而不是可信 0: %+v", p)
	}
	if ov.SessionsStatus != DataSourceStatusError {
		t.Fatalf("总览也应显式 Error: %+v", ov)
	}
}

func TestOverviewDedupesByInstanceIDNotName(t *testing.T) {
	cards := []Backend{
		{Name: "old-label", InstanceID: "instance-uuid-1", Kind: "server", URL: "http://127.0.0.1:19001", OK: false},
		{Name: "new-label", InstanceID: "INSTANCE-UUID-1", Kind: "server", URL: "http://127.0.0.1:19002", OK: true,
			Sessions: 2, MaxSessions: 4},
		{Name: "other", InstanceID: "instance-uuid-2", Kind: "server", URL: "http://127.0.0.1:19003", OK: true},
	}
	ov := aggregateOverview(cards)
	checkOverviewSums(t, ov)
	if ov.Online != 2 || ov.Total != 2 || ov.Deduplicated != 1 {
		t.Fatalf("同实例 UUID 不同 name/URL 应只算一次: %+v", ov)
	}
}

func TestRefreshDataSourceEnvelopesMissingNoDataNotZero(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"cozy","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		now+3600))
	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[],"events":[]}`, now))

	missingEvents := filepath.Join(dir, "missing-sessions.jsonl")
	missingTasks := filepath.Join(dir, "missing-tasks.jsonl")
	missingQueue := filepath.Join(dir, "missing-queue.json")
	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ColabLeasePath:    leasePath,
		ProviderStatusDir: statusDir,
		SessionEventsPath: missingEvents,
		TasksPath:         missingTasks,
		QueuePath:         missingQueue,
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}

	// 核心期望源清单必须固定输出，不因缺失而消失。
	for _, source := range []string{
		"backends_probe", "provider_status", "session_registry", "sched",
		"relay", "three_pool", "queue", "tasks", "exec_queue", "lane_queue",
	} {
		env := envelopeBySource(t, snap.DataSources, source)
		if env.Scope == "" || env.Status == "" {
			t.Fatalf("信封必须带 status/口径: %+v", env)
		}
	}
	if len(snap.Overview.DataSources) != len(snap.DataSources) {
		t.Fatalf("概览应透传同一批数据源信封: snap=%d ov=%d",
			len(snap.DataSources), len(snap.Overview.DataSources))
	}

	// 已配置但文件不存在：No Data，不是 ok/0，且年龄未知。
	for _, source := range []string{"session_registry", "tasks", "queue"} {
		env := envelopeBySource(t, snap.DataSources, source)
		if !env.Expected || env.Observed || env.Status != DataSourceStatusNoData {
			t.Fatalf("%s 缺失应为 expected+no_data: %+v", source, env)
		}
		if env.AgeS != nil || env.Error != "" {
			t.Fatalf("%s 缺失时不得伪造年龄或报错: %+v", source, env)
		}
	}
	// 探活探针是真实观测，年龄为 0 且显式带口径。
	probe := envelopeBySource(t, snap.DataSources, "backends_probe")
	if probe.Status != DataSourceStatusOK || probe.AgeS == nil || *probe.AgeS != 0 {
		t.Fatalf("探活信封应 ok 且 age=0: %+v", probe)
	}
	// provider_status 只有 kaggle.json、缺 colab.json：聚合源不得 ok，
	// 且缺失池必须显式出 provider_status.colab 条目（不能因为另一池在就健康）。
	ps := envelopeBySource(t, snap.DataSources, "provider_status")
	if ps.Status != DataSourceStatusNoData || !ps.Observed {
		t.Fatalf("缺 colab 池时 provider_status 聚合源应为 no_data: %+v", ps)
	}
	if kg := envelopeBySource(t, snap.DataSources, "provider_status.kaggle"); kg.Status != DataSourceStatusOK || kg.AgeS == nil {
		t.Fatalf("provider 明细信封应 ok 且带年龄: %+v", kg)
	}
	if colabEnv := envelopeBySource(t, snap.DataSources, "provider_status.colab"); colabEnv.Status != DataSourceStatusNoData || colabEnv.Observed {
		t.Fatalf("缺 colab 池时 provider_status.colab 应显式 no_data: %+v", colabEnv)
	}

	// 缺 colab.json 时概览池显式 No Data，而不是静默 0。
	colab := overviewPoolByName(t, snap.Overview, OverviewPoolColab)
	if colab.Sessions != 0 || !colab.DataSourceMissing ||
		colab.SessionsStatus != DataSourceStatusNoData || colab.SessionsError == "" {
		t.Fatalf("缺 colab 数据源必须显式 no_data: %+v", colab)
	}
	if snap.Overview.SessionsStatus != DataSourceStatusNoData || snap.Overview.SessionsError == "" {
		t.Fatalf("总览会话状态也应显式 no_data: %+v", snap.Overview)
	}
	raw, err := json.Marshal(snap.Overview)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"sessions_status":"no_data"`, `"data_sources":`, `"source":"session_registry"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("overview JSON 缺 %s: %s", want, raw)
		}
	}
}

func TestRefreshDataSourceAgeFromProviderStatus(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"cozy","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		now+3600))
	statusDir := filepath.Join(dir, "provider-status")
	updated := now - 120
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","instance_id":"uuid-colab-a","state":"healthy","health_ok":true,`+
			`"sessions":{"active":2,"max":4}}],"events":[]}`, updated))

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

	env := envelopeBySource(t, snap.DataSources, "provider_status.colab")
	if env.Status != DataSourceStatusOK || env.UpdatedAt != updated || env.AgeS == nil {
		t.Fatalf("provider_status.colab 信封年龄不对: %+v", env)
	}
	if age := *env.AgeS; age < 118 || age > 130 {
		t.Fatalf("provider_status.colab age=%d 期望约 120 秒", age)
	}
	colab := overviewPoolByName(t, snap.Overview, OverviewPoolColab)
	if colab.SessionsStatus != DataSourceStatusOK || colab.SessionsAgeS == nil {
		t.Fatalf("Colab 池会话信封应 ok 且带年龄: %+v", colab)
	}
	if age := *colab.SessionsAgeS; age < 118 || age > 130 {
		t.Fatalf("Colab 池 sessions age=%d 期望约 120 秒", age)
	}
	if snap.Overview.SessionsAgeS == nil {
		t.Fatalf("总览会话信封应带年龄: %+v", snap.Overview)
	}
}

func TestProviderStatusDedupeByInstanceIDNotName(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "colab.json", `{
		"provider":"colab","kind":"leased","updated_at":1800000000,
		"backends":[
			{"name":"old-label","instance_id":"uuid-1","state":"offline","health_ok":false,"sessions":{"active":0,"max":null}},
			{"name":"new-label","instance_id":"UUID-1","state":"healthy","health_ok":true,"sessions":{"active":2,"max":4}},
			{"name":"shared","instance_id":"uuid-2","state":"healthy","health_ok":true},
			{"name":"SHARED","instance_id":"uuid-3","state":"healthy","health_ok":true}
		],
		"events":[{"ts":1799999900,"event":"onboard","backend":"new-label","detail":"history"}]
	}`)
	got := loadProviderStatuses(dir)
	if len(got) != 1 || len(got[0].Backends) != 3 {
		t.Fatalf("应留 3 个实例（同 UUID 改名去重，不同 UUID 同名保留）: %+v", got)
	}
	b := got[0]
	byName := map[string]ProviderBackendStatus{}
	for _, row := range b.Backends {
		byName[row.Name] = row
	}
	if _, stale := byName["old-label"]; stale {
		t.Fatalf("同 instance_id 的旧 name 历史行应被当前行替换: %+v", b.Backends)
	}
	cur := byName["new-label"]
	if !cur.HealthOK || cur.Sessions.Active != 2 || cur.Sessions.Max != 4 || cur.InstanceID != "UUID-1" {
		t.Fatalf("胜出条目应为健康在线行: %+v", cur)
	}
	if _, ok := byName["shared"]; !ok {
		t.Fatalf("uuid-2 实例应保留: %+v", b.Backends)
	}
	if _, ok := byName["SHARED"]; !ok {
		t.Fatalf("uuid-3 实例应保留（不按 name 合并）: %+v", b.Backends)
	}
	// 当前态与历史分离：CurrentBackends 只含去重后的当前态，
	// HistoryEvents 保留事件历史，两者互不混入。
	if len(b.CurrentBackends()) != 3 || len(b.HistoryEvents()) != 1 ||
		b.HistoryEvents()[0].Event != "onboard" {
		t.Fatalf("当前态/history 分离异常: current=%+v history=%+v", b.CurrentBackends(), b.HistoryEvents())
	}
	// 修改副本不影响原状态。
	curCopy := b.CurrentBackends()
	curCopy[0].Name = "mutated"
	if b.CurrentBackends()[0].Name == "mutated" {
		t.Fatal("CurrentBackends 应返回副本")
	}
}

func TestProviderStatusDedupeFallsBackToNameWithoutInstanceID(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "legacy.json", `{
		"provider":"legacy","kind":"leased","updated_at":1800000000,
		"backends":[
			{"name":"node-a","state":"offline","health_ok":false},
			{"name":"NODE-A","state":"healthy","health_ok":true,"sessions":{"active":1,"max":2}}
		],
		"events":[]
	}`)
	// 确认文件确实写进去了（避免测试目录配置错误时静默跳过）。
	if _, err := os.Stat(filepath.Join(dir, "legacy.json")); err != nil {
		t.Fatal(err)
	}
	got := loadProviderStatuses(dir)
	if len(got) != 1 || len(got[0].Backends) != 1 || !got[0].Backends[0].HealthOK {
		t.Fatalf("无 instance_id 的旧数据应回退按 name 去重留健康行: %+v", got)
	}
}
