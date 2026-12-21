package lanelledger

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// BackfillOptions controls the read-only 7-day historical backfill.
type BackfillOptions struct {
	Now            time.Time
	Since          time.Time
	CodegDB        string
	TranscriptRoot string
	InboxRoot      string
	StallAfter     time.Duration
	SkipInbox      bool
	GitTimeout     time.Duration
}

// BackfillResult summarizes a backfill run.
type BackfillResult struct {
	Available  bool        `json:"available"`
	Source     string      `json:"source,omitempty"`
	Reason     string      `json:"reason,omitempty"`
	Since      int64       `json:"since_ms,omitempty"`
	Scanned    int         `json:"scanned"`
	Imported   int         `json:"imported"`
	Updated    int         `json:"updated"`
	Unchanged  int         `json:"unchanged"`
	Evaluated  int         `json:"evaluated"`
	Errors     int         `json:"errors"`
	Inbox      InboxResult `json:"inbox"`
	SkipReason string      `json:"skip_reason,omitempty"`
}

func DefaultCodegDBPath() string {
	if v := strings.TrimSpace(os.Getenv("CODEG_DB")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, ".local", "share", "codeg", "codeg.db")
}

// Backfill imports the last 7 days of codeg conversations (read-only source),
// matches transcripts and lane inbox events, and evaluates the resulting lanes
// idempotently. Missing sources yield an available=false result, not an error.
func (l *Ledger) Backfill(ctx context.Context, opts BackfillOptions) (BackfillResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := opts.Now
	if now.IsZero() {
		now = l.statNow()
	}
	if opts.Since.IsZero() {
		opts.Since = now.Add(-7 * 24 * time.Hour)
	}
	if opts.StallAfter <= 0 {
		opts.StallAfter = DefaultStallAfter
	}
	if opts.CodegDB == "" {
		opts.CodegDB = DefaultCodegDBPath()
	}
	if opts.TranscriptRoot == "" {
		opts.TranscriptRoot = DefaultTranscriptRoot()
	}
	if opts.InboxRoot == "" {
		opts.InboxRoot = DefaultInboxRoot()
	}
	res := BackfillResult{Source: opts.CodegDB, Since: opts.Since.UnixMilli()}

	if !opts.SkipInbox {
		in, err := l.IngestInbox(ctx, opts.InboxRoot, opts.Since)
		if err != nil {
			res.Errors++
		}
		res.Inbox = in
	}

	st, err := os.Stat(opts.CodegDB)
	if err != nil || st.IsDir() {
		res.Available = false
		res.Reason = "codeg_db_missing"
		return res, nil
	}
	abs, err := filepath.Abs(opts.CodegDB)
	if err != nil {
		abs = opts.CodegDB
	}
	dsn := "file:" + filepath.ToSlash(abs) + "?mode=ro"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		res.Available = false
		res.Reason = "codeg_db_open_failed"
		return res, nil
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		res.Available = false
		res.Reason = "codeg_db_unreadable"
		return res, nil
	}
	table, cols, err := findCodegTable(ctx, db)
	if err != nil {
		res.Available = false
		res.Reason = "codeg_schema_unreadable"
		return res, nil
	}
	if table == "" {
		res.Available = false
		res.Reason = "codeg_conversations_missing"
		return res, nil
	}
	res.Available = true

	rows, err := db.QueryContext(ctx, `SELECT * FROM "`+strings.ReplaceAll(table, `"`, `""`)+`" LIMIT 5000`)
	if err != nil {
		res.Available = false
		res.Reason = "codeg_query_failed"
		return res, nil
	}
	defer rows.Close()
	index := indexTranscripts(opts.TranscriptRoot)
	sinceMS := opts.Since.UnixMilli()
	nowMS := now.UnixMilli()
	rowIdx := 0
	for rows.Next() {
		rowIdx++
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			res.Errors++
			continue
		}
		m := map[string]any{}
		for i, c := range cols {
			m[strings.ToLower(c)] = normalizeSQLValue(vals[i])
		}
		created := parseTimeMS(firstAny(m, "created_at", "createdat", "started_at", "startedat", "created_ms", "created", "timestamp", "time", "start_time"))
		updated := parseTimeMS(firstAny(m, "updated_at", "updatedat", "last_active_at", "last_active", "finished_at", "finishedat", "ended_at", "modified_at", "mtime"))
		if updated == 0 {
			updated = created
		}
		if created == 0 {
			created = updated
		}
		refTime := updated
		if refTime == 0 {
			refTime = created
		}
		if sinceMS > 0 && refTime > 0 && refTime < sinceMS {
			continue
		}
		res.Scanned++
		id := strAny(firstAny(m, "id", "conversation_id", "conversationid", "session_id", "sessionid", "uuid", "slug"))
		if id == "" {
			id = fmt.Sprintf("codeg-row-%d", rowIdx)
		}
		if len(id) > 120 {
			id = id[:120]
		}
		status := strings.ToLower(strings.TrimSpace(strAny(firstAny(m, "status", "state"))))
		state := mapCodegState(status)
		if (state == StateRunning || state == StateStalled) && refTime > 0 && nowMS-refTime >= opts.StallAfter.Milliseconds() {
			state = StateStalled
		}
		model := strAny(firstAny(m, "model", "model_id", "modelid", "model_name", "agent_model"))
		if model == "" {
			model = strAny(firstAny(m, "agent_type", "agent", "agent_id"))
		}
		taskClass := strAny(firstAny(m, "task_class", "taskclass", "kind", "category"))
		if taskClass == "" {
			taskClass = "codeg"
		}
		lane := Lane{
			LaneID: id,
			Branch: strAny(firstAny(m, "branch", "git_branch", "branch_name")),
			Marker: strAny(firstAny(m, "marker", "done_marker")),
			Repo:   strAny(firstAny(m, "repo", "repository", "project", "remote")),
			Folder: strAny(firstAny(m, "working_dir", "workingdir", "cwd", "folder", "project_path", "directory")),
			Model:  model, TaskClass: taskClass,
			SessionID:      strAny(firstAny(m, "session_id", "sessionid", "id")),
			ExternalID:     strAny(firstAny(m, "external_id", "externalid", "conversation_id")),
			DispatchID:     strAny(firstAny(m, "dispatch_id", "dispatchid")),
			TicketID:       strAny(firstAny(m, "ticket_id", "ticketid")),
			Head:           strAny(firstAny(m, "head_commit", "head_commit_sha", "head", "commit", "git_head")),
			TranscriptPath: strAny(firstAny(m, "transcript_path", "transcriptpath", "transcript", "transcript_file")),
		}
		if lane.ExternalID == "" {
			lane.ExternalID = id
		}
		if lane.TranscriptPath == "" {
			lane.TranscriptPath = l.laneTranscriptPath(opts.TranscriptRoot, index, lane)
		}
		if lane.Branch == "" || lane.Marker == "" {
			// Enrich from recommendation/delivery fields if the host DB stores
			// a JSON blob.
			if j := strAny(firstAny(m, "metadata", "metadata_json", "payload", "payload_json", "result_json")); strings.HasPrefix(strings.TrimSpace(j), "{") {
				jm := unmarshalMap(j)
				mergeStrings(&lane.Branch, strAny(jm["branch"]))
				mergeStrings(&lane.Marker, strAny(jm["marker"]))
				mergeStrings(&lane.Head, strAny(jm["head"]))
				mergeStrings(&lane.Repo, strAny(jm["repo"]))
			}
		}
		in := RegisterInput{
			LaneID: id, State: state, ExternalID: lane.ExternalID, Source: "external",
			Branch: lane.Branch, Marker: lane.Marker, Repo: lane.Repo, Folder: lane.Folder,
			Model: lane.Model, TaskClass: lane.TaskClass,
			TicketID: lane.TicketID, DispatchID: lane.DispatchID, SessionID: lane.SessionID,
			TranscriptPath: lane.TranscriptPath, Head: lane.Head,
			CreatedAt: unixOr(created, nowMS), UpdatedAt: unixOr(updated, unixOr(created, nowMS)),
			Metadata: map[string]any{"backfill": "codeg", "origin": filepath.Base(opts.CodegDB), "codeg_status": status, "codeg_table": table},
		}
		if state == StateSettled || state == StateMerged || state == StateDeployed {
			in.SettledAt = updated
			in.FinishedAt = updated
		} else if state == StateBlocked || state == StateAbandoned {
			in.FinishedAt = updated
		}
		if state == StateRunning || state == StateStalled || state == StateSettled {
			in.DispatchedAt = created
			in.QueuedAt = created
		} else {
			in.QueuedAt = created
		}
		if updated > 0 && created > 0 && updated > created {
			in.ContextPeak = 0
		}
		if status != "" {
			in.Metadata["codeg_status"] = status
		}
		if existing, gerr := l.Get(ctx, id); gerr == nil {
			if existing.State != "" && !CanTransition(existing.State, state) {
				in.State = ""
			}
			if in.FinishedAt == 0 {
				in.FinishedAt = existing.FinishedAt
			}
		}
		_, createdNew, changed, rerr := l.register(ctx, in)
		if rerr != nil {
			res.Errors++
			continue
		}
		switch {
		case createdNew:
			res.Imported++
		case changed:
			res.Updated++
		default:
			res.Unchanged++
		}
		// Evaluate every backfilled lane; EvaluateLane is a no-op when the
		// stored evaluation core is unchanged.
		if _, err := l.EvaluateLane(ctx, id, EvalOptions{Now: now, TranscriptRoot: opts.TranscriptRoot}); err != nil {
			res.Errors++
		} else {
			res.Evaluated++
		}
	}
	if err := rows.Err(); err != nil {
		res.Errors++
	}
	return res, nil
}

func unixOr(v, fallback int64) int64 {
	if v > 0 {
		return v
	}
	return fallback
}

func mapCodegState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "done", "success", "succeeded", "finished", "settled":
		return StateSettled
	case "failed", "fail", "error", "errored", "blocked", "expired":
		return StateBlocked
	case "cancelled", "canceled", "aborted", "abandoned", "deleted", "truncated":
		return StateAbandoned
	case "in_progress", "in-progress", "running", "active", "streaming", "started":
		return StateRunning
	case "queued", "pending", "created", "waiting":
		return StateQueued
	case "stalled", "idle", "interrupted", "unknown", "":
		return StateStalled
	default:
		return StateStalled
	}
}

func findCodegTable(ctx context.Context, db *sql.DB) (string, []string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return "", nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			names = append(names, n)
		}
	}
	rows.Close()
	candidates := []string{"conversations", "sessions", "acp_sessions", "codeg_sessions", "conversation"}
	chosen := ""
	for _, c := range candidates {
		for _, n := range names {
			if strings.EqualFold(n, c) {
				chosen = n
				break
			}
		}
		if chosen != "" {
			break
		}
	}
	if chosen == "" {
		for _, n := range names {
			ln := strings.ToLower(n)
			if strings.Contains(ln, "conversation") || strings.Contains(ln, "session") {
				chosen = n
				break
			}
		}
	}
	if chosen == "" {
		return "", nil, nil
	}
	crows, err := db.QueryContext(ctx, `PRAGMA table_info("`+strings.ReplaceAll(chosen, `"`, `""`)+`")`)
	if err != nil {
		return "", nil, err
	}
	defer crows.Close()
	var cols []string
	for crows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := crows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			cols = append(cols, name)
		}
	}
	return chosen, cols, crows.Err()
}

func normalizeSQLValue(v any) any {
	switch t := v.(type) {
	case []byte:
		return string(t)
	case time.Time:
		return t.UTC().Format(time.RFC3339Nano)
	}
	return v
}

func firstAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				continue
			}
			return v
		}
	}
	return nil
}

func strAny(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case []byte:
		return strings.TrimSpace(string(t))
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func parseTimeMS(v any) int64 {
	switch t := v.(type) {
	case nil:
		return 0
	case int64:
		return msOrSec(t)
	case int:
		return msOrSec(int64(t))
	case float64:
		return msOrSec(int64(t))
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return msOrSec(n)
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return msOrSec(int64(f))
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05"} {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts.UnixMilli()
			}
		}
	}
	return 0
}

func msOrSec(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if n < 1_000_000_000_000 {
		return n * 1000
	}
	return n
}
