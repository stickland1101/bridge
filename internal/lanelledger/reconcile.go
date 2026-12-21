package lanelledger

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/tasklog"
)

// Reconciler defaults. The stall/zombie numbers intentionally match the queue
// settler's model (10m / 90m) instead of inventing a second set of thresholds.
const (
	DefaultReconcileInterval = 60 * time.Second
	DefaultSpawnAfter        = 15 * time.Minute
	DefaultMergeOverdueAfter = 2 * time.Hour
	DefaultMergeP0After      = 6 * time.Hour
	DefaultGitCacheTTL       = 5 * time.Minute
	DefaultTailBytes         = lanequeue.DefaultSettleTailBytes
)

// ReconcileOptions controls one single-writer reconciliation pass. Zero
// durations take the defaults above.
type ReconcileOptions struct {
	Now            time.Time
	TranscriptRoot string
	InboxRoot      string
	LegacyQueueDB  string
	DispatchLedger string
	TasksPath      string
	CodegDB        string

	StallAfter   time.Duration
	ZombieAfter  time.Duration
	SpawnAfter   time.Duration
	MergeAfter   time.Duration
	MergeP0After time.Duration
	GitCacheTTL  time.Duration
	GitTimeout   time.Duration
	GitCachePath string

	VerifyRemote        bool
	DisableSettle       bool
	DisableEvaluate     bool
	DisableQualityAudit bool
	SkipQueueSync       bool
	SkipDispatchSync    bool
	SkipTaskSync        bool
	SkipCodegSync       bool
}

// SourceStatus is the freshness口径 of one reconciliation input. Available
// false means UNKNOWN, never zero.
type SourceStatus struct {
	Name        string `json:"name"`
	Path        string `json:"path,omitempty"`
	Available   bool   `json:"available"`
	Rows        int    `json:"rows"`
	Reason      string `json:"reason,omitempty"`
	FreshnessMS int64  `json:"freshness_ms,omitempty"`
}

// RatingMaterial is the raw material for later lane rating.
type RatingMaterial struct {
	DurationMS      int64 `json:"duration_ms"`
	TranscriptBytes int64 `json:"transcript_bytes"`
	Checkpoints     int   `json:"checkpoints"`
	Delivered       bool  `json:"delivered"`
}

// ReconcileRow is one lane's reconciled, per-route view. Empty identity/model
// fields mean UNKNOWN, not a guess.
type ReconcileRow struct {
	LaneID          string         `json:"lane_id"`
	ExternalID      string         `json:"external_id,omitempty"`
	Branch          string         `json:"branch,omitempty"`
	Project         string         `json:"project,omitempty"`
	Model           string         `json:"model,omitempty"`
	Lease           string         `json:"lease,omitempty"`
	State           string         `json:"state"`
	Class           string         `json:"class"`
	Reason          string         `json:"reason,omitempty"`
	StartedAt       int64          `json:"started_at,omitempty"`
	LastActivityAt  int64          `json:"last_activity_at,omitempty"`
	SettledAt       int64          `json:"settled_at,omitempty"`
	TranscriptBytes int64          `json:"transcript_bytes"`
	Head            string         `json:"head,omitempty"`
	RemoteHead      string         `json:"remote_head,omitempty"`
	RemoteCheckedAt int64          `json:"remote_checked_at,omitempty"`
	RemoteFresh     bool           `json:"remote_fresh"`
	Rating          RatingMaterial `json:"rating"`
}

// LaneReconcileResult is the API/CLI/export read model for one pass.
type LaneReconcileResult struct {
	GeneratedAt  int64                   `json:"generated_at"`
	Queue        SyncResult              `json:"queue"`
	LegacyQueue  SyncResult              `json:"legacy_queue"`
	Sources      []SourceStatus          `json:"sources"`
	Scan         ScanResult              `json:"scan"`
	Rows         []ReconcileRow          `json:"rows"`
	Counts       map[string]int          `json:"counts"`
	QualityAudit *QualityReconcileResult `json:"quality_audit,omitempty"`
	Errors       []string                `json:"errors,omitempty"`
}

func (o *ReconcileOptions) normalize() {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if o.TranscriptRoot == "" {
		o.TranscriptRoot = DefaultTranscriptRoot()
	}
	if o.InboxRoot == "" {
		o.InboxRoot = DefaultInboxRoot()
	}
	if o.DispatchLedger == "" {
		o.DispatchLedger = dispatch.DefaultLedgerPath()
	}
	if o.TasksPath == "" {
		o.TasksPath = tasklog.DefaultPath()
	}
	if o.CodegDB == "" {
		o.CodegDB = DefaultCodegDBPath()
	}
	if o.StallAfter <= 0 {
		o.StallAfter = DefaultStallAfter
	}
	if o.ZombieAfter <= 0 {
		o.ZombieAfter = lanequeue.DefaultSettleZombieAfter
	}
	if o.SpawnAfter <= 0 {
		o.SpawnAfter = DefaultSpawnAfter
	}
	if o.MergeAfter <= 0 {
		o.MergeAfter = DefaultMergeOverdueAfter
	}
	if o.MergeP0After <= 0 {
		o.MergeP0After = DefaultMergeP0After
	}
	if o.GitCacheTTL <= 0 {
		o.GitCacheTTL = DefaultGitCacheTTL
	}
	if o.GitTimeout <= 0 {
		o.GitTimeout = 10 * time.Second
	}
	if o.GitCachePath == "" {
		o.GitCachePath = defaultGitCachePath()
	}
}

// Reconcile runs one pass over the configured sources and writes only to the
// unified bridge DB (the single truth). lane-queue.db, when present, is read
// read-only and reported as deprecated; it is never written.
func (l *Ledger) ReconcileLanes(ctx context.Context, opts ReconcileOptions) (LaneReconcileResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts.normalize()
	res := LaneReconcileResult{GeneratedAt: opts.Now.UnixMilli(), Counts: map[string]int{}}
	addSource := func(s SourceStatus) { res.Sources = append(res.Sources, s) }

	if !opts.SkipQueueSync {
		q, err := l.SyncQueueFromUnified(ctx)
		if err != nil {
			res.Errors = append(res.Errors, "queue: "+err.Error())
			addSource(SourceStatus{Name: "lane_queue", Path: l.Path(), Available: false, Reason: err.Error()})
		} else {
			res.Queue = q
			addSource(SourceStatus{Name: "lane_queue", Path: l.Path(), Available: true, Rows: q.Scanned})
		}
	}
	if strings.TrimSpace(opts.LegacyQueueDB) != "" {
		entries, err := QueueEntriesFromLegacyStore(ctx, opts.LegacyQueueDB)
		if err != nil {
			addSource(SourceStatus{Name: "lane_queue_legacy", Path: opts.LegacyQueueDB, Available: false, Reason: err.Error()})
		} else if len(entries) > 0 {
			sr, serr := l.SyncQueue(ctx, entries)
			res.LegacyQueue = sr
			if serr != nil {
				res.Errors = append(res.Errors, "legacy queue: "+serr.Error())
			}
			addSource(SourceStatus{Name: "lane_queue_legacy", Path: opts.LegacyQueueDB, Available: true, Rows: len(entries), Reason: "deprecated read-only compatibility; migrate tickets into lane_queue"})
		} else if _, statErr := os.Stat(opts.LegacyQueueDB); statErr != nil {
			addSource(SourceStatus{Name: "lane_queue_legacy", Path: opts.LegacyQueueDB, Available: false, Reason: "missing; deprecated read-only compatibility (bridge.db is the truth)"})
		} else {
			addSource(SourceStatus{Name: "lane_queue_legacy", Path: opts.LegacyQueueDB, Available: true, Rows: 0, Reason: "deprecated read-only compatibility; empty"})
		}
	}
	if !opts.SkipDispatchSync {
		n, err := l.syncDispatchLedger(ctx, opts.DispatchLedger)
		st := SourceStatus{Name: "dispatch_ledger", Path: opts.DispatchLedger, Available: true, Rows: n}
		if err != nil {
			st.Available = false
			st.Reason = err.Error()
			res.Errors = append(res.Errors, "dispatch ledger: "+err.Error())
		}
		addSource(st)
	}
	if !opts.SkipTaskSync {
		recs, err := tasklog.Read(opts.TasksPath, 2000)
		st := SourceStatus{Name: "tasks_jsonl", Path: opts.TasksPath, Available: true, Rows: len(recs)}
		if err != nil {
			st.Available = false
			st.Reason = err.Error()
			res.Errors = append(res.Errors, "tasks: "+err.Error())
		} else {
			for _, rec := range recs {
				if strings.TrimSpace(rec.LaneID) == "" {
					continue
				}
				if _, err := l.Register(ctx, RegisterInput{
					LaneID: rec.LaneID, ExternalID: rec.ExternalID, DispatchID: rec.DispatchID,
					Source: "tasks", UpdatedAt: rec.EndedAt,
				}); err != nil {
					res.Errors = append(res.Errors, "tasks register "+rec.LaneID+": "+err.Error())
				}
			}
		}
		addSource(st)
	}

	clues := map[string]codegClue{}
	if !opts.SkipCodegSync {
		var st SourceStatus
		clues, st = readCodegClues(ctx, opts.CodegDB, opts.Now)
		addSource(st)
	}

	beforeLanes, _ := l.List(ctx, LaneFilter{Limit: 5000})
	beforeBytes := make(map[string]int64, len(beforeLanes))
	for _, x := range beforeLanes {
		beforeBytes[x.LaneID] = x.HeartbeatBytes
	}
	scan, serr := l.Scan(ctx, ScanOptions{
		Now: opts.Now, TranscriptRoot: opts.TranscriptRoot, InboxRoot: opts.InboxRoot,
		StallAfter: opts.StallAfter, VerifyRemote: opts.VerifyRemote, GitTimeout: opts.GitTimeout,
		DisableSettle: opts.DisableSettle, DisableEvaluate: opts.DisableEvaluate,
	})
	res.Scan = scan
	if serr != nil {
		res.Errors = append(res.Errors, "scan: "+serr.Error())
	}

	lanes, err := l.List(ctx, LaneFilter{Limit: 5000})
	if err != nil {
		return res, err
	}
	index := indexTranscripts(opts.TranscriptRoot)
	var cache *gitHeadCache
	if opts.VerifyRemote {
		cache = loadGitHeadCache(opts.GitCachePath, opts.GitCacheTTL)
	}
	for _, lane := range lanes {
		row, e := l.reconcileLane(ctx, lane, index, clues, opts, cache, beforeBytes, &res)
		if e != nil {
			res.Errors = append(res.Errors, "lane "+lane.LaneID+": "+e.Error())
		}
		res.Rows = append(res.Rows, row)
	}
	sort.Slice(res.Rows, func(i, j int) bool {
		if res.Rows[i].Class != res.Rows[j].Class {
			return res.Rows[i].Class < res.Rows[j].Class
		}
		return res.Rows[i].LaneID < res.Rows[j].LaneID
	})
	res.Counts = deriveCountsFromRows(res.Rows)
	if !opts.DisableQualityAudit {
		qr, qerr := l.ReconcileQualityAudits(ctx, QualityReconcileOptions{Now: opts.Now})
		if qerr != nil {
			res.Errors = append(res.Errors, "quality audit: "+qerr.Error())
		} else {
			res.QualityAudit = &qr
		}
	}
	return res, nil
}

func (l *Ledger) syncDispatchLedger(ctx context.Context, path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	defer f.Close()
	type latest struct {
		dispatchID, externalID, laneID, branch string
		at                                     int64
	}
	seen := map[string]latest{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	n := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e dispatch.Event
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		n++
		laneID := strings.TrimSpace(e.LaneID)
		if laneID == "" || strings.TrimSpace(e.DispatchID) == "" {
			continue
		}
		k := e.DispatchID
		if prev, ok := seen[k]; !ok || e.TsMS >= prev.at {
			seen[k] = latest{dispatchID: e.DispatchID, externalID: e.ExternalID, laneID: laneID, at: e.TsMS}
		}
	}
	if err := sc.Err(); err != nil {
		return n, err
	}
	for _, v := range seen {
		if _, err := l.Register(ctx, RegisterInput{
			LaneID: v.laneID, DispatchID: v.dispatchID, ExternalID: v.externalID,
			Source: "dispatch", DispatchedAt: v.at,
		}); err != nil {
			return n, err
		}
	}
	return n, nil
}

type codegClue struct {
	ID         string
	ExternalID string
	Title      string
	Folder     string
	Model      string
	Status     string
	UpdatedAt  int64
}

// readCodegClues reads the codeg conversation table read-only. It is a clue
// source only: empty model/branch stays UNKNOWN and is never derived from title.
func readCodegClues(ctx context.Context, path string, now time.Time) (map[string]codegClue, SourceStatus) {
	st := SourceStatus{Name: "codeg_db", Path: path}
	out := map[string]codegClue{}
	if strings.TrimSpace(path) == "" {
		st.Reason = "no codeg db configured"
		return out, st
	}
	if fi, err := os.Stat(path); err != nil || fi.IsDir() {
		st.Reason = "codeg db missing"
		return out, st
	}
	db, err := sql.Open("sqlite", "file:"+strings.ReplaceAll(path, "?", "%3f")+"?mode=ro")
	if err != nil {
		st.Reason = err.Error()
		return out, st
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	table, colList, err := findCodegTable(ctx, db)
	if err != nil {
		st.Reason = err.Error()
		return out, st
	}
	if table == "" {
		st.Reason = "codeg conversations table missing"
		return out, st
	}
	cols := make(map[string]bool, len(colList))
	for _, c := range colList {
		cols[strings.ToLower(c)] = true
	}
	has := func(c string) bool { return cols[c] }
	sel := []string{"''", "''", "''", "''", "''", "''", "0"}
	if has("id") {
		sel[0] = "COALESCE(id,'')"
	}
	if has("external_id") {
		sel[1] = "COALESCE(external_id,'')"
	}
	if has("title") {
		sel[2] = "COALESCE(title,'')"
	}
	if has("folder") {
		sel[3] = "COALESCE(folder,'')"
	} else if has("cwd") {
		sel[3] = "COALESCE(cwd,'')"
	}
	if has("model") {
		sel[4] = "COALESCE(model,'')"
	}
	if has("status") {
		sel[5] = "COALESCE(status,'')"
	}
	if has("updated_at") {
		sel[6] = "COALESCE(updated_at,0)"
	}
	rows, err := db.QueryContext(ctx, `SELECT `+strings.Join(sel, ",")+` FROM `+quoteIdent(table)+` ORDER BY rowid DESC LIMIT 5000`)
	if err != nil {
		st.Reason = err.Error()
		return out, st
	}
	defer rows.Close()
	for rows.Next() {
		var c codegClue
		if err := rows.Scan(&c.ID, &c.ExternalID, &c.Title, &c.Folder, &c.Model, &c.Status, &c.UpdatedAt); err != nil {
			st.Reason = err.Error()
			return out, st
		}
		if c.ID != "" {
			out[c.ID] = c
		}
		if c.ExternalID != "" {
			out[c.ExternalID] = c
		}
		st.Rows++
	}
	if err := rows.Err(); err != nil {
		st.Reason = err.Error()
		return out, st
	}
	st.Available = true
	if st.Rows > 0 {
		st.FreshnessMS = now.UnixMilli()
	}
	return out, st
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func (l *Ledger) reconcileLane(ctx context.Context, lane Lane, index map[string]string, clues map[string]codegClue, opts ReconcileOptions, cache *gitHeadCache, beforeBytes map[string]int64, res *LaneReconcileResult) (ReconcileRow, error) {
	nowMS := opts.Now.UnixMilli()
	row := ReconcileRow{
		LaneID: lane.LaneID, ExternalID: lane.ExternalID, Branch: lane.Branch,
		Project: firstNonEmpty(lane.Repo, lane.Folder), Model: lane.Model,
		Lease: laneMetadataString(lane, "lease_host", "lease"),
		State: lane.State, StartedAt: firstNonZero(lane.DispatchedAt, lane.QueuedAt, lane.CreatedAt),
		LastActivityAt: firstNonZero(lane.LastProgressAt, lane.HeartbeatAt, lane.UpdatedAt),
		SettledAt:      lane.SettledAt, TranscriptBytes: lane.HeartbeatBytes, Head: lane.Head,
	}
	row.Rating = RatingMaterial{
		DurationMS:      durationMS(row.StartedAt, firstNonZero(lane.FinishedAt, lane.SettledAt, nowMS)),
		TranscriptBytes: lane.HeartbeatBytes, Checkpoints: lane.CheckpointCount,
		Delivered: lane.State == StateMerged || lane.State == StateDeployed,
	}
	if cache != nil && strings.TrimSpace(lane.Branch) != "" && strings.TrimSpace(lane.Repo) != "" {
		if h, at, fresh, err := cache.head(ctx, lane.Repo, lane.Branch, opts.GitTimeout); err == nil {
			row.RemoteHead, row.RemoteCheckedAt, row.RemoteFresh = h, at, fresh
		} else {
			row.Rating.Delivered = false // remote unverifiable: UNKNOWN, not PASS
		}
	}
	if clue, ok := clues[firstNonEmpty(lane.ExternalID, lane.SessionID, lane.LaneID)]; ok {
		if row.Project == "" {
			row.Project = clue.Folder
		}
		if row.Model == "" && strings.TrimSpace(clue.Model) != "" {
			row.Model = clue.Model
		}
	}

	trPath := l.laneTranscriptPath(opts.TranscriptRoot, index, lane)
	var tail lanequeue.TailEvidence
	tailOK := false
	if trPath != "" {
		if ev, err := lanequeue.InspectTranscriptTail(trPath, DefaultTailBytes); err == nil {
			tail, tailOK = ev, true
		}
	}
	size := lane.HeartbeatBytes
	mtime := lane.HeartbeatMtime
	if trPath != "" {
		if fi, err := os.Stat(trPath); err == nil {
			size, mtime = fi.Size(), fi.ModTime().UnixMilli()
		}
	}
	row.TranscriptBytes = size
	stopped := nowMS - firstNonZero(mtime, lane.LastProgressAt, lane.HeartbeatAt, lane.UpdatedAt)
	if stopped < 0 {
		stopped = 0
	}

	prevBytes := beforeBytes[lane.LaneID]
	if lane.HeartbeatLive && prevBytes < size {
		prevBytes = size - 1 // Scan already consumed the growth; keep the live evidence
	}
	class, reason, wantState, failure := classifyLaneWithPrev(lane, tail, tailOK, trPath != "", prevBytes, size, stopped, nowMS, opts)
	row.Class, row.Reason = class, reason
	if failure != "" {
		row.State = firstNonEmpty(wantState, row.State)
	}
	if wantState != "" && wantState != CanonicalState(lane.State) && !isTerminalLaneState(lane.State) {
		_, err := l.Register(ctx, RegisterInput{LaneID: lane.LaneID, State: wantState, UpdatedAt: nowMS})
		if err != nil {
			row.Reason = reason + "; transition rejected: " + err.Error()
			_, _ = l.AppendLaneEvent(ctx, LaneEvent{
				LaneID: lane.LaneID, Kind: "illegal_transition", FromState: lane.State, ToState: wantState,
				Source: "reconciler", ExternalID: lane.ExternalID, Reason: err.Error(),
				Payload: map[string]any{"class": class, "reason": reason},
			})
		}
	}
	if failure != "" && failure != lane.FailureClass {
		if _, err := l.touchLane(ctx, lane.LaneID, func(x *Lane) error {
			x.FailureClass = failure
			x.LastError = truncate(reason, 1000)
			return nil
		}); err != nil {
			res.Errors = append(res.Errors, "lane "+lane.LaneID+" failure class: "+err.Error())
		}
	}
	if class == "live" && isTerminalLaneState(lane.State) {
		_, _ = l.AppendLaneEvent(ctx, LaneEvent{
			LaneID: lane.LaneID, Kind: "activity_after_terminal", FromState: lane.State, ToState: lane.State,
			Source: "reconciler", ExternalID: lane.ExternalID,
			Reason: "transcript grew after terminal state; never killed, recorded only",
		})
	}
	return row, nil
}

func classifyLane(l Lane, tail lanequeue.TailEvidence, tailOK bool, size, stopped int64, nowMS int64, opts ReconcileOptions) (class, reason, wantState, failure string) {
	return classifyLaneWithPrev(l, tail, tailOK, strings.TrimSpace(l.TranscriptPath) != "", l.HeartbeatBytes, size, stopped, nowMS, opts)
}

func classifyLaneWithPrev(l Lane, tail lanequeue.TailEvidence, tailOK, hasTranscript bool, prevBytes, size, stopped int64, nowMS int64, opts ReconcileOptions) (class, reason, wantState, failure string) {
	state := CanonicalState(l.State)
	terminal := isTerminalLaneState(state)
	age := nowMS - firstNonZero(l.DispatchedAt, l.QueuedAt, l.CreatedAt)
	if age < 0 {
		age = 0
	}
	if size > prevBytes && size > 0 {
		return "live", fmt.Sprintf("transcript bytes %d->%d (growth overrides DB status)", prevBytes, size), StateRunning, ""
	}
	if !terminal && !hasTranscript && strings.TrimSpace(l.ExternalID) == "" && size == 0 &&
		(state == StateQueued || state == StateDispatching) && age >= opts.SpawnAfter.Milliseconds() {
		return "no_external", fmt.Sprintf("no external id/transcript after %s", opts.SpawnAfter), StateAbandoned, "no_external"
	}
	if tailOK && tail.Silent && !terminal {
		return "silent_length", fmt.Sprintf("turn_end stop=%q tool=%t text_after_tool=%d", tail.StopReason, tail.HasTool, tail.TextAfterTool), StateStalled, "silent_length"
	}
	if !terminal && stopped >= opts.ZombieAfter.Milliseconds() {
		return "zombie", fmt.Sprintf("no transcript/heartbeat for %s (zombie>=%s)", time.Duration(stopped)*time.Millisecond, opts.ZombieAfter), StateStalled, "zombie"
	}
	if !terminal && stopped >= opts.StallAfter.Milliseconds() {
		return "stalled", fmt.Sprintf("no transcript/heartbeat for %s (stalled>=%s)", time.Duration(stopped)*time.Millisecond, opts.StallAfter), StateStalled, "stalled"
	}
	if (state == StateSettled || state == StateMerged) && l.SettledAt > 0 && !isDeliveredState(state) {
		over := nowMS - l.SettledAt
		if over >= opts.MergeP0After.Milliseconds() {
			return "merge_overdue_p0", fmt.Sprintf("settled %s ago without merge/deploy (P0>=%s)", time.Duration(over)*time.Millisecond, opts.MergeP0After), "", "merge_overdue_p0"
		}
		if over >= opts.MergeAfter.Milliseconds() {
			return "merge_overdue", fmt.Sprintf("settled %s ago without merge/deploy (>=%s)", time.Duration(over)*time.Millisecond, opts.MergeAfter), "", "merge_overdue"
		}
	}
	if terminal {
		return "terminal", "terminal state", "", ""
	}
	return "unknown", "no decisive evidence", "", ""
}

func isTerminalLaneState(s string) bool {
	switch CanonicalState(s) {
	case StateSettled, StateMerged, StateDeployed, StateAbandoned:
		return true
	}
	return false
}

func isDeliveredState(s string) bool {
	switch CanonicalState(s) {
	case StateMerged, StateDeployed:
		return true
	}
	return false
}

func deriveCountsFromRows(rows []ReconcileRow) map[string]int {
	c := map[string]int{"total": len(rows)}
	for _, r := range rows {
		c["class."+r.Class]++
		c["state."+CanonicalState(r.State)]++
		switch r.Class {
		case "live":
			c["running_live"]++
			c["candidate_strict_growth"]++
		case "stalled", "zombie", "silent_length":
			c["abnormal"]++
			c["stopped"]++
		case "no_external":
			c["abnormal"]++
			c["no_external"]++
		case "merge_overdue":
			c["overdue"]++
		case "merge_overdue_p0":
			c["overdue"]++
			c["overdue_p0"]++
		}
	}
	return c
}

func laneMetadataString(l Lane, keys ...string) string {
	for _, k := range keys {
		if v, ok := l.Metadata[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstNonZero(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func durationMS(start, end int64) int64 {
	if start <= 0 || end <= start {
		return 0
	}
	return end - start
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// WatchReconcile runs ReconcileLanes every interval until ctx is cancelled. The
// interval is a parameter, not a hardcoded 60s.
func (l *Ledger) WatchReconcile(ctx context.Context, interval time.Duration, opts ReconcileOptions) <-chan LaneReconcileResult {
	if interval <= 0 {
		interval = DefaultReconcileInterval
	}
	out := make(chan LaneReconcileResult, 1)
	go func() {
		defer close(out)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			opts.Now = time.Now()
			r, _ := l.ReconcileLanes(ctx, opts)
			select {
			case out <- r:
			case <-ctx.Done():
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return out
}

// --- low-frequency git head cache -----------------------------------------

type gitCacheEntry struct {
	Head        string `json:"head"`
	CheckedAtMS int64  `json:"checked_at_ms"`
}

type gitHeadCache struct {
	path    string
	ttl     time.Duration
	entries map[string]gitCacheEntry
	dirty   bool
}

func defaultGitCachePath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "lane-git-cache.json")
}

func loadGitHeadCache(path string, ttl time.Duration) *gitHeadCache {
	c := &gitHeadCache{path: path, ttl: ttl, entries: map[string]gitCacheEntry{}}
	if path == "" {
		return c
	}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &c.entries)
	}
	return c
}

// head returns the remote branch head, using the cache while it is younger
// than the TTL. fresh reports whether the value came from the cache.
func (c *gitHeadCache) head(ctx context.Context, repo, branch string, timeout time.Duration) (string, int64, bool, error) {
	key := repo + "|" + branch
	now := time.Now()
	if e, ok := c.entries[key]; ok && e.Head != "" && now.Sub(time.UnixMilli(e.CheckedAtMS)) < c.ttl {
		return e.Head, e.CheckedAtMS, true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--heads", repo, "refs/heads/"+branch)
	out, err := cmd.Output()
	if err != nil {
		return "", 0, false, err
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", 0, false, fmt.Errorf("branch %q not found on remote", branch)
	}
	e := gitCacheEntry{Head: fields[0], CheckedAtMS: now.UnixMilli()}
	c.entries[key] = e
	c.dirty = true
	c.save()
	return e.Head, e.CheckedAtMS, false, nil
}

func (c *gitHeadCache) save() {
	if c.path == "" || !c.dirty {
		return
	}
	b, err := json.MarshalIndent(c.entries, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err == nil {
		_ = os.WriteFile(c.path, b, 0o600)
	}
	c.dirty = false
}
