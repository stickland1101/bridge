package channelhealth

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
	"github.com/stickland1101/bridge/internal/laneinbox"
)

var (
	inboxLaneRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	inboxFileRe = regexp.MustCompile(`^(\d+)-([a-z]+)-(\d{8}T\d{6}Z)\.json$`)
)

// TransitionEvent is written to the existing lane-inbox channel as a
// milestone event. Extra fields carry channel/classification/cooldown and
// never contain credential values or raw upstream bodies.
type TransitionEvent struct {
	V                int    `json:"v"`
	LaneID           string `json:"lane_id"`
	ExternalID       string `json:"external_id"`
	Seq              int    `json:"seq"`
	Kind             string `json:"kind"`
	Marker           string `json:"marker,omitempty"`
	Summary          string `json:"summary"`
	SummaryTruncated bool   `json:"summary_truncated"`
	Trace            string `json:"trace,omitempty"`
	Branch           string `json:"branch,omitempty"`
	Commit           string `json:"commit,omitempty"`
	TS               string `json:"ts"`
	TSCompact        string `json:"ts_compact"`
	Host             string `json:"host"`

	Channel         string `json:"channel"`
	Classification  string `json:"classification"`
	FromState       string `json:"from_state,omitempty"`
	ToState         string `json:"to_state"`
	CooldownUntil   string `json:"cooldown_until,omitempty"`
	CooldownUntilMS int64  `json:"cooldown_until_ms,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

func defaultInboxRoot(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		return laneinbox.DefaultRoot()
	}
	return root
}

// WriteTransitionEvent appends one <seq>-milestone-<ts>.json file using the
// lane-inbox v1 payload/atomic-write conventions. It returns the event path.
func WriteTransitionEvent(root, laneID string, ev TransitionEvent) (string, error) {
	root = defaultInboxRoot(root)
	if root == "" {
		return "", fmt.Errorf("inbox root empty")
	}
	laneID = strings.TrimSpace(laneID)
	if laneID == "" {
		laneID = DefaultLaneID
	}
	if !inboxLaneRe.MatchString(laneID) {
		return "", fmt.Errorf("invalid lane_id %q", laneID)
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	laneDir := filepath.Join(rootAbs, laneID)
	if err := os.MkdirAll(laneDir, 0o700); err != nil {
		return "", err
	}
	if err := ensureInboxContained(rootAbs, laneDir); err != nil {
		return "", err
	}
	lockPath := filepath.Join(laneDir, ".lock")
	if fi, err := os.Lstat(lockPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("unsafe symlink %s", lockPath)
	}
	lockF, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", err
	}
	defer lockF.Close()
	if err := fslock.Lock(lockF, true); err != nil {
		return "", err
	}
	defer fslock.Unlock(lockF)
	if err := ensureInboxContained(rootAbs, laneDir); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(laneDir)
	if err != nil {
		return "", err
	}
	maxSeq := 0
	for _, e := range entries {
		m := inboxFileRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if n, err := strconv.Atoi(m[1]); err == nil && n > maxSeq {
			maxSeq = n
		}
	}
	now := time.Now().UTC()
	if ev.TS == "" {
		ev.TS = now.Format("2006-01-02T15:04:05Z")
	}
	if ev.TSCompact == "" {
		ev.TSCompact = now.Format("20060102T150405Z")
	}
	ev.V = 1
	ev.LaneID = laneID
	if ev.ExternalID == "" {
		ev.ExternalID = laneID
	}
	ev.Seq = maxSeq + 1
	ev.Kind = "milestone"
	ev.Marker = ""
	if ev.Host == "" {
		ev.Host, _ = os.Hostname()
	}
	if len(ev.Summary) > 1000 {
		ev.Summary = ev.Summary[:1000]
		ev.SummaryTruncated = true
	}
	path := filepath.Join(laneDir, fmt.Sprintf("%d-milestone-%s.json", ev.Seq, ev.TSCompact))
	data, err := json.Marshal(ev)
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(laneDir, ".channel-health-event-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return path, nil
}

func ensureInboxContained(rootAbs, laneDir string) error {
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
