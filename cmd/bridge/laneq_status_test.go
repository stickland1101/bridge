package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/laneqshadow"
)

func runBridge(t *testing.T, bin string, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "BRIDGE_DB=", "BRIDGE_DB_WRITE=", "BRIDGE_LANE_ALLOW_REAL=")
	out, err := cmd.CombinedOutput()
	return out, err
}

func TestLaneqStatusHelpAndMissingData(t *testing.T) {
	bin := buildBridgeBinary(t)
	helpOut, err := runBridge(t, bin, "laneq", "help")
	if err != nil {
		t.Fatalf("laneq help: %v\n%s", err, helpOut)
	}
	if !strings.Contains(string(helpOut), "status") {
		t.Fatalf("laneq help missing status subcommand:\n%s", helpOut)
	}

	dir := t.TempDir()
	qpath := filepath.Join(dir, "missing-queue.db")
	lpath := filepath.Join(dir, "missing-dispatches.jsonl")
	spath := filepath.Join(dir, "missing-sink.jsonl")
	out, err := runBridge(t, bin, "laneq", "status", "-db", qpath, "-ledger", lpath, "-sink-ledger", spath)
	if err == nil {
		t.Fatalf("status on missing data exited 0:\n%s", out)
	}
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Fatalf("status on missing data error=%v output=\n%s; want exit 1", err, out)
	}
	text := string(out)
	if strings.Contains(text, "未知 laneq 子命令") {
		t.Fatalf("status still unknown subcommand:\n%s", text)
	}
	for _, want := range []string{
		"status: no_data",
		"queue: status=no_data",
		"dispatch_ledger: status=no_data",
		"sink_ledger: status=no_data",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in output:\n%s", want, text)
		}
	}
	for _, p := range []string{qpath, lpath, spath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("status created read-only path %s: %v", p, err)
		}
	}
}

func TestLaneqStatusJSONWithIsolatedShadowEvidence(t *testing.T) {
	bin := buildBridgeBinary(t)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := laneqshadow.Run(ctx, laneqshadow.Options{Dir: dir, MinBackup: 6, RefillDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("shadow evidence: %v", err)
	}
	out, err := runBridge(t, bin, "laneq", "status", "-db", res.QueuePath, "-ledger", res.DispatchLedgerPath, "-sink-ledger", res.SinkLedgerPath, "-json")
	if err != nil {
		t.Fatalf("status -json: %v\n%s", err, out)
	}
	var got laneqStatusOutput
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode status JSON: %v\n%s", err, out)
	}
	if !got.OK || got.Status != "ok" || got.Queue == nil || got.Queue.Status != "ok" ||
		got.Queue.Pause.Paused || got.Queue.Refill.Pending || got.Queue.Stats.Queued < 6 ||
		got.Queue.Refill.RequestedAtMS <= 0 || got.Queue.Refill.LastRefillAtMS < got.Queue.Refill.RequestedAtMS {
		t.Fatalf("queue status unexpected: %+v", got)
	}
	if got.Pause == nil || got.Pause.Paused || got.Refill == nil || got.Refill.Pending {
		t.Fatalf("pause/refill status unexpected: %+v", got)
	}
	if got.Queue == nil || got.Queue.Slot.HardMax != 0 || got.Queue.Slot.Target != 13 ||
		got.Queue.Slot.Min != 8 || got.Queue.Slot.Effective() != 13 || got.Queue.Slot.BelowWatermark() {
		t.Fatalf("slot policy status unexpected: %+v", got.Queue)
	}
	if got.DispatchLedger == nil || got.DispatchLedger.Status != "ok" || got.DispatchLedger.Violations != 0 ||
		got.DispatchLedger.Malformed != 0 || got.DispatchLedger.Started != 2 || got.DispatchLedger.OpenStarted != 1 {
		t.Fatalf("dispatch ledger status unexpected: %+v", got.DispatchLedger)
	}
	if got.SinkLedger == nil || got.SinkLedger.Status != "ok" || got.SinkLedger.Records != 2 ||
		got.SinkLedger.ShadowOK != 2 || got.SinkLedger.NonShadow != 0 || got.SinkLedger.Malformed != 0 {
		t.Fatalf("sink ledger status unexpected: %+v", got.SinkLedger)
	}
}
