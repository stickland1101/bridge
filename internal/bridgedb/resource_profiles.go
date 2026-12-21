package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ResourceProfilesMigrationID is the timestamp migration that owns the
// Phase A resource sample/profile tables. New schema work must use a fresh
// timestamp id from bridge-schema gen, never an integer version.
const ResourceProfilesMigrationID = "20261221114800_resource-profiles-phase-a"

// ResourceSampleRecord is one immutable process-tree observation. Censored=1
// means the observation is an upper/lower bound (for example an OOM kill or a
// failed /proc read) and must not be treated as a normal sample.
type ResourceSampleRecord struct {
	SampleID       int64  `json:"sample_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	TraceID        string `json:"trace_id,omitempty"`
	Agent          string `json:"agent"`
	Lane           string `json:"lane,omitempty"`
	RootPID        int    `json:"root_pid,omitempty"`
	SampledAtMS    int64  `json:"sampled_at_ms"`
	Phase          string `json:"phase,omitempty"`
	RSSMB          int64  `json:"rss_mb"`
	CPUMs          int64  `json:"cpu_ms"`
	RusageUserMs   int64  `json:"rusage_user_ms"`
	RusageSysMs    int64  `json:"rusage_sys_ms"`
	RusageMaxRSSMB int64  `json:"rusage_max_rss_mb"`
	RusageMinflt   int64  `json:"rusage_minflt"`
	RusageMajflt   int64  `json:"rusage_majflt"`
	RusageNvcsw    int64  `json:"rusage_nvcsw"`
	RusageNivcsw   int64  `json:"rusage_nivcsw"`
	ProcCount      int    `json:"proc_count"`
	SampleSource   string `json:"sample_source"`
	Censored       bool   `json:"censored"`
	CensorReason   string `json:"censor_reason,omitempty"`
	OK             bool   `json:"ok"`
	Err            string `json:"err,omitempty"`
	CreatedAtMS    int64  `json:"created_at_ms,omitempty"`
}

// ResourceProfileRecord is a materialized (agent, lane) profile. Rows are
// derived only from resource_samples + seed policy and are replaced as a full
// set on every materialize, so recomputation is deterministic.
type ResourceProfileRecord struct {
	ProfileKey       string `json:"profile_key"`
	Agent            string `json:"agent"`
	Lane             string `json:"lane,omitempty"`
	EstimateMB       int64  `json:"estimate_mb"`
	EstimateRef      string `json:"estimate_ref"`
	SampleSource     string `json:"sample_source"`
	Censored         bool   `json:"censored"`
	CensorReason     string `json:"censor_reason,omitempty"`
	SampleN          int    `json:"sample_n"`
	AcceptedN        int    `json:"accepted_n"`
	P50MB            int64  `json:"p50_mb"`
	P90MB            int64  `json:"p90_mb"`
	MaxRSSMB         int64  `json:"max_rss_mb"`
	CPUMs            int64  `json:"cpu_ms"`
	RusageMaxRSSMB   int64  `json:"rusage_max_rss_mb"`
	PeakProcs        int    `json:"peak_procs"`
	MaterializedAtMS int64  `json:"materialized_at_ms"`
	ContentHash      string `json:"content_hash"`
}

// ResourceSampleFilter narrows ListResourceSamples. Zero values mean no filter.
type ResourceSampleFilter struct {
	SessionID string
	Agent     string
	Lane      string
	SinceMS   int64
	Limit     int
}

// ResourceProfileFilter narrows ListResourceProfiles.
type ResourceProfileFilter struct {
	Agent    string
	Lane     string
	Censored *bool
	Limit    int
}

func validResourceSample(rec *ResourceSampleRecord) error {
	rec.SessionID = strings.TrimSpace(rec.SessionID)
	rec.TraceID = strings.TrimSpace(rec.TraceID)
	rec.Agent = strings.TrimSpace(rec.Agent)
	rec.Lane = strings.TrimSpace(rec.Lane)
	rec.Phase = strings.TrimSpace(rec.Phase)
	rec.SampleSource = strings.TrimSpace(rec.SampleSource)
	rec.CensorReason = strings.TrimSpace(rec.CensorReason)
	rec.Err = strings.TrimSpace(rec.Err)
	if rec.SampledAtMS <= 0 {
		return fmt.Errorf("%w: resource sample sampled_at_ms required", ErrInvalid)
	}
	if rec.Agent == "" {
		return fmt.Errorf("%w: resource sample agent required", ErrInvalid)
	}
	if rec.SampleSource == "" {
		return fmt.Errorf("%w: resource sample sample_source required", ErrInvalid)
	}
	if rec.RSSMB < 0 || rec.CPUMs < 0 || rec.RusageUserMs < 0 || rec.RusageSysMs < 0 ||
		rec.RusageMaxRSSMB < 0 || rec.RusageMinflt < 0 || rec.RusageMajflt < 0 ||
		rec.RusageNvcsw < 0 || rec.RusageNivcsw < 0 || rec.ProcCount < 0 {
		return fmt.Errorf("%w: resource sample counters must be >= 0", ErrInvalid)
	}
	if rec.Censored && rec.CensorReason == "" {
		rec.CensorReason = "censored"
	}
	if !rec.Censored {
		rec.CensorReason = ""
	}
	if rec.CreatedAtMS <= 0 {
		rec.CreatedAtMS = rec.SampledAtMS
	}
	if len(rec.SessionID) > 256 || len(rec.TraceID) > 128 || len(rec.Agent) > 64 ||
		len(rec.Lane) > 64 || len(rec.SampleSource) > 128 || len(rec.CensorReason) > 256 || len(rec.Err) > 1024 {
		return fmt.Errorf("%w: resource sample field too long", ErrInvalid)
	}
	return nil
}

// InsertResourceSample appends one raw sample. Raw samples are never updated
// by materialization; only resource_profiles rows are replaced.
func (s *Store) InsertResourceSample(ctx context.Context, rec ResourceSampleRecord) (int64, error) {
	if s.degraded != "" {
		return 0, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if err := validResourceSample(&rec); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO resource_samples(
		session_id,trace_id,agent,lane,root_pid,sampled_at_ms,phase,rss_mb,cpu_ms,
		rusage_user_ms,rusage_sys_ms,rusage_max_rss_mb,rusage_minflt,rusage_majflt,
		rusage_nvcsw,rusage_nivcsw,proc_count,sample_source,censored,censor_reason,ok,err,created_at_ms)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.SessionID, rec.TraceID, rec.Agent, rec.Lane, rec.RootPID, rec.SampledAtMS, rec.Phase,
		rec.RSSMB, rec.CPUMs, rec.RusageUserMs, rec.RusageSysMs, rec.RusageMaxRSSMB,
		rec.RusageMinflt, rec.RusageMajflt, rec.RusageNvcsw, rec.RusageNivcsw, rec.ProcCount,
		rec.SampleSource, boolInt(rec.Censored), rec.CensorReason, boolInt(rec.OK), rec.Err, rec.CreatedAtMS)
	if err != nil {
		return 0, fmt.Errorf("bridgedb: insert resource sample: %w", err)
	}
	id, _ := res.LastInsertId()
	return id, nil
}

// InsertResourceSamples writes a batch in one transaction so a multi-sample
// run is all-or-nothing.
func (s *Store) InsertResourceSamples(ctx context.Context, recs []ResourceSampleRecord) error {
	if len(recs) == 0 {
		return nil
	}
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	for i := range recs {
		if err := validResourceSample(&recs[i]); err != nil {
			return err
		}
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO resource_samples(
			session_id,trace_id,agent,lane,root_pid,sampled_at_ms,phase,rss_mb,cpu_ms,
			rusage_user_ms,rusage_sys_ms,rusage_max_rss_mb,rusage_minflt,rusage_majflt,
			rusage_nvcsw,rusage_nivcsw,proc_count,sample_source,censored,censor_reason,ok,err,created_at_ms)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return fmt.Errorf("bridgedb: prepare resource sample: %w", err)
		}
		defer stmt.Close()
		for i := range recs {
			r := &recs[i]
			if _, err := stmt.ExecContext(ctx,
				r.SessionID, r.TraceID, r.Agent, r.Lane, r.RootPID, r.SampledAtMS, r.Phase,
				r.RSSMB, r.CPUMs, r.RusageUserMs, r.RusageSysMs, r.RusageMaxRSSMB,
				r.RusageMinflt, r.RusageMajflt, r.RusageNvcsw, r.RusageNivcsw, r.ProcCount,
				r.SampleSource, boolInt(r.Censored), r.CensorReason, boolInt(r.OK), r.Err, r.CreatedAtMS); err != nil {
				return fmt.Errorf("bridgedb: insert resource sample %d: %w", i, err)
			}
		}
		return nil
	})
}

// ListResourceSamples returns raw samples oldest-first (sample_id tiebreak).
func (s *Store) ListResourceSamples(ctx context.Context, f ResourceSampleFilter) ([]ResourceSampleRecord, error) {
	var where []string
	var args []any
	if v := strings.TrimSpace(f.SessionID); v != "" {
		where = append(where, "session_id=?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Agent); v != "" {
		where = append(where, "agent=?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Lane); v != "" {
		where = append(where, "lane=?")
		args = append(args, v)
	}
	if f.SinceMS > 0 {
		where = append(where, "sampled_at_ms>=?")
		args = append(args, f.SinceMS)
	}
	q := `SELECT sample_id,session_id,trace_id,agent,lane,root_pid,sampled_at_ms,phase,
		rss_mb,cpu_ms,rusage_user_ms,rusage_sys_ms,rusage_max_rss_mb,rusage_minflt,
		rusage_majflt,rusage_nvcsw,rusage_nivcsw,proc_count,sample_source,censored,
		censor_reason,ok,err,created_at_ms FROM resource_samples`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY sampled_at_ms, sample_id"
	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list resource samples: %w", err)
	}
	defer rows.Close()
	var out []ResourceSampleRecord
	for rows.Next() {
		var r ResourceSampleRecord
		var censored, ok int
		if err := rows.Scan(&r.SampleID, &r.SessionID, &r.TraceID, &r.Agent, &r.Lane, &r.RootPID,
			&r.SampledAtMS, &r.Phase, &r.RSSMB, &r.CPUMs, &r.RusageUserMs, &r.RusageSysMs,
			&r.RusageMaxRSSMB, &r.RusageMinflt, &r.RusageMajflt, &r.RusageNvcsw, &r.RusageNivcsw,
			&r.ProcCount, &r.SampleSource, &censored, &r.CensorReason, &ok, &r.Err, &r.CreatedAtMS); err != nil {
			return nil, fmt.Errorf("bridgedb: scan resource sample: %w", err)
		}
		r.Censored = censored != 0
		r.OK = ok != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func validResourceProfile(rec *ResourceProfileRecord) error {
	rec.ProfileKey = strings.TrimSpace(rec.ProfileKey)
	rec.Agent = strings.TrimSpace(rec.Agent)
	rec.Lane = strings.TrimSpace(rec.Lane)
	rec.EstimateRef = strings.TrimSpace(rec.EstimateRef)
	rec.SampleSource = strings.TrimSpace(rec.SampleSource)
	rec.CensorReason = strings.TrimSpace(rec.CensorReason)
	if rec.ProfileKey == "" || rec.Agent == "" {
		return fmt.Errorf("%w: resource profile profile_key and agent required", ErrInvalid)
	}
	if rec.EstimateRef == "" || rec.SampleSource == "" {
		return fmt.Errorf("%w: resource profile estimate_ref and sample_source required", ErrInvalid)
	}
	if rec.Censored && rec.CensorReason == "" {
		rec.CensorReason = "censored"
	}
	if !rec.Censored {
		rec.CensorReason = ""
	}
	if rec.EstimateMB < 0 || rec.P50MB < 0 || rec.P90MB < 0 || rec.MaxRSSMB < 0 ||
		rec.CPUMs < 0 || rec.RusageMaxRSSMB < 0 || rec.SampleN < 0 || rec.AcceptedN < 0 || rec.PeakProcs < 0 {
		return fmt.Errorf("%w: resource profile counters must be >= 0", ErrInvalid)
	}
	if len(rec.ProfileKey) > 256 || len(rec.Agent) > 64 || len(rec.Lane) > 64 ||
		len(rec.EstimateRef) > 512 || len(rec.SampleSource) > 256 || len(rec.CensorReason) > 256 || len(rec.ContentHash) > 128 {
		return fmt.Errorf("%w: resource profile field too long", ErrInvalid)
	}
	if rec.ContentHash == "" {
		rec.ContentHash = ResourceProfileContentHash(*rec)
	}
	return nil
}

// ResourceProfileContentHash hashes the semantic fields only (not the
// materialization timestamp) so repeated materialization over the same raw
// samples is verifiably identical.
func ResourceProfileContentHash(rec ResourceProfileRecord) string {
	type semantic struct {
		Key        string `json:"profile_key"`
		Agent      string `json:"agent"`
		Lane       string `json:"lane"`
		EstimateMB int64  `json:"estimate_mb"`
		EstRef     string `json:"estimate_ref"`
		Source     string `json:"sample_source"`
		Censored   bool   `json:"censored"`
		Reason     string `json:"censor_reason"`
		SampleN    int    `json:"sample_n"`
		AcceptedN  int    `json:"accepted_n"`
		P50        int64  `json:"p50_mb"`
		P90        int64  `json:"p90_mb"`
		MaxRSS     int64  `json:"max_rss_mb"`
		CPUMs      int64  `json:"cpu_ms"`
		RusageMax  int64  `json:"rusage_max_rss_mb"`
		PeakProcs  int    `json:"peak_procs"`
	}
	raw, _ := json.Marshal(semantic{
		rec.ProfileKey, rec.Agent, rec.Lane, rec.EstimateMB, rec.EstimateRef, rec.SampleSource,
		rec.Censored, rec.CensorReason, rec.SampleN, rec.AcceptedN, rec.P50MB, rec.P90MB,
		rec.MaxRSSMB, rec.CPUMs, rec.RusageMaxRSSMB, rec.PeakProcs,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ReplaceResourceProfiles atomically replaces the entire materialized profile
// set. Raw resource_samples rows are untouched, so this operation is
// recomputable and idempotent. Empty profiles clears the table.
func (s *Store) ReplaceResourceProfiles(ctx context.Context, recs []ResourceProfileRecord) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	for i := range recs {
		if err := validResourceProfile(&recs[i]); err != nil {
			return err
		}
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM resource_profiles`); err != nil {
			return fmt.Errorf("bridgedb: clear resource profiles: %w", err)
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO resource_profiles(
			profile_key,agent,lane,estimate_mb,estimate_ref,sample_source,censored,censor_reason,
			sample_n,accepted_n,p50_mb,p90_mb,max_rss_mb,cpu_ms,rusage_max_rss_mb,peak_procs,
			materialized_at_ms,content_hash) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return fmt.Errorf("bridgedb: prepare resource profile: %w", err)
		}
		defer stmt.Close()
		for i := range recs {
			r := &recs[i]
			if _, err := stmt.ExecContext(ctx, r.ProfileKey, r.Agent, r.Lane, r.EstimateMB, r.EstimateRef,
				r.SampleSource, boolInt(r.Censored), r.CensorReason, r.SampleN, r.AcceptedN,
				r.P50MB, r.P90MB, r.MaxRSSMB, r.CPUMs, r.RusageMaxRSSMB, r.PeakProcs,
				r.MaterializedAtMS, r.ContentHash); err != nil {
				return fmt.Errorf("bridgedb: insert resource profile %s: %w", r.ProfileKey, err)
			}
		}
		return nil
	})
}

// ListResourceProfiles returns materialized profiles ordered by profile_key.
func (s *Store) ListResourceProfiles(ctx context.Context, f ResourceProfileFilter) ([]ResourceProfileRecord, error) {
	var where []string
	var args []any
	if v := strings.TrimSpace(f.Agent); v != "" {
		where = append(where, "agent=?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Lane); v != "" {
		where = append(where, "lane=?")
		args = append(args, v)
	}
	if f.Censored != nil {
		where = append(where, "censored=?")
		args = append(args, boolInt(*f.Censored))
	}
	q := `SELECT profile_key,agent,lane,estimate_mb,estimate_ref,sample_source,censored,
		censor_reason,sample_n,accepted_n,p50_mb,p90_mb,max_rss_mb,cpu_ms,rusage_max_rss_mb,
		peak_procs,materialized_at_ms,content_hash FROM resource_profiles`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY profile_key"
	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list resource profiles: %w", err)
	}
	defer rows.Close()
	var out []ResourceProfileRecord
	for rows.Next() {
		var r ResourceProfileRecord
		var censored int
		if err := rows.Scan(&r.ProfileKey, &r.Agent, &r.Lane, &r.EstimateMB, &r.EstimateRef,
			&r.SampleSource, &censored, &r.CensorReason, &r.SampleN, &r.AcceptedN, &r.P50MB,
			&r.P90MB, &r.MaxRSSMB, &r.CPUMs, &r.RusageMaxRSSMB, &r.PeakProcs,
			&r.MaterializedAtMS, &r.ContentHash); err != nil {
			return nil, fmt.Errorf("bridgedb: scan resource profile: %w", err)
		}
		r.Censored = censored != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetResourceProfile returns one profile by key, or ErrNotFound.
func (s *Store) GetResourceProfile(ctx context.Context, key string) (ResourceProfileRecord, error) {
	list, err := s.ListResourceProfiles(ctx, ResourceProfileFilter{})
	if err != nil {
		return ResourceProfileRecord{}, err
	}
	for _, r := range list {
		if r.ProfileKey == key {
			return r, nil
		}
	}
	return ResourceProfileRecord{}, ErrNotFound
}

// SortResourceProfiles is a small deterministic helper shared by tests and the
// materializer.
func SortResourceProfiles(recs []ResourceProfileRecord) {
	sort.Slice(recs, func(i, j int) bool { return recs[i].ProfileKey < recs[j].ProfileKey })
}
