package dash

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestOverviewSameNameHistoryDoesNotBlockColabPool 复现 200 条同名历史卡
// 卡住聚合：离线历史卡（同 URL 200 张 + 空 URL 200 张）在列表最前面时，
// 真实在线卡（provider_status 兜底）不得被先到先得的去重压掉，
// Colab 池必须按真实卡计数（在线>0、会话>0），历史卡只进 Deduplicated。
func TestOverviewSameNameHistoryDoesNotBlockColabPool(t *testing.T) {
	cards := make([]Backend, 0, 410)
	for i := 0; i < 200; i++ {
		cards = append(cards, Backend{
			Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19001",
			OK: false, State: "offline", StateText: "历史离线卡",
		})
	}
	for i := 0; i < 200; i++ {
		cards = append(cards, Backend{
			Name: "colab-z", Kind: "colab", // 空 URL 的 no_port 历史卡
			OK: false, State: "no_port",
		})
	}
	cards = append(cards,
		Backend{Name: "colab-a", Kind: "colab", Provider: "colab", URL: "http://127.0.0.1:19001",
			OK: true, Online: true, OnlineSource: "provider_status", Sessions: 3, MaxSessions: 12},
		Backend{Name: "colab-b", Kind: "colab", Provider: "colab", URL: "http://127.0.0.1:19002",
			OK: true, Online: true, OnlineSource: "provider_status", Sessions: 2, MaxSessions: 4},
		Backend{Name: "colab-z", Kind: "colab", Provider: "colab", URL: "http://127.0.0.1:19009",
			OK: true, Online: true, OnlineSource: "provider_status", Sessions: 1, MaxSessions: 6},
		Backend{Name: "colab-c", Kind: "colab", URL: "http://127.0.0.1:19003", OK: false},
	)

	ov := aggregateOverview(cards)
	checkOverviewSums(t, ov)
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Total != 4 || colab.Online != 3 || colab.Offline != 1 {
		t.Fatalf("200 条同名历史卡不得把 Colab 池卡成 0/8 或灌水总数: %+v", colab)
	}
	if colab.Sessions != 6 || colab.MaxSessions != 22 {
		t.Fatalf("Colab 会话必须来自真实在线卡（registry 口径）: %+v", colab)
	}
	if colab.Deduplicated != 400 || ov.Deduplicated != 400 {
		t.Fatalf("同名历史卡应只计去重，不进 Total: pool=%+v ov=%+v", colab, ov)
	}
	if !colab.Incomplete || colab.Failed != 1 {
		t.Fatalf("仅真实离线卡应让池不完整，历史去重卡不添 Failed: %+v", colab)
	}
}

// TestOverviewSessionsRegistryMaxFreeFallback 验证会话数 registry 口径：
// health.active 是 exec 槽（不计 ACP pi-remote 会话），不得冒充会话数；
// sessions 直接上报时用上报值，上报为 0 而 free/max 在场时用 max-free。
func TestOverviewSessionsRegistryMaxFreeFallback(t *testing.T) {
	cards := []Backend{
		// active=7 是 exec 占用，会话上报 2 应按 2 计（不混算、不取 active）。
		{Name: "colab-a", Kind: "colab", URL: "http://127.0.0.1:19001", OK: true,
			Active: 7, MaxJobs: 10, Sessions: 2, MaxSessions: 12, FreeSessions: 10},
		// sessions 缺失（0）但 registry 的 free/max 在场：max-free = 12-9 = 3。
		{Name: "colab-b", Kind: "colab", URL: "http://127.0.0.1:19002", OK: true,
			Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 12, FreeSessions: 9},
		// free == max：无占用会话，兜底不得算出负数或假会话。
		{Name: "colab-c", Kind: "colab", URL: "http://127.0.0.1:19003", OK: true,
			Active: 5, MaxJobs: 8, Sessions: 0, MaxSessions: 4, FreeSessions: 4},
	}
	ov := aggregateOverview(cards)
	checkOverviewSums(t, ov)
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Sessions != 5 {
		t.Fatalf("会话应按 registry 口径 2+(12-9)+0=5（active 不参与）: %+v", colab)
	}
	if colab.Active != 12 || colab.MaxJobs != 22 {
		t.Fatalf("exec 槽 active/max_jobs 应与会话分列: %+v", colab)
	}
	if colab.Online != 3 || colab.Total != 3 {
		t.Fatalf("按池拆分计数不对: %+v", colab)
	}
}

// TestProviderStatusLoadDedupesSameNameHistory 验证 provider-status 文件内
// 同名历史条目（离线行在前）不被当成事实源：加载时按名字去重留在线条目。
func TestProviderStatusLoadDedupesSameNameHistory(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "colab.json",
		`{"provider":"colab","kind":"leased","updated_at":1765000000,"backends":[`+
			`{"name":"colab-a","state":"offline","health_ok":false,"sessions":{"active":0,"max":null}},`+
			`{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":2,"max":4}},`+
			`{"name":"colab-b","state":"active","health_ok":true,"sessions":{"active":1,"max":4}},`+
			`{"name":"colab-b","state":"active","health_ok":true,"sessions":{"active":1,"max":4}}`+
			`],"events":[]}`)

	got := loadProviderStatuses(dir)
	if len(got) != 1 || len(got[0].Backends) != 2 {
		t.Fatalf("同名历史条目应去重为 2 个 backend: %+v", got)
	}
	by := map[string]ProviderBackendStatus{}
	for _, b := range got[0].Backends {
		by[b.Name] = b
	}
	a := by["colab-a"]
	if !a.HealthOK || a.Sessions.Active != 2 || a.Sessions.Max != 4 {
		t.Fatalf("colab-a 应留在线条目而非排在前面的离线历史: %+v", a)
	}
}

// TestOverviewColabProviderStatusWithDuplicateHistoryRows 用真实 Refresh
// 管线验证端到端：provider-status 文件里混入 200 条同名离线历史行时，
// Colab 概览仍显示 5/8 在线与真实会话数（接通 Colab 数据源不被历史行卡住）。
func TestOverviewColabProviderStatusWithDuplicateHistoryRows(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()
	names := []string{"colab-a", "colab-b", "colab-c", "colab-d", "colab-e", "colab-f", "colab-g", "colab-h"}
	var leaseRows []string
	for i, name := range names {
		leaseRows = append(leaseRows, fmt.Sprintf(
			`{"backend":%q,"account":"acct-%d","id":"lease-%d","status":"active","role":"active","expires_at":%d}`,
			name, i, i, now+3600))
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[%s]}`, strings.Join(leaseRows, ",")))

	var statusRows []string
	for i := 0; i < 200; i++ {
		statusRows = append(statusRows,
			`{"name":"colab-a","state":"offline","health_ok":false,"sessions":{"active":0,"max":null}}`)
	}
	for i, name := range names {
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
	ov := snap.Overview
	if ov == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	checkOverviewSums(t, ov)
	colab := overviewPoolByName(t, ov, OverviewPoolColab)
	if colab.Online != 5 || colab.Offline != 3 || colab.Total != 8 {
		t.Fatalf("混入 200 条同名历史行后 Colab 应仍为 5/8 而非 0/8: %+v", colab)
	}
	if colab.Sessions != 10 || colab.MaxSessions != 20 || ov.Sessions != 10 {
		t.Fatalf("Colab 会话应来自真实在线行: pool=%+v ov=%+v", colab, ov)
	}
}
