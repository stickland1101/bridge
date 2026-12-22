package branchcleanup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Post-merge cleanup failure accounting.
//
// A merge lane that cannot delete its merged source branch must not simply
// drop it: broker denial (pending), ancestry refusal, hard delete failure and
// verification failure are appended to an append-only JSONL ledger with the
// dispatch/lane ids, live tips, status, denial code and sanitized output. The
// control plane can re-drive those entries after fixing credentials or merge
// ancestry; the merge lane never force-pushes and never weakens broker policy.
const (
	RecordKindBranchDeletePending = "branch-delete-pending"
	RecordKindBranchDeleteRefused = "branch-delete-refused"
	RecordKindBranchDeleteFailed  = "branch-delete-failed"
)

// CleanupRecord is one append-only failure/pending account entry.
type CleanupRecord struct {
	At             string `json:"at"`
	Kind           string `json:"kind"`
	DispatchID     string `json:"dispatch_id,omitempty"`
	LaneID         string `json:"lane_id,omitempty"`
	Remote         string `json:"remote"`
	SourceRef      string `json:"source_ref"`
	IntegrationRef string `json:"integration_ref,omitempty"`
	IntegrationTip string `json:"integration_tip,omitempty"`
	PreDeleteTip   string `json:"pre_delete_tip,omitempty"`
	PostDeleteTip  string `json:"post_delete_tip,omitempty"`
	Status         string `json:"status"`
	DenialCode     string `json:"denial_code,omitempty"`
	ExitCode       int    `json:"exit_code"`
	ReportMarker   string `json:"report_marker,omitempty"`
	Reason         string `json:"reason,omitempty"`
	DeleteOutput   string `json:"delete_output,omitempty"`
}

// RecordsForCleanup builds accounting records for cleanup attempts that did
// not finish deleting the source branch. Successful deletions, already-absent
// refs and intentionally protected refusals are not recorded, so the ledger
// stays a worklist of unresolved cleanup debt.
func RecordsForCleanup(res Result, dispatchID, laneID string) []CleanupRecord {
	var kind string
	switch res.Status {
	case StatusPendingDeleteDenied:
		kind = RecordKindBranchDeletePending
	case StatusSkippedNotMerged:
		kind = RecordKindBranchDeleteRefused
	case StatusDeleteFailed, StatusVerifyFailed, StatusError:
		kind = RecordKindBranchDeleteFailed
	default:
		return nil
	}
	reason := strings.TrimSpace(res.ReportAction)
	if res.DenialCode != "" {
		if reason == "" {
			reason = "cleanup " + res.Status + " code=" + res.DenialCode
		} else {
			reason = "code=" + res.DenialCode + ": " + reason
		}
	}
	if reason == "" {
		reason = "source branch cleanup did not complete: " + res.Status
	}
	ref := res.SourceRef
	if ref == "" && res.SourceBranch != "" {
		ref = "refs/heads/" + strings.TrimPrefix(res.SourceBranch, "refs/heads/")
	}
	if ref == "" {
		return nil
	}
	return []CleanupRecord{{
		At:             time.Now().UTC().Format(time.RFC3339),
		Kind:           kind,
		DispatchID:     dispatchID,
		LaneID:         laneID,
		Remote:         res.Remote,
		SourceRef:      ref,
		IntegrationRef: res.IntegrationRef,
		IntegrationTip: res.IntegrationTip,
		PreDeleteTip:   res.PreDeleteTip,
		PostDeleteTip:  res.PostDeleteTip,
		Status:         res.Status,
		DenialCode:     res.DenialCode,
		ExitCode:       res.ExitCode(),
		ReportMarker:   res.ReportMarker,
		Reason:         reason,
		DeleteOutput:   sanitizeOutput(res.DeleteOutput),
	}}
}

// RecordCleanup appends cleanup records as JSON lines. Each line is written
// with one O_APPEND write so concurrent merge lanes do not interleave partial
// JSON.
func RecordCleanup(path string, records []CleanupRecord) error {
	path = strings.TrimSpace(path)
	if path == "" || len(records) == 0 {
		return nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("branch-delete record: create %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("branch-delete record: open %s: %w", path, err)
	}
	defer f.Close()
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("branch-delete record: marshal: %w", err)
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			return fmt.Errorf("branch-delete record: write %s: %w", path, err)
		}
	}
	return nil
}
