package bridgedb

import (
	"context"
	"errors"
	"testing"

	"github.com/stickland1101/bridge/internal/spawnverdict"
)

func verdictFixture(id string) spawnverdict.Verdict {
	return spawnverdict.Verdict{
		VerdictID:         id,
		TraceID:           "trace-a",
		ConversationID:    "conv-a",
		DispatchID:        "dispatch-a",
		Wave:              2,
		Attempt:           3,
		Outcome:           spawnverdict.OutcomeFailed,
		ExternalPresent:   true,
		ExternalID:        "conv-a",
		DurMS:             1500,
		CandidateBackends: []string{"agent", "colab"},
		SelectedBackend:   "colab",
		FailureType:       "spawn_timeout",
		Detail:            "no session before deadline",
		ObservedAtMS:      1_700_000_000_000,
	}
}

func TestRecordSpawnVerdictIdempotentAndListed(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, t.TempDir(), "db-cli", SourceBridge)

	in := verdictFixture("v-1")
	first, err := s.RecordSpawnVerdict(ctx, in)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if first.VerdictID != "v-1" || !first.ExternalPresent || first.CandidateBackends[1] != "colab" {
		t.Fatalf("recorded=%+v", first)
	}
	again, err := s.RecordSpawnVerdict(ctx, in)
	if err != nil || !spawnverdict.Same(first, again) {
		t.Fatalf("idempotent: %+v err=%v", again, err)
	}
	changed := in
	changed.DurMS++
	if _, err := s.RecordSpawnVerdict(ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed verdict_id should conflict: %v", err)
	}

	other := verdictFixture("v-2")
	other.TraceID = "trace-b"
	other.ObservedAtMS = in.ObservedAtMS + 1
	if _, err := s.RecordSpawnVerdict(ctx, other); err != nil {
		t.Fatalf("record other: %v", err)
	}
	got, err := s.GetSpawnVerdict(ctx, "v-1")
	if err != nil || got.TraceID != "trace-a" {
		t.Fatalf("get: %+v err=%v", got, err)
	}
	if _, err := s.GetSpawnVerdict(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	list, err := s.ListSpawnVerdicts(ctx, "trace-a", 10)
	if err != nil || len(list) != 1 || list[0].VerdictID != "v-1" {
		t.Fatalf("list trace-a: %+v err=%v", list, err)
	}
	all, err := s.ListSpawnVerdicts(ctx, "", 1)
	if err != nil || len(all) != 1 || all[0].VerdictID != "v-2" {
		t.Fatalf("newest-first limit: %+v err=%v", all, err)
	}
	if _, err := s.ListSpawnVerdicts(ctx, "", 201); !errors.Is(err, ErrInvalid) {
		t.Fatalf("limit 201 = %v", err)
	}
}

func TestRecordSpawnVerdictRejectsLyingRecord(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, t.TempDir(), "db-cli", SourceBridge)

	in := verdictFixture("v-bad")
	in.ExternalPresent = false // external_id still set
	if _, err := s.RecordSpawnVerdict(ctx, in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("present mismatch = %v", err)
	}
	in = verdictFixture("v-bad-2")
	in.FailureType = ""
	if _, err := s.RecordSpawnVerdict(ctx, in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("failed without type = %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM spawn_verdicts`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("invalid records must not be written: n=%d err=%v", n, err)
	}
}

func TestSpawnVerdictSchemaConstraints(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, t.TempDir(), "db-cli", SourceBridge)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO spawn_verdicts
		(verdict_id, trace_id, wave, attempt, outcome, external_present, dur_ms, observed_at, created_at)
		VALUES ('raw', 'trace', 0, 1, 'failed', 0, 1, 1, 1)`); err == nil {
		t.Fatal("wave=0 must violate the CHECK")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO spawn_verdicts
		(verdict_id, trace_id, wave, attempt, outcome, external_present, external_id, failure_type, dur_ms, observed_at, created_at)
		VALUES ('raw2', 'trace', 1, 1, 'spawned', 0, '', '', 1, 1, 1)`); err == nil {
		t.Fatal("spawned without external id must violate the CHECK")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO spawn_verdicts
		(verdict_id, trace_id, wave, attempt, outcome, external_present, failure_type, dur_ms, observed_at, created_at)
		VALUES ('raw3', 'trace', 1, 1, 'failed', 0, 'dead', 1, 1, 1)`); err != nil {
		t.Fatalf("minimal failed row should be valid: %v", err)
	}
}
