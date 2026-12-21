package telemetry

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseHealthJSONMeasuredAndMissingDistinctFromZero(t *testing.T) {
	now := time.UnixMilli(1_797_500_000_000)
	raw := []byte(`{
		"ok":true,"name":"exec-a",
		"telemetry_ts":1797500000000,
		"telemetry":{
			"source":"measured","captured_at_ms":1797500000000,
			"mem_total_mb":0,"mem_avail_mb":null,
			"load1":0,"acp_sessions":0
		}
	}`)
	s, err := ParseHealthJSON("exec-a", raw)
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != SourceMeasured || s.Synthetic {
		t.Fatalf("source=%q synthetic=%v", s.Source, s.Synthetic)
	}
	if s.MemTotalMB == nil || *s.MemTotalMB != 0 {
		t.Fatalf("explicit measured zero mem_total_mb must survive: %v", s.MemTotalMB)
	}
	if s.MemAvailMB != nil {
		t.Fatalf("null mem_avail_mb must stay missing, got %v", *s.MemAvailMB)
	}
	if s.Load1 == nil || *s.Load1 != 0 {
		t.Fatalf("explicit load1=0 must survive: %v", s.Load1)
	}
	if s.ACPSessions == nil || *s.ACPSessions != 0 {
		t.Fatalf("explicit acp_sessions=0 must survive: %v", s.ACPSessions)
	}
	v := Evaluate(s, now, DefaultStaleAfter)
	if v.Stale || v.Complete {
		t.Fatalf("fresh incomplete view stale=%v complete=%v", v.Stale, v.Complete)
	}
	if v.AgeS == nil || *v.AgeS != 0 {
		t.Fatalf("age=%v want 0", v.AgeS)
	}
}

func TestParseHealthJSONSyntheticEstimateNeverMeasured(t *testing.T) {
	now := time.UnixMilli(1_797_500_000_000)
	raw := []byte(`{
		"ok":true,
		"telemetry":{
			"source":"synthetic","synthetic":true,"captured_at_ms":1797500000000,
			"est_mb":200
		}
	}`)
	s, err := ParseHealthJSON("colab-a", raw)
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != SourceSynthetic || !s.Synthetic {
		t.Fatalf("source=%q synthetic=%v", s.Source, s.Synthetic)
	}
	if s.MemTotalMB != nil || s.MemAvailMB != nil {
		t.Fatalf("estimate must not populate measured memory: %+v", s)
	}
	if s.EstimatedMemMB == nil || *s.EstimatedMemMB != 200 {
		t.Fatalf("estimated_mem_mb=%v want 200", s.EstimatedMemMB)
	}
	v := Evaluate(s, now, DefaultStaleAfter)
	if !v.Synthetic || v.Complete {
		t.Fatalf("synthetic view must be explicit and incomplete: %+v", v)
	}
	b, _ := json.Marshal(v)
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out["mem_total_mb"] != nil || out["mem_avail_mb"] != nil {
		t.Fatalf("synthetic null measured fields serialized as values: %s", b)
	}
	if out["synthetic"] != true || out["estimated_mem_mb"].(float64) != 200 {
		t.Fatalf("synthetic markers missing: %s", b)
	}
}

func TestParseHealthJSONLegacyBackendIsStaleAndNullSafe(t *testing.T) {
	now := time.UnixMilli(1_797_500_000_000)
	raw := []byte(`{"ok":true,"name":"old","mem_total_mb":0,"mem_avail_mb":null,"load1":0.5,"sessions":3}`)
	s, err := ParseHealthJSON("old", raw)
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != SourceLegacy {
		t.Fatalf("source=%q want legacy", s.Source)
	}
	if s.MemTotalMB != nil || s.MemAvailMB != nil {
		t.Fatalf("legacy missing memory must be nil: %+v", s)
	}
	if s.Load1 == nil || *s.Load1 != 0.5 || s.ACPSessions == nil || *s.ACPSessions != 3 {
		t.Fatalf("legacy values not retained: %+v", s)
	}
	v := Evaluate(s, now, DefaultStaleAfter)
	if !v.Stale || v.StaleReason != "missing_timestamp" {
		t.Fatalf("legacy view must be stale/missing_timestamp: %+v", v)
	}
}

func TestParseHealthJSONEmptyAndMalformed(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte(`{}`), []byte(`{"telemetry":null}`)} {
		s, err := ParseHealthJSON("x", raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if s.Source != SourceMissing {
			t.Fatalf("%s: source=%q want missing", raw, s.Source)
		}
		v := Evaluate(s, time.Now(), DefaultStaleAfter)
		if !v.Stale || v.StaleReason != "missing" {
			t.Fatalf("%s: view=%+v", raw, v)
		}
	}
	if _, err := ParseHealthJSON("x", []byte(`{bad`)); err == nil {
		t.Fatal("malformed health JSON should error")
	}
	if _, err := ParseHealthJSON("x", []byte(`{"telemetry":{"captured_at_ms":"bad"}}`)); err == nil {
		t.Fatal("malformed nested telemetry should error")
	}
}

func TestEvaluateStaleness(t *testing.T) {
	now := time.UnixMilli(1_797_500_000_000)
	old := now.Add(-10 * time.Minute).UnixMilli()
	s := NewMeasured("e", old, 2048, true, 1024, true, 0.7, true, 4, true)
	v := Evaluate(s, now, DefaultStaleAfter)
	if !v.Stale || v.StaleReason != "age_exceeded" || v.AgeS == nil || *v.AgeS < 599 {
		t.Fatalf("old snapshot not stale: %+v", v)
	}
	if !v.Complete {
		t.Fatalf("fully measured snapshot should be complete: %+v", v)
	}
	fresh := Evaluate(s, time.UnixMilli(old).Add(time.Minute), DefaultStaleAfter)
	if fresh.Stale {
		t.Fatalf("fresh snapshot marked stale: %+v", fresh)
	}
}

func TestNewMeasuredPreservesUnknownFlags(t *testing.T) {
	s := NewMeasured("e", 0, 4096, false, 2048, false, 0, false, 0, false)
	if s.MemTotalMB != nil || s.MemAvailMB != nil || s.Load1 != nil || s.ACPSessions != nil {
		t.Fatalf("unavailable flags must produce nil fields: %+v", s)
	}
	if s.CapturedAtMS != nil {
		t.Fatalf("missing timestamp must remain nil: %v", s.CapturedAtMS)
	}
	zero := NewMeasured("e", 123, 0, true, 0, true, 0, true, 0, true)
	if zero.MemTotalMB == nil || *zero.MemTotalMB != 0 || zero.MemAvailMB == nil || *zero.MemAvailMB != 0 ||
		zero.Load1 == nil || *zero.Load1 != 0 || zero.ACPSessions == nil || *zero.ACPSessions != 0 {
		t.Fatalf("measured zero flags must be retained: %+v", zero)
	}
}

func TestSyntheticFromEstimate(t *testing.T) {
	s := SyntheticFromEstimate("colab-a", 1797500000000, 200)
	if s.Source != SourceSynthetic || !s.Synthetic || s.EstimatedMemMB == nil || *s.EstimatedMemMB != 200 {
		t.Fatalf("bad synthetic snapshot: %+v", s)
	}
	if s.MemTotalMB != nil || s.MemAvailMB != nil {
		t.Fatalf("synthetic estimate populated measured fields: %+v", s)
	}
}
