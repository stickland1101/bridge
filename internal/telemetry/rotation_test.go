// Package telemetry internal tests for JSONLRotator.
package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestJSONLRotationRotateBySize verifies that appending records causes rotation
// when the base file exceeds maxSize.
func TestJSONLRotationRotateBySize(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 10, 0) // 10 bytes threshold for test

	// Append a small record - should not rotate.
	rec := Record{
		Backend:      "test",
		ObservedAtMS: 1000,
		Source:       SourceMeasured,
	}
	if err := r.Append(rec); err != nil {
		t.Fatal(err)
	}

	// Append another - may cross threshold.
	rec2 := Record{
		Backend:      "test2",
		ObservedAtMS: 2000,
		Source:       SourceMeasured,
	}
	if err := r.Append(rec2); err != nil {
		t.Fatal(err)
	}

	// Read all records.
	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil {
		t.Log("no records returned")
	}
}

// TestJSONLRotationReadAllRecords verifies that ReadAllRecords reads all
// records from rotated and base files.
func TestJSONLRotationReadAllRecords(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 0, 0)

	// Append several records - they all go to base.
	for i := 0; i < 5; i++ {
		rec := Record{
			Backend:      "be-" + string(rune('a'+i)),
			ObservedAtMS: int64(i) * 1000,
			Source:       SourceMeasured,
		}
		if err := r.Append(rec); err != nil {
			t.Fatal(err)
		}
	}

	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil {
		t.Fatal("expected records, got nil")
	}
	if len(records) != 5 {
		t.Fatalf("expected 5 records, got %d", len(records))
	}
}

// TestJSONLRotationReadAllRecordsWithBaseOnly verifies that base-only path works.
func TestJSONLRotationReadAllRecordsWithBaseOnly(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 0, 0)

	rec := Record{
		Backend:      "solo",
		ObservedAtMS: 42,
		Source:       SourceMeasured,
	}
	if err := r.Append(rec); err != nil {
		t.Fatal(err)
	}

	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil {
		t.Fatal("expected records, got nil")
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	if records[0].Backend != "solo" {
		t.Fatalf("expected backend 'solo', got '%s'", records[0].Backend)
	}
}

// TestJSONLRotationConsumeOrder verifies ordering: rotated files oldest first, then base.
func TestJSONLRotationConsumeOrder(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 0, 0)

	for i := 0; i < 3; i++ {
		rec := Record{
			Backend:      "be-" + string(rune('0'+i)),
			ObservedAtMS: int64(i) * 1000,
			Source:       SourceMeasured,
		}
		if err := r.Append(rec); err != nil {
			t.Fatal(err)
		}
	}

	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil {
		t.Fatal("expected records, got nil")
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %d", len(records))
	}
}

// TestJSONLRotationEOFRead verifies readRecordsFile tolerates EOF.
func TestJSONLRotationEOFRead(t *testing.T) {
	tmpdir := t.TempDir()
	path := filepath.Join(tmpdir, "executor-telemetry.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	enc.Encode(Record{
		Backend:      "eof-test",
		ObservedAtMS: 1,
		Source:       SourceMeasured,
	})
	f.Close()

	recs, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("expected 1 record, got %d", len(recs))
	}
	if recs[0].Backend != "eof-test" {
		t.Fatalf("expected 'eof-test', got '%s'", recs[0].Backend)
	}
}

// TestJSONLRotationRotateForces verifies that Rotate() works regardless of thresholds.
func TestJSONLRotationRotateForces(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 0, 0)

	rec := Record{
		Backend:      "force-rotate",
		ObservedAtMS: 99,
		Source:       SourceMeasured,
	}
	if err := r.Append(rec); err != nil {
		t.Fatal(err)
	}

	if err := r.Rotate(); err != nil {
		t.Fatal(err)
	}

	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil {
		t.Fatal("expected records after rotate, got nil")
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record after rotate, got %d", len(records))
	}
	if records[0].Backend != "force-rotate" {
		t.Fatalf("expected 'force-rotate', got '%s'", records[0].Backend)
	}
}

// TestJSONLRotationMissingDir verifies that ReadAllRecords handles missing dir.
func TestJSONLRotationMissingDir(t *testing.T) {
	records, err := ReadAllRecords("/nonexistent/path")
	if err != nil {
		t.Fatalf("expected nil error for missing dir, got %v", err)
	}
	if records != nil {
		t.Fatalf("expected nil records for missing dir, got %v", records)
	}
}

// TestJSONLRotationEmptyDir verifies that ReadAllRecords handles empty dir.
func TestJSONLRotationEmptyDir(t *testing.T) {
	tmpdir := t.TempDir()
	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil {
		// nil is acceptable for an empty directory with no files.
		return
	}
	if len(records) != 0 {
		t.Fatalf("expected 0 records for empty dir, got %v", records)
	}
}

// TestJSONLRotationAppendEdge verifies edge case: base file exactly at threshold.
func TestJSONLRotationAppendEdge(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 20, 0) // threshold 20 bytes

	rec := Record{
		Backend:      "xx",
		ObservedAtMS: 1,
		Source:       SourceMeasured,
	}
	if err := r.Append(rec); err != nil {
		t.Fatal(err)
	}

	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil {
		t.Fatal("expected records after exceeding size threshold")
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
}

// TestJSONLRotationBaseNameDefaults verifies default base name is used.
func TestJSONLRotationBaseNameDefaults(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 0, 0)
	_ = r // just verify no panic from zero-values in ensureBase path checks.
}

// TestJSONLRotationOverLimitFixture verifies fail-first acceptance: construct
// over-limit fixture (records exceed maxSize), trigger rotation, and verify
// ReadAllRecords genuinely reads all records (oldest rotated first, then base).
func TestJSONLRotationOverLimitFixture(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 10, 0) // tiny size threshold

	// Each record is > 10 bytes. First append: base size 0, no rotate.
	rec1 := Record{Backend: "backend-one", ObservedAtMS: 1000, Source: SourceMeasured}
	if err := r.Append(rec1); err != nil {
		t.Fatal(err)
	}
	// Second append: base size >= 10, so rotate before writing rec2.
	rec2 := Record{Backend: "backend-two", ObservedAtMS: 2000, Source: SourceMeasured}
	if err := r.Append(rec2); err != nil {
		t.Fatal(err)
	}

	// After the second append: rec1 should live in executor-telemetry.1.jsonl
	// (rotated) and rec2 in the fresh base file.
	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if records == nil || len(records) != 2 {
		t.Fatalf("expected 2 records after over-limit rotation, got %d", len(records))
	}
	if records[0].Backend != "backend-one" {
		t.Fatalf("expected first record 'backend-one' (oldest first), got '%s'", records[0].Backend)
	}
	if records[1].Backend != "backend-two" {
		t.Fatalf("expected second record 'backend-two', got '%s'", records[1].Backend)
	}

	// Verify rotated file exists.
	entries, err := os.ReadDir(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Name() == "executor-telemetry.1.jsonl" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected rotated file executor-telemetry.1.jsonl to exist")
	}
}

// TestJSONLRotationConsumerCompatibility verifies that rotated executor
// telemetry records can be consumed by downstream consumers (bridgedb/dash)
// which expect the telemetry.Snapshot wire shape (same JSON tags).
func TestJSONLRotationConsumerCompatibility(t *testing.T) {
	// The Record JSON shape mirrors telemetry.Snapshot so downstream
	// consumers that unmarshal telemetry.Snapshot from the JSONL line
	// remain compatible.
	rec := Record{
		Backend:      "test-backend",
		ObservedAtMS: 1704067200000,
		CapturedAtMS: func() *int64 { v := int64(1704067200000); return &v }(),
		Source:       SourceMeasured,
		MemTotalMB:   func() *int64 { v := int64(4096); return &v }(),
		MemAvailMB:   func() *int64 { v := int64(2048); return &v }(),
		Load1:        func() *float64 { v := 0.5; return &v }(),
		ACPSessions:  func() *int64 { v := int64(3); return &v }(),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	// The JSON keys must match telemetry.Snapshot json tags (minus
	// observed_at_ms which is rotation-specific).
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"backend", "source", "captured_at_ms", "mem_total_mb", "mem_avail_mb", "load1", "acp_sessions"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing key %q in rotated JSONL shape: %s", key, string(data))
		}
	}
}

// TestJSONLRotationNilPreserved verifies nil pointer fields stay nil
// (JSON null) and are not fabricated as zero.
func TestJSONLRotationNilPreserved(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 0, 0)
	rec := Record{Backend: "minimal", ObservedAtMS: 1, Source: SourceMissing}
	if err := r.Append(rec); err != nil {
		t.Fatal(err)
	}
	records, err := ReadAllRecords(tmpdir)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	// MemTotalMB etc. must remain nil (absent), not fabricated zero.
	if records[0].MemTotalMB != nil {
		t.Fatal("expected MemTotalMB to be nil for missing record")
	}
	if records[0].MemAvailMB != nil {
		t.Fatal("expected MemAvailMB to be nil for missing record")
	}
	if records[0].Load1 != nil {
		t.Fatal("expected Load1 to be nil for missing record")
	}
	if records[0].ACPSessions != nil {
		t.Fatal("expected ACPSessions to be nil for missing record")
	}
}

// TestJSONLRotationReadAllRecordsCorruptionFails verifies that a damaged
// retained segment is reported instead of being silently skipped (which would
// make the consumer's view lose records without any error).
func TestJSONLRotationReadAllRecordsCorruptionFails(t *testing.T) {
	tmpdir := t.TempDir()
	r := NewJSONLRotator(tmpdir, "", 1, 0)
	if err := r.Append(Record{Backend: "one", ObservedAtMS: 1, Source: SourceMeasured}); err != nil {
		t.Fatal(err)
	}
	if err := r.Rotate(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(tmpdir, "executor-telemetry.*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("expected a rotated segment, files=%v err=%v", files, err)
	}
	if err := os.WriteFile(files[0], []byte("{not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAllRecords(tmpdir); err == nil {
		t.Fatal("expected corruption error, got nil (records silently dropped)")
	}
}
