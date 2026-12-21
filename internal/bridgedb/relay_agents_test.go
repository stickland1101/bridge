package bridgedb

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestRelaySnapshotMaterializesAgentsAndRetention(t *testing.T) {
	ctx := context.Background()
	base := time.UnixMilli(1_800_000_000_000)
	now := base
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "relay.db"), NoRegister: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	in := RelaySnapshot{ObservedAtMS: now.UnixMilli(), Groups: []ObservedRelayGroup{{
		Port: 18881, Enabled: true, Agents: 3,
		Members: []string{"colab-a", "local-a"}, Backends: []string{"colab-1"},
	}}}
	if _, err := st.PublishRelaySnapshot(ctx, in); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListRelayAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("relay agents=%d want 3: %+v", len(rows), rows)
	}
	if rows[0].Pool == "" {
		t.Fatalf("missing pool metadata: %+v", rows)
	}
	// Heartbeat refresh advances last_seen_at on the same shape.
	now = base.Add(30 * time.Second)
	in.ObservedAtMS = now.UnixMilli()
	if _, err := st.PublishRelaySnapshot(ctx, in); err != nil {
		t.Fatal(err)
	}
	rows2, err := st.ListRelayAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows2) != 3 || rows2[0].LastSeenAt != now.UnixMilli() {
		t.Fatalf("heartbeat did not refresh last_seen_at: %+v", rows2)
	}
	// Explicit retention prune removes expired rows only after the horizon.
	now = base.Add(10 * time.Minute)
	dry, err := st.PruneRelayAgents(ctx, RelayAgentRetentionPolicy{DryRun: true})
	if err != nil || dry.Matched != 3 || dry.Deleted != 3 || dry.Remaining != 3 {
		t.Fatalf("dry prune=%+v err=%v", dry, err)
	}
	res, err := st.PruneRelayAgents(ctx, RelayAgentRetentionPolicy{})
	if err != nil || res.Deleted != 3 || res.Remaining != 0 {
		t.Fatalf("prune=%+v err=%v", res, err)
	}
}
