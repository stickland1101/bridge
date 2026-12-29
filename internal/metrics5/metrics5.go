// Package metrics5 computes the five-number machine report (plan-metrics5):
// color migration, true-row delta, new-handle rate, false-blocked rate, disk.
// Pure logic only: callers inject task-table rows, previous done/color counts,
// the production df reading, and the keeper report reference. Missing inputs
// are explicit errors, never fabricated numbers.
package metrics5

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ProdHost is the only accepted evidence source (new distributor).
const ProdHost = "8.221.108.244"

// MaxDfPct is the disk hard limit (df used percent).
const MaxDfPct = 70.0

// MaxEvidenceAge bounds collected_at freshness for acceptance.
const MaxEvidenceAge = 48 * time.Hour

// Row is one task-table row as seen by the metrics computation.
type Row struct {
	ID       string
	State    string // ready/红/绿/蓝/blocked/done etc.
	Handle   string // non-empty = has a (new) handle
	NextStep string // blocked rows without a next step count as false-blocked
}

// Input carries every denominator explicitly; nothing is read from disk here.
type Input struct {
	Rows        []Row
	PrevDone    int
	PrevColors  map[string]int
	DfPct       *float64 // production df used percent; nil = missing, error
	ReportRef   string   // keeper report referencing this machine output
	SourceHost  string
	CollectedAt time.Time
}

// ColorMigration is current color counts plus delta vs the previous snapshot.
type ColorMigration struct {
	Current map[string]int `json:"current"`
	Delta   map[string]int `json:"delta"`
}

// Report is the five-number machine report (JSON field names are the contract
// checked by the frozen red test / acceptance evidence reader).
type Report struct {
	MetricsGeneratedBy    string         `json:"metrics_generated_by"`
	ColorMigration        ColorMigration `json:"color_migration"`
	TrueRowDelta          int            `json:"true_row_delta"`
	NewHandleRate         float64        `json:"new_handle_rate"`
	HandleRateDenominator int            `json:"handle_rate_denominator"`
	FalseBlockedRate      float64        `json:"false_blocked_rate"`
	DfPct                 *float64       `json:"df_pct"`
	ReportRef             string         `json:"report_ref"`
	SourceHost            string         `json:"source_host"`
	CollectedAt           time.Time      `json:"collected_at"`
}

// Compute builds the report. Empty row set (denominator 0) and missing df
// are errors so a caller can never publish fabricated zeros.
func Compute(in Input) (Report, error) {
	if len(in.Rows) == 0 {
		return Report{}, errors.New("metrics5: no rows, handle_rate_denominator would be 0")
	}
	if in.DfPct == nil {
		return Report{}, errors.New("metrics5: df_pct missing")
	}
	if in.PrevDone < 0 {
		return Report{}, fmt.Errorf("metrics5: prev_done %d negative", in.PrevDone)
	}
	current := map[string]int{}
	done := 0
	withHandle := 0
	blocked := 0
	falseBlocked := 0
	for _, r := range in.Rows {
		state := strings.TrimSpace(r.State)
		if state == "" {
			return Report{}, fmt.Errorf("metrics5: row %q has empty state", r.ID)
		}
		current[state]++
		if state == "done" {
			done++
		}
		if strings.TrimSpace(r.Handle) != "" {
			withHandle++
		}
		if state == "blocked" {
			blocked++
			if strings.TrimSpace(r.NextStep) == "" {
				falseBlocked++
			}
		}
	}
	delta := map[string]int{}
	for state, n := range current {
		delta[state] = n - in.PrevColors[state]
	}
	for state, n := range in.PrevColors {
		if _, ok := delta[state]; !ok {
			delta[state] = -n
		}
	}
	df := *in.DfPct
	return Report{
		MetricsGeneratedBy:    "machine",
		ColorMigration:        ColorMigration{Current: current, Delta: delta},
		TrueRowDelta:          done - in.PrevDone,
		NewHandleRate:         rate(withHandle, len(in.Rows)),
		HandleRateDenominator: len(in.Rows),
		FalseBlockedRate:      rate(falseBlocked, blocked),
		DfPct:                 &df,
		ReportRef:             in.ReportRef,
		SourceHost:            in.SourceHost,
		CollectedAt:           in.CollectedAt,
	}, nil
}

// rate is n/d, or 0 when the denominator is empty (no blocked rows).
func rate(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return float64(n) / float64(d)
}

func inUnit(v float64) bool { return v >= 0 && v <= 1 }

// Validate checks the frozen Then conditions against a report (acceptance):
// machine-generated, denominator > 0, df <= 70, report_ref non-empty,
// production host, evidence within 48h.
func (r Report) Validate(now time.Time) error {
	if r.MetricsGeneratedBy != "machine" {
		return fmt.Errorf("metrics5: metrics_generated_by=%q want machine", r.MetricsGeneratedBy)
	}
	if len(r.ColorMigration.Current) == 0 {
		return errors.New("metrics5: color_migration.current empty")
	}
	if r.HandleRateDenominator <= 0 {
		return fmt.Errorf("metrics5: handle_rate_denominator=%d want >0", r.HandleRateDenominator)
	}
	for name, v := range map[string]float64{
		"new_handle_rate": r.NewHandleRate, "false_blocked_rate": r.FalseBlockedRate,
	} {
		if !inUnit(v) {
			return fmt.Errorf("metrics5: %s=%v out of [0,1]", name, v)
		}
	}
	if r.DfPct == nil {
		return errors.New("metrics5: df_pct null")
	}
	if *r.DfPct < 0 || *r.DfPct > MaxDfPct {
		return fmt.Errorf("metrics5: df_pct=%v want [0,%v]", *r.DfPct, MaxDfPct)
	}
	if strings.TrimSpace(r.ReportRef) == "" {
		return errors.New("metrics5: report_ref empty")
	}
	if r.SourceHost != ProdHost {
		return fmt.Errorf("metrics5: source_host=%q want %s", r.SourceHost, ProdHost)
	}
	age := now.Sub(r.CollectedAt)
	if age < -time.Hour || age > MaxEvidenceAge {
		return fmt.Errorf("metrics5: collected_at age %v outside 48h", age)
	}
	return nil
}

// JSON renders the report for keeper-report / evidence consumption.
func (r Report) JSON() ([]byte, error) {
	return json.Marshal(r)
}
