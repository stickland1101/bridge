package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/sched"
)

// cmdSchedIBXShadow is the observation entry for the InstaBox scheduler
// shadow experiment. Every row it writes is applied=false; no dispatch path
// reads the ledger. The experiment exits at 2026-12-25T18:00:00Z with exactly
// one binary conclusion (KEEP/DROP).
func cmdSchedIBXShadow(args []string) {
	const usage = `用法: bridge sched ibx-shadow register|record|status|exit [flags]

  register -backend NAME [-source S] [-runtime-kind K] [-lease-id ID] [-at RFC3339]
  record   -backend NAME [-sessions N] [-max-sessions N] [-cpu N] [-mem-total MB]
           [-mem-avail MB] [-load1 N] [-lease-remaining S] [-decision TEXT] [-at RFC3339]
  status
  exit     [-now RFC3339]   # exit is binary only at/after 2026-12-25T18:00:00Z

公共 flag: -db PATH（默认统一 DB）、-json。所有写行 applied=false。`
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("sched ibx-shadow "+sub, flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	backend := fs.String("backend", "", "backend 名（候选身份 instabox/<backend>）")
	source := fs.String("source", sched.IBXProvider, "候选 source（默认 instabox）")
	runtimeKind := fs.String("runtime-kind", sched.IBXProvider, "runtime kind（默认 instabox）")
	leaseID := fs.String("lease-id", "", "租约 id（只作关联，不是凭据）")
	atText := fs.String("at", "", "采样/登记时间 RFC3339（默认 now；验证用）")
	nowText := fs.String("now", "", "exit 评估时间 RFC3339（默认 now；仅用于验证退出边界）")
	sessions := fs.Int("sessions", 0, "当前会话数")
	maxSessions := fs.Int("max-sessions", 0, "最大会话数")
	cpu := fs.Float64("cpu", 0, "CPU 核数")
	memTotal := fs.Int64("mem-total", 0, "内存总量 MB")
	memAvail := fs.Int64("mem-avail", 0, "可用内存 MB")
	load1 := fs.Float64("load1", 0, "load1")
	leaseRemaining := fs.Int64("lease-remaining", -1, "租约剩余秒（-1=UNKNOWN）")
	decision := fs.String("decision", "shadow_observe", "采样标签（只用于复盘）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	flags, rest := splitFlags(args[1:], "json")
	fs.Parse(flags)
	if len(rest) != 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	switch sub {
	case "register", "record", "status", "exit":
	default:
		fmt.Fprintf(os.Stderr, "未知 sched ibx-shadow 子命令: %s\n%s\n", sub, usage)
		os.Exit(2)
	}

	now := time.Now().UTC()
	if strings.TrimSpace(*atText) != "" {
		parsed, err := time.Parse(time.RFC3339, *atText)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sched ibx-shadow %s: -at: %v\n", sub, err)
			os.Exit(2)
		}
		now = parsed.UTC()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: *dbPath, Role: "sched-ibx-shadow"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "sched ibx-shadow %s: open %s: %v\n", sub, *dbPath, err)
		os.Exit(1)
	}
	defer store.Close()

	switch sub {
	case "register":
		if strings.TrimSpace(*backend) == "" {
			fmt.Fprintln(os.Stderr, "sched ibx-shadow register: -backend is required")
			os.Exit(2)
		}
		cand := sched.NewIBXCandidate(*backend, *source, *runtimeKind, *leaseID)
		if err := cand.Validate(); err != nil {
			fmt.Fprintf(os.Stderr, "sched ibx-shadow register: %v\n", err)
			os.Exit(2)
		}
		inserted, err := store.RegisterIBXShadowCandidate(ctx, bridgedb.IBXShadowCandidate{
			CandidateID: cand.CandidateID, Provider: cand.Provider, Backend: cand.Backend,
			Source: cand.Source, RuntimeKind: cand.RuntimeKind, LeaseID: cand.LeaseID,
			CredRef: cand.CredRef, RegisteredAtMS: now.UnixMilli(), ExitAtMS: sched.IBXExitAt().UnixMilli(),
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "sched ibx-shadow register: %v\n", err)
			os.Exit(1)
		}
		state := "exists"
		if inserted {
			state = "registered"
		}
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{
				"ok": true, "state": state, "candidate_id": cand.CandidateID,
				"exit_at": sched.IBXExitAt().Format(time.RFC3339), "applied": false,
			})
			return
		}
		fmt.Printf("%s: %s exit_at=%s applied=false cred_ref=%s\n",
			state, cand.CandidateID, sched.IBXExitAt().Format(time.RFC3339), cand.CredRef)
	case "record":
		if strings.TrimSpace(*backend) == "" {
			fmt.Fprintln(os.Stderr, "sched ibx-shadow record: -backend is required")
			os.Exit(2)
		}
		cand := sched.NewIBXCandidate(*backend, *source, *runtimeKind, *leaseID)
		usage := sched.IBXUsage{
			CandidateID: cand.CandidateID, ObservedAt: now,
			Sessions: *sessions, MaxSessions: *maxSessions, CPUCores: *cpu,
			MemTotalMB: *memTotal, MemAvailMB: *memAvail, Load1: *load1,
			LeaseRemainingS: *leaseRemaining, Decision: *decision,
		}
		if err := usage.Validate(); err != nil {
			fmt.Fprintf(os.Stderr, "sched ibx-shadow record: %v\n", err)
			os.Exit(2)
		}
		if err := store.RecordIBXShadowUsage(ctx, bridgedb.IBXShadowUsage{
			CandidateID: usage.CandidateID, ObservedAtMS: usage.ObservedAt.UnixMilli(),
			Sessions: usage.Sessions, MaxSessions: usage.MaxSessions, CPUCores: usage.CPUCores,
			MemTotalMB: usage.MemTotalMB, MemAvailMB: usage.MemAvailMB, Load1: usage.Load1,
			LeaseRemainingS: usage.LeaseRemainingS, Decision: usage.Decision,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "sched ibx-shadow record: %v\n", err)
			os.Exit(1)
		}
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{
				"ok": true, "candidate_id": usage.CandidateID,
				"observed_at": usage.ObservedAt.Format(time.RFC3339), "applied": false,
			})
			return
		}
		fmt.Printf("recorded: %s at=%s sessions=%d applied=false\n",
			usage.CandidateID, usage.ObservedAt.Format(time.RFC3339), usage.Sessions)
	case "status":
		cands, err := store.ListIBXShadowCandidates(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sched ibx-shadow status: %v\n", err)
			os.Exit(1)
		}
		type row struct {
			bridgedb.IBXShadowCandidate
			Samples int `json:"samples"`
		}
		rows := make([]row, 0, len(cands))
		for _, c := range cands {
			usages, err := store.ListIBXShadowUsage(ctx, c.CandidateID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "sched ibx-shadow status: %v\n", err)
				os.Exit(1)
			}
			rows = append(rows, row{IBXShadowCandidate: c, Samples: len(usages)})
		}
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "candidates": rows})
			return
		}
		if len(rows) == 0 {
			fmt.Println("no instabox shadow candidates")
			return
		}
		for _, r := range rows {
			fmt.Printf("%s state=%s applied=false exit_at=%s conclusion=%s samples=%d\n",
				r.CandidateID, r.State, time.UnixMilli(r.ExitAtMS).UTC().Format(time.RFC3339),
				orDash(r.Conclusion), r.Samples)
		}
	case "exit":
		nowEval := time.Now().UTC()
		if strings.TrimSpace(*nowText) != "" {
			parsed, err := time.Parse(time.RFC3339, *nowText)
			if err != nil {
				fmt.Fprintf(os.Stderr, "sched ibx-shadow exit: -now: %v\n", err)
				os.Exit(2)
			}
			nowEval = parsed.UTC()
		}
		cands, err := store.ListIBXShadowCandidates(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sched ibx-shadow exit: %v\n", err)
			os.Exit(1)
		}
		decisions := make([]sched.IBXDecision, 0, len(cands))
		for _, c := range cands {
			usages, err := store.ListIBXShadowUsage(ctx, c.CandidateID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "sched ibx-shadow exit: %v\n", err)
				os.Exit(1)
			}
			pureUsage := make([]sched.IBXUsage, 0, len(usages))
			for _, u := range usages {
				pureUsage = append(pureUsage, sched.IBXUsage{
					CandidateID: u.CandidateID, ObservedAt: time.UnixMilli(u.ObservedAtMS).UTC(),
					Sessions: u.Sessions, MaxSessions: u.MaxSessions, CPUCores: u.CPUCores,
					MemTotalMB: u.MemTotalMB, MemAvailMB: u.MemAvailMB, Load1: u.Load1,
					LeaseRemainingS: u.LeaseRemainingS, Decision: u.Decision,
				})
			}
			pure := sched.IBXCandidate{
				CandidateID: c.CandidateID, Provider: c.Provider, Backend: c.Backend,
				Source: c.Source, RuntimeKind: c.RuntimeKind, LeaseID: c.LeaseID, CredRef: c.CredRef,
			}
			d := sched.EvaluateIBXShadow(pure, pureUsage, nowEval)
			if c.State == "concluded" {
				d = sched.IBXDecision{
					CandidateID: c.CandidateID, Binary: true, Conclusion: c.Conclusion,
					Applied: false, Samples: len(usages), ExitAtMS: c.ExitAtMS,
					EvaluatedAtMS: nowEval.UnixMilli(), Reason: c.Reason,
				}
			} else if d.Binary {
				if _, err := store.ConcludeIBXShadowCandidate(ctx, c.CandidateID, d.Conclusion, d.Reason, nowEval.UnixMilli()); err != nil {
					fmt.Fprintf(os.Stderr, "sched ibx-shadow exit: conclude %s: %v\n", c.CandidateID, err)
					os.Exit(1)
				}
			}
			decisions = append(decisions, d)
		}
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "now": nowEval.Format(time.RFC3339), "decisions": decisions})
			return
		}
		if len(decisions) == 0 {
			fmt.Println("no instabox shadow candidates")
			return
		}
		for _, d := range decisions {
			fmt.Printf("%s binary=%v conclusion=%s applied=false samples=%d reason=%s\n",
				d.CandidateID, d.Binary, d.Conclusion, d.Samples, d.Reason)
		}
	}
}
