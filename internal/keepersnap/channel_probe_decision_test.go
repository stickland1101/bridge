package keepersnap

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// Fail-first fixture: keeper consumes the persisted decision log read-only.
func TestCollectChannelProbeDecisionLog(t *testing.T) {
	root := t.TempDir()
	memPath := filepath.Join(root, "meminfo")
	writeTestFile(t, memPath, []byte("MemTotal: 4096000 kB\nMemAvailable: 1572864 kB\n"), 0o600)
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000500, 0)
	dbPath := filepath.Join(root, "bridge.db")
	store, err := bridgedb.Open(context.Background(), bridgedb.Options{Path: dbPath, Role: "test", NoRegister: true})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	summary := bridgedb.MarshalChannelProbeSummary(nil, nil, []bridgedb.ChannelProbeDecision{
		{Class: "p0", Action: "dispatch", Channel: "subq", ChannelState: "closed", Reason: "primary_ok", Chain: []string{"subq"}},
		{Class: "normal", Action: "dispatch", Channel: "subq", ChannelState: "closed", Reason: "primary_ok", Chain: []string{"subq"}},
		{Class: "volume", Action: "no_dispatch", Reason: "all_unavailable", Alert: true, Chain: []string{"subq"}},
	})
	err = store.RecordChannelProbeTick(context.Background(), bridgedb.ChannelProbeTick{
		TickID:       "tick-decision-1",
		StartedAtMS:  now.Add(-20 * time.Second).UnixMilli(),
		FinishedAtMS: now.Add(-10 * time.Second).UnixMilli(),
		Mode:         "shadow",
		SummaryJSON:  summary,
		Results: []bridgedb.ChannelProbeResult{
			{Channel: "subq", State: "closed", Classification: "ok", ObservedPass: true, Quota: 1},
		},
	})
	if err != nil {
		_ = store.Close()
		t.Fatalf("record tick: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	snap := Collect(Config{
		DiskPath:        root,
		MeminfoPath:     memPath,
		StateDir:        state,
		TranscriptsPath: filepath.Join(root, "transcripts"),
		InboxPath:       filepath.Join(root, "inbox"),
		BridgeDBPath:    dbPath,
		Now:             func() time.Time { return now },
	})
	if snap.ChannelProbe.Status != bridgedb.ChannelProbeStatusOK {
		t.Fatalf("channel_probe status = %+v", snap.ChannelProbe)
	}
	if len(snap.ChannelProbe.Decisions) != 3 {
		t.Fatalf("keeper decisions = %+v, want 3", snap.ChannelProbe.Decisions)
	}
	if snap.ChannelProbe.Decisions[0].Class != "p0" || snap.ChannelProbe.Decisions[2].Action != "no_dispatch" {
		t.Fatalf("keeper decision rows = %+v", snap.ChannelProbe.Decisions)
	}
}
