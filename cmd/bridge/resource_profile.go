package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/resprofile"
	"github.com/stickland1101/bridge/internal/sched"
)

// cmdResourceProfile is the Phase A observation-only resource profile surface.
//
//	bridge resource-profile sample      [-db PATH] [-root PID] [-- cmd args...]
//	bridge resource-profile materialize [-db PATH] [-policy FILE] [-min-samples N]
//	bridge resource-profile query       [-db PATH] [-agent A] [-lane L] [-censored any|true|false]
//	bridge resource-profile samples     [-db PATH] [-session S] [-agent A] [-lane L]
//
// It only reads /proc and samples/writes the new resource_* tables. No
// admission, dispatch or scheduling path consumes these rows yet.
func cmdResourceProfile(args []string) {
	if len(args) == 0 {
		resourceProfileUsage()
		os.Exit(2)
	}
	switch args[0] {
	case "sample", "collect":
		resourceProfileSample(args[1:])
	case "materialize", "recalc", "refresh":
		resourceProfileMaterialize(args[1:])
	case "query", "list", "profiles", "show":
		resourceProfileQuery(args[1:])
	case "samples":
		resourceProfileSamples(args[1:])
	case "help", "-h", "--help":
		resourceProfileUsage()
	default:
		fmt.Fprintf(os.Stderr, "bridge resource-profile: unknown subcommand %q\n", args[0])
		resourceProfileUsage()
		os.Exit(2)
	}
}

func resourceProfileUsage() {
	fmt.Fprint(os.Stderr, `用法:
  bridge resource-profile sample      [-db PATH] [-root PID] [-interval 200ms] [-duration 0s] [-session S] [-trace T] [-agent A] [-lane L] [-json] [-- cmd args...]
  bridge resource-profile materialize [-db PATH] [-policy FILE] [-min-samples N] [-json]
  bridge resource-profile query       [-db PATH] [-agent A] [-lane L] [-censored any|true|false] [-limit N] [-json]
  bridge resource-profile samples     [-db PATH] [-session S] [-agent A] [-lane L] [-since-ms N] [-limit N] [-json]

画像期 A：只观察写新表 resource_samples/resource_profiles，不接准入/调度。
没有 -- cmd 时采样 -root（默认当前进程）；有 cmd 时采样其进程树并在退出后聚合 wait4/rusage。
OOM/被截断样本写入 censored=1；物化可重算（每次由原始样本全量替换画像表）。
`)
}

func resourceProfileContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func openResourceProfileDB(path string, readOnly bool) (*bridgedb.Store, error) {
	if readOnly {
		if _, err := os.Stat(path); err != nil {
			return nil, err
		}
	}
	return bridgedb.Open(context.Background(), bridgedb.Options{
		Path: path, Role: "resource-profile-cli", ReadOnly: readOnly, NoRegister: true,
	})
}

func resourceProfileSample(args []string) {
	fs := flag.NewFlagSet("resource-profile sample", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "bridge.db 路径")
	root := fs.Int("root", 0, "进程树根 PID（无命令时默认当前进程）")
	interval := fs.Duration("interval", 200*time.Millisecond, "采样间隔")
	duration := fs.Duration("duration", 0, "采样时长；0 表示只采一次")
	session := fs.String("session", "", "会话/任务 id（不写命令/路径/token）")
	trace := fs.String("trace", "", "trace id")
	agent := fs.String("agent", "", "agent 类型（claude/pi/codex/...）")
	lane := fs.String("lane", "", "lane 类（build-go/test-go/audit/...）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)

	ctx, cancel := resourceProfileContext()
	defer cancel()
	opts := resprofile.CollectOptions{
		RootPID: *root, SessionID: strings.TrimSpace(*session), TraceID: strings.TrimSpace(*trace),
		Agent: strings.TrimSpace(*agent), Lane: strings.TrimSpace(*lane),
		Interval: *interval, Duration: *duration,
	}
	var (
		samples []bridgedb.ResourceSampleRecord
		runErr  error
	)
	if fs.NArg() > 0 {
		samples, runErr = resprofile.RunCommand(ctx, fs.Args(), opts)
	} else {
		if opts.RootPID == 0 {
			opts.RootPID = os.Getpid()
		}
		samples, runErr = resprofile.Collect(ctx, opts)
	}
	db, err := openResourceProfileDB(*dbPath, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile sample: open db: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	insertErr := db.InsertResourceSamples(ctx, samples)
	if insertErr != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile sample: %v\n", insertErr)
		os.Exit(1)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"ok": true, "path": *dbPath, "count": len(samples), "samples": samples,
			"command_error": errString(runErr),
		})
	} else {
		fmt.Printf("resource-profile: wrote %d sample(s) to %s\n", len(samples), *dbPath)
		for _, s := range samples {
			fmt.Printf("  at=%d root=%d agent=%s lane=%s rss=%dMB cpu=%dms procs=%d source=%s censored=%v reason=%s ok=%v\n",
				s.SampledAtMS, s.RootPID, s.Agent, s.Lane, s.RSSMB, s.CPUMs, s.ProcCount,
				s.SampleSource, s.Censored, s.CensorReason, s.OK)
		}
	}
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile sample: command: %v\n", runErr)
		os.Exit(1)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func resourceProfileMaterialize(args []string) {
	fs := flag.NewFlagSet("resource-profile materialize", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "bridge.db 路径")
	policyPath := fs.String("policy", sched.DefaultPath(), "sched policy 文件（缺失时用默认种子）")
	minN := fs.Int("min-samples", sched.RSSMinSamplesDefault, "每个画像键的最小样本数（0=默认）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)
	ctx, cancel := resourceProfileContext()
	defer cancel()
	policy, err := sched.LoadPolicy(*policyPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile materialize: policy: %v\n", err)
		os.Exit(1)
	}
	db, err := openResourceProfileDB(*dbPath, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile materialize: open db: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	res, err := resprofile.Materialize(ctx, db, policy, *minN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile materialize: %v\n", err)
		os.Exit(1)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "path": *dbPath, "result": res})
		return
	}
	fmt.Printf("resource-profile: materialized %d profile(s) from %d sample(s) min_samples=%d -> %s\n",
		len(res.Profiles), res.SampleCount, res.MinSamples, *dbPath)
	for _, p := range res.Profiles {
		fmt.Printf("  %s estimate=%dMB ref=%s source=%s censored=%v reason=%s n=%d/%d hash=%s\n",
			p.ProfileKey, p.EstimateMB, p.EstimateRef, p.SampleSource, p.Censored,
			p.CensorReason, p.AcceptedN, p.SampleN, p.ContentHash[:minInt(12, len(p.ContentHash))])
	}
}

func resourceProfileQuery(args []string) {
	fs := flag.NewFlagSet("resource-profile query", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "bridge.db 路径")
	agent := fs.String("agent", "", "按 agent 类过滤")
	lane := fs.String("lane", "", "按 lane 过滤")
	censored := fs.String("censored", "", "any|true|false（默认 any）")
	limit := fs.Int("limit", 0, "最多显示条数（0 不限）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)
	f := bridgedb.ResourceProfileFilter{Agent: strings.TrimSpace(*agent), Lane: strings.TrimSpace(*lane), Limit: *limit}
	switch strings.ToLower(strings.TrimSpace(*censored)) {
	case "", "any", "all":
	case "true", "1", "yes":
		v := true
		f.Censored = &v
	case "false", "0", "no":
		v := false
		f.Censored = &v
	default:
		fmt.Fprintf(os.Stderr, "bridge resource-profile query: invalid -censored %q\n", *censored)
		os.Exit(2)
	}
	db, err := openResourceProfileDB(*dbPath, true)
	if errors.Is(err, os.ErrNotExist) {
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "path": *dbPath, "profiles": []any{}, "status": "no_data"})
		} else {
			fmt.Printf("resource-profile: %s (no data)\n", *dbPath)
		}
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile query: open db: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	list, err := db.ListResourceProfiles(context.Background(), f)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile query: %v\n", err)
		os.Exit(1)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "path": *dbPath, "profiles": list})
		return
	}
	if len(list) == 0 {
		fmt.Printf("resource-profile: %s (no profiles)\n", *dbPath)
		return
	}
	fmt.Printf("%-12s %-14s %9s %-28s %-20s %8s %-18s %8s %8s %10s\n",
		"AGENT", "LANE", "EST_MB", "ESTIMATE_REF", "SAMPLE_SOURCE", "CENSORED", "CENSOR_REASON", "N/ACC", "P90_MB", "CPU_MS")
	for _, p := range list {
		fmt.Printf("%-12s %-14s %9d %-28s %-20s %8v %-18s %4d/%-3d %8d %10d\n",
			p.Agent, laneDisplay(p.Lane), p.EstimateMB, p.EstimateRef, p.SampleSource,
			p.Censored, p.CensorReason, p.AcceptedN, p.SampleN, p.P90MB, p.CPUMs)
	}
}

func resourceProfileSamples(args []string) {
	fs := flag.NewFlagSet("resource-profile samples", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "bridge.db 路径")
	session := fs.String("session", "", "按 session id 过滤")
	agent := fs.String("agent", "", "按 agent 过滤")
	lane := fs.String("lane", "", "按 lane 过滤")
	since := fs.Int64("since-ms", 0, "只显示 sampled_at_ms >= 该值")
	limit := fs.Int("limit", 100, "最多显示条数（0 不限）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)
	db, err := openResourceProfileDB(*dbPath, true)
	if errors.Is(err, os.ErrNotExist) {
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "path": *dbPath, "samples": []any{}, "status": "no_data"})
		} else {
			fmt.Printf("resource-profile: %s (no data)\n", *dbPath)
		}
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile samples: open db: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	list, err := db.ListResourceSamples(context.Background(), bridgedb.ResourceSampleFilter{
		SessionID: strings.TrimSpace(*session), Agent: strings.TrimSpace(*agent),
		Lane: strings.TrimSpace(*lane), SinceMS: *since, Limit: *limit,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge resource-profile samples: %v\n", err)
		os.Exit(1)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "path": *dbPath, "samples": list})
		return
	}
	fmt.Printf("%-8s %-12s %-14s %10s %8s %8s %6s %-20s %8s %-18s %8s\n",
		"SAMPLE", "AGENT", "LANE", "AT_MS", "RSS_MB", "CPU_MS", "PROCS", "SOURCE", "CENSORED", "REASON", "OK")
	for _, s := range list {
		fmt.Printf("%-8d %-12s %-14s %10d %8d %8d %6d %-20s %8v %-18s %8v\n",
			s.SampleID, s.Agent, laneDisplay(s.Lane), s.SampledAtMS, s.RSSMB, s.CPUMs,
			s.ProcCount, s.SampleSource, s.Censored, s.CensorReason, s.OK)
	}
}

func laneDisplay(lane string) string {
	if lane == "" {
		return "-"
	}
	return lane
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
