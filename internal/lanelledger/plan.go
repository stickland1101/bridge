package lanelledger

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// ReconcileQueueItem is one un-dispatched queue entry in the PLAN comparison.
type ReconcileQueueItem struct {
	LaneID     string `json:"lane_id,omitempty"`
	TicketID   string `json:"ticket_id,omitempty"`
	DispatchID string `json:"dispatch_id,omitempty"`
	State      string `json:"state,omitempty"`
	Title      string `json:"title,omitempty"`
	InPlan     bool   `json:"in_plan"`
}

// ReconcileResult is the queue-vs-PLAN reconciliation report.
type ReconcileResult struct {
	PlanPath          string               `json:"plan_path,omitempty"`
	PlanAvailable     bool                 `json:"plan_available"`
	PlanItems         []string             `json:"plan_items"`
	QueueItems        []ReconcileQueueItem `json:"queue_items"`
	InPlanNotQueued   []string             `json:"in_plan_not_queued"`
	InQueueNotInPlan  []string             `json:"in_queue_not_in_plan"`
	QueuePendingCount int                  `json:"queue_pending_count"`
}

var planCheckboxRe = regexp.MustCompile(`^\s*[-*+]\s*\[( |x|X)\]\s*(.+?)\s*$`)

// ReconcilePlan compares un-dispatched lane_queue entries with pending items in
// a configurable PLAN file. A missing PLAN is an empty state (not an error).
func (l *Ledger) ReconcilePlan(ctx context.Context, planPath string) (ReconcileResult, error) {
	res := ReconcileResult{
		PlanPath:         planPath,
		PlanItems:        []string{},
		QueueItems:       []ReconcileQueueItem{},
		InPlanNotQueued:  []string{},
		InQueueNotInPlan: []string{},
	}
	if strings.TrimSpace(planPath) != "" {
		f, err := os.Open(planPath)
		if err == nil {
			defer f.Close()
			res.PlanAvailable = true
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 0, 32<<10), 1<<20)
			for sc.Scan() {
				m := planCheckboxRe.FindStringSubmatch(sc.Text())
				if m == nil {
					continue
				}
				if m[1] != " " {
					continue // completed item
				}
				item := clipText(strings.TrimSpace(m[2]), 500)
				if item != "" && len(res.PlanItems) < 1000 {
					res.PlanItems = append(res.PlanItems, item)
				}
			}
		}
	}
	entries, err := l.QueueEntriesFromUnified(ctx)
	if err != nil {
		return res, err
	}
	pending := make([]QueueEntry, 0)
	for _, e := range entries {
		if e.State == "queued" || e.State == "granted" {
			pending = append(pending, e)
		}
	}
	res.QueuePendingCount = len(pending)
	matchedPlan := make([]bool, len(res.PlanItems))
	for _, e := range pending {
		title := strings.TrimSpace(e.Title)
		if title == "" && e.PromptRef != "" {
			title = e.PromptRef
		}
		item := ReconcileQueueItem{
			LaneID: e.LaneID, TicketID: e.TicketID, DispatchID: e.DispatchID,
			State: e.State, Title: title,
		}
		for i, p := range res.PlanItems {
			if queueMatchesPlan(e, item.Title, p) {
				item.InPlan = true
				matchedPlan[i] = true
			}
		}
		res.QueueItems = append(res.QueueItems, item)
		if !item.InPlan {
			id := e.DispatchID
			if id == "" {
				id = e.TicketID
			}
			if id == "" {
				id = e.LaneID
			}
			res.InQueueNotInPlan = append(res.InQueueNotInPlan, id)
		}
	}
	if res.PlanAvailable {
		for i, p := range res.PlanItems {
			if !matchedPlan[i] {
				res.InPlanNotQueued = append(res.InPlanNotQueued, p)
			}
		}
	}
	return res, nil
}

func queueMatchesPlan(e QueueEntry, title, planItem string) bool {
	lowerPlan := strings.ToLower(planItem)
	for _, id := range []string{e.LaneID, e.DispatchID, e.TicketID} {
		id = strings.TrimSpace(id)
		if len(id) >= 3 && strings.Contains(lowerPlan, strings.ToLower(id)) {
			return true
		}
	}
	t := strings.ToLower(strings.TrimSpace(title))
	if len(t) >= 6 && strings.Contains(lowerPlan, t) {
		return true
	}
	return false
}

var _ = fmt.Sprintf
