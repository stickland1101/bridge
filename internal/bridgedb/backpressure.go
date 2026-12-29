package bridgedb

// Backpressure metrics (trunk-gate-12): queue_lite.go holds only pure
// decision kernels (integration_backpressure snooze) with no persistence,
// so dash could not read backpressure state. Samples reuse the generic
// metrics_samples table (same channel as context_metrics.go): one current
// row per (subject, metric), replaced atomically; no schema is added.
// Missing data stays missing (no rows), never a fabricated zero sample.

import (
	"context"
	"database/sql"
	"sort"
)

const BackpressureMetricSource = "backpressure"

// BackpressureSample is the current backpressure state of one queue.
type BackpressureSample struct {
	ObservedAtMS int64  `json:"observed_at_ms"`
	Subject      string `json:"subject"` // queue name, e.g. "integration"
	Queued       int64  `json:"queued"`
	Running      int64  `json:"running"`
	OldestAgeMS  int64  `json:"oldest_age_ms"`
	Snoozed      int64  `json:"snoozed"`
}

var backpressureMetrics = []struct {
	name string
	get  func(BackpressureSample) int64
	set  func(*BackpressureSample, int64)
}{
	{"bp.queued", func(s BackpressureSample) int64 { return s.Queued }, func(s *BackpressureSample, v int64) { s.Queued = v }},
	{"bp.running", func(s BackpressureSample) int64 { return s.Running }, func(s *BackpressureSample, v int64) { s.Running = v }},
	{"bp.oldest_age_ms", func(s BackpressureSample) int64 { return s.OldestAgeMS }, func(s *BackpressureSample, v int64) { s.OldestAgeMS = v }},
	{"bp.snoozed", func(s BackpressureSample) int64 { return s.Snoozed }, func(s *BackpressureSample, v int64) { s.Snoozed = v }},
}

// RecordBackpressure replaces the current sample for in.Subject.
func (s *Store) RecordBackpressure(ctx context.Context, in BackpressureSample) error {
	if s.degraded != "" {
		return ErrSchemaTooNew
	}
	if in.ObservedAtMS <= 0 || !contextMetricSubject.MatchString(in.Subject) ||
		in.Queued < 0 || in.Running < 0 || in.OldestAgeMS < 0 || in.Snoozed < 0 {
		return ErrInvalid
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM metrics_samples WHERE source=? AND subject=?`,
			BackpressureMetricSource, in.Subject); err != nil {
			return err
		}
		for _, m := range backpressureMetrics {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO metrics_samples (observed_at,source,subject,metric,value,unit,labels_json)
				 VALUES(?,?,?,?,?,'count','{}')`,
				in.ObservedAtMS, BackpressureMetricSource, in.Subject, m.name, float64(m.get(in))); err != nil {
				return err
			}
		}
		return nil
	})
}

// LatestBackpressure returns the current sample per subject, sorted by
// subject. No recorded sample => empty slice (UNKNOWN, not zero).
func (s *Store) LatestBackpressure(ctx context.Context) ([]BackpressureSample, error) {
	if s.degraded != "" {
		return nil, ErrSchemaTooNew
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT observed_at,subject,metric,value FROM metrics_samples WHERE source=?`,
		BackpressureMetricSource)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bySubject := map[string]*BackpressureSample{}
	for rows.Next() {
		var at int64
		var subject, metric string
		var value float64
		if err := rows.Scan(&at, &subject, &metric, &value); err != nil {
			return nil, err
		}
		sample, ok := bySubject[subject]
		if !ok {
			sample = &BackpressureSample{Subject: subject}
			bySubject[subject] = sample
		}
		if at > sample.ObservedAtMS {
			sample.ObservedAtMS = at
		}
		for _, m := range backpressureMetrics {
			if m.name == metric {
				m.set(sample, int64(value))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]BackpressureSample, 0, len(bySubject))
	for _, sample := range bySubject {
		out = append(out, *sample)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject < out[j].Subject })
	return out, nil
}
