package keepersnap

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/lanelledger"
)

// TestCollectSpawnCanaryOptIn pins the keeper wiring: off by default (passive
// snapshot stays zero-write), on when configured, and missing/old DB is
// explicit UNKNOWN rather than a fabricated pass.
func TestCollectSpawnCanaryOptIn(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "bridge.db")
	ctx := context.Background()
	l, err := lanelledger.Open(ctx, lanelledger.Options{Path: dbPath, Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := l.Register(ctx, lanelledger.RegisterInput{
			LaneID: "lane-" + string(rune('a'+i)), State: lanelledger.StateSettled,
			ExternalID: "ext-" + string(rune('a'+i)), DispatchedAt: int64(100 + i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	mem := filepath.Join(root, "meminfo")
	if err := os.WriteFile(mem, []byte("MemAvailable: 1024 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		DiskPath: root, MeminfoPath: mem, StateDir: root,
		InboxPath: filepath.Join(root, "lane-inbox"), BridgeDBPath: dbPath,
		SpawnCanaryEnabled: true,
	}
	snap := Collect(cfg)
	if snap.SpawnCanary == nil || snap.SpawnCanary.Verdict != lanelledger.SpawnCanaryVerdictPass ||
		snap.SpawnCanary.Streak != 20 {
		t.Fatalf("enabled spawn canary: %+v", snap.SpawnCanary)
	}

	cfg.SpawnCanaryEnabled = false
	if snap := Collect(cfg); snap.SpawnCanary != nil {
		t.Fatalf("disabled spawn canary must stay absent, got %+v", snap.SpawnCanary)
	}

	cfg.SpawnCanaryEnabled = true
	cfg.BridgeDBPath = filepath.Join(root, "absent.db")
	snap = Collect(cfg)
	if snap.SpawnCanary == nil || snap.SpawnCanary.Verdict != lanelledger.SpawnCanaryVerdictUnknown {
		t.Fatalf("missing DB must be UNKNOWN: %+v", snap.SpawnCanary)
	}
}
