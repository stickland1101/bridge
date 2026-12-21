package main

// 迁移时保留会话隔离目录（MIGRATION-PRESERVE-WORK-2048 / V3-1248）：补
// ffd8f6b 与 0a083af 的边界。
//
// ffd8f6b（migrate_preserve.go）把控制面工作区的 git 未提交改动导出到
// 新租约 remoteCwd/.bridge-preserve/，但明确声明：remoteCwd 之外的执行端
// 隔离目录（如 /tmp/lane-<marker>/、旧主机上的 /work/<lane>-<host>/）不在
// 同步范围，丢失时只能靠 preserve-warn 事件事后发现。5213/5242/5244/5235
// 的复现正是这类隔离目录随旧租约一起消失、未推工作要重落盘。
//
// V3-1248 补齐两处覆盖盲区（2026-12-16 11:45 迁移丢 /work/bridge-*-uniq
// 隔离 worktree 的复现）：
//   - 发现规则原来只扫 /tmp/lane-* 与 /work/lane-*，而本仓 lane 模板实际
//     使用 /work/bridge-<lane>-uniq 等 /work/*-* 目录；现改为覆盖
//     /tmp/lane-*、/work/lane-*、/work/bridge-*、/work/*-*；
//   - linked git worktree 的 .git 是文件且共享主仓对象库，服务端 tar 又会
//     跳过 .git 元数据；新租约恢复后 git status 往往不可用。现在整目录 tar
//     仍会把未提交文件恢复到同名路径，同时识别 worktree、核对 git 探针，
//     失败时自动把 diff patch/未跟踪清单/manifest 写到恢复目录的
//     .bridge-preserve/<trace>/ 并产出明确的恢复指引（resume prompt + warn）。
//
// 本文件在每次迁移开始时（源租约的 executor HTTP API 往往还活着——死掉的
// 通常是 ACP 会话通道而非整台执行端）从源端收获隔离目录：
//   - 发现：/tmp/lane-*、/work/lane-*、/work/bridge-*、/work/*-* 中「本会话
//     时间窗内创建/修改或名字含本会话 trace」的目录，外加显式声明的
//     BRIDGE_PRESERVE_DIRS；
//   - 目录里有未提交改动的 git 仓库（深度 ≤2）且整目录 ≤128MiB 时，整目录
//     tar 到控制面暂存，再在新租约恢复到同名绝对路径，并核对恢复后
//     git status 条数与迁移前一致；worktree/.git 元数据缺失时 fail-loud
//     并导出恢复包（work-*.patch + untracked-*.txt + iso-manifest.json）；
//   - 超限或 tar 失败时降级为既有口径：每个仓库的 diff patch（≤256KiB，
//     超限截断并告警）+ 未跟踪清单导出到新租约同名目录下的
//     .bridge-preserve/<trace>/，附 iso-manifest.json，绝不静默跳过；
//   - 源租约不可达时 harvest 标记 unreachable：调用方发
//     preserve-isolation-warn 事件并把路径提示写进恢复 prompt，
//     让恢复后的 agent 明确知道隔离目录可能留在旧主机上需向用户报告。
//
// 零回归口径：没有候选目录、或候选目录内仓库全干净时，目标端零动作、
// 零事件、resume prompt 零追加，和未引入本文件时行为一致。
import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stickland1101/bridge/internal/client"
)

const (
	// maxIsolationDirs 单次迁移最多收获的隔离目录数（按新近程度取舍）。
	maxIsolationDirs = 4
	// maxIsolationReposPerDir 每个隔离目录内清点的 git 仓库数上限。
	maxIsolationReposPerDir = 4
	// maxIsolationTarBytes 整目录 tar 恢复的上限；超限走 patch 降级并告警。
	maxIsolationTarBytes = 128 << 20
	// isolationSessionGrace 候选目录 mtime 的会话时间窗宽限。
	isolationSessionGrace = 5 * time.Minute
)

// isolationDiscoveryScript 同时被迁移现捞（harvestIsolation）与周期远端
// 快照（captureRemoteGitSnapshot）复用，保证两条路径发现规则完全一致。
// 覆盖 /tmp/lane-*、/work/lane-*、/work/bridge-*、/work/*-*，并附加显式
// BRIDGE_PRESERVE_DIRS；重复命中由 seen 去重。
const isolationDiscoveryScript = `seen=":"; for d in /tmp/lane-* /tmp/lane-*/work /work/lane-* /work/lane-*/work /work/bridge-* /work/*-* /work/*; do
  [ -d "$d" ] || continue
  case "$seen" in *":$d:"*) continue;; esac
  seen="$seen$d:"
  printf 'DIR\t%s\t%s\t%s\n' "$d" "$(stat -c %Y "$d" 2>/dev/null)" "$(du -s --block-size=1 "$d" 2>/dev/null | cut -f1)"
done
for d in "$@"; do
  [ -d "$d" ] || continue
  case "$seen" in *":$d:"*) continue;; esac
  seen="$seen$d:"
  printf 'DIR\t%s\t%s\t%s\n' "$d" "$(stat -c %Y "$d" 2>/dev/null)" "$(du -s --block-size=1 "$d" 2>/dev/null | cut -f1)"
done`

// isoSource 是源租约的最小能力（*client.Client 天然满足）。
type isoSource interface {
	Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error)
	GetTar(ctx context.Context, src string) (io.ReadCloser, error)
}

// isoGitSource 是可选能力：带 .git 元数据打包隔离目录（新执行端提供）。
// 旧执行端/测试替身只实现 isoSource 时回退 GetTar，恢复探针会显式降级告警。
type isoGitSource interface {
	GetTarWithGit(ctx context.Context, src string) (io.ReadCloser, error)
}

// isoTarget 是目标租约的最小能力（*client.Client 天然满足）。
type isoTarget interface {
	Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error)
	PutFile(ctx context.Context, remoteDir, name string, data []byte, mode int64) error
	PutTar(ctx context.Context, dest string, r io.Reader) error
}

// isoEventText 还原 Exec 事件里的 stdout：真实执行端按协议把 Event.D 编成
// base64（client.Event.Bytes 解码），旧实现直接拼 ev.D 导致真实链路上发现/
// 仓库分段输出全是 base64，解析永远为空、隔离目录被静默跳过。这里优先按
// 协议解码；测试替身直接塞明文的场景在解码失败/非文本时回退原文。
func isoEventText(d string) string {
	if dec, err := base64.StdEncoding.DecodeString(d); err == nil && utf8.Valid(dec) {
		printable := true
		for _, b := range dec {
			if b < 0x09 || (b > 0x0d && b < 0x20) {
				printable = false
				break
			}
		}
		if printable {
			return string(dec)
		}
	}
	return d
}

func isoExec(ctx context.Context, c isoExecer, argv []string, cwd string, timeoutS int) (string, int, error) {
	var out strings.Builder
	code, err := c.Exec(ctx, client.ExecReq{Argv: argv, Cwd: cwd, TimeoutS: timeoutS},
		func(ev client.Event) { out.WriteString(isoEventText(ev.D)) })
	return out.String(), code, err
}

type isoExecer interface {
	Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error)
}

// isoCandidate 是源端发现脚本输出的一条目录记录。
type isoCandidate struct {
	Path      string
	MtimeUnix int64
	SizeBytes int64
}

// isoRepo 是一次收获的仓库现场（迁移前）。
type isoRepo struct {
	Path           string
	Head           string
	Branch         string
	StatusLines    int
	Diff           string
	DiffTruncated  bool
	Untracked      []string
	UntrackedTrunc bool
	// IsWorktree 表示这是 linked git worktree（.git 是文件，对象库/元数据
	// 在另一个主仓里）；GitDir 是迁移前 git rev-parse --absolute-git-dir。
	IsWorktree bool
	GitDir     string
}

func (r *isoRepo) dirty() bool { return r != nil && r.StatusLines > 0 }

// isoDirHarvest 是一个隔离目录的收获结果。
type isoDirHarvest struct {
	Path     string
	Trace    string
	Size     int64
	Repos    []*isoRepo
	Spool    string // 控制面 tar 暂存文件；空 = 未整包收获（干净/超限/失败）
	Warnings []string
	// Recovery 是恢复后 git 元数据不可用时的操作指引，最终进入 resume.note。
	Recovery []string
}

func (d *isoDirHarvest) dirty() bool {
	for _, r := range d.Repos {
		if r.dirty() {
			return true
		}
	}
	return false
}

// isolationHarvest 是一次迁移的源端收获总结果。
type isolationHarvest struct {
	Dirs        []*isoDirHarvest
	Unreachable bool
	Err         error
}

func (h *isolationHarvest) empty() bool {
	return h == nil || h.Unreachable || len(h.Dirs) == 0
}

// cleanup 删除控制面 tar 暂存（迁移轮结束时调用）。
func (h *isolationHarvest) cleanup() {
	if h == nil {
		return
	}
	for _, d := range h.Dirs {
		if d.Spool != "" {
			os.Remove(d.Spool)
			d.Spool = ""
		}
	}
}

// recoveryNote 是给恢复 prompt / 事件用的结论句（源不可达或降级时必非空）。
func (h *isolationHarvest) warnings() []string {
	var out []string
	if h == nil {
		return out
	}
	for _, d := range h.Dirs {
		out = append(out, d.Warnings...)
	}
	return out
}

// parseIsolationDiscovery 解析发现脚本输出：DIR\t<path>\t<mtime>\t<size>。
func parseIsolationDiscovery(out string) []isoCandidate {
	var res []isoCandidate
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) != 4 || f[0] != "DIR" {
			continue
		}
		p := strings.TrimSpace(f[1])
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		mt, _ := strconv.ParseInt(strings.TrimSpace(f[2]), 10, 64)
		sz, _ := strconv.ParseInt(strings.TrimSpace(f[3]), 10, 64)
		res = append(res, isoCandidate{Path: p, MtimeUnix: mt, SizeBytes: sz})
	}
	return res
}

// isolationPathHasTrace 按路径段判断 trace 命中：现网既有
// /tmp/lane-<trace>/work 这类 trace 在父目录而非 basename 的隔离目录。
func isolationPathHasTrace(p, trace string) bool {
	if trace == "" {
		return false
	}
	for _, seg := range strings.Split(strings.ReplaceAll(p, "\\", "/"), "/") {
		if strings.Contains(seg, trace) {
			return true
		}
	}
	return false
}

// selectIsolationDirs 纯函数：从发现结果里选出属于本会话的隔离目录。
// 入选条件（任一）：显式声明（BRIDGE_PRESERVE_DIRS）、名字含 trace、
// mtime 落在会话开始（减宽限）之后。排序：显式 > trace 命中 > mtime 新。
func selectIsolationDirs(cands []isoCandidate, trace string, explicit []string, sessionStart time.Time, capN int) []isoCandidate {
	exp := map[string]bool{}
	for _, e := range explicit {
		if e = strings.TrimSpace(e); e != "" {
			exp[e] = true
		}
	}
	cutoff := sessionStart.Add(-isolationSessionGrace).Unix()
	type scored struct {
		c     isoCandidate
		score int
	}
	var picked []scored
	for _, c := range cands {
		score := 0
		switch {
		case exp[c.Path]:
			score = 3
		case trace != "" && isolationPathHasTrace(c.Path, trace):
			score = 2
		case sessionStart.IsZero() || c.MtimeUnix >= cutoff:
			score = 1
		default:
			continue
		}
		picked = append(picked, scored{c, score})
	}
	sort.SliceStable(picked, func(i, j int) bool {
		if picked[i].score != picked[j].score {
			return picked[i].score > picked[j].score
		}
		return picked[i].c.MtimeUnix > picked[j].c.MtimeUnix
	})
	if capN > 0 && len(picked) > capN {
		picked = picked[:capN]
	}
	out := make([]isoCandidate, len(picked))
	for i, p := range picked {
		out[i] = p.c
	}
	return out
}

// explicitPreserveDirs 从会话 env 里取 BRIDGE_PRESERVE_DIRS（冒号分隔绝对路径）。
func explicitPreserveDirs(envPairs []string) []string {
	for _, kv := range envPairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k != "BRIDGE_PRESERVE_DIRS" {
			continue
		}
		var out []string
		for _, p := range strings.Split(v, ":") {
			if p = strings.TrimSpace(p); strings.HasPrefix(p, "/") && !strings.Contains(p, "..") {
				out = append(out, p)
			}
		}
		return out
	}
	return nil
}

// isoRepoScript 对单个仓库输出 @HEAD/@BRANCH/@STATUS/@UNTRACKED 分段。
const isoRepoScript = `
echo "@HEAD"; git -C "$1" rev-parse HEAD 2>/dev/null
echo "@BRANCH"; git -C "$1" rev-parse --abbrev-ref HEAD 2>/dev/null
echo "@STATUS"; git -C "$1" status --porcelain=v1 --untracked-files=normal 2>/dev/null
echo "@UNTRACKED"; git -C "$1" ls-files --others --exclude-standard 2>/dev/null
echo "@GITDIR"; git -C "$1" rev-parse --absolute-git-dir 2>/dev/null
echo "@ENDMULTI"`

const (
	isoSectionHead      = "@HEAD"
	isoSectionBranch    = "@BRANCH"
	isoSectionStatus    = "@STATUS"
	isoSectionUntracked = "@UNTRACKED"
	isoSectionGitDir    = "@GITDIR"
	isoSectionEnd       = "@ENDMULTI"
)

// parseIsoRepoOutput 解析 isoRepoScript 的分段输出（纯函数）。
func parseIsoRepoOutput(repoPath, out string) *isoRepo {
	r := &isoRepo{Path: repoPath}
	section := ""
	var statusLines, untrackedLines []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch line {
		case isoSectionHead, isoSectionBranch, isoSectionStatus, isoSectionUntracked, isoSectionGitDir, isoSectionEnd:
			section = line
			continue
		}
		switch section {
		case isoSectionHead:
			if r.Head == "" {
				r.Head = strings.TrimSpace(line)
			}
		case isoSectionBranch:
			if r.Branch == "" {
				r.Branch = strings.TrimSpace(line)
			}
		case isoSectionStatus:
			if strings.TrimSpace(line) != "" {
				statusLines = append(statusLines, line)
			}
		case isoSectionUntracked:
			if strings.TrimSpace(line) != "" {
				untrackedLines = append(untrackedLines, line)
			}
		case isoSectionGitDir:
			if r.GitDir == "" {
				r.GitDir = strings.TrimSpace(line)
			}
		}
	}
	if strings.Contains(r.GitDir, "/worktrees/") || strings.Contains(r.GitDir, ".git/worktrees") {
		r.IsWorktree = true
	}
	r.StatusLines = len(statusLines)
	r.Untracked, r.UntrackedTrunc = parseUntrackedOutput(strings.Join(untrackedLines, "\n"), maxPreservedUntracked)
	if len(r.Untracked) > 0 && r.StatusLines == 0 {
		r.StatusLines = len(r.Untracked)
	}
	return r
}

// harvestIsolation 从源租约收获隔离目录（见文件头注释）。源不可达不返回
// error：以 Unreachable 标记让调用方发事件 + 写恢复提示，绝不静默。
func harvestIsolation(ctx context.Context, src isoSource, trace string, explicit []string, sessionStart time.Time) *isolationHarvest {
	h := &isolationHarvest{}
	if src == nil {
		h.Unreachable = true
		h.Err = fmt.Errorf("no source client")
		return h
	}
	// 发现脚本：除 /tmp/lane-*、/work/lane-* 外，还覆盖本仓 lane 实际使用的
	// /work/bridge-<lane>-uniq 等 /work/*-* 隔离目录，并附加显式路径
	// （BRIDGE_PRESERVE_DIRS）。重复命中由 seen 去重。
	args := append([]string{}, explicit...)
	argv := append([]string{"/bin/sh", "-c", isolationDiscoveryScript, "sh"}, args...)
	out, code, err := isoExec(ctx, src, argv, "/tmp", 30)
	if err != nil {
		h.Unreachable = true
		h.Err = err
		return h
	}
	if code != 0 && strings.TrimSpace(out) == "" {
		h.Unreachable = true
		h.Err = fmt.Errorf("isolation discovery exit %d", code)
		return h
	}
	cands := selectIsolationDirs(parseIsolationDiscovery(out), trace, explicit, sessionStart, maxIsolationDirs)
	for _, cand := range cands {
		d := &isoDirHarvest{Path: cand.Path, Trace: trace, Size: cand.SizeBytes}
		harvestOneDir(ctx, src, d, explicit)
		h.Dirs = append(h.Dirs, d)
	}
	return h
}

func harvestOneDir(ctx context.Context, src isoSource, d *isoDirHarvest, explicit []string) {
	isExplicit := false
	for _, e := range explicit {
		if e == d.Path {
			isExplicit = true
		}
	}
	// 深度 ≤2 的 git 仓库（目录自身或直属子目录）。第三列标记 linked
	// worktree（.git 是文件）：这类仓库跨主机后对象库/元数据不会随目录 tar。
	repoOut, code, err := isoExec(ctx, src,
		[]string{"/bin/sh", "-c", `
for r in "$1" "$1"/*/; do
  [ -e "$r/.git" ] || continue
  kind=repo
  [ -f "$r/.git" ] && kind=worktree
  printf 'REPO\t%s\t%s\n' "${r%/}" "$kind"
done`, "sh", d.Path}, "/tmp", 15)
	if err != nil || code != 0 {
		d.Warnings = append(d.Warnings, fmt.Sprintf(
			"isolation dir %s: repo discovery failed (err=%v exit=%d); contents not harvested", d.Path, err, code))
		return
	}
	type isoRepoPath struct {
		path       string
		isWorktree bool
	}
	var repoPaths []isoRepoPath
	for _, line := range strings.Split(repoOut, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "REPO\t")
		if !ok {
			continue
		}
		fields := strings.Split(rest, "\t")
		rp := strings.TrimSpace(fields[0])
		if rp == "" {
			continue
		}
		wt := len(fields) > 1 && strings.TrimSpace(fields[1]) == "worktree"
		repoPaths = append(repoPaths, isoRepoPath{path: rp, isWorktree: wt})
	}
	if len(repoPaths) > maxIsolationReposPerDir {
		d.Warnings = append(d.Warnings, fmt.Sprintf(
			"isolation dir %s: %d git repos found, only first %d harvested", d.Path, len(repoPaths), maxIsolationReposPerDir))
		repoPaths = repoPaths[:maxIsolationReposPerDir]
	}
	for _, entry := range repoPaths {
		rp := entry.path
		repo := &isoRepo{Path: rp, IsWorktree: entry.isWorktree}
		if out, code, err := isoExec(ctx, src,
			[]string{"/bin/sh", "-c", isoRepoScript, "sh", rp}, "/tmp", 20); err == nil && code == 0 {
			repo = parseIsoRepoOutput(rp, out)
			repo.IsWorktree = repo.IsWorktree || entry.isWorktree
		} else {
			d.Warnings = append(d.Warnings, fmt.Sprintf(
				"isolation dir %s repo %s: status capture failed (err=%v exit=%d)", d.Path, rp, err, code))
		}
		if repo.Head != "" {
			// diff 单独抓：head -c 界定在 capture 上限，末尾探针判截断。
			diffOut, dcode, derr := isoExec(ctx, src,
				[]string{"/bin/sh", "-c", `git -C "$1" diff HEAD 2>/dev/null | head -c 262145; echo; echo "@DIFFEND"`, "sh", rp}, "/tmp", 20)
			if derr == nil && dcode == 0 {
				diffOut = strings.TrimSuffix(diffOut, "@DIFFEND\n")
				diffOut = strings.TrimSuffix(diffOut, "@DIFFEND")
				if len(diffOut) > gitSnapshotMaxDiff {
					repo.Diff = diffOut[:gitSnapshotMaxDiff]
					repo.DiffTruncated = true
					d.Warnings = append(d.Warnings, fmt.Sprintf(
						"isolation dir %s repo %s: diff exceeds %d bytes, patch export will be truncated evidence only", d.Path, rp, gitSnapshotMaxDiff))
				} else {
					repo.Diff = strings.TrimSuffix(diffOut, "\n")
				}
			}
		}
		d.Repos = append(d.Repos, repo)
	}
	if len(d.Repos) == 0 && !isExplicit {
		return // 非仓库且未显式声明：零回归，不整包、不导出。
	}
	if d.Size > maxIsolationTarBytes {
		d.Warnings = append(d.Warnings, fmt.Sprintf(
			"isolation dir %s is %d bytes (> %d limit): full restore skipped, patch-level export only", d.Path, d.Size, maxIsolationTarBytes))
		return
	}
	spool, n, serr := spoolSourceTar(ctx, src, d.Path, maxIsolationTarBytes)
	if serr != nil {
		d.Warnings = append(d.Warnings, fmt.Sprintf(
			"isolation dir %s: tar harvest failed (%v); patch-level export only", d.Path, serr))
		return
	}
	d.Spool = spool
	d.Size = n
}

// spoolSourceTar 把源目录 tar.gz 流式落到控制面临时文件（上限封顶）。
func spoolSourceTar(ctx context.Context, src isoSource, remoteDir string, capBytes int64) (string, int64, error) {
	var rc io.ReadCloser
	var err error
	if gs, ok := src.(isoGitSource); ok {
		rc, err = gs.GetTarWithGit(ctx, remoteDir)
	} else {
		rc, err = src.GetTar(ctx, remoteDir)
	}
	if err != nil {
		return "", 0, err
	}
	defer rc.Close()
	f, err := os.CreateTemp("", "bridge-iso-*.tar.gz")
	if err != nil {
		return "", 0, err
	}
	name := f.Name()
	n, err := io.Copy(f, io.LimitReader(rc, capBytes+1))
	cerr := f.Close()
	if err != nil {
		os.Remove(name)
		return "", 0, err
	}
	if cerr != nil {
		os.Remove(name)
		return "", 0, cerr
	}
	if n > capBytes {
		os.Remove(name)
		return "", n, fmt.Errorf("tar exceeds %d bytes", capBytes)
	}
	return name, n, nil
}

// isoManifest 是目标端同名目录下导出给后续 agent/人看的清单。
type isoManifest struct {
	Trace      string            `json:"trace"`
	SrcDir     string            `json:"src_dir"`
	Mode       string            `json:"mode"` // tar-restored | patch-export | restored-wip-checkpoint
	ExportedAt int64             `json:"exported_at_unix"`
	TotalBytes int64             `json:"total_bytes"`
	Repos      []isoManifestRepo `json:"repos,omitempty"`
	Warnings   []string          `json:"warnings,omitempty"`
}

type isoManifestRepo struct {
	Path           string   `json:"path"`
	Head           string   `json:"head,omitempty"`
	Branch         string   `json:"branch,omitempty"`
	StatusLines    int      `json:"status_lines"`
	DiffTruncated  bool     `json:"diff_truncated,omitempty"`
	Untracked      []string `json:"untracked,omitempty"`
	UntrackedTrunc bool     `json:"untracked_truncated,omitempty"`
	IsWorktree     bool     `json:"is_worktree,omitempty"`
	GitDir         string   `json:"git_dir,omitempty"`
}

// isoRestoreResult 是一次目标端恢复的结果；Note 非空必须进恢复 prompt。
type isoRestoreResult struct {
	Restored []string
	Patched  []string
	Warnings []string
	Recovery []string
	Note     string
}

// restoreIsolationWork 把收获结果落到目标租约（同名绝对路径）。源不可达时
// 只产出 note 与 warning，由调用方发事件并写进恢复提示——不静默。
func restoreIsolationWork(ctx context.Context, tgt isoTarget, h *isolationHarvest, trace string) (isoRestoreResult, error) {
	var res isoRestoreResult
	if tgt == nil {
		if h != nil && h.Unreachable {
			// warn 事件已在收获时由调用方发出，这里只补恢复提示。
			res.Note = unreachableIsoNote()
			return res, nil
		}
		return res, fmt.Errorf("isolation restore: no target client")
	}
	if h != nil && h.Unreachable {
		// 源租约不可达：若控制面已有本会话的周期远端快照（P0-b），优先用
		// 快照替代现捞恢复（HEAD 一致才 apply，否则保留 patch+提示）。
		if snap, snapPath := latestControlPlaneSnapshot(trace, ""); snap != nil && len(snap.Repos) > 0 {
			return restoreGitSnapshotIsolation(ctx, tgt, snap, trace, snapPath)
		}
		res.Note = unreachableIsoNote()
		return res, nil
	}
	if h.empty() {
		return res, nil
	}
	res.Warnings = append(res.Warnings, h.warnings()...)
	var firstErr error
	for _, d := range h.Dirs {
		if d.Trace == "" {
			d.Trace = trace
		}
		if len(d.Repos) == 0 && d.Spool == "" {
			continue // 非仓库且未收获 tar：零动作。
		}
		if d.Spool != "" {
			n, err := restoreSpoolDir(ctx, tgt, d)
			res.Recovery = append(res.Recovery, d.Recovery...)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				res.Warnings = append(res.Warnings, fmt.Sprintf("isolation dir %s restore failed: %v", d.Path, err))
				continue
			}
			res.Restored = append(res.Restored, d.Path)
			res.Warnings = append(res.Warnings, n...)
			continue
		}
		// patch 降级导出。
		warns, err := exportPatchDir(ctx, tgt, d, trace)
		res.Warnings = append(res.Warnings, warns...)
		res.Recovery = append(res.Recovery, d.Recovery...)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf("isolation dir %s patch export failed: %v", d.Path, err))
			continue
		}
		res.Patched = append(res.Patched, d.Path)
	}
	res.Note = isoRestoreNote(res)
	return res, firstErr
}

func unreachableIsoWarning(trace string) string {
	return fmt.Sprintf("source lease unreachable at migration (trace=%s): isolation dirs under /tmp/lane-* or /work/*-* on the old lease could NOT be harvested and may be lost with it; check the old host's same-named path before assuming work is gone", sanitizeTraceForPath(trace))
}

func unreachableIsoNote() string {
	return "注意：旧租约在迁移时不可达，你之前在 /tmp/lane-* 或 /work/*-* 隔离目录（含 git worktree）里留下的未提交工作无法确认是否保留（可能还在旧主机同名路径上）。请先向用户报告这一情况，不要假设工作还在、也不要重做一遍掩盖丢失。"
}

func isoRestoreNote(res isoRestoreResult) string {
	var parts []string
	if len(res.Restored) > 0 {
		parts = append(parts, fmt.Sprintf(
			"迁移保留：旧租约隔离目录已恢复到新租约同名路径 %s（整包 tar 已带 .git 元数据；若为 linked worktree 且 gitdir 指向外部仓库，恢复后 git 可能仍不可用，按恢复指引处理；先对这些路径跑 git status 核对，再继续原任务）",
			strings.Join(res.Restored, "、")))
	}
	if len(res.Patched) > 0 {
		parts = append(parts, fmt.Sprintf(
			"迁移保留（降级）：%s 过大未整包迁移，每个仓库的 patch 与未跟踪清单已导出到同名目录的 .bridge-preserve/<trace>/（含 iso-manifest.json），按清单恢复前先核对",
			strings.Join(res.Patched, "、")))
	}
	if len(res.Recovery) > 0 {
		parts = append(parts, "恢复指引："+strings.Join(res.Recovery, "；"))
	}
	return strings.Join(parts, "；")
}

// repoRecoveryGuide 生成单个仓库在 .git 元数据不可用时的恢复指引。
func repoRecoveryGuide(r *isoRepo, bundleDir string, idx int) string {
	if r == nil {
		return ""
	}
	kind := "git 仓库"
	if r.IsWorktree {
		kind = "linked git worktree"
	}
	gitdir := ""
	if r.GitDir != "" {
		gitdir = fmt.Sprintf("（迁移前 gitdir=%s）", r.GitDir)
	}
	return fmt.Sprintf(
		"%s %s%s 的 .git 元数据不随整包 tar 迁移，恢复后 git status 可能不可用；未提交文件已恢复到 %s，diff/未跟踪清单已导出到 %s/work-%d.patch、untracked-%d.txt、iso-manifest.json。"+
			"可在恢复目录内执行 `git init && git add -A && git commit -m \"WIP checkpoint\"` 建立可继续提交的仓库，"+
			"或在干净克隆上 `git apply %s/work-%d.patch` 后按 untracked-%d.txt 从恢复目录补回未跟踪文件。",
		kind, r.Path, gitdir, r.Path, bundleDir, idx, idx, bundleDir, idx, idx)
}

func isoEnsureRemoteDir(ctx context.Context, tgt isoTarget, dir string) error {
	if _, code, err := isoExec(ctx, tgt,
		[]string{"/bin/sh", "-c", `mkdir -p "$1"`, "sh", dir}, "/tmp", 15); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	} else if code != 0 {
		return fmt.Errorf("mkdir %s exit %d", dir, code)
	}
	return nil
}

// uploadIsoBundle 把 diff/未跟踪清单/iso-manifest.json 上传到目标端导出目录。
// 调用方负责先 mkdir。
func uploadIsoBundle(ctx context.Context, tgt isoTarget, d *isoDirHarvest, dir, trace, mode string) error {
	man := isoManifest{
		Trace: trace, SrcDir: d.Path, Mode: mode,
		ExportedAt: time.Now().Unix(), TotalBytes: d.Size, Warnings: d.Warnings,
	}
	for i, r := range d.Repos {
		man.Repos = append(man.Repos, isoManifestRepo{
			Path: r.Path, Head: r.Head, Branch: r.Branch, StatusLines: r.StatusLines,
			DiffTruncated: r.DiffTruncated, Untracked: r.Untracked, UntrackedTrunc: r.UntrackedTrunc,
			IsWorktree: r.IsWorktree, GitDir: r.GitDir,
		})
		if r.Diff == "" && len(r.Untracked) == 0 {
			continue
		}
		name := fmt.Sprintf("work-%d.patch", i)
		if err := tgt.PutFile(ctx, dir, name, []byte(r.Diff), 0o644); err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
		txtName := fmt.Sprintf("untracked-%d.txt", i)
		if err := tgt.PutFile(ctx, dir, txtName, []byte(strings.Join(r.Untracked, "\n")), 0o644); err != nil {
			return fmt.Errorf("upload %s: %w", txtName, err)
		}
	}
	raw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	if err := tgt.PutFile(ctx, dir, "iso-manifest.json", append(raw, '\n'), 0o644); err != nil {
		return fmt.Errorf("upload iso-manifest.json: %w", err)
	}
	return nil
}

// restoreSpoolDir 整包恢复并核对每个仓库恢复后 git status 条数。整包 tar
// 通过 GetTarWithGit 带 .git 元数据；若探针仍失败（典型：旧执行端不认
// include_git，或 linked worktree 的 gitdir/对象库不在目标机），除了告警外
// 自动导出 WIP 恢复包并写入恢复指引，绝不静默。
func restoreSpoolDir(ctx context.Context, tgt isoTarget, d *isoDirHarvest) ([]string, error) {
	var warns []string
	f, err := os.Open(d.Spool)
	if err != nil {
		return warns, err
	}
	defer f.Close()
	if err := tgt.PutTar(ctx, d.Path, f); err != nil {
		return warns, fmt.Errorf("put tar to %s: %w", d.Path, err)
	}
	checkpointNeeded := false
	for _, r := range d.Repos {
		if r.Head == "" {
			continue
		}
		out, code, err := isoExec(ctx, tgt,
			[]string{"/bin/sh", "-c", `git -C "$1" rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit 3; git -C "$1" status --porcelain=v1 --untracked-files=normal 2>/dev/null | wc -l`, "sh", r.Path}, "/tmp", 20)
		if err != nil || code != 0 {
			msg := fmt.Sprintf(
				"restored %s repo %s: post-restore git status probe failed (err=%v exit=%d)", d.Path, r.Path, err, code)
			if r.IsWorktree {
				msg += " [linked worktree: .git points to a gitdir/object store that does not travel with the directory tar]"
			}
			warns = append(warns, msg)
			checkpointNeeded = true
			continue
		}
		got, _ := strconv.Atoi(strings.TrimSpace(out))
		if got != r.StatusLines {
			msg := fmt.Sprintf(
				"restored %s repo %s: git status lines before=%d after=%d (mismatch — verify manually before trusting uncommitted work there)",
				d.Path, r.Path, r.StatusLines, got)
			if r.IsWorktree {
				msg += " [linked worktree: .git metadata is not part of the directory tar]"
			}
			warns = append(warns, msg)
			checkpointNeeded = true
		}
	}
	if checkpointNeeded {
		dir := path.Join(d.Path, ".bridge-preserve", sanitizeTraceForPath(d.Trace))
		if err := isoEnsureRemoteDir(ctx, tgt, dir); err != nil {
			warns = append(warns, fmt.Sprintf("isolation dir %s: WIP recovery bundle mkdir failed: %v", d.Path, err))
			return warns, nil
		}
		if err := uploadIsoBundle(ctx, tgt, d, dir, d.Trace, "restored-wip-checkpoint"); err != nil {
			warns = append(warns, fmt.Sprintf("isolation dir %s: WIP recovery bundle upload failed: %v", d.Path, err))
			return warns, nil
		}
		warns = append(warns, fmt.Sprintf(
			"isolation dir %s: post-restore git metadata unavailable; WIP recovery bundle written to %s (work-*.patch + untracked-*.txt + iso-manifest.json)", d.Path, dir))
		var guides []string
		for i, r := range d.Repos {
			if r.Head == "" {
				continue
			}
			g := repoRecoveryGuide(r, dir, i)
			if g == "" {
				continue
			}
			guides = append(guides, g)
			d.Recovery = append(d.Recovery, g)
		}
		if len(guides) > 0 {
			// recovery.txt 方便人/agent 不依赖 resume prompt 也能找到步骤。
			_ = tgt.PutFile(ctx, dir, "recovery.txt", []byte(strings.Join(guides, "\n")+"\n"), 0o644)
		}
	}
	return warns, nil
}

// exportPatchDir patch 降级导出：目标同名目录 .bridge-preserve/<trace>/。
func exportPatchDir(ctx context.Context, tgt isoTarget, d *isoDirHarvest, trace string) ([]string, error) {
	var warns []string
	dir := path.Join(d.Path, ".bridge-preserve", sanitizeTraceForPath(trace))
	if err := isoEnsureRemoteDir(ctx, tgt, dir); err != nil {
		return warns, err
	}
	warns = append(warns, fmt.Sprintf(
		"isolation dir %s: patch-level export to %s (full restore skipped/failed)", d.Path, dir))
	if err := uploadIsoBundle(ctx, tgt, d, dir, trace, "patch-export"); err != nil {
		return warns, err
	}
	for i, r := range d.Repos {
		if !r.IsWorktree || r.Head == "" {
			continue
		}
		g := repoRecoveryGuide(r, dir, i)
		if g != "" {
			warns = append(warns, g)
			d.Recovery = append(d.Recovery, g)
		}
	}
	return warns, nil
}

// safeExplicitIsolationDir 判断会话工作区是否可作为显式保留目录：
// 必须是绝对且非系统根的目录，避免把 /work、/tmp 整棵打包。
func safeExplicitIsolationDir(p string) bool {
	p = filepath.Clean(strings.TrimSpace(p))
	if p == "" || p == "." || !filepath.IsAbs(p) || p == string(filepath.Separator) {
		return false
	}
	switch p {
	case "/work", "/tmp", "/var/tmp", "/home", "/root":
		return false
	}
	return true
}

// isolationExplicitDirs 汇总本次会话要显式保留的目录：环境声明优先，
// 再补会话真实工作区（session/new cwd 映射到执行端拼写，以及 remoteCwd）。
// 现网 /work/okx 这类无连字符租约仓库即使 mtime 早于会话也必须保留。
func (r *acpRunner) isolationExplicitDirs() []string {
	dirs := explicitPreserveDirs(r.envPairs)
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		seen[filepath.Clean(d)] = true
	}
	add := func(p string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if !safeExplicitIsolationDir(p) || seen[p] {
			return
		}
		seen[p] = true
		dirs = append(dirs, p)
	}
	if r.cfg != nil {
		add(r.cfg.remoteCwd)
	}
	if sc := strings.TrimSpace(r.currentSessionCwd()); sc != "" {
		if src := r.resolveWorkspaceSyncSource(sc, ""); src.Remote != "" {
			add(src.Remote)
		}
	}
	return dirs
}

// harvestSourceIsolation 是 migrateSessionRound 的入口包装：从 runner 取
// trace / 显式目录 / 会话开始时间，源端不可达时只记日志（事件由调用方发）。
func (r *acpRunner) harvestSourceIsolation(ctx context.Context, src *client.Client) *isolationHarvest {
	trace := ""
	if r.cfg != nil {
		trace = r.cfg.trace
	}
	var srcI isoSource
	if src != nil {
		srcI = src
	}
	// 收获整体设限：源端半死（连得上不回话）不能吃掉迁移预算。
	hctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	h := harvestIsolation(hctx, srcI, trace, r.isolationExplicitDirs(), r.startedAt)
	if h.Unreachable {
		r.logf("MIGRATE-PRESERVE-ISO-UNREACHABLE trace=%s err=%v（旧租约隔离目录无法收获，将在恢复提示中告知）", trace, h.Err)
	} else if len(h.Dirs) > 0 {
		r.logf("MIGRATE-PRESERVE-ISO-HARVEST trace=%s dirs=%d warnings=%s", trace, len(h.Dirs), strings.Join(h.warnings(), "; "))
	}
	return h
}
