package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

// cmdBranch implements the merge branch toolchain:
//
//	bridge branch cleanup  -dir DIR -source BRANCH[,BRANCH...] [-merged-into REF]
//	                        [-remote origin] [-keep PATTERNS] [-record PATH]
//	                        [-dispatch-id ID] [-lane-id ID] [-json]
//	bridge branch precheck -dir DIR -source BRANCH[,BRANCH...]
//	                        [-remote origin] [-record PATH] [-json]
//
// cleanup never force-pushes and never deletes protected refs. It accepts a
// batch of source branches so a multi-source merge cannot silently miss one,
// and records pending/refused/failed outcomes in an append-only JSONL ledger.
// precheck is the read-only pre-dispatch gate: a source branch absent from the
// remote blocks the merge lane and is recorded. Exit codes for cleanup: 0
// deleted/verified absent, 2 refused (protected/not merged), 4 delete denied
// fail-closed by broker policy (reportable pending cleanup), 1 hard failure.
// precheck: 0 all sources exist, 3 blocked (do not dispatch), 1
// ls-remote/record failure.
func cmdBranch(args []string) {
	os.Exit(branchMain(args, os.Stdout, os.Stderr))
}

func branchMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		branchUsage(stderr)
		return 2
	}
	switch args[0] {
	case "cleanup":
		return branchCleanupMain(args[1:], stdout, stderr)
	case "precheck":
		return branchPrecheckMain(args[1:], stdout, stderr)
	default:
		branchUsage(stderr)
		return 2
	}
}

type cleanupCLIEntry struct {
	branchcleanup.Result
	Error string `json:"error,omitempty"`
}

type cleanupCLIBatch struct {
	OK         bool              `json:"ok"`
	ExitCode   int               `json:"exit_code"`
	Results    []cleanupCLIEntry `json:"results"`
	RecordPath string            `json:"record_path,omitempty"`
}

func combineCleanupExit(current, next int) int {
	if current == branchcleanup.ExitError || next == branchcleanup.ExitError {
		return branchcleanup.ExitError
	}
	if current == branchcleanup.ExitPending || next == branchcleanup.ExitPending {
		return branchcleanup.ExitPending
	}
	if current == branchcleanup.ExitRefused || next == branchcleanup.ExitRefused {
		return branchcleanup.ExitRefused
	}
	return branchcleanup.ExitOK
}

func branchCleanupMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch cleanup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	var sources csvFlag
	fs.Var(&sources, "source", "source branch to delete after merge (repeatable, comma-separated; name or refs/heads/...)")
	mergedInto := fs.String("merged-into", branchcleanup.DefaultIntegrationRef, "integration ref that must contain the source branch")
	keep := fs.String("keep", "", "extra protected branch names/globs, comma-separated")
	record := fs.String("record", "", "append pending/refused/failed entries to this JSONL ledger")
	dispatchID := fs.String("dispatch-id", "", "dispatch id written to the cleanup accounting record")
	laneID := fs.String("lane-id", "", "lane id written to the cleanup accounting record")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}
	if len(sources) == 0 {
		fmt.Fprintln(stderr, "branch cleanup requires -source BRANCH")
		branchUsage(stderr)
		return 2
	}
	var keepPatterns []string
	if strings.TrimSpace(*keep) != "" {
		for _, p := range strings.Split(*keep, ",") {
			if p = strings.TrimSpace(p); p != "" {
				keepPatterns = append(keepPatterns, p)
			}
		}
	}
	recordPath := strings.TrimSpace(*record)
	entries := make([]cleanupCLIEntry, 0, len(sources))
	var accounting []branchcleanup.CleanupRecord
	exit := branchcleanup.ExitOK
	seen := map[string]bool{}
	for _, rawSource := range sources {
		source := strings.TrimSpace(rawSource)
		if source == "" || seen[source] {
			continue
		}
		seen[source] = true
		res, err := branchcleanup.Cleanup(context.Background(), branchcleanup.Options{
			Dir: *dir, Remote: *remote, SourceBranch: source,
			IntegrationRef: *mergedInto, KeepPatterns: keepPatterns,
		})
		if err != nil && res.Status == "" {
			res.Status = branchcleanup.StatusError
		}
		recs := branchcleanup.RecordsForCleanup(res, *dispatchID, *laneID)
		if len(recs) > 0 {
			res.RecordPath = recordPath
			accounting = append(accounting, recs...)
		}
		entry := cleanupCLIEntry{Result: res}
		if err != nil {
			entry.Error = err.Error()
		}
		entries = append(entries, entry)
		ec := res.ExitCode()
		if err != nil && ec == branchcleanup.ExitOK {
			ec = branchcleanup.ExitError
		}
		exit = combineCleanupExit(exit, ec)
	}
	if err := branchcleanup.RecordCleanup(recordPath, accounting); err != nil {
		if *jsonOut {
			if len(entries) == 1 {
				writeJSON(stdout, struct {
					branchcleanup.Result
					Error string `json:"error"`
				}{Result: entries[0].Result, Error: err.Error()})
			} else {
				writeJSON(stdout, map[string]any{
					"ok": false, "status": branchcleanup.StatusError,
					"exit_code": branchcleanup.ExitError, "results": entries,
					"record_path": recordPath, "error": err.Error(),
				})
			}
		} else {
			fmt.Fprintf(stderr, "bridge branch cleanup: %v\n", err)
		}
		return branchcleanup.ExitError
	}

	if len(entries) == 1 {
		entry := entries[0]
		if entry.Error != "" {
			if *jsonOut {
				writeJSON(stdout, struct {
					branchcleanup.Result
					Error string `json:"error"`
				}{Result: entry.Result, Error: entry.Error})
			} else {
				fmt.Fprintf(stderr, "bridge branch cleanup: %s\n", entry.Error)
				printBranchCleanupErrorFields(stderr, entry.Result)
			}
		} else if *jsonOut {
			writeJSON(stdout, entry.Result)
		} else {
			printBranchCleanup(stdout, entry.Result)
		}
		return exit
	}

	batchRecordPath := ""
	if len(accounting) > 0 {
		batchRecordPath = recordPath
	}
	if *jsonOut {
		writeJSON(stdout, cleanupCLIBatch{
			OK: exit == branchcleanup.ExitOK, ExitCode: exit,
			Results: entries, RecordPath: batchRecordPath,
		})
	} else {
		for _, entry := range entries {
			fmt.Fprintf(stdout, "=== %s ===\n", entry.SourceRef)
			if entry.Error != "" {
				fmt.Fprintf(stderr, "bridge branch cleanup: %s\n", entry.Error)
				printBranchCleanupErrorFields(stderr, entry.Result)
			} else {
				printBranchCleanup(stdout, entry.Result)
			}
		}
	}
	return exit
}

func printBranchCleanupErrorFields(w io.Writer, res branchcleanup.Result) {
	if res.ReportMarker != "" {
		fmt.Fprintf(w, "report_marker: %s\n", res.ReportMarker)
	}
	if res.ReportAction != "" {
		fmt.Fprintf(w, "report_action: %s\n", res.ReportAction)
	}
	if res.DeleteOutput != "" {
		fmt.Fprintf(w, "delete_output: %s\n", res.DeleteOutput)
	}
}

func branchPrecheckMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch precheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	var sources csvFlag
	fs.Var(&sources, "source", "source branch to verify (repeatable, comma-separated; refs/heads/... accepted)")
	record := fs.String("record", "", "append blocked/error entries to this JSONL ledger")
	dispatchID := fs.String("dispatch-id", "", "dispatch id written to the accounting record")
	laneID := fs.String("lane-id", "", "lane id written to the accounting record")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}
	if len(sources) == 0 {
		fmt.Fprintln(stderr, "branch precheck requires -source BRANCH")
		branchUsage(stderr)
		return 2
	}
	res, err := branchcleanup.Precheck(context.Background(), branchcleanup.PrecheckOptions{
		Dir: *dir, Remote: *remote, SourceBranches: []string(sources),
	})
	if err != nil {
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "status": branchcleanup.StatusPrecheckError, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch precheck: %v\n", err)
		}
		return branchcleanup.ExitError
	}
	res.RecordPath = strings.TrimSpace(*record)
	if rerr := branchcleanup.RecordPrecheck(res.RecordPath, branchcleanup.RecordsFor(res, *dispatchID, *laneID)); rerr != nil {
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "status": branchcleanup.StatusPrecheckError, "precheck": res, "error": rerr.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch precheck: %v\n", rerr)
		}
		return branchcleanup.ExitError
	}
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		printBranchPrecheck(stdout, res)
	}
	return res.ExitCode()
}

func printBranchPrecheck(w io.Writer, res branchcleanup.PrecheckResult) {
	fmt.Fprintf(w, "status: %s\n", res.Status)
	fmt.Fprintf(w, "remote: %s\n", res.Remote)
	fmt.Fprintf(w, "dispatchable: %v\n", res.Dispatchable)
	for _, src := range res.Sources {
		fmt.Fprintf(w, "source_ref: %s exists=%v status=%s", src.SourceRef, src.Exists, src.Status)
		if src.Head != "" {
			fmt.Fprintf(w, " head=%s", src.Head)
		}
		fmt.Fprintln(w)
		if src.Output != "" {
			fmt.Fprintf(w, "  output: %s\n", src.Output)
		}
	}
	for _, ref := range res.Blocked {
		fmt.Fprintf(w, "blocked: %s\n", ref)
	}
	if res.RecordPath != "" {
		fmt.Fprintf(w, "record: %s\n", res.RecordPath)
	}
}

func printBranchCleanup(w io.Writer, res branchcleanup.Result) {
	fmt.Fprintf(w, "status: %s\n", res.Status)
	fmt.Fprintf(w, "remote: %s\n", res.Remote)
	fmt.Fprintf(w, "source_ref: %s\n", res.SourceRef)
	if res.IntegrationRef != "" {
		fmt.Fprintf(w, "integration_ref: %s\n", res.IntegrationRef)
	}
	fmt.Fprintf(w, "deleted: %v\n", res.Deleted)
	fmt.Fprintf(w, "verified_absent: %v\n", res.VerifiedAbsent)
	if res.IntegrationTip != "" {
		fmt.Fprintf(w, "integration_tip: %s\n", res.IntegrationTip)
	}
	if res.PreDeleteTip != "" {
		fmt.Fprintf(w, "pre_delete_tip: %s\n", res.PreDeleteTip)
	}
	if res.PostDeleteTip != "" {
		fmt.Fprintf(w, "post_delete_tip: %s\n", res.PostDeleteTip)
	}
	if res.DenialCode != "" {
		fmt.Fprintf(w, "denial_code: %s\n", res.DenialCode)
	}
	if res.ReportMarker != "" {
		fmt.Fprintf(w, "report_marker: %s\n", res.ReportMarker)
	}
	if res.ReportAction != "" {
		fmt.Fprintf(w, "report_action: %s\n", res.ReportAction)
	}
	if res.DeleteOutput != "" {
		fmt.Fprintf(w, "delete_output: %s\n", res.DeleteOutput)
	}
}

func branchUsage(w io.Writer) {
	fmt.Fprint(w, `用法: bridge branch <cleanup|precheck> [flags]

precheck（派发 merge lane 前，只读 ls-remote 核源支是否存在）:
  bridge branch precheck -dir DIR -source BRANCH[,BRANCH...]
                        [-remote origin] [-record PATH] [-dispatch-id ID]
                        [-lane-id ID] [-json]
  源支不存在时不派 merge lane，并把 blocked 记录追加到 -record JSONL；
  远端缺失时会只读核本地 ref：本地存在则判定为 unpushed（记录 local_head），
  本地也不存在则为 missing；两种都拒绝派发。
  ls-remote 失败按 error（不是 missing）处理，绝不猜测。
  退出码: 0 全部存在可派发；3 被拦（不得派发）；1 ls-remote/记账失败。

cleanup（合入后删源分支并复核；支持一次传多个源支，漏一个即登记）：
  bridge branch cleanup -dir DIR -source BRANCH[,BRANCH...]
                        [-merged-into beta] [-remote origin]
                        [-keep PATTERNS] [-record PATH]
                        [-dispatch-id ID] [-lane-id ID] [-json]
  1. 保护分支（main/master/beta/crawl*/backup*/*-backup*/live*/in-flight*
     及 -keep）永不删除；
  2. ls-remote 预检源分支，已不存在则视为已清理；
  3. ls-remote 读取目标分支实时 tip，必要时 fetch 缺失对象，
     merge-base --is-ancestor 要求源分支已合入该实时 tip（不信任陈旧本地 ref）；
     冲突必须在 merge commit 中解决并保留源支为祖先，不要 rebase 源支后合入；
  4. git push <remote> --delete <refs/heads/...>（绝不 force）；
  5. 删除后 ls-remote 复核不存在；失败/仍存在必须显式上报。
  -record 会把 pending-delete-denied / skipped-not-merged / delete-failed /
  verify-failed / error 追加为 JSONL 失败登记（含 dispatch/lane、实时 tip、
  denial_code、脱敏输出），供控制面重试清理；成功与受保护拒绝不记账。

flags:
  -dir DIR             git checkout 目录（默认 .）
  -remote NAME         git remote（默认 origin）
  -source BRANCH       合入后要删除的源分支（必填，可重复/逗号分隔，可写 refs/heads/...）
  -merged-into REF     合入目标（默认 refs/heads/beta，可写 beta / origin/beta）
  -keep PATTERNS       额外保护分支（逗号分隔的名字/glob）
  -record PATH         追加失败/待清理登记 JSONL
  -dispatch-id ID      写入登记记录的 dispatch id
  -lane-id ID          写入登记记录的 lane id
  -json                输出 JSON（单支保持原对象；多支输出 results[] 批对象）

退出码:
  0  全部已删除或本来就不存在，ls-remote 复核通过
  2  拒绝（受保护分支 / 未合入 / 参数错误）；至少一支如此时多支聚合为 2
  4  删除被 capability 拒绝（delete-denied/protected-ref/403）：
     分支保留，按 report_marker 写报告并 lane_notify，交控制面清理
  1  硬失败（删除失败、ls-remote 复核仍存在或无法执行）：
     立即 lane_notify blocked，不得标记 done
`)
}
