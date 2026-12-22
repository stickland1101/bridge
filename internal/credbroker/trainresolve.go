package credbroker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	_ "modernc.org/sqlite"
)

// ErrTrainNotFound is returned when the pipeline trains table has no row for
// the requested train_id. Callers convert it into a stable denial code.
var ErrTrainNotFound = errors.New("train not found")

// TrainRecord is the minimal self-verification view of a pipeline trains row
// plus the latest gate_runs evidence for the same train. It is read-only: the
// broker never mutates pipeline tables.
type TrainRecord struct {
	TrainID  string
	ChangeID string
	Repo     string
	Branch   string
	HeadSHA  string
	State    string

	// Candidate coordinates recorded on the train (usually in
	// trains.metadata_json). The gate-run coordinates are kept separately so
	// the lander can reject a train whose recorded candidate does not match
	// the GREEN tree that gate_runs actually tested.
	CandidateParentSHA string
	CandidateHeadSHA   string
	TreeHash           string
	CandidateTreeHash  string
	TestedTreeHash     string
	Verdict            string
	GateVerdict        string

	// Short aliases accepted from fixtures/metadata for the same coordinates.
	CandidateParent string
	CandidateHead   string
	CandidateTree   string
	TestedTree      string
	GateParent      string
	GateHead        string
	GateTree        string

	GateCandidateParentSHA string
	GateCandidateHeadSHA   string
	GateTreeHash           string
}

// TrainLookup resolves one train_id from the pipeline trains table. It is a
// seam for fixtures; production uses DefaultTrainLookup over BRIDGE_DB.
type TrainLookup func(ctx context.Context, trainID string) (TrainRecord, error)

func firstTrainValue(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func nestedJSONObject(m map[string]any, key string) map[string]any {
	if v, ok := m[key]; ok {
		if mm, ok := v.(map[string]any); ok {
			return mm
		}
	}
	return nil
}

func metadataString(m map[string]any, keys ...string) string {
	layers := []map[string]any{
		m,
		nestedJSONObject(m, "candidate"),
		nestedJSONObject(m, "gate"),
		nestedJSONObject(m, "land"),
	}
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		for _, key := range keys {
			if v, ok := layer[key].(string); ok {
				if s := strings.TrimSpace(v); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func applyTrainMetadata(rec *TrainRecord, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return
	}
	if v := metadataString(m, "candidate_parent_sha", "candidate_parent", "parent_sha"); v != "" {
		rec.CandidateParentSHA = v
	}
	if v := metadataString(m, "candidate_head_sha", "candidate_head", "candidate_commit"); v != "" {
		rec.CandidateHeadSHA = v
	}
	if v := metadataString(m, "candidate_tree_hash", "candidate_tree", "tree_hash"); v != "" {
		rec.TreeHash = v
		rec.CandidateTreeHash = v
	}
	if v := metadataString(m, "tested_tree_hash"); v != "" {
		rec.TestedTreeHash = v
	}
	if v := metadataString(m, "gate_verdict", "verdict"); v != "" {
		rec.GateVerdict = strings.ToUpper(v)
		rec.Verdict = strings.ToUpper(v)
	}
}

// DefaultTrainLookup reads the pipeline `trains` table and the latest
// gate_runs row opened read-only from BRIDGE_DB. Missing BRIDGE_DB or a
// missing/unreadable trains table fails with an error that mentions "trains"
// so callers deny closed and operators can distinguish "no trains wiring"
// from "unknown train_id". Optional metadata_json/gate_runs columns/tables are
// read when present and left empty when absent (backward compatible with
// batch-0 fixtures).
func DefaultTrainLookup(getenv func(string) string) TrainLookup {
	return func(ctx context.Context, trainID string) (TrainRecord, error) {
		id := strings.TrimSpace(trainID)
		if id == "" {
			return TrainRecord{}, fmt.Errorf("trains lookup requires a non-empty train_id")
		}
		dbPath := strings.TrimSpace(getenv("BRIDGE_DB"))
		if dbPath == "" {
			return TrainRecord{}, fmt.Errorf("trains table lookup unavailable: BRIDGE_DB is unset")
		}
		if _, err := os.Stat(dbPath); err != nil {
			return TrainRecord{}, fmt.Errorf("trains table lookup unavailable: BRIDGE_DB missing: %w", err)
		}
		// Open the shared bridge.db strictly read-only: the broker is a reader
		// of the pipeline trains/gate_runs tables and must never create or write the DB.
		db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
		if err != nil {
			return TrainRecord{}, fmt.Errorf("trains table open failed: %w", err)
		}
		defer db.Close()
		var rec TrainRecord
		err = db.QueryRowContext(ctx,
			`SELECT train_id, change_id, repo, branch, head_sha, state FROM trains WHERE train_id = ?`,
			id,
		).Scan(&rec.TrainID, &rec.ChangeID, &rec.Repo, &rec.Branch, &rec.HeadSHA, &rec.State)
		if errors.Is(err, sql.ErrNoRows) {
			return TrainRecord{}, fmt.Errorf("%w: %s", ErrTrainNotFound, id)
		}
		if err != nil {
			return TrainRecord{}, fmt.Errorf("trains table lookup failed: %w", err)
		}

		// Optional metadata_json column (batch-0 trains table did not have it).
		var metaRaw string
		if err := db.QueryRowContext(ctx, `SELECT metadata_json FROM trains WHERE train_id = ?`, id).Scan(&metaRaw); err == nil {
			applyTrainMetadata(&rec, metaRaw)
		}

		// Optional gate_runs table/row: the latest run for this train is the
		// gate evidence; an older GREEN run never overrides a newer RED/UNKNOWN.
		var hasGate int
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name='gate_runs'`).Scan(&hasGate); err == nil && hasGate > 0 {
			var parent, head, tree, verdict string
			err := db.QueryRowContext(ctx,
				`SELECT candidate_parent_sha, candidate_head_sha, tree_hash, verdict
				 FROM gate_runs WHERE train_id = ?
				 ORDER BY created_at_ms DESC, run_id DESC LIMIT 1`, id,
			).Scan(&parent, &head, &tree, &verdict)
			if err == nil {
				rec.GateCandidateParentSHA = strings.TrimSpace(parent)
				rec.GateCandidateHeadSHA = strings.TrimSpace(head)
				rec.GateTreeHash = strings.TrimSpace(tree)
				rec.TestedTreeHash = strings.TrimSpace(tree)
				rec.GateVerdict = strings.ToUpper(strings.TrimSpace(verdict))
				rec.Verdict = rec.GateVerdict
			}
		}
		return rec, nil
	}
}
