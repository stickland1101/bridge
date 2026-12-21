package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dynconc"
)

// cmdDynconc is the shadow dynamic-concurrency controller surface.
//
//	bridge dynconc tick    [-db PATH] [-plan FILE] [-ledger FILE] [-keeper-ready FILE] [-lane-queue DB] [-json]
//	bridge dynconc status  [-db PATH] [-limit N] [-json]
//	bridge dynconc policy  [-db PATH] [-policy-json JSON] [-set k=v]... [-escape] [-show] [-json]
//	bridge dynconc serve   [-db PATH] [-interval 30s] [-once] [paths...]
//	bridge dynconc demo    [-dir DIR] [-json]
//
// Every mode is observation-only: it never dispatches, grants or kills a lane.
func cmdDynconc(args []string) {
	if len(args) == 0 {
		dynconcUsage()
		os.Exit(2)
	}
	switch args[0] {
	case "tick":
		dynconcTick(args[1:])
	case "status":
		dynconcStatus(args[1:])
	case "policy":
		dynconcPolicy(args[1:])
	case "serve":
		dynconcServe(args[1:])
	case "demo":
		dynconcDemo(args[1:])
	case "help", "-h", "--help":
		dynconcUsage()
	default:
		fmt.Fprintf(os.Stderr, "bridge dynconc: unknown subcommand %q\n", args[0])
		dynconcUsage()
		os.Exit(2)
	}
}

func dynconcUsage() {
	fmt.Fprint(os.Stderr, `用法:
  bridge dynconc tick    [-db PATH] [-plan FILE] [-ledger FILE] [-keeper-ready FILE] [-lane-queue DB] [-json]
  bridge dynconc status  [-db PATH] [-limit N] [-json]
  bridge dynconc policy  [-db PATH] [-policy-json JSON] [-set k=v]... [-escape] [-show] [-json]
  bridge dynconc serve   [-db PATH] [-interval 30s] [-once] [paths...]
  bridge dynconc demo    [-dir DIR] [-json]

shadow 模式：只记录 desired/clamped 与理由码，不派发、不杀 lane、不改队列槽位。
基线 13；hard_max/user_max=0 表示不限，正数才是显式实测硬限。
8 是低水位告警，不是地板；繁重且资源有余量时可以超过 13、18。
`)
}

type dynconcFlags struct {
	db       string
	plan     string
	ledger   string
	keeper   string
	laneq    string
	jsonOut  bool
	interval time.Duration
	once     bool
	limit    int
	policyJS string
	dir      string
	escape   bool
	show     bool

	sets stringList
}

func newDynconcFlags(name string) (*flag.FlagSet, *dynconcFlags) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	f := &dynconcFlags{}
	fs.StringVar(&f.db, "db", bridgedb.DefaultPath(), "bridge.db 路径")
	fs.StringVar(&f.plan, "plan", "", "PLAN 文件（JSON/JSONL，过渡期备选需求源）")
	fs.StringVar(&f.ledger, "ledger", "", "派发账本 JSONL（过渡期备选需求源）")
	fs.StringVar(&f.keeper, "keeper-ready", "", "keeper ready list 文件")
	fs.StringVar(&f.laneq, "lane-queue", "", "legacy lane-queue.db 路径")
	fs.BoolVar(&f.jsonOut, "json", false, "输出 JSON")
	fs.IntVar(&f.limit, "limit", 20, "status 显示的 tick 数")
	fs.DurationVar(&f.interval, "interval", 30*time.Second, "serve 采样间隔")
	fs.BoolVar(&f.once, "once", false, "serve 只跑一个 tick")
	fs.StringVar(&f.policyJS, "policy-json", "", "整份 policy JSON")
	fs.StringVar(&f.dir, "dir", "", "demo 输出目录（默认临时目录）")
	fs.BoolVar(&f.escape, "escape", false, "逃生开关：恒回 13")
	fs.BoolVar(&f.show, "show", false, "只显示 policy，不写")
	fs.Var(&f.sets, "set", "点号 key=value（可重复）")
	return fs, f
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func dynconcOpen(path string, readOnly bool) (*bridgedb.Store, error) {
	if readOnly {
		if _, err := os.Stat(path); err != nil {
			return nil, err
		}
	}
	ctx := context.Background()
	return bridgedb.Open(ctx, bridgedb.Options{
		Path: path, ReadOnly: readOnly, Role: "dynconc-cli",
		WriterLockTimeout: 5 * time.Second,
	})
}

func dynconcCollector(db *bridgedb.Store, f *dynconcFlags) *dynconc.Collector {
	return &dynconc.Collector{
		DB: db, PlanPath: f.plan, LedgerPath: f.ledger,
		KeeperReadyPath: f.keeper, LaneQueuePath: f.laneq,
	}
}

func dynconcTick(args []string) {
	fs, f := newDynconcFlags("dynconc tick")
	_ = fs.Parse(args)
	db, err := dynconcOpen(f.db, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc tick: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	dec, obs, pol, err := dynconc.RunTick(context.Background(), db, dynconcCollector(db, f))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc tick: %v\n", err)
		os.Exit(1)
	}
	if f.jsonOut {
		writeJSON(os.Stdout, map[string]any{"policy": pol, "observation": obs, "decision": dec})
		return
	}
	printDynconcDecision(dec, obs, pol)
}

func dynconcStatus(args []string) {
	fs, f := newDynconcFlags("dynconc status")
	_ = fs.Parse(args)
	db, err := dynconcOpen(f.db, true)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if f.jsonOut {
				writeJSON(os.Stdout, map[string]any{"status": "no_data", "path": f.db})
			} else {
				fmt.Printf("dynconc: %s\nNo Data\n", f.db)
			}
			return
		}
		fmt.Fprintf(os.Stderr, "bridge dynconc status: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	if h := db.Health(context.Background()); h.Status != "ok" || h.SchemaVersion < bridgedb.CurrentSchemaVersion {
		if f.jsonOut {
			writeJSON(os.Stdout, map[string]any{"status": "no_data", "path": f.db, "schema": h.SchemaVersion})
		} else {
			fmt.Printf("dynconc: %s\nNo Data (schema v%d, need v%d)\n", f.db, h.SchemaVersion, bridgedb.CurrentSchemaVersion)
		}
		return
	}
	pol, err := dynconc.LoadPolicy(context.Background(), db)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc status: %v\n", err)
		os.Exit(1)
	}
	st, err := dynconc.LoadState(context.Background(), db)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc status: %v\n", err)
		os.Exit(1)
	}
	ticks, err := db.ListDynconcTicks(context.Background(), f.limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc status: %v\n", err)
		os.Exit(1)
	}
	if f.jsonOut {
		writeJSON(os.Stdout, map[string]any{"path": f.db, "policy": pol, "state": st, "ticks": ticks})
		return
	}
	capText := "unlimited"
	if pol.HasUpper() {
		capText = fmt.Sprint(pol.Upper())
	}
	fmt.Printf("dynconc: %s\npolicy revision=%d baseline=%d watermark=%d cap=%s escape=%v shadow=%v queue_truth=%s\n",
		f.db, pol.Revision, pol.Baseline, pol.Watermark(), capText, pol.Escape, pol.Shadow, pol.QueueTruth)
	fmt.Printf("state target=%d breaker=%s level=%d until=%s\n", st.Target, st.Breaker.State,
		st.Breaker.Level, dynconcFmtMS(st.Breaker.UntilMS))
	if len(ticks) == 0 {
		fmt.Println("ticks: none")
		return
	}
	for _, tick := range ticks {
		fmt.Printf("  %s at=%s old=%d desired=%d clamped=%d reasons=%s\n",
			tick.TickID, dynconcFmtMS(tick.AtMS), tick.OldTarget, tick.Desired, tick.Clamped, tick.ReasonCodes)
	}
}

func dynconcPolicy(args []string) {
	fs, f := newDynconcFlags("dynconc policy")
	_ = fs.Parse(args)
	db, err := dynconcOpen(f.db, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc policy: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	if h := db.Health(context.Background()); h.Status != "ok" || h.SchemaVersion < bridgedb.CurrentSchemaVersion {
		if f.jsonOut {
			writeJSON(os.Stdout, map[string]any{"status": "no_data", "path": f.db, "schema": h.SchemaVersion})
		} else {
			fmt.Printf("dynconc: %s\nNo Data (schema v%d, need v%d)\n", f.db, h.SchemaVersion, bridgedb.CurrentSchemaVersion)
		}
		return
	}
	pol, err := dynconc.LoadPolicy(context.Background(), db)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc policy: %v\n", err)
		os.Exit(1)
	}
	if f.policyJS != "" {
		pol, err = dynconc.ParsePolicyJSON([]byte(f.policyJS))
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge dynconc policy: %v\n", err)
			os.Exit(1)
		}
	}
	if len(f.sets) > 0 {
		pol, err = pol.ApplySettings(f.sets)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge dynconc policy: %v\n", err)
			os.Exit(1)
		}
	}
	if f.escape {
		pol.Escape = true
	}
	if f.show {
		if f.jsonOut {
			writeJSON(os.Stdout, pol)
		} else {
			raw, _ := json.MarshalIndent(pol, "", "  ")
			fmt.Println(string(raw))
		}
		return
	}
	pol, err = dynconc.SavePolicy(context.Background(), db, pol)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc policy: %v\n", err)
		os.Exit(1)
	}
	if f.jsonOut {
		writeJSON(os.Stdout, pol)
		return
	}
	capText := "unlimited"
	if pol.HasUpper() {
		capText = fmt.Sprint(pol.Upper())
	}
	fmt.Printf("dynconc policy saved revision=%d baseline=%d watermark=%d cap=%s escape=%v shadow=%v\n",
		pol.Revision, pol.Baseline, pol.Watermark(), capText, pol.Escape, pol.Shadow)
}

func dynconcServe(args []string) {
	fs, f := newDynconcFlags("dynconc serve")
	_ = fs.Parse(args)
	db, err := dynconcOpen(f.db, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc serve: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	col := dynconcCollector(db, f)
	for {
		dec, obs, pol, err := dynconc.RunTick(ctx, db, col)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge dynconc serve: %v\n", err)
			if f.once {
				os.Exit(1)
			}
		} else if f.jsonOut {
			writeJSON(os.Stdout, map[string]any{"policy": pol, "observation": obs, "decision": dec})
		} else {
			fmt.Printf("%s shadow old=%d desired=%d clamped=%d reasons=%s\n",
				time.UnixMilli(dec.AtMS).Format(time.RFC3339), dec.OldTarget, dec.Desired,
				dec.Clamped, strings.Join(dec.ReasonCodes, ","))
		}
		if f.once {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(f.interval):
		}
	}
}

func dynconcDemo(args []string) {
	fs, f := newDynconcFlags("dynconc demo")
	_ = fs.Parse(args)
	dir := f.dir
	if dir == "" {
		tmp, err := os.MkdirTemp("", "dynconc-demo-*")
		if err != nil {
			fmt.Fprintf(os.Stderr, "bridge dynconc demo: %v\n", err)
			os.Exit(1)
		}
		defer os.RemoveAll(tmp)
		dir = tmp
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc demo: %v\n", err)
		os.Exit(1)
	}
	results, err := dynconc.RunFixtures(context.Background(), dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge dynconc demo: %v\n", err)
		os.Exit(1)
	}
	fail := 0
	for _, r := range results {
		status := "PASS"
		if !r.Passed {
			status = "FAIL"
			fail++
		}
		if f.jsonOut {
			continue
		}
		fmt.Printf("%s %-28s want=%s got=%s\n", status, r.Name, r.Want, r.Got)
		if r.Detail != "" {
			fmt.Printf("     detail: %s\n", r.Detail)
		}
	}
	if f.jsonOut {
		writeJSON(os.Stdout, results)
	}
	if fail > 0 {
		if !f.jsonOut {
			fmt.Printf("dynconc demo: %d fixture(s) failed\n", fail)
		}
		os.Exit(1)
	}
	if !f.jsonOut {
		fmt.Printf("dynconc demo: %d fixtures passed\n", len(results))
	}
}

func printDynconcDecision(dec dynconc.Decision, obs dynconc.Observation, pol dynconc.Policy) {
	fmt.Printf("tick %s mode=%s old=%d desired=%d clamped=%d action=%s applied=%v\n",
		dec.TickID, dec.Mode, dec.OldTarget, dec.Desired, dec.Clamped, dec.Action, dec.Applied)
	fmt.Printf("  reasons: %s\n", strings.Join(dec.ReasonCodes, ","))
	fmt.Printf("  supply:  status=%s known=%v headroom=%v executors=%d\n", obs.Supply.Status, obs.Supply.Known, obs.Supply.HeadroomKnown, len(obs.Supply.Executors))
	fmt.Printf("  demand:  %s\n", obs.Demand.String())
	fmt.Printf("  inflight live=%s spawn=%s 429=%s\n", dynconcFmtPtrInt(obs.Inflight.Live),
		dynconcFmtPtrFloat(obs.Inflight.SpawnSuccessRate), dynconcFmtPtrInt(obs.Inflight.Model429))
	fmt.Printf("  control: mem_avail=%sMB load=%s df=%s\n", dynconcFmtPtrInt64(obs.Control.MemAvailableMB),
		dynconcFmtPtrFloat(obs.Control.Load1), dynconcFmtPtrInt64(obs.Control.DFFreeBytes))
	capText := "unlimited"
	if pol.HasUpper() {
		capText = fmt.Sprint(pol.Upper())
	}
	fmt.Printf("  pools:   lane=%d backtest=%d canary_reserved=%d (clamped=%d, watermark=%d, cap=%s)\n",
		dec.LaneSlots, dec.BacktestSlots, dec.CanaryReserved, dec.Clamped, pol.Watermark(), capText)
}

func dynconcFmtPtrInt(v *int) string {
	if v == nil {
		return "UNKNOWN"
	}
	return fmt.Sprint(*v)
}

func dynconcFmtPtrInt64(v *int64) string {
	if v == nil {
		return "UNKNOWN"
	}
	return fmt.Sprint(*v)
}

func dynconcFmtPtrFloat(v *float64) string {
	if v == nil {
		return "UNKNOWN"
	}
	return fmt.Sprintf("%.2f", *v)
}

func dynconcFmtMS(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return time.UnixMilli(ms).Format(time.RFC3339)
}
