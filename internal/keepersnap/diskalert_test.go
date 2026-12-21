package keepersnap

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestCollectDiskAlertCriticalIsObservable is the fail-first fixture for the
// unread disk-watermark alert lane: a critical event really written in the
// lane-inbox shape must show up in the keeper snapshot with its age and
// unacknowledged count, not just as a global inbox max_seq.
func TestCollectDiskAlertCriticalIsObservable(t *testing.T) {
	root := t.TempDir()
	inbox := filepath.Join(root, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	writeTestFile(t, filepath.Join(inbox, "disk-watermark-alerts",
		"5-blocked-20261222T025500Z.json"), []byte(`{
  "v": 1,
  "lane_id": "disk-watermark-alerts",
  "external_id": "disk-watermark-governor",
  "seq": 5,
  "kind": "blocked",
  "marker": "DISK-WATERMARK-CRITICAL-ALERT",
  "summary": "disk watermark critical: free=2.80GiB",
  "free_bytes": 3006477107,
  "free_gib": 2.8,
  "ts": "2026-12-22T02:55:00Z"
}`), 0o600)
	writeTestFile(t, filepath.Join(root, "lane-inbox-wake.json"),
		[]byte(`{"v":1,"lanes":{"disk-watermark-alerts":{"max_seq":3}}}`), 0o600)

	cfg := Config{
		DiskPath:    root,
		MeminfoPath: filepath.Join(root, "meminfo"),
		StateDir:    root,
		InboxPath:   inbox,
		Now:         func() time.Time { return now },
	}
	snap := Collect(cfg)

	if snap.DiskAlert.State != "critical" {
		t.Fatalf("disk_alert.state = %q, want critical: %+v", snap.DiskAlert.State, snap.DiskAlert)
	}
	if snap.DiskAlert.Freshness != "fresh" {
		t.Fatalf("disk_alert.freshness = %q, want fresh", snap.DiskAlert.Freshness)
	}
	if snap.DiskAlert.AgeS == nil || *snap.DiskAlert.AgeS != 300 {
		t.Fatalf("disk_alert.age_s = %v, want 300", snap.DiskAlert.AgeS)
	}
	if snap.DiskAlert.Unacked == nil || *snap.DiskAlert.Unacked != 2 {
		t.Fatalf("disk_alert.unacked = %v, want 2 (seq 5 - watermark 3)", snap.DiskAlert.Unacked)
	}
	if snap.DiskAlert.FreeGiB == nil || *snap.DiskAlert.FreeGiB != 2.8 {
		t.Fatalf("disk_alert.free_gib = %v, want 2.8", snap.DiskAlert.FreeGiB)
	}
}

// TestCollectDiskAlertMissingIsUnknownNotZero pins the freshness contract:
// with no alert evidence, age/free/unacked stay absent (UNKNOWN), never 0.
func TestCollectDiskAlertMissingIsUnknownNotZero(t *testing.T) {
	root := t.TempDir()
	cfg := Config{
		DiskPath:    root,
		MeminfoPath: filepath.Join(root, "meminfo"),
		StateDir:    root,
		InboxPath:   filepath.Join(root, "lane-inbox"),
		Now:         func() time.Time { return time.Unix(1700000000, 0) },
	}
	snap := Collect(cfg)

	if snap.DiskAlert.State != "no_data" {
		t.Fatalf("disk_alert.state = %q, want no_data", snap.DiskAlert.State)
	}
	if snap.DiskAlert.Freshness != "unknown" {
		t.Fatalf("disk_alert.freshness = %q, want unknown", snap.DiskAlert.Freshness)
	}
	if snap.DiskAlert.AgeS != nil || snap.DiskAlert.FreeGiB != nil ||
		snap.DiskAlert.FreeBytes != nil || snap.DiskAlert.Unacked != nil ||
		snap.DiskAlert.Watermark != nil {
		t.Fatalf("missing evidence must stay nil (UNKNOWN), got %+v", snap.DiskAlert)
	}
}

// TestCollectDiskAlertStatusFallbackIsRead wires the writer's status-file
// fallback through keepersnap: when the lane write failed, the critical alert
// lives only in the status document and must still be observable.
func TestCollectDiskAlertStatusFallbackIsRead(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	at := now.Add(-5 * time.Minute)
	statusPath := filepath.Join(root, "disk-watermark-governor.json")
	writeTestFile(t, statusPath, []byte(`{
  "updated_at": "`+at.Format(time.RFC3339)+`",
  "last_status": {
    "updated_at": "`+at.Format(time.RFC3339)+`",
    "level": "critical",
    "disk_free_bytes": 7730941132,
    "disk_free_gib": 7.2,
    "alert_triggered": true,
    "alert_written": false,
    "alert_fallback": true,
    "alert_channel": "status-file",
    "alert_event_kind": "blocked",
    "alert_event_at": `+fmt.Sprintf("%d", at.Unix())+`
  }
}`), 0o600)

	cfg := Config{
		DiskPath:            root,
		MeminfoPath:         filepath.Join(root, "meminfo"),
		StateDir:            root,
		InboxPath:           filepath.Join(root, "lane-inbox"),
		DiskAlertStatusPath: statusPath,
		Now:                 func() time.Time { return now },
	}
	snap := Collect(cfg)

	if snap.DiskAlert.State != "critical" || snap.DiskAlert.Source != "status-file-fallback" {
		t.Fatalf("fallback disk alert not surfaced: %+v", snap.DiskAlert)
	}
	if !snap.DiskAlert.Fallback {
		t.Fatalf("fallback flag = false, want true: %+v", snap.DiskAlert)
	}
	if snap.DiskAlert.FreeGiB == nil || *snap.DiskAlert.FreeGiB != 7.2 {
		t.Fatalf("free_gib = %v, want 7.2 from status file", snap.DiskAlert.FreeGiB)
	}
	if snap.DiskAlert.AgeS == nil || *snap.DiskAlert.AgeS != 300 {
		t.Fatalf("age_s = %v, want 300", snap.DiskAlert.AgeS)
	}
}
