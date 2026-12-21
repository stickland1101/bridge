package diskalert

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func event(t *testing.T, root, name, payload string) {
	t.Helper()
	write(t, filepath.Join(root, LaneID, name), []byte(payload))
}

func watermark(t *testing.T, state string, seq int) {
	t.Helper()
	write(t, filepath.Join(state, "lane-inbox-wake.json"),
		[]byte(`{"v":1,"lanes":{"`+LaneID+`":{"max_seq":`+strconv.Itoa(seq)+`}}}`))
}

func TestReadCriticalFreshWithUnacked(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "5-blocked-20261222T025500Z.json", `{
  "v":1,"lane_id":"disk-watermark-alerts","seq":5,"kind":"blocked",
  "marker":"DISK-WATERMARK-CRITICAL-ALERT","summary":"disk critical",
  "free_bytes":3006477107,"free_gib":2.8,"ts":"2026-12-22T02:55:00Z"}`)
	watermark(t, state, 3)

	st := Read(inbox, now)
	if st.State != StateCritical || st.Freshness != FreshnessFresh {
		t.Fatalf("state/freshness = %s/%s, want critical/fresh: %+v", st.State, st.Freshness, st)
	}
	if st.AgeS == nil || *st.AgeS != 300 {
		t.Fatalf("age_s = %v, want 300", st.AgeS)
	}
	if st.Unacked == nil || *st.Unacked != 2 {
		t.Fatalf("unacked = %v, want 2", st.Unacked)
	}
	if st.FreeBytes == nil || *st.FreeBytes != 3006477107 {
		t.Fatalf("free_bytes = %v", st.FreeBytes)
	}
	if st.FreeGiB == nil || *st.FreeGiB != 2.8 {
		t.Fatalf("free_gib = %v", st.FreeGiB)
	}
	if st.LatestAtMS == nil || *st.LatestAtMS != now.Add(-5*time.Minute).UnixMilli() {
		t.Fatalf("latest_at_ms = %v", st.LatestAtMS)
	}
}

func TestReadMissingRootIsUnknownNotZero(t *testing.T) {
	state := t.TempDir()
	st := Read(filepath.Join(state, "absent"), time.Unix(1700000000, 0))
	if st.State != StateNoData || st.Freshness != FreshnessUnknown {
		t.Fatalf("state/freshness = %s/%s, want no_data/unknown", st.State, st.Freshness)
	}
	if st.AgeS != nil || st.FreeBytes != nil || st.FreeGiB != nil ||
		st.Unacked != nil || st.Watermark != nil || st.MaxSeq != nil {
		t.Fatalf("missing evidence must be nil, got %+v", st)
	}
}

func TestReadStaleCriticalStillSurfaced(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T010000Z.json",
		`{"seq":1,"kind":"blocked","marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	st := Read(inbox, now)
	if st.State != StateCritical {
		t.Fatalf("state = %s, want critical", st.State)
	}
	if st.Freshness != FreshnessStale {
		t.Fatalf("freshness = %s, want stale", st.Freshness)
	}
	if st.AgeS == nil || *st.AgeS != 2*3600 {
		t.Fatalf("age_s = %v, want 7200", st.AgeS)
	}
}

func TestReadMalformedPayloadKeepsFilenameWake(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "2-blocked-20261222T025900Z.json", `{not json`)
	st := Read(inbox, now)
	if st.State != StateCritical {
		t.Fatalf("state = %s, want critical from filename kind", st.State)
	}
	if st.Freshness != FreshnessFresh {
		t.Fatalf("freshness = %s, want fresh from filename ts", st.Freshness)
	}
	if !strings.Contains(st.Error, "parse payload") {
		t.Fatalf("error = %q, want parse payload", st.Error)
	}
	if st.Marker != "" || st.FreeGiB != nil {
		t.Fatalf("malformed payload must not invent fields: %+v", st)
	}
}

func TestReadFutureTSIsUnknownAge(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T040000Z.json", `{"seq":1,"kind":"blocked"}`)
	st := Read(inbox, now)
	if st.Freshness != FreshnessUnknown || st.AgeS != nil {
		t.Fatalf("future ts must be unknown with nil age, got %+v", st)
	}
	if !strings.Contains(st.Error, "future") {
		t.Fatalf("error = %q, want future ts note", st.Error)
	}
}

func TestReadRealZeroIsKept(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T025900Z.json",
		`{"seq":1,"kind":"blocked","free_bytes":0,"free_gib":0}`)
	st := Read(inbox, now)
	if st.FreeBytes == nil || *st.FreeBytes != 0 || st.FreeGiB == nil || *st.FreeGiB != 0 {
		t.Fatalf("a measured 0 must stay a pointer, got %+v", st)
	}
}

func TestReadCorruptWatermarkIsUnknown(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "4-blocked-20261222T025900Z.json", `{"seq":4,"kind":"blocked"}`)
	write(t, filepath.Join(state, "lane-inbox-wake.json"), []byte(`{broken`))
	st := Read(inbox, now)
	if !st.Baseline {
		t.Fatalf("baseline = false, want true for corrupt watermark")
	}
	if st.Watermark != nil || st.Unacked != nil {
		t.Fatalf("corrupt watermark must leave watermark/unacked nil, got %+v", st)
	}
	if st.MaxSeq == nil || *st.MaxSeq != 4 {
		t.Fatalf("max_seq = %v, want 4", st.MaxSeq)
	}
}

func statusDoc(t *testing.T, path string, at time.Time, fields string) {
	t.Helper()
	ts := at.Format(time.RFC3339)
	write(t, path, []byte(`{"updated_at":"`+ts+`","last_status":{"updated_at":"`+ts+`"`+fields+`}}`))
}

func TestReadStatusFileFallbackCritical(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	statusPath := filepath.Join(state, "disk-watermark-governor.json")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	at := now.Add(-5 * time.Minute)
	statusDoc(t, statusPath, at, `,"level":"critical","disk_free_bytes":7730941132,`+
		`"disk_free_gib":7.2,"alert_triggered":true,"alert_written":false,`+
		`"alert_fallback":true,"alert_channel":"status-file",`+
		`"alert_event_kind":"blocked","alert_event_at":`+strconv.FormatInt(at.Unix(), 10))

	st := ReadConfig(Config{InboxRoot: inbox, StatusPath: statusPath, Now: now})
	if st.State != StateCritical || st.Freshness != FreshnessFresh {
		t.Fatalf("state/freshness = %s/%s, want critical/fresh: %+v", st.State, st.Freshness, st)
	}
	if st.Source != "status-file-fallback" || !st.Fallback {
		t.Fatalf("source/fallback = %q/%v, want status-file-fallback/true: %+v", st.Source, st.Fallback, st)
	}
	if st.AgeS == nil || *st.AgeS != 300 {
		t.Fatalf("age_s = %v, want 300 from status updated_at", st.AgeS)
	}
	if st.FreeGiB == nil || *st.FreeGiB != 7.2 {
		t.Fatalf("free_gib = %v, want 7.2 from status file", st.FreeGiB)
	}
}

func TestReadStatusRecoveryClearsStaleBlocked(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	statusPath := filepath.Join(state, "disk-watermark-governor.json")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T010000Z.json",
		`{"seq":1,"kind":"blocked","external_id":"disk-watermark-governor",`+
			`"marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	at := now.Add(-5 * time.Minute)
	statusDoc(t, statusPath, at, `,"level":"ok","alert_triggered":false,`+
		`"alert_written":false,"alert_event_kind":"done",`+
		`"alert_recovery_written":false,"alert_recovery_fallback":true,`+
		`"alert_event_at":`+strconv.FormatInt(at.Unix(), 10))

	st := ReadConfig(Config{InboxRoot: inbox, StatusPath: statusPath, Now: now})
	if st.State != StateOK {
		t.Fatalf("state = %s, want ok after status-file recovery: %+v", st.State, st)
	}
	if st.Source != "status-file-recovery" || !st.Reconciled {
		t.Fatalf("source/reconciled = %q/%v, want status-file-recovery/true: %+v",
			st.Source, st.Reconciled, st)
	}
}

func TestReadNewerLaneBlockedBeatsOlderStatusRecovery(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	statusPath := filepath.Join(state, "disk-watermark-governor.json")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "2-blocked-20261222T020000Z.json",
		`{"seq":2,"kind":"blocked","external_id":"disk-watermark-governor"}`)
	at := now.Add(-2 * time.Hour)
	statusDoc(t, statusPath, at, `,"level":"ok","alert_event_kind":"done",`+
		`"alert_event_at":`+strconv.FormatInt(at.Unix(), 10))

	st := ReadConfig(Config{InboxRoot: inbox, StatusPath: statusPath, Now: now})
	if st.State != StateCritical || st.Source != "lane-inbox" {
		t.Fatalf("a newer lane blocked event must win: %+v", st)
	}
	if st.AgeS == nil || *st.AgeS != 3600 {
		t.Fatalf("age_s = %v, want 3600 from lane event", st.AgeS)
	}
}

func TestReadMultiWriterOpenAlertNotClosedByOtherWriter(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T010000Z.json",
		`{"seq":1,"kind":"blocked","external_id":"disk-watermark-governor",`+
			`"marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	event(t, inbox, "2-blocked-20261222T020000Z.json",
		`{"seq":2,"kind":"blocked","external_id":"disk-retention",`+
			`"marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	event(t, inbox, "3-done-20261222T025000Z.json",
		`{"seq":3,"kind":"done","external_id":"disk-watermark-governor",`+
			`"marker":"DISK-WATERMARK-RECOVERED"}`)

	st := Read(inbox, now)
	if st.State != StateCritical {
		t.Fatalf("state = %s, want critical: disk-retention alert is still open: %+v", st.State, st)
	}
	if st.LatestSeq == nil || *st.LatestSeq != 2 {
		t.Fatalf("latest_seq = %v, want 2 (newest still-open writer)", st.LatestSeq)
	}
}

func TestReadStatusDoneDoesNotClearOtherWriterOpenAlert(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	statusPath := filepath.Join(state, "disk-watermark-governor.json")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T010000Z.json",
		`{"seq":1,"kind":"blocked","external_id":"disk-watermark-governor",`+
			`"marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	event(t, inbox, "2-blocked-20261222T020000Z.json",
		`{"seq":2,"kind":"blocked","external_id":"disk-retention",`+
			`"marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	event(t, inbox, "3-done-20261222T025000Z.json",
		`{"seq":3,"kind":"done","external_id":"disk-watermark-governor",`+
			`"marker":"DISK-WATERMARK-RECOVERED"}`)
	at := now.Add(-5 * time.Minute)
	statusDoc(t, statusPath, at, `,"level":"ok","alert_event_kind":"done",`+
		`"alert_event_at":`+strconv.FormatInt(at.Unix(), 10))

	st := ReadConfig(Config{InboxRoot: inbox, StatusPath: statusPath, Now: now})
	if st.State != StateCritical {
		t.Fatalf("state = %s, want critical: disk-retention alert is still open: %+v", st.State, st)
	}
	if st.Source != SourceLane {
		t.Fatalf("source = %q, want %q (status done must not close another writer)",
			st.Source, SourceLane)
	}
}

func TestReadStatusRecoveryFallbackDoesNotClearOtherWriterOpenAlert(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	statusPath := filepath.Join(state, "disk-watermark-governor.json")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T010000Z.json",
		`{"seq":1,"kind":"blocked","external_id":"disk-watermark-governor",`+
			`"marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	event(t, inbox, "2-blocked-20261222T020000Z.json",
		`{"seq":2,"kind":"blocked","external_id":"disk-retention",`+
			`"marker":"DISK-WATERMARK-CRITICAL-ALERT"}`)
	at := now.Add(-5 * time.Minute)
	statusDoc(t, statusPath, at, `,"external_id":"disk-watermark-governor",`+
		`"level":"ok","alert_event_kind":"done",`+
		`"alert_recovery_fallback":true,`+
		`"alert_event_at":`+strconv.FormatInt(at.Unix(), 10))

	st := ReadConfig(Config{InboxRoot: inbox, StatusPath: statusPath, Now: now})
	if st.State != StateCritical {
		t.Fatalf("state = %s, want critical: recovery fallback must not clear another writer: %+v",
			st.State, st)
	}
}

func TestReadRecoveryEventClosesWriter(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	event(t, inbox, "1-blocked-20261222T010000Z.json",
		`{"seq":1,"kind":"blocked","external_id":"disk-watermark-governor"}`)
	event(t, inbox, "2-done-20261222T025000Z.json",
		`{"seq":2,"kind":"done","external_id":"disk-watermark-governor"}`)
	st := Read(inbox, now)
	if st.State != StateOK {
		t.Fatalf("state = %s, want ok after the writer's own done: %+v", st.State, st)
	}
}

func TestReadStatusRecoveryFallbackWithNoLaneEvent(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	statusPath := filepath.Join(state, "disk-watermark-governor.json")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	at := now.Add(-5 * time.Minute)
	statusDoc(t, statusPath, at, `,"level":"ok","alert_event_kind":"done",`+
		`"alert_recovery_fallback":true,`+
		`"alert_event_at":`+strconv.FormatInt(at.Unix(), 10))

	st := ReadConfig(Config{InboxRoot: inbox, StatusPath: statusPath, Now: now})
	if st.State != StateOK || st.Source != "status-file-recovery" {
		t.Fatalf("explicit recovery fallback must surface ok: %+v", st)
	}
}

func TestReadPlainStatusDoneDoesNotInventRecovery(t *testing.T) {
	state := t.TempDir()
	inbox := filepath.Join(state, "lane-inbox")
	statusPath := filepath.Join(state, "disk-watermark-governor.json")
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	at := now.Add(-5 * time.Minute)
	statusDoc(t, statusPath, at, `,"level":"ok","alert_event_kind":"done",`+
		`"alert_event_at":`+strconv.FormatInt(at.Unix(), 10))

	st := ReadConfig(Config{InboxRoot: inbox, StatusPath: statusPath, Now: now})
	if st.State != StateNoData {
		t.Fatalf("a plain status done with no lane event must stay no_data, got %+v", st)
	}
}
