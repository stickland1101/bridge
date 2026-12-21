package laneqshadow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/laneqsink"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

func TestRunProducesIsolatedShadowEvidence(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := Run(ctx, Options{Dir: dir, MinBackup: 6, RefillDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Dir != dir || res.QueuePath != filepath.Join(dir, "queue.db") ||
		res.DispatchLedgerPath != filepath.Join(dir, "dispatches.jsonl") ||
		res.SinkLedgerPath != filepath.Join(dir, "sink.jsonl") {
		t.Fatalf("unexpected result paths: %+v", res)
	}
	if !res.PauseRolledBack || res.PauseTicksBlocked != 1 {
		t.Fatalf("pause rollback evidence invalid: %+v", res)
	}
	if !res.RefillTriggered || res.RefillLatencyMS < 0 || res.RefillLatencyMS > 60_000 {
		t.Fatalf("refill evidence invalid: %+v", res)
	}
	if res.ReadyStandby != 6 || res.QueuedStandby < 6 || res.Dispatched != 2 {
		t.Fatalf("ticket counts invalid: %+v", res)
	}
	if res.DuplicateClaimsBlocked != 1 || res.DuplicateSinkPosts != 1 || res.DuplicateSinkRecords != 0 {
		t.Fatalf("duplicate suppression evidence invalid: %+v", res)
	}
	if res.ShadowRecords != 2 || res.ShadowOK != 2 || res.LedgerOpenStarted != 1 {
		t.Fatalf("ledger/sink evidence invalid: %+v", res)
	}

	q, err := lanequeue.ReadStatus(ctx, res.QueuePath)
	if err != nil {
		t.Fatalf("queue status: %v", err)
	}
	if q.Status != "ok" || q.Pause.Paused || q.Refill.Pending || q.Stats.Queued < 6 {
		t.Fatalf("queue status invalid: %+v", q)
	}
	if q.Refill.RequestedAtMS <= 0 || q.Refill.LastRefillAtMS < q.Refill.RequestedAtMS {
		t.Fatalf("queue refill timestamps invalid: %+v", q.Refill)
	}
	l, err := dispatch.ReadLedgerStatus(res.DispatchLedgerPath)
	if err != nil {
		t.Fatalf("ledger status: %v", err)
	}
	if l.Status != "ok" || l.Violations != 0 || l.Malformed != 0 || l.Started != 2 || l.Accepted != 2 || l.OpenStarted != 1 {
		t.Fatalf("ledger status invalid: %+v", l)
	}
	s, err := laneqsink.ReadStatus(res.SinkLedgerPath)
	if err != nil {
		t.Fatalf("sink status: %v", err)
	}
	if s.Status != "ok" || s.Records != 2 || s.ShadowOK != 2 || s.NonShadow != 0 || s.Malformed != 0 || s.LockAcquired != 2 {
		t.Fatalf("sink status invalid: %+v", s)
	}
}

func TestRunRefusesNonIsolatedDirectories(t *testing.T) {
	outside := filepath.Join(string(filepath.Separator), "work", "laneq-shadow-evidence-not-temp")
	if _, err := Run(context.Background(), Options{Dir: outside}); err == nil || !strings.Contains(err.Error(), "temp root") {
		t.Fatalf("Run outside temp root error = %v, want temp root rejection", err)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("outside dir was touched: %v", err)
	}
	t.Setenv("TMPDIR", "/tmp")
	prod := filepath.Join(string(filepath.Separator), "tmp", "bridge-state", "laneq-shadow-evidence-refused")
	if _, err := Run(context.Background(), Options{Dir: prod}); err == nil || !strings.Contains(err.Error(), "refusing production/shared") {
		t.Fatalf("Run production-prefix error = %v, want refusal", err)
	}
	if _, err := os.Stat(prod); !os.IsNotExist(err) {
		t.Fatalf("production-prefix dir was touched: %v", err)
	}
}
