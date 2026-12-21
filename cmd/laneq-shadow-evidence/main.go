package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/laneqshadow"
)

func main() {
	dir := flag.String("dir", "", "isolated temp directory (must be under os.TempDir; empty creates and removes one)")
	minBackup := flag.Int("min-backup", laneqshadow.DefaultMinBackup, "ready standby tickets to leave queued")
	refillDelay := flag.Duration("refill-delay", 25*time.Millisecond, "delay between completion request and refill trigger")
	keep := flag.Bool("keep", false, "keep auto-created temp directory")
	jsonOut := flag.Bool("json", false, "print result JSON")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "用法: laneq-shadow-evidence [-dir DIR] [-min-backup 6] [-refill-delay 25ms] [-keep] [-json]")
		os.Exit(2)
	}
	if *dir == "" {
		d, err := os.MkdirTemp("", "laneq-shadow-evidence.")
		if err != nil {
			fmt.Fprintf(os.Stderr, "laneq-shadow-evidence: %v\n", err)
			os.Exit(1)
		}
		*dir = d
		if !*keep {
			defer os.RemoveAll(d)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := laneqshadow.Run(ctx, laneqshadow.Options{
		Dir:         *dir,
		MinBackup:   *minBackup,
		RefillDelay: *refillDelay,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "laneq-shadow-evidence: %v\n", err)
		os.Exit(1)
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}
	fmt.Printf("SHADOW_EVIDENCE_OK dir=%s\n", res.Dir)
	fmt.Printf("paths queue=%s dispatch_ledger=%s sink_ledger=%s\n", res.QueuePath, res.DispatchLedgerPath, res.SinkLedgerPath)
	fmt.Printf("tickets ready_standby=%d queued_standby=%d dispatched=%d min_backup=%d\n", res.ReadyStandby, res.QueuedStandby, res.Dispatched, res.MinBackup)
	fmt.Printf("pause pause_ticks_blocked=%d pause_rolled_back=%t\n", res.PauseTicksBlocked, res.PauseRolledBack)
	fmt.Printf("refill triggered=%t latency_ms=%d\n", res.RefillTriggered, res.RefillLatencyMS)
	fmt.Printf("dispatch_ledger lines=%d open_started=%d duplicate_claims_blocked=%d\n", res.LedgerLines, res.LedgerOpenStarted, res.DuplicateClaimsBlocked)
	fmt.Printf("sink records=%d shadow_ok=%d duplicate_posts=%d duplicate_records=%d\n", res.ShadowRecords, res.ShadowOK, res.DuplicateSinkPosts, res.DuplicateSinkRecords)
}
