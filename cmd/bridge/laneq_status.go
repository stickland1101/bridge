package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/laneqsink"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

type laneqStatusOutput struct {
	OK             bool                    `json:"ok"`
	Status         string                  `json:"status"`
	Queue          *lanequeue.QueueStatus  `json:"queue,omitempty"`
	QueueError     string                  `json:"queue_error,omitempty"`
	Pause          *lanequeue.PauseState   `json:"pause,omitempty"`
	Refill         *lanequeue.RefillStatus `json:"refill,omitempty"`
	DispatchLedger *dispatch.LedgerStatus  `json:"dispatch_ledger,omitempty"`
	LedgerError    string                  `json:"dispatch_ledger_error,omitempty"`
	SinkLedger     *laneqsink.SinkStatus   `json:"sink_ledger,omitempty"`
	SinkError      string                  `json:"sink_ledger_error,omitempty"`
}

// laneqStatus is the read-only status surface for the lane queue, dispatch
// ledger, and shadow sink accounting. Missing data is explicit no_data with a
// non-zero exit; the command never creates or mutates configured files.
func laneqStatus(rest []string, dbPath, ledgerPath, sinkLedger string, jsonOut bool) {
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge laneq status [-db FILE] [-ledger FILE] [-sink-ledger FILE] [-json]")
		os.Exit(2)
	}
	ctx := context.Background()
	out := laneqStatusOutput{}
	q, qerr := lanequeue.ReadStatus(ctx, dbPath)
	if qerr != nil {
		out.QueueError = qerr.Error()
	} else {
		out.Queue = &q
		out.Pause = &q.Pause
		out.Refill = &q.Refill
	}
	ls, lerr := dispatch.ReadLedgerStatus(ledgerPath)
	if lerr != nil {
		out.LedgerError = lerr.Error()
	} else {
		out.DispatchLedger = &ls
	}
	ss, serr := laneqsink.ReadStatus(sinkLedger)
	if serr != nil {
		out.SinkError = serr.Error()
	} else {
		out.SinkLedger = &ss
	}

	invalid := qerr != nil || lerr != nil || serr != nil
	noData := false
	if out.Queue != nil && out.Queue.Status != "ok" {
		invalid = invalid || out.Queue.Status == "invalid"
		noData = noData || out.Queue.Status == "no_data"
	}
	if out.DispatchLedger != nil && out.DispatchLedger.Status != "ok" {
		invalid = invalid || out.DispatchLedger.Status == "invalid"
		noData = noData || out.DispatchLedger.Status == "no_data"
	}
	if out.SinkLedger != nil && out.SinkLedger.Status != "ok" {
		invalid = invalid || out.SinkLedger.Status == "invalid"
		noData = noData || out.SinkLedger.Status == "no_data"
	}
	switch {
	case invalid:
		out.Status = "invalid"
	case noData:
		out.Status = "no_data"
	default:
		out.Status = "ok"
		out.OK = true
	}

	if jsonOut {
		writeJSON(os.Stdout, out)
	} else {
		fmt.Printf("status: %s\n", out.Status)
		if out.Queue != nil {
			q := out.Queue
			fmt.Printf("queue: status=%s path=%s total=%d queued=%d granted=%d dispatched=%d completed=%d cancelled=%d expired=%d failed=%d unknown=%d depth=%d max_depth=%d paused=%t pause_reason=%s refill_pending=%t refill_requested_at_ms=%d last_refill_at_ms=%d\n",
				q.Status, q.Path, q.Stats.Total, q.Stats.Queued, q.Stats.Granted, q.Stats.Dispatched,
				q.Stats.Completed, q.Stats.Cancelled, q.Stats.Expired, q.Stats.Failed, q.Stats.Unknown,
				q.Stats.Depth, q.Stats.MaxDepth, q.Pause.Paused, statusOneLine(q.Pause.Reason),
				q.Refill.Pending, q.Refill.RequestedAtMS, q.Refill.LastRefillAtMS)
			fmt.Printf("slot: target=%d hard_max=%d min=%d desired=%d effective=%d watermark_low=%t\n",
				q.Slot.Target, q.Slot.HardMax, q.Slot.Min, q.Slot.Desired, q.Slot.Effective(), q.Slot.BelowWatermark())
		} else {
			fmt.Printf("queue: status=invalid error=%s\n", statusOneLine(out.QueueError))
		}
		if out.DispatchLedger != nil {
			l := out.DispatchLedger
			fmt.Printf("dispatch_ledger: status=%s path=%s lines=%d malformed=%d started=%d accepted=%d settled=%d abandoned=%d receipt=%d duplicate=%d open_started=%d violations=%d\n",
				l.Status, l.Path, l.Lines, l.Malformed, l.Started, l.Accepted, l.Settled,
				l.Abandoned, l.Receipt, l.Duplicate, l.OpenStarted, l.Violations)
		} else {
			fmt.Printf("dispatch_ledger: status=invalid error=%s\n", statusOneLine(out.LedgerError))
		}
		if out.SinkLedger != nil {
			s := out.SinkLedger
			fmt.Printf("sink_ledger: status=%s path=%s records=%d malformed=%d non_shadow=%d shadow_ok=%d lock_acquired=%d\n",
				s.Status, s.Path, s.Records, s.Malformed, s.NonShadow, s.ShadowOK, s.LockAcquired)
		} else {
			fmt.Printf("sink_ledger: status=invalid error=%s\n", statusOneLine(out.SinkError))
		}
	}
	if out.Status != "ok" {
		os.Exit(1)
	}
}

func statusOneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return "-"
	}
	return s
}
