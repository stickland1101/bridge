package dash

// overview_backtest_harness_test.go — DASH-OVERVIEW-BACKTEST-HARNESS 回测 harness。
//
// 背景：dash 概览曾报 Colab 0/会话 0（provider-status 缺 colab 文件静默
// 当 0，且 health.active exec 槽口径不计 ACP 会话）。dashsess 已修为
// “缺 colab.json 显式标 data_source_missing + sessions_status=no_data”。
// 本 harness 用 fixture 把概览的全部事实源放在一个真实 Refresh 管线里
// 对账，锁定三池语义而不重写：
//
//   - provider-status 三池文件 colab/kaggle/local.json（缺文件/空文件/
//     陈旧 updated_at 三种形态）；
//   - relay agents（relay-status.json groups[].agents，存在性对账）；
//   - 会话注册表（sessions.jsonl 事件归并 live，含被 DISCONNECT 淘汰的
//     stale SID）；
//   - codeg 连接 fake（数值对账的另一侧）。
//
// 审计结论（beta 6e16ead 起）：
//   - colab 缺文件已显式标 missing（既有测例覆盖单点）；
//   - 【缺口已补】kaggle 缺文件此前同口径静默报 0 —— overview 现将
//     missing 检查泛化到 colab/kaggle 两 leased 池，前端本就按池泛化
//     渲染（poolLabels 来自服务端下发），无需改页；
//   - 【缺口已补】kaggle 池此前不算 provider 文件 age（仅 colab），
//     陈旧 kaggle 文件年龄不可见 —— 现两池同口径算 SessionsAgeS；
//   - local 池没有 provider-status 发布契约：其会话源是 session
//     registry/本地卡，缺 local.json 不构成缺源（强行标缺源会对所有
//     部署永久误报）；harness 以 registry 实活断言 local 池对账；
//   - beta 无 provider-status 陈旧阈值（relay 30s/转录 15m 是各自的
//     口径）：陈旧文件不标 missing，但 age_s 必须显式暴露，且 registry
//     已知时实活覆盖陈旧文件里的过期 sessions 数。是否引入阈值是产品
//     决策，见结算报告“新问题”，本 harness 只锁定“年龄可见+不被
//     陈旧数污染”。

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionlog"
)

// harnessSessionEvents 是回测用的会话事件 fixture：
// colab live 2、kaggle live 1、local live 1、stale（DISCONNECT 淘汰）1。
func harnessSessionEvents(now int64) []sessionlog.Event {
	var ev []sessionlog.Event
	live := func(id, trace, backend, sid string) {
		ev = append(ev,
			sessionlog.Event{TS: now - 100, ID: id, Kind: sessionlog.KindStart, Trace: trace},
			sessionlog.Event{TS: now - 99, ID: id, Kind: sessionlog.KindRoute, Backend: backend, Trace: trace},
			sessionlog.Event{TS: now - 90, ID: id, Kind: sessionlog.KindConnect, Backend: backend, SID: sid, Trace: trace},
			sessionlog.Event{TS: now - 5, ID: id, Kind: sessionlog.KindHeartbeat, Backend: backend, SID: sid, Trace: trace},
		)
	}
	live("harness-colab-1", "tr-h-colab-1", "colab-a", "sid-h-colab-1")
	live("harness-colab-2", "tr-h-colab-2", "colab-b", "sid-h-colab-2")
	live("harness-kaggle-1", "tr-h-kaggle-1", "kaggle-a", "sid-h-kaggle-1")
	// local：只有 shim 事件（无 backend），归 local 池。
	ev = append(ev,
		sessionlog.Event{TS: now - 50, ID: "harness-local", Kind: sessionlog.KindStart, Trace: "tr-h-local"},
		sessionlog.Event{TS: now - 4, ID: "harness-local", Kind: sessionlog.KindHeartbeat, Trace: "tr-h-local"},
	)
	// stale：DISCONNECT 后心跳不得复活。
	ev = append(ev,
		sessionlog.Event{TS: now - 80, ID: "harness-stale", Kind: sessionlog.KindStart, Trace: "tr-h-stale"},
		sessionlog.Event{TS: now - 79, ID: "harness-stale", Kind: sessionlog.KindConnect, Backend: "colab-c", SID: "sid-h-stale", Trace: "tr-h-stale"},
		sessionlog.Event{TS: now - 40, ID: "harness-stale", Kind: sessionlog.KindDisconnect, Backend: "colab-c", SID: "sid-h-stale", Trace: "tr-h-stale", Reason: "reset", Fail: true},
		sessionlog.Event{TS: now - 30, ID: "harness-stale", Kind: sessionlog.KindHeartbeat, Backend: "colab-c", SID: "sid-h-stale", Trace: "tr-h-stale"},
	)
	return ev
}

type overviewBacktestOpts struct {
	// provider 文件正文：nil = 文件缺失。
	colabBody  *string
	kaggleBody *string
	localBody  *string
	// events 非 nil 时写 sessions.jsonl 并配置 SessionEventsPath。
	events []sessionlog.Event
	// relayAgents >=0 时写 relay 控制/状态文件（agents 为上报数）。
	relayAgents int
	// codegConns 为 fake codeg 连接数（数值对账另一侧）。
	codegConns int
}

func providerBodyPtr(s string) *string { return &s }

func providerFileBody(provider, kind string, updatedAt int64, backends string) string {
	return fmt.Sprintf(`{"provider":%q,"kind":%q,"updated_at":%d,"backends":[%s],"events":[]}`,
		provider, kind, updatedAt, backends)
}

func writeHarnessRelay(t *testing.T, dir string, agents int, now time.Time) (control, status string) {
	t.Helper()
	control = filepath.Join(dir, "relay-control.json")
	status = filepath.Join(dir, "relay-status.json")
	ct, err := relayctl.LoadControl(control)
	if err != nil {
		t.Fatal(err)
	}
	ct.Set("18881", true, "", now)
	if err := relayctl.UpdateControl(control, func(f *relayctl.ControlFile) error {
		*f = *ct
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		PID:     4242,
		Updated: now.Unix(),
		// Members 故意留空：relay 成员名会被 Refresh 合成 server 探活卡，
		// 与池后端同名时离线探针卡会压掉 provider 卡污染概览。回测只
		// 断言 relay agents 上报数对账，不需要成员合成卡。
		Groups: []relayctl.GroupStatus{{
			ID: "18881", Listen: "127.0.0.1:18881", Enabled: true, Agents: agents,
			Updated: now.Unix(),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return control, status
}

// newOverviewBacktestCollector 按 opts 在临时目录落全部 fixture 并返回
// 已隔离宿主默认路径的 Collector（转录目录故意指向不存在的临时路径，
// 避免读到测试机真实 acp-transcripts 污染实活口径）。
func newOverviewBacktestCollector(t *testing.T, opts overviewBacktestOpts) *Collector {
	t.Helper()
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now()

	statusDir := filepath.Join(dir, "provider-status")
	if opts.colabBody != nil {
		writeProviderStatus(t, statusDir, "colab.json", *opts.colabBody)
	}
	if opts.kaggleBody != nil {
		writeProviderStatus(t, statusDir, "kaggle.json", *opts.kaggleBody)
	}
	if opts.localBody != nil {
		writeProviderStatus(t, statusDir, "local.json", *opts.localBody)
	}

	eventsPath := ""
	if opts.events != nil {
		eventsPath = filepath.Join(dir, "sessions.jsonl")
		writeSessionEvents(t, eventsPath, opts.events)
	}

	controlPath, statusPath := writeHarnessRelay(t, dir, opts.relayAgents, now)

	var conns []sched.CodegConnection
	for i := 0; i < opts.codegConns; i++ {
		conns = append(conns, sched.CodegConnection{ID: fmt.Sprintf("harness-conn-%d", i+1)})
	}

	cfg := Config{
		History:               5,
		SchedPolicyPath:       policy,
		LeasesPath:            leases,
		ProviderStatusDir:     statusDir,
		SessionEventsPath:     eventsPath,
		TranscriptsDir:        filepath.Join(dir, "transcripts-missing"),
		KaggleLeasePath:       filepath.Join(dir, "kaggle-lease.json"),
		ModelScopeCNLeasePath: filepath.Join(dir, "modelscope-cn-lease.json"),
		ModelScopeAILeasePath: filepath.Join(dir, "modelscope-ai-lease.json"),
		RelayControlPath:      controlPath,
		RelayStatusPath:       statusPath,
		CodegAPI:              &fakeCodegConns{conns: conns},
	}
	isolateColabStatePaths(t, &cfg)
	return New(loadRouter(t, ""), cfg)
}

func harnessPool(t *testing.T, ov *OverviewSummary, pool string) OverviewPool {
	t.Helper()
	return overviewPoolByName(t, ov, pool)
}

func harnessMissingPools(ov *OverviewSummary) map[string]bool {
	out := map[string]bool{}
	for _, p := range ov.DataSourceMissingPools {
		out[p] = true
	}
	return out
}

func harnessAgeAtLeast(t *testing.T, what string, age *int64, min int64) {
	t.Helper()
	if age == nil {
		t.Fatalf("%s age_s 应显式暴露（陈旧文件年龄不可隐藏），got nil", what)
	}
	if *age < min {
		t.Fatalf("%s age_s=%d 应 >= %d", what, *age, min)
	}
}

// TestOverviewBacktestHarnessThreePoolsMatchLiveRegistry 是 happy path
// 回测：三池 provider 文件都在（但上报 sessions=99 为明显错误值），
// 概览分池会话数必须以 session registry 实活为准（colab 2/kaggle 1/
// local 1，stale SID 排除），且与 relay/codeg 三源对账一致；provider
// 文件的 age 显式带出。
func TestOverviewBacktestHarnessThreePoolsMatchLiveRegistry(t *testing.T) {
	now := time.Now().Unix()
	updated := now - 60
	c := newOverviewBacktestCollector(t, overviewBacktestOpts{
		colabBody: providerBodyPtr(providerFileBody("colab", "leased", updated,
			`{"name":"colab-a","instance_id":"uuid-h-colab-a","state":"healthy","health_ok":true,"sessions":{"active":99,"max":10}},`+
				`{"name":"colab-b","instance_id":"uuid-h-colab-b","state":"healthy","health_ok":true,"sessions":{"active":99,"max":10}}`)),
		kaggleBody: providerBodyPtr(providerFileBody("kaggle", "leased", updated,
			`{"name":"kaggle-a","instance_id":"uuid-h-kaggle-a","state":"healthy","health_ok":true,"sessions":{"active":99,"max":8}}`)),
		localBody: providerBodyPtr(providerFileBody("local", "resident", updated,
			`{"name":"local","instance_id":"uuid-h-local","state":"healthy","health_ok":true,"sessions":{"active":99,"max":8}}`)),
		events:      harnessSessionEvents(now),
		relayAgents: 4,
		codegConns:  4,
	})
	snap := c.Refresh(context.Background())
	ov := snap.Overview
	if ov == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	checkOverviewSums(t, ov)

	reg := snap.SessionRegistry
	if reg == nil || !reg.Known {
		t.Fatalf("session registry 应已知: %+v", reg)
	}
	if reg.Live != 4 || reg.Stale != 1 {
		t.Fatalf("实活口径应 live=4 stale=1（DISCONNECT 的旧 SID 不得复活）: %+v", reg)
	}
	wantByPool := map[string]int64{
		OverviewPoolColab: 2, OverviewPoolKaggle: 1,
		OverviewPoolLocal: 1, OverviewPoolDevice: 0,
	}
	for pool, want := range wantByPool {
		p := harnessPool(t, ov, pool)
		if p.Sessions != want || p.Sessions != reg.LiveByPool[pool] {
			t.Fatalf("池 %s 概览会话=%d 应与 registry 实活 %d 一致（provider 上报的 99 不得污染）: pool=%+v reg=%+v",
				pool, p.Sessions, reg.LiveByPool[pool], p, reg.LiveByPool[pool])
		}
		if p.DataSourceMissing {
			t.Fatalf("池 %s 三源齐备不得标缺源: %+v", pool, p)
		}
		if p.SessionsStatus != DataSourceStatusOK {
			t.Fatalf("池 %s sessions_status 应 ok: %+v", pool, p)
		}
	}
	if ov.Sessions != reg.Live || ov.DataSourceMissing {
		t.Fatalf("总会话应等于 registry live 且不标缺源: ov=%+v reg.Live=%d", ov, reg.Live)
	}
	// provider 文件 age 显式：colab/kaggle 两 leased 池同口径。
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		p := harnessPool(t, ov, pool)
		harnessAgeAtLeast(t, "pool "+pool, p.SessionsAgeS, 50)
		if *p.SessionsAgeS > 180 {
			t.Fatalf("池 %s age_s=%d 应约等于 fixture 的 60s", pool, *p.SessionsAgeS)
		}
	}
	// 数据源信封：三池 provider 明细都在且 ok。
	for _, src := range []string{"provider_status.colab", "provider_status.kaggle", "provider_status.local"} {
		env := envelopeBySource(t, snap.DataSources, src)
		if env.Status != DataSourceStatusOK || !env.Observed {
			t.Fatalf("信封 %s 应 ok/observed: %+v", src, env)
		}
		harnessAgeAtLeast(t, "envelope "+src, env.AgeS, 50)
	}
	// 三源对账：registry(4) 数值对 codeg(4)；relay agents(4) 仅存在性。
	rc := snap.SessionReconcile
	if rc == nil || !rc.OK {
		t.Fatalf("三源齐备且一致时对账应 OK: %+v", rc)
	}
	relaySrc := reconcileSourceByKey(rc.Sources, "relay_agents")
	if relaySrc.Count == nil || *relaySrc.Count != 4 {
		t.Fatalf("relay agents 应为上报的 4: %+v", relaySrc)
	}
}

// TestOverviewBacktestHarnessMissingColabFileMarkedMissingNotZero 是验收
// 核心场景：colab.json 缺失（kaggle/local 文件在）时，Colab 池必须
// 显式标 missing/no_data 而非报会话 0；而已观测到的 kaggle 空文件是
// “观测到 0”不是缺源，local 由本地卡给出实活 1。registry 无事件源时
// 对账降级但 relay 源仍显式（缺源不按 0）。
func TestOverviewBacktestHarnessMissingColabFileMarkedMissingNotZero(t *testing.T) {
	now := time.Now().Unix()
	c := newOverviewBacktestCollector(t, overviewBacktestOpts{
		// colabBody nil = colab.json 缺失（本场景被测对象）。
		kaggleBody: providerBodyPtr(providerFileBody("kaggle", "leased", now, "")),
		localBody: providerBodyPtr(providerFileBody("local", "resident", now,
			`{"name":"local","instance_id":"uuid-h-local","state":"healthy","health_ok":true,"sessions":{"active":1,"max":8}}`)),
		events:      nil,
		relayAgents: 2,
		codegConns:  2,
	})
	snap := c.Refresh(context.Background())
	ov := snap.Overview
	if ov == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	checkOverviewSums(t, ov)

	colab := harnessPool(t, ov, OverviewPoolColab)
	if !colab.DataSourceMissing || !colab.Incomplete ||
		colab.SessionsStatus != DataSourceStatusNoData ||
		!strings.Contains(colab.SessionsError, "provider-status/colab.json") {
		t.Fatalf("缺 colab.json 必须显式标 missing/no_data 而非报 0: %+v", colab)
	}
	if !strings.Contains(colab.IncompleteNote, "data source missing") ||
		!strings.Contains(colab.IncompleteNote, "colab.json") {
		t.Fatalf("缺源说明应指明缺哪个文件: %q", colab.IncompleteNote)
	}
	missing := harnessMissingPools(ov)
	if !ov.DataSourceMissing || !missing[OverviewPoolColab] {
		t.Fatalf("总览应暴露缺源池 colab: %+v", ov)
	}
	if missing[OverviewPoolKaggle] {
		t.Fatalf("kaggle.json 已观测到（空 backends=观测到 0）不得误标缺源: %+v", harnessPool(t, ov, OverviewPoolKaggle))
	}
	if missing[OverviewPoolLocal] {
		t.Fatalf("local 池无 provider-status 契约，不得因缺源语义误标: %+v", harnessPool(t, ov, OverviewPoolLocal))
	}
	if got := harnessPool(t, ov, OverviewPoolLocal).Sessions; got != 1 {
		t.Fatalf("local 池应由本地卡/registry 给出实活 1: %+v", harnessPool(t, ov, OverviewPoolLocal))
	}
	if ov.SessionsStatus != DataSourceStatusNoData || !strings.Contains(ov.SessionsError, "colab.json") {
		t.Fatalf("总览 sessions_status 应 no_data 并指明 colab.json: %+v", ov)
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"data_source_missing":true`, `"data_source_missing_pools":["colab"]`,
		`"pool":"colab"`, `"sessions_status":"no_data"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("overview JSON 缺 %s: %s", want, raw)
		}
	}
	// 对账：registry 无源 → degraded 且 count=nil（不是 0）；relay 源显式。
	rc := snap.SessionReconcile
	if rc == nil || rc.OK || !rc.Degraded {
		t.Fatalf("registry 缺源时对账必须降级: %+v", rc)
	}
	regSrc := reconcileSourceByKey(rc.Sources, "session_registry")
	if regSrc.Count != nil {
		t.Fatalf("缺源 count 必须为 nil 而非 0: %+v", regSrc)
	}
	relaySrc := reconcileSourceByKey(rc.Sources, "relay_agents")
	if relaySrc.Count == nil || *relaySrc.Count != 2 {
		t.Fatalf("relay agents=2 应显式对账（不因 registry 缺源被清零）: %+v", relaySrc)
	}
}

// TestOverviewBacktestHarnessMissingKaggleFileMarkedMissingNotZero 锁定
// 本次补的缺口：kaggle.json 缺失（colab/local 在、colab 空文件已观测）
// 时 Kaggle 池同 colab 口径标 missing，此前静默报 0。
func TestOverviewBacktestHarnessMissingKaggleFileMarkedMissingNotZero(t *testing.T) {
	now := time.Now().Unix()
	c := newOverviewBacktestCollector(t, overviewBacktestOpts{
		colabBody: providerBodyPtr(providerFileBody("colab", "leased", now, "")),
		// kaggleBody nil = kaggle.json 缺失（被测缺口）。
		localBody: providerBodyPtr(providerFileBody("local", "resident", now,
			`{"name":"local","instance_id":"uuid-h-local","state":"healthy","health_ok":true,"sessions":{"active":1,"max":8}}`)),
		events:      nil,
		relayAgents: 0,
		codegConns:  0,
	})
	snap := c.Refresh(context.Background())
	ov := snap.Overview
	if ov == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	checkOverviewSums(t, ov)

	kaggle := harnessPool(t, ov, OverviewPoolKaggle)
	if !kaggle.DataSourceMissing || !kaggle.Incomplete ||
		kaggle.SessionsStatus != DataSourceStatusNoData ||
		!strings.Contains(kaggle.SessionsError, "provider-status/kaggle.json") {
		t.Fatalf("缺 kaggle.json 必须同 colab 口径标 missing/no_data 而非报 0: %+v", kaggle)
	}
	if !strings.Contains(kaggle.IncompleteNote, "kaggle.json") {
		t.Fatalf("缺源说明应指明 kaggle.json: %q", kaggle.IncompleteNote)
	}
	if colab := harnessPool(t, ov, OverviewPoolColab); colab.DataSourceMissing {
		t.Fatalf("colab.json 已观测到（空）不得误标缺源: %+v", colab)
	}
	missing := harnessMissingPools(ov)
	if !missing[OverviewPoolKaggle] || missing[OverviewPoolColab] || missing[OverviewPoolLocal] {
		t.Fatalf("缺源池清单应只有 kaggle: %+v", ov.DataSourceMissingPools)
	}
	if ov.SessionsStatus != DataSourceStatusNoData || !strings.Contains(ov.SessionsError, "kaggle.json") {
		t.Fatalf("总览应指明首个缺源文件 kaggle.json: %+v", ov)
	}
}

// TestOverviewBacktestHarnessMissingProviderFileButRegistryLive
// 锁定既有守卫语义：provider 文件缺失但 registry 实活 >0 时会话由
// registry 给出（可信实活不降级为缺源），仍不得回退到卡片/文件口径。
func TestOverviewBacktestHarnessMissingProviderFileButRegistryLive(t *testing.T) {
	now := time.Now().Unix()
	updated := now - 30
	c := newOverviewBacktestCollector(t, overviewBacktestOpts{
		// colab.json 缺失，但事件流有 colab 实活 2。
		kaggleBody: providerBodyPtr(providerFileBody("kaggle", "leased", updated,
			`{"name":"kaggle-a","instance_id":"uuid-h-kaggle-a","state":"healthy","health_ok":true,"sessions":{"active":99,"max":8}}`)),
		localBody:   providerBodyPtr(providerFileBody("local", "resident", updated, "")),
		events:      harnessSessionEvents(now),
		relayAgents: 4,
		codegConns:  4,
	})
	snap := c.Refresh(context.Background())
	ov := snap.Overview
	if ov == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	checkOverviewSums(t, ov)
	colab := harnessPool(t, ov, OverviewPoolColab)
	if colab.Sessions != 2 || colab.DataSourceMissing {
		t.Fatalf("registry 实活 2 时 colab 应按实活计且不标缺源: %+v", colab)
	}
	if ov.DataSourceMissing {
		t.Fatalf("三源均可给出实活时总览不得标缺源: %+v", ov)
	}
}

// TestOverviewBacktestHarnessStaleProviderFilesAgeExposedRegistryWins
// 陈旧文件场景：三池文件 updated_at 都在 2 小时前且 sessions 上报为
// 错误的 99。概览分池必须取 registry 实活（99 不得污染），两 leased
// 池与信封的 age_s 必须显式暴露陈旧程度；陈旧≠缺失，不标
// DataSourceMissing（beta 无 provider 陈旧阈值，见文件头审计说明）。
func TestOverviewBacktestHarnessStaleProviderFilesAgeExposedRegistryWins(t *testing.T) {
	now := time.Now().Unix()
	staleUpdated := now - 7200
	c := newOverviewBacktestCollector(t, overviewBacktestOpts{
		colabBody: providerBodyPtr(providerFileBody("colab", "leased", staleUpdated,
			`{"name":"colab-a","instance_id":"uuid-h-colab-a","state":"healthy","health_ok":true,"sessions":{"active":99,"max":10}}`)),
		kaggleBody: providerBodyPtr(providerFileBody("kaggle", "leased", staleUpdated,
			`{"name":"kaggle-a","instance_id":"uuid-h-kaggle-a","state":"healthy","health_ok":true,"sessions":{"active":99,"max":8}}`)),
		localBody: providerBodyPtr(providerFileBody("local", "resident", staleUpdated,
			`{"name":"local","instance_id":"uuid-h-local","state":"healthy","health_ok":true,"sessions":{"active":99,"max":8}}`)),
		events:      harnessSessionEvents(now),
		relayAgents: 4,
		codegConns:  4,
	})
	snap := c.Refresh(context.Background())
	ov := snap.Overview
	if ov == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	checkOverviewSums(t, ov)
	reg := snap.SessionRegistry
	if reg == nil || reg.Live != 4 {
		t.Fatalf("registry 实活应为 4: %+v", reg)
	}
	for pool, want := range map[string]int64{
		OverviewPoolColab: 2, OverviewPoolKaggle: 1, OverviewPoolLocal: 1,
	} {
		p := harnessPool(t, ov, pool)
		if p.Sessions != want {
			t.Fatalf("陈旧文件的 99 不得污染池 %s 实活 %d: %+v", pool, want, p)
		}
		if p.DataSourceMissing {
			t.Fatalf("陈旧（文件在）不得标缺源，池 %s: %+v", pool, p)
		}
	}
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		harnessAgeAtLeast(t, "pool "+pool, harnessPool(t, ov, pool).SessionsAgeS, 7000)
	}
	for _, src := range []string{"provider_status.colab", "provider_status.kaggle", "provider_status.local"} {
		env := envelopeBySource(t, snap.DataSources, src)
		harnessAgeAtLeast(t, "envelope "+src, env.AgeS, 7000)
	}
	if rc := snap.SessionReconcile; rc == nil || !rc.OK {
		t.Fatalf("provider 文件陈旧不影响 registry/relay/codeg 三源对账: %+v", rc)
	}
}
