package lanelledger

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/laneinbox"
)

// InboxResult summarizes one lane-inbox ingestion pass.
type InboxResult struct {
	Root      string `json:"root"`
	Available bool   `json:"available"`
	Scanned   int    `json:"scanned"`
	New       int    `json:"new_events"`
	Skipped   int    `json:"skipped_events"`
	Errors    int    `json:"errors"`
}

var inboxEventFileRe = regexp.MustCompile(`^(\d+)-([a-z]+)-(\d{8}T\d{6}Z)\.json$`)

type inboxPayload struct {
	EventID      string `json:"event_id"`
	ExternalID   string `json:"external_id"`
	Summary      string `json:"summary"`
	Branch       string `json:"branch"`
	Commit       string `json:"commit"`
	CommitRef    string `json:"commit_ref"`
	Head         string `json:"head"`
	Marker       string `json:"marker"`
	Trace        string `json:"trace"`
	FailureClass string `json:"failure_class"`
	Reason       string `json:"reason"`
	StopReason   string `json:"stop_reason"`
	Model        string `json:"model"`
	TaskClass    string `json:"task_class"`
}

// DefaultInboxRoot returns the configured lane-inbox root.
func DefaultInboxRoot() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_LANE_INBOX")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	legacy := filepath.Join(home, ".local", "state", "bridge", "lane-inbox")
	if st, err := os.Stat(legacy); err == nil && st.IsDir() {
		return legacy
	}
	return laneinbox.DefaultRoot()
}

// IngestInbox reads lane-inbox event files and records new events in the
// unified lane_inbox table, applying state/checkpoint/branch/marker/commit
// effects to lanes. Re-running is idempotent (PK/UNIQUE + INSERT OR IGNORE).
func (l *Ledger) IngestInbox(ctx context.Context, root string, since time.Time) (InboxResult, error) {
	if strings.TrimSpace(root) == "" {
		root = DefaultInboxRoot()
	}
	res := InboxResult{Root: root}
	if ctx == nil {
		ctx = context.Background()
	}
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return res, nil
	}
	res.Available = true
	entries, err := os.ReadDir(root)
	if err != nil {
		return res, fmt.Errorf("lanelledger: read inbox root: %w", err)
	}
	sinceMS := int64(0)
	if !since.IsZero() {
		sinceMS = since.UnixMilli()
	}
	for _, laneDir := range entries {
		if !laneDir.IsDir() || laneDir.Name() == "" {
			continue
		}
		laneID := laneDir.Name()
		if len(laneID) > 128 {
			if l, ok := l.getLaneByAlias(ctx, laneID); ok {
				laneID = l.LaneID
			} else {
				res.Errors++
				continue
			}
		}
		files, err := os.ReadDir(filepath.Join(root, laneDir.Name()))
		if err != nil {
			res.Errors++
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			m := inboxEventFileRe.FindStringSubmatch(f.Name())
			if m == nil {
				continue
			}
			res.Scanned++
			seq, _ := strconv.ParseInt(m[1], 10, 64)
			kind := m[2]
			if kind != "start" && kind != "milestone" && kind != "done" && kind != "blocked" {
				res.Skipped++
				continue
			}
			ts, perr := time.Parse("20060102T150405Z", m[3])
			createdAt := int64(0)
			if perr == nil {
				createdAt = ts.UnixMilli()
			}
			p := f.Name()
			full := filepath.Join(root, laneDir.Name(), p)
			if createdAt == 0 {
				if fi, err := f.Info(); err == nil {
					createdAt = fi.ModTime().UnixMilli()
				}
			}
			if sinceMS > 0 && createdAt > 0 && createdAt < sinceMS {
				continue
			}
			payload, payloadErr := readInboxPayload(full)
			if payloadErr != nil {
				res.Errors++
				continue
			}
			if payload.ExternalID == "" {
				payload.ExternalID = laneID
			}
			eventID := strings.TrimSpace(payload.EventID)
			if eventID == "" {
				eventID = fmt.Sprintf("%s#%d", laneID, seq)
			}
			summary := clipText(strings.TrimSpace(payload.Summary), 4000)
			marker := clipText(strings.TrimSpace(payload.Marker), 1024)
			branch := clipText(strings.TrimSpace(payload.Branch), 512)
			commit := strings.TrimSpace(payload.Commit)
			if commit == "" {
				commit = strings.TrimSpace(payload.CommitRef)
			}
			if commit == "" {
				commit = strings.TrimSpace(payload.Head)
			}
			res2, err := l.store.SQL().ExecContext(ctx, `INSERT OR IGNORE INTO lane_inbox(
				lane_id,seq,event_id,kind,external_id,summary,trace,branch,commit_ref,marker,created_at,read_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,0)`,
				clipText(laneID, 128), seq, clipText(eventID, 256), kind, clipText(payload.ExternalID, 256),
				summary, clipText(strings.TrimSpace(payload.Trace), 256), branch, clipText(commit, 128), marker, createdAt)
			if err != nil {
				res.Errors++
				continue
			}
			n, _ := res2.RowsAffected()
			if n == 0 {
				res.Skipped++
				continue
			}
			res.New++
			if err := l.applyInboxEvent(ctx, laneID, seq, kind, payload, summary, branch, commit, marker, createdAt); err != nil {
				res.Errors++
			}
		}
	}
	return res, nil
}

func (l *Ledger) getLaneByAlias(ctx context.Context, id string) (Lane, bool) {
	row := l.store.SQL().QueryRowContext(ctx, `SELECT `+laneCols+` FROM lanes WHERE dispatch_id=? OR external_id=? OR ticket_id=? LIMIT 1`, id, id, id)
	x, err := scanLane(row)
	if err != nil {
		return Lane{}, false
	}
	return x, true
}

func readInboxPayload(path string) (inboxPayload, error) {
	var p inboxPayload
	st, err := os.Stat(path)
	if err != nil {
		return p, err
	}
	if st.Size() > 1<<20 {
		return p, fmt.Errorf("inbox event too large")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(b, &p); err != nil {
		// Tolerant fallback: keep summary as raw text so an event is not lost.
		p.Summary = string(b)
		if len(p.Summary) > 4000 {
			p.Summary = p.Summary[:4000]
		}
	}
	return p, nil
}

func (l *Ledger) applyInboxEvent(ctx context.Context, laneID string, seq int64, kind string, p inboxPayload, summary, branch, commit, marker string, createdAt int64) error {
	now := l.nowMS()
	_, err := l.Get(ctx, laneID)
	if err != nil {
		if err != ErrNotFound {
			return err
		}
		st := StateRunning
		if kind == "blocked" {
			st = StateBlocked
		}
		in := RegisterInput{
			LaneID: laneID, State: st, ExternalID: p.ExternalID, Branch: branch,
			Marker: marker, Head: commit, Model: p.Model, TaskClass: p.TaskClass,
			LastError: summary, Source: "", Metadata: map[string]any{"inbox_first_seq": seq},
		}
		if kind == "blocked" {
			fc := normalizeFailureClass(p.FailureClass)
			if fc == "" {
				fc = classifyFailure(strings.ToLower(summary+" "+p.Reason), 0, StateBlocked)
			}
			in.FailureClass = fc
		}
		if _, err := l.Register(ctx, in); err != nil {
			return err
		}
		// Fall through to record event evidence/checkpoint on the new lane.
	}
	_, err = l.touchLane(ctx, laneID, func(x *Lane) error {
		mergeStrings(&x.ExternalID, p.ExternalID)
		mergeStrings(&x.Branch, branch)
		mergeStrings(&x.Model, p.Model)
		mergeStrings(&x.TaskClass, p.TaskClass)
		if marker != "" && x.Marker == "" {
			x.Marker = marker
		}
		if commit != "" && x.Head == "" {
			x.Head = commit
		}
		x.Evidence = mergeMap(x.Evidence, map[string]any{
			"inbox_last_kind": kind, "inbox_last_seq": seq, "inbox_event_id": p.EventID,
			"inbox_summary": summary, "inbox_created_at": createdAt,
		})
		if branch != "" {
			x.Evidence["inbox_branch"] = branch
		}
		if commit != "" {
			x.Evidence["inbox_commit"] = commit
		}
		if marker != "" {
			x.Evidence["inbox_marker"] = marker
		}
		switch kind {
		case "start":
			x.Evidence["inbox_started"] = true
			if CanTransition(x.State, StateRunning) {
				x.State = StateRunning
			}
		case "milestone":
			x.CheckpointCount++
			x.Evidence["inbox_milestone"] = true
			if CanTransition(x.State, StateRunning) {
				x.State = StateRunning
			}
		case "done":
			x.Evidence["inbox_done"] = true
			if CanTransition(x.State, StateRunning) && (x.State == StateBlocked || x.State == StateStalled) {
				x.State = StateRunning
			}
		case "blocked":
			x.Evidence["inbox_blocked"] = true
			x.Evidence["blocked_summary"] = summary
			fc := normalizeFailureClass(p.FailureClass)
			if fc == "" {
				fc = classifyFailure(strings.ToLower(summary+" "+p.Reason), x.ContextPeak, StateBlocked)
			}
			x.FailureClass = fc
			mergeStrings(&x.LastError, summary)
			if CanTransition(x.State, StateBlocked) {
				x.State = StateBlocked
				if x.FinishedAt == 0 {
					x.FinishedAt = now
				}
			}
		}
		x.StateLabel = StateLabel(x.State)
		x.UpdatedAt = maxInt64(x.UpdatedAt, now)
		return nil
	})
	return err
}
