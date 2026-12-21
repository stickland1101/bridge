package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// providerStatusFixture 构造一池 provider-status：ageSec<0 表示文件缺失，
// 否则 updated_at = now-ageSec（与池内一条带会话画像的 backend）。
func providerStatusFixture(pool string, now int64, ageSec int64, active int64, max int) ProviderStatus {
	if ageSec < 0 {
		return ProviderStatus{}
	}
	name := pool + "-a"
	if pool == OverviewPoolColab {
		name = "colab-a"
	}
	return ProviderStatus{
		Provider:  pool,
		Kind:      "leased",
		UpdatedAt: now - ageSec,
		Path:      filepath.Join("/state/provider-status", pool+".json"),
		Backends: []ProviderBackendStatus{
			{Name: name, State: "healthy", HealthOK: true,
				Sessions: ProviderSessions{Active: active, Max: max}},
		},
	}
}

func providersFixture(now, colabAge, kaggleAge int64) []ProviderStatus {
	var out []ProviderStatus
	if colabAge >= 0 {
		out = append(out, providerStatusFixture(OverviewPoolColab, now, colabAge, 2, 4))
	}
	if kaggleAge >= 0 {
		out = append(out, providerStatusFixture(OverviewPoolKaggle, now, kaggleAge, 2, 4))
	}
	return out
}

func overviewBothChecked(now int64, providers []ProviderStatus, reg *SessionRegistry) overviewSources {
	return overviewSources{
		Providers:                 providers,
		CheckColabProviderSource:  true,
		CheckKaggleProviderSource: true,
		Registry:                  reg,
		Now:                       now,
	}
}

// TestOverviewBothProviderSourcesMissing 覆盖双缺失：colab.json 与
// kaggle.json 都不存在时两池都必须显式标 missing，而不是静默记 0。
func TestOverviewBothProviderSourcesMissing(t *testing.T) {
	now := int64(1_800_000_000)
	cards := []Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, MaxSessions: 2},
	}
	ov := aggregateOverviewWith(cards, overviewBothChecked(now, nil, nil))
	checkOverviewSums(t, ov)
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		p := overviewPoolByName(t, ov, pool)
		if p.Sessions != 0 || !p.DataSourceMissing || !p.Incomplete ||
			p.SessionsStatus != DataSourceStatusNoData || p.SessionsError == "" {
			t.Fatalf("池 %s 双缺失必须显式 no_data: %+v", pool, p)
		}
		if !strings.Contains(p.IncompleteNote, "数据源缺失") ||
			!strings.Contains(p.IncompleteNote, "data source missing") ||
			!strings.Contains(p.IncompleteNote, "provider-status/"+pool+".json") {
			t.Fatalf("池 %s 缺源原因应中英可读且指明文件: %q", pool, p.IncompleteNote)
		}
		if p.SessionsAgeS != nil {
			t.Fatalf("缺源池不得伪造年龄: %+v", p)
		}
	}
	if !ov.DataSourceMissing || len(ov.DataSourceMissingPools) != 2 ||
		ov.DataSourceMissingPools[0] != OverviewPoolColab ||
		ov.DataSourceMissingPools[1] != OverviewPoolKaggle {
		t.Fatalf("总览应暴露双缺失池: %+v", ov)
	}
	if ov.SessionsStatus != DataSourceStatusNoData || !strings.Contains(ov.SessionsError, "colab.json") {
		t.Fatalf("总览应显式 no_data 并指出首个缺源池: %+v", ov)
	}
	for _, pool := range []string{OverviewPoolLocal, OverviewPoolDevice} {
		if overviewPoolByName(t, ov, pool).DataSourceMissing {
			t.Fatalf("非 leased 池不应被标缺源: %+v", ov.Pools)
		}
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"data_source_missing_pools":["colab","kaggle"]`) {
		t.Fatalf("overview JSON 应带双缺失池对账字段: %s", raw)
	}
}

// TestOverviewKaggleProviderSourceMissingOnly 覆盖单缺失（kaggle 缺、colab 在）。
func TestOverviewKaggleProviderSourceMissingOnly(t *testing.T) {
	now := int64(1_800_000_000)
	cards := []Backend{
		{Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19005", OK: true, Sessions: 2, MaxSessions: 4},
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, MaxSessions: 2},
	}
	ov := aggregateOverviewWith(cards, overviewBothChecked(now, providersFixture(now, 10, -1), nil))
	checkOverviewSums(t, ov)
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if !kaggle.DataSourceMissing || kaggle.SessionsStatus != DataSourceStatusNoData ||
		!strings.Contains(kaggle.SessionsError, "kaggle.json") {
		t.Fatalf("kaggle 缺源必须显式标记而不是静默 0: %+v", kaggle)
	}
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.DataSourceMissing || colab.SessionsAgeS == nil || *colab.SessionsAgeS != 10 {
		t.Fatalf("有 colab.json 的池不应标缺源且应带 age: %+v", colab)
	}
	if len(ov.DataSourceMissingPools) != 1 || ov.DataSourceMissingPools[0] != OverviewPoolKaggle {
		t.Fatalf("总览缺源池应只有 kaggle: %+v", ov)
	}
}

// TestOverviewColabProviderSourceMissingOnly 覆盖单缺失（colab 缺、kaggle 在），
// 同时验证 kaggle 池已计算 age（此前 colab-only 的缺口）。
func TestOverviewColabProviderSourceMissingOnly(t *testing.T) {
	now := int64(1_800_000_000)
	cards := []Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, Sessions: 2, MaxSessions: 4},
	}
	ov := aggregateOverviewWith(cards, overviewBothChecked(now, providersFixture(now, -1, 10), nil))
	checkOverviewSums(t, ov)
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if !colab.DataSourceMissing || colab.SessionsStatus != DataSourceStatusNoData {
		t.Fatalf("colab 缺源必须显式标记: %+v", colab)
	}
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.DataSourceMissing || kaggle.SessionsAgeS == nil || *kaggle.SessionsAgeS != 10 {
		t.Fatalf("kaggle 在源时应带 age=10 且不标缺源: %+v", kaggle)
	}
	if len(ov.DataSourceMissingPools) != 1 || ov.DataSourceMissingPools[0] != OverviewPoolColab {
		t.Fatalf("总览缺源池应只有 colab: %+v", ov)
	}
}

// TestOverviewKaggleProviderStatusStale 覆盖 kaggle 过期：文件在但
// updated_at 超过新鲜窗口，数值保留为最后已知值并显式标 stale。
func TestOverviewKaggleProviderStatusStale(t *testing.T) {
	now := int64(1_800_000_000)
	cards := []Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, Sessions: 2, MaxSessions: 4},
		{Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19005", OK: true, Sessions: 1, MaxSessions: 4},
	}
	ov := aggregateOverviewWith(cards, overviewBothChecked(now, providersFixture(now, 10, 3600), nil))
	checkOverviewSums(t, ov)
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if !kaggle.DataSourceStale || kaggle.DataSourceMissing || !kaggle.Incomplete ||
		kaggle.SessionsStatus != DataSourceStatusStale {
		t.Fatalf("kaggle 过期必须显式标 stale: %+v", kaggle)
	}
	if kaggle.Sessions != 2 {
		t.Fatalf("过期池应保留最后已知会话数供对账: %+v", kaggle)
	}
	if kaggle.SessionsAgeS == nil || *kaggle.SessionsAgeS != 3600 {
		t.Fatalf("kaggle 过期池应带真实 age: %+v", kaggle)
	}
	if !strings.Contains(kaggle.IncompleteNote, "数据源过期") ||
		!strings.Contains(kaggle.IncompleteNote, "data source stale") ||
		!strings.Contains(kaggle.IncompleteNote, "kaggle.json") {
		t.Fatalf("过期原因应中英可读且指明文件: %q", kaggle.IncompleteNote)
	}
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.DataSourceStale || colab.SessionsStatus != DataSourceStatusOK {
		t.Fatalf("新鲜 colab 不应被误标 stale: %+v", colab)
	}
	if !ov.DataSourceStale || len(ov.DataSourceStalePools) != 1 || ov.DataSourceStalePools[0] != OverviewPoolKaggle {
		t.Fatalf("总览应暴露过期池: %+v", ov)
	}
	if ov.SessionsStatus != DataSourceStatusStale || ov.SessionsError == "" {
		t.Fatalf("总览应显式 stale: %+v", ov)
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"data_source_stale":true`, `"data_source_stale_pools":["kaggle"]`, `"sessions_status":"stale"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("overview JSON 缺 %s: %s", want, raw)
		}
	}
}

// TestOverviewColabProviderStatusStale 覆盖 colab 过期（与 kaggle 对称）。
func TestOverviewColabProviderStatusStale(t *testing.T) {
	now := int64(1_800_000_000)
	cards := []Backend{
		{Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19005", OK: true, Sessions: 3, MaxSessions: 4},
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, Sessions: 1, MaxSessions: 4},
	}
	ov := aggregateOverviewWith(cards, overviewBothChecked(now, providersFixture(now, 3600, 10), nil))
	checkOverviewSums(t, ov)
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if !colab.DataSourceStale || colab.SessionsStatus != DataSourceStatusStale ||
		colab.SessionsAgeS == nil || *colab.SessionsAgeS != 3600 {
		t.Fatalf("colab 过期必须显式标 stale 并带 age: %+v", colab)
	}
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.DataSourceStale || kaggle.SessionsStatus != DataSourceStatusOK {
		t.Fatalf("新鲜 kaggle 不应被误标 stale: %+v", kaggle)
	}
	if !ov.DataSourceStale || len(ov.DataSourceStalePools) != 1 || ov.DataSourceStalePools[0] != OverviewPoolColab {
		t.Fatalf("总览过期池应只有 colab: %+v", ov)
	}
	if ov.SessionsStatus != DataSourceStatusStale {
		t.Fatalf("总览应显式 stale: %+v", ov)
	}
}

// TestOverviewKaggleAgeAndLiveReconcile 验证 kaggle age 已计算（非 colab-only）
// 且分池实活对账字段可用：registry Known 时每池 LiveSessions 即该池实活数，
// 概览 Sessions 与之相等、与卡片上报口径（9）不再混淆。
func TestOverviewKaggleAgeAndLiveReconcile(t *testing.T) {
	now := int64(1_800_000_000)
	reg := &SessionRegistry{Known: true, LiveByPool: map[string]int64{
		OverviewPoolColab: 1, OverviewPoolKaggle: 3,
	}}
	cards := []Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, Sessions: 9, MaxSessions: 4},
		{Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19005", OK: true, Sessions: 7, MaxSessions: 4},
	}
	ov := aggregateOverviewWith(cards, overviewBothChecked(now, providersFixture(now, 30, 120), reg))
	checkOverviewSums(t, ov)
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.Sessions != 3 || kaggle.LiveSessions == nil || *kaggle.LiveSessions != 3 {
		t.Fatalf("kaggle 概览会话应与实活对账一致（3）: %+v", kaggle)
	}
	if kaggle.SessionsAgeS == nil || *kaggle.SessionsAgeS != 120 {
		t.Fatalf("kaggle age 应由 kaggle.json updated_at 计算为 120: %+v", kaggle)
	}
	if kaggle.DataSourceStale || kaggle.DataSourceMissing || kaggle.SessionsStatus != DataSourceStatusOK {
		t.Fatalf("新鲜 kaggle 不应标 missing/stale: %+v", kaggle)
	}
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Sessions != 1 || colab.LiveSessions == nil || *colab.LiveSessions != 1 ||
		colab.SessionsAgeS == nil || *colab.SessionsAgeS != 30 {
		t.Fatalf("colab 对账/age 不对: %+v", colab)
	}
	if ov.Sessions != 4 || ov.SessionsStatus != DataSourceStatusOK {
		t.Fatalf("总览实活合计应为 4 且状态 ok: %+v", ov)
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"live_sessions":3`) {
		t.Fatalf("分池对账字段 live_sessions 应进 JSON: %s", raw)
	}
}

// TestRefreshBothProviderSourcesMissing 端到端：provider-status 目录为空时，
// Refresh/Snapshot 的概览双池都显式标缺源（证明 dash.go 双池接线生效）。
func TestRefreshBothProviderSourcesMissing(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"cozy","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		time.Now().Unix()+3600))
	statusDir := filepath.Join(dir, "provider-status")
	// 目录（尚）不存在、colab.json/kaggle.json 都不存在：仍是双缺源。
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
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	ov := snap.Overview
	checkOverviewSums(t, ov)
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		p := overviewPoolByName(t, ov, pool)
		if !p.DataSourceMissing || p.SessionsStatus != DataSourceStatusNoData {
			t.Fatalf("Refresh 双缺失时池 %s 应显式标 missing: %+v", pool, p)
		}
	}
	if len(ov.DataSourceMissingPools) != 2 {
		t.Fatalf("总览应暴露双缺失池: %+v", ov)
	}
	if ov.SessionsStatus != DataSourceStatusNoData {
		t.Fatalf("总览应显式 no_data: %+v", ov)
	}
}

// TestRefreshKaggleProviderStatusStale 端到端：kaggle.json 的 updated_at
// 过期时 Refresh 概览标 stale 且带 age，会话保留最后已知数。
func TestRefreshKaggleProviderStatusStale(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"cozy","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		now+3600))
	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[],"events":[]}`, now))
	writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"kaggle-a","state":"healthy","health_ok":true,"sessions":{"active":2,"max":4}}],"events":[]}`,
		now-3600))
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
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	ov := snap.Overview
	checkOverviewSums(t, ov)
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if !kaggle.DataSourceStale || kaggle.SessionsStatus != DataSourceStatusStale {
		t.Fatalf("Refresh 路径 kaggle 过期应显式标 stale: %+v", kaggle)
	}
	if kaggle.SessionsAgeS == nil || *kaggle.SessionsAgeS < 3500 {
		t.Fatalf("kaggle stale 应带真实 age: %+v", kaggle)
	}
	if kaggle.Sessions != 2 {
		t.Fatalf("应保留 provider-status 最后已知会话数 2: %+v", kaggle)
	}
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.DataSourceStale || colab.DataSourceMissing {
		t.Fatalf("新鲜空 colab.json 不应误标: %+v", colab)
	}
	if !ov.DataSourceStale || len(ov.DataSourceStalePools) != 1 || ov.DataSourceStalePools[0] != OverviewPoolKaggle {
		t.Fatalf("总览过期池应只有 kaggle: %+v", ov)
	}
}

// Fresh provider-status files do not make a zero session count trustworthy
// when the live session registry is unavailable and no card can report slots.
func TestOverviewFreshProviderWithoutRegistryIsNoData(t *testing.T) {
	now := int64(1_800_000_000)
	ov := aggregateOverviewWith(nil, overviewBothChecked(now, providersFixture(now, 10, 10), nil))
	checkOverviewSums(t, ov)
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		p := overviewPoolByName(t, ov, pool)
		if p.Sessions != 0 || p.SessionsStatus != DataSourceStatusNoData || !p.Incomplete {
			t.Fatalf("池 %s 无 registry/卡片时必须是 no_data: %+v", pool, p)
		}
		if p.SessionsError == "" || p.SessionsAgeS != nil {
			t.Fatalf("池 %s no_data 应带原因且无伪造年龄: %+v", pool, p)
		}
	}
	if ov.SessionsStatus != DataSourceStatusNoData || ov.SessionsError == "" || !ov.Incomplete {
		t.Fatalf("总览应为 no_data: %+v", ov)
	}
}
