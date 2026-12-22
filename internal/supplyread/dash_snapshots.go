package supplyread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// DefaultDashSnapshotMaxAgeMS mirrors the relay watermark default window.
	DefaultDashSnapshotMaxAgeMS int64 = 5 * 60 * 1000
	maxDashSnapshotPayloadBytes       = 65536
)

// DashSnapshotLatest is the newest committed dash_snapshots row.
type DashSnapshotLatest struct {
	SnapshotID    string          `json:"snapshot_id"`
	CollectedAtMS int64           `json:"collected_at"`
	Source        string          `json:"source"`
	InstanceID    string          `json:"instance_id"`
	Rev           string          `json:"rev"`
	Payload       json.RawMessage `json:"payload"`
	CreatedAtMS   int64           `json:"created_at"`
}

// DashSnapshotsSummary is the passive read-only freshness view over
// dash_snapshots rows. Latest/Total are emitted only while fresh; stale rows
// are explicit UNKNOWN (status=stale, no counts/latest).
type DashSnapshotsSummary struct {
	Status       string              `json:"status"`
	Total        int                 `json:"total,omitempty"`
	Latest       *DashSnapshotLatest `json:"latest,omitempty"`
	ObservedAtMS *int64              `json:"observed_at_ms,omitempty"`
	AgeS         *int64              `json:"age_s,omitempty"`
}

// ReadDashSnapshots reads real dash_snapshots rows passively (immutable=1).
// Missing DB/table/rows => no_data; stale rows => stale with no latest/total;
// fresh rows => ok with bounded and validated JSON payload.
func ReadDashSnapshots(ctx context.Context, dbPath string, nowMS, maxAgeMS int64) (DashSnapshotsSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxAgeMS <= 0 {
		maxAgeMS = DefaultDashSnapshotMaxAgeMS
	}
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	out := DashSnapshotsSummary{Status: StatusNoData}
	db, found, err := openPassive(dbPath)
	if err != nil {
		return DashSnapshotsSummary{Status: StatusError}, err
	}
	if !found {
		return out, nil
	}
	defer db.Close()
	var hasTable int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='dash_snapshots'`).Scan(&hasTable); err != nil {
		return DashSnapshotsSummary{Status: StatusError}, fmt.Errorf("supplyread: dash_snapshots sqlite_master: %w", err)
	}
	if hasTable == 0 {
		return out, nil
	}
	var total int
	var newest int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(collected_at),0) FROM dash_snapshots`).Scan(&total, &newest); err != nil {
		return DashSnapshotsSummary{Status: StatusError}, fmt.Errorf("supplyread: aggregate dash_snapshots: %w", err)
	}
	if total == 0 {
		return out, nil
	}
	age := (nowMS - newest) / 1000
	if age < 0 {
		age = 0
	}
	out.ObservedAtMS = &newest
	out.AgeS = &age
	if !fresh(newest, nowMS, maxAgeMS) {
		out.Status = StatusStale
		return out, nil
	}
	var latest DashSnapshotLatest
	var payload string
	err = db.QueryRowContext(ctx, `SELECT snapshot_id,collected_at,source,instance_id,rev,payload_json,created_at
		FROM dash_snapshots
		ORDER BY collected_at DESC, created_at DESC, snapshot_id DESC
		LIMIT 1`).Scan(&latest.SnapshotID, &latest.CollectedAtMS, &latest.Source,
		&latest.InstanceID, &latest.Rev, &payload, &latest.CreatedAtMS)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		return DashSnapshotsSummary{Status: StatusError}, fmt.Errorf("supplyread: query dash_snapshots: %w", err)
	}
	trimmed := strings.TrimSpace(payload)
	if strings.TrimSpace(latest.SnapshotID) == "" || len(payload) > maxDashSnapshotPayloadBytes ||
		trimmed == "" || !strings.HasPrefix(trimmed, "{") || !json.Valid([]byte(payload)) {
		return DashSnapshotsSummary{Status: StatusError}, fmt.Errorf("supplyread: invalid dash_snapshots payload for %q", latest.SnapshotID)
	}
	latest.Payload = json.RawMessage(payload)
	out.Status = StatusOK
	out.Total = total
	out.Latest = &latest
	return out, nil
}
