package lanelledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// EvalOptions controls automatic evaluation.
type EvalOptions struct {
	Now            time.Time
	TranscriptRoot string
	Analysis       *TranscriptAnalysis
	Force          bool
}

const evalCols = `lane_id,branch,marker,head_commit,model,task_class,verdict,score,
	duration_ms,transcript_bytes,transcript_mb,context_peak,checkpoint_count,test_evidence,
	delivery_json,efficiency_json,quality_json,failure_class,failure_detail,conclusion,
	settle_evidence_json,evaluated_at,updated_at`

// EvaluateLane computes and stores the automatic assessment for a lane.
func (l *Ledger) EvaluateLane(ctx context.Context, laneID string, opts EvalOptions) (Evaluation, error) {
	lane, err := l.Get(ctx, laneID)
	if err != nil {
		return Evaluation{}, err
	}
	now := opts.Now
	if now.IsZero() {
		now = l.statNow()
	}
	path := lane.TranscriptPath
	if path == "" && opts.TranscriptRoot != "" {
		path = findTranscript(opts.TranscriptRoot, lane)
	}
	var analysis TranscriptAnalysis
	if opts.Analysis != nil {
		analysis = *opts.Analysis
	} else {
		analysis, err = AnalyzeTranscript(path, lane.Marker)
		if err != nil {
			return Evaluation{}, err
		}
	}
	eval := buildEvaluation(lane, analysis, now)
	if existing, ok, err := l.GetEvaluation(ctx, lane.LaneID); err == nil && ok && !opts.Force && evalCoreEqual(existing, eval) {
		return existing, nil
	}
	if err := l.saveEvaluation(ctx, eval); err != nil {
		return Evaluation{}, err
	}
	return eval, nil
}

func buildEvaluation(lane Lane, an TranscriptAnalysis, now time.Time) Evaluation {
	nowMS := now.UnixMilli()
	duration := int64(0)
	if lane.SettledAt > 0 && lane.DispatchedAt > 0 && lane.SettledAt >= lane.DispatchedAt {
		duration = lane.SettledAt - lane.DispatchedAt
	} else if lane.SettledAt > 0 && lane.QueuedAt > 0 && lane.SettledAt >= lane.QueuedAt {
		duration = lane.SettledAt - lane.QueuedAt
	} else if an.Exists && an.MtimeMS > 0 && lane.CreatedAt > 0 && an.MtimeMS >= lane.CreatedAt {
		duration = an.MtimeMS - lane.CreatedAt
	}
	bytes := lane.HeartbeatBytes
	if bytes == 0 && an.Exists {
		bytes = an.Bytes
	}
	mb := math.Round((float64(bytes)/(1024.0*1024.0))*1000) / 1000
	contextPeak := lane.ContextPeak
	if an.ContextPeak > contextPeak {
		contextPeak = an.ContextPeak
	}
	checkpoints := lane.CheckpointCount
	if an.CheckpointHits > checkpoints {
		checkpoints = an.CheckpointHits
	}
	testEvidence := append([]string(nil), an.TestEvidence...)
	if len(testEvidence) == 0 {
		if raw, ok := lane.Evidence["test_evidence"]; ok {
			testEvidence = append(testEvidence, anyStrings(raw)...)
		}
	}

	// Failure classification: explicit lane classification wins; otherwise
	// classify from error text, stop reason, failure hints and context size.
	fc := normalizeFailureClass(lane.FailureClass)
	if fc == "" {
		var parts []string
		parts = append(parts, lane.LastError)
		parts = append(parts, an.FailureHints...)
		if an.Exists && an.LastKind != "" && an.LastKind != "turn_end" {
			parts = append(parts, "tail="+an.LastKind)
		}
		if an.Exists && an.LastKind == "turn_end" && an.LastStop != "" && an.LastStop != "end_turn" {
			parts = append(parts, "stop_reason="+an.LastStop)
		}
		if s := evidenceString(lane.Evidence, "blocked_summary"); s != "" {
			parts = append(parts, s)
		}
		fc = classifyFailure(strings.ToLower(strings.Join(parts, " ")), contextPeak, lane.State)
	}
	failureDetail := strings.TrimSpace(lane.LastError)
	if failureDetail == "" && len(an.FailureHints) > 0 {
		failureDetail = an.FailureHints[0]
	}
	if failureDetail == "" && fc != "none" {
		failureDetail = evidenceString(lane.Evidence, "blocked_summary")
	}
	if len(failureDetail) > 2000 {
		failureDetail = failureDetail[:2000]
	}
	healthy := fc == "none" && lane.State != StateBlocked && lane.State != StateAbandoned

	// Delivery (max 50): branch 15, marker 15, test evidence 20.
	marker := strings.TrimSpace(lane.Marker)
	markerVerified := false
	if marker != "" {
		markerVerified = an.MarkerFound || evidenceString(lane.Evidence, "inbox_marker") == marker || evidenceBool(lane.Evidence, "marker_verified")
	}
	branchPresent := strings.TrimSpace(lane.Branch) != ""
	headPresent := strings.TrimSpace(lane.Head) != ""
	testsPresent := len(testEvidence) > 0 || an.BacktestOK
	deliveryScore := 0
	if branchPresent {
		deliveryScore += 15
	}
	if marker != "" {
		if markerVerified {
			deliveryScore += 15
		} else {
			deliveryScore += 5
		}
	}
	if testsPresent {
		deliveryScore += 20
	} else if an.BacktestOK {
		deliveryScore += 10
	}
	delivery := DeliveryEval{
		Score: deliveryScore, MaxScore: 50, BranchPresent: branchPresent,
		MarkerPresent: marker != "", MarkerVerified: markerVerified, HeadPresent: headPresent,
		TestsPresent: testsPresent, TestEvidence: testEvidence,
	}

	// Efficiency (max 25): duration 10, transcript size 8, context 4, checkpoints 3.
	effScore := 0
	d := time.Duration(duration) * time.Millisecond
	switch {
	case duration <= 0:
	case d <= 30*time.Minute:
		effScore += 10
	case d <= 2*time.Hour:
		effScore += 7
	case d <= 8*time.Hour:
		effScore += 4
	default:
		effScore += 1
	}
	switch {
	case bytes <= 0:
	case bytes <= 1<<20:
		effScore += 8
	case bytes <= 5<<20:
		effScore += 6
	case bytes <= 20<<20:
		effScore += 3
	default:
		effScore += 1
	}
	switch {
	case contextPeak <= 0:
		effScore += 1
	case contextPeak <= 64000:
		effScore += 4
	case contextPeak <= 90000:
		effScore += 3
	case contextPeak <= 128000:
		effScore += 2
	}
	if checkpoints >= 1 {
		effScore += 3
	}
	if effScore > 25 {
		effScore = 25
	}
	efficiency := EfficiencyEval{
		Score: effScore, MaxScore: 25, DurationMS: duration, TranscriptBytes: bytes,
		TranscriptMB: mb, ContextPeak: contextPeak, CheckpointCount: checkpoints,
	}

	// Quality (max 25): healthy 10, tests/backtest 5, no regression 5, not superseded 5.
	qualityScore := 0
	if healthy {
		qualityScore += 10
	}
	if testsPresent || an.BacktestOK {
		qualityScore += 5
	}
	if !an.Regression {
		qualityScore += 5
	}
	if !an.Superseded {
		qualityScore += 5
	}
	if qualityScore > 25 {
		qualityScore = 25
	}
	quality := QualityEval{
		Score: qualityScore, MaxScore: 25, Healthy: healthy, TestsPassed: testsPresent || an.BacktestOK,
		BacktestOK: an.BacktestOK, Regression: an.Regression, Superseded: an.Superseded,
		FailureClass: fc,
	}

	score := delivery.Score + efficiency.Score + quality.Score
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	verdict := "pass"
	switch {
	case fc != "none" || score < 60:
		verdict = "fail"
	case score < 80:
		verdict = "warn"
	}
	conclusion := makeConclusion(verdict, score, fc, delivery, efficiency, quality, failureDetail)

	settleEv := SettleEvidence{
		TranscriptPath:   lane.TranscriptPath,
		TranscriptExists: an.Exists,
		LastKind:         an.LastKind, LastStop: an.LastStop,
		TurnEnd: an.CompletedTurn, UsageOnly: an.UsageOnly,
		MarkerChecked:  marker != "",
		MarkerVerified: markerVerified,
		HeadVerified:   evidenceBool(lane.Evidence, "remote_verified") || headPresent,
		RemoteVerified: evidenceBool(lane.Evidence, "remote_verified"),
		RemoteHead:     evidenceString(lane.Evidence, "remote_head"),
		InboxDone:      evidenceBool(lane.Evidence, "inbox_done"),
		InboxBlocked:   evidenceBool(lane.Evidence, "inbox_blocked"),
		InboxMarker:    evidenceString(lane.Evidence, "inbox_marker"),
		InboxCommit:    evidenceString(lane.Evidence, "inbox_commit"),
		Reason:         evidenceString(lane.Evidence, "settle_reason"),
	}
	if settleEv.TranscriptPath == "" {
		settleEv.TranscriptPath = an.Path
	}

	return Evaluation{
		LaneID: lane.LaneID, Branch: lane.Branch, Marker: lane.Marker, Head: lane.Head,
		Model: lane.Model, TaskClass: lane.TaskClass, Verdict: verdict, Score: score,
		DurationMS: duration, TranscriptBytes: bytes, TranscriptMB: mb,
		ContextPeak: contextPeak, CheckpointCount: checkpoints, TestEvidence: testEvidence,
		Delivery: delivery, Efficiency: efficiency, Quality: quality,
		FailureClass: fc, FailureDetail: failureDetail, Conclusion: conclusion,
		SettleEvidence: settleEv, EvaluatedAt: nowMS, UpdatedAt: nowMS,
	}
}

func anyStrings(v any) []string {
	var out []string
	switch t := v.(type) {
	case []string:
		out = append(out, t...)
	case []any:
		for _, x := range t {
			if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
	case string:
		if strings.TrimSpace(t) != "" {
			out = append(out, t)
		}
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

var failureKeywords = map[string][]string{
	"task_too_large": {"task too large", "task too big", "context too large", "context length", "context window", "token limit", "max tokens", "prompt too long", "too many tokens", "任务过大", "上下文过大", "超出上下文"},
	"lease":          {"lease expired", "lease_expired", "lease lost", "lease reclaim", "stale epoch", "fenc", "claim token", "claim_token", "租约", "lease"},
	"model":          {"rate limit", "429", "invalid api key", "401", "403", "model error", "model failed", "refusal", "overloaded", "quota", "模型", "provider error"},
	"transport":      {"relay", "transport", "network", "connection reset", "connection refused", "websocket", "dial tcp", "tunnel", "timeout", "eof", "socket", "502", "503", "504", "通路"},
	"env":            {"no space left", "disk full", "out of memory", "oom", "permission denied", "command not found", "missing binary", "dependency", "pip install", "npm install", "环境", "disk quota", "memory limit"},
}

func classifyFailure(text string, contextPeak int, state string) string {
	text = strings.ToLower(text)
	if contextPeak > 90000 || containsAny(text, failureKeywords["task_too_large"]) {
		return "task_too_large"
	}
	// Lease before transport: both can contain "timeout"/"expired".
	if containsAny(text, failureKeywords["lease"]) {
		return "lease"
	}
	if containsAny(text, failureKeywords["model"]) {
		return "model"
	}
	if containsAny(text, failureKeywords["transport"]) {
		return "transport"
	}
	if containsAny(text, failureKeywords["env"]) {
		return "env"
	}
	if strings.TrimSpace(text) != "" && looksFailureText(text) {
		return "unknown"
	}
	if state == StateBlocked || state == StateAbandoned {
		return "unknown"
	}
	return "none"
}

func containsAny(s string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func makeConclusion(verdict string, score int, fc string, d DeliveryEval, e EfficiencyEval, q QualityEval, detail string) string {
	switch verdict {
	case "pass":
		return fmt.Sprintf("交付完整、效率良好、质量通过，综合 %d 分（pass）。", score)
	case "warn":
		var gaps []string
		if !d.BranchPresent {
			gaps = append(gaps, "缺分支证据")
		}
		if d.MarkerPresent && !d.MarkerVerified {
			gaps = append(gaps, "marker未验证")
		}
		if !d.TestsPresent {
			gaps = append(gaps, "缺测试证据")
		}
		if e.CheckpointCount == 0 {
			gaps = append(gaps, "无checkpoint")
		}
		if len(gaps) == 0 {
			gaps = append(gaps, "效率或质量一般")
		}
		return fmt.Sprintf("基本完成但%s，综合 %d 分（warn）。", strings.Join(gaps, "、"), score)
	default:
		msg := fmt.Sprintf("失败分型=%s，综合 %d 分（fail）", fc, score)
		if strings.TrimSpace(detail) != "" {
			msg += "：" + detail
		}
		return msg + "。"
	}
}

func evalCoreEqual(a, b Evaluation) bool {
	a.EvaluatedAt, b.EvaluatedAt = 0, 0
	a.UpdatedAt, b.UpdatedAt = 0, 0
	// Round-trip through JSON so slice/map ordering is deterministic.
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

func (l *Ledger) saveEvaluation(ctx context.Context, e Evaluation) error {
	now := e.UpdatedAt
	if now == 0 {
		now = l.nowMS()
	}
	tx, err := l.store.SQL().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("lanelledger: begin eval save: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO lane_evaluations(`+evalCols+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(lane_id) DO UPDATE SET
			branch=excluded.branch,marker=excluded.marker,head_commit=excluded.head_commit,
			model=excluded.model,task_class=excluded.task_class,verdict=excluded.verdict,
			score=excluded.score,duration_ms=excluded.duration_ms,
			transcript_bytes=excluded.transcript_bytes,transcript_mb=excluded.transcript_mb,
			context_peak=excluded.context_peak,checkpoint_count=excluded.checkpoint_count,
			test_evidence=excluded.test_evidence,delivery_json=excluded.delivery_json,
			efficiency_json=excluded.efficiency_json,quality_json=excluded.quality_json,
			failure_class=excluded.failure_class,failure_detail=excluded.failure_detail,
			conclusion=excluded.conclusion,settle_evidence_json=excluded.settle_evidence_json,
			evaluated_at=excluded.evaluated_at,updated_at=excluded.updated_at`,
		e.LaneID, e.Branch, e.Marker, e.Head, e.Model, e.TaskClass, e.Verdict, e.Score,
		e.DurationMS, e.TranscriptBytes, e.TranscriptMB, e.ContextPeak, e.CheckpointCount,
		marshalJSON(e.TestEvidence, "[]"), marshalJSON(e.Delivery, "{}"),
		marshalJSON(e.Efficiency, "{}"), marshalJSON(e.Quality, "{}"),
		e.FailureClass, e.FailureDetail, e.Conclusion, marshalJSON(e.SettleEvidence, "{}"),
		e.EvaluatedAt, e.UpdatedAt)
	if err != nil {
		return fmt.Errorf("lanelledger: save evaluation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE lanes SET evaluated_at=?, failure_class=? WHERE lane_id=?`,
		e.EvaluatedAt, e.FailureClass, e.LaneID); err != nil {
		return fmt.Errorf("lanelledger: update lane evaluation metadata: %w", err)
	}
	return tx.Commit()
}

// GetEvaluation fetches one stored evaluation.
func (l *Ledger) GetEvaluation(ctx context.Context, laneID string) (Evaluation, bool, error) {
	row := l.store.SQL().QueryRowContext(ctx, `SELECT `+evalCols+` FROM lane_evaluations WHERE lane_id=?`, laneID)
	e, err := scanEvaluation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Evaluation{}, false, nil
	}
	if err != nil {
		return Evaluation{}, false, err
	}
	return e, true, nil
}

func scanEvaluation(sc interface{ Scan(...any) error }) (Evaluation, error) {
	var e Evaluation
	var tests, delivery, efficiency, quality, settle string
	err := sc.Scan(&e.LaneID, &e.Branch, &e.Marker, &e.Head, &e.Model, &e.TaskClass,
		&e.Verdict, &e.Score, &e.DurationMS, &e.TranscriptBytes, &e.TranscriptMB,
		&e.ContextPeak, &e.CheckpointCount, &tests, &delivery, &efficiency, &quality,
		&e.FailureClass, &e.FailureDetail, &e.Conclusion, &settle, &e.EvaluatedAt, &e.UpdatedAt)
	if err != nil {
		return Evaluation{}, err
	}
	_ = json.Unmarshal([]byte(tests), &e.TestEvidence)
	_ = json.Unmarshal([]byte(delivery), &e.Delivery)
	_ = json.Unmarshal([]byte(efficiency), &e.Efficiency)
	_ = json.Unmarshal([]byte(quality), &e.Quality)
	_ = json.Unmarshal([]byte(settle), &e.SettleEvidence)
	return e, nil
}

// ListEvaluations returns evaluations newest first.
func (l *Ledger) ListEvaluations(ctx context.Context, limit int) ([]Evaluation, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 5000 {
		limit = 5000
	}
	rows, err := l.store.SQL().QueryContext(ctx, `SELECT `+evalCols+` FROM lane_evaluations ORDER BY evaluated_at DESC, lane_id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("lanelledger: list evaluations: %w", err)
	}
	defer rows.Close()
	out := make([]Evaluation, 0)
	for rows.Next() {
		e, err := scanEvaluation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// EvaluateSettled evaluates settled lanes that have not been evaluated yet or
// were updated after their last evaluation.
func (l *Ledger) EvaluateSettled(ctx context.Context, opts EvalOptions) (int, error) {
	lanes, err := l.List(ctx, LaneFilter{Limit: 5000})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, lane := range lanes {
		switch CanonicalState(lane.State) {
		case StateSettled, StateMerged, StateDeployed, StateBlocked, StateAbandoned:
		default:
			continue
		}
		if !opts.Force && lane.EvaluatedAt > 0 {
			if _, ok, _ := l.GetEvaluation(ctx, lane.LaneID); ok {
				continue
			}
		}
		o := opts
		o.Now = opts.Now
		if _, err := l.EvaluateLane(ctx, lane.LaneID, o); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// AggregateEvaluations groups evaluations by model and by task_class.
func AggregateEvaluations(evals []Evaluation) (byModel, byTask []AggregateRow) {
	agg := func(keyFn func(Evaluation) string) []AggregateRow {
		type acc struct {
			row                        AggregateRow
			sumDuration, sumMB, sumCtx float64
		}
		m := map[string]*acc{}
		for _, e := range evals {
			key := strings.TrimSpace(keyFn(e))
			if key == "" {
				key = "(unknown)"
			}
			a := m[key]
			if a == nil {
				a = &acc{row: AggregateRow{Group: key, FailureClasses: map[string]int{}}}
				m[key] = a
			}
			a.row.Count++
			switch e.Verdict {
			case "pass":
				a.row.Pass++
			case "warn":
				a.row.Warn++
			default:
				a.row.Fail++
			}
			a.row.AvgScore += float64(e.Score)
			a.sumDuration += float64(e.DurationMS)
			a.sumMB += e.TranscriptMB
			a.sumCtx += float64(e.ContextPeak)
			fc := e.FailureClass
			if fc == "" {
				fc = "none"
			}
			a.row.FailureClasses[fc]++
		}
		out := make([]AggregateRow, 0, len(m))
		for _, a := range m {
			if a.row.Count > 0 {
				a.row.AvgScore = math.Round(a.row.AvgScore/float64(a.row.Count)*10) / 10
				a.row.AvgDurationMS = math.Round(a.sumDuration / float64(a.row.Count))
				a.row.AvgTranscriptMB = math.Round(a.sumMB/float64(a.row.Count)*1000) / 1000
				a.row.AvgContextPeak = math.Round(a.sumCtx / float64(a.row.Count))
			}
			out = append(out, a.row)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Count != out[j].Count {
				return out[i].Count > out[j].Count
			}
			return out[i].Group < out[j].Group
		})
		return out
	}
	byModel = agg(func(e Evaluation) string {
		if strings.TrimSpace(e.Model) != "" {
			return e.Model
		}
		return e.GroupModel()
	})
	byTask = agg(func(e Evaluation) string { return e.TaskClass })
	return byModel, byTask
}

// GroupModel is a tiny helper kept for callers that only have model/task.
func (e Evaluation) GroupModel() string {
	if strings.TrimSpace(e.Model) != "" {
		return e.Model
	}
	return ""
}

// DeriveCounts returns the raw state counts plus the three operating numbers
// consumers actually need: running_live (heartbeat growth), abnormal
// (stalled/blocked/abandoned or classified), and overdue (settled but not
// merged/deployed past 2h). candidate_strict_growth is the strict subset used
// as the capacity candidate, never a hard ceiling.
func DeriveCounts(lanes []Lane, nowMS int64) map[string]int {
	counts := map[string]int{"total": len(lanes)}
	for _, x := range lanes {
		st := CanonicalState(x.State)
		counts[st]++
		switch st {
		case StateRunning:
			if x.HeartbeatLive {
				counts["running_live"]++
			}
		case StateStalled, StateBlocked, StateAbandoned:
			counts["abnormal"]++
		}
		if x.HeartbeatLive && x.HeartbeatBytes > 0 {
			counts["candidate_strict_growth"]++
		}
		switch x.FailureClass {
		case "zombie", "silent_length", "no_external":
			counts["abnormal"]++
			counts["failure."+x.FailureClass]++
		}
		if (st == StateSettled || st == StateMerged) && x.SettledAt > 0 {
			age := nowMS - x.SettledAt
			if age >= DefaultMergeOverdueAfter.Milliseconds() {
				counts["overdue"]++
				if age >= DefaultMergeP0After.Milliseconds() {
					counts["overdue_p0"]++
				}
			}
		}
	}
	return counts
}

// Snapshot builds the keeper/API/dash read model.
func (l *Ledger) Snapshot(ctx context.Context) (Snapshot, error) {
	lanes, err := l.List(ctx, LaneFilter{Limit: 5000})
	if err != nil {
		return Snapshot{}, err
	}
	evals, err := l.ListEvaluations(ctx, 5000)
	if err != nil {
		return Snapshot{}, err
	}
	counts := DeriveCounts(lanes, l.nowMS())
	byModel, byTask := AggregateEvaluations(evals)
	ir := deriveInterruptReconciliation(lanes)
	return Snapshot{
		GeneratedAt: l.nowMS(), Path: l.Path(), Lanes: lanes, Evaluations: evals,
		ByModel: byModel, ByTaskClass: byTask, Counts: counts,
		InterruptReconciliation: ir,
		SpawnCanary:             ComputeSpawnCanary(lanes, SpawnCanaryOptions{}),
		Empty:                   len(lanes) == 0 && len(evals) == 0,
	}, nil
}

func isInterruptClass(class string) bool {
	switch class {
	case "spawn_no_ext", "silent_length", "repetition", "stall_zombie",
		"lease_migration_terminal", "gateway_504_429", "oversize":
		return true
	}
	return false
}

func deriveInterruptReconciliation(lanes []Lane) InterruptReconciliation {
	var out InterruptReconciliation
	var latencies []int64
	for _, x := range lanes {
		state := CanonicalState(x.State)
		switch state {
		case StateSettled, StateMerged, StateDeployed, StateAbandoned:
		default:
			out.Candidates++
		}
		if evidenceInt64(x.Evidence, "reconcile_at_ms") > 0 {
			out.Reconciled = true
		}
		class, _ := x.Evidence["reconcile_class"].(string)
		if class == "live" {
			out.Live++
		}
		if !isInterruptClass(class) {
			continue
		}
		out.Interrupted++
		var latency int64
		at := evidenceInt64(x.Evidence, "disposition_at_ms")
		start := firstNonZero(x.DispatchedAt, x.QueuedAt, x.CreatedAt)
		if at > 0 && start > 0 && at > start {
			latency = at - start
		}
		latencies = append(latencies, latency)
	}
	if out.Candidates > 0 {
		out.InterruptRate = float64(out.Interrupted) / float64(out.Candidates)
	}
	out.DispositionLatencyMS.Count = len(latencies)
	if len(latencies) > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		out.DispositionLatencyMS.Max = latencies[len(latencies)-1]
		out.DispositionLatencyMS.P50 = percentileInt64(latencies, 50)
		out.DispositionLatencyMS.P95 = percentileInt64(latencies, 95)
	}
	return out
}

func percentileInt64(sorted []int64, p int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := (p*len(sorted) + 99) / 100
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}
