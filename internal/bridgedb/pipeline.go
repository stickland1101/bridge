package bridgedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Pipeline change/train/event projection.
//
// changes and trains are current-state projections owned by the
// reconciler-owner; train_changes is the explicit train<->change relation row
// written in the same transaction; pipeline_events is append-only history. No
// update/delete API is exposed for pipeline_events, and event_key is stable so
// replaying the same observation is a no-op instead of duplicating history.

const (
	PipelineSourceOwner = "reconciler-owner"

	pipelineMaxIDBytes      = 1024
	pipelineMaxTextBytes    = 2048
	pipelineMaxMetadataJSON = 16 << 10
)

// PipelineChange is one row in changes.
type PipelineChange struct {
	ChangeID     string `json:"change_id"`
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	LaneID       string `json:"lane_id"`
	ExternalID   string `json:"external_id"`
	HeadSHA      string `json:"head_sha"`
	Marker       string `json:"marker"`
	State        string `json:"state"`
	Source       string `json:"source"`
	CreatedAtMS  int64  `json:"created_at_ms"`
	UpdatedAtMS  int64  `json:"updated_at_ms"`
	MetadataJSON string `json:"metadata_json"`
}

// PipelineTrain is one row in trains.
type PipelineTrain struct {
	TrainID      string `json:"train_id"`
	ChangeID     string `json:"change_id"`
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	LaneID       string `json:"lane_id"`
	HeadSHA      string `json:"head_sha"`
	Marker       string `json:"marker"`
	State        string `json:"state"`
	Phase        string `json:"phase"`
	Source       string `json:"source"`
	CreatedAtMS  int64  `json:"created_at_ms"`
	UpdatedAtMS  int64  `json:"updated_at_ms"`
	DeployedAtMS int64  `json:"deployed_at_ms"`
	MetadataJSON string `json:"metadata_json"`
}

// PipelineTrainChange is one row in the train_changes join table: the
// explicit train<->change relation with the train payload snapshot.
type PipelineTrainChange struct {
	TrainID     string `json:"train_id"`
	ChangeID    string `json:"change_id"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	LaneID      string `json:"lane_id"`
	HeadSHA     string `json:"head_sha"`
	Marker      string `json:"marker"`
	State       string `json:"state"`
	Phase       string `json:"phase"`
	Source      string `json:"source"`
	PayloadJSON string `json:"payload_json"`
	CreatedAtMS int64  `json:"created_at_ms"`
	UpdatedAtMS int64  `json:"updated_at_ms"`
}

// PipelineEvent is one immutable row in pipeline_events.
type PipelineEvent struct {
	EventID     int64  `json:"event_id"`
	EventKey    string `json:"event_key"`
	ChangeID    string `json:"change_id"`
	TrainID     string `json:"train_id"`
	LaneID      string `json:"lane_id"`
	Kind        string `json:"kind"`
	FromState   string `json:"from_state"`
	ToState     string `json:"to_state"`
	Source      string `json:"source"`
	Reason      string `json:"reason"`
	PayloadJSON string `json:"payload_json"`
	CreatedAtMS int64  `json:"created_at_ms"`
}

// PipelineObservation is one transactional change+train+history observation.
type PipelineObservation struct {
	Change PipelineChange
	Train  PipelineTrain
}

// PipelineWriteResult reports what an observation changed.
type PipelineWriteResult struct {
	Change         PipelineChange `json:"change"`
	Train          PipelineTrain  `json:"train"`
	ChangeCreated  bool           `json:"change_created"`
	TrainCreated   bool           `json:"train_created"`
	ChangeChanged  bool           `json:"change_changed"`
	TrainChanged   bool           `json:"train_changed"`
	EventsAppended int            `json:"events_appended"`
}

// PipelineSnapshot is the reader view of the pipeline tables.
type PipelineSnapshot struct {
	Changes      []PipelineChange      `json:"changes"`
	Trains       []PipelineTrain       `json:"trains"`
	TrainChanges []PipelineTrainChange `json:"train_changes"`
	Events       []PipelineEvent       `json:"pipeline_events"`
	Counts       map[string]int        `json:"counts"`
}

// PipelineReconcileResult compares lanes against the pipeline projection.
type PipelineReconcileResult struct {
	Lanes               int      `json:"lanes"`
	Changes             int      `json:"changes"`
	Trains              int      `json:"trains"`
	TrainChanges        int      `json:"train_changes"`
	Events              int      `json:"pipeline_events"`
	MissingChanges      []string `json:"missing_changes,omitempty"`
	MissingTrains       []string `json:"missing_trains,omitempty"`
	MissingTrainChanges []string `json:"missing_train_changes,omitempty"`
	MissingChangeEvents []string `json:"missing_change_events,omitempty"`
	MissingTrainEvents  []string `json:"missing_train_events,omitempty"`
	StateMismatches     []string `json:"state_mismatches,omitempty"`
	OrphanChangeEvents  []string `json:"orphan_change_events,omitempty"`
	OrphanTrainChanges  []string `json:"orphan_train_changes,omitempty"`
	OK                  bool     `json:"ok"`
}

func trimPipelineText(v string, max int) string {
	v = strings.TrimSpace(v)
	if max > 0 && len(v) > max {
		v = v[:max]
	}
	return v
}

func normalizePipelineChange(in PipelineChange, nowMS int64) (PipelineChange, error) {
	in.ChangeID = trimPipelineText(in.ChangeID, pipelineMaxIDBytes)
	if in.ChangeID == "" {
		return in, fmt.Errorf("%w: pipeline change_id required", ErrInvalid)
	}
	in.Repo = trimPipelineText(in.Repo, pipelineMaxTextBytes)
	in.Branch = trimPipelineText(in.Branch, pipelineMaxTextBytes)
	in.LaneID = trimPipelineText(in.LaneID, pipelineMaxIDBytes)
	in.ExternalID = trimPipelineText(in.ExternalID, pipelineMaxIDBytes)
	in.HeadSHA = trimPipelineText(in.HeadSHA, 128)
	in.Marker = trimPipelineText(in.Marker, pipelineMaxTextBytes)
	in.State = trimPipelineText(in.State, 128)
	if in.State == "" {
		in.State = "observed"
	}
	in.Source = trimPipelineText(in.Source, 128)
	if in.Source == "" {
		in.Source = PipelineSourceOwner
	}
	meta, err := normalizeJSON(in.MetadataJSON, pipelineMaxMetadataJSON)
	if err != nil {
		return in, fmt.Errorf("pipeline change metadata: %w", err)
	}
	in.MetadataJSON = meta
	if in.CreatedAtMS <= 0 {
		in.CreatedAtMS = nowMS
	}
	if in.UpdatedAtMS <= 0 {
		in.UpdatedAtMS = in.CreatedAtMS
	}
	if in.UpdatedAtMS < in.CreatedAtMS {
		in.UpdatedAtMS = in.CreatedAtMS
	}
	return in, nil
}

func normalizePipelineTrain(in PipelineTrain, nowMS int64) (PipelineTrain, error) {
	in.TrainID = trimPipelineText(in.TrainID, pipelineMaxIDBytes)
	if in.TrainID == "" {
		return in, fmt.Errorf("%w: pipeline train_id required", ErrInvalid)
	}
	in.ChangeID = trimPipelineText(in.ChangeID, pipelineMaxIDBytes)
	in.Repo = trimPipelineText(in.Repo, pipelineMaxTextBytes)
	in.Branch = trimPipelineText(in.Branch, pipelineMaxTextBytes)
	in.LaneID = trimPipelineText(in.LaneID, pipelineMaxIDBytes)
	in.HeadSHA = trimPipelineText(in.HeadSHA, 128)
	in.Marker = trimPipelineText(in.Marker, pipelineMaxTextBytes)
	in.State = trimPipelineText(in.State, 128)
	if in.State == "" {
		in.State = "observed"
	}
	in.Phase = trimPipelineText(in.Phase, 128)
	if in.Phase == "" {
		in.Phase = "observed"
	}
	in.Source = trimPipelineText(in.Source, 128)
	if in.Source == "" {
		in.Source = PipelineSourceOwner
	}
	meta, err := normalizeJSON(in.MetadataJSON, pipelineMaxMetadataJSON)
	if err != nil {
		return in, fmt.Errorf("pipeline train metadata: %w", err)
	}
	in.MetadataJSON = meta
	if in.CreatedAtMS <= 0 {
		in.CreatedAtMS = nowMS
	}
	if in.UpdatedAtMS <= 0 {
		in.UpdatedAtMS = in.CreatedAtMS
	}
	if in.UpdatedAtMS < in.CreatedAtMS {
		in.UpdatedAtMS = in.CreatedAtMS
	}
	if in.DeployedAtMS < 0 {
		in.DeployedAtMS = 0
	}
	return in, nil
}

const pipelineChangeCols = `change_id,repo,branch,lane_id,external_id,head_sha,marker,state,source,created_at_ms,updated_at_ms,metadata_json`
const pipelineTrainCols = `train_id,change_id,repo,branch,lane_id,head_sha,marker,state,phase,source,created_at_ms,updated_at_ms,deployed_at_ms,metadata_json`
const pipelineEventCols = `event_id,event_key,change_id,train_id,lane_id,kind,from_state,to_state,source,reason,payload_json,created_at_ms`
const pipelineTrainChangeCols = `train_id,change_id,repo,branch,lane_id,head_sha,marker,state,phase,source,payload_json,created_at_ms,updated_at_ms`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPipelineChange(row rowScanner) (PipelineChange, error) {
	var c PipelineChange
	err := row.Scan(&c.ChangeID, &c.Repo, &c.Branch, &c.LaneID, &c.ExternalID,
		&c.HeadSHA, &c.Marker, &c.State, &c.Source,
		&c.CreatedAtMS, &c.UpdatedAtMS, &c.MetadataJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return PipelineChange{}, ErrNotFound
	}
	if err != nil {
		return PipelineChange{}, fmt.Errorf("bridgedb: scan pipeline change: %w", err)
	}
	return c, nil
}

func scanPipelineTrain(row rowScanner) (PipelineTrain, error) {
	var t PipelineTrain
	err := row.Scan(&t.TrainID, &t.ChangeID, &t.Repo, &t.Branch, &t.LaneID,
		&t.HeadSHA, &t.Marker, &t.State, &t.Phase, &t.Source,
		&t.CreatedAtMS, &t.UpdatedAtMS, &t.DeployedAtMS, &t.MetadataJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return PipelineTrain{}, ErrNotFound
	}
	if err != nil {
		return PipelineTrain{}, fmt.Errorf("bridgedb: scan pipeline train: %w", err)
	}
	return t, nil
}

func scanPipelineTrainChange(row rowScanner) (PipelineTrainChange, error) {
	var tc PipelineTrainChange
	err := row.Scan(&tc.TrainID, &tc.ChangeID, &tc.Repo, &tc.Branch, &tc.LaneID,
		&tc.HeadSHA, &tc.Marker, &tc.State, &tc.Phase, &tc.Source,
		&tc.PayloadJSON, &tc.CreatedAtMS, &tc.UpdatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return PipelineTrainChange{}, ErrNotFound
	}
	if err != nil {
		return PipelineTrainChange{}, fmt.Errorf("bridgedb: scan pipeline train_changes: %w", err)
	}
	return tc, nil
}

func scanPipelineEvent(row rowScanner) (PipelineEvent, error) {
	var e PipelineEvent
	err := row.Scan(&e.EventID, &e.EventKey, &e.ChangeID, &e.TrainID, &e.LaneID,
		&e.Kind, &e.FromState, &e.ToState, &e.Source, &e.Reason,
		&e.PayloadJSON, &e.CreatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return PipelineEvent{}, ErrNotFound
	}
	if err != nil {
		return PipelineEvent{}, fmt.Errorf("bridgedb: scan pipeline event: %w", err)
	}
	return e, nil
}

func pipelineStateChanged(a, b PipelineChange) bool {
	return a.Repo != b.Repo || a.Branch != b.Branch || a.LaneID != b.LaneID ||
		a.ExternalID != b.ExternalID || a.HeadSHA != b.HeadSHA || a.Marker != b.Marker ||
		a.State != b.State || a.Source != b.Source || a.MetadataJSON != b.MetadataJSON
}

func pipelineTrainChanged(a, b PipelineTrain) bool {
	return a.ChangeID != b.ChangeID || a.Repo != b.Repo || a.Branch != b.Branch ||
		a.LaneID != b.LaneID || a.HeadSHA != b.HeadSHA || a.Marker != b.Marker ||
		a.State != b.State || a.Phase != b.Phase || a.Source != b.Source ||
		a.DeployedAtMS != b.DeployedAtMS || a.MetadataJSON != b.MetadataJSON
}

func pipelineEventDigest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

func appendPipelineEventTx(ctx context.Context, tx *sql.Tx, in PipelineEvent, nowMS int64) (int, error) {
	in.EventKey = trimPipelineText(in.EventKey, pipelineMaxTextBytes)
	if in.EventKey == "" {
		return 0, fmt.Errorf("%w: pipeline event_key required", ErrInvalid)
	}
	in.ChangeID = trimPipelineText(in.ChangeID, pipelineMaxIDBytes)
	in.TrainID = trimPipelineText(in.TrainID, pipelineMaxIDBytes)
	in.LaneID = trimPipelineText(in.LaneID, pipelineMaxIDBytes)
	in.Kind = trimPipelineText(in.Kind, 128)
	if in.Kind == "" {
		return 0, fmt.Errorf("%w: pipeline event kind required", ErrInvalid)
	}
	in.FromState = trimPipelineText(in.FromState, 128)
	in.ToState = trimPipelineText(in.ToState, 128)
	in.Source = trimPipelineText(in.Source, 128)
	if in.Source == "" {
		in.Source = PipelineSourceOwner
	}
	in.Reason = trimPipelineText(in.Reason, pipelineMaxTextBytes)
	meta, err := normalizeJSON(in.PayloadJSON, pipelineMaxMetadataJSON)
	if err != nil {
		return 0, fmt.Errorf("pipeline event payload: %w", err)
	}
	in.PayloadJSON = meta
	if in.CreatedAtMS <= 0 {
		in.CreatedAtMS = nowMS
	}
	existing, err := scanPipelineEvent(tx.QueryRowContext(ctx,
		`SELECT `+pipelineEventCols+` FROM pipeline_events WHERE event_key=?`, in.EventKey))
	if err == nil {
		if existing.ChangeID != in.ChangeID || existing.TrainID != in.TrainID ||
			existing.LaneID != in.LaneID || existing.Kind != in.Kind ||
			existing.FromState != in.FromState || existing.ToState != in.ToState ||
			existing.Source != in.Source || existing.Reason != in.Reason ||
			existing.PayloadJSON != in.PayloadJSON || existing.CreatedAtMS != in.CreatedAtMS {
			return 0, fmt.Errorf("%w: pipeline event_key %q is immutable and already differs", ErrConflict, in.EventKey)
		}
		return 0, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO pipeline_events(event_key,change_id,train_id,lane_id,kind,from_state,to_state,source,reason,payload_json,created_at_ms)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		in.EventKey, in.ChangeID, in.TrainID, in.LaneID, in.Kind,
		in.FromState, in.ToState, in.Source, in.Reason, in.PayloadJSON, in.CreatedAtMS); err != nil {
		return 0, fmt.Errorf("bridgedb: append pipeline event: %w", err)
	}
	return 1, nil
}

// AppendPipelineEvent appends one immutable history row. Replaying the exact
// same event_key+payload is idempotent; reusing a key with different content is
// a conflict so history can never be rewritten.
func (s *Store) AppendPipelineEvent(ctx context.Context, in PipelineEvent) (PipelineEvent, bool, error) {
	if s.degraded != "" {
		return PipelineEvent{}, false, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PipelineEvent{}, false, fmt.Errorf("bridgedb: begin pipeline event: %w", err)
	}
	defer tx.Rollback()
	added, err := appendPipelineEventTx(ctx, tx, in, s.nowMS())
	if err != nil {
		return PipelineEvent{}, false, err
	}
	out, err := scanPipelineEvent(tx.QueryRowContext(ctx,
		`SELECT `+pipelineEventCols+` FROM pipeline_events WHERE event_key=?`, strings.TrimSpace(in.EventKey)))
	if err != nil {
		return PipelineEvent{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return PipelineEvent{}, false, fmt.Errorf("bridgedb: commit pipeline event: %w", err)
	}
	return out, added > 0, nil
}

func pipelineTrainChangePayload(t PipelineTrain) string {
	b, err := json.Marshal(map[string]any{
		"train_id": t.TrainID, "change_id": t.ChangeID, "repo": t.Repo,
		"branch": t.Branch, "lane_id": t.LaneID, "head_sha": t.HeadSHA,
		"marker": t.Marker, "state": t.State, "phase": t.Phase,
		"source": t.Source, "deployed_at_ms": t.DeployedAtMS,
	})
	if err != nil || len(b) == 0 {
		return "{}"
	}
	return string(b)
}

// writePipelineTrainChangeTx upserts the explicit train<->change relation in
// the same transaction as the change/train projection. Older observations
// never regress an existing relation row.
func writePipelineTrainChangeTx(ctx context.Context, tx *sql.Tx, t PipelineTrain, nowMS int64) error {
	in := PipelineTrainChange{
		TrainID: t.TrainID, ChangeID: t.ChangeID, Repo: t.Repo, Branch: t.Branch,
		LaneID: t.LaneID, HeadSHA: t.HeadSHA, Marker: t.Marker, State: t.State,
		Phase: t.Phase, Source: t.Source, PayloadJSON: pipelineTrainChangePayload(t),
		CreatedAtMS: t.CreatedAtMS, UpdatedAtMS: t.UpdatedAtMS,
	}
	if in.CreatedAtMS <= 0 {
		in.CreatedAtMS = nowMS
	}
	if in.UpdatedAtMS <= 0 {
		in.UpdatedAtMS = in.CreatedAtMS
	}
	existing, err := scanPipelineTrainChange(tx.QueryRowContext(ctx,
		`SELECT `+pipelineTrainChangeCols+` FROM train_changes WHERE train_id=? AND change_id=?`,
		in.TrainID, in.ChangeID))
	switch {
	case errors.Is(err, ErrNotFound):
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO train_changes(`+pipelineTrainChangeCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			in.TrainID, in.ChangeID, in.Repo, in.Branch, in.LaneID, in.HeadSHA,
			in.Marker, in.State, in.Phase, in.Source, in.PayloadJSON,
			in.CreatedAtMS, in.UpdatedAtMS); err != nil {
			return fmt.Errorf("bridgedb: insert pipeline train_changes: %w", err)
		}
		return nil
	case err != nil:
		return err
	}
	if in.UpdatedAtMS < existing.UpdatedAtMS {
		return nil
	}
	final := existing
	final.Repo = firstNonEmptyString(in.Repo, existing.Repo)
	final.Branch = firstNonEmptyString(in.Branch, existing.Branch)
	final.LaneID = firstNonEmptyString(in.LaneID, existing.LaneID)
	final.HeadSHA = firstNonEmptyString(in.HeadSHA, existing.HeadSHA)
	final.Marker = firstNonEmptyString(in.Marker, existing.Marker)
	final.State = in.State
	final.Phase = in.Phase
	final.Source = in.Source
	final.PayloadJSON = in.PayloadJSON
	final.CreatedAtMS = minPositive64(existing.CreatedAtMS, in.CreatedAtMS)
	final.UpdatedAtMS = in.UpdatedAtMS
	if final == existing {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE train_changes SET repo=?,branch=?,lane_id=?,head_sha=?,marker=?,state=?,phase=?,source=?,payload_json=?,created_at_ms=?,updated_at_ms=? WHERE train_id=? AND change_id=?`,
		final.Repo, final.Branch, final.LaneID, final.HeadSHA, final.Marker,
		final.State, final.Phase, final.Source, final.PayloadJSON,
		final.CreatedAtMS, final.UpdatedAtMS, final.TrainID, final.ChangeID); err != nil {
		return fmt.Errorf("bridgedb: update pipeline train_changes: %w", err)
	}
	return nil
}

// RecordPipelineObservation materializes one change+train projection, its
// train_changes relation row, and any resulting append-only events in a single
// transaction. Replaying the same observation is idempotent: timestamps never
// regress and no duplicate history is appended.
func (s *Store) RecordPipelineObservation(ctx context.Context, obs PipelineObservation) (PipelineWriteResult, error) {
	if s.degraded != "" {
		return PipelineWriteResult{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	nowMS := s.nowMS()
	inChange, err := normalizePipelineChange(obs.Change, nowMS)
	if err != nil {
		return PipelineWriteResult{}, err
	}
	inTrain, err := normalizePipelineTrain(obs.Train, nowMS)
	if err != nil {
		return PipelineWriteResult{}, err
	}
	if inTrain.ChangeID == "" {
		inTrain.ChangeID = inChange.ChangeID
	}
	if inTrain.ChangeID != inChange.ChangeID {
		return PipelineWriteResult{}, fmt.Errorf("%w: train change_id %q != change_id %q", ErrInvalid, inTrain.ChangeID, inChange.ChangeID)
	}
	if inTrain.LaneID == "" {
		inTrain.LaneID = inChange.LaneID
	}
	if inTrain.Repo == "" {
		inTrain.Repo = inChange.Repo
	}
	if inTrain.Branch == "" {
		inTrain.Branch = inChange.Branch
	}
	if inTrain.HeadSHA == "" {
		inTrain.HeadSHA = inChange.HeadSHA
	}
	if inTrain.Marker == "" {
		inTrain.Marker = inChange.Marker
	}
	if inTrain.CreatedAtMS < inChange.CreatedAtMS {
		inTrain.CreatedAtMS = inChange.CreatedAtMS
	}
	if inTrain.UpdatedAtMS < inTrain.CreatedAtMS {
		inTrain.UpdatedAtMS = inTrain.CreatedAtMS
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PipelineWriteResult{}, fmt.Errorf("bridgedb: begin pipeline observation: %w", err)
	}
	defer tx.Rollback()

	var result PipelineWriteResult
	existingChange, err := scanPipelineChange(tx.QueryRowContext(ctx,
		`SELECT `+pipelineChangeCols+` FROM changes WHERE change_id=?`, inChange.ChangeID))
	switch {
	case errors.Is(err, ErrNotFound):
		if _, err := tx.ExecContext(ctx, `INSERT INTO changes(`+pipelineChangeCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			inChange.ChangeID, inChange.Repo, inChange.Branch, inChange.LaneID,
			inChange.ExternalID, inChange.HeadSHA, inChange.Marker, inChange.State,
			inChange.Source, inChange.CreatedAtMS, inChange.UpdatedAtMS, inChange.MetadataJSON); err != nil {
			return PipelineWriteResult{}, fmt.Errorf("bridgedb: insert pipeline change: %w", err)
		}
		result.Change = inChange
		result.ChangeCreated = true
		result.ChangeChanged = true
	case err != nil:
		return PipelineWriteResult{}, err
	default:
		finalChange := existingChange
		if inChange.UpdatedAtMS >= existingChange.UpdatedAtMS {
			finalChange.Repo = firstNonEmptyString(inChange.Repo, existingChange.Repo)
			finalChange.Branch = firstNonEmptyString(inChange.Branch, existingChange.Branch)
			finalChange.LaneID = firstNonEmptyString(inChange.LaneID, existingChange.LaneID)
			finalChange.ExternalID = firstNonEmptyString(inChange.ExternalID, existingChange.ExternalID)
			finalChange.HeadSHA = firstNonEmptyString(inChange.HeadSHA, existingChange.HeadSHA)
			finalChange.Marker = firstNonEmptyString(inChange.Marker, existingChange.Marker)
			finalChange.State = inChange.State
			finalChange.Source = inChange.Source
			finalChange.MetadataJSON = inChange.MetadataJSON
			finalChange.UpdatedAtMS = inChange.UpdatedAtMS
		}
		finalChange.CreatedAtMS = minPositive64(existingChange.CreatedAtMS, inChange.CreatedAtMS)
		if pipelineStateChanged(existingChange, finalChange) || existingChange.UpdatedAtMS != finalChange.UpdatedAtMS {
			if _, err := tx.ExecContext(ctx, `UPDATE changes SET repo=?,branch=?,lane_id=?,external_id=?,head_sha=?,marker=?,state=?,source=?,updated_at_ms=?,metadata_json=? WHERE change_id=?`,
				finalChange.Repo, finalChange.Branch, finalChange.LaneID, finalChange.ExternalID,
				finalChange.HeadSHA, finalChange.Marker, finalChange.State, finalChange.Source,
				finalChange.UpdatedAtMS, finalChange.MetadataJSON, finalChange.ChangeID); err != nil {
				return PipelineWriteResult{}, fmt.Errorf("bridgedb: update pipeline change: %w", err)
			}
			result.ChangeChanged = pipelineStateChanged(existingChange, finalChange)
		}
		result.Change = finalChange
		if result.ChangeChanged {
			payload, _ := json.Marshal(map[string]any{
				"change_id": finalChange.ChangeID, "lane_id": finalChange.LaneID,
				"repo": finalChange.Repo, "branch": finalChange.Branch,
				"head_sha": finalChange.HeadSHA, "marker": finalChange.Marker,
				"state": finalChange.State, "source": finalChange.Source,
			})
			digest := pipelineEventDigest(existingChange.Repo, existingChange.Branch,
				existingChange.LaneID, existingChange.ExternalID, existingChange.HeadSHA,
				existingChange.Marker, existingChange.State, finalChange.Repo, finalChange.Branch,
				finalChange.HeadSHA, finalChange.Marker, finalChange.State, fmt.Sprint(finalChange.UpdatedAtMS))
			n, err := appendPipelineEventTx(ctx, tx, PipelineEvent{
				EventKey: "owner:change:" + finalChange.ChangeID + ":update:" + digest,
				ChangeID: finalChange.ChangeID, TrainID: inTrain.TrainID, LaneID: finalChange.LaneID,
				Kind: "change_updated", FromState: existingChange.State, ToState: finalChange.State,
				Source: finalChange.Source, Reason: "reconciler-owner observed material change",
				PayloadJSON: string(payload), CreatedAtMS: finalChange.UpdatedAtMS,
			}, nowMS)
			if err != nil {
				return PipelineWriteResult{}, err
			}
			result.EventsAppended += n
		}
	}
	if result.ChangeCreated {
		payload, _ := json.Marshal(map[string]any{
			"change_id": result.Change.ChangeID, "lane_id": result.Change.LaneID,
			"repo": result.Change.Repo, "branch": result.Change.Branch,
			"head_sha": result.Change.HeadSHA, "marker": result.Change.Marker,
			"state": result.Change.State, "source": result.Change.Source,
		})
		n, err := appendPipelineEventTx(ctx, tx, PipelineEvent{
			EventKey: "owner:change:" + result.Change.ChangeID + ":observed",
			ChangeID: result.Change.ChangeID, TrainID: inTrain.TrainID, LaneID: result.Change.LaneID,
			Kind: "change_observed", ToState: result.Change.State,
			Source: result.Change.Source, Reason: "reconciler-owner first observation",
			PayloadJSON: string(payload), CreatedAtMS: result.Change.UpdatedAtMS,
		}, nowMS)
		if err != nil {
			return PipelineWriteResult{}, err
		}
		result.EventsAppended += n
	}

	existingTrain, err := scanPipelineTrain(tx.QueryRowContext(ctx,
		`SELECT `+pipelineTrainCols+` FROM trains WHERE train_id=?`, inTrain.TrainID))
	switch {
	case errors.Is(err, ErrNotFound):
		if _, err := tx.ExecContext(ctx, `INSERT INTO trains(`+pipelineTrainCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			inTrain.TrainID, inTrain.ChangeID, inTrain.Repo, inTrain.Branch, inTrain.LaneID,
			inTrain.HeadSHA, inTrain.Marker, inTrain.State, inTrain.Phase, inTrain.Source,
			inTrain.CreatedAtMS, inTrain.UpdatedAtMS, inTrain.DeployedAtMS, inTrain.MetadataJSON); err != nil {
			return PipelineWriteResult{}, fmt.Errorf("bridgedb: insert pipeline train: %w", err)
		}
		result.Train = inTrain
		result.TrainCreated = true
		result.TrainChanged = true
	case err != nil:
		return PipelineWriteResult{}, err
	default:
		finalTrain := existingTrain
		if inTrain.UpdatedAtMS >= existingTrain.UpdatedAtMS {
			finalTrain.ChangeID = inTrain.ChangeID
			finalTrain.Repo = firstNonEmptyString(inTrain.Repo, existingTrain.Repo)
			finalTrain.Branch = firstNonEmptyString(inTrain.Branch, existingTrain.Branch)
			finalTrain.LaneID = firstNonEmptyString(inTrain.LaneID, existingTrain.LaneID)
			finalTrain.HeadSHA = firstNonEmptyString(inTrain.HeadSHA, existingTrain.HeadSHA)
			finalTrain.Marker = firstNonEmptyString(inTrain.Marker, existingTrain.Marker)
			finalTrain.State = inTrain.State
			finalTrain.Phase = inTrain.Phase
			finalTrain.Source = inTrain.Source
			finalTrain.MetadataJSON = inTrain.MetadataJSON
			finalTrain.UpdatedAtMS = inTrain.UpdatedAtMS
		}
		if inTrain.DeployedAtMS > finalTrain.DeployedAtMS {
			finalTrain.DeployedAtMS = inTrain.DeployedAtMS
		}
		finalTrain.CreatedAtMS = minPositive64(existingTrain.CreatedAtMS, inTrain.CreatedAtMS)
		if pipelineTrainChanged(existingTrain, finalTrain) || existingTrain.UpdatedAtMS != finalTrain.UpdatedAtMS {
			if _, err := tx.ExecContext(ctx, `UPDATE trains SET change_id=?,repo=?,branch=?,lane_id=?,head_sha=?,marker=?,state=?,phase=?,source=?,updated_at_ms=?,deployed_at_ms=?,metadata_json=? WHERE train_id=?`,
				finalTrain.ChangeID, finalTrain.Repo, finalTrain.Branch, finalTrain.LaneID,
				finalTrain.HeadSHA, finalTrain.Marker, finalTrain.State, finalTrain.Phase,
				finalTrain.Source, finalTrain.UpdatedAtMS, finalTrain.DeployedAtMS,
				finalTrain.MetadataJSON, finalTrain.TrainID); err != nil {
				return PipelineWriteResult{}, fmt.Errorf("bridgedb: update pipeline train: %w", err)
			}
			result.TrainChanged = pipelineTrainChanged(existingTrain, finalTrain)
		}
		result.Train = finalTrain
		if result.TrainChanged {
			payload, _ := json.Marshal(map[string]any{
				"train_id": finalTrain.TrainID, "change_id": finalTrain.ChangeID,
				"lane_id": finalTrain.LaneID, "repo": finalTrain.Repo, "branch": finalTrain.Branch,
				"head_sha": finalTrain.HeadSHA, "marker": finalTrain.Marker,
				"state": finalTrain.State, "phase": finalTrain.Phase,
			})
			digest := pipelineEventDigest(existingTrain.ChangeID, existingTrain.Repo,
				existingTrain.Branch, existingTrain.LaneID, existingTrain.HeadSHA,
				existingTrain.Marker, existingTrain.State, existingTrain.Phase,
				finalTrain.ChangeID, finalTrain.Repo, finalTrain.Branch, finalTrain.LaneID,
				finalTrain.HeadSHA, finalTrain.Marker, finalTrain.State, finalTrain.Phase,
				fmt.Sprint(finalTrain.UpdatedAtMS))
			n, err := appendPipelineEventTx(ctx, tx, PipelineEvent{
				EventKey: "owner:train:" + finalTrain.TrainID + ":update:" + digest,
				ChangeID: finalTrain.ChangeID, TrainID: finalTrain.TrainID, LaneID: finalTrain.LaneID,
				Kind: "train_updated", FromState: existingTrain.State, ToState: finalTrain.State,
				Source: finalTrain.Source, Reason: "reconciler-owner observed train change",
				PayloadJSON: string(payload), CreatedAtMS: finalTrain.UpdatedAtMS,
			}, nowMS)
			if err != nil {
				return PipelineWriteResult{}, err
			}
			result.EventsAppended += n
		}
	}
	if result.TrainCreated {
		payload, _ := json.Marshal(map[string]any{
			"train_id": result.Train.TrainID, "change_id": result.Train.ChangeID,
			"lane_id": result.Train.LaneID, "repo": result.Train.Repo, "branch": result.Train.Branch,
			"head_sha": result.Train.HeadSHA, "marker": result.Train.Marker,
			"state": result.Train.State, "phase": result.Train.Phase,
		})
		n, err := appendPipelineEventTx(ctx, tx, PipelineEvent{
			EventKey: "owner:train:" + result.Train.TrainID + ":observed",
			ChangeID: result.Train.ChangeID, TrainID: result.Train.TrainID, LaneID: result.Train.LaneID,
			Kind: "train_observed", ToState: result.Train.State,
			Source: result.Train.Source, Reason: "reconciler-owner first train observation",
			PayloadJSON: string(payload), CreatedAtMS: result.Train.UpdatedAtMS,
		}, nowMS)
		if err != nil {
			return PipelineWriteResult{}, err
		}
		result.EventsAppended += n
	}

	if err := writePipelineTrainChangeTx(ctx, tx, result.Train, nowMS); err != nil {
		return PipelineWriteResult{}, err
	}

	if err := tx.Commit(); err != nil {
		return PipelineWriteResult{}, fmt.Errorf("bridgedb: commit pipeline observation: %w", err)
	}
	return result, nil
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func minPositive64(vals ...int64) int64 {
	var out int64
	for _, v := range vals {
		if v <= 0 {
			continue
		}
		if out == 0 || v < out {
			out = v
		}
	}
	return out
}

// GetPipelineChange returns one current change row.
func (s *Store) GetPipelineChange(ctx context.Context, changeID string) (PipelineChange, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return scanPipelineChange(s.db.QueryRowContext(ctx,
		`SELECT `+pipelineChangeCols+` FROM changes WHERE change_id=?`, strings.TrimSpace(changeID)))
}

// GetPipelineTrain returns one current train row.
func (s *Store) GetPipelineTrain(ctx context.Context, trainID string) (PipelineTrain, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return scanPipelineTrain(s.db.QueryRowContext(ctx,
		`SELECT `+pipelineTrainCols+` FROM trains WHERE train_id=?`, strings.TrimSpace(trainID)))
}

// ListPipelineChanges returns changes ordered by newest update first. A limit
// <= 0 means unlimited, matching the repository-wide 0=unlimited convention.
func (s *Store) ListPipelineChanges(ctx context.Context, limit int) ([]PipelineChange, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	q := `SELECT ` + pipelineChangeCols + ` FROM changes ORDER BY updated_at_ms DESC, change_id ASC`
	args := []any{}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list pipeline changes: %w", err)
	}
	defer rows.Close()
	out := []PipelineChange{}
	for rows.Next() {
		c, err := scanPipelineChange(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate pipeline changes: %w", err)
	}
	return out, nil
}

// ListPipelineTrains returns trains ordered by newest update first.
func (s *Store) ListPipelineTrains(ctx context.Context, limit int) ([]PipelineTrain, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	q := `SELECT ` + pipelineTrainCols + ` FROM trains ORDER BY updated_at_ms DESC, train_id ASC`
	args := []any{}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list pipeline trains: %w", err)
	}
	defer rows.Close()
	out := []PipelineTrain{}
	for rows.Next() {
		t, err := scanPipelineTrain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate pipeline trains: %w", err)
	}
	return out, nil
}

// GetPipelineTrainChange returns one explicit train<->change relation row.
func (s *Store) GetPipelineTrainChange(ctx context.Context, trainID, changeID string) (PipelineTrainChange, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return scanPipelineTrainChange(s.db.QueryRowContext(ctx,
		`SELECT `+pipelineTrainChangeCols+` FROM train_changes WHERE train_id=? AND change_id=?`,
		strings.TrimSpace(trainID), strings.TrimSpace(changeID)))
}

// ListPipelineTrainChanges returns train_changes ordered by newest update first.
func (s *Store) ListPipelineTrainChanges(ctx context.Context, limit int) ([]PipelineTrainChange, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	q := `SELECT ` + pipelineTrainChangeCols + ` FROM train_changes ORDER BY updated_at_ms DESC, train_id ASC, change_id ASC`
	args := []any{}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list pipeline train_changes: %w", err)
	}
	defer rows.Close()
	out := []PipelineTrainChange{}
	for rows.Next() {
		tc, err := scanPipelineTrainChange(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate pipeline train_changes: %w", err)
	}
	return out, nil
}

// ListPipelineEvents returns immutable history in append order.
func (s *Store) ListPipelineEvents(ctx context.Context, limit int) ([]PipelineEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	q := `SELECT ` + pipelineEventCols + ` FROM pipeline_events ORDER BY event_id ASC`
	args := []any{}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list pipeline events: %w", err)
	}
	defer rows.Close()
	out := []PipelineEvent{}
	for rows.Next() {
		e, err := scanPipelineEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate pipeline events: %w", err)
	}
	return out, nil
}

// PipelineEventRetentionPolicy is the dual-limit retention policy for the
// append-only pipeline_events history. A zero dimension disables that limit.
type PipelineEventRetentionPolicy struct {
	MaxAgeMS int64 `json:"max_age_ms"`
	MaxRows  int64 `json:"max_rows"`
	DryRun   bool  `json:"dry_run,omitempty"`
}

const (
	// DefaultPipelineEventRetentionMaxAgeMS keeps pipeline history for 30 days.
	DefaultPipelineEventRetentionMaxAgeMS = int64(30 * 24 * time.Hour / time.Millisecond)
	// DefaultPipelineEventRetentionMaxRows keeps at most 200,000 newest rows.
	DefaultPipelineEventRetentionMaxRows = int64(200_000)
)

// PipelineEventPruneResult reports what PrunePipelineEvents did (or would do).
type PipelineEventPruneResult struct {
	DeletedByAge int64 `json:"deleted_by_age"`
	DeletedByCap int64 `json:"deleted_by_cap"`
	DeletedTotal int64 `json:"deleted_total"`
	Remaining    int64 `json:"remaining"`
	Protected    int64 `json:"protected_latest"`
	CutoffMS     int64 `json:"cutoff_ms,omitempty"`
	MaxRows      int64 `json:"max_rows"`
	MaxAgeMS     int64 `json:"max_age_ms"`
	DryRun       bool  `json:"dry_run,omitempty"`
}

// pipelineEventProtectedExpr marks the newest change event of every current
// change and the newest train event of every current train. ReconcilePipeline
// requires at least one such event per projection row, so retention must never
// delete the last one. Events for rows that no longer exist are not protected.
const pipelineEventProtectedExpr = `(
    (e.change_id <> '' AND e.kind IN ('change_observed','change_updated')
     AND EXISTS (SELECT 1 FROM changes c WHERE c.change_id=e.change_id)
     AND NOT EXISTS (SELECT 1 FROM pipeline_events n WHERE n.change_id=e.change_id
      AND n.kind IN ('change_observed','change_updated') AND n.event_id > e.event_id))
    OR
    (e.train_id <> '' AND e.kind IN ('train_observed','train_updated')
     AND EXISTS (SELECT 1 FROM trains t WHERE t.train_id=e.train_id)
     AND NOT EXISTS (SELECT 1 FROM pipeline_events n WHERE n.train_id=e.train_id
      AND n.kind IN ('train_observed','train_updated') AND n.event_id > e.event_id))
)`

// PrunePipelineEvents applies the pipeline_events dual-limit policy in one
// transaction. It never rewrites a row: it only deletes the oldest rows outside
// the limits, always keeping the newest change/train event for live projection
// rows. The row cap is therefore a best-effort ceiling with that protected
// floor. Open/append never call this; it is an explicit maintenance path.
func (s *Store) PrunePipelineEvents(ctx context.Context, p PipelineEventRetentionPolicy) (PipelineEventPruneResult, error) {
	res := PipelineEventPruneResult{MaxRows: p.MaxRows, MaxAgeMS: p.MaxAgeMS, DryRun: p.DryRun}
	if s == nil || s.db == nil {
		return res, fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if p.MaxAgeMS < 0 || p.MaxRows < 0 {
		return res, fmt.Errorf("%w: pipeline_events retention limits must be >= 0", ErrInvalid)
	}
	if s.degraded != "" {
		return res, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pipeline_events`).Scan(&total); err != nil {
		return res, fmt.Errorf("bridgedb: count pipeline_events: %w", err)
	}
	if p.MaxAgeMS > 0 {
		res.CutoffMS = s.nowMS() - p.MaxAgeMS
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pipeline_events e WHERE `+pipelineEventProtectedExpr).Scan(&res.Protected); err != nil {
		return res, fmt.Errorf("bridgedb: count protected pipeline_events: %w", err)
	}
	if p.MaxAgeMS > 0 {
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pipeline_events e WHERE e.created_at_ms < ? AND NOT `+pipelineEventProtectedExpr,
			res.CutoffMS).Scan(&res.DeletedByAge); err != nil {
			return res, fmt.Errorf("bridgedb: count expired pipeline_events: %w", err)
		}
	}
	remainingAfterAge := total - res.DeletedByAge
	if p.MaxRows > 0 && remainingAfterAge > p.MaxRows {
		excess := remainingAfterAge - p.MaxRows
		var deletable int64
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pipeline_events e WHERE e.created_at_ms >= ? AND NOT `+pipelineEventProtectedExpr,
			res.CutoffMS).Scan(&deletable); err != nil {
			return res, fmt.Errorf("bridgedb: count pipeline_events cap candidates: %w", err)
		}
		if excess > deletable {
			excess = deletable
		}
		res.DeletedByCap = excess
	}
	res.DeletedTotal = res.DeletedByAge + res.DeletedByCap
	res.Remaining = total - res.DeletedTotal
	if p.DryRun || res.DeletedTotal == 0 {
		return res, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("bridgedb: prune pipeline_events begin: %w", err)
	}
	defer tx.Rollback()
	if res.DeletedByAge > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM pipeline_events WHERE event_id IN (
                SELECT e.event_id FROM pipeline_events e
                WHERE e.created_at_ms < ? AND NOT `+pipelineEventProtectedExpr+`)`,
			res.CutoffMS); err != nil {
			return PipelineEventPruneResult{}, fmt.Errorf("bridgedb: prune pipeline_events by age: %w", err)
		}
	}
	if res.DeletedByCap > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM pipeline_events WHERE event_id IN (
                SELECT e.event_id FROM pipeline_events e
                WHERE e.created_at_ms >= ? AND NOT `+pipelineEventProtectedExpr+`
                ORDER BY e.created_at_ms ASC, e.event_id ASC LIMIT ?)`,
			res.CutoffMS, res.DeletedByCap); err != nil {
			return PipelineEventPruneResult{}, fmt.Errorf("bridgedb: prune pipeline_events by cap: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return PipelineEventPruneResult{}, fmt.Errorf("bridgedb: prune pipeline_events commit: %w", err)
	}
	var after int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pipeline_events`).Scan(&after); err == nil {
		res.Remaining = after
		res.DeletedTotal = total - after
	}
	return res, nil
}

// PipelineSnapshot reads all pipeline tables (limit <= 0 is unlimited).
func (s *Store) PipelineSnapshot(ctx context.Context, limit int) (PipelineSnapshot, error) {
	changes, err := s.ListPipelineChanges(ctx, limit)
	if err != nil {
		return PipelineSnapshot{}, err
	}
	trains, err := s.ListPipelineTrains(ctx, limit)
	if err != nil {
		return PipelineSnapshot{}, err
	}
	trainChanges, err := s.ListPipelineTrainChanges(ctx, limit)
	if err != nil {
		return PipelineSnapshot{}, err
	}
	events, err := s.ListPipelineEvents(ctx, limit)
	if err != nil {
		return PipelineSnapshot{}, err
	}
	return PipelineSnapshot{
		Changes: changes, Trains: trains, TrainChanges: trainChanges, Events: events,
		Counts: map[string]int{
			"changes": len(changes), "trains": len(trains),
			"train_changes": len(trainChanges), "pipeline_events": len(events),
		},
	}, nil
}

// ReconcilePipeline compares the unified lanes truth with the changes/trains/
// train_changes/pipeline_events projection. Empty slices mean the projection is
// complete; OK is only true when every lane has change+train+relation rows,
// states agree, and each projected row has append-only history.
func (s *Store) ReconcilePipeline(ctx context.Context) (PipelineReconcileResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var res PipelineReconcileResult
	for table, dst := range map[string]*int{
		"lanes": &res.Lanes, "changes": &res.Changes,
		"trains": &res.Trains, "train_changes": &res.TrainChanges,
		"pipeline_events": &res.Events,
	} {
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(dst); err != nil {
			return res, fmt.Errorf("bridgedb: count %s: %w", table, err)
		}
	}
	queryStrings := func(q string) ([]string, error) {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, rows.Err()
	}
	var err error
	if res.MissingChanges, err = queryStrings(`SELECT l.lane_id FROM lanes l
		WHERE l.lane_id NOT IN (SELECT c.lane_id FROM changes c)`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile missing changes: %w", err)
	}
	if res.MissingTrains, err = queryStrings(`SELECT c.change_id FROM changes c
		WHERE c.change_id NOT IN (SELECT t.change_id FROM trains t)`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile missing trains: %w", err)
	}
	if res.MissingTrainChanges, err = queryStrings(`SELECT t.train_id || ':' || t.change_id FROM trains t
		WHERE NOT EXISTS (SELECT 1 FROM train_changes tc WHERE tc.train_id=t.train_id AND tc.change_id=t.change_id)`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile missing train_changes: %w", err)
	}
	if res.OrphanTrainChanges, err = queryStrings(`SELECT tc.train_id || ':' || tc.change_id FROM train_changes tc
		LEFT JOIN trains t ON t.train_id=tc.train_id AND t.change_id=tc.change_id
		LEFT JOIN changes c ON c.change_id=tc.change_id
		WHERE t.train_id IS NULL OR c.change_id IS NULL`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile orphan train_changes: %w", err)
	}
	if res.MissingChangeEvents, err = queryStrings(`SELECT c.change_id FROM changes c
		WHERE NOT EXISTS (SELECT 1 FROM pipeline_events e WHERE e.change_id=c.change_id AND e.kind IN ('change_observed','change_updated'))`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile missing change events: %w", err)
	}
	if res.MissingTrainEvents, err = queryStrings(`SELECT t.train_id FROM trains t
		WHERE NOT EXISTS (SELECT 1 FROM pipeline_events e WHERE e.train_id=t.train_id AND e.kind IN ('train_observed','train_updated'))`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile missing train events: %w", err)
	}
	if res.StateMismatches, err = queryStrings(`SELECT l.lane_id || ':lane=' || l.state || ',change=' || c.state
		FROM lanes l JOIN changes c ON c.lane_id=l.lane_id WHERE l.state <> c.state`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile state mismatches: %w", err)
	}
	if res.OrphanChangeEvents, err = queryStrings(`SELECT e.event_key FROM pipeline_events e
		WHERE e.change_id <> '' AND NOT EXISTS (SELECT 1 FROM changes c WHERE c.change_id=e.change_id)`); err != nil {
		return res, fmt.Errorf("bridgedb: reconcile orphan events: %w", err)
	}
	res.OK = len(res.MissingChanges) == 0 && len(res.MissingTrains) == 0 &&
		len(res.MissingTrainChanges) == 0 && len(res.OrphanTrainChanges) == 0 &&
		len(res.MissingChangeEvents) == 0 && len(res.MissingTrainEvents) == 0 &&
		len(res.StateMismatches) == 0 && len(res.OrphanChangeEvents) == 0
	return res, nil
}
