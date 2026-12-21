package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/sched"
)

func overviewPoolByName(t *testing.T, ov *OverviewSummary, pool string) OverviewPool {
	t.Helper()
	for _, p := range ov.Pools {
		if p.Pool == pool {
			return p
		}
	}
	t.Fatalf("overview 缺池 %q: %+v", pool, ov.Pools)
	return OverviewPool{}
}

func checkOverviewSums(t *testing.T, ov *OverviewSummary) {
	t.Helper()
	var online, offline, total int
	var active int64
	var maxJobs, maxSess int
	var sessions int64
	for _, p := range ov.Pools {
		online += p.Online
		offline += p.Offline
		total += p.Total
		active += p.Active
		maxJobs += p.MaxJobs
		sessions += p.Sessions
		maxSess += p.MaxSessions
	}
	if ov.Online != online || ov.Offline != offline || ov.Total != total ||
		ov.Active != active || ov.MaxJobs != maxJobs ||
		ov.Sessions != sessions || ov.MaxSessions != maxSess {
		t.Fatalf("总计必须等于四池拆分之和: ov=%+v sums={online:%d offline:%d total:%d active:%d maxJobs:%d sessions:%d maxSess:%d}",
			ov, online, offline, total, active, maxJobs, sessions, maxSess)
	}
	if ov.Total != ov.Online+ov.Offline {
		t.Fatalf("Total=%d 应等于 Online(%d)+Offline(%d)", ov.Total, ov.Online, ov.Offline)
	}
}

func TestOverviewAggregatesAllPoolsAndSeparatesSessionsFromActive(t *testing.T) {
	cards := []Backend{
		{Name: "local", Local: true, OK: true, Active: 1, MaxJobs: 4, Sessions: 1, MaxSessions: 8},
		{Name: "colab-d", Kind: "colab", URL: "http://127.0.0.1:19005", OK: true, Active: 0, MaxJobs: 4, Sessions: 3, MaxSessions: 12},
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: true, Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2},
		{Name: "edge-1", Kind: "server", URL: "http://127.0.0.1:19020", OK: true, Active: 2, MaxJobs: 6, Sessions: 2, MaxSessions: 6},
	}
	ov := aggregateOverview(cards)
	if len(ov.Pools) != 4 {
		t.Fatalf("应固定输出四池拆分，得到 %+v", ov.Pools)
	}
	wantOrder := []string{OverviewPoolColab, OverviewPoolKaggle, OverviewPoolLocal, OverviewPoolDevice}
	for i, want := range wantOrder {
		if ov.Pools[i].Pool != want {
			t.Fatalf("池顺序[%d]=%q 期望 %q", i, ov.Pools[i].Pool, want)
		}
	}
	checkOverviewSums(t, ov)
	if ov.Online != 4 || ov.Offline != 0 || ov.Total != 4 {
		t.Fatalf("在线/总计不对: %+v", ov)
	}
	if ov.Active != 3 || ov.Sessions != 6 {
		t.Fatalf("任务槽 active=%d 与会话 sessions=%d 应分开累计: %+v", ov.Active, ov.Sessions, ov)
	}
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Online != 1 || colab.Sessions != 3 || colab.MaxSessions != 12 || colab.Active != 0 {
		t.Fatalf("colab 池应包含在线租约的 ACP 会话且不混入 active: %+v", colab)
	}
	if colab.Sessions <= 0 {
		t.Fatal("ACP 会话在跑时概览会话数必须 >0")
	}
	local := overviewPoolByName(t, ov, OverviewPoolLocal)
	if local.Online != 1 || local.Sessions != 1 || local.MaxSessions != 8 {
		t.Fatalf("local 池拆分不对: %+v", local)
	}
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.Online != 1 || kaggle.MaxSessions != 2 {
		t.Fatalf("kaggle 池拆分不对: %+v", kaggle)
	}
	dev := overviewPoolByName(t, ov, OverviewPoolDevice)
	if dev.Online != 1 || dev.Sessions != 2 || dev.MaxSessions != 6 {
		t.Fatalf("设备池拆分不对: %+v", dev)
	}
	if ov.Incomplete || ov.SessionScope == "" {
		t.Fatalf("全在线时不应标不完整，且必须写明会话口径: %+v", ov)
	}
}

func TestOverviewDedupesAliasURLs(t *testing.T) {
	cards := []Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19020/", OK: true, Sessions: 1, MaxSessions: 4, Active: 1, MaxJobs: 2},
		{Name: "kaggle-alias", Provider: "kaggle", URL: "HTTP://127.0.0.1:19020", OK: true, Sessions: 1, MaxSessions: 4, Active: 1, MaxJobs: 2},
	}
	ov := aggregateOverview(cards)
	checkOverviewSums(t, ov)
	if ov.Online != 1 || ov.Total != 1 || ov.Deduplicated != 1 {
		t.Fatalf("同 URL 别名只应算一次: %+v", ov)
	}
	if ov.Sessions != 1 || ov.MaxSessions != 4 || ov.Active != 1 || ov.MaxJobs != 2 {
		t.Fatalf("别名卡片的容量/会话不应重复累加: %+v", ov)
	}
	p := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if p.Deduplicated != 1 || p.Total != 1 {
		t.Fatalf("kaggle 池去重计数不对: %+v", p)
	}
}

func TestOverviewExcludesHiddenLikeCardList(t *testing.T) {
	cards := []Backend{
		{Name: "local", Local: true, OK: true, Sessions: 1, MaxSessions: 4},
		{Name: "colab-hidden", Kind: "colab", URL: "http://127.0.0.1:19005", OK: false, Hidden: true, Sessions: 9, MaxSessions: 9},
	}
	ov := aggregateOverview(cards)
	checkOverviewSums(t, ov)
	if ov.Hidden != 1 {
		t.Fatalf("Hidden 计数 = %d，期望 1", ov.Hidden)
	}
	if ov.Online != 1 || ov.Offline != 0 || ov.Total != 1 {
		t.Fatalf("隐藏卡不应进入在线/离线/总计: %+v", ov)
	}
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Total != 0 || colab.Incomplete || colab.Sessions != 0 {
		t.Fatalf("被隐藏的失败卡不应让 colab 池计数或标不完整: %+v", colab)
	}
}

func TestOverviewMarksIncompleteOnProbeFailure(t *testing.T) {
	cards := []Backend{
		{Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19003", OK: true, Sessions: 2, MaxSessions: 6, Active: 0, MaxJobs: 4},
		{Name: "colab-b", Kind: "colab", URL: "http://127.0.0.1:19004", OK: false, Sessions: 5, MaxSessions: 9, Active: 3, MaxJobs: 4,
			State: "timeout", StateText: "探活超时（执行端无响应）", ProfileStale: true},
		{Name: "edge-1", Kind: "server", URL: "http://127.0.0.1:19020", OK: true, Sessions: 1, MaxSessions: 4},
	}
	ov := aggregateOverview(cards)
	checkOverviewSums(t, ov)
	if !ov.Incomplete || len(ov.IncompletePools) != 1 || ov.IncompletePools[0] != OverviewPoolColab {
		t.Fatalf("失败卡所属池必须标数据不完整: %+v", ov)
	}
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if !colab.Incomplete || colab.Failed != 1 || colab.Online != 1 || colab.Offline != 1 || colab.Total != 2 {
		t.Fatalf("colab 池不完整标记不对: %+v", colab)
	}
	if colab.IncompleteNote == "" {
		t.Fatal("不完整池必须带可读原因")
	}
	// 失败卡上残留的旧画像（Sessions=5）不得被静默当成当前容量累加。
	if ov.Sessions != 3 || ov.MaxSessions != 10 || ov.Active != 0 {
		t.Fatalf("失败卡数值不应计入总量: sessions=%d max=%d active=%d ov=%+v",
			ov.Sessions, ov.MaxSessions, ov.Active, ov)
	}
	dev := overviewPoolByName(t, ov, OverviewPoolDevice)
	if dev.Incomplete {
		t.Fatalf("健康设备池不应被别的池失败带成不完整: %+v", dev)
	}
}

func TestOverviewAllFailedPoolIncompleteNotSilentZero(t *testing.T) {
	cards := []Backend{
		{Name: "kaggle-a", RuntimeKind: "kaggle", URL: "http://127.0.0.1:19018", OK: false, Sessions: 2, MaxSessions: 2},
	}
	ov := aggregateOverview(cards)
	checkOverviewSums(t, ov)
	p := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if p.Online != 0 || p.Sessions != 0 || p.MaxSessions != 0 || !p.Incomplete || p.Failed != 1 {
		t.Fatalf("整池探活失败必须标不完整而不是可信的 0: %+v", p)
	}
	if !ov.Incomplete || len(ov.IncompletePools) != 1 {
		t.Fatalf("总览必须暴露不完整池: %+v", ov)
	}
}

// TestOverviewIncludesColabSessionsEndToEnd 用真实 Refresh 管线验证：
// Colab 租约卡健康探测返回 sessions>0 时，概览会话数 >0；active=0 不与
// 会话混算；增量心跳也带 overview 且不因会话数波动改指纹。
func TestOverviewIncludesColabSessionsEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"active":0,"max_jobs":4,"sessions":3,"max_sessions":12,`+
			`"free_sessions":9,"capacity_mode":"dynamic","load1":0.5,"cpu":2,`+
			`"mem_total_mb":2048,"mem_avail_mb":1200}`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-d","account":"cozy","id":"l-d","status":"active","role":"active","expires_at":%d}]}`,
		time.Now().Unix()+3600))
	cfg := Config{
		History:         5,
		SchedPolicyPath: policy,
		LeasesPath:      leases,
		ColabLeasePath:  leasePath,
		LeaseURL: func(l sched.ColabLease) string {
			if l.Backend == "colab-d" {
				return srv.URL
			}
			return ""
		},
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh/Snapshot 必须带 overview")
	}
	ov := snap.Overview
	checkOverviewSums(t, ov)
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Online != 1 || colab.Sessions != 3 || colab.MaxSessions != 12 || colab.Active != 0 {
		t.Fatalf("Colab 池概览不对: %+v", colab)
	}
	if ov.Sessions <= 0 {
		t.Fatalf("ACP 会话在跑时概览会话数必须 >0: %+v", ov)
	}
	if ov.Active != 0 {
		t.Fatalf("exec active 必须与会话分开（health active=0）: %+v", ov)
	}

	// 状态指纹不能因为 overview 会话数变化而触发全量推送。
	snap2 := snap
	ov2 := *snap.Overview
	ov2.Sessions = 99
	snap2.Overview = &ov2
	if stateSignature(snap) != stateSignature(snap2) {
		t.Fatal("overview 会话数变化不应进入 stateSignature（应走增量心跳）")
	}
	// 增量响应必须携带最新 overview。
	resp, full := c.stateResponse(snap.Rev, false, Viewer{})
	if full {
		t.Fatalf("相同 rev 应走增量心跳, got full resp=%T", resp)
	}
	hb, ok := resp.(stateHeartbeat)
	if !ok {
		t.Fatalf("resp 类型 = %T，期望 stateHeartbeat", resp)
	}
	if hb.Overview == nil || hb.Overview.Sessions != 3 {
		t.Fatalf("增量心跳缺 overview: %+v", hb.Overview)
	}
	raw, err := json.Marshal(hb)
	if err != nil {
		t.Fatal(err)
	}
	if !containsJSONKey(raw, `"overview"`) {
		t.Fatalf("增量 JSON 缺 overview: %s", raw)
	}
}

func containsJSONKey(raw []byte, key string) bool {
	return strings.Contains(string(raw), key)
}

// TestServerCardUsesDynamicMaxSessions 验证动态容量执行端上报的有效上限
// 优先于策略里的固定 sessions.max，概览分母跟执行端实测走。
func TestServerCardUsesDynamicMaxSessions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"active":0,"max_jobs":4,"sessions":2,"max_sessions":12,`+
			`"free_sessions":10,"capacity_mode":"dynamic","load1":0.4,"cpu":2,`+
			`"mem_total_mb":2048,"mem_avail_mb":1200}`)
	}))
	defer srv.Close()

	now := time.Now().Unix()
	dir := t.TempDir()
	polDir := filepath.Join(dir, "executors")
	writePolicy(t, polDir, "agent", `{"name":"agent","kind":"resident","sessions":{"max":4}}`)
	control := filepath.Join(dir, "relay-control.json")
	writeFile(t, control, `{"version":1,"groups":{"18880":{"enabled":true}}}`)
	status := filepath.Join(dir, "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		PID: 42, Updated: now, Groups: []relayctl.GroupStatus{
			{ID: "18880", Listen: "127.0.0.1:18880", Enabled: true, Agents: 1,
				Members: []string{"agent"}, Backends: []string{"agent"}, Updated: now},
		},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		History:           5,
		ExecutorPolicyDir: polDir,
		RelayControlPath:  control,
		RelayStatusPath:   status,
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, fmt.Sprintf(`{"name":"agent","url":%q,"local":false}`, srv.URL)), cfg)
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)
	agent, ok := by["agent"]
	if !ok || !agent.OK || agent.Kind != "server" {
		t.Fatalf("agent 卡缺失或未在线: %+v", agent)
	}
	if agent.MaxSessions != 12 {
		t.Fatalf("动态容量下 card.MaxSessions=%d，应为执行端实测 12（策略固定值 4 不应覆盖）", agent.MaxSessions)
	}
	if snap.Overview == nil || snap.Overview.MaxSessions != 12 || snap.Overview.Sessions != 2 {
		t.Fatalf("概览应使用动态上限 12 / 会话 2: %+v", snap.Overview)
	}
}

// TestOverviewColabUsesProviderStatusWhenProbeFails 复现真实故障：租约文件里
// 8 个 Colab 槽位，5 台机器在线，但 dash 本地探不到 relay 端口（卡片全是
// no_port）。Colab lane 发布的 provider-status/colab.json 是可用事实源；
// 概览必须看到 5/8 在线与真实会话槽占用，而不是 0/8、sessions=0。
func TestOverviewColabUsesProviderStatusWhenProbeFails(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()
	var leaseRows, statusRows []string
	names := []string{"colab-a", "colab-b", "colab-c", "colab-d", "colab-e", "colab-f", "colab-g", "colab-h"}
	for i, name := range names {
		leaseRows = append(leaseRows, fmt.Sprintf(
			`{"backend":%q,"account":"acct-%d","id":"lease-%d","status":"active","role":"active","expires_at":%d}`,
			name, i, i, now+3600))
		if i < 5 {
			statusRows = append(statusRows, fmt.Sprintf(
				`{"name":%q,"state":"active","health_ok":true,"load":0.5,"mem_pct":40,`+
					`"sessions":{"active":2,"max":4},"lease":{"role":"active","expires_at":%d}}`,
				name, now+3600))
		} else {
			statusRows = append(statusRows, fmt.Sprintf(
				`{"name":%q,"state":"offline","health_ok":false,"sessions":{"active":0,"max":null}}`,
				name))
		}
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[%s]}`, strings.Join(leaseRows, ",")))
	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[%s],"events":[]}`,
		now, strings.Join(statusRows, ",")))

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
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Online != 5 || colab.Offline != 3 || colab.Total != 8 {
		t.Fatalf("Colab 池应显示 5/8（而非 0/8）: %+v", colab)
	}
	if colab.Sessions != 10 || colab.MaxSessions != 20 {
		t.Fatalf("Colab 会话必须来自 provider status 实际占用: %+v", colab)
	}
	if ov.Sessions != 10 {
		t.Fatalf("总概览 sessions=%d，期望 10: %+v", ov.Sessions, ov)
	}
	by := cardsByName(snap)
	for _, name := range names[:5] {
		card, ok := by[name]
		if !ok || !card.OK || !card.Online || card.OnlineSource != "provider_status" {
			t.Fatalf("%s 应通过 provider status 兜底为在线: %+v", name, card)
		}
		if card.Sessions != 2 || card.MaxSessions != 4 || card.MaxSessionsUnknown {
			t.Fatalf("%s 会话画像不对: %+v", name, card)
		}
	}
	if len(snap.Providers) != 1 || snap.Providers[0].Provider != "colab" {
		t.Fatalf("discovery 状态应保留在 snapshot.Providers: %+v", snap.Providers)
	}
	// provider 卡与租约卡同名，不能重复计入 total。
	totalCards := 0
	for _, b := range snap.Backends {
		if overviewPoolOf(&b) == OverviewPoolColab {
			totalCards++
		}
	}
	if totalCards != 8 {
		t.Fatalf("Colab 卡片总数=%d，期望 8（租约卡与 provider 卡不能双算）", totalCards)
	}
}

// TestOverviewColabProviderStatusNullMaxNotZero 验证冻结契约 sessions.max=null
// 的未知容量：不能静默按 0 计，必须保留 active 并标数据不完整/上限未知。
func TestOverviewColabProviderStatusNullMaxNotZero(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(
		`{"version":1,"leases":[{"backend":"colab-a","account":"acct","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		now+3600))
	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":3,"max":null}}]}`,
		now))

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
	by := cardsByName(snap)
	card, ok := by["colab-a"]
	if !ok || !card.OK {
		t.Fatalf("colab-a 应在线: %+v", card)
	}
	if card.Sessions != 3 || card.MaxSessions != 0 || !card.MaxSessionsUnknown {
		t.Fatalf("null max 应保持未知而不是可信 0: %+v", card)
	}
	colab := overviewPoolByName(t, snap.Overview, OverviewPoolColab)
	if colab.Online != 1 || colab.Sessions != 3 || colab.MaxSessions != 0 || !colab.MaxSessionsUnknown {
		t.Fatalf("Colab 池未知上限处理不对: %+v", colab)
	}
	if !colab.Incomplete || !snap.Overview.Incomplete || !snap.Overview.MaxSessionsUnknown {
		t.Fatalf("未知会话上限必须标不完整: pool=%+v ov=%+v", colab, snap.Overview)
	}
	if !strings.Contains(colab.IncompleteNote, "未知") && !strings.Contains(colab.IncompleteNote, "上限") {
		t.Fatalf("不完整原因应说明会话上限未知: %+v", colab)
	}
	// dash 转发 provider status 时保留 null 语义，不写成 0。
	raw, err := json.Marshal(snap.Providers[0].Backends[0].Sessions)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"max":null`) {
		t.Fatalf("sessions.max=null 不被改写成 0: %s", raw)
	}
	checkOverviewSums(t, snap.Overview)
}

// TestProviderStatusDiscoveryCoversColabLaneDirs 验证 dash 默认发现目录覆盖
// Colab lane 发布器实际使用的 provider-status 目录，且保留旧 provider-status.d。
func TestProviderStatusDiscoveryCoversColabLaneDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_PROVIDER_STATUS_DIR", "")
	t.Setenv("COLAB_LAB_PROVIDER_STATUS_DIR", "")
	t.Setenv("COLAB_LAB_STATE", "")
	colabDir := filepath.Join(home, ".config", "bridge", "provider-status")
	legacyDir := filepath.Join(home, ".config", "bridge", "provider-status.d")
	writeProviderStatus(t, colabDir, "colab.json", `{"provider":"colab","kind":"leased","updated_at":1765000000,`+
		`"backends":[{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":1,"max":2}}]}`)
	writeProviderStatus(t, legacyDir, "acme.json", fixtureAcmeResident)

	got := providerStatusesForConfig(Config{})
	if len(got) != 2 {
		t.Fatalf("应同时发现 Colab lane 新目录与旧目录，得到 %d: %+v", len(got), got)
	}
	providers := map[string]bool{}
	for _, st := range got {
		providers[st.Provider] = true
	}
	if !providers["colab"] || !providers["acme"] {
		t.Fatalf("发现 provider 不完整: %+v", providers)
	}
	if dir := defaultProviderStatusDir(); dir != colabDir {
		t.Fatalf("已存在的 Colab lane 目录应优先: got=%q want=%q", dir, colabDir)
	}

	// COLAB_LAB_PROVIDER_STATUS_DIR 与 harness 发布器同名，显式设置时优先且隔离。
	override := filepath.Join(home, "override-status")
	writeProviderStatus(t, override, "colab.json", `{"provider":"colab","kind":"leased","updated_at":1765000001,`+
		`"backends":[{"name":"colab-z","state":"active","health_ok":true,"sessions":{"active":4,"max":8}}]}`)
	t.Setenv("COLAB_LAB_PROVIDER_STATUS_DIR", override)
	got = providerStatusesForConfig(Config{})
	if len(got) != 1 || got[0].Provider != "colab" || got[0].Backends[0].Name != "colab-z" {
		t.Fatalf("显式 COLAB_LAB_PROVIDER_STATUS_DIR 应生效: %+v", got)
	}
}
