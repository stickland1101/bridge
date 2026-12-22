package bridgedb

// Branch metrics are git-ref inventory counters collected by dashcollect.
// The table is a complete snapshot owned by the dash collector: every sync
// replaces the whole set and commits a source_observations watermark in the
// same transaction. A missing watermark means "never observed" and is never
// interpreted as a zero-valued metric set.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const SourceDashBranchMetrics = "branch_metrics"

const (
	BranchMetricsReconcileMatch   = "match"
	BranchMetricsReconcileDiff    = "diff"
	BranchMetricsReconcileUnknown = "UNKNOWN"
)

// DashBranchMetric is one non-negative branch inventory counter.
type DashBranchMetric struct {
	Metric       string `json:"metric"`
	Value        int64  `json:"value"`
	ObservedAtMS int64  `json:"observed_at_ms,omitempty"`
	MetadataJSON string `json:"metadata_json,omitempty"`
}

// BranchMetricsReconcile compares a freshly computed metric set with the
// committed DB snapshot. Missing rows are listed explicitly and are never
// compared as if they were zero.
type BranchMetricsReconcile struct {
	Status       string   `json:"status"`
	ExpectedRows int      `json:"expected_rows"`
	DBRows       *int     `json:"db_rows,omitempty"`
	Missing      []string `json:"missing,omitempty"`
	Unexpected   []string `json:"unexpected,omitempty"`
	Mismatched   []string `json:"mismatched,omitempty"`
	Detail       string   `json:"detail,omitempty"`
}

type branchMetricsBatch struct {
	rows        []DashBranchMetric
	fingerprint string
}

func prepareDashBranchMetrics(rows []DashBranchMetric, observedAtMS int64) (branchMetricsBatch, error) {
	out := make([]DashBranchMetric, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for i, r := range rows {
		name := strings.TrimSpace(r.Metric)
		if name == "" || len(name) > 128 {
			return branchMetricsBatch{}, fmt.Errorf("%w: branch metric[%d] name must be 1..128 bytes", ErrInvalid, i)
		}
		if r.Value < 0 {
			return branchMetricsBatch{}, fmt.Errorf("%w: branch metric %q value %d must be >= 0", ErrInvalid, name, r.Value)
		}
		if seen[name] {
			return branchMetricsBatch{}, fmt.Errorf("%w: duplicate branch metric %q", ErrInvalid, name)
		}
		seen[name] = true
		meta := strings.TrimSpace(r.MetadataJSON)
		if meta == "" {
			meta = "{}"
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(meta), &obj); err != nil {
			return branchMetricsBatch{}, fmt.Errorf("%w: branch metric %q metadata_json must be an object", ErrInvalid, name)
		}
		if len(meta) > 16384 {
			return branchMetricsBatch{}, fmt.Errorf("%w: branch metric %q metadata_json exceeds 16384 bytes", ErrInvalid, name)
		}
		out = append(out, DashBranchMetric{
			Metric: name, Value: r.Value, ObservedAtMS: observedAtMS, MetadataJSON: meta,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metric < out[j].Metric })
	fp, err := branchMetricsFingerprint(out)
	if err != nil {
		return branchMetricsBatch{}, err
	}
	return branchMetricsBatch{rows: out, fingerprint: fp}, nil
}

func branchMetricsFingerprint(rows []DashBranchMetric) (string, error) {
	type key struct {
		Metric string `json:"metric"`
		Value  int64  `json:"value"`
	}
	keys := make([]key, len(rows))
	for i, r := range rows {
		keys[i] = key{Metric: r.Metric, Value: r.Value}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Metric < keys[j].Metric })
	return canonicalFingerprint(keys)
}

func (s *Store) writeDashBranchMetricsTx(ctx context.Context, tx *sql.Tx, b branchMetricsBatch, observedAtMS int64) (SourceObservation, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM branch_metrics`); err != nil {
		return SourceObservation{}, fmt.Errorf("bridgedb: prune branch metrics: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO branch_metrics(metric,value,observed_at_ms,metadata_json)
		VALUES(?,?,?,?)`)
	if err != nil {
		return SourceObservation{}, fmt.Errorf("bridgedb: prepare branch metrics: %w", err)
	}
	defer stmt.Close()
	for _, r := range b.rows {
		if _, err := stmt.ExecContext(ctx, r.Metric, r.Value, observedAtMS, r.MetadataJSON); err != nil {
			return SourceObservation{}, fmt.Errorf("bridgedb: insert branch metric %q: %w", r.Metric, err)
		}
	}
	return s.setSourceObservationTx(ctx, tx, SourceDashBranchMetrics, observedAtMS, len(b.rows), b.fingerprint)
}

// SyncDashBranchMetrics publishes a complete branch metric snapshot.
func (s *Store) SyncDashBranchMetrics(ctx context.Context, rows []DashBranchMetric, observedAtMS int64) (SourceObservation, error) {
	if s.degraded != "" {
		return SourceObservation{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if observedAtMS <= 0 {
		observedAtMS = s.nowMS()
	}
	b, err := prepareDashBranchMetrics(rows, observedAtMS)
	if err != nil {
		return SourceObservation{}, err
	}
	var obs SourceObservation
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		obs, err = s.writeDashBranchMetricsTx(ctx, tx, b, observedAtMS)
		return err
	})
	return obs, err
}

// ListDashBranchMetrics reads the snapshot and its watermark. ErrNotFound
// means the domain was never observed; rows without a watermark are not
// surfaced as a zero-valued set.
func (s *Store) ListDashBranchMetrics(ctx context.Context) ([]DashBranchMetric, SourceObservation, error) {
	if s.degraded != "" {
		return nil, SourceObservation{}, ErrSchemaTooNew
	}
	obs, err := s.ReadSourceObservation(ctx, SourceDashBranchMetrics)
	if err != nil {
		return nil, SourceObservation{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT metric,value,observed_at_ms,metadata_json
		FROM branch_metrics ORDER BY metric ASC`)
	if err != nil {
		return nil, SourceObservation{}, fmt.Errorf("bridgedb: list branch metrics: %w", err)
	}
	defer rows.Close()
	out := make([]DashBranchMetric, 0)
	for rows.Next() {
		var r DashBranchMetric
		if err := rows.Scan(&r.Metric, &r.Value, &r.ObservedAtMS, &r.MetadataJSON); err != nil {
			return nil, SourceObservation{}, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, SourceObservation{}, err
	}
	return out, obs, nil
}

// ReconcileDashBranchMetrics compares a freshly computed set with the
// committed snapshot. A never-observed domain is UNKNOWN, not an empty match.
func (s *Store) ReconcileDashBranchMetrics(ctx context.Context, want []DashBranchMetric) (BranchMetricsReconcile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rec := BranchMetricsReconcile{Status: BranchMetricsReconcileUnknown, ExpectedRows: len(want)}
	expected := make(map[string]int64, len(want))
	for _, r := range want {
		name := strings.TrimSpace(r.Metric)
		if name == "" || r.Value < 0 {
			return rec, fmt.Errorf("%w: invalid expected branch metric %+v", ErrInvalid, r)
		}
		if _, dup := expected[name]; dup {
			return rec, fmt.Errorf("%w: duplicate expected branch metric %q", ErrInvalid, name)
		}
		expected[name] = r.Value
	}
	dbRows, obs, err := s.ListDashBranchMetrics(ctx)
	if errors.Is(err, ErrNotFound) {
		rec.Detail = "branch_metrics not observed"
		return rec, nil
	}
	if err != nil {
		return rec, err
	}
	n := len(dbRows)
	rec.DBRows = &n
	rec.Status = BranchMetricsReconcileMatch
	actual := make(map[string]int64, len(dbRows))
	for _, r := range dbRows {
		actual[r.Metric] = r.Value
	}
	for name, value := range expected {
		got, ok := actual[name]
		switch {
		case !ok:
			rec.Missing = append(rec.Missing, name)
		case got != value:
			rec.Mismatched = append(rec.Mismatched, name)
		}
	}
	for name := range actual {
		if _, ok := expected[name]; !ok {
			rec.Unexpected = append(rec.Unexpected, name)
		}
	}
	sort.Strings(rec.Missing)
	sort.Strings(rec.Unexpected)
	sort.Strings(rec.Mismatched)
	if len(rec.Missing) > 0 || len(rec.Unexpected) > 0 || len(rec.Mismatched) > 0 {
		rec.Status = BranchMetricsReconcileDiff
	}
	if rec.Status == BranchMetricsReconcileMatch && obs.RowCount != n {
		rec.Status = BranchMetricsReconcileDiff
		rec.Detail = fmt.Sprintf("watermark row_count=%d table rows=%d", obs.RowCount, n)
	}
	return rec, nil
}
