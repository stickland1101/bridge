package bridgedb

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func int64p(v int64) *int64 { return &v }

func TestBranchMetricsMigrationAppendOnlyAndUnknown(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, t.TempDir(), "test", SourceBridge)

	for _, table := range []string{"branch_deletions", "branch_metrics"} {
		var n int
		if err := s.SQL().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s: n=%d err=%v", table, n, err)
		}
	}

	del, err := s.AppendBranchDeletion(ctx, BranchDeletion{
		Repo: "bridge", Branch: "fix/example-20261222", Manifest: "manifest-1",
		HeadSHA: "abc1234", TargetRef: "refs/heads/beta", TargetSHA: "def5678",
		Tier: "fix", ReasonCode: "merged-and-verified-absent",
		Requester: "lane-1", RestoreRef: "refs/backup/fix/example-20261222/abc1234",
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if del.DeletionID == 0 || del.DeletedAtMS == 0 || del.MetadataJSON != "{}" {
		t.Fatalf("append did not fill defaults: %+v", del)
	}

	// The manifest is immutable history: direct UPDATE and DELETE must both be
	// rejected by the database, not just by the absence of a Go method.
	if _, err := s.SQL().ExecContext(ctx,
		`UPDATE branch_deletions SET requester='tampered' WHERE deletion_id=?`, del.DeletionID); err == nil {
		t.Fatal("UPDATE branch_deletions must be rejected")
	} else if !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("UPDATE error = %v, want append-only", err)
	}
	if _, err := s.SQL().ExecContext(ctx,
		`DELETE FROM branch_deletions WHERE deletion_id=?`, del.DeletionID); err == nil {
		t.Fatal("DELETE branch_deletions must be rejected")
	} else if !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("DELETE error = %v, want append-only", err)
	}
	rows, err := s.ListBranchDeletions(ctx, "bridge", 0)
	if err != nil || len(rows) != 1 || rows[0].Requester != "lane-1" {
		t.Fatalf("manifest after rejected mutations: rows=%+v err=%v", rows, err)
	}

	// Unknown is NULL, never 0. A real observed zero stays 0.
	first, err := s.RecordBranchMetrics(ctx, BranchMetrics{
		Repo: "bridge", Source: "ls-remote", Total: int64p(0),
		RemoteObservedAtMS: 1000, RemoteFreshness: BranchFreshnessFresh,
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if first.Revision != 1 || first.Total == nil || *first.Total != 0 {
		t.Fatalf("observed zero: %+v", first)
	}
	if first.InFlight != nil || first.OldestAgeS != nil || first.MergedNotDeleted != nil {
		t.Fatalf("unobserved metrics must stay NULL, got %+v", first)
	}
	second, err := s.RecordBranchMetrics(ctx, BranchMetrics{
		Repo: "bridge", Source: "ls-remote", Total: int64p(3),
		RemoteObservedAtMS: 2000, RemoteFreshness: BranchFreshnessStale,
	})
	if err != nil {
		t.Fatalf("record second: %v", err)
	}
	if second.Revision != 2 || *second.Total != 3 || second.RemoteFreshness != BranchFreshnessStale {
		t.Fatalf("upsert revision/freshness: %+v", second)
	}
	if _, err := s.GetBranchMetrics(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing repo err=%v want ErrNotFound", err)
	}
}
