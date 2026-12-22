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
//	bridge branch cleanup  -dir DIR -source BRANCH [-merged-into REF]
//	                        [-remote origin] [-keep PATTERNS] [-json]
//	bridge branch precheck -dir DIR -source BRANCH[,BRANCH...]
//	                        [-remote origin] [-record PATH] [-json]
//	bridge branch preserve -dir DIR -source BRANCH -rewritten-head SHA
//	                        [-merged-into beta] [-remote origin]
//	                        [-record PATH] [-apply] [-json]
//	bridge branch reconcile -record PATH [-dir DIR] [-remote origin] [-json]
//
// cleanup never force-pushes and never deletes protected refs. precheck is the
// read-only pre-dispatch gate: a source branch absent from the remote blocks
// the merge lane and is recorded. preserve records the original source tip as
// an ancestry-only merge parent after proving the source is patch-equivalent
// to the merged rewritten tip, and reconcile accounts the JSONL ledger against
// live refs. Exit codes for cleanup: 0 deleted/verified absent, 2 refused
// (protected/not merged), 4 delete denied fail-closed by broker policy
// (reportable pending cleanup), 1 hard failure. precheck: 0 all sources exist,
// 3 blocked (do not dispatch), 1 ls-remote/record failure. preserve: 0
// planned/applied/already merged, 2 refused, 1 hard failure. reconcile: 0 all
// resolved or deletable, 4 still pending, 1 error.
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
	case "classify":
		return branchClassifyMain(args[1:], os.Stdin, stdout, stderr)
	case "sla":
		return branchSLAMain(args[1:], os.Stdin, stdout, stderr)
	case "preserve":
		return branchPreserveMain(args[1:], stdout, stderr)
	case "reconcile":
		return branchReconcileMain(args[1:], stdout, stderr)
	case "shadow":
		return branchShadowMain(args[1:], stdout, stderr)
	case "gate":
		return branchGateMain(args[1:], stdout, stderr)
	case "merged-gate":
		return branchMergedGateMain(args[1:], stdout, stderr)
	case "shadow-apply":
		return branchShadowApplyMain(args[1:], stdout, stderr)
	case "shadow-r2":
		return branchShadowR2Main(args[1:], stdout, stderr)
	case "shadow-cutover":
		return branchShadowCutoverMain(args[1:], stdout, stderr)
	default:
		branchUsage(stderr)
		return 2
	}
}

func branchCleanupMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch cleanup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	source := fs.String("source", "", "source branch to delete after merge (name or refs/heads/...)")
	mergedInto := fs.String("merged-into", branchcleanup.DefaultIntegrationRef, "integration ref that must contain the source branch")
	keep := fs.String("keep", "", "extra protected branch names/globs, comma-separated")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}
	if strings.TrimSpace(*source) == "" {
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

	res, err := branchcleanup.Cleanup(context.Background(), branchcleanup.Options{
		Dir: *dir, Remote: *remote, SourceBranch: *source,
		IntegrationRef: *mergedInto, KeepPatterns: keepPatterns,
	})
	if err != nil {
		if res.Status == "" {
			res.Status = branchcleanup.StatusError
		}
		if *jsonOut {
			type errorResult struct {
				branchcleanup.Result
				Error string `json:"error"`
			}
			writeJSON(stdout, errorResult{Result: res, Error: err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch cleanup: %v\n", err)
			if res.ReportMarker != "" {
				fmt.Fprintf(stderr, "report_marker: %s\n", res.ReportMarker)
			}
			if res.ReportAction != "" {
				fmt.Fprintf(stderr, "report_action: %s\n", res.ReportAction)
			}
			if res.DeleteOutput != "" {
				fmt.Fprintf(stderr, "delete_output: %s\n", res.DeleteOutput)
			}
		}
		if res.Status != "" && res.ExitCode() != 0 {
			return res.ExitCode()
		}
		return branchcleanup.ExitError
	}
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		printBranchCleanup(stdout, res)
	}
	return res.ExitCode()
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

func branchPreserveMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch preserve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	source := fs.String("source", "", "source branch to preserve ancestry for (name or refs/heads/...)")
	mergedInto := fs.String("merged-into", branchcleanup.DefaultIntegrationRef, "integration branch that contains the rewritten source")
	rewritten := fs.String("rewritten-head", "", "rebased/rewritten tip that was actually merged into the integration branch")
	record := fs.String("record", "", "append preserve records to this JSONL ledger")
	apply := fs.Bool("apply", false, "push the ancestry-only merge parent (default: plan only)")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}
	if strings.TrimSpace(*source) == "" {
		fmt.Fprintln(stderr, "branch preserve requires -source BRANCH")
		branchUsage(stderr)
		return 2
	}
	res, err := branchcleanup.Preserve(context.Background(), branchcleanup.PreserveOptions{
		Dir: *dir, Remote: *remote, SourceBranch: *source,
		IntegrationRef: *mergedInto, RewrittenHead: *rewritten,
		Apply: *apply, RecordPath: *record,
	})
	if err != nil {
		if res.Status == "" {
			res.Status = branchcleanup.StatusPreserveError
		}
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "preserve": res, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch preserve: %v\n", err)
			if res.Reason != "" {
				fmt.Fprintf(stderr, "reason: %s\n", res.Reason)
			}
			if res.Output != "" {
				fmt.Fprintf(stderr, "output: %s\n", res.Output)
			}
		}
		if res.ExitCode() != 0 {
			return res.ExitCode()
		}
		return branchcleanup.ExitError
	}
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		printBranchPreserve(stdout, res)
	}
	return res.ExitCode()
}

func branchReconcileMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("branch reconcile", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "git checkout directory")
	remote := fs.String("remote", branchcleanup.DefaultRemote, "git remote name")
	record := fs.String("record", "", "preserve JSONL ledger to account")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		branchUsage(stderr)
		return 2
	}
	if strings.TrimSpace(*record) == "" {
		fmt.Fprintln(stderr, "branch reconcile requires -record PATH")
		branchUsage(stderr)
		return 2
	}
	res, err := branchcleanup.ReconcilePreserve(context.Background(), branchcleanup.PreserveReconcileOptions{
		Dir: *dir, Remote: *remote, RecordPath: *record,
	})
	if err != nil {
		if *jsonOut {
			writeJSON(stdout, map[string]any{"ok": false, "status": branchcleanup.StatusPreserveReconcileError, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "bridge branch reconcile: %v\n", err)
		}
		return branchcleanup.ExitError
	}
	if *jsonOut {
		writeJSON(stdout, res)
	} else {
		printBranchReconcile(stdout, res)
	}
	return res.ExitCode()
}

func printBranchPreserve(w io.Writer, res branchcleanup.PreserveResult) {
	fmt.Fprintf(w, "status: %s\n", res.Status)
	fmt.Fprintf(w, "source_ref: %s\n", res.SourceRef)
	if res.SourceTip != "" {
		fmt.Fprintf(w, "source_tip: %s\n", res.SourceTip)
	}
	fmt.Fprintf(w, "integration_ref: %s\n", res.IntegrationRef)
	if res.IntegrationTip != "" {
		fmt.Fprintf(w, "integration_tip: %s\n", res.IntegrationTip)
	}
	if res.RewrittenHead != "" {
		fmt.Fprintf(w, "rewritten_head: %s\n", res.RewrittenHead)
	}
	fmt.Fprintf(w, "patches_applied: %v\n", res.PatchesApplied)
	fmt.Fprintf(w, "applied: %v\n", res.Applied)
	if res.MergeCommit != "" {
		fmt.Fprintf(w, "merge_commit: %s\n", res.MergeCommit)
	}
	if res.AfterTip != "" {
		fmt.Fprintf(w, "after_tip: %s\n", res.AfterTip)
	}
	if res.RecordPath != "" {
		fmt.Fprintf(w, "record: %s\n", res.RecordPath)
	}
	if res.Reason != "" {
		fmt.Fprintf(w, "reason: %s\n", res.Reason)
	}
	if res.Output != "" {
		fmt.Fprintf(w, "output: %s\n", res.Output)
	}
}

func printBranchReconcile(w io.Writer, res branchcleanup.PreserveReconcileResult) {
	fmt.Fprintf(w, "status: %s\n", res.Status)
	fmt.Fprintf(w, "ok: %v\n", res.OK)
	fmt.Fprintf(w, "record: %s\n", res.RecordPath)
	for _, e := range res.Entries {
		fmt.Fprintf(w, "entry: %s -> %s status=%s source_present=%v source_ancestor=%v merge_in_target=%v",
			e.SourceRef, e.IntegrationRef, e.Status, e.SourcePresent, e.SourceAncestor, e.MergeInTarget)
		if e.SourceTip != "" {
			fmt.Fprintf(w, " source_tip=%s", e.SourceTip)
		}
		if e.IntegrationTip != "" {
			fmt.Fprintf(w, " integration_tip=%s", e.IntegrationTip)
		}
		fmt.Fprintln(w)
		if e.Reason != "" {
			fmt.Fprintf(w, "  reason: %s\n", e.Reason)
		}
	}
	for _, p := range res.Pending {
		fmt.Fprintf(w, "pending: %s\n", p)
	}
	for _, e := range res.Errors {
		fmt.Fprintf(w, "error: %s\n", e)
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
	fmt.Fprint(w, `用法: bridge branch <cleanup|precheck|classify|sla|preserve|reconcile|shadow|gate|merged-gate|shadow-apply|shadow-r2|shadow-cutover> [flags]

shadow-apply（branch-delete 已合支 shadow 计划应用；默认关；零删除）:
  bridge branch shadow-apply -input GATE_INPUT.json [-db PATH] [-apply] [-json]
  默认 BRANCH_DELETE_ENABLED 未开时拒绝并退出 4（不读输入、不写任何行）。
  开启后复用六门（shadow 对账/祖先核/protected 清单/403 清单/回滚/
  审计真行）与 tier-B-only 选择，为每个候选输出 would-delete 或 hold，
  并列出实际生效的 protected 清单与 403 清单。BRANCH_DELETE_TRUE_SWITCH
  只记录、不要求；即使六门全过也输出 execute=false。
  -apply 仅写 metrics_samples（source=branch-delete-shadow-apply），
  不改 manifest/event，不 push/delete/force 更新任何 ref。
  退出码: 0 计划 eligible（仅 shadow）；3 有门或分类被拦；4 shadow 开关未开；
           2 参数/输入错误；1 读取或指标写入失败。

shadow-r2（已合未删清单 shadow 判定：只核祖先与保护名单；零删除）:
  bridge branch shadow-r2 -input R2_INPUT.json [-dir GIT_DIR] [-target REF]
                          [-protected NAMES] [-json]
  输入是已合未删清单（branch/expected_head/live_head）。祖先核用本地 git
  rev-list 独立重算（不信任调用方断言、不 lazy fetch），保护名单取内置
  模式 + 显式 policy + 目标 ref。BRANCH_DELETE_TRUE_SWITCH 只记录、不要求；
  即使全部候选可删也输出 execute=false，本命令绝不 push/delete/force 更新。
  BRANCH_DELETE_ENABLED 未开时拒绝并退出 4（不读输入、不跑 git）。
  退出码: 0 清单全部 eligible（仅 shadow）；3 有 hold；4 shadow 开关未开；
           2 参数/输入错误；1 git/读取失败。

shadow-cutover（shadow 切流条件只读清单；默认关；零删除）:
  bridge branch shadow-cutover -input CUTOVER_INPUT.json [-json]
  输入复用 GateInput 并追加 merged_not_deleted、可选
  inventory_merged_not_deleted、可选 shadow_exit_at/max_shadow_exit_hours。
  只核三项：六门清单完整且全过、已合未删计数与 manifest/inventory 一致、
  shadow 出口未过期且距现在 <=24h（默认取 manifest.expires_at）。
  BRANCH_DELETE_TRUE_SWITCH 只记录、不要求；即使全部通过也输出
  execute=false，本命令绝不 push/delete/force 更新任何 ref。
  BRANCH_DELETE_ENABLED 未开时拒绝并退出 4（不读输入）。
  退出码: 0 三项全过（仅 shadow 就绪证明）；3 有任一条件被拦；
           4 shadow 开关未开；2 参数/输入错误；1 读取失败。

merged-gate（branch-delete 已合支 shadow 判定；不要求真开关，零删除）:
  bridge branch merged-gate -input GATE_INPUT.json [-json]
  只读评估与 gate 相同的六门（shadow 对账/祖先核/protected 清单/403 清单/
  回滚/审计真行），并额外要求候选为 tier B（merged）且 deletable。
  BRANCH_DELETE_TRUE_SWITCH 只记录不要求；即使六门全过也输出 execute=false，
  本命令绝不 push/delete/force 更新任何 ref。
  退出码: 0 六门全过且全部为已合支（仅 shadow 资格）；3 有门或分类被拦；
           2 参数/输入错误；1 读取失败。

gate（branch-delete 真开关六门只读评估，默认关；零删除）:
  bridge branch gate -input GATE_INPUT.json [-json]
  默认 BRANCH_DELETE_TRUE_SWITCH 未开时拒绝并退出 4（不读输入）。
  开启后只读评估 shadow 对账/祖先核/protected 清单/403 清单/回滚/审计真行
  六门；任一缺失或不一致即 fail-closed。即使六门全过也输出 execute=false，
  本命令绝不 push/delete/force 更新任何 ref。
  退出码: 0 六门全过（仅资格证明）；3 有门被拦；4 真开关未开（默认）；
           2 参数/输入错误；1 读取失败。

shadow（branch-delete 提案 shadow，默认关；零删除）:
  bridge branch shadow -dir DIR -db PATH [-remote origin] [-repo REPO]
                       [-target beta] [-json] [-keep]
  默认 BRANCH_DELETE_ENABLED 未开时拒绝并退出 4（不写任何分类）。
  开启后只读 ls-remote + 临时裸仓 fetch + 祖先自验，输出 A-H 分档 manifest，
  head 锁定（expected_head=live head，Restore 仅记录不执行），并把 manifest、
  事件与 dash 指标（metrics_samples, source=branch-delete-shadow）写入 DB。
  绝不 push/delete/force 更新任何 ref；manifest.execute 恒为 false。
  退出码: 0 成功写入；4 kill switch 未开（默认）；2 参数错误；1 硬失败。

precheck（派发 merge lane 前，只读 ls-remote 核源支是否存在）:
  bridge branch precheck -dir DIR -source BRANCH[,BRANCH...]
                        [-remote origin] [-record PATH] [-dispatch-id ID]
                        [-lane-id ID] [-json]
  源支不存在时不派 merge lane，并把 blocked 记录追加到 -record JSONL；
  远端缺失时会只读核本地 ref：本地存在则判定为 unpushed（记录 local_head），
  本地也不存在则为 missing；两种都拒绝派发。
  ls-remote 失败按 error（不是 missing）处理，绝不猜测。
  退出码: 0 全部存在可派发；3 被拦（不得派发）；1 ls-remote/记账失败。

cleanup（合入后删源分支并复核）：
  1. 保护分支（main/master/beta/backup*/*-backup*/live* 及 -keep）永不删除；
  2. ls-remote 预检源分支，已不存在则视为已清理；
  3. ls-remote 读取目标分支实时 tip，必要时 fetch 缺失对象，
     merge-base --is-ancestor 要求源分支已合入该实时 tip（不信任陈旧本地 ref）；
  4. git push <remote> --delete <refs/heads/...>（绝不 force）；
  5. 删除后 ls-remote 复核不存在；失败/仍存在必须显式上报。

flags:
  -dir DIR             git checkout 目录（默认 .）
  -remote NAME         git remote（默认 origin）
  -source BRANCH       合入后要删除的源分支（必填，可写 refs/heads/...）
  -merged-into REF     合入目标（默认 refs/heads/beta，可写 beta / origin/beta）
  -keep PATTERNS       额外保护分支（逗号分隔的名字/glob）
  -json                输出 JSON

preserve（源支被 rebase 后，用只改祖先不改树的合并父提交补齐 ancestry）:
  bridge branch preserve -dir DIR -source BRANCH -rewritten-head SHA
                         [-merged-into beta] [-remote origin]
                         [-record PATH] [-apply] [-json]
  前置证明（任一不满足即拒绝，不猜测）:
  1. ls-remote 读取源支与目标支实时 tip；源支已不存在=已清理；
  2. 源支 tip 已是指标祖先=无需处理；
  3. -rewritten-head 必须已合入实时目标 tip；
  4. 用 git cherry 证明源支每个提交都已按 patch 进入 rewritten-head，
     且区间内无 merge commit（无法证明即拒绝）。
  默认只输出计划；-apply 才 push 一个 tree=目标树、第一父=目标 tip、
  第二父=源 tip 的合并提交（fast-forward，绝不 force）。
  -record 追加 JSONL（writer）；bridge branch reconcile 读取并对账。
  退出码: 0 计划/已完成/无需处理；2 拒绝；1 硬失败。

reconcile（读取 preserve JSONL，对账实时远端）:
  bridge branch reconcile -record PATH [-dir DIR] [-remote origin] [-json]
  每个 source/merged-into 取最新 applied 记录，实时 ls-remote 后分类:
  resolved（源支已删）/ deletable（源支仍在且已是祖先，可 cleanup）/
  pending（源支在 preserve 后又移动）/ stale（记录的合并父已不在目标 tip）。
  退出码: 0 全部 resolved/deletable；4 仍有 pending/stale；1 错误。

退出码:
  0  已删除或本来就不存在，ls-remote 复核通过
  2  拒绝（受保护分支 / 未合入 / 参数错误）
  4  删除被 capability 拒绝（delete-denied/protected-ref/403）：
     分支保留，按 report_marker 写报告并 lane_notify，交控制面清理
  1  硬失败（删除失败、ls-remote 复核仍存在或无法执行）：
     立即 lane_notify blocked，不得标记 done

classify（纯命名判定，不碰 git/不删除；shadow-only）:
  bridge branch classify [-repo REPO] [-json] [BRANCH...]
  无参数时从 stdin 逐行读取分支名。格式 type/slug-YYYYMMDD[-rN]；
  fix/feat/cleanup/docs 为闭集，data 仅 okx、train-candidate 仅 system；
  investigate/report/audit/probe 已废除；merge/integrate 为 legacy（deprecated）；
  main/beta/crawl*/backup* 单独识别为 protected。
  退出码: 0 全部 canonical/protected；3 存在 invalid 或 legacy；2 参数错误。

sla（基于 branch_events 事件时间的 SLA 判定；shadow-only，绝不删分支）:
  bridge branch sla -branch BRANCH [-events FILE|-] [-repo REPO] [-head SHA]
                    [-now RFC3339] [-record] [-db PATH] [-json]
  -events 为 JSONL，每行 {"branch":"...","kind":"create|merged|docs-filed|delete|recreate",
  "at":"RFC3339","source":"...","head":"...","repo":"..."}。
  阈值: pending >2h warn / >6h P0；merged 或 docs-filed 后 >2h 未删 overdue；
  在飞 >24h zombie-candidate；缺事件/缺时间戳为 UNKNOWN（不是 0、不是 PASS）；
  同名 recreate（或 delete 后 create）重新起算，不继承旧支龄。
  -record 只追加到 shadow 表 branch_events / branch_sla_metrics。
  退出码: 0 ok/pending，10 warn，11 P0，12 overdue，13 zombie-candidate，
          14 UNKNOWN，1 IO/DB 失败，2 参数错误。
`)
}
