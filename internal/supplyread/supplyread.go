// Package supplyread is a narrow, read-only reader for the pool supply
// watermark ledger added by schema v9. It intentionally uses raw SQL instead
// of owning or duplicating bridgedb's schema/watermark implementation so dash
// and the keeper snapshot can consume the ledger independently and compose
// with the writer branch.
//
// Missing database/schema/rows are "no_data", never a synthetic zero. Values
// carry the ledger timestamp and relay observation freshness so callers can
// distinguish a fresh watermark from last-known stale data.
package supplyread

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	PoolColab      = "colab"
	PoolKaggle     = "kaggle"
	PoolResident   = "resident"
	PoolModelScope = "modelscope"

	StatusOK     = "ok"
	StatusNoData = "no_data"
	StatusStale  = "stale"
	StatusError  = "error"

	// DefaultRelayMaxAgeMS mirrors the default relay watermark freshness
	// window used by the writer (5 minutes).
	DefaultRelayMaxAgeMS int64 = 5 * 60 * 1000

	maxAlertRows = 64
)

// Pool is one latest ledger row for a pool.
type Pool struct {
	Name              string
	ObservedAtMS      int64
	RelayAgents       int64
	RelayObserved     bool
	ProviderActive    int64
	ProviderObserved  bool
	ActiveMinusAgents int64
	CooldownUntilMax  int64
	SuccessorState    string
}

// Alert is one currently open supply alert.
type Alert struct {
	DedupeKey    string `json:"dedupe_key"`
	Rule         string `json:"rule"`
	Object       string `json:"object"`
	Summary      string `json:"summary"`
	OpenedAtMS   int64  `json:"opened_at_ms"`
	LastSeenAtMS int64  `json:"last_seen_at_ms"`
}

// Summary is the latest epoch per pool plus currently open alerts.
type Summary struct {
	// Available reports whether the watermark table existed and had rows.
	Available    bool
	ObservedAtMS int64
	Pools        map[string]Pool
	OpenAlerts   []Alert
}

// PoolView is a freshness-annotated per-pool supply view. Pointer numeric
// fields stay nil when the pool was never observed so missing is not zero.
type PoolView struct {
	Pool              string `json:"pool"`
	Status            string `json:"status"`
	RelayAgents       *int64 `json:"relay_agents,omitempty"`
	RelayObserved     bool   `json:"relay_observed,omitempty"`
	ObservedAtMS      *int64 `json:"observed_at_ms,omitempty"`
	AgeS              *int64 `json:"age_s,omitempty"`
	ProviderActive    *int64 `json:"provider_active,omitempty"`
	ProviderObserved  bool   `json:"provider_observed,omitempty"`
	ActiveMinusAgents *int64 `json:"active_minus_agents,omitempty"`
	CooldownUntilMax  *int64 `json:"cooldown_until_max,omitempty"`
	SuccessorState    string `json:"successor_state,omitempty"`
}

// Read loads the latest pool watermark rows and open alerts from dbPath.
// A missing/empty DB, missing table, or no watermark rows returns
// Summary{Available:false}, nil (no_data). Only real read failures return err.
func Read(ctx context.Context, dbPath string, nowMS int64) (Summary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	_ = nowMS
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return Summary{}, nil
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return Summary{}, fmt.Errorf("supplyread: resolve db path: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Summary{}, nil
		}
		return Summary{}, fmt.Errorf("supplyread: stat db: %w", err)
	}
	if fi.IsDir() || fi.Size() == 0 {
		return Summary{}, nil
	}

	u := url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Set("mode", "ro")
	// immutable=1 makes the open strictly passive: SQLite will not create
	// -wal/-shm sidecars or update WAL shared-memory read marks in the
	// observed state tree (mode=ro alone can still mutate -shm). Callers
	// such as dash's passive observer and keeper snapshot therefore leave
	// the database bytes untouched. Writers that close/checkpoint after each
	// collect round leave the latest committed rows in the main file.
	q.Set("immutable", "1")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return Summary{}, fmt.Errorf("supplyread: open db: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	hasWatermark, hasAlerts, err := tablePresence(ctx, db)
	if err != nil {
		return Summary{}, err
	}
	out := Summary{Pools: map[string]Pool{}}
	if !hasWatermark {
		return out, nil
	}

	rows, err := db.QueryContext(ctx, `SELECT observed_at_ms,pool,relay_agents,relay_observed,
		provider_active,provider_observed,active_minus_agents,cooldown_until_max,successor_state
		FROM pool_watermark
		WHERE observed_at_ms=(SELECT MAX(observed_at_ms) FROM pool_watermark)
		ORDER BY pool`)
	if err != nil {
		return Summary{}, fmt.Errorf("supplyread: query pool_watermark: %w", err)
	}
	for rows.Next() {
		var p Pool
		var relayObs, providerObs int
		var successor sql.NullString
		if err := rows.Scan(&p.ObservedAtMS, &p.Name, &p.RelayAgents, &relayObs,
			&p.ProviderActive, &providerObs, &p.ActiveMinusAgents,
			&p.CooldownUntilMax, &successor); err != nil {
			rows.Close()
			return Summary{}, fmt.Errorf("supplyread: scan pool_watermark: %w", err)
		}
		p.RelayObserved = relayObs != 0
		p.ProviderObserved = providerObs != 0
		if successor.Valid {
			p.SuccessorState = successor.String
		}
		if p.ObservedAtMS > out.ObservedAtMS {
			out.ObservedAtMS = p.ObservedAtMS
		}
		out.Pools[p.Name] = p
		out.Available = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Summary{}, fmt.Errorf("supplyread: iterate pool_watermark: %w", err)
	}
	if err := rows.Close(); err != nil {
		return Summary{}, fmt.Errorf("supplyread: close pool_watermark: %w", err)
	}

	if hasAlerts {
		arows, err := db.QueryContext(ctx, `SELECT dedupe_key,rule,object,summary,opened_at_ms,last_seen_at_ms
			FROM supply_alerts WHERE state='open' ORDER BY rule,object LIMIT ?`, maxAlertRows)
		if err != nil {
			return Summary{}, fmt.Errorf("supplyread: query supply_alerts: %w", err)
		}
		defer arows.Close()
		for arows.Next() {
			var a Alert
			if err := arows.Scan(&a.DedupeKey, &a.Rule, &a.Object, &a.Summary, &a.OpenedAtMS, &a.LastSeenAtMS); err != nil {
				return Summary{}, fmt.Errorf("supplyread: scan supply_alerts: %w", err)
			}
			out.OpenAlerts = append(out.OpenAlerts, a)
		}
		if err := arows.Err(); err != nil {
			return Summary{}, fmt.Errorf("supplyread: iterate supply_alerts: %w", err)
		}
	}
	return out, nil
}

func tablePresence(ctx context.Context, db *sql.DB) (watermark, alerts bool, err error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master
		WHERE type='table' AND name IN ('pool_watermark','supply_alerts')`)
	if err != nil {
		return false, false, fmt.Errorf("supplyread: sqlite_master: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, false, fmt.Errorf("supplyread: scan sqlite_master: %w", err)
		}
		switch name {
		case "pool_watermark":
			watermark = true
		case "supply_alerts":
			alerts = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, false, fmt.Errorf("supplyread: iterate sqlite_master: %w", err)
	}
	return watermark, alerts, nil
}

// View returns the freshness-annotated view of one pool. Fresh means the
// ledger row explicitly observed the relay source (relay_observed=1) and the
// row timestamp is within maxAgeMS. A row whose relay observation was stale
// at write time, or whose age exceeds the window now, is StatusStale while
// retaining a last-known nonzero number for diagnosis. An unobserved zero is
// omitted: it is the column default, not a measured agent count.
func (s Summary) View(pool string, nowMS, maxAgeMS int64) PoolView {
	v := PoolView{Pool: pool, Status: StatusNoData}
	if maxAgeMS <= 0 {
		maxAgeMS = DefaultRelayMaxAgeMS
	}
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	p, ok := s.Pools[pool]
	if !ok {
		return v
	}
	at := p.ObservedAtMS
	relay := p.RelayAgents
	age := (nowMS - at) / 1000
	if age < 0 {
		age = 0
	}
	v.ObservedAtMS = &at
	v.AgeS = &age
	// relay_observed=0 且值为 0 时，0 只是列默认值，不能冒充“观测到 0 台”。
	// 非零值仍保留为上次已知数，并由 StatusStale 标明不新鲜。
	if p.RelayObserved || relay != 0 {
		v.RelayAgents = &relay
	}
	v.RelayObserved = p.RelayObserved
	if p.ProviderObserved {
		active := p.ProviderActive
		diff := p.ActiveMinusAgents
		cool := p.CooldownUntilMax
		v.ProviderActive = &active
		v.ProviderObserved = true
		v.ActiveMinusAgents = &diff
		v.CooldownUntilMax = &cool
	}
	v.SuccessorState = p.SuccessorState
	if p.RelayObserved && fresh(at, nowMS, maxAgeMS) {
		v.Status = StatusOK
	} else {
		v.Status = StatusStale
	}
	return v
}

func fresh(atMS, nowMS, maxAgeMS int64) bool {
	age := nowMS - atMS
	return age <= maxAgeMS && age >= -60*1000
}

// AggregateStatus returns the worst required-pool freshness status:
// error > stale > no_data (all missing) > ok. Partial missing pools stay
// visible in each PoolView while the aggregate is ok if another pool is ok?
// No: missing required pools are at least no_data so callers do not read an
// incomplete picture as fully ok.
func AggregateStatus(views []PoolView, readErr error) string {
	if readErr != nil {
		return StatusError
	}
	anyOK, anyStale, anyNoData := false, false, false
	for _, v := range views {
		switch v.Status {
		case StatusOK:
			anyOK = true
		case StatusStale:
			anyStale = true
		case StatusNoData:
			anyNoData = true
		}
	}
	switch {
	case anyStale:
		return StatusStale
	case anyNoData && !anyOK:
		return StatusNoData
	case anyNoData:
		// Some required pools never observed: surface no_data rather than
		// claiming a complete supply view is ok.
		return StatusNoData
	case anyOK:
		return StatusOK
	default:
		return StatusNoData
	}
}
