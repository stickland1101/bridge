package bridgedb

// Branch deletion manifest and per-repo branch metrics.
//
// branch_deletions is append-only history (SQLite triggers reject UPDATE and
// DELETE). branch_metrics is the current reconciled projection per repo:
// nullable numeric columns distinguish "not observed" (NULL) from a real zero.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Freshness values shared by the branch metrics projection.
const (
	BranchFreshnessFresh   = "fresh"
	BranchFreshnessStale   = "stale"
	BranchFreshnessUnknown = "unknown"
)

// BranchTierUnknown is the default naming/SLA tier when the caller has no
// branch policy classification for a deletion.
const BranchTierUnknown = "unknown"

const (
	branchMetricMaxRepo      = 256
	branchMetricMaxBranch    = 512
	branchMetricMaxManifest  = 2048
	branchMetricMaxSHA       = 128
	branchMetricMaxRef       = 512
	branchMetricMaxTier      = 64
	branchMetricMaxReason    = 128
	branchMetricMaxRequester = 256
	branchMetricMaxMetadata  = 16 << 10
	branchMetricMaxDetail    = 64 << 10
)

// BranchDeletion is one immutable manifest row for a deleted branch.
type BranchDeletion struct {
	DeletionID   int64  `json:"deletion_id"`
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	Manifest     string `json:"manifest,omitempty"`
	HeadSHA      string `json:"head_sha,omitempty"`
	TargetRef    string `json:"target_ref,omitempty"`
	TargetSHA    string `json:"target_sha,omitempty"`
	Tier         string `json:"tier,omitempty"`
	ReasonCode   string `json:"reason_code"`
	Requester    string `json:"requester,omitempty"`
	RestoreRef   string `json:"restore_ref,omitempty"`
	DeletedAtMS  int64  `json:"deleted_at_ms"`
	MetadataJSON string `json:"metadata_json,omitempty"`
}

// BranchMetrics is the reconciled per-repo projection. Every numeric metric is
// a pointer: nil means UNKNOWN (never observed), not zero. Freshness is
// recorded for both links: the live ls-remote observation and the deletion
// manifest.
type BranchMetrics struct {
	Repo                 string `json:"repo"`
	Revision             int64  `json:"revision"`
	ObservedAtMS         int64  `json:"observed_at_ms"`
	Source               string `json:"source,omitempty"`
	Total                *int64 `json:"total"`
	InFlight             *int64 `json:"in_flight"`
	PendingMerge         *int64 `json:"pending_merge"`
	OldestAgeS           *int64 `json:"oldest_age_s"`
	OldestBranch         string `json:"oldest_branch,omitempty"`
	MergedNotDeleted     *int64 `json:"merged_not_deleted"`
	MergedOldestAgeS     *int64 `json:"merged_oldest_age_s"`
	Orphans              *int64 `json:"orphans"`
	OverSLA              *int64 `json:"over_sla"`
	DeleteRecreateEvents *int64 `json:"delete_recreate_events"`
	RemoteObservedAtMS   int64  `json:"remote_observed_at_ms"`
	RemoteFreshness      string `json:"remote_freshness"`
	ManifestObservedAtMS int64  `json:"manifest_observed_at_ms"`
	ManifestFreshness    string `json:"manifest_freshness"`
	KeeperAlert          string `json:"keeper_alert,omitempty"`
	KeeperPointer        string `json:"keeper_pointer,omitempty"`
	DetailJSON           string `json:"detail_json,omitempty"`
	UpdatedAtMS          int64  `json:"updated_at_ms"`
}

func trimBranchField(name, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if max > 0 && len(v) > max {
		return "", fmt.Errorf("%w: branch metrics %s exceeds %d bytes", ErrInvalid, name, max)
	}
	return v, nil
}

func validFreshness(v string) bool {
	switch v {
	case BranchFreshnessFresh, BranchFreshnessStale, BranchFreshnessUnknown:
		return true
	}
	return false
}

func normalizeFreshness(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if validFreshness(v) {
		return v
	}
	return BranchFreshnessUnknown
}

func nonNegative(v *int64) error {
	if v != nil && *v < 0 {
		return fmt.Errorf("%w: branch metric cannot be negative", ErrInvalid)
	}
	return nil
}

// AppendBranchDeletion inserts one immutable manifest row. There is
// intentionally no update or delete API; the database triggers reject both.
func (s *Store) AppendBranchDeletion(ctx context.Context, in BranchDeletion) (BranchDeletion, error) {
	var err error
	if in.Repo, err = trimBranchField("repo", in.Repo, branchMetricMaxRepo); err != nil {
		return BranchDeletion{}, err
	}
	if in.Repo == "" {
		return BranchDeletion{}, fmt.Errorf("%w: branch deletion repo required", ErrInvalid)
	}
	if in.Branch, err = trimBranchField("branch", in.Branch, branchMetricMaxBranch); err != nil {
		return BranchDeletion{}, err
	}
	if in.Branch == "" {
		return BranchDeletion{}, fmt.Errorf("%w: branch deletion branch required", ErrInvalid)
	}
	if in.ReasonCode, err = trimBranchField("reason_code", in.ReasonCode, branchMetricMaxReason); err != nil {
		return BranchDeletion{}, err
	}
	if in.ReasonCode == "" {
		return BranchDeletion{}, fmt.Errorf("%w: branch deletion reason_code required", ErrInvalid)
	}
	for _, f := range []struct {
		name string
		v    *string
		max  int
	}{
		{"manifest", &in.Manifest, branchMetricMaxManifest},
		{"head_sha", &in.HeadSHA, branchMetricMaxSHA},
		{"target_ref", &in.TargetRef, branchMetricMaxRef},
		{"target_sha", &in.TargetSHA, branchMetricMaxSHA},
		{"tier", &in.Tier, branchMetricMaxTier},
		{"requester", &in.Requester, branchMetricMaxRequester},
		{"restore_ref", &in.RestoreRef, branchMetricMaxRef},
	} {
		if *f.v, err = trimBranchField(f.name, *f.v, f.max); err != nil {
			return BranchDeletion{}, err
		}
	}
	if in.Tier == "" {
		in.Tier = BranchTierUnknown
	}
	if in.DeletedAtMS <= 0 {
		in.DeletedAtMS = s.nowMS()
	}
	if in.MetadataJSON, err = normalizeJSON(in.MetadataJSON, branchMetricMaxMetadata); err != nil {
		return BranchDeletion{}, err
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO branch_deletions(repo,branch,manifest,head_sha,target_ref,target_sha,tier,reason_code,requester,restore_ref,deleted_at_ms,metadata_json)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Repo, in.Branch, in.Manifest, in.HeadSHA, in.TargetRef, in.TargetSHA,
		in.Tier, in.ReasonCode, in.Requester, in.RestoreRef, in.DeletedAtMS, in.MetadataJSON)
	if err != nil {
		return BranchDeletion{}, fmt.Errorf("bridgedb: append branch deletion: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return BranchDeletion{}, fmt.Errorf("bridgedb: branch deletion id: %w", err)
	}
	in.DeletionID = id
	return in, nil
}

// ListBranchDeletions returns manifest rows newest first. repo="" means all
// repos. limit<=0 means no limit.
func (s *Store) ListBranchDeletions(ctx context.Context, repo string, limit int) ([]BranchDeletion, error) {
	q := `SELECT deletion_id,repo,branch,manifest,head_sha,target_ref,target_sha,tier,reason_code,requester,restore_ref,deleted_at_ms,metadata_json
		FROM branch_deletions`
	args := []any{}
	if strings.TrimSpace(repo) != "" {
		q += ` WHERE repo=?`
		args = append(args, strings.TrimSpace(repo))
	}
	q += ` ORDER BY deletion_id DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list branch deletions: %w", err)
	}
	defer rows.Close()
	var out []BranchDeletion
	for rows.Next() {
		var r BranchDeletion
		if err := rows.Scan(&r.DeletionID, &r.Repo, &r.Branch, &r.Manifest, &r.HeadSHA,
			&r.TargetRef, &r.TargetSHA, &r.Tier, &r.ReasonCode, &r.Requester,
			&r.RestoreRef, &r.DeletedAtMS, &r.MetadataJSON); err != nil {
			return nil, fmt.Errorf("bridgedb: scan branch deletion: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func branchNullableInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func ptrFromNull(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// RecordBranchMetrics upserts one repo projection and increments its revision.
// The input Revision is ignored; the database allocates the next revision.
func (s *Store) RecordBranchMetrics(ctx context.Context, in BranchMetrics) (BranchMetrics, error) {
	var err error
	if in.Repo, err = trimBranchField("repo", in.Repo, branchMetricMaxRepo); err != nil {
		return BranchMetrics{}, err
	}
	if in.Repo == "" {
		return BranchMetrics{}, fmt.Errorf("%w: branch metrics repo required", ErrInvalid)
	}
	if in.Source, err = trimBranchField("source", in.Source, branchMetricMaxRequester); err != nil {
		return BranchMetrics{}, err
	}
	if in.OldestBranch, err = trimBranchField("oldest_branch", in.OldestBranch, branchMetricMaxBranch); err != nil {
		return BranchMetrics{}, err
	}
	if in.KeeperAlert, err = trimBranchField("keeper_alert", in.KeeperAlert, branchMetricMaxReason); err != nil {
		return BranchMetrics{}, err
	}
	if in.KeeperPointer, err = trimBranchField("keeper_pointer", in.KeeperPointer, branchMetricMaxRef); err != nil {
		return BranchMetrics{}, err
	}
	for _, v := range []*int64{in.Total, in.InFlight, in.PendingMerge, in.OldestAgeS,
		in.MergedNotDeleted, in.MergedOldestAgeS, in.Orphans, in.OverSLA, in.DeleteRecreateEvents} {
		if err := nonNegative(v); err != nil {
			return BranchMetrics{}, err
		}
	}
	in.RemoteFreshness = normalizeFreshness(in.RemoteFreshness)
	in.ManifestFreshness = normalizeFreshness(in.ManifestFreshness)
	if in.ObservedAtMS <= 0 {
		in.ObservedAtMS = s.nowMS()
	}
	if in.RemoteObservedAtMS < 0 || in.ManifestObservedAtMS < 0 {
		return BranchMetrics{}, fmt.Errorf("%w: branch metrics observation timestamps cannot be negative", ErrInvalid)
	}
	if in.ObservedAtMS < in.RemoteObservedAtMS {
		in.ObservedAtMS = in.RemoteObservedAtMS
	}
	in.UpdatedAtMS = s.nowMS()
	if in.DetailJSON, err = normalizeJSON(in.DetailJSON, branchMetricMaxDetail); err != nil {
		return BranchMetrics{}, err
	}
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO branch_metrics(
			repo,revision,observed_at_ms,source,total,in_flight,pending_merge,oldest_age_s,oldest_branch,
			merged_not_deleted,merged_oldest_age_s,orphans,over_sla,delete_recreate_events,
			remote_observed_at_ms,remote_freshness,manifest_observed_at_ms,manifest_freshness,
			keeper_alert,keeper_pointer,detail_json,updated_at_ms)
			VALUES(?,1,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(repo) DO UPDATE SET
				revision=branch_metrics.revision+1,
				observed_at_ms=excluded.observed_at_ms,
				source=excluded.source,
				total=excluded.total,
				in_flight=excluded.in_flight,
				pending_merge=excluded.pending_merge,
				oldest_age_s=excluded.oldest_age_s,
				oldest_branch=excluded.oldest_branch,
				merged_not_deleted=excluded.merged_not_deleted,
				merged_oldest_age_s=excluded.merged_oldest_age_s,
				orphans=excluded.orphans,
				over_sla=excluded.over_sla,
				delete_recreate_events=excluded.delete_recreate_events,
				remote_observed_at_ms=excluded.remote_observed_at_ms,
				remote_freshness=excluded.remote_freshness,
				manifest_observed_at_ms=excluded.manifest_observed_at_ms,
				manifest_freshness=excluded.manifest_freshness,
				keeper_alert=excluded.keeper_alert,
				keeper_pointer=excluded.keeper_pointer,
				detail_json=excluded.detail_json,
				updated_at_ms=excluded.updated_at_ms`,
			in.Repo, in.ObservedAtMS, in.Source,
			branchNullableInt64(in.Total), branchNullableInt64(in.InFlight), branchNullableInt64(in.PendingMerge),
			branchNullableInt64(in.OldestAgeS), in.OldestBranch,
			branchNullableInt64(in.MergedNotDeleted), branchNullableInt64(in.MergedOldestAgeS),
			branchNullableInt64(in.Orphans), branchNullableInt64(in.OverSLA), branchNullableInt64(in.DeleteRecreateEvents),
			in.RemoteObservedAtMS, in.RemoteFreshness, in.ManifestObservedAtMS, in.ManifestFreshness,
			in.KeeperAlert, in.KeeperPointer, in.DetailJSON, in.UpdatedAtMS); err != nil {
			return fmt.Errorf("bridgedb: record branch metrics %s: %w", in.Repo, err)
		}
		row, err := getBranchMetricsTx(ctx, tx, in.Repo)
		if err != nil {
			return err
		}
		in = row
		return nil
	})
	if err != nil {
		return BranchMetrics{}, err
	}
	return in, nil
}

const branchMetricsSelect = `SELECT repo,revision,observed_at_ms,source,total,in_flight,pending_merge,oldest_age_s,oldest_branch,
	merged_not_deleted,merged_oldest_age_s,orphans,over_sla,delete_recreate_events,
	remote_observed_at_ms,remote_freshness,manifest_observed_at_ms,manifest_freshness,
	keeper_alert,keeper_pointer,detail_json,updated_at_ms FROM branch_metrics`

func scanBranchMetrics(sc interface{ Scan(...any) error }) (BranchMetrics, error) {
	var m BranchMetrics
	var total, inFlight, pending, oldest, merged, mergedOldest, orphans, over, recreate sql.NullInt64
	if err := sc.Scan(&m.Repo, &m.Revision, &m.ObservedAtMS, &m.Source,
		&total, &inFlight, &pending, &oldest, &m.OldestBranch,
		&merged, &mergedOldest, &orphans, &over, &recreate,
		&m.RemoteObservedAtMS, &m.RemoteFreshness, &m.ManifestObservedAtMS, &m.ManifestFreshness,
		&m.KeeperAlert, &m.KeeperPointer, &m.DetailJSON, &m.UpdatedAtMS); err != nil {
		return BranchMetrics{}, err
	}
	m.Total, m.InFlight, m.PendingMerge, m.OldestAgeS = ptrFromNull(total), ptrFromNull(inFlight), ptrFromNull(pending), ptrFromNull(oldest)
	m.MergedNotDeleted, m.MergedOldestAgeS = ptrFromNull(merged), ptrFromNull(mergedOldest)
	m.Orphans, m.OverSLA, m.DeleteRecreateEvents = ptrFromNull(orphans), ptrFromNull(over), ptrFromNull(recreate)
	return m, nil
}

func getBranchMetricsTx(ctx context.Context, tx *sql.Tx, repo string) (BranchMetrics, error) {
	m, err := scanBranchMetrics(tx.QueryRowContext(ctx, branchMetricsSelect+` WHERE repo=?`, repo))
	if errors.Is(err, sql.ErrNoRows) {
		return BranchMetrics{}, fmt.Errorf("%w: branch metrics %s", ErrNotFound, repo)
	}
	if err != nil {
		return BranchMetrics{}, fmt.Errorf("bridgedb: read branch metrics %s: %w", repo, err)
	}
	return m, nil
}

// GetBranchMetrics returns one repo projection.
func (s *Store) GetBranchMetrics(ctx context.Context, repo string) (BranchMetrics, error) {
	m, err := scanBranchMetrics(s.db.QueryRowContext(ctx, branchMetricsSelect+` WHERE repo=?`, strings.TrimSpace(repo)))
	if errors.Is(err, sql.ErrNoRows) {
		return BranchMetrics{}, fmt.Errorf("%w: branch metrics %s", ErrNotFound, repo)
	}
	if err != nil {
		return BranchMetrics{}, fmt.Errorf("bridgedb: read branch metrics %s: %w", repo, err)
	}
	return m, nil
}

// ListBranchMetrics returns every repo projection ordered by repo name.
func (s *Store) ListBranchMetrics(ctx context.Context) ([]BranchMetrics, error) {
	rows, err := s.db.QueryContext(ctx, branchMetricsSelect+` ORDER BY repo`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list branch metrics: %w", err)
	}
	defer rows.Close()
	var out []BranchMetrics
	for rows.Next() {
		m, err := scanBranchMetrics(rows)
		if err != nil {
			return nil, fmt.Errorf("bridgedb: scan branch metrics: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
