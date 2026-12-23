package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/channelhealth"
)

// cmdChannelHealthTicker is the probe ticker writer: it persists each ProbeAll
// pass into the unified DB for keeper shadow consumption. It never dispatches
// tasks or changes channel/queue state beyond the existing breaker state file.
func cmdChannelHealthTicker(args []string) {
	fs := flag.NewFlagSet("channel-health ticker", flag.ContinueOnError)
	configPath := fs.String("config", "", "channel-health config JSON")
	statePath := fs.String("state", "", "state file path override")
	dbPath := fs.String("db", "", "unified DB path (default bridge.db)")
	inboxRoot := fs.String("inbox-root", "", "inbox root override (state transitions)")
	laneID := fs.String("lane-id", "", "lane id override (state transitions)")
	timeout := fs.Duration("timeout", 0, "per-request probe timeout override")
	interval := fs.Duration("interval", time.Minute, "wait between probe ticks")
	ticks := fs.Int("ticks", 0, "stop after N ticks (0=until signal)")
	tickID := fs.String("tick-id", "", "base tick id (suffixed per tick)")
	branch := fs.String("branch", "", "branch recorded in transition events")
	commit := fs.String("commit", "", "commit recorded in transition events")
	trace := fs.String("trace", "", "trace id recorded in transition events")
	jsonOut := fs.Bool("json", false, "output ticks as JSON")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	cfg := channelHealthLoad(*jsonOut, channelHealthConfigPath(*configPath))
	if strings.TrimSpace(*statePath) != "" {
		cfg.StatePath = strings.TrimSpace(*statePath)
	}
	if strings.TrimSpace(*inboxRoot) != "" {
		cfg.InboxRoot = strings.TrimSpace(*inboxRoot)
	}
	if strings.TrimSpace(*laneID) != "" {
		cfg.LaneID = strings.TrimSpace(*laneID)
	}
	path := strings.TrimSpace(*dbPath)
	if path == "" {
		path = bridgedb.DefaultPath()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path:              path,
		Role:              "channel-health-ticker",
		WriterLockTimeout: 5 * time.Second,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "channel-health ticker: open db: %v\n", err)
		os.Exit(1)
	}
	defer store.Close()
	got, err := channelhealth.RunProbeTicker(ctx, cfg, cfg.EffectiveStatePath(), store, channelhealth.TickerOptions{
		Interval: *interval,
		Ticks:    *ticks,
		TickID:   *tickID,
		Probe: channelhealth.ProbeOptions{
			Timeout:   *timeout,
			InboxRoot: cfg.InboxRoot,
			LaneID:    cfg.LaneID,
			Branch:    *branch,
			Commit:    *commit,
			Trace:     *trace,
		},
	})
	if *jsonOut {
		writeChannelHealthJSON(os.Stdout, got)
	} else {
		for _, tick := range got {
			fmt.Printf("tick=%s finished_at_ms=%d mode=%s results=%d decisions=%d\n",
				tick.TickID, tick.FinishedAtMS, tick.Mode, len(tick.Results), len(tick.Decisions))
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
