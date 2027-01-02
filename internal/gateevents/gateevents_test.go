package gateevents

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "gate-events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// S1 happy + S6 behavior: event fields complete, summary line countable.
func TestJudgeOnceWritesEventAndSummary(t *testing.T) {
	s := openTest(t)
	ev, reused, err := s.JudgeOnce(Event{RowID: "r1", Transition: "ready->red", InputHash: "h1",
		Verdict: "pass", Codes: []string{}, InputRefs: []string{"env:x"}, Judge: "entry", Revision: 1})
	if err != nil || reused {
		t.Fatalf("reused=%v err=%v", reused, err)
	}
	if ev.EventID == "" || ev.Verdict != "pass" {
		t.Fatalf("bad event %+v", ev)
	}
	sum, err := s.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if sum.Judged != 1 || sum.Passed != 1 || sum.Total != 1 {
		t.Fatalf("summary %+v", sum)
	}
	if got := sum.Line(); got != "gate_events:判1 复用0 过1 拦0 豁免0 总1" {
		t.Fatalf("line %q", got)
	}
}

// S2 boundary: same input judged once; changed input new event.
func TestSameInputJudgedOnce(t *testing.T) {
	s := openTest(t)
	in := Event{RowID: "r1", Transition: "green->blue", InputHash: "h1", Verdict: "block", Codes: []string{"R13"}, Judge: "exit"}
	if _, _, err := s.JudgeOnce(in); err != nil {
		t.Fatal(err)
	}
	ev, reused, err := s.JudgeOnce(in)
	if err != nil || !reused || ev.Verdict != "block" {
		t.Fatalf("reused=%v ev=%+v err=%v", reused, ev, err)
	}
	in.InputHash = "h2"
	if _, reused, err := s.JudgeOnce(in); err != nil || reused {
		t.Fatalf("changed input reused=%v err=%v", reused, err)
	}
	sum, _ := s.Summary()
	if sum.Total != 2 || sum.Reused != 1 || sum.Blocked != 2 {
		t.Fatalf("summary %+v", sum)
	}
}

// S3 error: duplicate insert idempotent; UPDATE/DELETE rejected by triggers.
func TestAppendOnly(t *testing.T) {
	s := openTest(t)
	ev, _, err := s.JudgeOnce(Event{RowID: "r1", Transition: "t", InputHash: "h", Verdict: "exempt", Judge: "anchor"})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.append(ev)
	if err != nil || n != 0 {
		t.Fatalf("dup insert n=%d err=%v", n, err)
	}
	if _, err := s.db.Exec(`UPDATE keeper_gate_events SET verdict='pass'`); err == nil {
		t.Fatal("UPDATE not rejected")
	}
	if _, err := s.db.Exec(`DELETE FROM keeper_gate_events`); err == nil {
		t.Fatal("DELETE not rejected")
	}
	var _ *sql.DB = s.db
}

// S8 presentation: empty store neutral zero line, no error.
func TestEmptySummaryNeutral(t *testing.T) {
	s := openTest(t)
	sum, err := s.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if got := sum.Line(); got != "gate_events:判0 复用0 过0 拦0 豁免0 总0" {
		t.Fatalf("line %q", got)
	}
}

// S5 regression: block codes preserved verbatim (gate name + code).
func TestBlockCodesPreserved(t *testing.T) {
	s := openTest(t)
	ev, _, err := s.JudgeOnce(Event{RowID: "r9", Transition: "ready->red", InputHash: "hx",
		Verdict: "block", Codes: []string{"R13"}, Judge: "entry"})
	if err != nil {
		t.Fatal(err)
	}
	again, reused, err := s.JudgeOnce(Event{RowID: "r9", Transition: "ready->red", InputHash: "hx", Judge: "entry"})
	if err != nil || !reused || len(again.Codes) != 1 || again.Codes[0] != "R13" || again.EventID != ev.EventID {
		t.Fatalf("again=%+v reused=%v err=%v", again, reused, err)
	}
}
