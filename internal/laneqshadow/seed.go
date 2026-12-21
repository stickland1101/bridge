package laneqshadow

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/envsep"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

const (
	// DefaultSeedMin is the minimum ready standby depth expected by the
	// shadow cutover gate.
	DefaultSeedMin = 6
	// DefaultSeedTTL keeps seeded standby tickets alive across a normal
	// shadow shift without making them permanent.
	DefaultSeedTTL = 6 * time.Hour
)

var (
	seedPlanCheckbox = regexp.MustCompile(`^\s*[-*+]\s*\[\s\]\s*(.+?)\s*$`)
	seedUnsafeChars  = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// SeedOptions controls one isolated ready-ticket seed run. Root is the shadow
// owner root; queue and ledgers are created below Root/state/laneq-shadow.
// PlanPath and CandidateLedgerPath are read-only inputs: pending PLAN
// checkboxes and dispatch-ledger rows are turned into queued tickets. Seed
// never starts serve/sink and never dispatches a ticket.
type SeedOptions struct {
	Root                string
	PlanPath            string
	CandidateLedgerPath string
	Min                 int
	Max                 int
	WorkDir             string
	AgentType           string
	TTL                 time.Duration
	PriorityBase        int
}

// SeedCandidate is one unique candidate discovered in PLAN or a ledger.
type SeedCandidate struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

// SeedResult summarizes the isolated queue state after seeding.
type SeedResult struct {
	Root               string   `json:"root"`
	StateDir           string   `json:"state_dir"`
	QueuePath          string   `json:"queue_path"`
	DispatchLedgerPath string   `json:"dispatch_ledger_path"`
	PlanPath           string   `json:"plan_path,omitempty"`
	CandidateLedger    string   `json:"candidate_ledger,omitempty"`
	Candidates         int      `json:"candidates"`
	Enqueued           int      `json:"enqueued"`
	Deduped            int      `json:"deduped"`
	Ready              int      `json:"ready"`
	TicketIDs          []string `json:"ticket_ids"`
}

// Seed enqueues at least Min ready tickets from PLAN/ledger candidates into an
// isolated shadow queue. It fails closed when fewer unique candidates exist.
func Seed(ctx context.Context, opts SeedOptions) (SeedResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	min := opts.Min
	if min <= 0 {
		min = DefaultSeedMin
	}
	max := opts.Max
	if max <= 0 {
		max = min
	}
	if max < min {
		return SeedResult{}, fmt.Errorf("laneqshadow: max=%d below min=%d", max, min)
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultSeedTTL
	}
	agent := strings.TrimSpace(opts.AgentType)
	if agent == "" {
		agent = "pi"
	}
	workDir := strings.TrimSpace(opts.WorkDir)
	if workDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return SeedResult{}, fmt.Errorf("laneqshadow: resolve workdir: %w", err)
		}
		workDir = wd
	}
	root, err := prepareSeedRoot(opts.Root)
	if err != nil {
		return SeedResult{}, err
	}
	stateDir := filepath.Join(root, "state", "laneq-shadow")
	if err := ensureRealDir(stateDir); err != nil {
		return SeedResult{}, err
	}
	res := SeedResult{
		Root:               root,
		StateDir:           stateDir,
		QueuePath:          filepath.Join(stateDir, "lane-queue.db"),
		DispatchLedgerPath: filepath.Join(stateDir, "dispatches.jsonl"),
		PlanPath:           strings.TrimSpace(opts.PlanPath),
		CandidateLedger:    strings.TrimSpace(opts.CandidateLedgerPath),
		TicketIDs:          []string{},
	}
	if res.PlanPath == "" && res.CandidateLedger == "" {
		return res, errors.New("laneqshadow: seed needs -plan and/or -ledger candidate input")
	}

	candidates, err := collectSeedCandidates(res.PlanPath, res.CandidateLedger)
	if err != nil {
		return res, err
	}
	res.Candidates = len(candidates)
	if len(candidates) < min {
		return res, fmt.Errorf("laneqshadow: only %d unique candidates from PLAN/ledger; need >= %d", len(candidates), min)
	}
	selected := candidates
	if len(selected) > max {
		selected = selected[:max]
	}

	store, err := lanequeue.Open(lanequeue.Options{
		Path:       res.QueuePath,
		LedgerPath: res.DispatchLedgerPath,
		EnvPolicy:  envsep.DefaultPolicy(),
		Now:        time.Now,
	})
	if err != nil {
		return res, fmt.Errorf("laneqshadow: open seed queue: %w", err)
	}
	closed := false
	closeStore := func() {
		if !closed {
			closed = true
			_ = store.Close()
		}
	}
	defer closeStore()

	for i, c := range selected {
		dispatchID := seedDispatchID(c.Key, i)
		enq, err := store.Enqueue(ctx, lanequeue.EnqueueRequest{
			DispatchID: dispatchID,
			AgentType:  agent,
			WorkingDir: workDir,
			Prompt:     clipSeedPrompt("shadow seed: " + c.Title),
			PromptRef:  c.Source + ":" + c.Key,
			Priority:   opts.PriorityBase - i,
			TTL:        ttl,
		})
		if err != nil {
			return res, fmt.Errorf("laneqshadow: enqueue seed %s: %w", dispatchID, err)
		}
		if enq.Dedup {
			res.Deduped++
		} else {
			res.Enqueued++
		}
		res.TicketIDs = append(res.TicketIDs, dispatchID)
	}
	stats, err := store.Stats(ctx)
	if err != nil {
		return res, fmt.Errorf("laneqshadow: seed stats: %w", err)
	}
	res.Ready = stats.Queued
	closeStore()
	if res.Ready < min {
		return res, fmt.Errorf("laneqshadow: ready tickets after seed=%d; need >= %d", res.Ready, min)
	}
	return res, nil
}

func prepareSeedRoot(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("laneqshadow: seed root is required (isolated state/laneq-shadow parent)")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("laneqshadow: resolve seed root: %w", err)
	}
	abs = filepath.Clean(abs)
	if abs == string(filepath.Separator) {
		return "", fmt.Errorf("laneqshadow: refusing filesystem root as seed root")
	}
	for _, prefix := range []string{
		"/home/collin/.local/state/bridge",
		"/home/bridge/.local/state/bridge",
		"/root/.local/state/bridge",
		"/tmp/bridge-state",
	} {
		if abs == prefix || strings.HasPrefix(abs, prefix+string(filepath.Separator)) {
			return "", fmt.Errorf("laneqshadow: refusing production/shared seed root %q", abs)
		}
	}
	if err := ensureRealDir(abs); err != nil {
		return "", err
	}
	return abs, nil
}

func ensureRealDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("laneqshadow: mkdir %s: %w", dir, err)
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return fmt.Errorf("laneqshadow: stat %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("laneqshadow: %s must be a real directory", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("laneqshadow: chmod %s: %w", dir, err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("laneqshadow: resolve %s: %w", dir, err)
	}
	if resolved != filepath.Clean(dir) {
		return fmt.Errorf("laneqshadow: %s resolves to %s", dir, resolved)
	}
	return nil
}

func collectSeedCandidates(planPath, ledgerPath string) ([]SeedCandidate, error) {
	seen := map[string]bool{}
	out := []SeedCandidate{}
	add := func(key, title, source string) {
		key = strings.TrimSpace(key)
		if key == "" {
			return
		}
		norm := strings.ToLower(key)
		if seen[norm] {
			return
		}
		seen[norm] = true
		title = strings.TrimSpace(title)
		if title == "" {
			title = key
		}
		out = append(out, SeedCandidate{Key: key, Title: title, Source: source})
	}
	if planPath != "" {
		f, err := os.Open(planPath)
		if err != nil {
			return nil, fmt.Errorf("laneqshadow: open PLAN: %w", err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 32<<10), 1<<20)
		n := 0
		for sc.Scan() {
			m := seedPlanCheckbox.FindStringSubmatch(sc.Text())
			if m == nil {
				continue
			}
			n++
			add(fmt.Sprintf("plan-%03d", n), m[1], "plan")
		}
		scanErr := sc.Err()
		_ = f.Close()
		if scanErr != nil {
			return nil, fmt.Errorf("laneqshadow: read PLAN: %w", scanErr)
		}
	}
	if ledgerPath != "" {
		items, err := collectLedgerCandidates(ledgerPath)
		if err != nil {
			return nil, err
		}
		for _, c := range items {
			add(c.Key, c.Title, "ledger")
		}
	}
	return out, nil
}

func collectLedgerCandidates(path string) ([]SeedCandidate, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("laneqshadow: open candidate ledger: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	out := []SeedCandidate{}
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			return nil, fmt.Errorf("laneqshadow: candidate ledger line %d is not JSON: %w", line, err)
		}
		key := firstString(obj, "dispatch_id", "ticket_id", "lane_id", "id")
		if key == "" {
			key = fmt.Sprintf("ledger-%04d", line)
		}
		title := firstString(obj, "title", "subject", "prompt_ref", "summary", "detail")
		out = append(out, SeedCandidate{Key: key, Title: title, Source: "ledger"})
		if len(out) >= 1000 {
			break
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("laneqshadow: read candidate ledger: %w", err)
	}
	return out, nil
}

func firstString(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func seedDispatchID(key string, index int) string {
	id := strings.Trim(seedUnsafeChars.ReplaceAllString(key, "-"), "-._")
	if id == "" {
		id = fmt.Sprintf("candidate-%03d", index+1)
	}
	if len(id) > 80 {
		id = id[:80]
	}
	return "shadow-seed-" + id
}

func clipSeedPrompt(s string) string {
	const max = 4096
	if len(s) <= max {
		return s
	}
	return s[:max]
}
