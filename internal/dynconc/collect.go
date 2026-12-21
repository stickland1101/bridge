package dynconc

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// Collector reads the four metric groups from existing bridge state. It never
// opens a TCP probe and never starts a second poller or state table: supply
// comes from heartbeat/telemetry/relay rows already in bridge.db, demand from
// the existing queue/plan/ledger/keeper files, in-flight from lanes/sessions/
// dispatches/events, and control from /proc.
type Collector struct {
	DB  *bridgedb.Store
	Now func() time.Time
	Pol Policy
	// Optional existing sources. Empty means "not configured".
	PlanPath        string
	LedgerPath      string
	KeeperReadyPath string
	LaneQueuePath   string
	// Control-plane inputs (tests override them).
	MeminfoPath string
	LoadavgPath string
	DFPath      string
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Collector) nowMS() int64 { return c.now().UnixMilli() }

func (c *Collector) policy() Policy { return c.Pol.Normalize() }

// sqlDB returns the unified DB handle, or nil so callers degrade to UNKNOWN.
func (c *Collector) sqlDB() *sql.DB {
	if c.DB == nil {
		return nil
	}
	return c.DB.SQL()
}

// Collect takes one observation. Each group is independently best-effort:
// a broken source yields UNKNOWN with a reason, never a synthetic zero.
func (c *Collector) Collect(ctx context.Context) Observation {
	now := c.now()
	obs := Observation{AtMS: now.UnixMilli()}
	obs.Supply = c.collectSupply(ctx)
	obs.Demand = c.collectDemand(ctx)
	obs.Inflight = c.collectInflight(ctx)
	obs.Control = c.collectControl()
	obs.Signals = c.collectSignals(ctx)
	return obs
}

// freshness computes age and staleness for one observation timestamp.
func freshness(source string, observedMS int64, nowMS int64, staleAfterS int) Freshness {
	f := Freshness{Source: source}
	if observedMS <= 0 {
		f.Detail = "no_observation"
		return f
	}
	age := (nowMS - observedMS) / 1000
	if age < 0 {
		age = 0
	}
	f.ObservedAtMS = observedMS
	f.AgeS = &age
	if staleAfterS > 0 && age > int64(staleAfterS) {
		f.Stale = true
		return f
	}
	f.Fresh = true
	return f
}

func ptrInt(v int) *int           { return &v }
func ptrInt64(v int64) *int64     { return &v }
func ptrFloat(v float64) *float64 { return &v }

func (c *Collector) tableExists(ctx context.Context, db *sql.DB, name string) bool {
	if db == nil {
		return false
	}
	var n int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table','view') AND name=?`, name).Scan(&n)
	return err == nil && n > 0
}

func (c *Collector) columnExists(ctx context.Context, db *sql.DB, table, col string) bool {
	if db == nil {
		return false
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+quoteIdent(table)+`)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false
		}
		if strings.EqualFold(name, col) {
			return true
		}
	}
	return false
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// rowMap is a schema-tolerant row: heartbeat tables live on in-flight
// branches, so we address columns by a set of accepted names instead of
// pinning one branch's exact DDL.
type rowMap map[string]string

func (r rowMap) str(names ...string) string {
	for _, n := range names {
		if v, ok := r[strings.ToLower(n)]; ok && v != "" && v != "<nil>" {
			return v
		}
	}
	return ""
}

func (r rowMap) int64(names ...string) (int64, bool) {
	s := r.str(names...)
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		f, ferr := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if ferr != nil {
			return 0, false
		}
		return int64(f), true
	}
	return n, true
}

func (r rowMap) float64(names ...string) (float64, bool) {
	s := r.str(names...)
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func (r rowMap) bool(names ...string) bool {
	s := strings.ToLower(r.str(names...))
	return s == "1" || s == "true" || s == "yes" || s == "healthy" || s == "online"
}

// queryRowMaps runs q and returns all rows keyed by lower-case column name.
func queryRowMaps(ctx context.Context, db *sql.DB, q string, args ...any) ([]rowMap, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []rowMap
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(rowMap, len(cols))
		for i, col := range cols {
			switch v := vals[i].(type) {
			case nil:
				m[strings.ToLower(col)] = ""
			case []byte:
				m[strings.ToLower(col)] = string(v)
			default:
				m[strings.ToLower(col)] = fmt.Sprint(v)
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func fileMTimeMS(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.ModTime().UnixMilli()
}
