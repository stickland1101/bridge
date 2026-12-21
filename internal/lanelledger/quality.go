package lanelledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// QualityAudit is the layer-3 terminal row for one lane. It lives in
// bridge.db (lane_quality_audits) as the single source of truth for model,
// task class, machine gate, spot-check, rating, false-DONE, returned and
// landed facts. bool columns are stored as 0/1 for SQL aggregation.
type QualityAudit struct {
	LaneID          string         `json:"lane_id"`
	Branch          string         `json:"branch,omitempty"`
	Head            string         `json:"head,omitempty"`
	Model           string         `json:"model,omitempty"`
	TaskClass       string         `json:"task_class,omitempty"`
	LaneState       string         `json:"lane_state,omitempty"`
	Terminal        bool           `json:"terminal"`
	Outcome         string         `json:"outcome,omitempty"`
	OutcomeMode     string         `json:"outcome_mode,omitempty"`
	RemoteState     string         `json:"remote_state,omitempty"`
	RemoteHead      string         `json:"remote_head,omitempty"`
	MachineGate     string         `json:"machine_gate"`
	GateMode        string         `json:"gate_mode"`
	GateExpiresAt   int64          `json:"gate_expires_at,omitempty"`
	SamplingChecked bool           `json:"sampling_checked"`
	SamplingVerdict string         `json:"sampling_verdict,omitempty"`
	SamplingNote    string         `json:"sampling_note,omitempty"`
	Rating          string         `json:"rating"`
	FakeDone        bool           `json:"fake_done"`
	FakeDoneReason  string         `json:"fake_done_reason,omitempty"`
	Returned        bool           `json:"returned"`
	ReturnReason    string         `json:"return_reason,omitempty"`
	Landed          bool           `json:"landed"`
	LandedEvidence  string         `json:"landed_evidence,omitempty"`
	Evidence        map[string]any `json:"evidence,omitempty"`
	AuditedAt       int64          `json:"audited_at"`
	CreatedAt       int64          `json:"created_at"`
	UpdatedAt       int64          `json:"updated_at"`
}

// QualityAuditOptions carries explicit machine-gate/spot-check/audit input.
// Empty/zero fields are derived from the lane, outcome and evaluation rows.
type QualityAuditOptions struct {
	Now             time.Time
	MachineGate     string
	GateMode        string
	GateExpiresAt   int64
	SamplingChecked bool
	SamplingVerdict string
	SamplingNote    string
	Rating          string
	FakeDone        bool
	FakeDoneReason  string
	Returned        bool
	ReturnReason    string
	Landed          bool
	LandedEvidence  string
	Evidence        map[string]any
}

// QualityAuditFilter selects audit rows for readers.
type QualityAuditFilter struct {
	Outcome     string
	MachineGate string
	Model       string
	TaskClass   string
	Limit       int
}

// QualityWeeklyReport is the weekly query result over terminal audit rows.
type QualityWeeklyReport struct {
	GeneratedAt       int64                `json:"generated_at"`
	Since             int64                `json:"since_ms"`
	WindowMS          int64                `json:"window_ms"`
	TotalTerminal     int                  `json:"total_terminal"`
	FalseDone         int                  `json:"false_done"`
	FalseDoneRate     float64              `json:"false_done_rate"`
	Returned          int                  `json:"returned"`
	ReturnRate        float64              `json:"return_rate"`
	ShadowTotal       int                  `json:"shadow_total"`
	ShadowOverdue     int                  `json:"shadow_overdue"`
	ShadowOverdueRate float64              `json:"shadow_overdue_rate"`
	Landed            int                  `json:"landed"`
	LandedRate        float64              `json:"landed_rate"`
	MachineGate       map[string]int       `json:"machine_gate"`
	Ratings           map[string]int       `json:"ratings"`
	Groups            []QualityGroupReport `json:"groups,omitempty"`
}

// QualityGroupReport aggregates one model+task_class group.
type QualityGroupReport struct {
	Model         string  `json:"model"`
	TaskClass     string  `json:"task_class"`
	Total         int     `json:"total"`
	FalseDone     int     `json:"false_done"`
	FalseDoneRate float64 `json:"false_done_rate"`
	Returned      int     `json:"returned"`
	ReturnRate    float64 `json:"return_rate"`
	Landed        int     `json:"landed"`
	LandedRate    float64 `json:"landed_rate"`
}

// QualityReportOptions controls the weekly report window.
type QualityReportOptions struct {
	Now   time.Time
	Since time.Duration
}

// QualityReconcileOptions controls the terminal-audit reconciliation pass.
type QualityReconcileOptions struct {
	Now   time.Time
	Limit int
}

// QualityReconcileResult is the reconciliation summary.
type QualityReconcileResult struct {
	Scanned   int      `json:"scanned"`
	Written   int      `json:"written"`
	Unchanged int      `json:"unchanged"`
	Errors    []string `json:"errors,omitempty"`
}

const qualityAuditCols = `lane_id,branch,head,model,task_class,lane_state,terminal,
	outcome,outcome_mode,remote_state,remote_head,machine_gate,gate_mode,gate_expires_at,
	sampling_checked,sampling_verdict,sampling_note,rating,fake_done,fake_done_reason,
	returned,return_reason,landed,landed_evidence,evidence_json,audited_at,created_at,updated_at`

func NormalizeMachineGate(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "PASS":
		return "PASS"
	case "SHADOW":
		return "SHADOW"
	case "RED":
		return "RED"
	default:
		return "UNKNOWN"
	}
}

func normalizeGateMode(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), "strict") {
		return "strict"
	}
	return "shadow"
}

func normalizeSamplingVerdict(v string, checked bool) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "pass":
		return "pass"
	case "fail":
		return "fail"
	case "unknown":
		return "unknown"
	case "":
		if checked {
			return "unknown"
		}
		return ""
	default:
		if checked {
			return "unknown"
		}
		return ""
	}
}

func normalizeRating(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "A", "B", "C", "D":
		return strings.ToUpper(strings.TrimSpace(s))
	default:
		return ""
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// DeriveQualityAudit builds a terminal quality row from the lane, its latest
// outcome/evaluation and explicit audit options. Unknown/absent proof is
// fail-closed (UNKNOWN/D), never a pass.
func DeriveQualityAudit(lane Lane, outcome Outcome, hasOutcome bool, eval Evaluation, hasEval bool, existing *QualityAudit, opts QualityAuditOptions) (QualityAudit, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMS := now.UnixMilli()
	state := CanonicalState(lane.State)
	terminal := isTerminalLaneState(state)
	q := QualityAudit{
		LaneID:      strings.TrimSpace(lane.LaneID),
		Branch:      strings.TrimSpace(lane.Branch),
		Head:        strings.TrimSpace(lane.Head),
		Model:       strings.TrimSpace(lane.Model),
		TaskClass:   strings.TrimSpace(lane.TaskClass),
		LaneState:   state,
		Terminal:    terminal,
		MachineGate: "UNKNOWN",
		GateMode:    "shadow",
		Rating:      "D",
		AuditedAt:   nowMS,
		CreatedAt:   nowMS,
		UpdatedAt:   nowMS,
	}
	if hasOutcome {
		q.Outcome = outcome.Outcome
		q.OutcomeMode = outcomeMode(outcome.Mode)
		q.RemoteState = strings.TrimSpace(outcome.RemoteState)
		q.RemoteHead = strings.TrimSpace(outcome.RemoteHead)
		if q.Model == "" {
			q.Model = strings.TrimSpace(outcome.Model)
		}
		if q.Branch == "" {
			q.Branch = strings.TrimSpace(outcome.Branch)
		}
	} else {
		q.OutcomeMode = OutcomeModeShadow
	}
	if q.Model == "" && hasEval {
		q.Model = strings.TrimSpace(eval.Model)
	}
	if q.TaskClass == "" && hasEval {
		q.TaskClass = strings.TrimSpace(eval.TaskClass)
	}
	if q.Head == "" && hasEval {
		q.Head = strings.TrimSpace(eval.Head)
	}
	if q.Branch == "" && hasEval {
		q.Branch = strings.TrimSpace(eval.Branch)
	}

	// Machine gate / gate mode / sampling: explicit wins, then existing row,
	// otherwise fail-closed UNKNOWN/shadow.
	if existing != nil {
		q.MachineGate = NormalizeMachineGate(existing.MachineGate)
		q.GateMode = normalizeGateMode(existing.GateMode)
		q.GateExpiresAt = existing.GateExpiresAt
		q.SamplingChecked = existing.SamplingChecked
		q.SamplingVerdict = existing.SamplingVerdict
		q.SamplingNote = existing.SamplingNote
		q.CreatedAt = existing.CreatedAt
		if q.CreatedAt <= 0 {
			q.CreatedAt = existing.AuditedAt
		}
		if q.CreatedAt <= 0 {
			q.CreatedAt = nowMS
		}
	}
	if strings.TrimSpace(opts.MachineGate) != "" {
		q.MachineGate = NormalizeMachineGate(opts.MachineGate)
	}
	if strings.TrimSpace(opts.GateMode) != "" {
		q.GateMode = normalizeGateMode(opts.GateMode)
	}
	if opts.GateExpiresAt > 0 {
		q.GateExpiresAt = opts.GateExpiresAt
	}
	if opts.SamplingChecked || strings.TrimSpace(opts.SamplingVerdict) != "" || strings.TrimSpace(opts.SamplingNote) != "" {
		q.SamplingChecked = opts.SamplingChecked
		q.SamplingVerdict = normalizeSamplingVerdict(opts.SamplingVerdict, q.SamplingChecked)
		q.SamplingNote = clipText(strings.TrimSpace(opts.SamplingNote), 2048)
	}
	if q.GateMode == "shadow" && q.GateExpiresAt < 0 {
		q.GateExpiresAt = 0
	}

	claimedDone := state == StateSettled || state == StateMerged || state == StateDeployed
	fakeDone := false
	fakeReason := ""
	if terminal && claimedDone {
		switch {
		case !hasOutcome:
			fakeDone, fakeReason = true, "outcome_missing"
		case q.Outcome != OutcomeSettledVerified:
			fakeDone, fakeReason = true, "outcome_"+q.Outcome
		}
	}
	if q.SamplingChecked && q.SamplingVerdict == "fail" {
		fakeDone, fakeReason = true, "sampling_fail"
	}
	if q.MachineGate == "RED" && terminal {
		fakeDone, fakeReason = true, "machine_gate_red"
	}
	if opts.FakeDone {
		fakeDone = true
		if strings.TrimSpace(opts.FakeDoneReason) != "" {
			fakeReason = opts.FakeDoneReason
		} else if fakeReason == "" {
			fakeReason = "explicit_fake_done"
		}
	}
	if existing != nil && existing.FakeDone && !fakeDone {
		fakeDone, fakeReason = true, existing.FakeDoneReason
	}
	if fakeReason == "" && strings.TrimSpace(opts.FakeDoneReason) != "" {
		fakeReason = opts.FakeDoneReason
	}
	q.FakeDone = fakeDone
	q.FakeDoneReason = clipText(strings.TrimSpace(fakeReason), 1024)

	returned := state == StateAbandoned || (q.SamplingChecked && q.SamplingVerdict == "fail") ||
		(q.MachineGate == "RED" && terminal)
	returnReason := ""
	if state == StateAbandoned {
		returnReason = "lane_abandoned"
	} else if q.SamplingChecked && q.SamplingVerdict == "fail" {
		returnReason = "sampling_fail"
	} else if q.MachineGate == "RED" && terminal {
		returnReason = "machine_gate_red"
	}
	if opts.Returned {
		returned = true
		if strings.TrimSpace(opts.ReturnReason) != "" {
			returnReason = opts.ReturnReason
		} else if returnReason == "" {
			returnReason = "explicit_return"
		}
	}
	if existing != nil && existing.Returned && !returned {
		returned, returnReason = true, existing.ReturnReason
	}
	if returnReason == "" && strings.TrimSpace(opts.ReturnReason) != "" {
		returnReason = opts.ReturnReason
	}
	q.Returned = returned
	q.ReturnReason = clipText(strings.TrimSpace(returnReason), 1024)

	landed := false
	landedEvidence := ""
	if hasOutcome && q.Outcome == OutcomeSettledVerified {
		switch state {
		case StateMerged, StateDeployed:
			landed = true
			landedEvidence = "lane_state=" + state
		}
		if q.RemoteState == OutcomeRemoteMerged {
			landed = true
			landedEvidence = "remote_state=merged;remote_head=" + q.RemoteHead
		}
	}
	if existing != nil && existing.Landed {
		landed, landedEvidence = true, existing.LandedEvidence
	}
	if opts.Landed {
		landed = true
		if strings.TrimSpace(opts.LandedEvidence) != "" {
			landedEvidence = opts.LandedEvidence
		}
		if strings.TrimSpace(landedEvidence) == "" {
			return q, fmt.Errorf("%w: landed requires landed_evidence", ErrInvalid)
		}
	}
	if landed && strings.TrimSpace(landedEvidence) == "" {
		if strings.TrimSpace(opts.LandedEvidence) != "" {
			landedEvidence = opts.LandedEvidence
		} else if existing != nil && existing.LandedEvidence != "" {
			landedEvidence = existing.LandedEvidence
		} else {
			landed = false
		}
	}
	q.Landed = landed
	q.LandedEvidence = clipText(strings.TrimSpace(landedEvidence), 2048)

	// Rating: explicit valid rating wins; otherwise derive from evaluation
	// score, capped to D for false-DONE/returned/sampling fail/RED.
	rating := normalizeRating(opts.Rating)
	if rating == "" {
		score := -1
		if hasEval {
			score = eval.Score
		}
		switch {
		case score >= 85:
			rating = "A"
		case score >= 70:
			rating = "B"
		case score >= 60:
			rating = "C"
		case score >= 0:
			rating = "D"
		case q.Outcome == OutcomeSettledVerified && q.Landed:
			rating = "B"
		case q.Outcome == OutcomeSettledVerified:
			rating = "C"
		default:
			rating = "D"
		}
		if q.FakeDone || q.Returned || (q.SamplingChecked && q.SamplingVerdict == "fail") || q.MachineGate == "RED" {
			rating = "D"
		}
	}
	q.Rating = rating

	ev := map[string]any{}
	if existing != nil {
		for k, v := range existing.Evidence {
			ev[k] = v
		}
	}
	for k, v := range opts.Evidence {
		ev[k] = v
	}
	if hasOutcome && outcome.Evidence != nil {
		ev["outcome"] = outcome.Evidence
	}
	if hasEval {
		ev["eval_verdict"] = eval.Verdict
		ev["eval_score"] = eval.Score
		ev["eval_failure_class"] = eval.FailureClass
	}
	ev["derived_at"] = nowMS
	q.Evidence = ev
	return q, nil
}

// RecordQualityAudit derives and upserts one lane's terminal audit row.
func (l *Ledger) RecordQualityAudit(ctx context.Context, laneID string, opts QualityAuditOptions) (QualityAudit, error) {
	laneID = strings.TrimSpace(laneID)
	if laneID == "" {
		return QualityAudit{}, fmt.Errorf("%w: lane_id required", ErrInvalid)
	}
	lane, err := l.Get(ctx, laneID)
	if err != nil {
		return QualityAudit{}, err
	}
	outcome, hasOutcome, err := l.GetOutcome(ctx, laneID)
	if err != nil {
		return QualityAudit{}, err
	}
	eval, hasEval, err := l.GetEvaluation(ctx, laneID)
	if err != nil {
		return QualityAudit{}, err
	}
	var existing *QualityAudit
	if prev, ok, gerr := l.GetQualityAudit(ctx, laneID); gerr == nil && ok {
		existing = &prev
	}
	if opts.Now.IsZero() {
		opts.Now = l.opts.Now()
	}
	q, err := DeriveQualityAudit(lane, outcome, hasOutcome, eval, hasEval, existing, opts)
	if err != nil {
		return QualityAudit{}, err
	}
	if err := l.SaveQualityAudit(ctx, q); err != nil {
		return QualityAudit{}, err
	}
	return q, nil
}

func scanQualityAudit(sc interface{ Scan(...any) error }) (QualityAudit, error) {
	var q QualityAudit
	var terminal, sampling, fake, returned, landed int
	var ev string
	err := sc.Scan(&q.LaneID, &q.Branch, &q.Head, &q.Model, &q.TaskClass, &q.LaneState,
		&terminal, &q.Outcome, &q.OutcomeMode, &q.RemoteState, &q.RemoteHead,
		&q.MachineGate, &q.GateMode, &q.GateExpiresAt,
		&sampling, &q.SamplingVerdict, &q.SamplingNote, &q.Rating,
		&fake, &q.FakeDoneReason, &returned, &q.ReturnReason,
		&landed, &q.LandedEvidence, &ev, &q.AuditedAt, &q.CreatedAt, &q.UpdatedAt)
	if err != nil {
		return QualityAudit{}, err
	}
	q.Terminal, q.SamplingChecked = terminal != 0, sampling != 0
	q.FakeDone, q.Returned, q.Landed = fake != 0, returned != 0, landed != 0
	q.Evidence = unmarshalMap(ev)
	return q, nil
}

// GetQualityAudit reads one audit row. A missing table/row is (zero,false,nil).
func (l *Ledger) GetQualityAudit(ctx context.Context, laneID string) (QualityAudit, bool, error) {
	row := l.store.SQL().QueryRowContext(ctx, `SELECT `+qualityAuditCols+` FROM lane_quality_audits WHERE lane_id=?`, laneID)
	q, err := scanQualityAudit(row)
	if errors.Is(err, sql.ErrNoRows) {
		return QualityAudit{}, false, nil
	}
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return QualityAudit{}, false, nil
		}
		return QualityAudit{}, false, fmt.Errorf("lanelledger: load quality audit: %w", err)
	}
	return q, true, nil
}

// ListQualityAudits returns audit rows newest first.
func (l *Ledger) ListQualityAudits(ctx context.Context, f QualityAuditFilter) ([]QualityAudit, error) {
	q := `SELECT ` + qualityAuditCols + ` FROM lane_quality_audits`
	var where []string
	var args []any
	if s := strings.TrimSpace(f.Outcome); s != "" {
		where = append(where, "outcome=?")
		args = append(args, s)
	}
	if s := strings.TrimSpace(f.MachineGate); s != "" {
		where = append(where, "machine_gate=?")
		args = append(args, NormalizeMachineGate(s))
	}
	if s := strings.TrimSpace(f.Model); s != "" {
		where = append(where, "model=?")
		args = append(args, s)
	}
	if s := strings.TrimSpace(f.TaskClass); s != "" {
		where = append(where, "task_class=?")
		args = append(args, s)
	}
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY audited_at DESC, lane_id ASC"
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := l.store.SQL().QueryContext(ctx, q, args...)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return nil, nil
		}
		return nil, fmt.Errorf("lanelledger: list quality audits: %w", err)
	}
	defer rows.Close()
	var out []QualityAudit
	for rows.Next() {
		item, err := scanQualityAudit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// SaveQualityAudit validates and upserts one terminal quality row.
func (l *Ledger) SaveQualityAudit(ctx context.Context, q QualityAudit) error {
	q.LaneID = strings.TrimSpace(q.LaneID)
	if q.LaneID == "" || len(q.LaneID) > 128 {
		return fmt.Errorf("%w: lane_id must be 1..128 bytes", ErrInvalid)
	}
	q.LaneState = CanonicalState(q.LaneState)
	q.MachineGate = NormalizeMachineGate(q.MachineGate)
	q.GateMode = normalizeGateMode(q.GateMode)
	q.SamplingVerdict = normalizeSamplingVerdict(q.SamplingVerdict, q.SamplingChecked)
	if r := normalizeRating(q.Rating); r != "" {
		q.Rating = r
	} else {
		q.Rating = "D"
	}
	q.OutcomeMode = outcomeMode(q.OutcomeMode)
	now := q.UpdatedAt
	if now == 0 {
		now = l.nowMS()
	}
	if q.AuditedAt <= 0 {
		q.AuditedAt = now
	}
	created := q.CreatedAt
	if created <= 0 {
		created = now
	}
	if q.Landed && strings.TrimSpace(q.LandedEvidence) == "" {
		return fmt.Errorf("%w: landed requires landed_evidence", ErrInvalid)
	}
	_, err := l.store.SQL().ExecContext(ctx, `INSERT INTO lane_quality_audits(`+qualityAuditCols+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(lane_id) DO UPDATE SET
			branch=excluded.branch,head=excluded.head,model=excluded.model,
			task_class=excluded.task_class,lane_state=excluded.lane_state,terminal=excluded.terminal,
			outcome=excluded.outcome,outcome_mode=excluded.outcome_mode,
			remote_state=excluded.remote_state,remote_head=excluded.remote_head,
			machine_gate=excluded.machine_gate,gate_mode=excluded.gate_mode,
			gate_expires_at=excluded.gate_expires_at,sampling_checked=excluded.sampling_checked,
			sampling_verdict=excluded.sampling_verdict,sampling_note=excluded.sampling_note,
			rating=excluded.rating,fake_done=excluded.fake_done,fake_done_reason=excluded.fake_done_reason,
			returned=excluded.returned,return_reason=excluded.return_reason,
			landed=excluded.landed,landed_evidence=excluded.landed_evidence,
			evidence_json=excluded.evidence_json,audited_at=excluded.audited_at,
			updated_at=excluded.updated_at`,
		q.LaneID, q.Branch, q.Head, q.Model, q.TaskClass, q.LaneState, boolInt(q.Terminal),
		q.Outcome, q.OutcomeMode, q.RemoteState, q.RemoteHead, q.MachineGate, q.GateMode, q.GateExpiresAt,
		boolInt(q.SamplingChecked), q.SamplingVerdict, q.SamplingNote, q.Rating,
		boolInt(q.FakeDone), q.FakeDoneReason, boolInt(q.Returned), q.ReturnReason,
		boolInt(q.Landed), q.LandedEvidence, marshalJSON(q.Evidence, "{}"),
		q.AuditedAt, created, now)
	if err != nil {
		return fmt.Errorf("lanelledger: save quality audit: %w", err)
	}
	return nil
}

func qualityAuditStableEqual(a, b QualityAudit) bool {
	a.AuditedAt, b.AuditedAt = 0, 0
	a.CreatedAt, b.CreatedAt = 0, 0
	a.UpdatedAt, b.UpdatedAt = 0, 0
	strip := func(m map[string]any) map[string]any {
		if m == nil {
			return nil
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			if k == "derived_at" {
				continue
			}
			cp[k] = v
		}
		return cp
	}
	a.Evidence, b.Evidence = strip(a.Evidence), strip(b.Evidence)
	return marshalJSON(a, "{}") == marshalJSON(b, "{}")
}

// ReconcileQualityAudits writes/refreshes terminal rows for every terminal
// lane in bridge.db. Non-terminal lanes are skipped (no terminal row yet).
func (l *Ledger) ReconcileQualityAudits(ctx context.Context, opts QualityReconcileOptions) (QualityReconcileResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Now.IsZero() {
		opts.Now = l.opts.Now()
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 5000
	}
	lanes, err := l.List(ctx, LaneFilter{Limit: limit})
	if err != nil {
		return QualityReconcileResult{}, err
	}
	res := QualityReconcileResult{}
	for _, lane := range lanes {
		state := CanonicalState(lane.State)
		if !isTerminalLaneState(state) {
			continue
		}
		res.Scanned++
		before, existed, _ := l.GetQualityAudit(ctx, lane.LaneID)
		q, rerr := l.RecordQualityAudit(ctx, lane.LaneID, QualityAuditOptions{Now: opts.Now})
		if rerr != nil {
			res.Errors = append(res.Errors, lane.LaneID+": "+rerr.Error())
			continue
		}
		if existed && qualityAuditStableEqual(before, q) {
			res.Unchanged++
		} else {
			res.Written++
		}
	}
	return res, nil
}

// WeeklyQualityReport executes the weekly-report SQL queries for false-DONE
// rate, return rate, shadow-overdue and landing rate over terminal rows.
func (l *Ledger) WeeklyQualityReport(ctx context.Context, opts QualityReportOptions) (QualityWeeklyReport, error) {
	now := opts.Now
	if now.IsZero() {
		now = l.opts.Now()
	}
	since := opts.Since
	if since <= 0 {
		since = 7 * 24 * time.Hour
	}
	nowMS := now.UnixMilli()
	rep := QualityWeeklyReport{
		GeneratedAt: nowMS,
		Since:       nowMS - since.Milliseconds(),
		WindowMS:    since.Milliseconds(),
		MachineGate: map[string]int{},
		Ratings:     map[string]int{},
	}
	db := l.store.SQL()
	var total, fake, returned, landed int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(fake_done),0),
		COALESCE(SUM(returned),0), COALESCE(SUM(landed),0)
		FROM lane_quality_audits WHERE terminal=1 AND audited_at >= ?`, rep.Since).
		Scan(&total, &fake, &returned, &landed); err != nil {
		return rep, fmt.Errorf("lanelledger: weekly quality aggregate: %w", err)
	}
	rep.TotalTerminal, rep.FalseDone, rep.Returned, rep.Landed = total, fake, returned, landed
	if total > 0 {
		rep.FalseDoneRate = float64(fake) / float64(total)
		rep.ReturnRate = float64(returned) / float64(total)
		rep.LandedRate = float64(landed) / float64(total)
	}
	var shadowTotal, shadowOverdue int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN gate_expires_at <= ? THEN 1 ELSE 0 END),0)
		FROM lane_quality_audits
		WHERE terminal=1 AND gate_mode='shadow' AND audited_at >= ?`, nowMS, rep.Since).
		Scan(&shadowTotal, &shadowOverdue); err != nil {
		return rep, fmt.Errorf("lanelledger: weekly shadow query: %w", err)
	}
	rep.ShadowTotal, rep.ShadowOverdue = shadowTotal, shadowOverdue
	if shadowTotal > 0 {
		rep.ShadowOverdueRate = float64(shadowOverdue) / float64(shadowTotal)
	}
	rows, err := db.QueryContext(ctx, `SELECT machine_gate, COUNT(*)
		FROM lane_quality_audits WHERE terminal=1 AND audited_at >= ? GROUP BY machine_gate`, rep.Since)
	if err != nil {
		return rep, fmt.Errorf("lanelledger: weekly gate query: %w", err)
	}
	for rows.Next() {
		var g string
		var n int
		if err := rows.Scan(&g, &n); err != nil {
			rows.Close()
			return rep, err
		}
		rep.MachineGate[g] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	rows, err = db.QueryContext(ctx, `SELECT rating, COUNT(*)
		FROM lane_quality_audits WHERE terminal=1 AND audited_at >= ? GROUP BY rating`, rep.Since)
	if err != nil {
		return rep, fmt.Errorf("lanelledger: weekly rating query: %w", err)
	}
	for rows.Next() {
		var r string
		var n int
		if err := rows.Scan(&r, &n); err != nil {
			rows.Close()
			return rep, err
		}
		rep.Ratings[r] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	rows, err = db.QueryContext(ctx, `SELECT
		COALESCE(NULLIF(model,''),'(unknown)'),
		COALESCE(NULLIF(task_class,''),'(unknown)'),
		COUNT(*), COALESCE(SUM(fake_done),0), COALESCE(SUM(returned),0), COALESCE(SUM(landed),0)
		FROM lane_quality_audits WHERE terminal=1 AND audited_at >= ?
		GROUP BY 1,2 ORDER BY 1,2`, rep.Since)
	if err != nil {
		return rep, fmt.Errorf("lanelledger: weekly group query: %w", err)
	}
	for rows.Next() {
		var g QualityGroupReport
		if err := rows.Scan(&g.Model, &g.TaskClass, &g.Total, &g.FalseDone, &g.Returned, &g.Landed); err != nil {
			rows.Close()
			return rep, err
		}
		if g.Total > 0 {
			g.FalseDoneRate = float64(g.FalseDone) / float64(g.Total)
			g.ReturnRate = float64(g.Returned) / float64(g.Total)
			g.LandedRate = float64(g.Landed) / float64(g.Total)
		}
		rep.Groups = append(rep.Groups, g)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return rep, err
	}
	rows.Close()
	return rep, nil
}
