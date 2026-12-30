package dash

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

func TestUnifiedDashSourcesObservedAndMissingNoData(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncDashComponents(ctx, []bridgedb.DashComponent{{
		Name: "leased-a", Kind: "leased", URL: "http://127.0.0.1:9001", Priority: 3,
		SessionEnabled: true, State: "active", UpdatedAt: 100, MetadataJSON: `{"provider":"colab"}`,
	}}, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncDashLeases(ctx, []bridgedb.DashLease{{
		LeaseID: "lease-1", Kind: "leased", Source: "bridge", Backend: "leased-a",
		State: "active", UpdatedAt: 100, MetadataJSON: `{"agent":"a"}`,
	}}, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncDashSessions(ctx, []bridgedb.DashSession{{
		SessionID: "sess-1", Backend: "leased-a", State: "active",
		StartedAt: 100, HeartbeatAt: 200,
	}}, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncDashEvents(ctx, []bridgedb.EventInput{{
		OccurredAt: 100000, Kind: "session.start", SessionID: "sess-1", Backend: "leased-a",
		PayloadJSON: `{"id":"sess-1","kind":"start","ts":100,"id":"sess-1"}`,
	}}, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordDashLaneQueueObservation(ctx, 1000); err != nil {
		t.Fatal(err)
	}
	st.Close()

	t.Setenv(bridgedb.ReadEnv, "components,leases,sessions,events,lane_queue")
	cfg := Config{
		History: 5, BridgeDBPath: dbPath, LegacySQLiteReads: true,
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	snap := New(loadRouter(t, ""), cfg).Refresh(ctx)
	if len(snap.Backends) != 1 || snap.Backends[0].Name != "leased-a" {
		t.Fatalf("unified components not used: %+v", snap.Backends)
	}
	leasesStatus := ""
	if snap.Sched != nil {
		leasesStatus = snap.Sched.LeasesStatus
	}
	if leasesStatus != DataSourceStatusOK {
		t.Fatalf("unified leases status=%q sched=%+v", leasesStatus, snap.Sched)
	}
	statusBySource := map[string]string{}
	obsBySource := map[string]bool{}
	for _, e := range snap.DataSources {
		statusBySource[e.Source] = e.Status
		obsBySource[e.Source] = e.Observed
	}
	for _, src := range []string{"components", "leases", "sessions", "events", "lane_queue"} {
		if statusBySource[src] != DataSourceStatusOK || !obsBySource[src] {
			t.Errorf("source %s = %q observed=%v", src, statusBySource[src], obsBySource[src])
		}
	}

	// Missing DB => enabled domains are no_data, never synthetic zero/ok.
	missingCfg := cfg
	missingCfg.BridgeDBPath = filepath.Join(dir, "missing.db")
	if _, err := os.Stat(missingCfg.BridgeDBPath); !os.IsNotExist(err) {
		t.Fatal("expected missing db")
	}
	snap2 := New(loadRouter(t, ""), missingCfg).Refresh(ctx)
	if len(snap2.Backends) != 0 {
		t.Fatalf("missing db should not fall back to legacy cards: %+v", snap2.Backends)
	}
	for _, e := range snap2.DataSources {
		switch e.Source {
		case "components", "leases", "sessions", "events", "lane_queue":
			if e.Status != DataSourceStatusNoData || e.Observed {
				t.Errorf("missing db source %s status=%q observed=%v", e.Source, e.Status, e.Observed)
			}
		}
	}
}

func TestUnifiedDashSourcesNeverObservedIsNoData(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	initialized := filepath.Join(dir, "initialized.db")
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: initialized, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	empty := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(bridgedb.ReadEnv, "components,leases,sessions,events")
	for _, dbPath := range []string{initialized, empty} {
		cfg := Config{
			History: 5, BridgeDBPath: dbPath, LegacySQLiteReads: true,
			SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
			TasksPath:         filepath.Join(dir, "missing-tasks.json"),
			QueuePath:         filepath.Join(dir, "missing-queue.json"),
		}
		isolateColabStatePaths(t, &cfg)
		snap := New(loadRouter(t, ""), cfg).Refresh(ctx)
		if len(snap.Backends) != 0 {
			t.Fatalf("%s: never-observed components must not synthesize cards: %+v", dbPath, snap.Backends)
		}
		for _, e := range snap.DataSources {
			switch e.Source {
			case "components", "backends_probe", "leases", "sessions", "events", "session_registry":
				if e.Status != DataSourceStatusNoData || e.Observed {
					t.Errorf("%s: source %s status=%q observed=%v err=%v", dbPath, e.Source, e.Status, e.Observed, e.Error)
				}
			}
		}
		if snap.Sched != nil && snap.Sched.LeasesStatus != DataSourceStatusNoData {
			t.Errorf("%s: leases status=%q want no_data", dbPath, snap.Sched.LeasesStatus)
		}
	}
}

func TestUnifiedSessionEventKindKeepsCanonicalCase(t *testing.T) {
	rows := []bridgedb.Event{
		{Kind: "session.start", SessionID: "s1", PayloadJSON: `{"id":"s1","kind":"start","ts":10}`},
		{Kind: "session.end", SessionID: "s1", PayloadJSON: `{"id":"s1","kind":"end","ts":20}`},
	}
	events := make([]sessionlog.Event, 0, len(rows))
	for _, row := range rows {
		ev, ok := sessionEventFromRow(row)
		if !ok {
			t.Fatalf("row %q not accepted", row.Kind)
		}
		events = append(events, ev)
	}
	if events[1].Kind != sessionlog.KindEnd {
		t.Fatalf("kind=%q want %q", events[1].Kind, sessionlog.KindEnd)
	}
	reg := buildSessionRegistry(events, time.Unix(30, 0), nil)
	if reg.Live != 0 {
		t.Fatalf("ended session counted live: %+v", reg)
	}
}

func TestSessionEventFromRowKeepsPayloadSIDForTraceMerge(t *testing.T) {
	trace := "tr-shim-1"
	logicalSID := "sid-colab-1"
	payload := func(e sessionlog.Event) string {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	rows := []bridgedb.Event{
		// shim START：payload 无 sid，行 SessionID 只是事件 ID。
		{Kind: "session.start", SessionID: "colab-s1", Trace: trace,
			PayloadJSON: payload(sessionlog.Event{TS: 10, ID: "colab-s1", Kind: sessionlog.KindStart, Trace: trace})},
		// ACP CONNECT：同一 trace，带逻辑会话 SID。
		{Kind: "session.connect", SessionID: "acp-colab-s1", Trace: trace, Backend: "colab-a",
			PayloadJSON: payload(sessionlog.Event{TS: 11, ID: "acp-colab-s1", Kind: sessionlog.KindConnect, Backend: "colab-a", SID: logicalSID, Trace: trace})},
		// 异构事件没有 sessionlog payload：行级 SID 仍要兜底。
		{Kind: "session.heartbeat", SessionID: "row-only-sid", PayloadJSON: `{"foo":"bar"}`},
	}
	events := make([]sessionlog.Event, 0, len(rows))
	for i, row := range rows {
		ev, ok := sessionEventFromRow(row)
		if !ok {
			t.Fatalf("row %d (%s) not accepted", i, row.Kind)
		}
		events = append(events, ev)
	}
	if events[0].SID != "" {
		t.Fatalf("shim START SID 不得用行 SessionID 回填: %+v", events[0])
	}
	if events[2].SID != "row-only-sid" {
		t.Fatalf("异构事件应保留行级 SID 兜底: %+v", events[2])
	}
	reg := buildSessionRegistry(events[:2], time.Unix(30, 0), nil)
	if reg.Live != 1 || reg.LiveByPool[OverviewPoolColab] != 1 || reg.LiveByPool[OverviewPoolLocal] != 0 {
		t.Fatalf("同 trace 的 shim START 与 ACP CONNECT 应归并为 1 条 colab 会话: %+v", reg)
	}
}

func TestSetDomainWatermarkShowsActualRowsOnMismatch(t *testing.T) {
	var d unifiedDomainObs
	// 共享表还有原生写入方：读侧实际 3 行，而采集水位仍记录快照时的 2 行。
	setDomainWatermark(&d, bridgedb.SourceObservation{
		Source: "components", Revision: 2, ObservedAtMS: 1000, RowCount: 2,
	}, 3)
	if !d.observed || d.updatedAt != 1 || d.revision != 2 {
		t.Fatalf("watermark not applied: %+v", d)
	}
	if d.detail != "rows=3 obs_rows=2" {
		t.Fatalf("detail=%q want rows=3 obs_rows=2", d.detail)
	}
	// 一致时保持原来的单一 rows= 口径。
	var same unifiedDomainObs
	setDomainWatermark(&same, bridgedb.SourceObservation{
		Source: "components", Revision: 1, ObservedAtMS: 2000, RowCount: 3,
	}, 3)
	if same.detail != "rows=3" {
		t.Fatalf("detail=%q want rows=3", same.detail)
	}
}

func TestUnifiedDashCutoverReadsPassivelyWithoutLegacyOptIn(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	writeDBReadShadowFixture(t, dbPath, time.Now().UnixMilli(), true)
	markerPath := filepath.Join(dir, "dash-db-read-applied.json")
	if err := syncDBReadAppliedMarker(markerPath, true, "enabled", time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Setenv(DashDBReadEnableEnv, "")
	t.Setenv(DashDBReadDisabledEnv, "")
	t.Setenv(bridgedb.ReadEnv, "")
	cfg := Config{
		History: 5, BridgeDBPath: dbPath, DashDBReadEnable: true,
		DBReadMarkerPath:  markerPath,
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	col := New(loadRouter(t, ""), cfg)

	src := col.loadUnifiedDashSources(ctx)
	if !src.active || !src.components.enabled {
		t.Fatalf("cutover did not enable the components read: %+v", src)
	}
	if src.components.err != nil {
		t.Fatalf("passive cutover read failed: %v", src.components.err)
	}
	if len(src.backends) != 4 {
		t.Fatalf("passive cutover backends=%d want 4", len(src.backends))
	}

	// The rollback escape wins even with the applied marker present.
	t.Setenv(DashDBReadDisabledEnv, "1")
	if col.unifiedEnabled("components") {
		t.Fatal("rollback did not disable the components read")
	}
}
