package main

// 远端工作区未提交 diff 的周期快照（P0-b：控制面 checkpoint）。
//
// 背景：acp-remote 的 gitSync 一直调用 captureGit(r.cfg.localCwd)，而生产
// 派发里的 -cwd 常是 /tmp 占位符，控制面本地不是 git 仓库 -> 永远 nil；
// 真正的会话工作区在租约的隔离目录（/tmp/lane-*、/work/*-*）。一旦租约
// 死亡/回收（kernel_dead_404），未提交 diff 与未跟踪文件全部消失，控制面
// session-git 里只剩 12-09 的旧文件。
//
// 本文件在每个 session_sync 周期里经 executor API 在租约上发现本会话的
// 隔离目录（复用 migrate_preserve_source 的发现脚本与 selectIsolationDirs
// 过滤规则，绝不抓别的 lane），抓：
//   - HEAD / 分支 / git status；
//   - 已跟踪文件的 diff HEAD（按 256KiB 封顶，超限截断并标记）；
//   - 未跟踪文件清单 + 文件内容（单文件 ≤2MiB、单会话总量 ≤32MiB，
//     条数沿用 maxPreservedUntracked=512）。
//
// 凭据、生成物、二进制、大文件不抓内容，只在 metadata.skipped 里记路径与
// 原因（只记路径不记内容）。凭据排除清单写死在 classifySnapshotPath：
// .env*、lane.env、*credential*、*secret*、*.pem/*.key/.p12/.pfx、.netrc、
// .git-credentials、id_rsa/id_ed25519、.gitconfig/gitconfig/.git/config 等。
//
// 落盘：~/.local/state/bridge/session-git/
//   - <key>.json 为最新快照（key=trace，缺省 sid；沿用旧文件名兼容）；
//   - <sid-or-key>/snapshot-<unixnano>.json 为每会话历史，按时间从新到旧
//     保留最近 gitSnapshotKeepHistory=8 份且合计不超过
//     gitSnapshotHistoryMaxBytes（默认 64MiB，env
//     BRIDGE_SESSION_GIT_HISTORY_MAX_BYTES 可调，0 关闭字节上限；最新一份
//     永不因超限删除；temp+rename 原子写，0600）。
// 失败只由调用方记日志，绝不影响 20s 会话文件同步或会话存活。
//
// 迁移恢复：源租约不可达时，migrate 流程读取该会话最新控制面快照并调用
// restoreGitSnapshotIsolation 恢复；复用 preserveGitWork 的 patch/HEAD
// 一致才 apply 逻辑，HEAD 不一致/截断/无 .git 时只在目标
// .bridge-preserve/<trace>/ 保留 patch+未跟踪文件并写进 continue prompt。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	"github.com/stickland1101/bridge/internal/client"
)

const (
	// 默认 90s（任务要求 60-120s 可调；env BRIDGE_SESSION_GIT_INTERVAL，
	// 支持 Go duration 或纯秒数）。
	defaultRemoteGitSnapshotInterval = 90 * time.Second
	remoteGitSnapshotTimeout         = 45 * time.Second
	// diff 单仓库封顶沿用既有 gitSnapshotMaxDiff=256KiB。
	// 未跟踪内容总量 32MiB：远小于迁移整目录 tar 的 128MiB 上限（tar 是
	// 迁移瞬时暂存，而周期快照按会话保留历史且落在控制面持久盘，必须更保守）。
	gitSnapshotMaxUntrackedContent = 32 << 20
	gitSnapshotMaxUntrackedFile    = 2 << 20
	gitSnapshotKeepHistory         = 8
	// 每会话历史表观字节上限：单会话最多 8 份、每份未跟踪内容可到
	// 32MiB，仅按份数裁剪时单会话可长期占 ~256MiB。默认 64MiB 与
	// deploy/disk-retention-policy.json session_git.history_max_bytes 对齐。
	gitSnapshotHistoryMaxBytes int64 = 64 << 20
	gitSnapshotVersion               = 2
)

// snapshotSkipped 记录被跳过内容（只记路径/原因/大小，不记内容）。
type snapshotSkipped struct {
	Repo   string `json:"repo,omitempty"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Size   int64  `json:"size,omitempty"`
}

// snapshotFile 是一个未跟踪文本文件的内容（凭据/二进制/大文件不会进来）。
type snapshotFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Size    int64  `json:"size"`
	Mode    int64  `json:"mode,omitempty"`
}

// snapshotRepo 是隔离目录内单个 git 仓库的快照。
type snapshotRepo struct {
	Path               string            `json:"path"`
	Head               string            `json:"head"`
	Branch             string            `json:"branch,omitempty"`
	Dirty              bool              `json:"dirty"`
	StatusLines        int               `json:"status_lines,omitempty"`
	DiffStat           string            `json:"diff_stat,omitempty"`
	Diff               string            `json:"diff,omitempty"`
	DiffTruncated      bool              `json:"diff_truncated,omitempty"`
	Untracked          []string          `json:"untracked,omitempty"`
	UntrackedTruncated bool              `json:"untracked_truncated,omitempty"`
	UntrackedContents  []snapshotFile    `json:"untracked_contents,omitempty"`
	Skipped            []snapshotSkipped `json:"skipped,omitempty"`
	IsWorktree         bool              `json:"is_worktree,omitempty"`
	GitDir             string            `json:"git_dir,omitempty"`
	// 周期 checkpoint 自动推支状态（由 session_checkpoint.go 写入）。
	CheckpointRef         string `json:"checkpoint_ref,omitempty"`
	CheckpointCommit      string `json:"checkpoint_commit,omitempty"`
	CheckpointAt          int64  `json:"checkpoint_at,omitempty"`
	CheckpointFingerprint string `json:"checkpoint_fingerprint,omitempty"`
	// checkpointPaths 是本次快照中通过凭据/大文件/二进制过滤的安全改动
	// 路径（不落盘，仅供同轮 checkpoint push 使用）。
	checkpointPaths []string
}

// snapshotExecer 是抓远端快照需要的最小能力（*client.Client 满足）。
type snapshotExecer interface {
	Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error)
}

// execEventText 兼容真实 executor（out 事件 D 为 base64）与旧单测 fake
// （Event{D: 明文}）。真实 server 发 T="out"；fake 多数不设 T，退回明文。
func execEventText(ev client.Event) []byte {
	if ev.D == "" {
		return nil
	}
	switch ev.T {
	case "out", "err":
		if b, err := base64.StdEncoding.DecodeString(ev.D); err == nil {
			return b
		}
		return []byte(ev.D)
	case "":
		// 旧单测 fake 直接塞明文 D。
		return []byte(ev.D)
	default:
		return nil
	}
}

func snapshotExec(ctx context.Context, ex snapshotExecer, argv []string, cwd string, timeoutS int) (string, int, error) {
	var out strings.Builder
	code, err := ex.Exec(ctx, client.ExecReq{Argv: argv, Cwd: cwd, TimeoutS: timeoutS},
		func(ev client.Event) {
			if b := execEventText(ev); len(b) > 0 {
				out.Write(b)
			}
		})
	return out.String(), code, err
}

func sessionGitIntervalFromEnv(getenv func(string) string) time.Duration {
	for _, k := range []string{"BRIDGE_SESSION_GIT_INTERVAL", "BRIDGE_SESSION_GIT_SNAPSHOT_INTERVAL"} {
		v := strings.TrimSpace(getenv(k))
		if v == "" {
			continue
		}
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return defaultRemoteGitSnapshotInterval
}

// —— 路径排除/跳过规则（纯函数）————————————————————————

func isCredentialSnapshotPath(low, base string) bool {
	if strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".env") ||
		base == "lane.env" || strings.HasPrefix(base, "lane.env.") {
		return true
	}
	if strings.Contains(low, "credential") || strings.Contains(low, "secret") {
		return true
	}
	for _, suf := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".git-credentials"} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	switch base {
	case "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "authorized_keys", ".netrc", ".npmrc", ".pypirc", ".htpasswd", ".gitconfig", "gitconfig":
		return true
	}
	if strings.HasSuffix(base, ".gitconfig") || (base == "config" && strings.Contains(low, "/.git/")) {
		return true
	}
	if strings.Contains(low, "/.git/config") || strings.HasPrefix(low, ".git/config") {
		return true
	}
	return false
}

func isGeneratedSnapshotPath(low, base string) bool {
	for _, seg := range strings.Split(low, "/") {
		switch seg {
		case "node_modules", ".venv", "venv", "__pycache__", ".pytest_cache", ".mypy_cache",
			".cache", "dist", "build", "target", ".next", ".nuxt", "coverage", ".tox", "vendor":
			return true
		}
	}
	for _, suf := range []string{".min.js", ".min.css", ".map", ".pyc", ".pyo", ".class", ".jar", ".war",
		".o", ".obj", ".lo", ".la", ".so", ".dylib", ".dll", ".exe", ".log", ".tmp", ".swp", ".swo", "~"} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	return false
}

func isBinarySnapshotExt(base string) bool {
	for _, suf := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".pdf",
		".zip", ".gz", ".tgz", ".tar", ".bz2", ".xz", ".7z", ".rar",
		".woff", ".woff2", ".ttf", ".otf", ".eot", ".mp3", ".mp4", ".mov", ".avi", ".wav", ".flac",
		".sqlite", ".sqlite3", ".db", ".wasm", ".bin", ".dat"} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	return false
}

// isBridgeSelfSnapshotPath 识别控制面自身在工作区里生成的自引用目录/文件：
// 这类路径若被周期快照递归收录，会把上一轮恢复/保留产物重新抓回，
// 形成 .bridge-preserve -> 快照 -> .bridge-preserve 的自我膨胀。
// 只排除 bridge 自身的产物，不碰用户文件。
func isBridgeSelfSnapshotPath(rel string) bool {
	rel = strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "./")
	if rel == "" {
		return false
	}
	parts := strings.SplitN(rel, "/", 2)
	switch parts[0] {
	case ".bridge-preserve":
		return true
	case ".bridge-workspace-manifest.json":
		return true
	}
	return false
}

// classifySnapshotPath 返回跳过原因；空串表示可以抓内容（仍需过二进制检测）。
func classifySnapshotPath(rel string, size int64) string {
	rel = strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "./")
	low := strings.ToLower(rel)
	base := path.Base(low)
	if isCredentialSnapshotPath(low, base) {
		return "credential"
	}
	if isGeneratedSnapshotPath(low, base) {
		return "generated"
	}
	if isBinarySnapshotExt(base) {
		return "binary"
	}
	if size > gitSnapshotMaxUntrackedFile {
		return "large"
	}
	return ""
}

func isBinaryContent(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

// —— 远端抓取 ————————————————————————————————————

type snapshotRepoMeta struct {
	Head        string
	Branch      string
	GitDir      string
	StatusLines int
	Status      []string
	Untracked   []string
	UntrackedSz map[string]int64
	Tracked     []string
	TrackedSz   map[string]int64
	Numstat     map[string]bool // path -> binary
}

const snapshotRepoMetaScript = `
cd "$1" 2>/dev/null || exit 3
echo "@HEAD"; git rev-parse HEAD 2>/dev/null
echo "@BRANCH"; git rev-parse --abbrev-ref HEAD 2>/dev/null
echo "@GITDIR"; git rev-parse --absolute-git-dir 2>/dev/null
echo "@STATUS"; git status --porcelain=v1 --untracked-files=normal -- . ':(exclude).bridge-preserve' ':(exclude).bridge-preserve/**' ':(exclude).bridge-workspace-manifest.json' 2>/dev/null
echo "@UNTRACKED"; git ls-files --others --exclude-standard -- . ':(exclude).bridge-preserve' ':(exclude).bridge-preserve/**' ':(exclude).bridge-workspace-manifest.json' 2>/dev/null
echo "@UNTRACKED_SIZES"
git ls-files --others --exclude-standard -- . ':(exclude).bridge-preserve' ':(exclude).bridge-preserve/**' ':(exclude).bridge-workspace-manifest.json' 2>/dev/null | while IFS= read -r f; do
  [ -n "$f" ] || continue
  sz=$(stat -c %s -- "$f" 2>/dev/null || wc -c < "$f" 2>/dev/null || echo 0)
  printf '%s\t%s\n' "$sz" "$f"
done
echo "@TRACKED"; git diff --name-only HEAD 2>/dev/null
echo "@TRACKED_SIZES"
git diff --name-only HEAD 2>/dev/null | while IFS= read -r f; do
  [ -n "$f" ] || continue
  sz=0
  [ -f "$f" ] && sz=$(stat -c %s -- "$f" 2>/dev/null || wc -c < "$f" 2>/dev/null || echo 0)
  printf '%s\t%s\n' "$sz" "$f"
done
echo "@NUMSTAT"; git diff --numstat HEAD 2>/dev/null
echo "@END"`

func parseSnapshotRepoMeta(out string) *snapshotRepoMeta {
	meta := &snapshotRepoMeta{
		UntrackedSz: map[string]int64{},
		TrackedSz:   map[string]int64{},
		Numstat:     map[string]bool{},
	}
	section := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch line {
		case "@HEAD", "@BRANCH", "@GITDIR", "@STATUS", "@UNTRACKED", "@UNTRACKED_SIZES",
			"@TRACKED", "@TRACKED_SIZES", "@NUMSTAT", "@END":
			section = line
			continue
		}
		switch section {
		case "@HEAD":
			if meta.Head == "" && strings.TrimSpace(line) != "" {
				meta.Head = strings.TrimSpace(line)
			}
		case "@BRANCH":
			if meta.Branch == "" && strings.TrimSpace(line) != "" {
				meta.Branch = strings.TrimSpace(line)
			}
		case "@GITDIR":
			if meta.GitDir == "" && strings.TrimSpace(line) != "" {
				meta.GitDir = strings.TrimSpace(line)
			}
		case "@STATUS":
			if strings.TrimSpace(line) != "" {
				meta.Status = append(meta.Status, line)
			}
		case "@UNTRACKED":
			if s := strings.TrimSpace(line); s != "" {
				meta.Untracked = append(meta.Untracked, s)
			}
		case "@UNTRACKED_SIZES":
			if sz, p, ok := parseSizePathLine(line); ok {
				meta.UntrackedSz[p] = sz
			}
		case "@TRACKED":
			if s := strings.TrimSpace(line); s != "" {
				meta.Tracked = append(meta.Tracked, s)
			}
		case "@TRACKED_SIZES":
			if sz, p, ok := parseSizePathLine(line); ok {
				meta.TrackedSz[p] = sz
			}
		case "@NUMSTAT":
			fields := strings.Split(line, "\t")
			if len(fields) >= 3 {
				p := strings.TrimSpace(fields[2])
				if p != "" {
					meta.Numstat[p] = strings.TrimSpace(fields[0]) == "-" && strings.TrimSpace(fields[1]) == "-"
				}
			}
		}
	}
	meta.StatusLines = len(meta.Status)
	return meta
}

func parseSizePathLine(line string) (int64, string, bool) {
	i := strings.IndexByte(line, '\t')
	if i <= 0 {
		return 0, "", false
	}
	sz, err := strconv.ParseInt(strings.TrimSpace(line[:i]), 10, 64)
	if err != nil {
		return 0, "", false
	}
	p := strings.TrimSpace(line[i+1:])
	if p == "" {
		return 0, "", false
	}
	return sz, p, true
}

func discoverSnapshotRepos(ctx context.Context, ex snapshotExecer, dir string) ([]string, error) {
	out, code, err := snapshotExec(ctx, ex, []string{"/bin/sh", "-c", `
for r in "$1" "$1"/*/; do
  [ -e "$r/.git" ] || continue
  printf 'REPO\t%s\n' "${r%/}"
done`, "sh", dir}, "/tmp", 15)
	if err != nil {
		return nil, err
	}
	if code != 0 && strings.TrimSpace(out) == "" {
		return nil, fmt.Errorf("repo discovery exit %d", code)
	}
	var repos []string
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "REPO\t")
		if !ok {
			continue
		}
		if rp := strings.TrimSpace(rest); rp != "" {
			repos = append(repos, rp)
		}
	}
	return repos, nil
}

func captureRemoteRepoSnapshot(ctx context.Context, ex snapshotExecer, repoPath string) (*snapshotRepo, error) {
	out, code, err := snapshotExec(ctx, ex,
		[]string{"/bin/sh", "-c", snapshotRepoMetaScript, "sh", repoPath}, "/tmp", 20)
	if err != nil {
		return nil, err
	}
	if code != 0 && strings.TrimSpace(out) == "" {
		return nil, fmt.Errorf("repo meta exit %d", code)
	}
	meta := parseSnapshotRepoMeta(out)
	if meta.Head == "" {
		return nil, fmt.Errorf("repo %s has no HEAD", repoPath)
	}
	repo := &snapshotRepo{
		Path:        repoPath,
		Head:        meta.Head,
		Branch:      meta.Branch,
		StatusLines: meta.StatusLines,
		Dirty:       meta.StatusLines > 0,
		IsWorktree:  strings.Contains(meta.GitDir, "/worktrees/") || strings.Contains(meta.GitDir, ".git/worktrees"),
		GitDir:      meta.GitDir,
	}
	// 已跟踪改动：先按排除清单/二进制/大文件筛选，再只对允许路径拿 diff。
	var diffPaths []string
	for _, p := range meta.Tracked {
		if isBridgeSelfSnapshotPath(p) {
			continue
		}
		sz := meta.TrackedSz[p]
		if reason := classifySnapshotPath(p, sz); reason != "" {
			repo.Skipped = append(repo.Skipped, snapshotSkipped{Path: p, Reason: reason, Size: sz})
			continue
		}
		if meta.Numstat[p] {
			repo.Skipped = append(repo.Skipped, snapshotSkipped{Path: p, Reason: "binary", Size: sz})
			continue
		}
		diffPaths = append(diffPaths, p)
	}
	if len(diffPaths) > 0 {
		script := `repo="$1"; shift
printf '@STAT\n'
git -C "$repo" diff HEAD --stat -- "$@" 2>/dev/null | head -c 8192
printf '\n@ENDSTAT\n'
git -C "$repo" diff HEAD -- "$@" 2>/dev/null | head -c ` + strconv.Itoa(gitSnapshotMaxDiff+1) + `
printf '\n@ENDDIFF\n'`
		argv := append([]string{"/bin/sh", "-c", script, "sh", repoPath}, diffPaths...)
		dout, dcode, derr := snapshotExec(ctx, ex, argv, "/tmp", 25)
		if derr != nil || (dcode != 0 && dout == "") {
			return nil, fmt.Errorf("diff capture %s: err=%v exit=%d", repoPath, derr, dcode)
		}
		repo.DiffStat = extractBetween(dout, "@STAT\n", "\n@ENDSTAT")
		diff := extractBetween(dout, "@ENDSTAT\n", "\n@ENDDIFF")
		if len(diff) > gitSnapshotMaxDiff {
			diff = diff[:gitSnapshotMaxDiff]
			repo.DiffTruncated = true
			repo.Skipped = append(repo.Skipped, snapshotSkipped{
				Path: repoPath, Reason: "diff_truncated_at_256KiB_cap", Size: int64(len(diff))})
		}
		repo.Diff = diff
	}
	if repo.Diff != "" || len(repo.Untracked) > 0 {
		repo.Dirty = true
	}

	// 未跟踪清单 + 内容。
	var fetchPaths []string
	var total int64
	for i, p := range meta.Untracked {
		if i >= maxPreservedUntracked {
			repo.UntrackedTruncated = true
			repo.Skipped = append(repo.Skipped, snapshotSkipped{Path: "*", Reason: "untracked_list_truncated_at_512"})
			break
		}
		if isBridgeSelfSnapshotPath(p) {
			continue
		}
		repo.Untracked = append(repo.Untracked, p)
		sz := meta.UntrackedSz[p]
		if reason := classifySnapshotPath(p, sz); reason != "" {
			repo.Skipped = append(repo.Skipped, snapshotSkipped{Path: p, Reason: reason, Size: sz})
			continue
		}
		if total+sz > gitSnapshotMaxUntrackedContent {
			repo.Skipped = append(repo.Skipped, snapshotSkipped{Path: p, Reason: "untracked_total_cap_32MiB", Size: sz})
			continue
		}
		total += sz
		fetchPaths = append(fetchPaths, p)
	}
	if len(fetchPaths) > 0 {
		contents, skipped := fetchUntrackedContents(ctx, ex, repoPath, fetchPaths, meta.UntrackedSz)
		repo.UntrackedContents = contents
		repo.Skipped = append(repo.Skipped, skipped...)
	}
	if len(repo.Untracked) > 0 || len(repo.UntrackedContents) > 0 {
		repo.Dirty = true
	}
	// 只有已通过 classifySnapshotPath 过滤的安全路径才允许进 checkpoint。
	safePaths := map[string]bool{}
	for _, p := range diffPaths {
		if rel, ok := safeRelPath(p); ok && rel != "" {
			safePaths[rel] = true
		}
	}
	for _, f := range repo.UntrackedContents {
		if rel, ok := safeRelPath(f.Path); ok && rel != "" {
			safePaths[rel] = true
		}
	}
	paths := make([]string, 0, len(safePaths))
	for p := range safePaths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if len(paths) > maxCheckpointPaths {
		paths = paths[:maxCheckpointPaths]
	}
	repo.checkpointPaths = paths
	return repo, nil
}

func extractBetween(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return ""
	}
	s = s[i+len(start):]
	j := strings.Index(s, end)
	if j < 0 {
		return strings.TrimRight(s, "\n")
	}
	return s[:j]
}

const fetchUntrackedScript = `
cd "$1" 2>/dev/null || exit 3
shift
for f in "$@"; do
  [ -f "$f" ] || continue
  m=$(stat -c %a -- "$f" 2>/dev/null || echo 644)
  b=$(base64 < "$f" 2>/dev/null | tr -d '\n')
  printf 'FILE\t%s\t%s\t%s\n' "$f" "$m" "$b"
done`

func fetchUntrackedContents(ctx context.Context, ex snapshotExecer, repoPath string, paths []string, sizes map[string]int64) ([]snapshotFile, []snapshotSkipped) {
	var files []snapshotFile
	var skipped []snapshotSkipped
	// 按单批原始字节 ≤2MiB 分批，避免超过 executor 8MiB 输出上限。
	for i := 0; i < len(paths); {
		j := i
		var batchBytes int64
		for j < len(paths) {
			sz := sizes[paths[j]]
			if j > i && batchBytes+sz > 2<<20 {
				break
			}
			batchBytes += sz
			j++
		}
		batch := paths[i:j]
		if len(batch) == 0 {
			break
		}
		argv := append([]string{"/bin/sh", "-c", fetchUntrackedScript, "sh", repoPath}, batch...)
		out, _, err := snapshotExec(ctx, ex, argv, "/tmp", 30)
		if err != nil {
			for _, p := range batch {
				skipped = append(skipped, snapshotSkipped{Path: p, Reason: "fetch_failed", Size: sizes[p]})
			}
			i = j
			continue
		}
		seen := map[string]bool{}
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimRight(line, "\r")
			rest, ok := strings.CutPrefix(line, "FILE\t")
			if !ok {
				continue
			}
			parts := strings.SplitN(rest, "\t", 3)
			if len(parts) < 3 {
				continue
			}
			p, modeStr, b64 := parts[0], parts[1], parts[2]
			data, derr := base64.StdEncoding.DecodeString(b64)
			if derr != nil {
				skipped = append(skipped, snapshotSkipped{Path: p, Reason: "decode_failed", Size: sizes[p]})
				seen[p] = true
				continue
			}
			if isBinaryContent(data) {
				skipped = append(skipped, snapshotSkipped{Path: p, Reason: "binary", Size: int64(len(data))})
				seen[p] = true
				continue
			}
			mode, _ := strconv.ParseInt(modeStr, 8, 64)
			files = append(files, snapshotFile{Path: p, Content: string(data), Size: int64(len(data)), Mode: mode})
			seen[p] = true
		}
		for _, p := range batch {
			if !seen[p] {
				skipped = append(skipped, snapshotSkipped{Path: p, Reason: "not_emitted", Size: sizes[p]})
			}
		}
		i = j
	}
	return files, skipped
}

// captureRemoteGitSnapshot 是本会话隔离目录的远端快照入口。
func captureRemoteGitSnapshot(ctx context.Context, ex snapshotExecer, trace, sid string, explicit []string, sessionStart time.Time) (*gitSnapshot, error) {
	if ex == nil {
		return nil, fmt.Errorf("nil executor")
	}
	argv := append([]string{"/bin/sh", "-c", isolationDiscoveryScript, "sh"}, explicit...)
	out, code, err := snapshotExec(ctx, ex, argv, "/tmp", 30)
	if err != nil {
		return nil, err
	}
	if code != 0 && strings.TrimSpace(out) == "" {
		return nil, fmt.Errorf("isolation discovery exit %d", code)
	}
	cands := selectIsolationDirs(parseIsolationDiscovery(out), trace, explicit, sessionStart, maxIsolationDirs)
	if len(cands) == 0 {
		return nil, nil
	}
	snap := &gitSnapshot{
		Version: gitSnapshotVersion, SID: sid, Trace: trace,
		Source: "remote-executor", At: time.Now().Unix(),
	}
	for _, cand := range cands {
		snap.Dirs = append(snap.Dirs, cand.Path)
		repos, rerr := discoverSnapshotRepos(ctx, ex, cand.Path)
		if rerr != nil {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("isolation dir %s: repo discovery failed: %v", cand.Path, rerr))
			continue
		}
		if len(repos) > maxIsolationReposPerDir {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("isolation dir %s: %d repos, only first %d captured", cand.Path, len(repos), maxIsolationReposPerDir))
			repos = repos[:maxIsolationReposPerDir]
		}
		for _, rp := range repos {
			repo, cerr := captureRemoteRepoSnapshot(ctx, ex, rp)
			if cerr != nil {
				snap.Warnings = append(snap.Warnings, fmt.Sprintf("repo %s: %v", rp, cerr))
				continue
			}
			snap.Repos = append(snap.Repos, *repo)
			for i := range repo.Skipped {
				sk := repo.Skipped[i]
				sk.Repo = rp
				snap.Skipped = append(snap.Skipped, sk)
			}
			if repo.Dirty {
				snap.Dirty = true
			}
		}
	}
	if len(snap.Repos) == 0 {
		return nil, fmt.Errorf("no git repos captured in isolation dirs %v (warnings=%s)", snap.Dirs, strings.Join(snap.Warnings, "; "))
	}
	// 顶层兼容字段取第一个仓库（单仓场景与旧 gitSnapshot 完全同形）。
	primary := snap.Repos[0]
	snap.Root = primary.Path
	snap.Head = primary.Head
	snap.Branch = primary.Branch
	snap.DiffStat = primary.DiffStat
	snap.Diff = primary.Diff
	snap.Truncated = primary.DiffTruncated
	snap.Untracked = append([]string(nil), primary.Untracked...)
	snap.UntrackedTruncated = primary.UntrackedTruncated
	snap.UntrackedContents = append([]snapshotFile(nil), primary.UntrackedContents...)
	return snap, nil
}

// —— 落盘/读取（按会话隔离 + 原子写 + 最近 N 份）————————————

func sessionGitDirPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("no home dir")
	}
	return filepath.Join(home, ".local", "state", "bridge", "session-git"), nil
}

func snapshotFileKey(trace, sid string) string {
	name := trace
	if name == "" {
		name = sid
	}
	if name == "" {
		name = "unknown"
	}
	return sanitizeTraceForPath(name)
}

func sessionSnapshotHistoryKey(trace, sid string) string {
	if sid != "" {
		return sanitizeTraceForPath(sid)
	}
	return snapshotFileKey(trace, sid)
}

func writeJSONAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".snap-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func snapshotHistoryMaxBytes() int64 {
	raw := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_GIT_HISTORY_MAX_BYTES"))
	if raw == "" {
		return gitSnapshotHistoryMaxBytes
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return gitSnapshotHistoryMaxBytes
	}
	return v
}

func pruneSnapshotHistory(dir string, keep int) {
	pruneSnapshotHistoryBudget(dir, keep, snapshotHistoryMaxBytes())
}

type snapshotHistoryFile struct {
	name string
	size int64
}

// pruneSnapshotHistoryBudget 从新到旧连续保留：最多 keep 份且合计不超过
// maxBytes（maxBytes<=0 只按份数；最新一份即使单份超预算也保留）。
func pruneSnapshotHistoryBudget(dir string, keep int, maxBytes int64) {
	if keep <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var files []snapshotHistoryFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "snapshot-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var size int64
		if info, ierr := e.Info(); ierr == nil {
			size = info.Size()
		}
		files = append(files, snapshotHistoryFile{name: e.Name(), size: size})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	protected := make(map[string]bool)
	kept := 0
	var keptBytes int64
	for i := len(files) - 1; i >= 0; i-- {
		if kept >= keep {
			break
		}
		if kept > 0 && maxBytes > 0 && keptBytes+files[i].size > maxBytes {
			break
		}
		protected[files[i].name] = true
		kept++
		keptBytes += files[i].size
	}
	for _, f := range files {
		if !protected[f.name] {
			_ = os.Remove(filepath.Join(dir, f.name))
		}
	}
}

// snapshotStoreMode 决定 session-git 快照落盘格式。默认 off：完全沿用
// 旧明文 JSON 路径。shadow 只观测并打真实日志，不改变落盘；on 才写
// 去重对象 + zstd + 引用文件。任何未知 env 值都回 off（逃生开关）。
type snapshotStoreMode int

const (
	snapshotStoreOff snapshotStoreMode = iota
	snapshotStoreShadow
	snapshotStoreOn
)

const (
	snapshotDedupZstdEnv = "BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD"
	snapshotRefVersion   = 3
	snapshotRefEncoding  = "zstd"
)

func (m snapshotStoreMode) String() string {
	switch m {
	case snapshotStoreShadow:
		return "shadow"
	case snapshotStoreOn:
		return "on"
	default:
		return "off"
	}
}

func snapshotStoreModeFromEnv(getenv func(string) string) snapshotStoreMode {
	switch strings.ToLower(strings.TrimSpace(getenv(snapshotDedupZstdEnv))) {
	case "shadow", "compare":
		return snapshotStoreShadow
	case "on", "1", "true", "yes", "zstd", "dedup":
		return snapshotStoreOn
	default:
		// 空、off/0/false 以及任何拼错的值都回默认关闭。
		return snapshotStoreOff
	}
}

// snapshotWriteStats 是一次落盘的字节账，shadow 行由调用方写进真实日志。
type snapshotWriteStats struct {
	Mode                snapshotStoreMode
	RawBytes            int64
	ZstdBytes           int64
	LegacyWriteBytes    int64
	ProjectedWriteBytes int64
	DedupHit            bool
	ShadowLine          string
	Fallback            string
}

// snapshotRef 是 v3 引用文件：真正的快照在同目录 objects/<sha256>.json.zst。
// 引用文件保持明文 JSON，reader 与 retention 至少能安全识别/保守保留。
type snapshotRef struct {
	Version     int    `json:"v"`
	Encoding    string `json:"enc"`
	Ref         string `json:"ref"`
	At          int64  `json:"at"`
	RawBytes    int64  `json:"raw_bytes"`
	StoredBytes int64  `json:"stored_bytes"`
	Trace       string `json:"trace,omitempty"`
	SID         string `json:"sid,omitempty"`
}

func snapshotObjectPath(histDir, ref string) string {
	return filepath.Join(histDir, "objects", ref+".json.zst")
}

func zstdEncode(data []byte) ([]byte, error) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer enc.Close()
	return enc.EncodeAll(data, nil), nil
}

func zstdDecode(data []byte) ([]byte, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	return dec.DecodeAll(data, nil)
}

// canonicalSnapshotPayload 把易变的 At 清零后序列化：相同工作区内容跨周期
// 复用同一个对象；At 由引用文件携带。
func canonicalSnapshotPayload(snap *gitSnapshot) ([]byte, string, error) {
	clone := *snap
	clone.At = 0
	data, err := json.Marshal(&clone)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]), nil
}

func validSnapshotRefHash(ref string) bool {
	if len(ref) != sha256.Size*2 {
		return false
	}
	for _, c := range ref {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func parseSnapshotRef(data []byte) (*snapshotRef, bool) {
	var ref snapshotRef
	if json.Unmarshal(data, &ref) != nil {
		return nil, false
	}
	if ref.Version != snapshotRefVersion || !validSnapshotRefHash(ref.Ref) || ref.Encoding != snapshotRefEncoding {
		return nil, false
	}
	return &ref, true
}

func writeLegacyGitSnapshot(dir, trace, sid string, data []byte) (string, int64, error) {
	line := append(append([]byte(nil), data...), '\n')
	latest := filepath.Join(dir, snapshotFileKey(trace, sid)+".json")
	if err := writeJSONAtomic(latest, line); err != nil {
		return latest, 0, err
	}
	histDir := filepath.Join(dir, sessionSnapshotHistoryKey(trace, sid))
	histName := fmt.Sprintf("snapshot-%020d.json", time.Now().UnixNano())
	_ = writeJSONAtomic(filepath.Join(histDir, histName), line)
	pruneSnapshotHistory(histDir, gitSnapshotKeepHistory)
	pruneSnapshotObjects(histDir, latest)
	return latest, int64(2 * len(line)), nil
}

func writeDedupZstdGitSnapshot(dir, trace, sid string, snap *gitSnapshot) (snapshotWriteStats, error) {
	stats := snapshotWriteStats{Mode: snapshotStoreOn}
	payload, ref, err := canonicalSnapshotPayload(snap)
	if err != nil {
		return stats, err
	}
	stats.RawBytes = int64(len(payload))
	histDir := filepath.Join(dir, sessionSnapshotHistoryKey(trace, sid))
	objPath := snapshotObjectPath(histDir, ref)
	latest := filepath.Join(dir, snapshotFileKey(trace, sid)+".json")
	// 工作区指纹未变：ref 相同且对象已存在时，连引用文件都不重写（零写入）。
	if raw, rerr := os.ReadFile(latest); rerr == nil {
		if oldRef, ok := parseSnapshotRef(raw); ok && oldRef.Ref == ref {
			if info, serr := os.Stat(objPath); serr == nil {
				stats.DedupHit = true
				stats.ZstdBytes = info.Size()
				if oldRef.StoredBytes > 0 {
					stats.ZstdBytes = oldRef.StoredBytes
				}
				return stats, nil
			}
		}
	}
	var stored int64
	if info, statErr := os.Stat(objPath); statErr == nil {
		stats.DedupHit = true
		stored = info.Size()
	} else {
		compressed, cerr := zstdEncode(payload)
		if cerr != nil {
			return stats, cerr
		}
		if werr := writeJSONAtomic(objPath, compressed); werr != nil {
			return stats, werr
		}
		stored = int64(len(compressed))
	}
	stats.ZstdBytes = stored
	refDoc := snapshotRef{
		Version: snapshotRefVersion, Encoding: snapshotRefEncoding, Ref: ref,
		At: snap.At, RawBytes: int64(len(payload)), StoredBytes: stored,
		Trace: snap.Trace, SID: snap.SID,
	}
	refData, err := json.Marshal(&refDoc)
	if err != nil {
		return stats, err
	}
	line := append(refData, '\n')
	if err := writeJSONAtomic(latest, line); err != nil {
		return stats, err
	}
	histName := fmt.Sprintf("snapshot-%020d.json", time.Now().UnixNano())
	_ = writeJSONAtomic(filepath.Join(histDir, histName), line)
	pruneSnapshotHistory(histDir, gitSnapshotKeepHistory)
	pruneSnapshotObjects(histDir, latest)
	stats.ProjectedWriteBytes = int64(2 * len(line))
	if !stats.DedupHit {
		stats.ProjectedWriteBytes += stored
	}
	return stats, nil
}

func shadowSnapshotStats(dir, trace, sid string, snap *gitSnapshot, legacyBytes int64) snapshotWriteStats {
	stats := snapshotWriteStats{Mode: snapshotStoreShadow, LegacyWriteBytes: legacyBytes}
	payload, ref, err := canonicalSnapshotPayload(snap)
	if err != nil {
		return stats
	}
	stats.RawBytes = int64(len(payload))
	compressed, err := zstdEncode(payload)
	if err != nil {
		return stats
	}
	stats.ZstdBytes = int64(len(compressed))
	histDir := filepath.Join(dir, sessionSnapshotHistoryKey(trace, sid))
	if _, err := os.Stat(snapshotObjectPath(histDir, ref)); err == nil {
		stats.DedupHit = true
	}
	refDoc := snapshotRef{
		Version: snapshotRefVersion, Encoding: snapshotRefEncoding, Ref: ref,
		At: snap.At, RawBytes: int64(len(payload)), StoredBytes: stats.ZstdBytes,
		Trace: snap.Trace, SID: snap.SID,
	}
	refData, _ := json.Marshal(&refDoc)
	projected := int64(2 * (len(refData) + 1))
	if !stats.DedupHit {
		projected += stats.ZstdBytes
	}
	stats.ProjectedWriteBytes = projected
	saved := legacyBytes - projected
	pct := 0.0
	if legacyBytes > 0 {
		pct = float64(saved) * 100 / float64(legacyBytes)
	}
	stats.ShadowLine = fmt.Sprintf(
		"SESSION-GIT-DEDUP-SHADOW trace=%s sid=%s raw_bytes=%d zstd_bytes=%d legacy_write_bytes=%d projected_write_bytes=%d saved_bytes=%d saved_pct=%.1f dedup_hit=%t mode=shadow",
		trace, sid, stats.RawBytes, stats.ZstdBytes, legacyBytes, projected, saved, pct, stats.DedupHit)
	return stats
}

// pruneSnapshotObjects 只保留仍被 latest 或历史引用文件指到的对象。
// retention 目前不认 v3 引用（会保守保留），因此正常路径不会出现外部
// 删除引用后留下孤儿对象；万一有，下一次写入即回收。
func pruneSnapshotObjects(histDir, latestPath string) {
	objectsDir := filepath.Join(histDir, "objects")
	entries, err := os.ReadDir(objectsDir)
	if err != nil {
		return
	}
	refs := map[string]bool{}
	add := func(path string) {
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return
		}
		if ref, ok := parseSnapshotRef(raw); ok {
			refs[ref.Ref] = true
		}
	}
	add(latestPath)
	if histEntries, herr := os.ReadDir(histDir); herr == nil {
		for _, e := range histEntries {
			if e.IsDir() || !strings.HasPrefix(e.Name(), "snapshot-") || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			add(filepath.Join(histDir, e.Name()))
		}
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json.zst") {
			continue
		}
		ref := strings.TrimSuffix(e.Name(), ".json.zst")
		if !refs[ref] {
			_ = os.Remove(filepath.Join(objectsDir, e.Name()))
		}
	}
}

// writeGitSnapshot 把快照原子写到控制面 session-git。保留旧 <trace>.json
// 最新文件兼容路径；同时按会话 sid 保留最近 N 份带时间戳历史。
// 默认（off）行为与旧实现一致；v3 去重/zstd 仅在显式开启时生效。
func writeGitSnapshot(trace, sid string, snap *gitSnapshot) snapshotWriteStats {
	stats := snapshotWriteStats{Mode: snapshotStoreModeFromEnv(os.Getenv)}
	if snap == nil {
		return stats
	}
	dir, err := sessionGitDirPath()
	if err != nil {
		return stats
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return stats
	}
	if snap.Trace == "" {
		snap.Trace = trace
	}
	if snap.SID == "" {
		snap.SID = sid
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return stats
	}
	stats.RawBytes = int64(len(data))
	switch stats.Mode {
	case snapshotStoreOn:
		res, werr := writeDedupZstdGitSnapshot(dir, trace, sid, snap)
		if werr == nil {
			return res
		}
		_, written, lerr := writeLegacyGitSnapshot(dir, trace, sid, data)
		res.Mode = snapshotStoreOn
		res.Fallback = werr.Error()
		res.LegacyWriteBytes = written
		if lerr != nil {
			res.Fallback += "; legacy:" + lerr.Error()
		}
		return res
	case snapshotStoreShadow:
		_, written, lerr := writeLegacyGitSnapshot(dir, trace, sid, data)
		if lerr != nil {
			stats.Fallback = lerr.Error()
			return stats
		}
		return shadowSnapshotStats(dir, trace, sid, snap, written)
	default:
		_, _, _ = writeLegacyGitSnapshot(dir, trace, sid, data)
		return stats
	}
}

// latestControlPlaneSnapshot 读取本会话最新的控制面快照，返回快照与文件路径。
func latestControlPlaneSnapshot(trace, sid string) (*gitSnapshot, string) {
	dir, err := sessionGitDirPath()
	if err != nil {
		return nil, ""
	}
	var paths []string
	if trace != "" {
		paths = append(paths, filepath.Join(dir, snapshotFileKey(trace, "")+".json"))
	}
	if sid != "" {
		p := filepath.Join(dir, snapshotFileKey("", sid)+".json")
		if len(paths) == 0 || paths[0] != p {
			paths = append(paths, p)
		}
	}
	// 历史目录（sid 优先）里的最新一份也作为候选（兼容 trace 变更）。
	for _, key := range []string{sessionSnapshotHistoryKey(trace, sid), snapshotFileKey(trace, sid)} {
		hdir := filepath.Join(dir, key)
		entries, err := os.ReadDir(hdir)
		if err != nil {
			continue
		}
		var names []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "snapshot-") && strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		if len(names) > 0 {
			paths = append(paths, filepath.Join(hdir, names[len(names)-1]))
		}
	}
	var best *gitSnapshot
	bestPath := ""
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		plain := raw
		var ref *snapshotRef
		if r, ok := parseSnapshotRef(raw); ok {
			ref = r
			histKey := sessionSnapshotHistoryKey(ref.Trace, ref.SID)
			if ref.Trace == "" && ref.SID == "" {
				histKey = sessionSnapshotHistoryKey(trace, sid)
			}
			objRaw, oerr := os.ReadFile(snapshotObjectPath(filepath.Join(dir, histKey), ref.Ref))
			if oerr != nil {
				continue
			}
			plain, oerr = zstdDecode(objRaw)
			if oerr != nil {
				continue
			}
		}
		var snap gitSnapshot
		if json.Unmarshal(plain, &snap) != nil {
			continue
		}
		if ref != nil && ref.At > 0 {
			snap.At = ref.At
		} else if snap.At == 0 {
			if st, err := os.Stat(p); err == nil {
				snap.At = st.ModTime().Unix()
			}
		}
		if best == nil || snap.At > best.At {
			best = &snap
			bestPath = p
		}
	}
	return best, bestPath
}

func snapshotsEqual(a, b *gitSnapshot) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Head == b.Head && a.Dirty == b.Dirty && a.DiffStat == b.DiffStat &&
		a.Diff == b.Diff && a.Branch == b.Branch && a.Truncated == b.Truncated &&
		a.UntrackedTruncated == b.UntrackedTruncated &&
		reflect.DeepEqual(a.Untracked, b.Untracked) &&
		reflect.DeepEqual(a.UntrackedContents, b.UntrackedContents) &&
		reflect.DeepEqual(a.Repos, b.Repos) &&
		reflect.DeepEqual(a.Skipped, b.Skipped) &&
		reflect.DeepEqual(a.Dirs, b.Dirs)
}

// —— 迁移恢复：源不可达时用控制面快照 ————————————————————

// recoveryGitSnapshot 优先读控制面 session-git 最新文件；文件读写失败时
// 退回当前同步器内存里的最近远端快照（仍只在源不可达路径使用）。
func (r *acpRunner) recoveryGitSnapshot() (*gitSnapshot, string) {
	if r == nil || r.cfg == nil {
		return nil, ""
	}
	sid := r.currentSID()
	if snap, p := latestControlPlaneSnapshot(r.cfg.trace, sid); snap != nil && len(snap.Repos) > 0 {
		return snap, p
	}
	if s := r.currentSyncer(); s != nil {
		s.mu.Lock()
		last := s.lastGit
		s.mu.Unlock()
		if last != nil && last.Source == "remote-executor" && len(last.Repos) > 0 {
			return last, "(syncer.lastGit)"
		}
	}
	return nil, ""
}

func snapshotRepoToGitSnapshot(r snapshotRepo) *gitSnapshot {
	return &gitSnapshot{
		Head: r.Head, Branch: r.Branch, Dirty: r.Dirty,
		DiffStat: r.DiffStat, Diff: r.Diff, Truncated: r.DiffTruncated,
		Untracked:          append([]string(nil), r.Untracked...),
		UntrackedTruncated: r.UntrackedTruncated,
		UntrackedContents:  append([]snapshotFile(nil), r.UntrackedContents...),
		CheckpointRef:      r.CheckpointRef, CheckpointCommit: r.CheckpointCommit,
		CheckpointAt: r.CheckpointAt, CheckpointFingerprint: r.CheckpointFingerprint,
		At: time.Now().Unix(),
	}
}

func safeRelPath(p string) (string, bool) {
	p = strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "./")
	clean := path.Clean("/" + p)
	clean = strings.TrimPrefix(clean, "/")
	if clean == "" || clean == "." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return "", false
	}
	return clean, true
}

func formatSkippedSummary(skipped []snapshotSkipped, max int) string {
	if len(skipped) == 0 {
		return "无"
	}
	var parts []string
	for i, sk := range skipped {
		if max > 0 && i >= max {
			parts = append(parts, fmt.Sprintf("...等共%d项", len(skipped)))
			break
		}
		if sk.Repo != "" {
			parts = append(parts, fmt.Sprintf("%s/%s(%s)", sk.Repo, sk.Path, sk.Reason))
		} else {
			parts = append(parts, fmt.Sprintf("%s(%s)", sk.Path, sk.Reason))
		}
	}
	return strings.Join(parts, "、")
}

func restoreSnapshotRepo(ctx context.Context, tgt isoTarget, repo snapshotRepo, trace string) (restored bool, err error, warns []string, recovery []string) {
	if tgt == nil {
		return false, fmt.Errorf("no target client"), nil, nil
	}
	if repo.Path == "" || repo.Head == "" {
		return false, nil, []string{"snapshot repo missing path/head, skipped"}, nil
	}
	snap := snapshotRepoToGitSnapshot(repo)
	// 探针目标仓库的 .git 与 HEAD（用于决定是否允许 apply 以及是否写未跟踪文件）。
	hasGit := false
	if _, code, e := isoExec(ctx, tgt, []string{"/bin/sh", "-c", `[ -d "$1/.git" ] || [ -f "$1/.git" ]`, "sh", repo.Path}, "/tmp", 15); e == nil && code == 0 {
		hasGit = true
	}
	targetHead := ""
	if hasGit {
		if out, code, e := isoExec(ctx, tgt, []string{"/bin/sh", "-c", `git -C "$1" rev-parse HEAD`, "sh", repo.Path}, "/tmp", 15); e == nil && code == 0 {
			targetHead = strings.TrimSpace(out)
		}
	}
	addWarn := func(w string) {
		w = strings.TrimSpace(w)
		if w == "" || strings.Contains(w, "their contents travel only via workspace sync") {
			return
		}
		for _, old := range warns {
			if old == w {
				return
			}
		}
		warns = append(warns, w)
	}
	// 周期 checkpoint 分支优先：只有当快照 fingerprint 与 checkpoint 对应
	// 内容一致（或旧快照未带 fingerprint）时才尝试，避免节流窗口内用旧
	// checkpoint 覆盖更新的控制面快照。
	checkpointCurrent := repo.CheckpointRef != "" &&
		(repo.CheckpointFingerprint == "" || repo.CheckpointFingerprint == snapshotRepoCheckpointFingerprint(repo))
	if repo.Dirty && checkpointCurrent {
		ckCommit, ok, reason, cerr := restoreCheckpointRefOnTarget(ctx, tgt, repo.Path, repo.Head, repo.CheckpointRef)
		if cerr != nil {
			addWarn(fmt.Sprintf("checkpoint restore %s: %v", repo.Path, cerr))
		} else if ok {
			rec := []string{fmt.Sprintf("checkpoint 分支恢复目录 %s（ref=%s commit=%s）", repo.Path, repo.CheckpointRef, short12(ckCommit))}
			return true, nil, warns, rec
		} else if reason != "" && reason != "unchanged" && reason != "fetch_failed" && reason != "head_mismatch" && reason != "dirty_target" {
			addWarn(fmt.Sprintf("checkpoint restore %s skipped: %s", repo.Path, reason))
		}
	}
	// 复用既有 preserveGitWork：导出 manifest/work.patch/untracked.txt 到
	// <repo>/.bridge-preserve/<trace>/，HEAD 一致且未截断才 git apply。
	pres, perr := preserveGitWork(ctx, tgt, repo.Path, snap, trace, "")
	if perr != nil {
		msg := perr.Error()
		// HEAD 不一致/截断是预期内的降级：patch 已落盘，转成 warning 与
		// prompt 提示，不让迁移恢复路径把它当致命错误（绝不强 apply）。
		if strings.Contains(msg, "target HEAD") || strings.Contains(msg, "diff truncated at capture") {
			addWarn(msg)
		} else {
			err = perr
			addWarn(fmt.Sprintf("snapshot repo %s preserve: %v", repo.Path, perr))
		}
	}
	for _, w := range pres.Warnings {
		addWarn(w)
	}
	bundleDir := preservationBundleDir(repo.Path, trace)
	headMatch := hasGit && targetHead != "" && targetHead == repo.Head
	canApplyUntracked := headMatch && !repo.DiffTruncated
	restored = pres.Applied || (headMatch && repo.Diff == "" && !repo.DiffTruncated)
	if canApplyUntracked {
		var failedWrite []string
		for _, f := range repo.UntrackedContents {
			rel, ok := safeRelPath(f.Path)
			if !ok {
				warns = append(warns, fmt.Sprintf("snapshot untracked path rejected: %q", f.Path))
				continue
			}
			destDir := path.Join(repo.Path, path.Dir(rel))
			base := path.Base(rel)
			if base == "." || base == "/" || base == "" {
				continue
			}
			mode := f.Mode
			if mode <= 0 {
				mode = 0o644
			}
			if e := isoEnsureRemoteDir(ctx, tgt, destDir); e != nil {
				failedWrite = append(failedWrite, rel)
				warns = append(warns, fmt.Sprintf("restore untracked %s mkdir: %v", rel, e))
				continue
			}
			if e := tgt.PutFile(ctx, destDir, base, []byte(f.Content), mode); e != nil {
				failedWrite = append(failedWrite, rel)
				warns = append(warns, fmt.Sprintf("restore untracked %s: %v", rel, e))
			}
		}
		if len(failedWrite) > 0 {
			warns = append(warns, fmt.Sprintf("snapshot repo %s: %d untracked file(s) failed to restore: %s", repo.Path, len(failedWrite), strings.Join(failedWrite, ",")))
		}
	} else if len(repo.UntrackedContents) > 0 {
		// HEAD 不一致/截断/无 git：不覆盖目标工作区，把未跟踪内容也保留到
		// 恢复包目录，并在 prompt 提示，不强 apply。
		destBase := path.Join(bundleDir, "untracked-files")
		for _, f := range repo.UntrackedContents {
			rel, ok := safeRelPath(f.Path)
			if !ok {
				continue
			}
			destDir := path.Join(destBase, path.Dir(rel))
			if e := isoEnsureRemoteDir(ctx, tgt, destDir); e != nil {
				warns = append(warns, fmt.Sprintf("snapshot bundle untracked %s mkdir: %v", rel, e))
				continue
			}
			mode := f.Mode
			if mode <= 0 {
				mode = 0o644
			}
			if e := tgt.PutFile(ctx, destDir, path.Base(rel), []byte(f.Content), mode); e != nil {
				warns = append(warns, fmt.Sprintf("snapshot bundle untracked %s: %v", rel, e))
			}
		}
	}
	if !headMatch && hasGit && targetHead != "" {
		warns = append(warns, fmt.Sprintf("snapshot repo %s: target HEAD %s != snapshot HEAD %s; patch kept at %s, not applied",
			repo.Path, short12(targetHead), short12(repo.Head), bundleDir))
	}
	if !hasGit {
		warns = append(warns, fmt.Sprintf("snapshot repo %s: target workspace has no .git; recovery bundle at %s", repo.Path, bundleDir))
	}
	if repo.DiffTruncated {
		warns = append(warns, fmt.Sprintf("snapshot repo %s: diff truncated at capture; patch kept at %s, not applied", repo.Path, bundleDir))
	}
	if restored || len(repo.UntrackedContents) > 0 {
		recovery = append(recovery, fmt.Sprintf("快照恢复目录 %s（patch/未跟踪清单/manifest 在 %s）", repo.Path, bundleDir))
	}
	return restored, err, warns, recovery
}

// restoreGitSnapshotIsolation 用控制面快照在目标租约恢复隔离目录 dirty 态。
// 复用 preserveGitWork 的 HEAD 一致才 apply；不一致只保留 patch+提示。
func restoreGitSnapshotIsolation(ctx context.Context, tgt isoTarget, snap *gitSnapshot, trace, snapPath string) (isoRestoreResult, error) {
	var res isoRestoreResult
	if snap == nil {
		return res, fmt.Errorf("nil snapshot")
	}
	repos := snap.Repos
	if len(repos) == 0 && snap.Head != "" {
		// 兼容旧版单仓快照：恢复到 Root 或目标（调用方配置的）远端路径。
		root := snap.Root
		if root == "" {
			root = "/work"
		}
		repos = []snapshotRepo{{
			Path: root, Head: snap.Head, Branch: snap.Branch, Dirty: snap.Dirty,
			DiffStat: snap.DiffStat, Diff: snap.Diff, DiffTruncated: snap.Truncated,
			Untracked: snap.Untracked, UntrackedTruncated: snap.UntrackedTruncated,
			UntrackedContents: snap.UntrackedContents,
			CheckpointRef:     snap.CheckpointRef, CheckpointCommit: snap.CheckpointCommit,
			CheckpointAt: snap.CheckpointAt, CheckpointFingerprint: snap.CheckpointFingerprint,
		}}
	}
	if len(repos) == 0 {
		return res, fmt.Errorf("snapshot has no repos")
	}
	var firstErr error
	var restoredPaths, degradedPaths []string
	for _, repo := range repos {
		restored, err, warns, rec := restoreSnapshotRepo(ctx, tgt, repo, trace)
		res.Warnings = append(res.Warnings, warns...)
		res.Recovery = append(res.Recovery, rec...)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
		if restored {
			restoredPaths = append(restoredPaths, repo.Path)
			res.Restored = append(res.Restored, repo.Path)
		} else {
			degradedPaths = append(degradedPaths, repo.Path)
			res.Patched = append(res.Patched, repo.Path)
		}
	}
	at := time.Unix(snap.At, 0).Format(time.RFC3339)
	if snap.At <= 0 {
		at = "未知时间"
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("源租约不可达，已使用控制面周期快照（时间=%s，文件=%s）替代现捞", at, snapPath))
	if len(restoredPaths) > 0 {
		parts = append(parts, fmt.Sprintf("已恢复 dirty 态（patch 已按同 HEAD apply，未跟踪内容已写回）：%s", strings.Join(restoredPaths, "、")))
	}
	if len(degradedPaths) > 0 {
		parts = append(parts, fmt.Sprintf("未强 apply（HEAD 不一致/截断/无 .git 或 apply 失败），patch+未跟踪内容保留在对应目录 .bridge-preserve/%s/：%s", sanitizeTraceForPath(trace), strings.Join(degradedPaths, "、")))
	}
	skipped := snap.Skipped
	if len(skipped) == 0 {
		for _, r := range repos {
			for _, sk := range r.Skipped {
				sk.Repo = r.Path
				skipped = append(skipped, sk)
			}
		}
	}
	parts = append(parts, "跳过清单（只记路径不记内容）："+formatSkippedSummary(skipped, 24))
	if len(res.Recovery) > 0 {
		parts = append(parts, "恢复路径："+strings.Join(res.Recovery, "；"))
	}
	if len(res.Warnings) > 0 {
		parts = append(parts, "告警："+strings.Join(res.Warnings, "；"))
	}
	res.Note = strings.Join(parts, "；")
	return res, firstErr
}

// sessionGitSnapshotFlipPrereqSelfCheck 是 flag 翻转前的可执行自检：
// 1) 读端兼容：v2 明文与 v3 引用都能被 latestControlPlaneSnapshot 读回；
// 2) 对象回收：pruneSnapshotObjects 会删除未被引用的对象、保留被引用对象；
// 3) 恢复路径：v3 对象必须能被真实 zstd 解码并读回快照。
// 任一失败返回非 nil 错误。flag 默认值本函数不修改。
func sessionGitSnapshotFlipPrereqSelfCheck() error {
	home, err := os.MkdirTemp("", "session-git-selfcheck-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	prevHome := os.Getenv("HOME")
	prevMode := os.Getenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD")
	os.Setenv("HOME", home)
	os.Unsetenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD")
	defer func() {
		os.Setenv("HOME", prevHome)
		if prevMode == "" {
			os.Unsetenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD")
		} else {
			os.Setenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD", prevMode)
		}
	}()

	traceV2, sidV2 := "tr-selfcheck-v2", "sid-selfcheck-v2"
	writeGitSnapshot(traceV2, sidV2, &gitSnapshot{Head: "v2head", At: 1700000010})
	loadedV2, _ := latestControlPlaneSnapshot(traceV2, sidV2)
	if loadedV2 == nil || loadedV2.Head != "v2head" {
		return fmt.Errorf("read-compat v2 failed")
	}

	os.Setenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD", "on")
	traceV3, sidV3 := "tr-selfcheck-v3", "sid-selfcheck-v3"
	snap := &gitSnapshot{Head: "v3head", Diff: "diff", At: 1700000011}
	writeGitSnapshot(traceV3, sidV3, snap)
	loadedV3, _ := latestControlPlaneSnapshot(traceV3, sidV3)
	if loadedV3 == nil || loadedV3.Head != "v3head" || loadedV3.Diff != "diff" {
		return fmt.Errorf("read-compat v3 failed")
	}

	root, err := sessionGitDirPath()
	if err != nil {
		return err
	}
	histDir := filepath.Join(root, sidV3)
	objectsDir := filepath.Join(histDir, "objects")
	if err := os.MkdirAll(objectsDir, 0o700); err != nil {
		return err
	}
	orphan := filepath.Join(objectsDir, "0000000000000000000000000000000000000000000000000000000000000000.json.zst")
	if err := os.WriteFile(orphan, []byte{0x28, 0xb5, 0x2f, 0xfd}, 0o600); err != nil {
		return err
	}
	latestPath := filepath.Join(root, traceV3+".json")
	pruneSnapshotObjects(histDir, latestPath)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		return fmt.Errorf("object-recovery: orphan not removed")
	}
	// referenced object must remain decodable via latestControlPlaneSnapshot
	loadedAgain, _ := latestControlPlaneSnapshot(traceV3, sidV3)
	if loadedAgain == nil || loadedAgain.Head != "v3head" {
		return fmt.Errorf("restore-path decode failed")
	}
	return nil
}

// 兼容别名：不同命名习惯的调用方都能触发同一自检。
func CheckSessionGitSnapshotFlipPrereqs() error    { return sessionGitSnapshotFlipPrereqSelfCheck() }
func SessionGitSnapshotFlipPrereqSelfCheck() error { return sessionGitSnapshotFlipPrereqSelfCheck() }
