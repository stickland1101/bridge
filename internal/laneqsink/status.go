package laneqsink

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SinkStatus is the read-only summary exposed by `bridge laneq status`.
type SinkStatus struct {
	Status       string `json:"status"` // ok|no_data|invalid
	Path         string `json:"path"`
	Missing      bool   `json:"missing,omitempty"`
	Records      int    `json:"records"`
	Malformed    int    `json:"malformed"`
	NonShadow    int    `json:"non_shadow"`
	ShadowOK     int    `json:"shadow_ok"`
	LockAcquired int    `json:"lock_acquired"`
}

type statusRecord struct {
	Mode       string `json:"mode"`
	Outcome    string `json:"outcome"`
	HTTPStatus int    `json:"http_status"`
	LockResult string `json:"lock_result"`
}

// ReadStatus checks shadow sink accounting without mutating or creating the
// ledger. Missing files (or an empty ledger) report no_data.
func ReadStatus(path string) (SinkStatus, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultLedgerPath("")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return SinkStatus{}, fmt.Errorf("sink ledger status: resolve path: %w", err)
	}
	out := SinkStatus{Path: abs}
	f, err := os.Open(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			out.Status = "no_data"
			out.Missing = true
			return out, nil
		}
		return SinkStatus{}, fmt.Errorf("sink ledger status: open: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		out.Records++
		if !strings.HasPrefix(raw, "{") {
			out.Malformed++
			continue
		}
		var rec statusRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			out.Malformed++
			continue
		}
		if rec.Mode != "shadow" {
			out.NonShadow++
		}
		if rec.Mode == "shadow" && rec.Outcome == "shadow" && rec.HTTPStatus == 200 {
			out.ShadowOK++
		}
		if rec.LockResult == "acquired" || rec.LockResult == "acquired_stale_reclaimed" {
			out.LockAcquired++
		}
	}
	if err := sc.Err(); err != nil {
		return SinkStatus{}, fmt.Errorf("sink ledger status: scan: %w", err)
	}
	switch {
	case out.Records == 0:
		out.Status = "no_data"
	case out.Malformed > 0 || out.NonShadow > 0:
		out.Status = "invalid"
	case out.ShadowOK == 0:
		out.Status = "no_data"
	default:
		out.Status = "ok"
	}
	return out, nil
}
