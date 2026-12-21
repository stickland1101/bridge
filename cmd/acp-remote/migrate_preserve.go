package main

// 迁移时未提交工作保留（LEASE-MIGRATION-WORK-1808）。
//
// 背景：5213 会话跨租约迁移（805c4cb5 -> 98e643707c11）后，旧租约上的
// /work/share-bundle-1754-805c4cb5/ 未随迁移保留，险些丢掉未推工作。
// 审计结论：会话迁移与工作区保留由 bridge（本包 migrate.go/session_sync.go）
// 负责；colab-lab 只负责租约轮换与发布 colab-lease.json，不碰会话工作区。
//
// 旧 applyGitSnapshot 的静默丢弃点：
//   - captureGit 只抓 `git diff HEAD`，未跟踪文件完全不在快照里，快照也只
//     落在控制面 ~/.local/state/bridge/session-git/，新租约上无任何留痕；
//   - diff 被截断（>256KB）时直接跳过 git apply 且不记日志；
//   - PutFile/git apply 失败只写一行 log，迁移照常记 resumed；
//   - 从不校验目标 HEAD 与快照 HEAD 是否一致，异基 apply 可能失败或写坏；
//   - 迁移只同步 remoteCwd 子树，remoteCwd 之外的隔离目录（如
//     /work/<lane>-<旧主机名>/）从未被清点，丢失时无任何告警。
//
// 本文件的对策（最小面）：
//   - 快照补未跟踪文件清单（captureGit，见 session_sync.go）；
//   - 每次迁移尝试都把 work.patch + untracked.txt + manifest.json 导出到
//     目标租约 <remoteCwd>/.bridge-preserve/<trace>/，即使后续接管失败或
//     迁移耗尽，补丁与清单在新主机上仍可达；
//   - 目标有 .git 时先核对 HEAD 一致才 git apply；截断的半截 patch 只作
//     证据导出、绝不 apply；
//   - 所有保留失败/降级都通过 migrateEvent(phase=preserve-failed) 与
//     MIGRATE-PRESERVE-ERR 日志显式告警，不再静默记 resumed。
//
// 边界：remoteCwd 之外的目录 bridge 无权擅自同步（unsafeWorkspaceRoot 的
// 约束针对本地根，远端任意目录同样不可漫进）。这类目录的丢失无法在本 lane
// 内根治，但 manifest 会明确写出「未跟踪清单之外的远端路径不随迁移保留」，
// 且每次迁移的 preserve-warn 事件让丢失可见，而不是静默消失。
import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// maxPreservedUntracked 是快照/清单里未跟踪文件条目的上限，超出截断并告警。
const maxPreservedUntracked = 512

// preserveTarget 是 preserveGitWork 需要的目标租约最小能力，*client.Client
// 天然满足；单测用 fake 记录上传与 Exec。
type preserveTarget interface {
	PutFile(ctx context.Context, remoteDir, name string, data []byte, mode int64) error
	Exec(ctx context.Context, r client.ExecReq, onEvent func(client.Event)) (int, error)
}

// preservationManifest 是导出到目标租约的清单：让新主机上的人/agent 能在
// 不依赖控制面的情况下核对「迁移带走了哪些未提交工作、还剩什么没带走」。
type preservationManifest struct {
	Trace              string   `json:"trace"`
	SID                string   `json:"sid,omitempty"`
	Branch             string   `json:"branch,omitempty"`
	Head               string   `json:"head,omitempty"`
	Dirty              bool     `json:"dirty"`
	DiffStat           string   `json:"diff_stat,omitempty"`
	DiffBytes          int      `json:"diff_bytes"`
	DiffTruncated      bool     `json:"diff_truncated,omitempty"`
	Untracked          []string `json:"untracked,omitempty"`
	UntrackedTruncated bool     `json:"untracked_truncated,omitempty"`
	Warnings           []string `json:"warnings,omitempty"`
	ExportedAtUnix     int64    `json:"exported_at_unix"`
}

// preserveResult 是一次保留导出的结果：Warnings 非空或 err 非空都必须由
// 调用方发事件告警（见 migrate.go 调用点），不允许静默吞掉。
type preserveResult struct {
	Dir      string
	Applied  bool
	Warnings []string
}

// parseUntrackedOutput 解析 `git ls-files --others --exclude-standard` 的
// 输出（每行一个路径），超过上限截断并置 truncated。
func parseUntrackedOutput(out string, capN int) ([]string, bool) {
	var files []string
	truncated := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if capN > 0 && len(files) >= capN {
			truncated = true
			continue
		}
		files = append(files, line)
	}
	return files, truncated
}

// preservationBundleDir 返回补丁导出目录：优先放进目标工作区（新会话的
// cwd 内、agent 后续 git status 一眼可见），remoteCwd 为空时退 /tmp。
func preservationBundleDir(remoteCwd, trace string) string {
	name := sanitizeTraceForPath(trace)
	if strings.TrimSpace(remoteCwd) == "" {
		return path.Join("/tmp", "bridge-preserve", name)
	}
	return path.Join(strings.TrimRight(remoteCwd, "/"), ".bridge-preserve", name)
}

func sanitizeTraceForPath(trace string) string {
	trace = strings.TrimSpace(trace)
	if trace == "" {
		return "unknown"
	}
	r := strings.NewReplacer("/", "_", "\\", "_", " ", "_")
	return r.Replace(trace)
}

// buildPreservationManifest 由快照组装清单与告警（纯函数，便于单测）。
// targetWarnings 是目标侧探针追加的告警（如无 .git、HEAD 不一致）。
func buildPreservationManifest(snap *gitSnapshot, trace, sid string, extraWarnings []string) preservationManifest {
	m := preservationManifest{
		Trace: trace, SID: sid, ExportedAtUnix: time.Now().Unix(),
	}
	if snap == nil {
		m.Warnings = append(m.Warnings,
			"no git snapshot captured (workspace is not a git repo or capture failed); no patch exported")
		m.Warnings = append(m.Warnings, extraWarnings...)
		return m
	}
	m.Branch = snap.Branch
	m.Head = snap.Head
	m.Dirty = snap.Dirty
	m.DiffStat = snap.DiffStat
	m.DiffBytes = len(snap.Diff)
	m.DiffTruncated = snap.Truncated
	m.Untracked = snap.Untracked
	m.UntrackedTruncated = snap.UntrackedTruncated
	if snap.Truncated {
		m.Warnings = append(m.Warnings,
			"git diff was truncated at capture; exported work.patch is partial evidence only and was NOT applied")
	}
	if len(snap.Untracked) > 0 {
		m.Warnings = append(m.Warnings, fmt.Sprintf(
			"%d untracked file(s) inventoried in untracked.txt; their contents travel only via workspace sync inside the session cwd — anything outside remoteCwd is covered separately by source-lease isolation harvest (migrate_preserve_source.go: preserve-isolation events + iso-manifest), not by this bundle",
			len(snap.Untracked)))
	}
	if snap.UntrackedTruncated {
		m.Warnings = append(m.Warnings,
			fmt.Sprintf("untracked list truncated at %d entries", maxPreservedUntracked))
	}
	m.Warnings = append(m.Warnings, extraWarnings...)
	return m
}

// execOutput 跑一条远端命令并收集 stdout（Event.D）。
func execOutput(ctx context.Context, c preserveTarget, argv []string, cwd string, timeoutS int) (string, int, error) {
	var out strings.Builder
	code, err := c.Exec(ctx, client.ExecReq{Argv: argv, Cwd: cwd, TimeoutS: timeoutS},
		func(ev client.Event) { _, _ = out.Write(execEventText(ev)) })
	return out.String(), code, err
}

// preserveGitWork 把快照的未提交工作导出到目标租约并尽量 apply：
//  1. 探针目标 .git 与 HEAD（有 .git 且 diff 非空非截断时）；
//  2. 上传 manifest.json / untracked.txt / work.patch 到导出目录；
//  3. HEAD 一致才 git apply work.patch；不一致/截断/无 .git 不 apply，
//     但证据已落盘，且以 warning 或 error 明确返回给调用方告警。
func preserveGitWork(ctx context.Context, c preserveTarget, remoteCwd string, snap *gitSnapshot, trace, sid string) (preserveResult, error) {
	dir := preservationBundleDir(remoteCwd, trace)
	res := preserveResult{Dir: dir}
	if c == nil {
		return res, fmt.Errorf("preserve: no target client")
	}

	// 目标探针必须在组装清单前做完：无 .git / HEAD 不一致都要写进 manifest，
	// 这样事后在目标主机上只看 manifest 就能知道 apply 为何没发生。
	targetHead := ""
	hasGit := false
	probeErr := error(nil)
	if snap != nil && snap.Head != "" {
		// linked git worktree 的 .git 是文件（gitdir: ...），不是目录；两种都算有 .git。
		_, code, err := execOutput(ctx, c,
			[]string{"/bin/sh", "-c", `[ -d "$1/.git" ] || [ -f "$1/.git" ]`, "sh", remoteCwd}, "/tmp", 15)
		switch {
		case err != nil:
			probeErr = fmt.Errorf("probe target .git: %w", err)
		case code == 0:
			hasGit = true
		}
		if hasGit && snap.Diff != "" && !snap.Truncated {
			out, code, err := execOutput(ctx, c,
				[]string{"/bin/sh", "-c", `git -C "$1" rev-parse HEAD`, "sh", remoteCwd}, "/tmp", 15)
			switch {
			case err != nil:
				probeErr = fmt.Errorf("probe target HEAD: %w", err)
			case code != 0:
				probeErr = fmt.Errorf("probe target HEAD: git rev-parse exit %d", code)
			default:
				targetHead = strings.TrimSpace(out)
			}
		}
	}

	var extra []string
	headMismatch := false
	switch {
	case probeErr != nil:
		extra = append(extra, probeErr.Error())
	case snap != nil && snap.Head != "" && !hasGit:
		extra = append(extra, fmt.Sprintf(
			"target workspace has no .git; work.patch and untracked.txt exported to %s — reconstruct with git apply after cloning", dir))
	case snap != nil && snap.Truncated && hasGit:
		extra = append(extra, "truncated diff with target .git present: refusing partial git apply")
	case targetHead != "" && snap != nil && targetHead != snap.Head:
		headMismatch = true
		extra = append(extra, fmt.Sprintf(
			"target HEAD %s != snapshot HEAD %s: refusing git apply (patch exported to %s)",
			short12(targetHead), short12(snap.Head), dir))
	}

	manifest := buildPreservationManifest(snap, trace, sid, extra)
	res.Warnings = manifest.Warnings

	// 先把证据落到目标租约：后续 apply 失败或接管失败，补丁都还在。
	if _, code, err := execOutput(ctx, c,
		[]string{"/bin/sh", "-c", `mkdir -p "$1"`, "sh", dir}, "/tmp", 15); err != nil {
		return res, fmt.Errorf("preserve: mkdir %s: %w", dir, err)
	} else if code != 0 {
		return res, fmt.Errorf("preserve: mkdir %s exit %d", dir, code)
	}
	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return res, fmt.Errorf("preserve: marshal manifest: %w", err)
	}
	if err := c.PutFile(ctx, dir, "manifest.json", append(rawManifest, '\n'), 0o644); err != nil {
		return res, fmt.Errorf("preserve: upload manifest.json to %s: %w", dir, err)
	}
	untrackedTxt := ""
	if snap != nil && len(snap.Untracked) > 0 {
		untrackedTxt = strings.Join(snap.Untracked, "\n") + "\n"
	}
	if err := c.PutFile(ctx, dir, "untracked.txt", []byte(untrackedTxt), 0o644); err != nil {
		return res, fmt.Errorf("preserve: upload untracked.txt to %s: %w", dir, err)
	}
	patch := ""
	if snap != nil {
		patch = snap.Diff
	}
	if err := c.PutFile(ctx, dir, "work.patch", []byte(patch), 0o644); err != nil {
		return res, fmt.Errorf("preserve: upload work.patch to %s: %w", dir, err)
	}

	// 证据已落盘，以下失败必须显式上报（调用方发 preserve-failed 事件）。
	if probeErr != nil {
		return res, probeErr
	}
	if snap == nil || snap.Head == "" || !hasGit {
		return res, nil
	}
	if snap.Truncated {
		return res, fmt.Errorf("preserve: diff truncated at capture, partial patch exported to %s and not applied", dir)
	}
	if headMismatch {
		return res, fmt.Errorf("preserve: target HEAD %s != snapshot HEAD %s, git apply refused, patch exported to %s",
			short12(targetHead), short12(snap.Head), dir)
	}
	if snap.Diff == "" {
		return res, nil
	}
	patchPath := path.Join(dir, "work.patch")
	if _, code, err := execOutput(ctx, c,
		[]string{"/bin/sh", "-c", `git -C "$1" apply --whitespace=nowarn "$2"`, "sh", remoteCwd, patchPath},
		"/tmp", 60); err != nil {
		return res, fmt.Errorf("preserve: git apply %s: %w (patch exported to %s)", patchPath, err, dir)
	} else if code != 0 {
		return res, fmt.Errorf("preserve: git apply %s exit %d (patch exported to %s)", patchPath, code, dir)
	}
	res.Applied = true
	return res, nil
}

// applyGitSnapshot 把控制面的 git 状态对齐到新租约（迁移专用，见
// preserveGitWork 的文件头注释）。返回结果与错误由调用方发事件告警：
// err 非空或 Warnings 非空都不得静默。
func (r *acpRunner) applyGitSnapshot(ctx context.Context, c *client.Client, lease string) (preserveResult, error) {
	s := r.currentSyncer()
	sid := ""
	if s != nil {
		sid = s.sid
	}
	// 迁移开始才抓最新快照：lastGit 可能落后于源租约死亡前最后一轮同步，
	// 用顺手更新的 lastGit 兜底（抓不到时保留旧快照，不清空）。
	snap := (*gitSnapshot)(nil)
	if r.cfg != nil && r.cfg.localCwd != "" {
		snap = captureGit(r.cfg.localCwd)
	}
	if snap == nil && s != nil {
		s.mu.Lock()
		snap = s.lastGit
		s.mu.Unlock()
	}
	if snap != nil && s != nil {
		s.mu.Lock()
		s.lastGit = snap
		s.mu.Unlock()
	}
	res, err := preserveGitWork(ctx, c, r.cfg.remoteCwd, snap, r.cfg.trace, sid)
	if res.Dir != "" {
		if err != nil {
			r.logf("MIGRATE-PRESERVE-ERR lease=%s dir=%s err=%v", lease, res.Dir, err)
		} else if res.Applied {
			r.logf("MIGRATE-PRESERVE lease=%s dir=%s applied=true head=%s untracked=%d",
				lease, res.Dir, short12(manifestHead(res, snap)), manifestUntrackedCount(snap))
		} else {
			r.logf("MIGRATE-PRESERVE lease=%s dir=%s applied=false head=%s untracked=%d warnings=%s",
				lease, res.Dir, short12(manifestHead(res, snap)), manifestUntrackedCount(snap),
				strings.Join(res.Warnings, "; "))
		}
	}
	return res, err
}

func manifestHead(_ preserveResult, snap *gitSnapshot) string {
	if snap == nil {
		return ""
	}
	return snap.Head
}

func manifestUntrackedCount(snap *gitSnapshot) int {
	if snap == nil {
		return 0
	}
	return len(snap.Untracked)
}
