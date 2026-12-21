package main

// 旁路 WIP 早推（WIP-EARLY-PUSH）。
//
// 背景：任务分支只在结算时推，租约一死（或被回收）整段工作就丢；靠 agent
// 自觉“记得早推”在 1547 系列里反复失败。本文件把早推做成 runner 的旁路：
// 每个 git 同步周期（默认 10min）把隔离目录的工作树快照推到一个**在
// ref_allow 内**的 WIP 分支 `fix/<task>-wip`（任务本身是 feat/* 时沿用
// feat/*）。它不依赖 agent、不阻塞 lane，失败只记账并在下个周期重试。
//
// 快照内容复用 6108 的 session_git_snapshot 分类结果：凭据/二进制/生成物/
// 大文件已经在 snapshotRepo.Skipped 里，这里只把它们转成 git pathspec 排除，
// 不复制分类逻辑。推送用临时 index（GIT_INDEX_FILE），不改工作树、不动
// 真实 index、不留提交在本地分支。
//
// 清理策略：当远端任务分支的 head 已经等于当前 HEAD（即结算证据已可见），
// 删除 WIP 分支；删除失败不影响结算，只记一条 WIP 结果。

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/tasklog"
)

const (
	// defaultWIPPushInterval 是 WIP 早推周期。租约暴死时最多丢这一段时间
	// 的工作（任务要求 <=10min）。
	defaultWIPPushInterval = 10 * time.Minute
	wipPushTimeout         = 90 * time.Second
)

// wipPushResult 是一次 WIP 推送的结果，随 session-git 快照落盘，也是
// “push 失败信号入 outcome”的最小载体：失败不改变 lane 状态，但可被结算/
// 观察面读到。
type wipPushResult struct {
	Ref     string `json:"ref"`
	TaskRef string `json:"task_ref,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Status  string `json:"status"` // pushed|unchanged|cleaned|already_clean|failed|cleanup_failed
	Error   string `json:"error,omitempty"`
	At      int64  `json:"at"`
}

func (w wipPushResult) ok() bool {
	switch w.Status {
	case "pushed", "unchanged", "cleaned", "already_clean":
		return true
	}
	return false
}

func wipPushIntervalFromEnv(getenv func(string) string) time.Duration {
	for _, k := range []string{"BRIDGE_WIP_PUSH_INTERVAL", "BRIDGE_WIP_CHECKPOINT_INTERVAL"} {
		v := strings.TrimSpace(getenv(k))
		if v == "" {
			continue
		}
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultWIPPushInterval
}

// wipTaskID 把 lane/branch 名清洗成 ref 安全片段。
var wipTaskID = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func sanitizeWIPTask(s string) string {
	s = strings.Trim(wipTaskID.ReplaceAllString(strings.TrimSpace(s), "-"), "-./")
	if len(s) > 96 {
		s = strings.Trim(s[:96], "-./")
	}
	if s == "" {
		s = "lane"
	}
	return s
}

func normalizeRefBranch(b string) string {
	b = strings.TrimSpace(b)
	b = strings.TrimPrefix(b, "refs/heads/")
	b = strings.TrimPrefix(b, "origin/")
	return strings.TrimSuffix(b, "/")
}

// wipRefs 返回 (任务支, WIP 支)。
//
// 任务支优先取 BRIDGE_TASK_BRANCH，再取 BRIDGE_BRANCH，最后才是工作树
// 当前分支；只有 fix/*、feat/* 能直接沿用（broker 的 lane ref_allow 就是
// 这两类前缀），其余一律归一到 fix/<lane>，WIP 再追加 -wip。这样 WIP 永远
// 落在 ref_allow 内，不会重演 7469 的 report/ 裸名 403。
func wipRefs(repoBranch, envTask, envBranch, lane string) (string, string) {
	task := normalizeRefBranch(envTask)
	if task == "" {
		task = normalizeRefBranch(envBranch)
	}
	if task == "" || task == "HEAD" {
		task = normalizeRefBranch(repoBranch)
	}
	if task == "" || task == "HEAD" || task == "main" || task == "master" || task == "beta" {
		task = "fix/" + sanitizeWIPTask(lane)
	}
	if !strings.HasPrefix(task, "fix/") && !strings.HasPrefix(task, "feat/") {
		task = "fix/" + sanitizeWIPTask(task)
	}
	if strings.HasSuffix(task, "-wip") {
		return strings.TrimSuffix(task, "-wip"), task
	}
	return task, task + "-wip"
}

// wipExcludePathspecs 把 6108 快照已判定的 skipped 路径转成 git 排除规则。
// 只接受仓库内相对路径；快照里代表“整条 diff 被截断”的 * 或绝对 repoPath
// 不当作 pathspec（否则会误排整仓）。
func wipExcludePathspecs(repo snapshotRepo) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
		p = strings.TrimPrefix(p, "./")
		if p == "" || p == "*" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\n\r") {
			return
		}
		if _, ok := safeRelPath(p); !ok {
			return
		}
		if seen[p] {
			return
		}
		seen[p] = true
		// literal：文件名里的 * ? [ 不被当成 glob；exclude：不进入 WIP 提交。
		out = append(out, ":(exclude,literal)"+p)
	}
	add(".bridge-preserve")
	for _, sk := range repo.Skipped {
		add(sk.Path)
	}
	return out
}

// wipPushScript 在远端执行。参数：repo wipRef taskRef [exclude pathspec...]。
// 只用 POSIX sh + git；输出一行 `WIP\t<ref>\t<sha>\t<status>`。
const wipPushScript = `
repo="$1"; wip="$2"; task="$3"; shift 3
case "$wip" in refs/*) ;; *) wip="refs/heads/$wip" ;; esac
case "$task" in refs/*) ;; *) task="refs/heads/$task" ;; esac
cd "$repo" 2>/dev/null || exit 3
head=$(git rev-parse HEAD 2>/dev/null) || exit 4
task_head=$(git ls-remote --heads origin "$task" 2>/dev/null | awk '{print $1}' | head -n1)
wip_head=$(git ls-remote --heads origin "$wip" 2>/dev/null | awk '{print $1}' | head -n1)
# 结算证据已可见（任务支远端头 == 当前 HEAD）且 WIP 树与已推 HEAD 树
# 相同：WIP 不再含额外内容，才回收。工作树还有未推改动时保留 WIP。
if [ -n "$task_head" ] && [ "$task_head" = "$head" ]; then
  if [ -z "$wip_head" ]; then
    printf 'WIP\t%s\t%s\talready_clean\n' "$wip" "$head"; exit 0
  fi
  wip_tree=$(git rev-parse "${wip_head}^{tree}" 2>/dev/null)
  head_tree=$(git rev-parse "${head}^{tree}" 2>/dev/null)
  if [ -n "$wip_tree" ] && [ "$wip_tree" = "$head_tree" ]; then
    if git push --porcelain origin ":${wip}" >/dev/null 2>&1; then
      printf 'WIP\t%s\t%s\tcleaned\n' "$wip" "$wip_head"
    else
      printf 'WIP\t%s\t%s\tcleanup_failed\n' "$wip" "$wip_head"
    fi
    exit 0
  fi
fi
idx="${TMPDIR:-/tmp}/bridge-wip-index.$$"
trap 'rm -f "$idx"' EXIT
export GIT_INDEX_FILE="$idx"
git read-tree HEAD || exit 5
git add -A -- . "$@" || exit 6
tree=$(git write-tree) || exit 7
export GIT_AUTHOR_NAME="${GIT_AUTHOR_NAME:-bridge-wip}"
export GIT_AUTHOR_EMAIL="${GIT_AUTHOR_EMAIL:-bridge-wip@localhost}"
export GIT_COMMITTER_NAME="${GIT_COMMITTER_NAME:-$GIT_AUTHOR_NAME}"
export GIT_COMMITTER_EMAIL="${GIT_COMMITTER_EMAIL:-$GIT_AUTHOR_EMAIL}"
msg="WIP(${task}): checkpoint $(date -u +%Y%m%dT%H%M%SZ)"
commit=$(printf '%s\n' "$msg" | git commit-tree "$tree" -p HEAD) || exit 8
if [ "$wip_head" = "$commit" ]; then
  printf 'WIP\t%s\t%s\tunchanged\n' "$wip" "$commit"; exit 0
fi
git push --porcelain origin "$commit:${wip}" || exit 9
verify=$(git ls-remote --heads origin "$wip" 2>/dev/null | awk '{print $1}' | head -n1)
if [ "$verify" != "$commit" ]; then
  printf 'WIP\t%s\t%s\tverify_failed\t%s\n' "$wip" "$commit" "$verify"; exit 10
fi
printf 'WIP\t%s\t%s\tpushed\n' "$wip" "$commit"
`

func parseWIPResult(out string, taskRef, wipRef string) wipPushResult {
	res := wipPushResult{Ref: wipRef, TaskRef: taskRef, Status: "failed", At: time.Now().Unix()}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) < 4 || f[0] != "WIP" {
			continue
		}
		res.Ref = f[1]
		res.Commit = f[2]
		res.Status = f[3]
		if res.Status == "verify_failed" && len(f) > 4 {
			res.Error = "remote WIP head " + f[4] + " != pushed " + f[2]
		}
		return res
	}
	return res
}

// pushWIPRepo 推一个仓库的 WIP；返回结果而不返回 error，调用方只记账。
func pushWIPRepo(ctx context.Context, ex snapshotExecer, repo snapshotRepo, taskRef, wipRef string) wipPushResult {
	res := wipPushResult{Ref: wipRef, TaskRef: taskRef, Status: "failed", At: time.Now().Unix()}
	if ex == nil || repo.Path == "" {
		res.Error = "no executor/repo"
		return res
	}
	args := []string{"sh", "-c", wipPushScript, "bridge-wip", repo.Path, wipRef, taskRef}
	args = append(args, wipExcludePathspecs(repo)...)
	out, code, err := snapshotExec(ctx, ex, args, "/tmp", int(wipPushTimeout/time.Second))
	got := parseWIPResult(out, taskRef, wipRef)
	if got.Status != "failed" {
		return got
	}
	if err != nil {
		got.Error = err.Error()
	} else if code != 0 {
		got.Error = fmt.Sprintf("wip push exited %d", code)
	}
	if tail := strings.TrimSpace(out); tail != "" {
		if len(tail) > 400 {
			tail = tail[len(tail)-400:]
		}
		got.Error = strings.TrimSpace(tasklog.RedactSecrets(got.Error + " " + tail))
	}
	return got
}

// maybePushWIP 按周期触发一次 WIP 推送。失败只记账，绝不返回 error、绝不
// 改 lane 状态；下次周期重试。
func (s *sessionSyncer) maybePushWIP(ctx context.Context, ex snapshotExecer, snap *gitSnapshot, reason string) {
	if s == nil || snap == nil || ex == nil || len(snap.Repos) == 0 {
		return
	}
	interval := s.wipPushInterval
	if interval <= 0 {
		interval = wipPushIntervalFromEnv(os.Getenv)
	}
	now := time.Now()
	s.mu.Lock()
	due := s.lastWIPPushAt.IsZero() || now.Sub(s.lastWIPPushAt) >= interval
	if due {
		s.lastWIPPushAt = now
	}
	s.mu.Unlock()
	if !due {
		return
	}
	lane := laneInboxLaneID()
	if lane == "" {
		lane = "session-" + sanitizeWIPTask(s.sid)
	}
	envTask := os.Getenv("BRIDGE_TASK_BRANCH")
	envBranch := os.Getenv("BRIDGE_BRANCH")
	var results []wipPushResult
	failed := 0
	for i := range snap.Repos {
		repo := snap.Repos[i]
		taskRef, wipRef := wipRefs(repo.Branch, envTask, envBranch, lane)
		res := pushWIPRepo(ctx, ex, repo, taskRef, wipRef)
		results = append(results, res)
		if !res.ok() {
			failed++
			errText := tasklog.RedactSecrets(res.Error)
			s.wipLogf("SESSION-WIP-PUSH-ERR sid=%s repo=%s ref=%s status=%s err=%s",
				s.sid, repo.Path, res.Ref, res.Status, errText)
			// push 失败必须留信号，但用 warn/非失败 outcome：旁路不能把
			// lane 结算判成失败，也不能静默吞掉。
			if s.r != nil {
				s.r.decisionf("wip-push", "warn", "wip_push_failed",
					"repo=%s ref=%s status=%s err=%s", repo.Path, res.Ref, res.Status, errText)
			}
		} else {
			s.wipLogf("SESSION-WIP-PUSH sid=%s repo=%s ref=%s status=%s commit=%s reason=%s",
				s.sid, repo.Path, res.Ref, res.Status, res.Commit, reason)
		}
	}
	s.mu.Lock()
	// 从本轮结束重新计时：租约暴死时最后一个 WIP 最多 interval 旧，
	// 不会被一次慢 push 把窗口拉长。
	s.lastWIPPushAt = time.Now()
	s.wipPushFailures += failed
	totalFailures := s.wipPushFailures
	s.mu.Unlock()
	snap.Wip = results
	// 把 WIP 结果写回控制面快照（outcome 可见）；写失败不影响同步。
	if s.r == nil || s.r.cfg == nil {
		return
	}
	writeGitSnapshot(s.r.cfg.trace, s.sid, snap)
	s.wipLogf("SESSION-WIP-PUSH-SNAPSHOT sid=%s failures=%d", s.sid, totalFailures)
}

// wipLogf 在单测里 acpRunner 可能没有 logf；日志永远不能反过来弄死旁路。
func (s *sessionSyncer) wipLogf(format string, args ...any) {
	if s != nil && s.r != nil && s.r.logf != nil {
		s.r.logf(format, args...)
	}
}
