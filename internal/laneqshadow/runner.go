// Package laneqshadow produces isolated, synthetic shadow-mode evidence for
// the laneq cutover acceptance gate. It never reads or writes production
// state: every database, ledger, lock, model binding and prompt lives under a
// caller-provided directory below os.TempDir(), and the HTTP sink is bound to
// an ephemeral loopback port and closed before returning.
package laneqshadow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/envsep"
	"github.com/stickland1101/bridge/internal/laneqsink"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

const (
	DefaultMinBackup  = 6
	defaultRefillWait = 25 * time.Millisecond
	syntheticToken    = "synthetic-laneq-shadow-evidence-token-NOT-REAL"
	workingDir        = "/work/bridge"
)

// Options controls one isolated evidence run.
type Options struct {
	Dir         string
	MinBackup   int
	RefillDelay time.Duration
}

// Result summarizes the synthetic evidence produced by Run. Paths are useful
// for passing to `bridge laneq status` and the cutover acceptance script.
type Result struct {
	Dir                    string `json:"dir"`
	QueuePath              string `json:"queue_path"`
	DispatchLedgerPath     string `json:"dispatch_ledger_path"`
	SinkLedgerPath         string `json:"sink_ledger_path"`
	MinBackup              int    `json:"min_backup"`
	ReadyStandby           int    `json:"ready_standby"`
	QueuedStandby          int    `json:"queued_standby"`
	Dispatched             int    `json:"dispatched"`
	PauseTicksBlocked      int    `json:"pause_ticks_blocked"`
	PauseRolledBack        bool   `json:"pause_rolled_back"`
	RefillTriggered        bool   `json:"refill_triggered"`
	RefillLatencyMS        int64  `json:"refill_latency_ms"`
	ShadowRecords          int    `json:"shadow_records"`
	ShadowOK               int    `json:"shadow_ok"`
	LedgerLines            int    `json:"ledger_lines"`
	LedgerOpenStarted      int    `json:"ledger_open_started"`
	DuplicateClaimsBlocked int    `json:"duplicate_claims_blocked"`
	DuplicateSinkPosts     int    `json:"duplicate_sink_posts"`
	DuplicateSinkRecords   int    `json:"duplicate_sink_records"`
}

// Run creates or reuses Options.Dir, writes isolated synthetic state, and
// verifies pause/resume, refill timing, shadow accounting and duplicate
// suppression. It fails closed on any missing invariant.
func Run(ctx context.Context, opts Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	minBackup := opts.MinBackup
	if minBackup <= 0 {
		minBackup = DefaultMinBackup
	}
	delay := opts.RefillDelay
	if delay <= 0 {
		delay = defaultRefillWait
	}
	dir, err := prepareDir(opts.Dir)
	if err != nil {
		return Result{}, err
	}
	res := Result{
		Dir:                dir,
		QueuePath:          filepath.Join(dir, "queue.db"),
		DispatchLedgerPath: filepath.Join(dir, "dispatches.jsonl"),
		SinkLedgerPath:     filepath.Join(dir, "sink.jsonl"),
		MinBackup:          minBackup,
	}

	promptRoot := filepath.Join(dir, "prompts")
	lockRoot := filepath.Join(dir, "locks")
	modelsPath := filepath.Join(dir, "models.json")
	for _, d := range []string{promptRoot, lockRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return res, fmt.Errorf("laneqshadow: create %s: %w", d, err)
		}
	}
	modelsJSON := []byte(`{"bindings":{"SYNTHETIC_MODEL":{"provider":"gptload","model":"synthetic-shadow-evidence-model","thinking":"high","reserve_tokens":1024}}}` + "\n")
	if err := os.WriteFile(modelsPath, modelsJSON, 0o600); err != nil {
		return res, fmt.Errorf("laneqshadow: write models: %w", err)
	}

	store, err := lanequeue.Open(lanequeue.Options{
		Path:       res.QueuePath,
		LedgerPath: res.DispatchLedgerPath,
		EnvPolicy:  envsep.DefaultPolicy(),
		Now:        time.Now,
	})
	if err != nil {
		return res, fmt.Errorf("laneqshadow: open queue: %w", err)
	}
	defer store.Close()

	capacity := &runnerCapacity{free: 1}
	disp := &runnerDispatcher{}
	sinkEndpoint := ""
	engine := &lanequeue.Engine{
		Store:      store,
		Dispatcher: disp,
		Capacity:   capacity,
		MaxBatch:   0,
		Now:        time.Now,
	}

	enqueue := func(dispatchID string, priority int, deps []string) error {
		_, err := store.Enqueue(ctx, lanequeue.EnqueueRequest{
			DispatchID: dispatchID,
			AgentType:  "pi",
			WorkingDir: workingDir,
			Prompt:     "synthetic shadow evidence " + dispatchID,
			Model:      "SYNTHETIC_MODEL",
			Priority:   priority,
			TTL:        6 * time.Hour,
			DependsOn:  deps,
		})
		if err != nil {
			return fmt.Errorf("enqueue %s: %w", dispatchID, err)
		}
		return nil
	}
	if err := enqueue("ev-flow-a", 100, nil); err != nil {
		return res, err
	}
	if err := enqueue("ev-flow-b", 90, nil); err != nil {
		return res, err
	}

	sinkCfg := laneqsink.Config{
		Mode:          "shadow",
		Token:         syntheticToken,
		LedgerPath:    res.SinkLedgerPath,
		ModelsPath:    modelsPath,
		CodegBaseURL:  "http://127.0.0.1:1/api",
		CodegTimeout:  time.Second,
		SettingsPaths: []string{filepath.Join(dir, "settings-a.json"), filepath.Join(dir, "settings-b.json")},
		PromptRoot:    promptRoot,
		LockRoot:      lockRoot,
		ModelLockPath: filepath.Join(lockRoot, "model-settings.lock"),
		CodegDBPath:   filepath.Join(dir, "codeg.db"),
		TranscriptDir: filepath.Join(dir, "transcripts"),
	}
	sinkSvc, err := laneqsink.New(sinkCfg)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: sink new: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return res, fmt.Errorf("laneqshadow: sink listen: %w", err)
	}
	srv := &http.Server{Handler: sinkSvc, ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	defer func() {
		_ = srv.Close()
		<-serveErr
	}()
	sinkEndpoint = "http://" + ln.Addr().String() + "/dispatch"
	disp.endpoint = sinkEndpoint
	disp.token = syntheticToken
	disp.client = &http.Client{Timeout: 5 * time.Second}

	// Initial tick dispatches only flow A (capacity=1); flow B stays queued.
	first, err := engine.Tick(ctx)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: initial tick: %w", err)
	}
	if len(first.Dispatched) != 1 || first.Dispatched[0].DispatchID != "ev-flow-a" {
		return res, fmt.Errorf("laneqshadow: initial tick dispatched=%v errors=%v; want ev-flow-a only", dispatchedIDs(first.Dispatched), first.Errors)
	}
	flowA, err := store.Get(ctx, "ev-flow-a")
	if err != nil {
		return res, fmt.Errorf("laneqshadow: get flow-a: %w", err)
	}
	if flowA.State != lanequeue.StateDispatched {
		return res, fmt.Errorf("laneqshadow: flow-a state=%s want dispatched", flowA.State)
	}
	if b, err := store.Get(ctx, "ev-flow-b"); err != nil || b.State != lanequeue.StateQueued {
		return res, fmt.Errorf("laneqshadow: flow-b before pause state=%v err=%v; want queued", ticketState(b), err)
	}
	if err := requireSinkRecords(res.SinkLedgerPath, 1); err != nil {
		return res, err
	}

	// Pause blocks dispatch even when a completion queues a refill trigger.
	pause, err := store.Pause(ctx, "synthetic shadow evidence pause")
	if err != nil || !pause.Paused {
		return res, fmt.Errorf("laneqshadow: pause=%+v err=%v", pause, err)
	}
	if _, err := store.Complete(ctx, flowA.TicketID, "synthetic shadow evidence completion"); err != nil {
		return res, fmt.Errorf("laneqshadow: complete flow-a: %w", err)
	}
	qMid, err := lanequeue.ReadStatus(ctx, res.QueuePath)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: read queue mid: %w", err)
	}
	if !qMid.Refill.Pending || qMid.Refill.RequestedAtMS <= 0 {
		return res, fmt.Errorf("laneqshadow: completion did not mark refill pending: %+v", qMid.Refill)
	}
	pausedTick, err := engine.Tick(ctx)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: paused tick: %w", err)
	}
	if !pausedTick.Paused || len(pausedTick.Dispatched) != 0 {
		return res, fmt.Errorf("laneqshadow: paused tick dispatched=%v paused=%t; want zero", dispatchedIDs(pausedTick.Dispatched), pausedTick.Paused)
	}
	if b, err := store.Get(ctx, "ev-flow-b"); err != nil || b.State != lanequeue.StateQueued || b.Attempts != 0 {
		return res, fmt.Errorf("laneqshadow: flow-b mutated while paused: %+v err=%v", b, err)
	}
	res.PauseTicksBlocked = 1

	if _, err := store.Resume(ctx, "synthetic shadow evidence resume rollback"); err != nil {
		return res, fmt.Errorf("laneqshadow: resume: %w", err)
	}
	pausedState, err := store.Paused(ctx)
	if err != nil || pausedState.Paused {
		return res, fmt.Errorf("laneqshadow: pause not rolled back: %+v err=%v", pausedState, err)
	}
	res.PauseRolledBack = true

	select {
	case <-ctx.Done():
		return res, ctx.Err()
	case <-time.After(delay):
	}
	capacity.setFree(4)
	refill, err := engine.Refill(ctx)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: refill: %w", err)
	}
	if !refill.RefillTriggered || refill.RefillRateLimited || len(refill.Dispatched) != 1 || refill.Dispatched[0].DispatchID != "ev-flow-b" {
		return res, fmt.Errorf("laneqshadow: refill dispatched=%v triggered=%t rate_limited=%t errors=%v; want ev-flow-b",
			dispatchedIDs(refill.Dispatched), refill.RefillTriggered, refill.RefillRateLimited, refill.Errors)
	}
	res.RefillTriggered = true
	res.Dispatched = 2
	flowB, err := store.Get(ctx, "ev-flow-b")
	if err != nil || flowB.State != lanequeue.StateDispatched {
		return res, fmt.Errorf("laneqshadow: flow-b after refill=%+v err=%v", flowB, err)
	}
	qRefill, err := lanequeue.ReadStatus(ctx, res.QueuePath)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: read queue refill: %w", err)
	}
	if qRefill.Refill.Pending || qRefill.Refill.RequestedAtMS <= 0 || qRefill.Refill.LastRefillAtMS < qRefill.Refill.RequestedAtMS {
		return res, fmt.Errorf("laneqshadow: inconsistent refill meta: %+v", qRefill.Refill)
	}
	res.RefillLatencyMS = qRefill.Refill.LastRefillAtMS - qRefill.Refill.RequestedAtMS
	if res.RefillLatencyMS > 60_000 {
		return res, fmt.Errorf("laneqshadow: refill latency=%dms exceeds 60000ms", res.RefillLatencyMS)
	}
	if err := requireSinkRecords(res.SinkLedgerPath, 2); err != nil {
		return res, err
	}

	// Duplicate claim on an open accepted dispatch must be a no-op duplicate,
	// never a second started event.
	claimRes, err := dispatch.Claim(res.DispatchLedgerPath, dispatch.ClaimRequest{
		DispatchID:   flowB.DispatchID,
		ClaimToken:   "synthetic-duplicate-claim-token",
		Trace:        "laneq-shadow-duplicate-probe:" + flowB.TicketID,
		Agent:        flowB.AgentType,
		WorkingDir:   flowB.WorkingDir,
		Backend:      "local-shadow",
		PromptSHA256: "0000000000000000",
		PID:          os.Getpid(),
	})
	if err != nil {
		return res, fmt.Errorf("laneqshadow: duplicate claim probe: %w", err)
	}
	if claimRes.Status != dispatch.ClaimDuplicate {
		return res, fmt.Errorf("laneqshadow: duplicate claim status=%s want duplicate", claimRes.Status)
	}
	res.DuplicateClaimsBlocked = 1

	// Duplicate HTTP POST with the same dispatch_id must replay the memoized
	// response without appending another shadow ledger row.
	beforeDup, err := laneqsink.ReadStatus(res.SinkLedgerPath)
	if err != nil {
		return res, err
	}
	if beforeDup.Records != 2 {
		return res, fmt.Errorf("laneqshadow: sink records before duplicate=%d want 2", beforeDup.Records)
	}
	dupPayload, _ := json.Marshal(map[string]string{"dispatch_id": flowB.DispatchID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sinkEndpoint, bytes.NewReader(dupPayload))
	if err != nil {
		return res, fmt.Errorf("laneqshadow: duplicate request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+syntheticToken)
	req.Header.Set("Idempotency-Key", flowB.DispatchID)
	req.Header.Set("Content-Type", "application/json")
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: duplicate HTTP post: %w", err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
	if readErr != nil {
		return res, fmt.Errorf("laneqshadow: read duplicate response: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return res, fmt.Errorf("laneqshadow: duplicate HTTP status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	res.DuplicateSinkPosts = 1
	afterDup, err := laneqsink.ReadStatus(res.SinkLedgerPath)
	if err != nil {
		return res, err
	}
	if afterDup.Records != beforeDup.Records {
		return res, fmt.Errorf("laneqshadow: duplicate HTTP post appended record: before=%d after=%d", beforeDup.Records, afterDup.Records)
	}
	res.DuplicateSinkRecords = afterDup.Records - beforeDup.Records

	// Keep at least MinBackup ready standby tickets queued at the end.
	standbyIDs := make([]string, 0, minBackup)
	for i := 0; i < minBackup; i++ {
		id := fmt.Sprintf("ev-standby-%02d", i+1)
		var deps []string
		if i == 0 {
			deps = []string{flowA.TicketID}
		}
		if err := enqueue(id, 10-i, deps); err != nil {
			return res, err
		}
		standbyIDs = append(standbyIDs, id)
	}
	res.ReadyStandby = len(standbyIDs)
	finalQueue, err := lanequeue.ReadStatus(ctx, res.QueuePath)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: read queue final: %w", err)
	}
	res.QueuedStandby = finalQueue.Stats.Queued
	if finalQueue.Status != "ok" || finalQueue.Pause.Paused || finalQueue.Refill.Pending ||
		finalQueue.Stats.Queued < minBackup {
		return res, fmt.Errorf("laneqshadow: final queue invalid: %+v", finalQueue)
	}
	if finalQueue.Refill.RequestedAtMS <= 0 || finalQueue.Refill.LastRefillAtMS < finalQueue.Refill.RequestedAtMS {
		return res, fmt.Errorf("laneqshadow: final refill evidence invalid: %+v", finalQueue.Refill)
	}

	ledger, err := dispatch.ReadLedgerStatus(res.DispatchLedgerPath)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: ledger status: %w", err)
	}
	if ledger.Status != "ok" || ledger.Violations != 0 || ledger.Malformed != 0 ||
		ledger.Started != 2 || ledger.Accepted != 2 || ledger.OpenStarted != 1 {
		return res, fmt.Errorf("laneqshadow: final ledger invalid: %+v", ledger)
	}
	res.LedgerLines = ledger.Lines
	res.LedgerOpenStarted = ledger.OpenStarted

	sinkStatus, err := laneqsink.ReadStatus(res.SinkLedgerPath)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: sink status: %w", err)
	}
	if sinkStatus.Status != "ok" || sinkStatus.Records != 2 || sinkStatus.ShadowOK != 2 ||
		sinkStatus.NonShadow != 0 || sinkStatus.Malformed != 0 || sinkStatus.LockAcquired != 2 {
		return res, fmt.Errorf("laneqshadow: final sink invalid: %+v", sinkStatus)
	}
	res.ShadowRecords = sinkStatus.Records
	res.ShadowOK = sinkStatus.ShadowOK
	return res, nil
}

type runnerCapacity struct {
	mu   sync.Mutex
	free int
}

func (c *runnerCapacity) setFree(n int) {
	c.mu.Lock()
	c.free = n
	c.mu.Unlock()
}

func (c *runnerCapacity) FreeSlots(context.Context, lanequeue.CapacityRequest) ([]lanequeue.Slot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return []lanequeue.Slot{{Backend: "local-shadow", Free: c.free}}, nil
}

type runnerDispatcher struct {
	mu       sync.Mutex
	calls    int
	endpoint string
	token    string
	client   *http.Client
}

func (d *runnerDispatcher) Dispatch(ctx context.Context, req lanequeue.Request) (lanequeue.Result, error) {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"ticket_id":   req.TicketID,
		"dispatch_id": req.DispatchID,
		"claim_token": req.ClaimToken,
		"agent_type":  "custom:pi-remote",
		"working_dir": req.WorkingDir,
		"prompt":      req.Prompt,
		"model":       req.Model,
	})
	if err != nil {
		return lanequeue.Result{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(payload))
	if err != nil {
		return lanequeue.Result{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+d.token)
	httpReq.Header.Set("Idempotency-Key", req.DispatchID)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(httpReq)
	if err != nil {
		return lanequeue.Result{}, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
	if readErr != nil {
		return lanequeue.Result{}, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return lanequeue.Result{}, fmt.Errorf("synthetic sink status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return lanequeue.Result{
		ExternalID: "synthetic-ext-" + req.DispatchID,
		Detail:     "synthetic shadow dispatch " + req.DispatchID,
	}, nil
}

func prepareDir(raw string) (string, error) {
	tempRoot, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("laneqshadow: resolve temp root: %w", err)
	}
	if realTemp, err := filepath.EvalSymlinks(tempRoot); err == nil {
		tempRoot = realTemp
	}
	dir := strings.TrimSpace(raw)
	if dir == "" {
		d, err := os.MkdirTemp("", "laneq-shadow-evidence.")
		if err != nil {
			return "", fmt.Errorf("laneqshadow: mkdtemp: %w", err)
		}
		dir = d
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("laneqshadow: resolve dir: %w", err)
	}
	abs = filepath.Clean(abs)
	if abs == tempRoot || !strings.HasPrefix(abs, tempRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("laneqshadow: dir %q must be a unique subdirectory of temp root %q", abs, tempRoot)
	}
	for _, prefix := range []string{
		"/home/collin/.local/state/bridge",
		"/home/bridge/.local/state/bridge",
		"/root/.local/state/bridge",
		"/tmp/bridge-state",
	} {
		if abs == prefix || strings.HasPrefix(abs, prefix+string(filepath.Separator)) {
			return "", fmt.Errorf("laneqshadow: refusing production/shared dir %q", abs)
		}
	}
	if info, err := os.Lstat(abs); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("laneqshadow: dir %q must be a real directory", abs)
		}
		if err := os.Chmod(abs, 0o700); err != nil {
			return "", fmt.Errorf("laneqshadow: chmod dir: %w", err)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(abs, 0o700); err != nil {
			return "", fmt.Errorf("laneqshadow: mkdir dir: %w", err)
		}
	} else {
		return "", fmt.Errorf("laneqshadow: stat dir: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("laneqshadow: resolve created dir: %w", err)
	}
	if resolved != abs {
		return "", fmt.Errorf("laneqshadow: dir %q resolves to %q", abs, resolved)
	}
	return abs, nil
}

func requireSinkRecords(path string, want int) error {
	st, err := laneqsink.ReadStatus(path)
	if err != nil {
		return err
	}
	if st.Status != "ok" || st.Records != want || st.ShadowOK != want ||
		st.NonShadow != 0 || st.Malformed != 0 || st.LockAcquired != want {
		return fmt.Errorf("laneqshadow: sink after dispatch invalid: %+v (want %d shadow records)", st, want)
	}
	return nil
}

func dispatchedIDs(ts []lanequeue.Ticket) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.DispatchID)
	}
	return out
}

func ticketState(t lanequeue.Ticket) string {
	if t.State == "" {
		return "<missing>"
	}
	return t.State
}
