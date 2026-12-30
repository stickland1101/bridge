package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultCheckpointPushInterval 是周期 checkpoint 自动推支的默认间隔。
	// 必须明显小于会话迁移/租约死亡暴露窗口；19:30 池塌时 17 路在 15 分钟内
	// 结束且未推工作全丢，因此默认 10 分钟并在首个 dirty 快照立即推一次。
	defaultCheckpointPushInterval = 10 * time.Minute
	checkpointPushTimeout         = 60
	checkpointRestoreTimeout      = 45
	maxCheckpointPaths            = 1200
)

// checkpointPushIntervalFromEnv 解析 BRIDGE_CHECKPOINT_PUSH_INTERVAL。
// 0/off/false/disabled/none 显式关闭；纯数字按秒；非法值回退默认值。
func checkpointPushIntervalFromEnv(getenv func(string) string) time.Duration {
	if getenv == nil {
		return defaultCheckpointPushInterval
	}
	v := strings.TrimSpace(getenv("BRIDGE_CHECKPOINT_PUSH_INTERVAL"))
	if v == "" {
		return defaultCheckpointPushInterval
	}
	switch strings.ToLower(v) {
	case "0", "off", "false", "disabled", "none":
		return 0
	}
	if d, err := time.ParseDuration(v); err == nil {
		if d <= 0 {
			return 0
		}
		return d
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n <= 0 {
			return 0
		}
		return time.Duration(n) * time.Second
	}
	return defaultCheckpointPushInterval
}

// checkpointPushShadowFromEnv 解析 BRIDGE_CHECKPOINT_PUSH_MODE。
// shadow = 只记 SESSION-CHECKPOINT-SHADOW 日志（本会推的 ref/路径数/diff
// 字节），不真推：流量闸未过时先影子观测增量量级，再决定开真推。
// 默认（空/on/live）为真推；关闭仍走 BRIDGE_CHECKPOINT_PUSH_INTERVAL=0。
func checkpointPushShadowFromEnv(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv("BRIDGE_CHECKPOINT_PUSH_MODE"))) {
	case "shadow", "dry-run", "dryrun":
		return true
	}
	return false
}

func sanitizeCheckpointRefPart(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-/")
	if out == "" {
		return "unknown"
	}
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

// checkpointRefFor 解析周期 checkpoint 目标 ref。身份顺序与 lane_notify
// 保持单一真相源：lane id > trace > sid；绝不凭空编造空 lane 身份。
func checkpointRefFor(envPairs []string, trace, sid string) (ref, id string) {
	for _, key := range []string{"BRIDGE_LANE_ID", "BRIDGE_LANE", "CODEG_LANE_ID"} {
		if v := strings.TrimSpace(envValue(envPairs, key)); v != "" {
			id = sanitizeCheckpointRefPart(v)
			return "refs/heads/wip/" + id, id
		}
	}
	base := strings.TrimSpace(trace)
	if base == "" {
		base = strings.TrimSpace(sid)
	}
	id = sanitizeCheckpointRefPart(base)
	return "refs/heads/wip/" + id, id
}

// checkpointPushScript 在远端仓库构造“当前 HEAD + 通过过滤的安全改动”树，
// 以临时 index 避免污染 lane 工作区，再推成可快进的 checkpoint 提交链。
// 凭据/大文件/二进制路径不会作为 "$@" 传入；输出只含固定阶段与原因。
const checkpointPushScript = `repo="$1"; ref="$2"; head="$3"; msg="$4"; shift 4
[ "$#" -gt 0 ] || { echo 'CKPT-SKIP stage=paths reason=no_safe_paths'; exit 0; }
actual=$(git -C "$repo" rev-parse HEAD 2>/dev/null) || { echo 'CKPT-ERR stage=head reason=no_head'; exit 10; }
if [ "$actual" != "$head" ]; then echo 'CKPT-ERR stage=head reason=head_mismatch'; exit 11; fi
prev=""
if git -C "$repo" fetch -q --no-tags origin "$ref" 2>/dev/null; then
  prev=$(git -C "$repo" rev-parse FETCH_HEAD 2>/dev/null)
fi
idx=$(mktemp "${TMPDIR:-/tmp}/bridge-ckpt-index.XXXXXX") || { echo 'CKPT-ERR stage=index reason=mktemp_failed'; exit 12; }
rm -f "$idx"
trap 'rm -f "$idx"' EXIT
GIT_INDEX_FILE="$idx" git -C "$repo" read-tree "$head" 2>/dev/null || { echo 'CKPT-ERR stage=index reason=read_tree_failed'; exit 13; }
GIT_INDEX_FILE="$idx" git -C "$repo" add -A -- "$@" 2>/dev/null || { echo 'CKPT-ERR stage=index reason=add_failed'; exit 14; }
tree=$(GIT_INDEX_FILE="$idx" git -C "$repo" write-tree 2>/dev/null) || { echo 'CKPT-ERR stage=index reason=write_tree_failed'; exit 15; }
head_tree=$(git -C "$repo" rev-parse "$head^{tree}" 2>/dev/null)
if [ -n "$head_tree" ] && [ "$tree" = "$head_tree" ]; then
  echo 'CKPT-SKIP stage=tree reason=unchanged'
  exit 0
fi
if [ -n "$prev" ]; then
  parent="$prev"
  prev_tree=$(git -C "$repo" rev-parse "$prev^{tree}" 2>/dev/null)
  if [ -n "$prev_tree" ] && [ "$prev_tree" = "$tree" ]; then
    echo "CKPT-SKIP stage=tree reason=unchanged commit=$prev ref=$ref"
    exit 0
  fi
else
  parent="$head"
fi
export GIT_AUTHOR_NAME=bridge-checkpoint GIT_AUTHOR_EMAIL=bridge-checkpoint@local
export GIT_COMMITTER_NAME=bridge-checkpoint GIT_COMMITTER_EMAIL=bridge-checkpoint@local
commit=$(printf '%s\n\nBridge-Base: %s\n' "$msg" "$head" | git -C "$repo" commit-tree "$tree" -p "$parent" -F - 2>/dev/null) || { echo 'CKPT-ERR stage=commit_tree reason=commit_failed'; exit 25; }
git -C "$repo" push --no-verify --porcelain origin "$commit:$ref" >/dev/null 2>&1 || { echo "CKPT-ERR stage=push reason=push_failed"; exit 26; }
echo "CKPT-PUSHED ref=$ref commit=$commit base=$head prev=$prev"
`

type checkpointPushResult struct {
	Ref     string
	Commit  string
	Base    string
	Prev    string
	Reason  string
	Pushed  bool
	Skipped bool
}

func parseCheckpointKV(line string) map[string]string {
	kv := map[string]string{}
	for _, f := range strings.Fields(line) {
		k, v, ok := strings.Cut(f, "=")
		if ok && k != "" {
			kv[k] = v
		}
	}
	return kv
}

func pushCheckpointRepo(ctx context.Context, ex snapshotExecer, repo *snapshotRepo, ref, msg string) checkpointPushResult {
	res := checkpointPushResult{Ref: ref}
	if repo == nil || len(repo.checkpointPaths) == 0 {
		res.Skipped = true
		res.Reason = "no_safe_paths"
		return res
	}
	argv := []string{"/bin/sh", "-c", checkpointPushScript, "sh", repo.Path, ref, repo.Head, msg}
	argv = append(argv, repo.checkpointPaths...)
	out, code, err := snapshotExec(ctx, ex, argv, "/tmp", checkpointPushTimeout)
	if err != nil {
		res.Reason = "exec_error"
		return res
	}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		kv := parseCheckpointKV(line)
		if strings.HasPrefix(line, "CKPT-PUSHED") {
			res.Pushed = true
			res.Commit = kv["commit"]
			res.Base = kv["base"]
			res.Prev = kv["prev"]
			if v := kv["ref"]; v != "" {
				res.Ref = v
			}
			return res
		}
		if strings.HasPrefix(line, "CKPT-SKIP") {
			res.Skipped = true
			res.Commit = kv["commit"]
			res.Reason = kv["reason"]
			if res.Reason == "" {
				res.Reason = "skipped"
			}
			if v := kv["ref"]; v != "" {
				res.Ref = v
			}
			return res
		}
		if strings.HasPrefix(line, "CKPT-ERR") {
			res.Reason = kv["stage"] + ":" + kv["reason"]
			if res.Reason == ":" {
				res.Reason = fmt.Sprintf("exit_%d", code)
			}
			return res
		}
	}
	if code != 0 {
		res.Reason = fmt.Sprintf("exit_%d", code)
	} else {
		res.Reason = "no_result"
	}
	return res
}

// snapshotRepoCheckpointFingerprint 标识这份 snapshot 内容对应的安全改动
// 集合。恢复时只有 fingerprint 匹配才优先用 checkpoint ref，避免节流窗口
// 内控制面快照已更新、checkpoint 仍是上一版时恢复旧内容。
func snapshotRepoCheckpointFingerprint(repo snapshotRepo) string {
	h := sha256.New()
	fmt.Fprintf(h, "head=%s\nstat=%s\ntrunc=%v\ndiff=%s\n", repo.Head, repo.DiffStat, repo.DiffTruncated, repo.Diff)
	files := append([]snapshotFile(nil), repo.UntrackedContents...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for _, f := range files {
		fmt.Fprintf(h, "file=%s\x00mode=%o\x00size=%d\x00", f.Path, f.Mode, f.Size)
		h.Write([]byte(f.Content))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// maybePushCheckpoint 由 gitSync 在抓到远端 dirty 快照后调用；间隔未到、
// 关闭（0）或没有安全改动时零动作。失败只记日志，下个周期重试。
func (s *sessionSyncer) maybePushCheckpoint(ex snapshotExecer, snap *gitSnapshot, reason string) {
	if s == nil || s.r == nil || s.r.cfg == nil || snap == nil || !snap.Dirty || ex == nil {
		return
	}
	interval := s.checkpointPushInterval
	if interval <= 0 {
		interval = checkpointPushIntervalFromEnv(os.Getenv)
	}
	if interval <= 0 {
		return
	}
	hasSafe := false
	for i := range snap.Repos {
		if snap.Repos[i].Dirty && len(snap.Repos[i].checkpointPaths) > 0 {
			hasSafe = true
			break
		}
	}
	if !hasSafe {
		return
	}
	ref, _ := checkpointRefFor(s.r.envPairs, s.r.cfg.trace, s.sid)
	now := time.Now()
	s.mu.Lock()
	prevAt := s.lastCheckpointPushAt
	if !prevAt.IsZero() && now.Sub(prevAt) < interval {
		s.mu.Unlock()
		return
	}
	s.lastCheckpointPushAt = now
	s.mu.Unlock()

	if checkpointPushShadowFromEnv(os.Getenv) {
		paths, diffBytes := 0, 0
		for i := range snap.Repos {
			if snap.Repos[i].Dirty {
				paths += len(snap.Repos[i].checkpointPaths)
				diffBytes += len(snap.Repos[i].Diff)
			}
		}
		s.r.logf("SESSION-CHECKPOINT-SHADOW sid=%s ref=%s paths=%d diff_bytes=%d reason=%s",
			s.sid, ref, paths, diffBytes, reason)
		return
	}

	msg := "checkpoint(lane): " + strings.TrimSpace(reason)
	advanced := false
	for i := range snap.Repos {
		repo := &snap.Repos[i]
		if !repo.Dirty || len(repo.checkpointPaths) == 0 {
			continue
		}
		start := time.Now()
		res := pushCheckpointRepo(context.Background(), ex, repo, ref, msg)
		if res.Pushed {
			advanced = true
			repo.CheckpointRef = res.Ref
			repo.CheckpointCommit = res.Commit
			repo.CheckpointAt = time.Now().Unix()
			repo.CheckpointFingerprint = snapshotRepoCheckpointFingerprint(*repo)
			s.r.logf("SESSION-CHECKPOINT-PUSH sid=%s repo=%s ref=%s commit=%s base=%s ms=%d reason=%s",
				s.sid, repo.Path, res.Ref, short12(res.Commit), short12(res.Base), time.Since(start).Milliseconds(), reason)
			continue
		}
		if res.Skipped {
			advanced = true
			if res.Commit != "" {
				repo.CheckpointRef = res.Ref
				repo.CheckpointCommit = res.Commit
				repo.CheckpointAt = time.Now().Unix()
				repo.CheckpointFingerprint = snapshotRepoCheckpointFingerprint(*repo)
			}
			s.r.logf("SESSION-CHECKPOINT-SKIP sid=%s repo=%s ref=%s reason=%s", s.sid, repo.Path, res.Ref, res.Reason)
			continue
		}
		s.r.logf("SESSION-CHECKPOINT-ERR sid=%s repo=%s ref=%s reason=%s", s.sid, repo.Path, res.Ref, res.Reason)
	}
	if advanced {
		for i := range snap.Repos {
			if snap.Repos[i].CheckpointRef != "" {
				snap.CheckpointRef = snap.Repos[i].CheckpointRef
				snap.CheckpointCommit = snap.Repos[i].CheckpointCommit
				snap.CheckpointAt = snap.Repos[i].CheckpointAt
				snap.CheckpointFingerprint = snap.Repos[i].CheckpointFingerprint
				break
			}
		}
		return
	}
	// 全部失败：释放节流，下个快照周期立即重试，不把失败窗口拉长到整个间隔。
	s.mu.Lock()
	if s.lastCheckpointPushAt.Equal(now) {
		s.lastCheckpointPushAt = prevAt
	}
	s.mu.Unlock()
}

// carryCheckpointMetadata 把上一份快照的 checkpoint 定位信息带入未变化的新
// 快照（内容变化时会因 fingerprint 不一致而被恢复路径识别为 stale）。
func carryCheckpointMetadata(prev, snap *gitSnapshot) {
	if prev == nil || snap == nil {
		return
	}
	if snap.CheckpointRef == "" && prev.CheckpointRef != "" && snap.Head == prev.Head {
		snap.CheckpointRef = prev.CheckpointRef
		snap.CheckpointCommit = prev.CheckpointCommit
		snap.CheckpointAt = prev.CheckpointAt
		snap.CheckpointFingerprint = prev.CheckpointFingerprint
	}
	if len(prev.Repos) == 0 || len(snap.Repos) == 0 {
		return
	}
	for i := range snap.Repos {
		repo := &snap.Repos[i]
		if repo.CheckpointRef != "" {
			continue
		}
		for j := range prev.Repos {
			pr := &prev.Repos[j]
			if pr.Path == repo.Path && pr.Head == repo.Head && pr.CheckpointRef != "" {
				repo.CheckpointRef = pr.CheckpointRef
				repo.CheckpointCommit = pr.CheckpointCommit
				repo.CheckpointAt = pr.CheckpointAt
				repo.CheckpointFingerprint = pr.CheckpointFingerprint
				break
			}
		}
	}
}

// checkpointRestoreScript 只把 checkpoint 相对 Bridge-Base 的 patch apply
// 到干净且 HEAD 一致的目标工作区；绝不移动 HEAD/分支、不覆盖脏工作区。
const checkpointRestoreScript = `repo="$1"; ref="$2"; base="$3"
actual=$(git -C "$repo" rev-parse HEAD 2>/dev/null) || { echo 'CKPT-RESTORE stage=head reason=no_head'; exit 10; }
if [ "$actual" != "$base" ]; then echo 'CKPT-RESTORE stage=head reason=head_mismatch'; exit 11; fi
status=$(git -C "$repo" status --porcelain -- . ':(exclude).bridge-preserve' ':(exclude).bridge-workspace-manifest.json' 2>/dev/null)
if [ -n "$status" ]; then echo 'CKPT-RESTORE stage=worktree reason=dirty_target'; exit 12; fi
git -C "$repo" fetch -q --no-tags origin "$ref" 2>/dev/null || { echo 'CKPT-RESTORE stage=fetch reason=fetch_failed'; exit 20; }
ck=$(git -C "$repo" rev-parse FETCH_HEAD 2>/dev/null) || { echo 'CKPT-RESTORE stage=fetch reason=resolve_failed'; exit 21; }
ckbase=$(git -C "$repo" log -1 --format=%B "$ck" 2>/dev/null | sed -n 's/^Bridge-Base: //p' | head -n 1)
if [ -z "$ckbase" ]; then echo 'CKPT-RESTORE stage=metadata reason=no_base_trailer'; exit 22; fi
if [ "$ckbase" != "$base" ]; then echo 'CKPT-RESTORE stage=metadata reason=base_mismatch'; exit 23; fi
base_tree=$(git -C "$repo" rev-parse "$base^{tree}" 2>/dev/null)
ck_tree=$(git -C "$repo" rev-parse "$ck^{tree}" 2>/dev/null)
if [ -n "$base_tree" ] && [ "$base_tree" = "$ck_tree" ]; then echo "CKPT-RESTORE-SKIP reason=unchanged commit=$ck"; exit 0; fi
if git -C "$repo" diff --binary "$base" "$ck" 2>/dev/null | git -C "$repo" apply --whitespace=nowarn - 2>/dev/null; then
  echo "CKPT-RESTORE-OK commit=$ck base=$base"
else
  echo 'CKPT-RESTORE stage=apply reason=apply_failed'; exit 24
fi
`

// restoreCheckpointRefOnTarget 在目标租约尝试应用指定 checkpoint ref。
func restoreCheckpointRefOnTarget(ctx context.Context, tgt isoTarget, repoPath, base, ref string) (commit string, ok bool, reason string, err error) {
	if tgt == nil {
		return "", false, "", errors.New("no target client")
	}
	if repoPath == "" || base == "" || ref == "" {
		return "", false, "missing_arg", nil
	}
	argv := []string{"/bin/sh", "-c", checkpointRestoreScript, "sh", repoPath, ref, base}
	out, code, e := isoExec(ctx, tgt, argv, "/tmp", checkpointRestoreTimeout)
	if e != nil {
		return "", false, "", e
	}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		kv := parseCheckpointKV(line)
		if strings.HasPrefix(line, "CKPT-RESTORE-OK") {
			return kv["commit"], true, "", nil
		}
		if strings.HasPrefix(line, "CKPT-RESTORE-SKIP") {
			return kv["commit"], false, "unchanged", nil
		}
		if strings.HasPrefix(line, "CKPT-RESTORE") {
			reason = kv["reason"]
			if reason == "" {
				reason = kv["stage"]
			}
			return "", false, reason, nil
		}
	}
	if reason == "" {
		reason = fmt.Sprintf("exit_%d", code)
	}
	return "", false, reason, nil
}

func uniqueCheckpointDirs(dirs ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range dirs {
		for _, d := range list {
			d = strings.TrimSpace(d)
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// restoreCheckpointIsolation 在控制面快照缺失时，按确定性 checkpoint ref
// 扫描目标显式隔离目录，尽量把租约死亡前的 dirty 态取回。
func restoreCheckpointIsolation(ctx context.Context, tgt isoTarget, trace, sid string, envPairs, explicit []string) (isoRestoreResult, error) {
	var res isoRestoreResult
	if tgt == nil {
		res.Note = unreachableIsoNote()
		return res, nil
	}
	ref, _ := checkpointRefFor(envPairs, trace, sid)
	dirs := uniqueCheckpointDirs(explicit, explicitPreserveDirs(envPairs))
	seenRepo := map[string]bool{}
	var skipReasons []string
	for _, dir := range dirs {
		repos, err := discoverSnapshotRepos(ctx, tgt, dir)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("checkpoint recovery repo discovery %s: %v", dir, err))
			continue
		}
		for _, repoPath := range repos {
			if seenRepo[repoPath] {
				continue
			}
			seenRepo[repoPath] = true
			out, code, e := isoExec(ctx, tgt, []string{"/bin/sh", "-c", `git -C "$1" rev-parse HEAD`, "sh", repoPath}, "/tmp", 15)
			if e != nil || code != 0 {
				continue
			}
			head := strings.TrimSpace(out)
			if head == "" {
				continue
			}
			commit, ok, reason, rerr := restoreCheckpointRefOnTarget(ctx, tgt, repoPath, head, ref)
			if rerr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("checkpoint recovery %s: %v", repoPath, rerr))
				continue
			}
			if ok {
				res.Restored = append(res.Restored, repoPath)
				res.Recovery = append(res.Recovery, fmt.Sprintf("checkpoint 分支恢复目录 %s（ref=%s commit=%s）", repoPath, ref, short12(commit)))
				continue
			}
			if reason != "" {
				skipReasons = append(skipReasons, reason)
			}
			// 所有 skip reason 都进 Warnings：restored=0 时迁移日志必须能
			// 定位 dirty_target/fetch_failed/base_mismatch 等具体原因，
			// 只报计数会让 flake/真丢工作都不可观测（run 52677581826）。
			if reason != "" {
				res.Warnings = append(res.Warnings, fmt.Sprintf("checkpoint recovery %s skipped: %s", repoPath, reason))
			}
		}
	}
	if len(res.Restored) > 0 {
		parts := []string{fmt.Sprintf("源租约不可达且没有可用的控制面周期快照；已从远端 checkpoint 分支（%s）恢复 dirty 态：%s", ref, strings.Join(res.Restored, "、"))}
		if len(res.Recovery) > 0 {
			parts = append(parts, "恢复指引："+strings.Join(res.Recovery, "；"))
		}
		if len(skipReasons) > 0 {
			parts = append(parts, "部分仓库未恢复原因："+strings.Join(skipReasons, ","))
		}
		res.Note = strings.Join(parts, "；")
		return res, nil
	}
	reasonText := ""
	if len(skipReasons) > 0 {
		reasonText = "（原因：" + strings.Join(skipReasons, ",") + "）"
	}
	res.Note = unreachableIsoNote() + "；远端 checkpoint 分支 " + ref + " 未能在目标租约恢复 dirty 态" + reasonText
	return res, nil
}

// restoreCheckpointOnRecovery 是迁移恢复路径的统一入口：源租约不可达且
// 控制面快照不可用时，用当前 lane 的确定性 checkpoint ref 做兜底恢复。
func (r *acpRunner) restoreCheckpointOnRecovery(ctx context.Context, tgt isoTarget) (isoRestoreResult, error) {
	if r == nil {
		return restoreCheckpointIsolation(ctx, tgt, "", "", nil, nil)
	}
	trace := ""
	if r.cfg != nil {
		trace = r.cfg.trace
	}
	return restoreCheckpointIsolation(ctx, tgt, trace, r.currentSID(), r.envPairs, r.isolationExplicitDirs())
}
