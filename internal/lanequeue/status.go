package lanequeue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// QueueStatus is the read-only, machine-checkable snapshot exposed by
// `bridge laneq status`. Missing databases are reported as no_data and are
// never created by this read path.
type QueueStatus struct {
	Status  string       `json:"status"` // ok|no_data|invalid
	Path    string       `json:"path"`
	Missing bool         `json:"missing,omitempty"`
	Stats   Stats        `json:"stats"`
	Pause   PauseState   `json:"pause"`
	Refill  RefillStatus `json:"refill"`
	Slot    SlotPolicy   `json:"slot"`
}

// RefillStatus reports the completion-triggered refill evidence stored in the
// queue meta table.
type RefillStatus struct {
	Pending        bool  `json:"pending"`
	RequestedAtMS  int64 `json:"requested_at_ms"`
	LastRefillAtMS int64 `json:"last_refill_at_ms"`
}

// ReadStatus reads the queue state without writing or creating the SQLite
// file. A missing file returns Status=no_data; a corrupt/unreadable database
// returns an error so callers do not silently treat it as "not initialized".
func ReadStatus(ctx context.Context, path string) (QueueStatus, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultPath()
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return QueueStatus{}, fmt.Errorf("lanequeue status: resolve path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return QueueStatus{
				Status:  "no_data",
				Path:    abs,
				Missing: true,
				Stats:   Stats{MaxDepth: DefaultMaxDepth, MaxBacktestDepth: DefaultMaxBacktestDepth},
			}, nil
		}
		return QueueStatus{}, fmt.Errorf("lanequeue status: resolve symlink: %w", err)
	}
	abs = resolved
	if _, err := os.Stat(abs); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return QueueStatus{
				Status:  "no_data",
				Path:    abs,
				Missing: true,
				Stats:   Stats{MaxDepth: DefaultMaxDepth, MaxBacktestDepth: DefaultMaxBacktestDepth},
			}, nil
		}
		return QueueStatus{}, fmt.Errorf("lanequeue status: stat: %w", err)
	}
	view, err := ReadView(abs, 0)
	if err != nil {
		return QueueStatus{}, fmt.Errorf("lanequeue status: %w", err)
	}
	out := QueueStatus{
		Status: "ok",
		Path:   abs,
		Stats:  view.Stats,
	}
	db, err := sql.Open("sqlite", sqliteDSN(abs, true))
	if err != nil {
		return QueueStatus{}, fmt.Errorf("lanequeue status: open: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	rows, err := db.QueryContext(ctx, `SELECT key, value FROM meta WHERE key IN (?,?,?,?,?,?,?,?,?,?)`,
		metaQueuePaused, metaPauseReason, metaPauseAtMS,
		metaRefillPending, metaRefillRequestedAt, metaLastRefillAt,
		metaSlotTarget, metaSlotHardMax, metaSlotMin, metaSlotDesired)
	if err != nil {
		return QueueStatus{}, fmt.Errorf("lanequeue status: meta: %w", err)
	}
	meta := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return QueueStatus{}, fmt.Errorf("lanequeue status: scan meta: %w", err)
		}
		meta[k] = v
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return QueueStatus{}, fmt.Errorf("lanequeue status: meta rows: %w", err)
	}
	_ = rows.Close()

	pauseVal := strings.TrimSpace(meta[metaQueuePaused])
	out.Pause = PauseState{
		Paused:      pauseVal == "1",
		Reason:      strings.TrimSpace(meta[metaPauseReason]),
		UpdatedAtMS: statusMetaInt64(meta, metaPauseAtMS),
	}
	out.Refill = RefillStatus{
		Pending:        strings.TrimSpace(meta[metaRefillPending]) == "1",
		RequestedAtMS:  statusMetaInt64(meta, metaRefillRequestedAt),
		LastRefillAtMS: statusMetaInt64(meta, metaLastRefillAt),
	}
	d := DefaultSlotPolicy()
	out.Slot = SlotPolicy{
		Target:  statusMetaInt(meta, metaSlotTarget, d.Target),
		HardMax: statusMetaInt(meta, metaSlotHardMax, d.HardMax),
		Min:     statusMetaInt(meta, metaSlotMin, d.Min),
		Desired: statusMetaInt(meta, metaSlotDesired, d.Desired),
	}.Normalize()
	if pauseVal != "" && pauseVal != "0" && pauseVal != "1" {
		out.Status = "invalid"
	}
	if pendingVal := strings.TrimSpace(meta[metaRefillPending]); pendingVal != "" && pendingVal != "0" && pendingVal != "1" {
		out.Status = "invalid"
	}
	return out, nil
}

func statusMetaInt(meta map[string]string, key string, fallback int) int {
	raw := strings.TrimSpace(meta[key])
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}

func statusMetaInt64(meta map[string]string, key string) int64 {
	raw := strings.TrimSpace(meta[key])
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0
	}
	return n
}
