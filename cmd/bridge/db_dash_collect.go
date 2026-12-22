package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dashcollect"
)

type dashCollectCLIOptions struct {
	dbPath            string
	socket            string
	backendsPath      string
	leasesPath        string
	colabLease        string
	kaggleLease       string
	modelScopeLease   string
	modelScopeAILease string
	sessionsPath      string
	relayStatusPath   string
	branchRepo        string
	interval          time.Duration
	once              bool
	jsonOut           bool
	lockTimeout       time.Duration
}

// dbCollectDash runs the DB collection layer: one shot with -once, otherwise
// a foreground loop that refreshes the four dash domains until interrupted.
func dbCollectDash(o dashCollectCLIOptions) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(bridgedb.ModeEnv)), "service") && strings.TrimSpace(o.socket) == "" {
		fmt.Fprintln(os.Stderr, "bridge db collect-dash: BRIDGE_DB_MODE=service 需要 -socket/BRIDGE_DB_SOCKET")
		os.Exit(2)
	}
	opts := dashcollect.Options{
		DBPath:                o.dbPath,
		Socket:                o.socket,
		BackendsPath:          o.backendsPath,
		LeasesPath:            o.leasesPath,
		ColabLeasePath:        o.colabLease,
		KaggleLeasePath:       o.kaggleLease,
		ModelScopeLeasePath:   o.modelScopeLease,
		ModelScopeAILeasePath: o.modelScopeAILease,
		SessionsPath:          o.sessionsPath,
		RelayStatusPath:       o.relayStatusPath,
		BranchRepo:            o.branchRepo,
		LockTimeout:           o.lockTimeout,
	}
	if o.once {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, err := dashcollect.CollectOnce(ctx, opts)
		if err != nil {
			dbImportErr("collect-dash", err, o.jsonOut)
		}
		if o.jsonOut {
			writeJSON(os.Stdout, res)
			if !res.OK {
				os.Exit(1)
			}
			return
		}
		fmt.Printf("%s\n", res.Summary())
		if !res.OK {
			os.Exit(1)
		}
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	logger := log.New(os.Stderr, "", log.LstdFlags)
	if err := dashcollect.Run(ctx, opts, o.interval, logger.Printf); err != nil {
		fmt.Fprintf(os.Stderr, "bridge db collect-dash: %v\n", err)
		os.Exit(1)
	}
}
