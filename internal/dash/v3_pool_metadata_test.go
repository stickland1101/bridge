package dash

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

func v3HealthServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			_, _ = w.Write([]byte(`{"ok":true,"max_jobs":4,"max_sessions":4}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// FAIL_TO_PASS: non-prefix backend names must be pooled by configured metadata
// (kind/provider/local) across registry, transcripts and overview.
func TestDashV3MetadataPoolAttributionRegistryTranscriptsOverview(t *testing.T) {
	srvColab := v3HealthServer(t)
	srvKaggle := v3HealthServer(t)
	srvLocal := v3HealthServer(t)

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
	trDir := filepath.Join(dir, "acp-transcripts")
	fresh := now.Add(-time.Minute)
	for _, id := range []string{idColab, idKaggle, idLocal} {
		writeTranscriptFile(t, filepath.Join(trDir, "pi", id+".jsonl"), fresh,
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}`)
	}
	statusDir := filepath.Join(dir, "provider-status")
	writeProviderStatus(t, statusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"gpu-x","state":"active","health_ok":true,"sessions":{"active":1,"max":4}}],"events":[]}`, nowUnix))
	writeProviderStatus(t, statusDir, "kaggle.json", fmt.Sprintf(
		`{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"gpu-y","state":"healthy","health_ok":true,"sessions":{"active":1,"max":4}}],"events":[]}`, nowUnix))

	backends := fmt.Sprintf(
		`{"name":"gpu-x","url":%q,"kind":"colab","session":true,"exec":true},`+
			`{"name":"gpu-y","url":%q,"provider":"kaggle","session":true,"exec":true},`+
			`{"name":"workstation","url":%q,"local":true,"session":true,"exec":true}`,
		srvColab.URL, srvKaggle.URL, srvLocal.URL)
	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ProviderStatusDir: statusDir,
		SessionEventsPath: evPath,
		TranscriptsDir:    trDir,
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, backends), cfg)
	snap := c.Refresh(context.Background())
	if snap.SessionRegistry == nil || !snap.SessionRegistry.Known {
		t.Fatalf("registry 应已知: %+v", snap.SessionRegistry)
	}
	reg := snap.SessionRegistry
	if reg.Live != 3 {
		t.Fatalf("registry 应归并 3 条 live: %+v", reg)
	}
	want := map[string]int64{
		OverviewPoolColab: 1, OverviewPoolKaggle: 1, OverviewPoolLocal: 1, OverviewPoolDevice: 0,
	}
	for pool, n := range want {
		if reg.LiveByPool[pool] != n {
			t.Fatalf("registry 元数据归池错误 %s=%d 期望 %d: %+v", pool, reg.LiveByPool[pool], n, reg.LiveByPool)
		}
	}
	if snap.SessionTranscripts == nil || !snap.SessionTranscripts.Known {
		t.Fatalf("transcripts 应已知: %+v", snap.SessionTranscripts)
	}
	for pool, n := range want {
		if got := snap.SessionTranscripts.LiveByPool[pool]; got != n {
			t.Fatalf("transcripts 元数据归池错误 %s=%d 期望 %d: %+v", pool, got, n, snap.SessionTranscripts.LiveByPool)
		}
	}
	if snap.Overview == nil {
		t.Fatal("Refresh 应生成 overview")
	}
	checkOverviewSums(t, snap.Overview)
	for pool, n := range want {
		p := overviewPoolByName(t, snap.Overview, pool)
		if p.Sessions != n {
			t.Fatalf("overview 元数据归池错误 %s sessions=%d 期望 %d: %+v", pool, p.Sessions, n, p)
		}
	}
	if snap.Overview.Sessions != 3 {
		t.Fatalf("overview sessions 应=3: %+v", snap.Overview)
	}
}

// Regression: with metadata-attributed cards but missing provider-status files,
// missing pools must be explicit no_data (not trusted 0) and still be online in
// their proper pools.
func TestDashV3MetadataPoolMissingProviderSourceNoData(t *testing.T) {
	srvColab := v3HealthServer(t)
	srvKaggle := v3HealthServer(t)
	srvLocal := v3HealthServer(t)

	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	statusDir := filepath.Join(dir, "missing-provider-status")
	backends := fmt.Sprintf(
		`{"name":"gpu-x","url":%q,"kind":"colab","session":true,"exec":true},`+
			`{"name":"gpu-y","url":%q,"provider":"kaggle","session":true,"exec":true},`+
			`{"name":"workstation","url":%q,"local":true,"session":true,"exec":true}`,
		srvColab.URL, srvKaggle.URL, srvLocal.URL)
	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ProviderStatusDir: statusDir,
		TranscriptsDir:    filepath.Join(dir, "no-transcripts"),
	}
	isolateColabStatePaths(t, &cfg)
	cfg.ProviderStatusDir = statusDir
	c := New(loadRouter(t, backends), cfg)
	snap := c.Refresh(context.Background())
	if snap.Overview == nil {
		t.Fatal("Refresh 应生成 overview")
	}
	ov := snap.Overview
	checkOverviewSums(t, ov)
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle} {
		p := overviewPoolByName(t, ov, pool)
		if p.Online != 1 {
			t.Fatalf("池 %s 应按元数据归入 1 张在线卡: %+v", pool, p)
		}
		if p.Sessions != 0 || !p.DataSourceMissing || p.SessionsStatus != DataSourceStatusNoData || p.SessionsError == "" {
			t.Fatalf("池 %s 缺 provider-status 必须显式 no_data 而非可信 0: %+v", pool, p)
		}
	}
	local := overviewPoolByName(t, ov, OverviewPoolLocal)
	if local.Online != 1 {
		t.Fatalf("本地改名后端应按 local=true 归入 local 池: %+v", local)
	}
	if device := overviewPoolByName(t, ov, OverviewPoolDevice); device.Online != 0 {
		t.Fatalf("不应落入 device 池: %+v", device)
	}
	if ov.SessionsStatus != DataSourceStatusNoData || !ov.DataSourceMissing ||
		len(ov.DataSourceMissingPools) != 2 {
		t.Fatalf("总览应暴露 colab/kaggle 两池 no_data: %+v", ov)
	}
}
