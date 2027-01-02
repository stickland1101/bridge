// Package gateevents is the append-only keeper gate verdict store
// (db-hub-gate-events): machine-gate verdicts are immutable events in
// keeper_gate_events; row-level gate_cache/envelope verdicts are caches only.
// Same (row, transition, input_hash) is judged once and reused thereafter.
package gateevents

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Event struct {
	EventID    string   `json:"event_id"`
	RowID      string   `json:"row_id"`
	Transition string   `json:"transition"`
	InputHash  string   `json:"input_hash"`
	Verdict    string   `json:"verdict"` // pass|block|exempt
	Codes      []string `json:"codes"`
	InputRefs  []string `json:"input_refs"`
	Judge      string   `json:"judge"`
	Revision   int      `json:"revision"`
	CreatedMS  int64    `json:"created_ms"`
}

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS keeper_gate_events(
 event_id TEXT PRIMARY KEY, row_id TEXT NOT NULL, transition TEXT NOT NULL,
 input_hash TEXT NOT NULL, verdict TEXT NOT NULL, codes_json TEXT NOT NULL,
 input_refs_json TEXT NOT NULL, judge TEXT NOT NULL, revision INTEGER NOT NULL,
 created_ms INTEGER NOT NULL);
CREATE TRIGGER IF NOT EXISTS keeper_gate_events_no_update
 BEFORE UPDATE ON keeper_gate_events
 BEGIN SELECT RAISE(ABORT,'keeper_gate_events append-only'); END;
CREATE TRIGGER IF NOT EXISTS keeper_gate_events_no_delete
 BEFORE DELETE ON keeper_gate_events
 BEGIN SELECT RAISE(ABORT,'keeper_gate_events append-only'); END;
CREATE TABLE IF NOT EXISTS keeper_gate_reuse(
 event_id TEXT NOT NULL, reused_ms INTEGER NOT NULL);`

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func eventID(e Event) string {
	h := sha256.Sum256([]byte(strings.Join([]string{e.RowID, e.Transition, e.InputHash}, "\x00")))
	return hex.EncodeToString(h[:])
}

// append inserts idempotently; returns rows inserted (0 = duplicate).
func (s *Store) append(e Event) (int64, error) {
	codes, _ := json.Marshal(e.Codes)
	refs, _ := json.Marshal(e.InputRefs)
	res, err := s.db.Exec(`INSERT OR IGNORE INTO keeper_gate_events
	 VALUES(?,?,?,?,?,?,?,?,?,?)`, e.EventID, e.RowID, e.Transition, e.InputHash,
		e.Verdict, string(codes), string(refs), e.Judge, e.Revision, e.CreatedMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// JudgeOnce returns the cached verdict for identical input (reused=true,
// no new event), otherwise appends a new immutable event.
func (s *Store) JudgeOnce(in Event) (Event, bool, error) {
	in.EventID = eventID(in)
	var ev Event
	var codes, refs string
	err := s.db.QueryRow(`SELECT event_id,row_id,transition,input_hash,verdict,
	 codes_json,input_refs_json,judge,revision,created_ms
	 FROM keeper_gate_events WHERE event_id=?`, in.EventID).
		Scan(&ev.EventID, &ev.RowID, &ev.Transition, &ev.InputHash, &ev.Verdict,
			&codes, &refs, &ev.Judge, &ev.Revision, &ev.CreatedMS)
	if err == nil {
		json.Unmarshal([]byte(codes), &ev.Codes)
		json.Unmarshal([]byte(refs), &ev.InputRefs)
		_, err = s.db.Exec(`INSERT INTO keeper_gate_reuse VALUES(?,?)`,
			ev.EventID, time.Now().UnixMilli())
		return ev, true, err
	}
	if err != sql.ErrNoRows {
		return Event{}, false, err
	}
	if in.CreatedMS == 0 {
		in.CreatedMS = time.Now().UnixMilli()
	}
	if in.Codes == nil {
		in.Codes = []string{}
	}
	if in.InputRefs == nil {
		in.InputRefs = []string{}
	}
	if _, err := s.append(in); err != nil {
		return Event{}, false, err
	}
	return in, false, nil
}

type Summary struct{ Judged, Reused, Passed, Blocked, Exempt, Total int }

func (s *Store) Summary() (Summary, error) {
	var sum Summary
	err := s.db.QueryRow(`SELECT COUNT(*),
	 COALESCE(SUM(verdict='pass'),0), COALESCE(SUM(verdict='block'),0),
	 COALESCE(SUM(verdict='exempt'),0) FROM keeper_gate_events`).
		Scan(&sum.Total, &sum.Passed, &sum.Blocked, &sum.Exempt)
	if err != nil {
		return sum, err
	}
	sum.Judged = sum.Total
	err = s.db.QueryRow(`SELECT COUNT(*) FROM keeper_gate_reuse`).Scan(&sum.Reused)
	return sum, err
}

// Line is the keeper one-line segment; empty store renders neutral zeros (S8).
func (sum Summary) Line() string {
	return fmt.Sprintf("gate_events:判%d 复用%d 过%d 拦%d 豁免%d 总%d",
		sum.Judged, sum.Reused, sum.Passed, sum.Blocked, sum.Exempt, sum.Total)
}
