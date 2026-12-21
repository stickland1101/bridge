package bridgedb

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestResourceProfilesSchemaColumnsAndRecompute(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "resource.db")
	st, err := Open(ctx, Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	raw, err := sql.Open("sqlite", sqliteDSN(path, true))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for table, cols := range map[string][]string{
		"resource_samples":  {"sample_source", "censored", "rusage_max_rss_mb"},
		"resource_profiles": {"estimate_ref", "sample_source", "censored"},
	} {
		for _, col := range cols {
			var n int
			if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, table, col).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s.%s missing: n=%d err=%v", table, col, n, err)
			}
		}
	}

	if err := st.InsertResourceSamples(ctx, []ResourceSampleRecord{{
		SessionID: "s1", Agent: "pi", Lane: "build-go", RootPID: 42,
		SampledAtMS: 1000, Phase: "steady", RSSMB: 120, CPUMs: 30,
		RusageMaxRSSMB: 130, ProcCount: 3, SampleSource: "proc_tree+rusage", OK: true,
	}}); err != nil {
		t.Fatalf("insert samples: %v", err)
	}
	list, err := st.ListResourceSamples(ctx, ResourceSampleFilter{SessionID: "s1"})
	if err != nil || len(list) != 1 || list[0].RSSMB != 120 || list[0].ProcCount != 3 {
		t.Fatalf("list samples=%+v err=%v", list, err)
	}

	rec := ResourceProfileRecord{
		ProfileKey: "pi/build-go", Agent: "pi", Lane: "build-go", EstimateMB: 300,
		EstimateRef: "sched.mem1:seed:pi/build-go", SampleSource: "proc_tree+rusage",
		SampleN: 1, AcceptedN: 1, P50MB: 120, P90MB: 120, MaxRSSMB: 120,
		CPUMs: 30, RusageMaxRSSMB: 130, PeakProcs: 3, MaterializedAtMS: 1000,
	}
	if err := st.ReplaceResourceProfiles(ctx, []ResourceProfileRecord{rec}); err != nil {
		t.Fatalf("replace profiles: %v", err)
	}
	got, err := st.ListResourceProfiles(ctx, ResourceProfileFilter{})
	if err != nil || len(got) != 1 || got[0].EstimateRef == "" || got[0].SampleSource == "" || got[0].ContentHash == "" {
		t.Fatalf("profiles=%+v err=%v", got, err)
	}
	firstHash := got[0].ContentHash
	if err := st.ReplaceResourceProfiles(ctx, []ResourceProfileRecord{rec}); err != nil {
		t.Fatalf("replace profiles again: %v", err)
	}
	got2, err := st.ListResourceProfiles(ctx, ResourceProfileFilter{})
	if err != nil || len(got2) != 1 || got2[0].ContentHash != firstHash {
		t.Fatalf("recompute changed hash: %+v err=%v", got2, err)
	}
	// Raw samples survive profile replacement.
	if list, err := st.ListResourceSamples(ctx, ResourceSampleFilter{}); err != nil || len(list) != 1 {
		t.Fatalf("samples after recompute=%+v err=%v", list, err)
	}
}
