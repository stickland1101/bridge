package lanelledger

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// MarkdownOptions selects the ledger view. View is running|abnormal|all.
type MarkdownOptions struct {
	View  string
	Limit int
}

// ExportMarkdown writes the LANE-LEDGER markdown view consumed by humans and
// the keeper. It is read-only and uses the same Snapshot as the JSON API.
func (l *Ledger) ExportMarkdown(ctx context.Context, w io.Writer, opts MarkdownOptions) (int, error) {
	view := strings.ToLower(strings.TrimSpace(opts.View))
	if view == "" {
		view = "all"
	}
	if opts.Limit <= 0 || opts.Limit > 5000 {
		opts.Limit = 500
	}
	snap, err := l.Snapshot(ctx)
	if err != nil {
		return 0, err
	}
	now := time.UnixMilli(snap.GeneratedAt)
	lines := []string{
		"# LANE-LEDGER",
		"",
		fmt.Sprintf("- generated_at: `%s`", now.UTC().Format(time.RFC3339)),
		fmt.Sprintf("- db: `%s`", snap.Path),
		fmt.Sprintf("- total=%d running_live=%d abnormal=%d overdue=%d candidate_strict_growth=%d",
			snap.Counts["total"], snap.Counts["running_live"], snap.Counts["abnormal"],
			snap.Counts["overdue"], snap.Counts["candidate_strict_growth"]),
		"",
	}
	running := make([]Lane, 0)
	abnormal := make([]Lane, 0)
	for _, x := range snap.Lanes {
		if isAbnormalLane(x) {
			abnormal = append(abnormal, x)
			continue
		}
		if CanonicalState(x.State) == StateRunning {
			running = append(running, x)
		}
	}
	sort.Slice(running, func(i, j int) bool { return running[i].LaneID < running[j].LaneID })
	sort.Slice(abnormal, func(i, j int) bool { return abnormal[i].LaneID < abnormal[j].LaneID })
	n := 0
	writeSection := func(title string, lanes []Lane) {
		if len(lanes) > opts.Limit {
			lanes = lanes[:opts.Limit]
		}
		lines = append(lines, "## "+title, "")
		if len(lanes) == 0 {
			lines = append(lines, "_empty_", "")
			return
		}
		lines = append(lines, "| lane | state | branch | project | model | transcript | last activity | reason |")
		lines = append(lines, "|---|---|---|---|---|---:|---|---|")
		for _, x := range lanes {
			n++
			last := x.LastProgressAt
			if last == 0 {
				last = x.HeartbeatAt
			}
			if last == 0 {
				last = x.UpdatedAt
			}
			lines = append(lines, fmt.Sprintf("| `%s` | %s | %s | %s | %s | %d | %s | %s |",
				x.LaneID, nonEmpty(x.State), nonEmpty(x.Branch), nonEmpty(firstOf(x.Repo, x.Folder)),
				nonEmpty(x.Model), x.HeartbeatBytes, ageString(now, last), nonEmpty(firstOf(x.FailureClass, x.LastError))))
		}
		lines = append(lines, "")
	}
	switch view {
	case "running":
		writeSection("运行中", running)
	case "abnormal":
		writeSection("异常", abnormal)
	default:
		writeSection("运行中", running)
		writeSection("异常", abnormal)
	}
	body := strings.Join(lines, "\n")
	if _, err := io.WriteString(w, body); err != nil {
		return n, err
	}
	return n, nil
}

func isAbnormalLane(x Lane) bool {
	switch CanonicalState(x.State) {
	case StateStalled, StateBlocked, StateAbandoned:
		return true
	}
	switch x.FailureClass {
	case "zombie", "silent_length", "no_external", "merge_overdue", "merge_overdue_p0":
		return true
	}
	return false
}

func nonEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "UNKNOWN"
	}
	return s
}

func firstOf(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func ageString(now time.Time, ms int64) string {
	if ms <= 0 {
		return "UNKNOWN"
	}
	d := now.Sub(time.UnixMilli(ms))
	if d < 0 {
		d = 0
	}
	return d.Round(time.Second).String()
}
