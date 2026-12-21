package infra2accept_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/telemetry"
)

func TestINFRA2TelemetryEntry(t *testing.T) {
	now := time.Unix(1700000000, 0)
	missing := telemetry.Missing("exec-a")
	if missing.Source != telemetry.SourceMissing {
		t.Fatalf("missing source = %q, want %q", missing.Source, telemetry.SourceMissing)
	}
	mv := telemetry.Evaluate(missing, now, telemetry.DefaultStaleAfter)
	if mv.Source != telemetry.SourceMissing || !mv.Stale {
		t.Fatalf("missing view = %+v, want source=missing stale=true", mv)
	}
	measured := telemetry.NewMeasured("exec-b", now.UnixMilli(), 4096, true, 2048, true, 0, true, 0, true)
	v := telemetry.Evaluate(measured, now, telemetry.DefaultStaleAfter)
	if v.Source != telemetry.SourceMeasured || v.Stale {
		t.Fatalf("measured view = %+v, want fresh measured", v)
	}
	if v.MemTotalMB == nil || *v.MemTotalMB != 4096 || v.MemAvailMB == nil || *v.MemAvailMB != 2048 {
		t.Fatalf("measured memory lost: %+v", v)
	}
	if v.Load1 == nil || *v.Load1 != 0 || v.ACPSessions == nil || *v.ACPSessions != 0 {
		t.Fatalf("real zero coerced to unknown: %+v", v)
	}
}

func TestINFRA2LedgerEmptyDBAndMissingEmptyState(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	l, err := lanelledger.Open(ctx, lanelledger.Options{Path: path})
	if err != nil {
		t.Fatalf("open empty DB: %v", err)
	}
	defer l.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("empty DB was not auto-created at %s: %v", path, err)
	}
	snap, err := l.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot empty DB: %v", err)
	}
	if !snap.Empty {
		t.Fatalf("empty DB snapshot Empty=false: %+v", snap)
	}
	if snap.Lanes == nil || len(snap.Lanes) != 0 {
		t.Fatalf("empty DB lanes = %#v, want empty non-nil slice", snap.Lanes)
	}
	missingPath := filepath.Join(dir, "missing.db")
	_, err = lanelledger.Open(ctx, lanelledger.Options{Path: missingPath, ReadOnly: true})
	if !errors.Is(err, lanelledger.ErrNoDB) {
		t.Fatalf("read-only missing DB err = %v, want ErrNoDB", err)
	}
	if _, statErr := os.Stat(missingPath); !os.IsNotExist(statErr) {
		t.Fatalf("read-only missing DB created file: %v", statErr)
	}
}
