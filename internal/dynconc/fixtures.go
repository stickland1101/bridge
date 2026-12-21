package dynconc

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/telemetry"
)

// FixtureResult is one real end-to-end shadow check: a real bridge.db, real
// collector queries, real Decide, real decision rows.
type FixtureResult struct {
	Name    string   `json:"name"`
	Passed  bool     `json:"passed"`
	Want    string   `json:"want"`
	Got     string   `json:"got"`
	Reason  []string `json:"reason_codes"`
	Clamped int      `json:"clamped"`
	Desired int      `json:"desired"`
	Detail  string   `json:"detail,omitempty"`
}

// RunFixtures executes the acceptance fixtures in isolated temporary bridge.db
// files. It never touches production state and never dispatches a lane.
func RunFixtures(ctx context.Context, baseDir string) ([]FixtureResult, error) {
	type fixture struct {
		name        string
		memMB       int64
		load        float64
		queueRows   int
		queueDone   bool
		telemetry   bool
		telMemMB    int64
		telAge      time.Duration
		escape      bool
		stateTarget int
		model429    bool
		want        func(Decision) (bool, string)
	}
	fixtures := []fixture{
		{
			name: "heavy_backlog_headroom", memMB: 4096, load: 0.2, queueRows: 6,
			telemetry: true, telMemMB: 4096,
			want: func(d Decision) (bool, string) {
				return d.Clamped > 13 && HasReason(d, ReasonBacklogHeavy) && HasReason(d, ReasonSupplyHeadroom),
					"clamped>13 with backlog_heavy+supply_headroom"
			},
		},
		{
			name: "heavy_beyond_18", memMB: 4096, load: 0.2, queueRows: 6,
			telemetry: true, telMemMB: 4096, stateTarget: 20,
			want: func(d Decision) (bool, string) {
				return d.Desired > 18 && d.Clamped == d.Desired && HasReason(d, ReasonBacklogHeavy),
					"desired>18, clamped==desired, no 18 cap"
			},
		},
		{
			name: "model_429_decreases", memMB: 4096, load: 0.2, queueRows: 6,
			telemetry: true, telMemMB: 4096, model429: true,
			want: func(d Decision) (bool, string) {
				return d.Clamped < 13 && HasReason(d, ReasonModel429) &&
						d.Breaker.State == "open" && d.Breaker.UntilMS > d.AtMS,
					"clamped<13 with model_429 + open breaker"
			},
		},
		{
			name: "memory_tight_decreases", memMB: 60, load: 0.2, queueRows: 6,
			telemetry: true, telMemMB: 4096,
			want: func(d Decision) (bool, string) {
				return d.Clamped < 13 && HasReason(d, ReasonMemHardFloor),
					"clamped<13 with mem_below_hard_floor"
			},
		},
		{
			name: "no_backlog_baseline", memMB: 4096, load: 0.1, queueDone: true,
			telemetry: true, telMemMB: 4096,
			want: func(d Decision) (bool, string) {
				return d.Clamped == 13 && HasReason(d, ReasonBacklogNone),
					"clamped==13 with backlog_none"
			},
		},
		{
			name: "stale_supply_never_raises", memMB: 4096, load: 0.2, queueRows: 6,
			telemetry: true, telMemMB: 4096, telAge: 28 * time.Hour,
			want: func(d Decision) (bool, string) {
				return d.Clamped == 13 && HasReason(d, ReasonSupplyUnknown),
					"clamped==13 with supply_unknown_no_raise"
			},
		},
		{
			name: "escape_switch_13", memMB: 4096, load: 0.2, queueRows: 6,
			telemetry: true, telMemMB: 4096, escape: true,
			want: func(d Decision) (bool, string) {
				return d.Clamped == EscapeTarget && HasReason(d, ReasonEscape),
					"clamped==13 with escape_switch"
			},
		},
	}
	var out []FixtureResult
	for i, f := range fixtures {
		res, err := runFixture(ctx, baseDir, i, f.name, f.memMB, f.load, f.queueRows, f.queueDone,
			f.telemetry, f.telMemMB, f.telAge, f.escape, f.stateTarget, f.model429, f.want)
		if err != nil {
			return out, fmt.Errorf("fixture %s: %w", f.name, err)
		}
		out = append(out, res)
	}
	return out, nil
}

func runFixture(ctx context.Context, baseDir string, idx int, name string, memMB int64, load float64,
	queueRows int, queueDone, withTelemetry bool, telMemMB int64, telAge time.Duration, escape bool,
	stateTarget int, model429 bool, want func(Decision) (bool, string)) (FixtureResult, error) {
	dir := filepath.Join(baseDir, fmt.Sprintf("%02d-%s", idx+1, name))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return FixtureResult{}, err
	}
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: filepath.Join(dir, "bridge.db"), Role: "dynconc-fixture"})
	if err != nil {
		return FixtureResult{}, err
	}
	defer db.Close()

	// A fixed clock keeps the fixture deterministic while still exercising the
	// real freshness math.
	now := time.Now().Truncate(time.Second)
	nowMS := now.UnixMilli()
	memPath := filepath.Join(dir, "meminfo")
	loadPath := filepath.Join(dir, "loadavg")
	if err := os.WriteFile(memPath, []byte(fmt.Sprintf("MemTotal: 8192000 kB\nMemAvailable: %d kB\n", memMB*1024)), 0o600); err != nil {
		return FixtureResult{}, err
	}
	if err := os.WriteFile(loadPath, []byte(fmt.Sprintf("%.2f 0.10 0.10 1/100 1\n", load)), 0o600); err != nil {
		return FixtureResult{}, err
	}

	if queueRows > 0 || queueDone {
		if err := insertQueueFixture(ctx, db, queueRows, queueDone, nowMS); err != nil {
			return FixtureResult{}, err
		}
	}
	if withTelemetry {
		snap := telemetry.NewMeasured("exec-a", nowMS, 8192, true, telMemMB, true, load, true, 2, true)
		if _, err := db.UpsertExecutorTelemetry(ctx, snap, nowMS-telAge.Milliseconds()); err != nil {
			return FixtureResult{}, err
		}
	}
	if stateTarget > 0 {
		if err := SaveState(ctx, db, State{Target: stateTarget}); err != nil {
			return FixtureResult{}, err
		}
	}
	if model429 {
		if err := db.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO events
				(event_id,occurred_at,received_at,source,level,kind,message,payload_json)
				VALUES(?,?,?,'bridge','warn','model_rate_limit','fixture 429', '{}')`,
				fmt.Sprintf("fixture-429-%d", idx+1), nowMS, nowMS)
			return err
		}); err != nil {
			return FixtureResult{}, err
		}
	}

	pol := DefaultPolicy()
	pol.Escape = escape
	if _, err := SavePolicy(ctx, db, pol); err != nil {
		return FixtureResult{}, err
	}
	col := &Collector{
		DB: db, Now: func() time.Time { return now },
		MeminfoPath: memPath, LoadavgPath: loadPath, DFPath: dir,
	}
	dec, _, _, err := RunTick(ctx, db, col)
	if err != nil {
		return FixtureResult{}, err
	}
	ok, wantText := want(dec)
	res := FixtureResult{
		Name: name, Passed: ok, Want: wantText,
		Got:    fmt.Sprintf("clamped=%d desired=%d reasons=%s", dec.Clamped, dec.Desired, strings.Join(dec.ReasonCodes, ",")),
		Reason: dec.ReasonCodes, Clamped: dec.Clamped, Desired: dec.Desired,
	}
	if !ok {
		res.Detail = dec.InputSummary
	}
	return res, nil
}

func insertQueueFixture(ctx context.Context, db *bridgedb.Store, queued int, done bool, nowMS int64) error {
	return db.WithTx(ctx, func(tx *sql.Tx) error {
		if done {
			_, err := tx.ExecContext(ctx, `INSERT INTO lane_queue
				(ticket_id,dispatch_id,priority,state,enqueued_at,updated_at)
				VALUES('fixture-done','fixture-done-dispatch',0,'completed',?,?)`, nowMS-1000, nowMS)
			return err
		}
		for i := 0; i < queued; i++ {
			id := fmt.Sprintf("fixture-%02d", i)
			prio := 0
			if i == 0 {
				prio = 1500 // one P0
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO lane_queue
				(ticket_id,dispatch_id,priority,state,enqueued_at,updated_at)
				VALUES(?,?,?,'queued',?,?)`, id, id+"-dispatch", prio, nowMS-int64(i)*1000, nowMS); err != nil {
				return err
			}
		}
		return nil
	})
}
