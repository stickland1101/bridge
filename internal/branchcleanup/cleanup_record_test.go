package branchcleanup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanupRecordsOnlyUnresolvedOutcomes(t *testing.T) {
	success := []string{
		StatusDeleted, StatusAlreadyAbsent, StatusSkippedProtected, "",
	}
	for _, status := range success {
		res := Result{Status: status, SourceRef: "refs/heads/fix/topic", SourceBranch: "fix/topic"}
		if recs := RecordsForCleanup(res, "d", "l"); recs != nil {
			t.Fatalf("status=%q must not be recorded: %+v", status, recs)
		}
	}
	cases := []struct {
		status string
		kind   string
		exit   int
	}{
		{StatusPendingDeleteDenied, RecordKindBranchDeletePending, ExitPending},
		{StatusSkippedNotMerged, RecordKindBranchDeleteRefused, ExitRefused},
		{StatusDeleteFailed, RecordKindBranchDeleteFailed, ExitError},
		{StatusVerifyFailed, RecordKindBranchDeleteFailed, ExitError},
		{StatusError, RecordKindBranchDeleteFailed, ExitError},
	}
	for _, tc := range cases {
		res := Result{
			Status: tc.status, Remote: "origin",
			SourceRef: "refs/heads/fix/topic", SourceBranch: "fix/topic",
			IntegrationRef: "refs/heads/beta", IntegrationTip: oidB,
			PreDeleteTip: oidA, PostDeleteTip: oidA,
			DenialCode: "delete-denied", DeleteOutput: "remote: delete-denied",
			ReportMarker: "BRANCH-DELETE-PENDING refs/heads/fix/topic code=delete-denied",
			ReportAction: "keep branch; never force",
		}
		recs := RecordsForCleanup(res, "dispatch-1", "lane-1")
		if len(recs) != 1 {
			t.Fatalf("status=%s records=%+v", tc.status, recs)
		}
		rec := recs[0]
		if rec.Kind != tc.kind || rec.ExitCode != tc.exit || rec.SourceRef != "refs/heads/fix/topic" {
			t.Fatalf("status=%s record=%+v", tc.status, rec)
		}
		if rec.DispatchID != "dispatch-1" || rec.LaneID != "lane-1" ||
			rec.IntegrationTip != oidB || rec.PostDeleteTip != oidA ||
			!strings.Contains(rec.Reason, "delete-denied") {
			t.Fatalf("record fields missing: %+v", rec)
		}
	}
}

func TestRecordCleanupAppendsSanitizedJSONL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cleanup", "pending.jsonl")
	res := Result{
		Status: StatusPendingDeleteDenied, Remote: "origin",
		SourceRef: "refs/heads/fix/topic", SourceBranch: "fix/topic",
		IntegrationRef: "refs/heads/beta", PreDeleteTip: oidA, PostDeleteTip: oidA,
		DenialCode:   "delete-denied",
		DeleteOutput: "fatal: unable to access 'https://user:cbt_0123456789abcdef0123456789abcdef@example/repo.git': 403",
		ReportMarker: "BRANCH-DELETE-PENDING refs/heads/fix/topic code=delete-denied",
	}
	recs := RecordsForCleanup(res, "d-1", "lane-1")
	if err := RecordCleanup(path, recs); err != nil {
		t.Fatal(err)
	}
	if err := RecordCleanup(path, RecordsForCleanup(res, "d-2", "")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if got := strings.Count(text, "\n"); got != 2 {
		t.Fatalf("record lines=%d want 2: %s", got, text)
	}
	for _, want := range []string{
		`"kind":"branch-delete-pending"`, `"dispatch_id":"d-1"`, `"lane_id":"lane-1"`,
		`"source_ref":"refs/heads/fix/topic"`, `"denial_code":"delete-denied"`,
		`"pre_delete_tip":"` + oidA + `"`, `"post_delete_tip":"` + oidA + `"`,
		`"dispatch_id":"d-2"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("record missing %s: %s", want, text)
		}
	}
	if strings.Contains(text, "cbt_0123456789abcdef") || strings.Contains(text, "user:") {
		t.Fatalf("record leaked credentials: %s", text)
	}
}
