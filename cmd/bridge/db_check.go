package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// db_check.go is the check-tracking CLI slice. It reuses the unified DB
// (bridgedb.Open/WithTx) and adds no second executor: ingest only records
// results that some external check already produced.

func isCheckSubcommand(sub string) bool {
	switch sub {
	case "check-ingest", "check-last", "check-reds", "check-deadman",
		"check-expected-set", "check-expected-list", "check-flaky", "check-stats":
		return true
	}
	return false
}

func cmdDBCheck(sub string, args []string) {
	switch sub {
	case "check-ingest":
		dbCheckIngest(args)
	case "check-last":
		dbCheckLast(args)
	case "check-reds":
		dbCheckReds(args)
	case "check-deadman":
		dbCheckDeadman(args)
	case "check-expected-set":
		dbCheckExpectedSet(args)
	case "check-expected-list":
		dbCheckExpectedList(args)
	case "check-flaky":
		dbCheckFlaky(args)
	case "check-stats":
		dbCheckStats(args)
	}
}

func checkErr(cmd string, err error, jsonOut bool) {
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": false, "command": cmd, "error": err.Error()})
	} else {
		fmt.Fprintf(os.Stderr, "bridge db %s: %v\n", cmd, err)
	}
	if errors.Is(err, bridgedb.ErrInvalid) || errors.Is(err, bridgedb.ErrConflict) || errors.Is(err, bridgedb.ErrNotFound) {
		os.Exit(2)
	}
	os.Exit(1)
}

// openCheckReadOnly opens an existing DB without creating it. A missing DB is
// an explicit empty state (nil store), and an unmigrated old DB is an error so
// absence is never mistaken for green.
func openCheckReadOnly(ctx context.Context, dbPath string) (*bridgedb.Store, error) {
	st, err := os.Stat(dbPath)
	if errors.Is(err, os.ErrNotExist) || (err == nil && st.Size() == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: dbPath, Role: "db-cli", ReadOnly: true, NoRegister: true,
	})
	if err != nil {
		return nil, err
	}
	if h := store.Health(ctx); h.SchemaVersion < bridgedb.CurrentSchemaVersion {
		_ = store.Close()
		return nil, fmt.Errorf("check tracking schema not migrated: db v%d < binary v%d; run bridge db migrate",
			h.SchemaVersion, bridgedb.CurrentSchemaVersion)
	}
	return store, nil
}

func dbCheckIngest(args []string) {
	fs := flag.NewFlagSet("check-ingest", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	format := fs.String("format", bridgedb.CheckFormatAuto, "输入格式 auto|go-test-json|junit|unified")
	file := fs.String("file", "", "输入文件（- 表示 stdin）")
	repo := fs.String("repo", "", "仓库名（Go/JUnit 必填；unified 可内嵌）")
	head := fs.String("head", "", "commit/head（Go/JUnit 必填；unified 可内嵌）")
	suite := fs.String("suite", "", "套件名（必填或内嵌）")
	trigger := fs.String("trigger", "", "触发源 lane|merge|deploy|nightly|weekly")
	lane := fs.String("lane", "", "lane id（trigger=lane 时记录）")
	runID := fs.String("run-id", "", "显式 run id（缺省按 repo/head/suite/trigger/lane/start 派生）")
	module := fs.String("module", "", "case 未带模块时的默认模块")
	sourceRef := fs.String("source-ref", "", "原文指针（默认 file:<abs path>，只存指针不存原文）")
	startedAt := fs.Int64("started-at-ms", 0, "输入无时间戳时的起始 epoch ms")
	durationMS := fs.Int64("duration-ms", 0, "覆盖时长 ms")
	lockTimeout := fs.Duration("lock-timeout", 10*time.Second, "写者锁等待上限（并发 ingest）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	if fs.NArg() != 0 {
		checkErr("check-ingest", fmt.Errorf("%w: 不接受位置参数", bridgedb.ErrInvalid), *jsonOut)
	}
	if *file == "" {
		checkErr("check-ingest", fmt.Errorf("%w: 需要 -file PATH", bridgedb.ErrInvalid), *jsonOut)
	}
	var (
		raw []byte
		err error
	)
	if *file == "-" {
		raw, err = io.ReadAll(io.LimitReader(os.Stdin, bridgedb.MaxCheckInputBytes+1))
	} else {
		raw, err = os.ReadFile(*file)
	}
	if err != nil {
		checkErr("check-ingest", err, *jsonOut)
	}
	src := *sourceRef
	if src == "" && *file != "-" {
		if abs, aerr := filepath.Abs(*file); aerr == nil {
			src = "file:" + abs
		} else {
			src = "file:" + *file
		}
	}
	if src == "" {
		src = "stdin"
	}
	in, err := bridgedb.ParseCheckInput(*format, raw, bridgedb.CheckIngestOptions{
		Repo: *repo, Head: *head, Suite: *suite, Trigger: *trigger, LaneID: *lane,
		RunID: *runID, StartedAtMS: *startedAt, DurationMS: *durationMS,
		SourceRef: src, DefaultModule: *module,
	})
	if err != nil {
		checkErr("check-ingest", err, *jsonOut)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: *dbPath, Role: "db-cli", WriterLockTimeout: *lockTimeout,
	})
	if err != nil {
		checkErr("check-ingest", err, *jsonOut)
	}
	defer store.Close()
	run, ingested, err := store.IngestCheckRun(ctx, in)
	if err != nil {
		checkErr("check-ingest", err, *jsonOut)
	}
	if *jsonOut {
		writeJSON(os.Stdout, struct {
			OK       bool `json:"ok"`
			Ingested bool `json:"ingested"`
			bridgedb.CheckRun
			Cases int `json:"cases"`
		}{OK: true, Ingested: ingested, CheckRun: run, Cases: len(in.Cases)})
		return
	}
	verb := "recorded"
	if !ingested {
		verb = "unchanged"
	}
	fmt.Printf("%s check run %s conclusion=%s cases=%d\n", verb, run.RunID, run.Conclusion, len(in.Cases))
}

func dbCheckLast(args []string) {
	fs := flag.NewFlagSet("check-last", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	module := fs.String("module", "", "模块/包名（精确匹配）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := openCheckReadOnly(ctx, *dbPath)
	if err != nil {
		checkErr("check-last", err, *jsonOut)
	}
	res := bridgedb.CheckLastResult{Module: *module}
	if store != nil {
		defer store.Close()
		res, err = store.LastCheckForModule(ctx, *module)
		if err != nil {
			checkErr("check-last", err, *jsonOut)
		}
	}
	if *jsonOut {
		writeJSON(os.Stdout, struct {
			OK bool `json:"ok"`
			bridgedb.CheckLastResult
		}{OK: true, CheckLastResult: res})
		return
	}
	if !res.Found {
		fmt.Printf("NO DATA module=%s\n", res.Module)
		return
	}
	fmt.Printf("%s %s module=%s run=%s suite=%s case=%s attempt=%d\n",
		time.UnixMilli(res.StartedAtMS).UTC().Format(time.RFC3339), res.Conclusion,
		res.Module, res.RunID, res.Suite, res.CaseName, res.Attempt)
}

func dbCheckReds(args []string) {
	fs := flag.NewFlagSet("check-reds", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	module := fs.String("module", "", "模块/包名（精确匹配）")
	last := fs.Int("last", 10, "最近 N 次 run（1..200）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := openCheckReadOnly(ctx, *dbPath)
	if err != nil {
		checkErr("check-reds", err, *jsonOut)
	}
	res := bridgedb.CheckRedWindow{Module: *module, Last: *last, Items: []bridgedb.CheckRedItem{}}
	if store != nil {
		defer store.Close()
		res, err = store.CheckReds(ctx, *module, *last)
		if err != nil {
			checkErr("check-reds", err, *jsonOut)
		}
	}
	if *jsonOut {
		writeJSON(os.Stdout, struct {
			OK bool `json:"ok"`
			bridgedb.CheckRedWindow
		}{OK: true, CheckRedWindow: res})
		return
	}
	fmt.Printf("module=%s last=%d runs_in_window=%d reds=%d\n", res.Module, res.Last, res.RunsInWindow, res.Reds)
	for _, it := range res.Items {
		mark := "green"
		if it.Red {
			mark = "RED"
		}
		fmt.Printf("  %s %s %s\n", time.UnixMilli(it.StartedAtMS).UTC().Format(time.RFC3339), mark, it.RunID)
	}
}

func dbCheckDeadman(args []string) {
	fs := flag.NewFlagSet("check-deadman", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	nowMS := fs.Int64("now-ms", 0, "评估时刻 epoch ms（0=now）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := openCheckReadOnly(ctx, *dbPath)
	if err != nil {
		checkErr("check-deadman", err, *jsonOut)
	}
	now := *nowMS
	if now <= 0 {
		now = time.Now().UTC().UnixMilli()
	}
	items := []bridgedb.CheckDeadmanItem{}
	if store != nil {
		defer store.Close()
		items, err = store.EvaluateDeadman(ctx, now)
		if err != nil {
			checkErr("check-deadman", err, *jsonOut)
		}
	}
	overdue := 0
	for _, it := range items {
		if it.Overdue {
			overdue++
		}
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "now_ms": now, "overdue": overdue, "items": items})
	} else {
		for _, it := range items {
			state := "FRESH"
			if it.Overdue {
				state = "OVERDUE"
			}
			fmt.Printf("%s %s reason=%s last_seen=%d due=%d interval=%d grace=%d\n",
				state, it.Name, it.Reason, it.LastSeenAtMS, it.DueAtMS, it.ExpectedIntervalMS, it.GraceMS)
		}
		fmt.Printf("overdue=%d total=%d\n", overdue, len(items))
	}
	if overdue > 0 {
		if store != nil {
			_ = store.Close()
		}
		os.Exit(1)
	}
}

func dbCheckExpectedSet(args []string) {
	fs := flag.NewFlagSet("check-expected-set", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	name := fs.String("name", "", "期望项名称（与 check run 的 suite 同名时自动推进）")
	every := fs.Duration("every", 0, "期望周期，如 1h")
	grace := fs.Duration("grace", 0, "宽限，如 5m")
	enabled := fs.Bool("enabled", true, "是否启用")
	lastRun := fs.String("last-run", "", "把上次行指向已 ingest 的 run id")
	lockTimeout := fs.Duration("lock-timeout", 10*time.Second, "写者锁等待上限")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	if *name == "" || *every <= 0 || *grace < 0 {
		checkErr("check-expected-set", fmt.Errorf("%w: -name/-every 必填且 -grace>=0", bridgedb.ErrInvalid), *jsonOut)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: *dbPath, Role: "db-cli", WriterLockTimeout: *lockTimeout})
	if err != nil {
		checkErr("check-expected-set", err, *jsonOut)
	}
	defer store.Close()
	exp, err := store.SetExpectedRun(ctx, bridgedb.ExpectedRunInput{
		Name: *name, ExpectedIntervalMS: int64(*every / time.Millisecond),
		GraceMS: int64(*grace / time.Millisecond), Enabled: *enabled, LastRunID: *lastRun,
	})
	if err != nil {
		checkErr("check-expected-set", err, *jsonOut)
	}
	if *jsonOut {
		writeJSON(os.Stdout, struct {
			OK bool `json:"ok"`
			bridgedb.CheckExpectedRun
		}{OK: true, CheckExpectedRun: exp})
		return
	}
	fmt.Printf("expected %s every=%s grace=%s enabled=%t last_run=%s last_seen=%d\n",
		exp.Name, time.Duration(exp.ExpectedIntervalMS)*time.Millisecond,
		time.Duration(exp.GraceMS)*time.Millisecond, exp.Enabled, exp.LastRunID, exp.LastSeenAtMS)
}

func dbCheckExpectedList(args []string) {
	fs := flag.NewFlagSet("check-expected-list", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := openCheckReadOnly(ctx, *dbPath)
	if err != nil {
		checkErr("check-expected-list", err, *jsonOut)
	}
	items := []bridgedb.CheckExpectedRun{}
	if store != nil {
		defer store.Close()
		items, err = store.ListExpectedRuns(ctx)
		if err != nil {
			checkErr("check-expected-list", err, *jsonOut)
		}
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "items": items})
		return
	}
	for _, it := range items {
		fmt.Printf("%s every=%s grace=%s enabled=%t last_run=%s last_seen=%d\n",
			it.Name, time.Duration(it.ExpectedIntervalMS)*time.Millisecond,
			time.Duration(it.GraceMS)*time.Millisecond, it.Enabled, it.LastRunID, it.LastSeenAtMS)
	}
}

func dbCheckFlaky(args []string) {
	fs := flag.NewFlagSet("check-flaky", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	limit := fs.Int("limit", 20, "最多分组数（1..200）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := openCheckReadOnly(ctx, *dbPath)
	if err != nil {
		checkErr("check-flaky", err, *jsonOut)
	}
	items := []bridgedb.CheckFlakyItem{}
	if store != nil {
		defer store.Close()
		items, err = store.FlakyCheckCandidates(ctx, *limit)
		if err != nil {
			checkErr("check-flaky", err, *jsonOut)
		}
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "items": items})
		return
	}
	for _, it := range items {
		fmt.Printf("FLAKY-CANDIDATE repo=%s head=%s suite=%s conclusions=%v runs=%d\n",
			it.Repo, it.Head, it.Suite, it.Conclusions, len(it.RunIDs))
	}
}

func dbCheckStats(args []string) {
	fs := flag.NewFlagSet("check-stats", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := openCheckReadOnly(ctx, *dbPath)
	if err != nil {
		checkErr("check-stats", err, *jsonOut)
	}
	stats := bridgedb.CheckStats{Conclusions: map[string]int{}}
	if store != nil {
		defer store.Close()
		stats, err = store.CheckStats(ctx)
		if err != nil {
			checkErr("check-stats", err, *jsonOut)
		}
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"ok": true, "runs": stats.Runs, "cases": stats.Cases,
			"expected": stats.Expected, "conclusions": stats.Conclusions,
		})
		return
	}
	fmt.Printf("runs=%d cases=%d expected=%d conclusions=%v\n", stats.Runs, stats.Cases, stats.Expected, stats.Conclusions)
}
