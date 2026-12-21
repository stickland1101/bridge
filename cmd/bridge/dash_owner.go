package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/tasklog"
)

const (
	dashOwnerSwitchEnv   = "BRIDGE_DASH_OWNER"
	dashOwnerIntervalEnv = "BRIDGE_DASH_OWNER_INTERVAL"
)

// defaultUnifiedDBPath keeps the embedded owner aligned with dash's own
// collect-dash target: explicit -bridge-db when supplied, otherwise the same
// HOME/BRIDGE_DB-derived unified default path.
func defaultUnifiedDBPath() string {
	return bridgedb.DefaultPath()
}

type embeddedDashOwnerConfig struct {
	db       string
	interval time.Duration
	flags    reconcilerOwnerFlags
}

func parseDashOwnerEnabled() (enabled bool, raw string, err error) {
	raw = strings.TrimSpace(os.Getenv(dashOwnerSwitchEnv))
	if raw == "" {
		return true, "", nil
	}
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on", "enable", "enabled":
		return true, raw, nil
	case "0", "false", "no", "off", "disable", "disabled":
		return false, raw, nil
	default:
		return false, raw, fmt.Errorf("%s=%q is invalid (want on/off)", dashOwnerSwitchEnv, raw)
	}
}

func parseDashOwnerInterval() (time.Duration, error) {
	for _, key := range []string{dashOwnerIntervalEnv, "BRIDGE_RECONCILER_INTERVAL"} {
		v := strings.TrimSpace(os.Getenv(key))
		if v == "" {
			continue
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("%s=%q is invalid (want positive duration)", key, v)
		}
		return d, nil
	}
	return lanelledger.DefaultReconcileInterval, nil
}

func newEmbeddedDashOwnerConfig(bridgeDBFlag string) (embeddedDashOwnerConfig, error) {
	db := strings.TrimSpace(bridgeDBFlag)
	if db == "" {
		db = defaultUnifiedDBPath()
	}
	abs, err := filepath.Abs(db)
	if err != nil {
		return embeddedDashOwnerConfig{}, fmt.Errorf("resolve owner db path: %w", err)
	}
	interval, err := parseDashOwnerInterval()
	if err != nil {
		return embeddedDashOwnerConfig{}, err
	}
	return embeddedDashOwnerConfig{
		db:       abs,
		interval: interval,
		flags: reconcilerOwnerFlags{
			db:             abs,
			transcriptRoot: lanelledger.DefaultTranscriptRoot(),
			inboxRoot:      lanelledger.DefaultInboxRoot(),
			dispatchLedger: dispatch.DefaultLedgerPath(),
			tasks:          tasklog.DefaultPath(),
			codegDB:        lanelledger.DefaultCodegDBPath(),
			legacyDB:       lanequeue.DefaultPath(),
			plan:           defaultPlanPath(),
		},
	}, nil
}

// embeddedDashOwner is the reconciler-owner/reconciler/dynconc subsystem
// embedded in the resident dash process. The first tick runs on the startup
// path (errors are returned so dash fails visibly), subsequent ticks run on a
// ticker, and cancellation releases the leader lock.
type embeddedDashOwner struct {
	cfg    embeddedDashOwnerConfig
	logger *log.Logger
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// startEmbeddedDashOwner starts the embedded owner loop. It is default-on and
// killable via BRIDGE_DASH_OWNER=off. A second container sharing the state
// volume observes the leader lock and stays follower instead of double-writing.
func startEmbeddedDashOwner(parent context.Context, bridgeDBFlag string) (*embeddedDashOwner, error) {
	logger := log.New(os.Stderr, "dash-owner ", log.LstdFlags)
	enabled, raw, err := parseDashOwnerEnabled()
	if err != nil {
		return nil, err
	}
	if !enabled {
		logger.Printf("disabled by %s=%s; embedded reconciler-owner will not start", dashOwnerSwitchEnv, raw)
		return nil, nil
	}
	cfg, err := newEmbeddedDashOwnerConfig(bridgeDBFlag)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	h := &embeddedDashOwner{
		cfg: cfg, logger: logger, ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}

	lock, err := tryAcquireOwnerLeader(cfg.db, "dash-embedded-owner")
	if errors.Is(err, errOwnerLeaderBusy) {
		logger.Printf("follower: leader lock busy at %s.owner-leader.lock; another owner is active, waiting", cfg.db)
		go h.run(false, nil)
		return h, nil
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("acquire owner leader lock: %w", err)
	}
	// Startup path: prove the owner can actually tick before dash starts
	// serving. Failure is visible and non-zero instead of a silent 0-row DB.
	if err := h.runInitialTick(lock); err != nil {
		_ = lock.Close()
		cancel()
		return nil, err
	}
	go h.run(true, lock)
	return h, nil
}

func (h *embeddedDashOwner) runInitialTick(lock *ownerLeaderLock) error {
	if lock == nil {
		return fmt.Errorf("owner leader lock is nil")
	}
	sum, err := runReconcilerOwnerTick(h.ctx, h.cfg.flags)
	if err != nil {
		h.logger.Printf("startup tick failed: db=%s err=%v", h.cfg.db, err)
		return fmt.Errorf("embedded reconciler-owner startup tick: %w", err)
	}
	logEmbeddedOwnerTick(h.logger, sum)
	return nil
}

func logEmbeddedOwnerTick(logger *log.Logger, sum ownerTickSummary) {
	logger.Printf("reconciler-owner embedded shadow tick: db=%s lanes=%d lane_events=%d tick=%s desired=%d clamped=%d errors=%d mode=shadow",
		sum.DB, sum.Lanes, sum.LaneEvents, sum.TickID, sum.Desired, sum.Clamped, sum.Errors)
}

func (h *embeddedDashOwner) run(alreadyInitial bool, lock *ownerLeaderLock) {
	finish := func() {
		if lock != nil {
			_ = lock.Close()
			lock = nil
		}
		close(h.done)
	}
	defer finish()
	for {
		if lock == nil {
			// Follower: re-check the leadership lock without touching the DB.
			timer := time.NewTimer(time.Second)
			select {
			case <-h.ctx.Done():
				timer.Stop()
				h.logger.Printf("stopped (follower); leader lock not held")
				return
			case <-timer.C:
			}
			acquired, err := tryAcquireOwnerLeader(h.cfg.db, "dash-embedded-owner")
			if errors.Is(err, errOwnerLeaderBusy) {
				continue
			}
			if err != nil {
				h.logger.Printf("follower acquire error: %v", err)
				continue
			}
			lock = acquired
			h.logger.Printf("leader acquired: db=%s; starting embedded reconciler-owner", h.cfg.db)
			if err := h.runInitialTick(lock); err != nil {
				_ = lock.Close()
				lock = nil
				continue
			}
			alreadyInitial = true
		}
		if !alreadyInitial {
			if err := h.runInitialTick(lock); err != nil {
				_ = lock.Close()
				lock = nil
				alreadyInitial = false
				continue
			}
			alreadyInitial = true
		}
		ticker := time.NewTicker(h.cfg.interval)
		for {
			select {
			case <-h.ctx.Done():
				ticker.Stop()
				h.logger.Printf("stopped gracefully: db=%s releasing leader lock", h.cfg.db)
				return
			case <-ticker.C:
				sum, err := runReconcilerOwnerTick(h.ctx, h.cfg.flags)
				if err != nil {
					if h.ctx.Err() != nil {
						ticker.Stop()
						return
					}
					h.logger.Printf("tick error: db=%s err=%v", h.cfg.db, err)
					continue
				}
				logEmbeddedOwnerTick(h.logger, sum)
			}
		}
	}
}

// Stop cancels the embedded owner loop. Wait should be called to observe the
// graceful stop/release log before process exit.
func (h *embeddedDashOwner) Stop() {
	if h == nil {
		return
	}
	h.once.Do(func() { h.cancel() })
}

func (h *embeddedDashOwner) Wait(timeout time.Duration) bool {
	if h == nil {
		return true
	}
	if timeout <= 0 {
		<-h.done
		return true
	}
	select {
	case <-h.done:
		return true
	case <-time.After(timeout):
		return false
	}
}
