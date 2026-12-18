package main

// 迁移预算真正耗尽时，把 blocked 事件写进 lane inbox，让监督/派发侧能
// 看到结构化原因（而不是从 auth_required 猜测）。格式遵循
// docs/lane-notify-inbox.md 的事件文件约定，复用 internal/laneinbox 的根目录。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/laneinbox"
)

var (
	laneInboxLaneIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	laneInboxExtIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,191}$`)
	laneInboxEventRe  = regexp.MustCompile(`^([0-9]+)-([a-z]+)-([0-9]{8}T[0-9]{6}Z)\.json$`)
)

// laneInboxLaneID 只从本 lane 的环境里取身份；没有身份时不伪造事件。
func laneInboxLaneID() string {
	for _, k := range []string{"BRIDGE_LANE_ID", "BRIDGE_LANE", "CODEG_LANE_ID"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" && laneInboxLaneIDRe.MatchString(v) {
			return v
		}
	}
	return ""
}

func clipRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit])
}

func (r *acpRunner) noteMigrationBlocked(code, detail, msg string) {
	lane := laneInboxLaneID()
	if lane == "" {
		return
	}
	ext := ""
	if r != nil {
		ext = r.currentSID()
		if ext == "" && r.cfg != nil {
			ext = r.cfg.trace
		}
	}
	if !laneInboxExtIDRe.MatchString(ext) {
		ext = lane
	}
	payload := map[string]any{
		"v":           1,
		"lane_id":     lane,
		"external_id": ext,
		"kind":        "blocked",
		"marker":      clipRunes(code+"_blocked", 200),
		"summary":     clipRunes(fmt.Sprintf("%s: %s", code, msg), 4000),
		"error_code":  code,
		"trace":       clipRunes(detail, 256),
	}
	if r != nil && r.cfg != nil {
		payload["branch"] = os.Getenv("BRIDGE_BRANCH")
		payload["commit"] = os.Getenv("BRIDGE_COMMIT")
	}
	if err := writeLaneBlocked(laneinbox.DefaultRoot(), lane, payload); err != nil {
		if r != nil && r.logf != nil {
			r.logf("MIGRATE-INBOX-BLOCKED-ERR lane=%s code=%s err=%v", lane, code, err)
		}
		return
	}
	if r != nil && r.logf != nil {
		r.logf("MIGRATE-INBOX-BLOCKED lane=%s code=%s", lane, code)
	}
}

func writeLaneBlocked(root, lane string, payload map[string]any) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	laneDir := filepath.Join(root, lane)
	fi, err := os.Lstat(laneDir)
	if os.IsNotExist(err) {
		if err = os.Mkdir(laneDir, 0o700); err != nil && !os.IsExist(err) {
			return err
		}
		fi, err = os.Lstat(laneDir)
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("lane dir %s is not a real directory", lane)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	realLane, err := filepath.EvalSymlinks(laneDir)
	if err != nil {
		return err
	}
	if filepath.Dir(realLane) != realRoot {
		return fmt.Errorf("lane dir escapes inbox root")
	}
	lockPath := filepath.Join(realLane, ".lock")
	if lfi, lerr := os.Lstat(lockPath); lerr == nil && (lfi.Mode()&os.ModeSymlink != 0 || !lfi.Mode().IsRegular()) {
		return fmt.Errorf("lane lock is not a regular file")
	}
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := fslock.Lock(lf, true); err != nil {
		return err
	}
	defer fslock.Unlock(lf)

	entries, err := os.ReadDir(realLane)
	if err != nil {
		return err
	}
	maxSeq := 0
	for _, e := range entries {
		m := laneInboxEventRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if n > maxSeq {
			maxSeq = n
		}
	}
	seq := maxSeq + 1
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	tsCompact := now.Format("20060102T150405Z")
	payload["seq"] = seq
	payload["ts"] = ts
	payload["ts_compact"] = tsCompact
	if _, ok := payload["host"]; !ok {
		if h, err := os.Hostname(); err == nil {
			payload["host"] = h
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	tmp := filepath.Join(realLane, fmt.Sprintf(".blocked-%d-%s.tmp", os.Getpid(), tsCompact))
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	name := fmt.Sprintf("%06d-blocked-%s.json", seq, tsCompact)
	if err := os.Rename(tmp, filepath.Join(realLane, name)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
