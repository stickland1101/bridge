package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/dispatch"
)

// 工作区推送模式开关与 manifest sidecar。
//
// 透传链（2026-12-23）：
//  1. 运维在控制面设置 BRIDGE_WORKSPACE_PUSH_MODE（或写进 0600
//     ~/.config/bridge/acp-remote.env，acp-remote 的文件值优先）。
//  2. codeg 启动 acp-remote 时，internal/agents 渲染的 custom-agent spec 把该
//     变量放进 binary.env；cmd/bridge/serve 的 -env-passthrough /
//     BRIDGE_ENV_PASSTHROUGH 也会把它透传给 serve 子进程（serve.go 总是追加，
//     不依赖运维是否记得列出来）。
//  3. acp-remote 在 runAcp 启动时解析并校验，存入 cfg.pushMode；每次 push 再
//     经 workspacePushMode() 取用。
//
// 三模式：on（默认，现行为+manifest）、shadow（只落 manifest，不造 tar、
// 不传）、off（不落 manifest、不传，只记一行事件）。非法值点名变量和值报错。
//
// manifest 默认落 $BRIDGE_STATE_DIR/workspace-push-manifests（未设置时
// ~/.local/state/bridge/workspace-push-manifests），可用
// BRIDGE_WORKSPACE_PUSH_MANIFEST_DIR 覆盖；任何情况下都拒绝写进源工作区
// （防“manifest 被下一次打包带上去”的雪球自包含）。保留策略：默认按天保留
// 7 天、最多 500 个文件（BRIDGE_WORKSPACE_PUSH_MANIFEST_RETENTION_DAYS /
// BRIDGE_WORKSPACE_PUSH_MANIFEST_MAX_FILES 可调）。
//
// TODO(expires=2026-12-27): shadow 出口——四类执行端各≥2 路 shadow 后切 off
// 24h，验收 deleted_open<100MB、无>10MB push 文件、60m fetch bytes_out<1MB、
// eth0<30MiB/min；到期删除 bridge-push 代码。限额按用户 2026-12-23 裁决不另安排。
const (
	envWorkspacePushMode = "BRIDGE_WORKSPACE_PUSH_MODE"
	// envPushShadow 是 relay 层的新开关：默认关；显式开启后 bridge-push
	// 只观察并落真实 manifest 行，不造 tar、不传输。off 仍是最高优先级。
	// 它由 cmd/bridge/serve 无条件透传，主会话 canary 认领后才在现网打开。
	envPushShadow                         = "BRIDGE_PUSH_SHADOW"
	envWorkspacePushIncremental           = "BRIDGE_WORKSPACE_PUSH_INCREMENTAL"
	envWorkspacePushManifestDir           = "BRIDGE_WORKSPACE_PUSH_MANIFEST_DIR"
	envWorkspacePushManifestRetentionDays = "BRIDGE_WORKSPACE_PUSH_MANIFEST_RETENTION_DAYS"
	envWorkspacePushManifestMaxFiles      = "BRIDGE_WORKSPACE_PUSH_MANIFEST_MAX_FILES"

	defaultWorkspacePushManifestRetentionDays = 7
	defaultWorkspacePushManifestMaxFiles      = 500

	workspacePushManifestSchemaVersion = 1
)

type workspacePushMode string

const (
	workspacePushModeOn     workspacePushMode = "on"
	workspacePushModeShadow workspacePushMode = "shadow"
	workspacePushModeOff    workspacePushMode = "off"
)

// parseWorkspacePushMode 把 env 值解析成模式；空值按默认 on。
// 非法值必须点名变量和原值，绝不静默回落。
func parseWorkspacePushMode(raw string) (workspacePushMode, error) {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case "", string(workspacePushModeOn):
		return workspacePushModeOn, nil
	case string(workspacePushModeShadow):
		return workspacePushModeShadow, nil
	case string(workspacePushModeOff):
		return workspacePushModeOff, nil
	default:
		return "", fmt.Errorf("%s 非法值 %q（支持 on|shadow|off）", envWorkspacePushMode, strings.TrimSpace(raw))
	}
}

// workspacePushMode 取本次进程的生效模式：启动时已验证的 cfg.pushMode 优先；
// 单测/嵌入式调用没有 cfg 时从 f.lookupEnv（0600 文件 > 进程环境）现解析。
// BRIDGE_PUSH_SHADOW 是独立的 relay 层 shadow 开关，默认关；开启时把 on
// 降为 shadow，但绝不覆盖显式 off。
func (r *acpRunner) workspacePushMode() (workspacePushMode, error) {
	mode := workspacePushModeOn
	if r != nil && r.cfg != nil && r.cfg.pushMode != "" {
		mode = r.cfg.pushMode
	} else {
		raw := os.Getenv(envWorkspacePushMode)
		if r != nil && r.f != nil {
			raw = r.f.lookupEnv(envWorkspacePushMode)
		}
		m, err := parseWorkspacePushMode(raw)
		if err != nil {
			return "", err
		}
		mode = m
	}
	if mode != workspacePushModeOff && r.pushShadowEnabled() {
		return workspacePushModeShadow, nil
	}
	return mode, nil
}

// workspacePushIncrementalEnabled 只认显式的 1/true/yes/on：开启后 on 模式会
// 与同 lane/session 最近一次 done manifest 比较条目哈希，未变化就不做全量
// 重同步（增量判据，防重复全量外送）。0600 文件值优先于进程环境。
func (r *acpRunner) workspacePushIncrementalEnabled() bool {
	raw := os.Getenv(envWorkspacePushIncremental)
	if r != nil && r.f != nil {
		raw = r.f.lookupEnv(envWorkspacePushIncremental)
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// latestDoneManifest 扫描 manifest 目录，找同 lane/session 最近一次 phase=done
// 的记录；没有则返回 nil。文件名按时间戳顺序排序取最新。
func latestDoneManifest(dir, lane, session string) *workspacePushRecord {
	matches, err := filepath.Glob(filepath.Join(dir, "workspace-push-*.json"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	for _, p := range matches {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var prev workspacePushRecord
		if err := json.Unmarshal(raw, &prev); err != nil {
			continue
		}
		if prev.Phase != "done" || prev.Lane != lane || prev.Session != session {
			continue
		}
		prev.path = p
		return &prev
	}
	return nil
}

// pushShadowEnabled 只认显式的 1/true/yes/on；未设置或其它值一律关，
// 保证拼写错误永远不会打开 shadow。0600 文件值优先于进程环境。
func (r *acpRunner) pushShadowEnabled() bool {
	raw := os.Getenv(envPushShadow)
	if r != nil && r.f != nil {
		raw = r.f.lookupEnv(envPushShadow)
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// workspacePushRecord 是每次 push 的 manifest sidecar。start 阶段先落一份，
// 打包/传输结束后用同一路径原子重写为 done/failed（含 tar_bytes、ended_at）。
type workspacePushRecord struct {
	SchemaVersion   int                               `json:"schema_version"`
	Phase           string                            `json:"phase"` // start|shadow|done|failed
	Mode            string                            `json:"mode"`
	Trigger         string                            `json:"trigger"`
	SourcePath      string                            `json:"source_path"`
	SourceDev       uint64                            `json:"st_dev"`
	SourceDevKnown  bool                              `json:"st_dev_known"`
	EntryCount      int                               `json:"entry_count"`
	TotalBytes      int64                             `json:"total_bytes"`
	EntryListSHA256 string                            `json:"entry_list_sha256"`
	TopEntries      []archive.WorkspaceInventoryEntry `json:"top_entries"`
	TarBytes        int64                             `json:"tar_bytes"`
	StartedAt       string                            `json:"started_at"`
	EndedAt         string                            `json:"ended_at,omitempty"`
	Lane            string                            `json:"lane"`
	Session         string                            `json:"session"`
	Trace           string                            `json:"trace,omitempty"`
	Error           string                            `json:"error,omitempty"`

	path string
}

func newWorkspacePushRecord(mode workspacePushMode, trigger, localCwd string, inv *archive.WorkspaceInventory) *workspacePushRecord {
	rec := &workspacePushRecord{
		SchemaVersion:   workspacePushManifestSchemaVersion,
		Mode:            string(mode),
		Trigger:         trigger,
		SourcePath:      localCwd,
		EntryCount:      inv.EntryCount,
		TotalBytes:      inv.TotalBytes,
		EntryListSHA256: inv.EntryListSHA256,
		TopEntries:      inv.TopEntries,
		SourceDev:       inv.RootDev,
		SourceDevKnown:  inv.RootDevKnown,
	}
	return rec
}

// workspacePushIdentifiers 只把 lane/session 的 sha256 前缀写进 manifest：
// 足够关联同一条 lane/会话，又不会把原始标识（可能含租户/项目信息）落盘。
func (r *acpRunner) workspacePushIdentifiers() (lane, session string) {
	laneRaw := ""
	if r != nil && r.cfg != nil {
		laneRaw = r.cfg.lane
	}
	if laneRaw == "" {
		laneRaw = laneInboxLaneID()
	}
	sessionRaw := ""
	if r != nil {
		sessionRaw = r.dispatchExternalID
		if sessionRaw == "" {
			sessionRaw = r.resumeSID
		}
	}
	return redactWorkspaceIdentifier(laneRaw), redactWorkspaceIdentifier(sessionRaw)
}

func redactWorkspaceIdentifier(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(v))
	return "sha256:" + hex.EncodeToString(sum[:])[:12]
}

// workspacePushManifestDir 解析 sidecar 目录并保证它不在源目录内。
// 显式配置落在源内是硬错误（绝不“悄悄换个地方”）；默认目录落在源内时
// 依次回退到系统临时目录，仍不行才报错。
func workspacePushManifestDir(source string) (string, error) {
	src, err := filepath.Abs(filepath.Clean(source))
	if err != nil {
		return "", err
	}
	if v := strings.TrimSpace(os.Getenv(envWorkspacePushManifestDir)); v != "" {
		dir, err := filepath.Abs(filepath.Clean(v))
		if err != nil {
			return "", err
		}
		if pathWithin(src, dir) {
			return "", fmt.Errorf("%s=%s 落在源目录 %s 内（禁止雪球自包含）", envWorkspacePushManifestDir, dir, src)
		}
		return dir, nil
	}
	candidates := []string{
		filepath.Join(dispatch.DefaultStateDir(), "workspace-push-manifests"),
		filepath.Join(os.TempDir(), "bridge-workspace-push-manifests"),
	}
	for _, cand := range candidates {
		dir, err := filepath.Abs(filepath.Clean(cand))
		if err != nil {
			continue
		}
		if !pathWithin(src, dir) {
			return dir, nil
		}
	}
	return "", fmt.Errorf("找不到源目录 %s 之外的 manifest 目录（可用 %s 指定）", src, envWorkspacePushManifestDir)
}

// pathWithin 判断 child 是否等于 parent 或位于其下（不含通过 .. 越界）。
func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func workspacePushManifestRetention() (days int, maxFiles int) {
	days, maxFiles = defaultWorkspacePushManifestRetentionDays, defaultWorkspacePushManifestMaxFiles
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(envWorkspacePushManifestRetentionDays))); err == nil && v >= 0 {
		days = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(envWorkspacePushManifestMaxFiles))); err == nil && v >= 0 {
		maxFiles = v
	}
	return days, maxFiles
}

// writeWorkspacePushRecord 原子写 sidecar（同目录临时文件 + rename），
// 随后按保留策略清理旧文件。start 与 done/failed 写同一路径。
func writeWorkspacePushRecord(dir string, rec *workspacePushRecord, now time.Time) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, "workspace-push-*.json.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if rec.path == "" {
		rec.path = strings.TrimSuffix(tmpName, ".tmp")
	}
	if err := os.Rename(tmpName, rec.path); err != nil {
		// Windows 不允许 rename 覆盖已存在目标；先删再改名。
		_ = os.Remove(rec.path)
		if err := os.Rename(tmpName, rec.path); err != nil {
			return err
		}
	}
	pruneWorkspacePushManifests(dir, rec.path, now)
	return nil
}

// pruneWorkspacePushManifests 只清本模块自己的 workspace-push-*.json：
// 先按天删过期，再按数量从旧到新删。当前文件永不删除。
func pruneWorkspacePushManifests(dir, keep string, now time.Time) {
	days, maxFiles := workspacePushManifestRetention()
	matches, _ := filepath.Glob(filepath.Join(dir, "workspace-push-*.json"))
	type item struct {
		path string
		mod  time.Time
	}
	items := make([]item, 0, len(matches))
	for _, p := range matches {
		if p == keep {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		items = append(items, item{path: p, mod: st.ModTime()})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod.After(items[j].mod) })

	remaining := 0
	if maxFiles > 0 {
		remaining = maxFiles - 1 // keep 自身占一个名额
	}
	for _, it := range items {
		expired := days > 0 && now.Sub(it.mod) > time.Duration(days)*24*time.Hour
		overLimit := maxFiles > 0 && remaining <= 0
		if expired || overLimit {
			_ = os.Remove(it.path)
			continue
		}
		if maxFiles > 0 {
			remaining--
		}
	}
}

func (r *acpRunner) logWorkspacePushModeEvent(mode workspacePushMode, trigger, localCwd, remoteCwd, extra string) {
	trace := ""
	if r != nil && r.cfg != nil {
		trace = r.cfg.trace
	}
	if extra != "" && !strings.HasPrefix(extra, " ") {
		extra = " " + extra
	}
	fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-PUSH-MODE mode=%s trigger=%s local=%s remote=%s%s\n",
		trace, mode, trigger, localCwd, remoteCwd, extra)
}

func (r *acpRunner) logWorkspacePushManifestError(stage, localCwd string, err error) {
	if err == nil {
		return
	}
	trace := ""
	if r != nil && r.cfg != nil {
		trace = r.cfg.trace
	}
	fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-PUSH-MANIFEST-ERR stage=%s local=%s err=%v\n",
		trace, stage, localCwd, err)
}

// pushWorkspaceWithMode 是所有工作区 push 的唯一模式入口：
//   - off：不扫描、不落 manifest、不造 tar、不传，只记一行事件；
//   - shadow：扫描并落 manifest（phase=shadow），绝不调用 PushDirStream；
//   - on：打包前落 start manifest，PushDirStream 后用同一路径重写 done/failed。
//
// 返回 transferred=false 表示调用方不要再去写远端 manifest/做远端核对。
func (r *acpRunner) pushWorkspaceWithMode(ctx context.Context, c workspaceSyncClient,
	trigger, localCwd, remoteCwd string, max int64) (tarBytes int64, transferred bool, err error) {
	mode, err := r.workspacePushMode()
	if err != nil {
		return 0, false, err
	}
	if mode == workspacePushModeOff {
		r.logWorkspacePushModeEvent(mode, trigger, localCwd, remoteCwd, "")
		return 0, false, nil
	}
	manifestDir, err := workspacePushManifestDir(localCwd)
	if err != nil {
		return 0, false, err
	}
	stats := &archive.SkipStats{}
	inv, err := archive.BuildWorkspaceInventory(localCwd, archive.Options{
		MaxFileSize: workspaceManifestMaxFileBytes,
		SkipStats:   stats,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "[acp-remote] "+format+"\n", args...)
		},
	})
	if err != nil {
		return 0, false, err
	}
	if stats.Any() {
		fmt.Fprintf(os.Stderr, "[acp-remote] WORKSPACE-PUSH-INVENTORY-SKIP local=%s skipped=%s\n", localCwd, stats)
	}

	now := time.Now()
	rec := newWorkspacePushRecord(mode, trigger, localCwd, inv)
	rec.StartedAt = now.UTC().Format(time.RFC3339Nano)
	rec.Lane, rec.Session = r.workspacePushIdentifiers()
	if r != nil && r.cfg != nil {
		rec.Trace = redactSecrets(r.cfg.trace)
	}
	// 增量判据：on 模式下若最近一次 done manifest 的条目哈希与本次完全相同，
	// 则不做全量重同步（跳过 PushDirStream），只落一行 incremental-skip 事件。
	// 这是止血项：消除“workspace 无变化仍全量外送”的 TX 来源。
	if mode == workspacePushModeOn && r.workspacePushIncrementalEnabled() {
		if prev := latestDoneManifest(manifestDir, rec.Lane, rec.Session); prev != nil &&
			prev.EntryListSHA256 == inv.EntryListSHA256 && prev.EntryCount == inv.EntryCount {
			r.logWorkspacePushModeEvent(mode, trigger, localCwd, remoteCwd,
				fmt.Sprintf("incremental-skip entries=%d bytes=%d unchanged_sha=%s", inv.EntryCount, inv.TotalBytes, inv.EntryListSHA256))
			return 0, false, nil
		}
	}
	rec.Phase = "start"
	if mode == workspacePushModeShadow {
		rec.Phase = "shadow"
		rec.EndedAt = rec.StartedAt
	}
	if werr := writeWorkspacePushRecord(manifestDir, rec, now); werr != nil {
		if mode == workspacePushModeShadow {
			return 0, false, werr
		}
		r.logWorkspacePushManifestError("start", localCwd, werr)
	}
	if mode == workspacePushModeShadow {
		r.logWorkspacePushModeEvent(mode, trigger, localCwd, remoteCwd,
			fmt.Sprintf("entries=%d bytes=%d manifest=%s", inv.EntryCount, inv.TotalBytes, rec.path))
		return 0, false, nil
	}

	tarBytes, perr := c.PushDirStream(ctx, localCwd, remoteCwd, max)
	rec.TarBytes = tarBytes
	rec.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if perr != nil {
		rec.Phase = "failed"
		rec.Error = redactSecrets(perr.Error())
	} else {
		rec.Phase = "done"
	}
	if werr := writeWorkspacePushRecord(manifestDir, rec, time.Now()); werr != nil {
		r.logWorkspacePushManifestError(rec.Phase, localCwd, werr)
	}
	return tarBytes, true, perr
}
