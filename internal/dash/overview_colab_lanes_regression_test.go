package dash

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// TestOverviewColabLanesRunningSessionsPositiveAndPoolSplit 回归：Colab lane
// 在跑（租约 active、provider-status/colab.json 上报在线且 active>0）、dash
// 本地探不到 relay 端口时，概览不能再把 Colab 记成 0/离线/0 会话；Colab 与
// Kaggle 会话必须按池分别累计，且总计恒等于四池拆分之和。
func TestOverviewColabLanesRunningSessionsPositiveAndPoolSplit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEG_ACP_TRANSCRIPTS", filepath.Join(dir, "no-transcripts"))
	policy, leases := writeSchedBase(t, dir)
	now := time.Now().Unix()

	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"acct-a","id":"lease-a","status":"active","role":"active","expires_at":%d},
		{"backend":"colab-b","account":"acct-b","id":"lease-b","status":"active","role":"active","expires_at":%d}]}`, now+3600, now+3600))

	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":2,"max":4}},`+
			`{"name":"colab-b","state":"active","health_ok":true,"sessions":{"active":1,"max":4}}`+
			`],"events":[]}`, now))
	writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"kaggle-a","state":"healthy","health_ok":true,"sessions":{"active":2,"max":3}}`+
			`],"events":[]}`, now))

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
	if colab.Online != 2 || colab.Offline != 0 || colab.Total != 2 {
		t.Fatalf("Colab lanes 在跑时池在线应为 2/2（不能因本地探不到端口变成 0/2）: %+v", colab)
	}
	if colab.Sessions != 3 || colab.MaxSessions != 8 || colab.Sessions <= 0 {
		t.Fatalf("Colab lanes 在跑时概览会话必须 >0 且按 provider 上报拆分: %+v", colab)
	}
	kaggle := overviewPoolByName(t, ov, OverviewPoolKaggle)
	if kaggle.Online != 1 || kaggle.Sessions != 2 || kaggle.MaxSessions != 3 {
		t.Fatalf("Kaggle 会话拆分不对: %+v", kaggle)
	}
	if ov.Online != 3 || ov.Total != 3 || ov.Sessions != 5 || ov.Sessions <= 0 {
		t.Fatalf("概览总计应对账为在线 3、会话 5（colab 3 + kaggle 2）: %+v", ov)
	}
	if colab.Sessions+kaggle.Sessions != ov.Sessions {
		t.Fatalf("分池会话之和应等于总览会话: colab=%d kaggle=%d ov=%d", colab.Sessions, kaggle.Sessions, ov.Sessions)
	}
}

// TestOverviewColabLanesLiveSessionsReconcilePerPool 回归：真实 Refresh 管线
// 同时消费 provider-status 与会话生命周期事件时，概览每池 Sessions 应等于
// session registry 的按池实活数（live_by_pool），总览 Sessions 等于实活总和，
// 四池拆分与总计严格对账。
func TestOverviewColabLanesLiveSessionsReconcilePerPool(t *testing.T) {
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	now := time.Now()
	nowUnix := now.Unix()

	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"acct-a","id":"lease-a","status":"active","role":"active","expires_at":%d}]}`, nowUnix+3600))

	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":9,"max":12}}`+
			`],"events":[]}`, nowUnix))
	writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"kaggle-a","state":"healthy","health_ok":true,"sessions":{"active":8,"max":8}}`+
			`],"events":[]}`, nowUnix))

	evPath := filepath.Join(dir, "sessions.jsonl")
	writeSessionEvents(t, evPath, []sessionlog.Event{
		{TS: nowUnix - 30, ID: "s-colab", Kind: sessionlog.KindStart, Trace: "tr-colab"},
		{TS: nowUnix - 29, ID: "s-colab", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: "sid-colab", Trace: "tr-colab"},
		{TS: nowUnix - 2, ID: "s-colab", Kind: sessionlog.KindHeartbeat, Backend: "colab-a", SID: "sid-colab", Trace: "tr-colab"},
		{TS: nowUnix - 28, ID: "s-kaggle-1", Kind: sessionlog.KindStart, Trace: "tr-kaggle-1"},
		{TS: nowUnix - 27, ID: "s-kaggle-1", Kind: sessionlog.KindConnect, Backend: "kaggle-a", SID: "sid-kaggle-1", Trace: "tr-kaggle-1"},
		{TS: nowUnix - 2, ID: "s-kaggle-1", Kind: sessionlog.KindHeartbeat, Backend: "kaggle-a", SID: "sid-kaggle-1", Trace: "tr-kaggle-1"},
		{TS: nowUnix - 26, ID: "s-kaggle-2", Kind: sessionlog.KindStart, Trace: "tr-kaggle-2"},
		{TS: nowUnix - 25, ID: "s-kaggle-2", Kind: sessionlog.KindConnect, Backend: "kaggle-a", SID: "sid-kaggle-2", Trace: "tr-kaggle-2"},
		{TS: nowUnix - 2, ID: "s-kaggle-2", Kind: sessionlog.KindHeartbeat, Backend: "kaggle-a", SID: "sid-kaggle-2", Trace: "tr-kaggle-2"},
		{TS: nowUnix - 24, ID: "s-local", Kind: sessionlog.KindStart, Trace: "tr-local"},
		{TS: nowUnix - 2, ID: "s-local", Kind: sessionlog.KindHeartbeat, Trace: "tr-local"},
	})

	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ColabLeasePath:    leasePath,
		ProviderStatusDir: statusDir,
		SessionEventsPath: evPath,
		TranscriptsDir:    filepath.Join(dir, "no-transcripts"),
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 必须带 overview")
	}
	if snap.SessionRegistry == nil || !snap.SessionRegistry.Known {
		t.Fatalf("session registry 应已知: %+v", snap.SessionRegistry)
	}
	reg := snap.SessionRegistry
	want := map[string]int64{
		OverviewPoolColab:  1,
		OverviewPoolKaggle: 2,
		OverviewPoolLocal:  1,
		OverviewPoolDevice: 0,
	}
	for pool, n := range want {
		if reg.LiveByPool[pool] != n {
			t.Fatalf("registry live_by_pool[%s]=%d 期望 %d: %+v", pool, reg.LiveByPool[pool], n, reg.LiveByPool)
		}
	}
	ov := snap.Overview
	checkOverviewSums(t, ov)
	for pool, n := range want {
		p := overviewPoolByName(t, ov, pool)
		if p.Sessions != n {
			t.Fatalf("概览池 %s sessions=%d 应与 registry 实活对账为 %d: %+v", pool, p.Sessions, n, p)
		}
		if p.LiveSessions == nil || *p.LiveSessions != n {
			t.Fatalf("概览池 %s live_sessions 应为 %d: %+v", pool, n, p)
		}
	}
	if ov.Sessions != reg.Live || ov.Sessions != 4 || ov.Sessions <= 0 {
		t.Fatalf("总览 sessions=%d 应等于 registry 实活=%d（colab1+kaggle2+local1）: %+v", ov.Sessions, reg.Live, ov)
	}
}
