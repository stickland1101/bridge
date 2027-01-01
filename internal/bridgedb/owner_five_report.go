package bridgedb

import (
	"context"
	"fmt"
)

// OwnerFiveTableStat is one gate-9 table's probe reading.
type OwnerFiveTableStat struct {
	Table       string `json:"table"`
	Owner       string `json:"owner"`
	Count       int64  `json:"count"`
	UpdatedUnix int64  `json:"updated_unix"`
}

// OwnerFiveReportResult is the judged five-table reading. OK requires
// every table present (count>0), named owner, and fresh (<=360s).
type OwnerFiveReportResult struct {
	OK       bool                 `json:"ok"`
	Failures []string             `json:"failures"`
	Tables   []OwnerFiveTableStat `json:"tables"`
}

// ownerFiveFreshCol maps each gate-9 table to its freshness column.
// Table/column names are fixed literals, never caller input.
var ownerFiveFreshCol = map[string]string{
	"changes":         "updated_at_ms",
	"trains":          "updated_at_ms",
	"train_changes":   "updated_at_ms",
	"gate_runs":       "updated_at_ms",
	"pipeline_events": "created_at_ms",
}

// OwnerFiveReport reads the five owner tables and judges them with
// JudgeOwnerTables. An empty table yields no probe (missing), never a
// fabricated zero row.
func (s *Store) OwnerFiveReport(ctx context.Context, nowUnix int64) (OwnerFiveReportResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	probes := map[string]OwnerFiveProbe{}
	stats := make([]OwnerFiveTableStat, 0, len(ownerTables))
	for _, e := range OwnerTables() {
		col, ok := ownerFiveFreshCol[e.Table]
		if !ok {
			return OwnerFiveReportResult{}, fmt.Errorf("bridgedb: owner-five unknown table %q", e.Table)
		}
		var count int64
		var maxMS *int64
		q := fmt.Sprintf(`SELECT COUNT(*), MAX(%s) FROM %s`, col, e.Table)
		if err := s.db.QueryRowContext(ctx, q).Scan(&count, &maxMS); err != nil {
			return OwnerFiveReportResult{}, fmt.Errorf("bridgedb: owner-five %s: %w", e.Table, err)
		}
		st, probe, present := ownerFiveStat(e, count, maxMS, nowUnix)
		if present {
			probes[e.Table] = probe
		}
		stats = append(stats, st)
	}
	res := JudgeOwnerTables(nowUnix, probes)
	failures := res.Failures
	if failures == nil {
		failures = []string{}
	}
	return OwnerFiveReportResult{OK: res.OK, Failures: failures, Tables: stats}, nil
}

// ownerFiveStat builds one table stat and, when rows exist, its probe.
// Empty tables are absent (missing), never a fabricated zero probe.
func ownerFiveStat(e TableOwner, count int64, maxMS *int64, nowUnix int64) (OwnerFiveTableStat, OwnerFiveProbe, bool) {
	st := OwnerFiveTableStat{Table: e.Table, Owner: e.Owner, Count: count}
	if count <= 0 || maxMS == nil {
		return st, OwnerFiveProbe{}, false
	}
	st.UpdatedUnix = *maxMS / 1000
	return st, OwnerFiveProbe{
		DeadlineUnix: nowUnix + 86400,
		UpdatedUnix:  st.UpdatedUnix,
		Handle:       fmt.Sprintf("%s:count=%d", e.Table, count),
	}, true
}
