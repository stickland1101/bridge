package bridgedb

// Task admission is the S2 bridge between the task-tracking state machine and
// dispatch: it filters the ready set, scores it, composes a batch with the
// cred > infrastructure > project precedence and an infrastructure floor, then
// either records a shadow decision or performs the state-machine claim CAS.
//
// The decision log is append-only and hash-chained. A round (claims + decision
// row + head advance) is one SQLite transaction, so SIGKILL can leave either
// all of it or none of it, never a claim without its decision.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	TaskSourceAdmission = "task-admission"

	TaskAdmissionModeShadow = "shadow"
	TaskAdmissionModeClaim  = "claim"

	TaskAdmissionOutcomeClaimed     = "claimed"
	TaskAdmissionOutcomeWouldClaim  = "would_claim"
	TaskAdmissionOutcomeNoCandidate = "no_candidate"
	TaskAdmissionOutcomeRaced       = "raced"

	TaskAdmissionCategoryCred           = "cred"
	TaskAdmissionCategoryInfrastructure = "infrastructure"
	TaskAdmissionCategoryProject        = "project"

	defaultTaskAdmissionLimit = 4
)

// TaskAdmissionMetadata is the small, task-owned admission vocabulary. It is
// read from metadata_json either at the top level (category, priority, ...) or
// under an "admission" object; flat keys win when both are present.
type TaskAdmissionMetadata struct {
	Category  string   `json:"category,omitempty"`
	Priority  int64    `json:"priority,omitempty"`
	ReadyAt   int64    `json:"ready_at,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
	Blocked   bool     `json:"blocked,omitempty"`
}

// TaskAdmissionCandidate is the replayable pre-claim snapshot of a queued task.
type TaskAdmissionCandidate struct {
	TaskID         string                `json:"task_id"`
	State          string                `json:"state"`
	Epoch          int64                 `json:"epoch"`
	ExecutorRole   string                `json:"executor_role"`
	ClaimOwner     string                `json:"claim_owner,omitempty"`
	ClaimExpiresAt int64                 `json:"claim_expires_at,omitempty"`
	CreatedAt      int64                 `json:"created_at"`
	SLADeadlineAt  int64                 `json:"sla_deadline_at,omitempty"`
	Metadata       TaskAdmissionMetadata `json:"metadata"`
	MetadataJSON   string                `json:"metadata_json,omitempty"`
	MetaError      string                `json:"meta_error,omitempty"`
	Ready          bool                  `json:"ready"`
	Reject         string                `json:"reject,omitempty"`
	Score          int64                 `json:"score,omitempty"`
}

// TaskAdmissionInputs is the complete, canonical input of a round. Replay
// recomputes the ready set, score and composition from this only.
type TaskAdmissionInputs struct {
	NowMS      int64                    `json:"now_ms"`
	Limit      int                      `json:"limit"`
	Mode       string                   `json:"mode"`
	Owner      string                   `json:"owner"`
	DoneTasks  []string                 `json:"done_tasks"`
	Candidates []TaskAdmissionCandidate `json:"candidates"`
}

// TaskAdmissionDecision is one composed slot. Token is returned to the caller
// but is deliberately stripped before decision_json is persisted.
type TaskAdmissionDecision struct {
	TaskID         string `json:"task_id"`
	Category       string `json:"category"`
	Score          int64  `json:"score"`
	Rank           int    `json:"rank"`
	FenceEpoch     int64  `json:"fence_epoch"`
	Claimed        bool   `json:"claimed"`
	ClaimTokenHash string `json:"claim_token_hash,omitempty"`
	ClaimOwner     string `json:"claim_owner,omitempty"`
	ClaimExpiresAt int64  `json:"claim_expires_at,omitempty"`
	Token          string `json:"token,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type TaskAdmissionRejection struct {
	TaskID string `json:"task_id"`
	Reason string `json:"reason"`
}

type TaskAdmissionCompositionConfig struct {
	Limit        int  `json:"limit"`
	InfraFloor   int  `json:"infra_floor"`
	InfraShareOK bool `json:"infra_share_ok"`
}

type TaskAdmissionDecisionLog struct {
	Ready    []string                       `json:"ready"`
	Selected []TaskAdmissionDecision        `json:"selected"`
	Rejected []TaskAdmissionRejection       `json:"rejected,omitempty"`
	Config   TaskAdmissionCompositionConfig `json:"config"`
}

// TaskAdmissionRound is the public read model of one decision-log row.
type TaskAdmissionRound struct {
	RoundID      int64                    `json:"round_id"`
	RoundKey     string                   `json:"round_key"`
	Mode         string                   `json:"mode"`
	Outcome      string                   `json:"outcome"`
	Limit        int                      `json:"limit"`
	SelectedN    int                      `json:"selected_n"`
	InfraN       int                      `json:"infra_n"`
	ClaimedN     int                      `json:"claimed_n"`
	Replayed     bool                     `json:"replayed,omitempty"`
	Decision     TaskAdmissionDecisionLog `json:"decision"`
	InputsJSON   string                   `json:"-"`
	DecisionJSON string                   `json:"-"`
	PrevHash     string                   `json:"prev_hash"`
	RoundHash    string                   `json:"round_hash"`
	CreatedAt    int64                    `json:"created_at"`
}

type TaskAdmissionOptions struct {
	Mode     string
	RoundKey string
	Owner    string
	Limit    int
	TTL      time.Duration
	NowMS    int64
}

type TaskAdmissionReplayResult struct {
	OK      bool     `json:"ok"`
	Rounds  int      `json:"rounds"`
	Claimed int      `json:"claimed"`
	Errors  []string `json:"errors,omitempty"`
}

type TaskAdmissionDiff struct {
	SinceMS       int64    `json:"since_ms"`
	Admission     []string `json:"admission"`
	Manual        []string `json:"manual"`
	Agreement     int      `json:"agreement"`
	Agree         []string `json:"agree"`
	AdmissionOnly []string `json:"admission_only"`
	ManualOnly    []string `json:"manual_only"`
	EpochMismatch []string `json:"epoch_mismatch,omitempty"`
}

var taskAdmissionCategoryRank = map[string]int{
	TaskAdmissionCategoryCred:           0,
	TaskAdmissionCategoryInfrastructure: 1,
	TaskAdmissionCategoryProject:        2,
}

// NormalizeTaskAdmissionCategory accepts the three S2 classes plus the common
// shorthand "infra". An empty class is a project task.
func NormalizeTaskAdmissionCategory(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "project", "repo", "general":
		return TaskAdmissionCategoryProject, true
	case "cred", "credential", "credentials", "credentialing":
		return TaskAdmissionCategoryCred, true
	case "infrastructure", "infra", "platform":
		return TaskAdmissionCategoryInfrastructure, true
	default:
		return "", false
	}
}

// ParseTaskAdmissionMetadata reads the admission vocabulary from task metadata.
func ParseTaskAdmissionMetadata(raw string) (TaskAdmissionMetadata, error) {
	var out TaskAdmissionMetadata
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return out, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &top); err != nil {
		return out, fmt.Errorf("%w: task metadata is not a JSON object", ErrInvalid)
	}
	merged := map[string]json.RawMessage{}
	if adm, ok := top["admission"]; ok {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(adm, &nested); err != nil {
			return out, fmt.Errorf("%w: admission metadata is not a JSON object", ErrInvalid)
		}
		for k, v := range nested {
			merged[k] = v
		}
	}
	for k, v := range top {
		if k != "admission" {
			merged[k] = v
		}
	}
	if v, ok := merged["category"]; ok {
		_ = json.Unmarshal(v, &out.Category)
	}
	if v, ok := merged["priority"]; ok {
		_ = json.Unmarshal(v, &out.Priority)
	}
	if v, ok := merged["ready_at"]; ok {
		if err := json.Unmarshal(v, &out.ReadyAt); err != nil {
			var s string
			if json.Unmarshal(v, &s) == nil {
				if ms, perr := parseAdmissionTimeMS(s); perr == nil {
					out.ReadyAt = ms
				}
			}
		}
	}
	if v, ok := merged["blocked"]; ok {
		_ = json.Unmarshal(v, &out.Blocked)
	}
	if v, ok := merged["depends_on"]; ok {
		deps, err := parseAdmissionDeps(v)
		if err != nil {
			return out, err
		}
		out.DependsOn = deps
	}
	out.DependsOn = normalizeAdmissionDeps(out.DependsOn)
	if out.Category != "" {
		if cat, ok := NormalizeTaskAdmissionCategory(out.Category); ok {
			out.Category = cat
		}
	}
	if out.Priority > 1_000_000 {
		out.Priority = 1_000_000
	}
	if out.Priority < -1_000_000 {
		out.Priority = -1_000_000
	}
	if out.ReadyAt < 0 {
		out.ReadyAt = 0
	}
	return out, nil
}

func parseAdmissionTimeMS(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, fmt.Errorf("%w: ready_at is neither unix ms nor RFC3339", ErrInvalid)
	}
	return t.UnixMilli(), nil
}

func parseAdmissionDeps(raw json.RawMessage) ([]string, error) {
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if strings.TrimSpace(s) == "" {
			return nil, nil
		}
		return strings.Split(s, ","), nil
	}
	return nil, fmt.Errorf("%w: depends_on must be a string list or comma string", ErrInvalid)
}

func normalizeAdmissionDeps(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, d := range in {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// TaskAdmissionScore is deterministic and integer-only. Priority dominates,
// then the class weight; age and SLA urgency break ties and provide aging.
func TaskAdmissionScore(c TaskAdmissionCandidate, nowMS int64) int64 {
	weight := int64(1000)
	switch c.Metadata.Category {
	case TaskAdmissionCategoryCred:
		weight = 3000
	case TaskAdmissionCategoryInfrastructure:
		weight = 2000
	case TaskAdmissionCategoryProject:
		weight = 1000
	}
	score := c.Metadata.Priority*10000 + weight
	ageMin := int64(0)
	if nowMS > c.CreatedAt && c.CreatedAt > 0 {
		ageMin = (nowMS - c.CreatedAt) / 60000
	}
	if ageMin > 240 {
		ageMin = 240
	}
	if ageMin > 0 {
		score += ageMin
	}
	if c.SLADeadlineAt > 0 {
		remainMin := (c.SLADeadlineAt - nowMS) / 60000
		switch {
		case remainMin <= 0:
			score += 480
		case remainMin < 480:
			score += 480 - remainMin
		}
	}
	return score
}

func taskAdmissionLess(a, b TaskAdmissionCandidate) bool {
	ra, rb := taskAdmissionCategoryRank[a.Metadata.Category], taskAdmissionCategoryRank[b.Metadata.Category]
	if ra != rb {
		return ra < rb
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.TaskID < b.TaskID
}

// ComposeTaskAdmission applies the S2 mix rule:
//   - order by class precedence (cred, infrastructure, project), score desc, id;
//   - when infrastructure candidates exist, the selected set must contain at
//     least ceil(n/2) infrastructure tasks. The batch is shrunk to at most
//     2*infra_available so the floor is always satisfiable.
func ComposeTaskAdmission(ready []TaskAdmissionCandidate, limit int) []TaskAdmissionCandidate {
	if limit <= 0 {
		limit = defaultTaskAdmissionLimit
	}
	if len(ready) == 0 {
		return nil
	}
	scored := append([]TaskAdmissionCandidate(nil), ready...)
	n := limit
	if len(scored) < n {
		n = len(scored)
	}
	infra := make([]TaskAdmissionCandidate, 0)
	for _, c := range scored {
		if c.Metadata.Category == TaskAdmissionCategoryInfrastructure {
			infra = append(infra, c)
		}
	}
	sort.SliceStable(infra, func(i, j int) bool { return taskAdmissionLess(infra[i], infra[j]) })
	floor := 0
	if len(infra) > 0 {
		if maxN := 2 * len(infra); n > maxN {
			n = maxN
		}
		floor = (n + 1) / 2
		if floor > len(infra) {
			floor = len(infra)
		}
	}
	selected := make([]TaskAdmissionCandidate, 0, n)
	taken := map[string]bool{}
	for i := 0; i < floor; i++ {
		selected = append(selected, infra[i])
		taken[infra[i].TaskID] = true
	}
	ordered := append([]TaskAdmissionCandidate(nil), scored...)
	sort.SliceStable(ordered, func(i, j int) bool { return taskAdmissionLess(ordered[i], ordered[j]) })
	for _, c := range ordered {
		if len(selected) >= n {
			break
		}
		if taken[c.TaskID] {
			continue
		}
		selected = append(selected, c)
		taken[c.TaskID] = true
	}
	sort.SliceStable(selected, func(i, j int) bool { return taskAdmissionLess(selected[i], selected[j]) })
	return selected
}

func taskAdmissionInfraCount(sel []TaskAdmissionCandidate) int {
	n := 0
	for _, c := range sel {
		if c.Metadata.Category == TaskAdmissionCategoryInfrastructure {
			n++
		}
	}
	return n
}

func buildTaskAdmissionInputs(nowMS int64, limit int, mode, owner string, done []string, cands []TaskAdmissionCandidate) TaskAdmissionInputs {
	in := TaskAdmissionInputs{NowMS: nowMS, Limit: limit, Mode: mode, Owner: owner, DoneTasks: done, Candidates: cands}
	doneSet := map[string]bool{}
	for _, d := range done {
		doneSet[d] = true
	}
	for i := range in.Candidates {
		c := &in.Candidates[i]
		c.Ready = false
		c.Reject = ""
		if strings.TrimSpace(c.MetadataJSON) != "" {
			md, err := ParseTaskAdmissionMetadata(c.MetadataJSON)
			if err != nil {
				c.MetaError = "invalid_metadata"
				c.Metadata = TaskAdmissionMetadata{}
			} else {
				c.MetaError = ""
				c.Metadata = md
			}
		}
		if c.Metadata.Category == "" {
			c.Metadata.Category = TaskAdmissionCategoryProject
		}
		if cat, ok := NormalizeTaskAdmissionCategory(c.Metadata.Category); ok {
			c.Metadata.Category = cat
		}
		switch {
		case c.State != TaskStateQueued:
			c.Reject = "not_queued"
		case c.ExecutorRole != "authority":
			c.Reject = "demoted"
		case c.MetaError != "":
			c.Reject = c.MetaError
		case c.Metadata.Blocked:
			c.Reject = "blocked"
		case c.Metadata.ReadyAt > nowMS:
			c.Reject = "not_ready"
		default:
			missing := ""
			for _, d := range c.Metadata.DependsOn {
				if !doneSet[d] {
					missing = d
					break
				}
			}
			if missing != "" {
				c.Reject = "depends_on:" + missing
			} else if _, ok := NormalizeTaskAdmissionCategory(c.Metadata.Category); !ok {
				c.Reject = "invalid_category"
			} else {
				c.Ready = true
			}
		}
		c.Score = TaskAdmissionScore(*c, nowMS)
	}
	return in
}

func taskAdmissionReady(in TaskAdmissionInputs) ([]TaskAdmissionCandidate, []TaskAdmissionRejection) {
	ready := make([]TaskAdmissionCandidate, 0)
	rejected := make([]TaskAdmissionRejection, 0)
	for _, c := range in.Candidates {
		if c.Ready {
			ready = append(ready, c)
		} else if c.Reject != "" {
			rejected = append(rejected, TaskAdmissionRejection{TaskID: c.TaskID, Reason: c.Reject})
		}
	}
	sort.SliceStable(ready, func(i, j int) bool { return taskAdmissionLess(ready[i], ready[j]) })
	sort.SliceStable(rejected, func(i, j int) bool { return rejected[i].TaskID < rejected[j].TaskID })
	return ready, rejected
}

func taskAdmissionIDs(cands []TaskAdmissionCandidate) []string {
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.TaskID
	}
	return out
}

func taskAdmissionDecisionIDs(dec []TaskAdmissionDecision) []string {
	out := make([]string, len(dec))
	for i, d := range dec {
		out[i] = d.TaskID
	}
	return out
}

func taskAdmissionHash(prev, inputs, decision string) string {
	h := sha256.Sum256([]byte(prev + "\n" + inputs + "\n" + decision))
	return hex.EncodeToString(h[:])
}

func mustAdmissionJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// AdmitTasks runs one admission round. RoundKey is the idempotency key: a
// retry of a committed round returns the stored round instead of claiming
// again. The whole round is one transaction.
func (s *Store) AdmitTasks(ctx context.Context, opts TaskAdmissionOptions) (TaskAdmissionRound, error) {
	opts.Mode = strings.TrimSpace(opts.Mode)
	if opts.Mode == "" {
		opts.Mode = TaskAdmissionModeShadow
	}
	if opts.Mode != TaskAdmissionModeShadow && opts.Mode != TaskAdmissionModeClaim {
		return TaskAdmissionRound{}, fmt.Errorf("%w: admission mode must be shadow or claim", ErrInvalid)
	}
	opts.RoundKey = strings.TrimSpace(opts.RoundKey)
	if opts.RoundKey == "" {
		return TaskAdmissionRound{}, fmt.Errorf("%w: admission round key is required", ErrInvalid)
	}
	if len(opts.RoundKey) > 256 {
		return TaskAdmissionRound{}, fmt.Errorf("%w: admission round key too long", ErrInvalid)
	}
	opts.Owner = clipTaskText(strings.TrimSpace(opts.Owner), 128)
	if opts.Owner == "" {
		opts.Owner = "task-admission"
	}
	if opts.Limit <= 0 {
		opts.Limit = defaultTaskAdmissionLimit
	}
	if opts.TTL <= 0 {
		opts.TTL = defaultTaskClaimTTL
	}
	if opts.NowMS <= 0 {
		opts.NowMS = s.nowMS()
	}
	const maxAttempts = 8
	delay := 10 * time.Millisecond
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		round, err := s.admitOnce(ctx, opts)
		if err == nil {
			return round, nil
		}
		lastErr = err
		if !isTaskAdmissionBusy(err) || attempt == maxAttempts {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return TaskAdmissionRound{}, ctx.Err()
		case <-timer.C:
		}
		if delay < 500*time.Millisecond {
			delay *= 2
		}
	}
	return TaskAdmissionRound{}, lastErr
}

func (s *Store) admitOnce(ctx context.Context, opts TaskAdmissionOptions) (TaskAdmissionRound, error) {
	var out TaskAdmissionRound
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		existing, err := getTaskAdmissionRoundByKey(ctx, tx, opts.RoundKey)
		if err == nil {
			existing.Replayed = true
			out = existing
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		// Take the write lock and the hash-chain position in one place. A
		// concurrent round either commits first (we retry on BUSY_SNAPSHOT) or
		// waits for us; the head CAS below makes a fork impossible.
		if _, err := tx.ExecContext(ctx, `UPDATE task_admission_head SET updated_at=? WHERE id=1`, opts.NowMS); err != nil {
			return err
		}
		var prevID int64
		var prevHash string
		if err := tx.QueryRowContext(ctx, `SELECT last_round_id, last_hash FROM task_admission_head WHERE id=1`).Scan(&prevID, &prevHash); err != nil {
			return err
		}

		done := make([]string, 0)
		rows, err := tx.QueryContext(ctx, `SELECT task_id FROM tasks WHERE state='done' ORDER BY task_id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			done = append(done, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}

		cands := make([]TaskAdmissionCandidate, 0)
		rows, err = tx.QueryContext(ctx, `SELECT task_id,state,epoch,executor_role,claim_owner,claim_expires_at,created_at,sla_deadline_at,metadata_json
			FROM tasks WHERE state='queued' AND executor_role='authority' ORDER BY task_id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var c TaskAdmissionCandidate
			var meta string
			if err := rows.Scan(&c.TaskID, &c.State, &c.Epoch, &c.ExecutorRole, &c.ClaimOwner, &c.ClaimExpiresAt, &c.CreatedAt, &c.SLADeadlineAt, &meta); err != nil {
				rows.Close()
				return err
			}
			c.MetadataJSON = meta
			cands = append(cands, c)
		}
		if err := rows.Close(); err != nil {
			return err
		}

		inputs := buildTaskAdmissionInputs(opts.NowMS, opts.Limit, opts.Mode, opts.Owner, done, cands)
		ready, rejected := taskAdmissionReady(inputs)
		selected := ComposeTaskAdmission(ready, opts.Limit)
		infraN := taskAdmissionInfraCount(selected)
		infraFloor := (len(selected) + 1) / 2
		infraAvailable := 0
		for _, c := range ready {
			if c.Metadata.Category == TaskAdmissionCategoryInfrastructure {
				infraAvailable++
			}
		}
		shareOK := true
		if infraAvailable > 0 {
			shareOK = infraN >= infraFloor
		}
		log := TaskAdmissionDecisionLog{
			Ready:    taskAdmissionIDs(ready),
			Selected: make([]TaskAdmissionDecision, 0, len(selected)),
			Rejected: rejected,
			Config: TaskAdmissionCompositionConfig{
				Limit: opts.Limit, InfraFloor: infraFloor, InfraShareOK: shareOK,
			},
		}

		claimedN := 0
		for rank, cand := range selected {
			d := TaskAdmissionDecision{
				TaskID: cand.TaskID, Category: cand.Metadata.Category, Score: cand.Score,
				Rank: rank + 1, FenceEpoch: cand.Epoch + 1,
			}
			if opts.Mode == TaskAdmissionModeClaim {
				token, hash, terr := newTaskClaimToken()
				if terr != nil {
					return terr
				}
				expires := opts.NowMS + opts.TTL.Milliseconds()
				res, cerr := tx.ExecContext(ctx,
					`UPDATE tasks SET state='claimed', claim_token_hash=?, claim_owner=?, claim_expires_at=?, epoch=epoch+1, updated_at=?
					 WHERE task_id=? AND state='queued' AND epoch=? AND claim_token_hash='' AND executor_role='authority'`,
					hash, opts.Owner, expires, opts.NowMS, cand.TaskID, cand.Epoch)
				if cerr != nil {
					return cerr
				}
				n, _ := res.RowsAffected()
				if n == 1 {
					if err := appendTaskEventTx(ctx, tx, cand.TaskID, TaskEventClaimed, TaskStateQueued, TaskStateClaimed, TaskSourceAdmission,
						"admitted by "+opts.Owner, taskEventPayload(map[string]any{
							"owner": opts.Owner, "epoch": cand.Epoch + 1, "expires_at": expires, "round_key": opts.RoundKey,
							"category": cand.Metadata.Category, "score": cand.Score}), opts.NowMS); err != nil {
						return err
					}
					d.Claimed = true
					d.ClaimTokenHash = hash
					d.ClaimOwner = opts.Owner
					d.ClaimExpiresAt = expires
					d.Token = token
					claimedN++
				} else {
					d.Reason = "cas_raced"
				}
			}
			log.Selected = append(log.Selected, d)
		}

		outcome := TaskAdmissionOutcomeNoCandidate
		switch {
		case len(log.Selected) == 0:
			outcome = TaskAdmissionOutcomeNoCandidate
		case opts.Mode == TaskAdmissionModeShadow:
			outcome = TaskAdmissionOutcomeWouldClaim
		case claimedN > 0:
			outcome = TaskAdmissionOutcomeClaimed
		default:
			outcome = TaskAdmissionOutcomeRaced
		}

		inputsJSON := mustAdmissionJSON(inputs)
		persisted := log
		persisted.Selected = append([]TaskAdmissionDecision(nil), log.Selected...)
		for i := range persisted.Selected {
			persisted.Selected[i].Token = ""
		}
		decisionJSON := mustAdmissionJSON(persisted)
		roundHash := taskAdmissionHash(prevHash, inputsJSON, decisionJSON)
		res, err := tx.ExecContext(ctx,
			`INSERT INTO task_admission_rounds(round_key,mode,outcome,limit_n,selected_n,infra_n,claimed_n,inputs_json,decision_json,prev_hash,round_hash,created_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			opts.RoundKey, opts.Mode, outcome, opts.Limit, len(log.Selected), infraN, claimedN,
			inputsJSON, decisionJSON, prevHash, roundHash, opts.NowMS)
		if err != nil {
			return err
		}
		roundID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		hres, err := tx.ExecContext(ctx, `UPDATE task_admission_head SET last_round_id=?, last_hash=?, updated_at=? WHERE id=1 AND last_round_id=? AND last_hash=?`,
			roundID, roundHash, opts.NowMS, prevID, prevHash)
		if err != nil {
			return err
		}
		if n, _ := hres.RowsAffected(); n != 1 {
			return fmt.Errorf("%w: admission hash-chain head moved", ErrConflict)
		}
		out = TaskAdmissionRound{
			RoundID: roundID, RoundKey: opts.RoundKey, Mode: opts.Mode, Outcome: outcome,
			Limit: opts.Limit, SelectedN: len(log.Selected), InfraN: infraN, ClaimedN: claimedN,
			Decision: log, InputsJSON: inputsJSON, DecisionJSON: decisionJSON,
			PrevHash: prevHash, RoundHash: roundHash, CreatedAt: opts.NowMS,
		}
		return nil
	})
	return out, err
}

func isTaskAdmissionBusy(err error) bool {
	if err == nil {
		return false
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		switch coded.Code() & 0xff {
		case 5, 6: // SQLITE_BUSY, SQLITE_LOCKED
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") || strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database table is locked")
}

const taskAdmissionRoundCols = `round_id,round_key,mode,outcome,limit_n,selected_n,infra_n,claimed_n,inputs_json,decision_json,prev_hash,round_hash,created_at`

func scanTaskAdmissionRound(sc interface{ Scan(...any) error }) (TaskAdmissionRound, error) {
	var r TaskAdmissionRound
	if err := sc.Scan(&r.RoundID, &r.RoundKey, &r.Mode, &r.Outcome, &r.Limit, &r.SelectedN, &r.InfraN, &r.ClaimedN,
		&r.InputsJSON, &r.DecisionJSON, &r.PrevHash, &r.RoundHash, &r.CreatedAt); err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(r.DecisionJSON), &r.Decision); err != nil {
		return r, fmt.Errorf("bridgedb: decode admission decision %d: %w", r.RoundID, err)
	}
	return r, nil
}

func getTaskAdmissionRoundByKey(ctx context.Context, q taskQueryer, key string) (TaskAdmissionRound, error) {
	r, err := scanTaskAdmissionRound(q.QueryRowContext(ctx, `SELECT `+taskAdmissionRoundCols+` FROM task_admission_rounds WHERE round_key=?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return TaskAdmissionRound{}, ErrNotFound
	}
	return r, err
}

// ListTaskAdmissionRounds returns newest rounds first.
func (s *Store) ListTaskAdmissionRounds(ctx context.Context, limit int) ([]TaskAdmissionRound, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskAdmissionRoundCols+` FROM task_admission_rounds ORDER BY round_id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskAdmissionRound, 0)
	for rows.Next() {
		r, err := scanTaskAdmissionRound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReplayTaskAdmission verifies the hash chain and recomputes every round's
// ready set and composition from its persisted inputs. Claim outcomes that lost
// a CAS race are replayed as recorded (the race itself is not reproducible), but
// their fencing epoch and token hash are still checked for internal consistency.
func (s *Store) ReplayTaskAdmission(ctx context.Context) (TaskAdmissionReplayResult, error) {
	res := TaskAdmissionReplayResult{OK: true}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskAdmissionRoundCols+` FROM task_admission_rounds ORDER BY round_id`)
	if err != nil {
		return res, err
	}
	defer rows.Close()
	prevHash := ""
	prevID := int64(0)
	claimedSeen := map[string]bool{}
	for rows.Next() {
		r, err := scanTaskAdmissionRound(rows)
		if err != nil {
			return res, err
		}
		res.Rounds++
		addErr := func(format string, args ...any) {
			res.OK = false
			res.Errors = append(res.Errors, fmt.Sprintf("round %d: ", r.RoundID)+fmt.Sprintf(format, args...))
		}
		if r.PrevHash != prevHash {
			addErr("prev_hash=%s want %s", r.PrevHash, prevHash)
		}
		var in TaskAdmissionInputs
		if err := json.Unmarshal([]byte(r.InputsJSON), &in); err != nil {
			addErr("inputs_json: %v", err)
			prevHash, prevID = r.RoundHash, r.RoundID
			continue
		}
		rebuilt := buildTaskAdmissionInputs(in.NowMS, in.Limit, in.Mode, in.Owner, in.DoneTasks, append([]TaskAdmissionCandidate(nil), in.Candidates...))
		for i := range in.Candidates {
			a, b := in.Candidates[i], rebuilt.Candidates[i]
			if a.Ready != b.Ready || a.Reject != b.Reject || a.Score != b.Score ||
				a.Metadata.Category != b.Metadata.Category || a.Metadata.Priority != b.Metadata.Priority ||
				a.Metadata.ReadyAt != b.Metadata.ReadyAt || a.Metadata.Blocked != b.Metadata.Blocked ||
				strings.Join(a.Metadata.DependsOn, ",") != strings.Join(b.Metadata.DependsOn, ",") {
				addErr("candidate %s snapshot mismatch ready=%t/%t reject=%q/%q score=%d/%d", a.TaskID, a.Ready, b.Ready, a.Reject, b.Reject, a.Score, b.Score)
			}
		}
		ready, _ := taskAdmissionReady(rebuilt)
		selected := ComposeTaskAdmission(ready, in.Limit)
		if got, want := taskAdmissionDecisionIDs(r.Decision.Selected), taskAdmissionIDs(selected); !equalStrings(got, want) {
			addErr("selected=%v want %v", got, want)
		}
		if got, want := r.Decision.Ready, taskAdmissionIDs(ready); !equalStrings(got, want) {
			addErr("ready=%v want %v", got, want)
		}
		if want := taskAdmissionHash(r.PrevHash, r.InputsJSON, r.DecisionJSON); want != r.RoundHash {
			addErr("round_hash=%s want %s", r.RoundHash, want)
		}
		epochs := map[string]int64{}
		for _, c := range in.Candidates {
			epochs[c.TaskID] = c.Epoch
		}
		for _, d := range r.Decision.Selected {
			if !d.Claimed {
				continue
			}
			res.Claimed++
			if d.ClaimTokenHash == "" || d.ClaimOwner == "" || d.ClaimExpiresAt <= 0 {
				addErr("claimed %s missing token hash/owner/expiry", d.TaskID)
			}
			if want := epochs[d.TaskID] + 1; d.FenceEpoch != want {
				addErr("claimed %s fence=%d want %d", d.TaskID, d.FenceEpoch, want)
			}
			key := fmt.Sprintf("%s:%d", d.TaskID, d.FenceEpoch)
			if claimedSeen[key] {
				addErr("duplicate claimed fence %s", key)
			}
			claimedSeen[key] = true
		}
		prevHash, prevID = r.RoundHash, r.RoundID
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	var headID int64
	var headHash string
	if err := s.db.QueryRowContext(ctx, `SELECT last_round_id,last_hash FROM task_admission_head WHERE id=1`).Scan(&headID, &headHash); err != nil {
		res.OK = false
		res.Errors = append(res.Errors, "head: "+err.Error())
		return res, nil
	}
	if headID != prevID || headHash != prevHash {
		res.OK = false
		res.Errors = append(res.Errors, fmt.Sprintf("head=(%d,%s) want (%d,%s)", headID, headHash, prevID, prevHash))
	}
	return res, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// DiffTaskAdmission compares admission intents (shadow would-claim plus real
// claim decisions) with manual keeper claims recorded in task_events.
func (s *Store) DiffTaskAdmission(ctx context.Context, sinceMS int64) (TaskAdmissionDiff, error) {
	res := TaskAdmissionDiff{SinceMS: sinceMS}
	admission := map[string]int64{}
	rows, err := s.db.QueryContext(ctx, `SELECT decision_json FROM task_admission_rounds WHERE created_at>=? ORDER BY round_id`, sinceMS)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return res, err
		}
		var dec TaskAdmissionDecisionLog
		if err := json.Unmarshal([]byte(raw), &dec); err != nil {
			rows.Close()
			return res, err
		}
		for _, d := range dec.Selected {
			if _, ok := admission[d.TaskID]; !ok {
				admission[d.TaskID] = d.FenceEpoch
			}
		}
	}
	if err := rows.Close(); err != nil {
		return res, err
	}
	manual := map[string]int64{}
	rows, err = s.db.QueryContext(ctx, `SELECT task_id,payload_json FROM task_events WHERE kind='claimed' AND source<>? AND created_at>=? ORDER BY created_at,event_id`, TaskSourceAdmission, sinceMS)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var taskID, payload string
		if err := rows.Scan(&taskID, &payload); err != nil {
			rows.Close()
			return res, err
		}
		var p map[string]any
		_ = json.Unmarshal([]byte(payload), &p)
		epoch := int64(0)
		switch v := p["epoch"].(type) {
		case float64:
			epoch = int64(v)
		case int64:
			epoch = v
		}
		if _, ok := manual[taskID]; !ok {
			manual[taskID] = epoch
		}
	}
	if err := rows.Close(); err != nil {
		return res, err
	}
	for id := range admission {
		res.Admission = append(res.Admission, id)
	}
	for id := range manual {
		res.Manual = append(res.Manual, id)
	}
	sort.Strings(res.Admission)
	sort.Strings(res.Manual)
	for _, id := range res.Admission {
		if _, ok := manual[id]; ok {
			res.Agreement++
			res.Agree = append(res.Agree, id)
			if a, m := admission[id], manual[id]; a > 0 && m > 0 && a != m {
				res.EpochMismatch = append(res.EpochMismatch, fmt.Sprintf("%s:admission=%d manual=%d", id, a, m))
			}
		} else {
			res.AdmissionOnly = append(res.AdmissionOnly, id)
		}
	}
	for _, id := range res.Manual {
		if _, ok := admission[id]; !ok {
			res.ManualOnly = append(res.ManualOnly, id)
		}
	}
	sort.Strings(res.EpochMismatch)
	return res, nil
}
