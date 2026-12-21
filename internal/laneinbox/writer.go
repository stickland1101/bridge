package laneinbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

var (
	laneIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	extIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,191}$`)
)

// NotifyEvent is the payload written by NotifyBlocked. It mirrors the
// lane_notify python tool's on-disk schema (v=1) so existing readers and
// watermark logic consume it unchanged.
type NotifyEvent struct {
	V                int    `json:"v"`
	LaneID           string `json:"lane_id"`
	ExternalID       string `json:"external_id"`
	Seq              int    `json:"seq"`
	Kind             string `json:"kind"`
	Marker           string `json:"marker"`
	Summary          string `json:"summary"`
	SummaryTruncated bool   `json:"summary_truncated"`
	Trace            string `json:"trace"`
	Branch           string `json:"branch"`
	Commit           string `json:"commit"`
	TS               string `json:"ts"`
	TSCompact        string `json:"ts_compact"`
	Host             string `json:"host"`
	Path             string `json:"-"`
}

func sanitizeText(v string, limit int) (string, bool) {
	v = strings.ReplaceAll(v, "\x00", "")
	v = strings.TrimSpace(v)
	if limit > 0 && len(v) > limit {
		return v[:limit], true
	}
	return v, false
}

// NotifyBlocked atomically appends a blocked event to
// <root>/<lane_id>/<seq>-blocked-<ts>.json. root empty => DefaultRoot().
// The lane directory is created if needed (0700); lane_id/external_id are
// validated and symlink escapes are rejected, matching lane_notify's rules.
func NotifyBlocked(root, laneID, externalID, summary, trace, branch, commit string) (NotifyEvent, error) {
	return notifyEvent(root, laneID, externalID, "blocked", "SILENT-LENGTH-END-TURN-BLOCKED", summary, trace, branch, commit)
}

// NotifyLifecycle writes one typed lane lifecycle event using the same atomic,
// locked, symlink-safe path as NotifyBlocked. kind is one of
// start|milestone|done|blocked; marker is an optional short label.
func NotifyLifecycle(root, laneID, externalID, kind, marker, summary, trace, branch, commit string) (NotifyEvent, error) {
	kind = strings.TrimSpace(kind)
	switch kind {
	case "start", "milestone", "done", "blocked":
	default:
		return NotifyEvent{}, fmt.Errorf("invalid kind %q", kind)
	}
	marker, _ = sanitizeText(marker, 200)
	if marker == "" {
		marker = strings.ToUpper(kind)
	}
	return notifyEvent(root, laneID, externalID, kind, marker, summary, trace, branch, commit)
}

func notifyEvent(root, laneID, externalID, kind, marker, summary, trace, branch, commit string) (NotifyEvent, error) {
	laneID = strings.TrimSpace(laneID)
	if !laneIDRe.MatchString(laneID) {
		return NotifyEvent{}, fmt.Errorf("invalid lane_id %q", laneID)
	}
	if strings.TrimSpace(externalID) == "" {
		for _, k := range []string{"CODEG_SESSION_ID", "BRIDGE_TRACE_ID"} {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				externalID = v
				break
			}
		}
	}
	externalID = strings.TrimSpace(externalID)
	if externalID == "" {
		externalID = laneID
	}
	if !extIDRe.MatchString(externalID) {
		return NotifyEvent{}, fmt.Errorf("invalid external_id %q", externalID)
	}
	if strings.TrimSpace(root) == "" {
		root = DefaultRoot()
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return NotifyEvent{}, err
	}
	laneDir := filepath.Join(rootAbs, laneID)
	if err := os.MkdirAll(laneDir, 0o700); err != nil {
		return NotifyEvent{}, err
	}
	if err := ensureContained(rootAbs, laneDir); err != nil {
		return NotifyEvent{}, err
	}
	lockPath := filepath.Join(laneDir, ".lock")
	if err := rejectSymlink(lockPath); err != nil {
		return NotifyEvent{}, err
	}
	lockF, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return NotifyEvent{}, err
	}
	defer lockF.Close()
	if err := fslock.Lock(lockF, true); err != nil {
		return NotifyEvent{}, err
	}
	defer fslock.Unlock(lockF)
	if err := ensureContained(rootAbs, laneDir); err != nil {
		return NotifyEvent{}, err
	}
	maxSeq := 0
	entries, err := os.ReadDir(laneDir)
	if err != nil {
		return NotifyEvent{}, err
	}
	for _, e := range entries {
		m := eventFileRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if n, err := strconv.Atoi(m[1]); err == nil && n > maxSeq {
			maxSeq = n
		}
	}
	seq := maxSeq + 1
	now := time.Now().UTC()
	ts := now.Format("2006-01-02T15:04:05Z")
	tsCompact := now.Format("20060102T150405Z")
	sum, trunc := sanitizeText(summary, 4000)
	host, _ := os.Hostname()
	ev := NotifyEvent{
		V: 1, LaneID: laneID, ExternalID: externalID, Seq: seq, Kind: kind,
		Marker: marker, Summary: sum, SummaryTruncated: trunc,
		Trace: trace, Branch: branch, Commit: commit,
		TS: ts, TSCompact: tsCompact, Host: host,
	}
	path := filepath.Join(laneDir, fmt.Sprintf("%d-%s-%s.json", seq, kind, tsCompact))
	ev.Path = path
	data, err := json.Marshal(ev)
	if err != nil {
		return NotifyEvent{}, err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(laneDir, ".notify-*.tmp")
	if err != nil {
		return NotifyEvent{}, err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return NotifyEvent{}, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return NotifyEvent{}, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return NotifyEvent{}, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return NotifyEvent{}, err
	}
	return ev, nil
}

func rejectSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe symlink %s", path)
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func ensureContained(rootAbs, laneDir string) error {
	fi, err := os.Lstat(laneDir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("lane dir escapes inbox root: %s", laneDir)
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return err
	}
	laneReal, err := filepath.EvalSymlinks(laneDir)
	if err != nil {
		return err
	}
	if laneReal != filepath.Join(rootReal, filepath.Base(laneDir)) {
		return fmt.Errorf("lane dir escapes inbox root: %s", laneDir)
	}
	return nil
}
