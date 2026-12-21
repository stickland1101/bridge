package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

// laneqHealthState is a secret-free liveness snapshot for `laneq serve`.
// Docker/systemd health checks hit GET /healthz on loopback; the payload
// exposes only loop health/counts/pause state, never ticket data, paths,
// dispatch tokens or tick error strings.
type laneqHealthState struct {
	started  time.Time
	interval time.Duration
	role     string
	pid      int
	nowFn    func() time.Time

	loopStarted       atomic.Bool
	ticks             atomic.Int64
	lastTickMS        atomic.Int64
	lastOKMS          atomic.Int64
	consecutiveErrors atomic.Int64
	totalErrors       atomic.Int64
	paused            atomic.Bool
}

func newLaneqHealthState(interval time.Duration) *laneqHealthState {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	return &laneqHealthState{
		started:  time.Now(),
		interval: interval,
		role:     "laneq-serve",
		pid:      os.Getpid(),
		nowFn:    time.Now,
	}
}

func (h *laneqHealthState) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *laneqHealthState) MarkLoopStarted() { h.loopStarted.Store(true) }

func (h *laneqHealthState) SetPaused(paused bool) { h.paused.Store(paused) }

func (h *laneqHealthState) Observe(res lanequeue.TickResult, err error) {
	now := h.now()
	h.ticks.Add(1)
	h.lastTickMS.Store(now.UnixMilli())
	if err != nil {
		h.totalErrors.Add(1)
		h.consecutiveErrors.Add(1)
		return
	}
	h.lastOKMS.Store(now.UnixMilli())
	h.consecutiveErrors.Store(0)
	h.paused.Store(res.Paused)
}

func (h *laneqHealthState) staleAfter() time.Duration {
	d := 10 * h.interval
	if d < 5*time.Minute {
		d = 5 * time.Minute
	}
	if d < 0 {
		return 5 * time.Minute
	}
	return d
}

func (h *laneqHealthState) healthyAt(now time.Time) bool {
	if !h.loopStarted.Load() {
		return false
	}
	ticks := h.ticks.Load()
	if ticks == 0 {
		return now.Sub(h.started) <= h.staleAfter()
	}
	return now.Sub(time.UnixMilli(h.lastTickMS.Load())) <= h.staleAfter()
}

func (h *laneqHealthState) snapshot() (map[string]any, bool) {
	now := h.now()
	ok := h.healthyAt(now)
	started := h.started
	uptime := now.Sub(started).Milliseconds()
	if uptime < 0 {
		uptime = 0
	}
	consecutive := h.consecutiveErrors.Load()
	payload := map[string]any{
		"ok":                 ok,
		"role":               h.role,
		"pid":                h.pid,
		"loop_started":       h.loopStarted.Load(),
		"started_ms":         started.UnixMilli(),
		"uptime_ms":          uptime,
		"interval_ms":        h.interval.Milliseconds(),
		"ticks":              h.ticks.Load(),
		"last_tick_ms":       h.lastTickMS.Load(),
		"last_ok_ms":         h.lastOKMS.Load(),
		"consecutive_errors": consecutive,
		"total_errors":       h.totalErrors.Load(),
		"degraded":           consecutive > 0,
		"paused":             h.paused.Load(),
	}
	return payload, ok
}

// Handler returns the loopback-only health handler. Only GET /healthz is
// served; HTTP 503 reports a tripped liveness window (process may be alive
// but its dispatch loop is not completing ticks).
func (h *laneqHealthState) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		payload, ok := h.snapshot()
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusOK)
		}
		_ = json.NewEncoder(w).Encode(payload)
	})
	return mux
}

func validateLaneqHealthListen(addr string) error {
	addr = strings.TrimSpace(addr)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid -health-listen %q: %v", addr, err)
	}
	if host == "" {
		return fmt.Errorf("-health-listen must be loopback (127.0.0.1/[::1]/localhost), got %q", host)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p <= 0 || p > 65535 {
		return fmt.Errorf("-health-listen port must be 1-65535, got %q", port)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("-health-listen must be loopback (127.0.0.1/[::1]/localhost), got %q", host)
	}
	return nil
}

// attachLaneqHealth binds the resident health listener and wires tick
// observation into engine. The caller owns the returned stop func.
func attachLaneqHealth(listen string, interval time.Duration, store *lanequeue.Store, engine *lanequeue.Engine, quiet bool, logf func(string, ...any)) (func(), error) {
	if err := validateLaneqHealthListen(listen); err != nil {
		return nil, err
	}
	state := newLaneqHealthState(interval)
	if store != nil {
		pause, err := store.Paused(context.Background())
		if err != nil {
			return nil, fmt.Errorf("read initial pause state: %w", err)
		}
		state.SetPaused(pause.Paused)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{
		Addr:              listen,
		Handler:           state.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	if engine != nil {
		prev := engine.OnTick
		engine.OnTick = func(res lanequeue.TickResult, err error) {
			state.Observe(res, err)
			if prev != nil {
				prev(res, err)
			}
		}
	}
	if !quiet {
		fmt.Fprintf(os.Stderr, "%s laneq: health=%s\n", time.Now().UTC().Format(time.RFC3339), ln.Addr().String())
	}
	state.MarkLoopStarted()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && logf != nil {
			logf("health server error: %v", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
	}, nil
}
