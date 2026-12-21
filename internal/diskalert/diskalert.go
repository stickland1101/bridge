// Package diskalert is the read-side consumer for the disk-watermark alert
// lane. The lane-inbox is the single source of truth: deploy/
// disk-watermark-governor.py (and deploy/disk-retention.py when wired) are
// the writers, and this package only reads. It never writes an event and
// never advances the persisted wake watermark.
//
// The consumer exists so a critical disk alert is observable by the keeper /
// dash owner instead of sitting in a lane directory that nobody inspects.
// Missing or unreadable evidence is reported as UNKNOWN with nil numeric
// fields, never as a synthetic 0.
//
// When a writer cannot reach the lane it records the alert in its status file
// (alert_fallback). ReadConfig reconciles that fallback channel with the lane
// so a failed lane write is not silently unread: the lane stays authoritative
// whenever it holds a newer observation.
package diskalert

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/laneinbox"
)

// LaneID is the lane-inbox lane written by the disk watermark governor.
const LaneID = "disk-watermark-alerts"

// CriticalMarker is the marker written on a critical disk watermark alert.
const CriticalMarker = "DISK-WATERMARK-CRITICAL-ALERT"

// RecoveryMarker is the marker written by a done/close event when the disk is
// back above the alert watermark.
const RecoveryMarker = "DISK-WATERMARK-RECOVERED"

// DefaultMaxAge is how long an alert observation stays "fresh". The governor
// runs on a short timer; an older event is still surfaced but marked stale so
// the keeper does not mistake an old observation for a live one.
const DefaultMaxAge = 30 * time.Minute

// maxLaneEvents bounds the scan used to aggregate open alerts per writer.
const maxLaneEvents = 64

// State values. no_data/unknown carry no numeric evidence.
const (
	StateCritical = "critical"
	StateOK       = "ok"
	StateInfo     = "info"
	StateNoData   = "no_data"
	StateUnknown  = "unknown"
)

// Freshness values. unknown means the event time could not be trusted.
const (
	FreshnessFresh   = "fresh"
	FreshnessStale   = "stale"
	FreshnessUnknown = "unknown"
)

// Source values: where the reported observation came from.
const (
	SourceLane           = "lane-inbox"
	SourceStatusFallback = "status-file-fallback"
	SourceStatusRecovery = "status-file-recovery"
)

// Config configures ReadConfig.
type Config struct {
	// InboxRoot is the lane-inbox root directory.
	InboxRoot string
	// StatusPath is the optional governor status file (the fallback channel
	// used when a lane write fails). Empty disables fallback reconciliation.
	StatusPath string
	// Now is the observation clock; zero means time.Now.
	Now time.Time
}

// Status is the disk alert consumer view, safe to marshal directly.
type Status struct {
	LaneID     string   `json:"lane_id"`
	Path       string   `json:"path"`
	Available  bool     `json:"available"`
	Present    bool     `json:"present"`
	Baseline   bool     `json:"baseline"`
	State      string   `json:"state"`
	Freshness  string   `json:"freshness"`
	MaxSeq     *int     `json:"max_seq,omitempty"`
	Watermark  *int     `json:"watermark,omitempty"`
	Unacked    *int     `json:"unacked,omitempty"`
	LatestSeq  *int     `json:"latest_seq,omitempty"`
	LatestAtMS *int64   `json:"latest_at_ms,omitempty"`
	AgeS       *int64   `json:"age_s,omitempty"`
	Marker     string   `json:"marker,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	FreeBytes  *int64   `json:"free_bytes,omitempty"`
	FreeGiB    *float64 `json:"free_gib,omitempty"`
	Error      string   `json:"error,omitempty"`
	// Source is lane-inbox, status-file-fallback or status-file-recovery.
	Source string `json:"source,omitempty"`
	// Fallback is true when the critical state only exists in the status file.
	Fallback bool `json:"fallback,omitempty"`
	// Reconciled is true when the status file changed/provided the verdict.
	Reconciled bool `json:"reconciled,omitempty"`
}

type payload struct {
	FreeBytes json.RawMessage `json:"free_bytes"`
	FreeGiB   json.RawMessage `json:"free_gib"`
}

// Read consumes the disk alert lane under inboxRoot. now is the observation
// clock (zero => time.Now). It is ReadConfig without status-file fallback.
func Read(inboxRoot string, now time.Time) Status {
	return ReadConfig(Config{InboxRoot: inboxRoot, Now: now})
}

// ReadConfig consumes the lane and, when StatusPath is set, reconciles the
// writer's status-file fallback channel with the lane events.
func ReadConfig(cfg Config) Status {
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	view := laneinbox.ViewLane(laneinbox.Config{
		Root: cfg.InboxRoot,
		Now:  func() time.Time { return now },
	}, LaneID, maxLaneEvents)

	out := Status{
		LaneID:    LaneID,
		Path:      filepath.Join(cfg.InboxRoot, LaneID),
		Available: view.Available,
		Present:   view.Present,
		Baseline:  view.Baseline,
		State:     StateNoData,
		Freshness: FreshnessUnknown,
		Watermark: view.Watermark,
		Unacked:   view.Unacked,
	}
	if view.Present {
		maxSeq := view.MaxSeq
		out.MaxSeq = &maxSeq
	}
	errs := append([]string(nil), view.Errors...)
	if !view.Available {
		// Absent inbox is no_data (normal before any alert); an existing but
		// unreadable root is unknown, not a trustworthy empty result.
		if view.RootExists {
			out.State = StateUnknown
		}
	} else if len(view.Events) == 0 && len(errs) > 0 {
		// A readable lane with no valid event is no_data, unless the scan
		// itself saw malformed files: then we cannot claim "nothing there".
		out.State = StateUnknown
	}

	var laneAt time.Time
	laneAtOK := false
	var laneOpen map[string]bool
	if view.Available && len(view.Events) > 0 {
		rep, state, open := laneVerdict(view.Events)
		laneOpen = open
		out.State = state
		out.Source = SourceLane
		if rep != nil {
			seq := rep.Seq
			out.LatestSeq = &seq
			out.Marker = rep.Marker
			out.Summary = rep.Summary
			if at, err := time.Parse("20060102T150405Z", rep.TS); err == nil {
				laneAt = at
				laneAtOK = !at.After(now)
			}
			observeTS(&out, rep.TS, now, &errs)
			if pe := rep.ParseErr; pe != "" {
				errs = append(errs, pe)
			}
			if b, err := readCapped(rep.File); err != nil {
				errs = append(errs, fmt.Sprintf("read payload: %v", err))
			} else {
				var p payload
				if err := json.Unmarshal(b, &p); err != nil {
					errs = append(errs, fmt.Sprintf("parse payload: %v", err))
				} else {
					out.FreeBytes, out.FreeGiB = parseFree(p, &errs)
				}
			}
		}
	}

	status, statusErrs := readStatusFile(cfg.StatusPath)
	errs = append(errs, statusErrs...)
	if status.present && status.atOK {
		switch status.kind {
		case "blocked":
			// Only the explicit fallback is authoritative over the lane;
			// a lane-written blocked event is already represented there.
			if status.fallback && (!laneAtOK || status.at.After(laneAt)) {
				applyStatus(&out, status, now, true, &errs)
			}
		case "done":
			// A close event in the status file can clear a stale lane
			// critical only when it is strictly newer than the lane event
			// and only for the writer that recorded it. The lane is shared:
			// another writer's still-open blocked event stays critical.
			// With no lane event at all it applies only when the writer
			// explicitly says the close itself fell back to the status file.
			newer := !laneAtOK || status.at.After(laneAt)
			if newer && !opensOtherWriter(laneOpen, status.externalID) &&
				(out.State == StateCritical ||
					(status.recoveryFallback && !view.Present)) {
				applyStatus(&out, status, now, false, &errs)
			}
		}
	}
	out.Error = strings.Join(errs, "; ")
	return out
}

// laneVerdict aggregates the newest event per writer. The lane is shared by
// the governor and disk-retention, so a done from one writer must not hide an
// older still-open blocked from the other. Events are newest first. The
// returned set holds the writers whose newest event is still blocked.
func laneVerdict(events []laneinbox.Event) (*laneinbox.Event, string, map[string]bool) {
	seen := map[string]bool{}
	openWriters := map[string]bool{}
	var newestOpen *laneinbox.Event
	anyOpen := false
	for i := range events {
		ev := &events[i]
		key := ev.ExternalID
		if key == "" {
			key = ev.Marker
		}
		if key == "" {
			key = "default"
		}
		if _, ok := seen[key]; ok {
			continue
		}
		open := ev.Kind == "blocked"
		seen[key] = open
		if open {
			anyOpen = true
			openWriters[key] = true
			if newestOpen == nil {
				newestOpen = ev
			}
		}
	}
	rep := newestOpen
	if rep == nil && len(events) > 0 {
		rep = &events[0]
	}
	state := StateInfo
	if anyOpen {
		state = StateCritical
	} else if rep != nil {
		switch rep.Kind {
		case "done":
			state = StateOK
		case "blocked":
			state = StateCritical
		}
	}
	return rep, state, openWriters
}

// defaultStatusWriterID is the writer that owns the status-file fallback
// channel when the document does not carry an explicit external_id. The
// governor is the production writer of that file; other writers must set
// external_id so their close cannot be attributed to the governor.
const defaultStatusWriterID = "disk-watermark-governor"

// opensOtherWriter reports whether the lane still holds an open alert for a
// writer other than the one that recorded the status-file close.
func opensOtherWriter(open map[string]bool, writer string) bool {
	if writer == "" {
		writer = defaultStatusWriterID
	}
	for id := range open {
		if id != writer {
			return true
		}
	}
	return false
}

func observeTS(out *Status, ts string, now time.Time, errs *[]string) {
	at, err := time.Parse("20060102T150405Z", ts)
	switch {
	case err != nil:
		*errs = append(*errs, fmt.Sprintf("event ts %q: %v", ts, err))
	case at.After(now):
		*errs = append(*errs, fmt.Sprintf("event ts %s is in the future", at.Format(time.RFC3339)))
	default:
		ms := at.UnixMilli()
		age := int64(now.Sub(at).Seconds())
		out.LatestAtMS = &ms
		out.AgeS = &age
		if age <= int64(DefaultMaxAge.Seconds()) {
			out.Freshness = FreshnessFresh
		} else {
			out.Freshness = FreshnessStale
		}
	}
}

type statusFields struct {
	UpdatedAt             string   `json:"updated_at"`
	ExternalID            string   `json:"external_id"`
	Level                 string   `json:"level"`
	DiskFreeBytes         *int64   `json:"disk_free_bytes"`
	DiskFreeGiB           *float64 `json:"disk_free_gib"`
	AlertFallback         bool     `json:"alert_fallback"`
	AlertWritten          bool     `json:"alert_written"`
	AlertEventKind        string   `json:"alert_event_kind"`
	AlertEventAt          *int64   `json:"alert_event_at"`
	AlertRecoveryFallback bool     `json:"alert_recovery_fallback"`
	AlertRecoveryWritten  bool     `json:"alert_recovery_written"`
}

type statusEvidence struct {
	present          bool
	kind             string
	fallback         bool
	recoveryFallback bool
	externalID       string
	at               time.Time
	atOK             bool
	freeBytes        *int64
	freeGiB          *float64
	level            string
}

// readStatusFile reads the writer status document. Both shapes are accepted:
// the governor nests the status under last_status, disk-retention writes its
// summary directly. A missing file is normal (no fallback ever recorded).
func readStatusFile(path string) (statusEvidence, []string) {
	var ev statusEvidence
	if strings.TrimSpace(path) == "" {
		return ev, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ev, nil
		}
		return ev, []string{fmt.Sprintf("status file: %v", err)}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return ev, []string{fmt.Sprintf("status file: read: %v", err)}
	}
	var outer struct {
		UpdatedAt  string          `json:"updated_at"`
		LastStatus json.RawMessage `json:"last_status"`
	}
	if err := json.Unmarshal(b, &outer); err != nil {
		return ev, []string{fmt.Sprintf("status file: parse: %v", err)}
	}
	raw := outer.LastStatus
	if len(raw) == 0 || string(raw) == "null" {
		raw = b
	}
	var doc statusFields
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ev, []string{fmt.Sprintf("status file: parse status: %v", err)}
	}
	if doc.UpdatedAt == "" {
		doc.UpdatedAt = outer.UpdatedAt
	}
	ev.present = true
	ev.level = doc.Level
	ev.externalID = doc.ExternalID
	ev.freeBytes = doc.DiskFreeBytes
	ev.freeGiB = doc.DiskFreeGiB
	ev.fallback = doc.AlertFallback
	ev.recoveryFallback = doc.AlertRecoveryFallback
	ev.kind = doc.AlertEventKind
	if ev.kind == "" {
		switch {
		case doc.AlertFallback:
			ev.kind = "blocked"
		case doc.AlertRecoveryFallback || doc.AlertRecoveryWritten:
			ev.kind = "done"
		}
	}
	if doc.AlertEventAt != nil {
		ev.at = time.Unix(*doc.AlertEventAt, 0)
		ev.atOK = true
	} else if doc.UpdatedAt != "" {
		at, err := time.Parse(time.RFC3339, doc.UpdatedAt)
		if err != nil {
			return ev, []string{fmt.Sprintf("status file: parse updated_at %q: %v",
				doc.UpdatedAt, err)}
		}
		ev.at = at
		ev.atOK = true
	}
	return ev, nil
}

func applyStatus(out *Status, ev statusEvidence, now time.Time, critical bool, errs *[]string) {
	if critical {
		out.State = StateCritical
		out.Source = SourceStatusFallback
		out.Fallback = true
		out.Marker = CriticalMarker
		out.Summary = "critical alert recorded in status file (lane write failed)"
	} else {
		out.State = StateOK
		out.Source = SourceStatusRecovery
		out.Marker = RecoveryMarker
		out.Summary = "recovery recorded in status file"
	}
	out.Reconciled = true
	out.FreeBytes = ev.freeBytes
	out.FreeGiB = ev.freeGiB
	if ev.at.After(now) {
		*errs = append(*errs, fmt.Sprintf("status file observation %s is in the future",
			ev.at.Format(time.RFC3339)))
		out.Freshness = FreshnessUnknown
		return
	}
	ms := ev.at.UnixMilli()
	age := int64(now.Sub(ev.at).Seconds())
	out.LatestAtMS = &ms
	out.AgeS = &age
	if age <= int64(DefaultMaxAge.Seconds()) {
		out.Freshness = FreshnessFresh
	} else {
		out.Freshness = FreshnessStale
	}
}

func readCapped(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

// parseFree keeps only real, non-negative payload numbers. A missing field
// stays nil (UNKNOWN); a present 0 is a real measurement and is kept.
func parseFree(p payload, errs *[]string) (*int64, *float64) {
	var bytes *int64
	var gib *float64
	if len(p.FreeBytes) > 0 && string(p.FreeBytes) != "null" {
		var n int64
		if err := json.Unmarshal(p.FreeBytes, &n); err != nil {
			*errs = append(*errs, fmt.Sprintf("parse free_bytes: %v", err))
		} else if n < 0 {
			*errs = append(*errs, fmt.Sprintf("free_bytes %d is negative", n))
		} else {
			bytes = &n
		}
	}
	if len(p.FreeGiB) > 0 && string(p.FreeGiB) != "null" {
		var f float64
		if err := json.Unmarshal(p.FreeGiB, &f); err != nil {
			*errs = append(*errs, fmt.Sprintf("parse free_gib: %v", err))
		} else if f < 0 {
			*errs = append(*errs, fmt.Sprintf("free_gib %g is negative", f))
		} else {
			gib = &f
		}
	}
	return bytes, gib
}
