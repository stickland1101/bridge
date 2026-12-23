// Package keepersnap 组装 keeper 每轮所需的只读复合快照。
//
// 它替代控制面独立脚本 ~/bin/keeper-snapshot.py 的 SSH 调用：一次采集
// 主机磁盘/可用内存、派发等锁文件状态、转录文件 bytes+mtime、lane inbox
// 最大 seq 与磁盘告警 lane 的只读消费视图，任何单个来源缺失或损坏只进入
// errors，不会让整份快照失败。本包不做 --watch、不发网络请求、不落独立缓存，
// 不读取转录内容；inbox 只读最新磁盘告警事件 payload（由 internal/diskalert）。
package keepersnap

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/diskalert"
	"github.com/stickland1101/bridge/internal/fsinfo"
	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/supplyread"
)

const (
	// Version 是快照 JSON 结构版本。
	Version = 1
	// maxErrors 限制 errors 条目数，避免坏目录把响应撑大。
	maxErrors = 64
	// maxErrLen 限制单条错误长度（只保留来源与错误，不含文件内容）。
	maxErrLen = 320
	// maxTranscriptFiles 防止误指向超大目录时无限扫描。
	maxTranscriptFiles = 50000
	// MaxOutputBytes 是 CLI/HTTP 输出上限（1 MiB）。
	MaxOutputBytes = 1 << 20
)

// Config 是采集路径。空字段回退到 DefaultConfig 的默认值。
type Config struct {
	DiskPath        string `json:"disk_path"`
	MeminfoPath     string `json:"meminfo_path"`
	StateDir        string `json:"state_dir"`
	TranscriptsPath string `json:"transcripts_path"`
	InboxPath       string `json:"inbox_path"`
	// DiskAlertStatusPath 是 disk watermark writer 的状态文件（lane 写失败时的
	// 回退通道）。空则用 <state>/disk-watermark-governor.json。
	DiskAlertStatusPath string `json:"disk_alert_status_path"`
	// BridgeDBPath 是统一 DB（schema v9 pool_watermark / supply_alerts）。
	// 缺失文件或旧 schema 无表只产生 supply.status=no_data，不记 errors。
	BridgeDBPath string `json:"bridge_db_path"`
	// SpawnCanaryEnabled opts in to opening BridgeDBPath for the spawn canary
	// counter. Default off keeps the passive snapshot zero-write. SinceMS
	// anchors the post-deploy window (0 = whole history); Window defaults to 20.
	SpawnCanaryEnabled bool  `json:"spawn_canary_enabled,omitempty"`
	SpawnCanarySinceMS int64 `json:"spawn_canary_since_ms,omitempty"`
	SpawnCanaryWindow  int   `json:"spawn_canary_window,omitempty"`
	// Now 可注入时钟（单测用）；nil 使用 time.Now。
	Now func() time.Time `json:"-"`
}

// LockInfo 是一个锁文件的只读探测结果。
//
// Exists 表示锁文件存在；Held 表示当前被其他句柄以排他锁持有（探测时
// 尝试取共享锁，取不到即视为持有，随后立即释放）。缺失的锁文件是正常
// 状态，不记入 errors。
type LockInfo struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	Held   bool   `json:"held"`
	Error  string `json:"error,omitempty"`
}

// Transcripts 是转录目录的聚合统计（只 stat，不读内容）。
type Transcripts struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	Mtime int64  `json:"mtime"`
	Files int    `json:"files"`
}

// Inbox 是 lane inbox 的聚合统计（只看事件文件名，不读事件内容）。
type Inbox struct {
	Path   string `json:"path"`
	MaxSeq int    `json:"max_seq"`
	Lanes  int    `json:"lanes"`
	Files  int    `json:"files"`
}

// Supply 是 db supply（schema v9 pool_watermark）的只读水位摘要。
// 每个池独立带 status/age；缺失池的 relay_agents 省略（不是 0）。
type Supply struct {
	Status       string                `json:"status"`
	ObservedAtMS *int64                `json:"observed_at_ms,omitempty"`
	AgeS         *int64                `json:"age_s,omitempty"`
	Error        string                `json:"error,omitempty"`
	Pools        []supplyread.PoolView `json:"pools"`
	OpenAlerts   []supplyread.Alert    `json:"open_alerts"`
}

// Snapshot 是 keeper 复合快照。字段名与 keeper-snapshot.py 的消费口径
// 兼容：df_free_gb / mem_available_mb / locks / transcripts / inbox；
// supply 为新增的 db supply 只读摘要。
type Snapshot struct {
	V              int                 `json:"v"`
	TS             int64               `json:"ts"`
	Rev            string              `json:"rev"`
	DFFreeGB       float64             `json:"df_free_gb"`
	MemAvailableMB int64               `json:"mem_available_mb"`
	Locks          map[string]LockInfo `json:"locks"`
	Transcripts    Transcripts         `json:"transcripts"`
	Inbox          Inbox               `json:"inbox"`
	// DiskAlert 是 disk-watermark-alerts lane 的单真相源消费视图。
	// 缺失/不可读证据为 unknown 且数值字段省略，绝不合成 0。
	DiskAlert     diskalert.Status                `json:"disk_alert"`
	Supply        Supply                          `json:"supply"`
	RelayAgents   supplyread.RelayAgentsSummary   `json:"relay_agents"`
	DashSnapshots supplyread.DashSnapshotsSummary `json:"dash_snapshots"`
	SpawnCanary   *lanelledger.SpawnCanary        `json:"spawn_canary,omitempty"`
	Errors        []string                        `json:"errors"`
}

// DefaultConfig 返回控制面默认路径：磁盘 /、/proc/meminfo、
// ~/.local/state/bridge（BRIDGE_STATE_DIR 可覆盖）、
// ~/.local/share/codeg/acp-transcripts（CODEG_ACP_TRANSCRIPTS 可覆盖）、
// <state>/lane-inbox。
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	stateDir := strings.TrimSpace(os.Getenv("BRIDGE_STATE_DIR"))
	if stateDir == "" {
		if home != "" {
			stateDir = filepath.Join(home, ".local", "state", "bridge")
		} else {
			stateDir = "/tmp/bridge-state"
		}
	}
	transcripts := strings.TrimSpace(os.Getenv("CODEG_ACP_TRANSCRIPTS"))
	if transcripts == "" {
		if home != "" {
			transcripts = filepath.Join(home, ".local", "share", "codeg", "acp-transcripts")
		} else {
			transcripts = "/tmp/acp-transcripts"
		}
	}
	return Config{
		DiskPath:            "/",
		MeminfoPath:         "/proc/meminfo",
		StateDir:            stateDir,
		TranscriptsPath:     transcripts,
		InboxPath:           filepath.Join(stateDir, "lane-inbox"),
		DiskAlertStatusPath: filepath.Join(stateDir, "disk-watermark-governor.json"),
		BridgeDBPath:        bridgedb.DefaultPath(),
		Now:                 time.Now,
	}
}

func normalizeConfig(cfg Config) Config {
	def := DefaultConfig()
	if strings.TrimSpace(cfg.DiskPath) == "" {
		cfg.DiskPath = def.DiskPath
	}
	if strings.TrimSpace(cfg.MeminfoPath) == "" {
		cfg.MeminfoPath = def.MeminfoPath
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		cfg.StateDir = def.StateDir
	}
	if strings.TrimSpace(cfg.TranscriptsPath) == "" {
		cfg.TranscriptsPath = def.TranscriptsPath
	}
	if strings.TrimSpace(cfg.InboxPath) == "" {
		cfg.InboxPath = def.InboxPath
	}
	if strings.TrimSpace(cfg.DiskAlertStatusPath) == "" {
		cfg.DiskAlertStatusPath = def.DiskAlertStatusPath
	}
	if strings.TrimSpace(cfg.BridgeDBPath) == "" {
		cfg.BridgeDBPath = def.BridgeDBPath
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return cfg
}

// Collect 采集一份快照。单个来源失败只追加 errors，返回的快照仍可直接编码。
func Collect(cfg Config) Snapshot {
	cfg = normalizeConfig(cfg)
	now := cfg.Now().Unix()
	snap := Snapshot{
		V:           Version,
		TS:          now,
		Locks:       map[string]LockInfo{},
		Errors:      []string{},
		Transcripts: Transcripts{Path: cfg.TranscriptsPath},
		Inbox:       Inbox{Path: cfg.InboxPath},
	}

	addErr := func(format string, args ...any) {
		if len(snap.Errors) >= maxErrors {
			return
		}
		s := fmt.Sprintf(format, args...)
		if len(s) > maxErrLen {
			s = s[:maxErrLen] + "..."
		}
		snap.Errors = append(snap.Errors, s)
	}

	// 磁盘可用空间：free = total - used（fsinfo 的 used 已按 Bavail 口径）。
	if total, used, ok := fsinfo.DiskUsage(cfg.DiskPath); ok {
		free := total - used
		if free < 0 {
			free = 0
		}
		snap.DFFreeGB = math.Round(float64(free)/(1<<30)*100) / 100
	} else {
		addErr("disk: statfs %s unavailable", cfg.DiskPath)
	}

	// 可用内存：直接解析可注入的 meminfo 路径，避免测试依赖宿主 /proc。
	if mb, err := memAvailableMB(cfg.MeminfoPath); err != nil {
		addErr("meminfo: %v", err)
	} else {
		snap.MemAvailableMB = mb
	}

	// 锁文件：只读探测，不创建、不改写。
	for name, path := range defaultLockPaths(cfg.StateDir) {
		info := probeLock(path)
		if info.Error != "" {
			addErr("locks[%s]: %s", name, info.Error)
		}
		snap.Locks[name] = info
	}

	// 转录：聚合 bytes 与最新 mtime；不读取文件内容。
	tr, trErrs := collectTranscripts(cfg.TranscriptsPath)
	snap.Transcripts = tr
	for _, e := range trErrs {
		addErr("transcripts: %s", e)
	}

	// inbox：按 lane 目录扫描事件文件名，取全局最大 seq。
	inb, inbErrs := collectInbox(cfg.InboxPath)
	snap.Inbox = inb
	for _, e := range inbErrs {
		addErr("inbox: %s", e)
	}

	// disk alert：只读消费既有 lane-inbox 真相源；不写事件、不推进 watermark。
	// status 文件只在 lane 写失败时作为显式回退通道参与对账。
	snap.DiskAlert = diskalert.ReadConfig(diskalert.Config{
		InboxRoot:  cfg.InboxPath,
		StatusPath: cfg.DiskAlertStatusPath,
		Now:        cfg.Now(),
	})
	if snap.DiskAlert.Error != "" {
		addErr("disk_alert: %s", snap.DiskAlert.Error)
	}

	// supply：只读消费 schema v9 水位（等价于 keeper 自动调用 db supply）。
	// DB/表缺失是 no_data，不当作 error；真正读取失败才进 errors。
	nowMS := cfg.Now().UnixMilli()
	snap.Supply = collectSupply(cfg.BridgeDBPath, nowMS)
	if snap.Supply.Status == supplyread.StatusError && snap.Supply.Error != "" {
		addErr("supply: %s", snap.Supply.Error)
	}
	// A stale watermark with no open stale alert is the silent failure this
	// snapshot exists to surface. The alert is the writer's job; the keeper
	// independently reports when it is missing.
	if snap.Supply.Status == supplyread.StatusStale && snap.Supply.AgeS != nil &&
		*snap.Supply.AgeS*1000 > bridgedb.DefaultSupplyPolicy().SampleMaxGapMS &&
		!hasSupplyAlert(snap.Supply.OpenAlerts, bridgedb.SupplyRuleWatermarkStale+":supply") {
		addErr("supply: watermark stale age=%s and no open %s alert",
			time.Duration(*snap.Supply.AgeS)*time.Second, bridgedb.SupplyRuleWatermarkStale)
	}

	// relay_agents: same passive read; stale rows are UNKNOWN (no counts).
	ra, raErr := supplyread.ReadRelayAgents(context.Background(), cfg.BridgeDBPath, nowMS, supplyread.DefaultRelayMaxAgeMS)
	if raErr != nil {
		ra = supplyread.RelayAgentsSummary{Status: supplyread.StatusError}
		addErr("relay_agents: %v", raErr)
	}
	snap.RelayAgents = ra

	// dash_snapshots: passive freshness view; stale/missing => UNKNOWN.
	ds, dsErr := supplyread.ReadDashSnapshots(context.Background(), cfg.BridgeDBPath, nowMS, supplyread.DefaultDashSnapshotMaxAgeMS)
	if dsErr != nil {
		ds = supplyread.DashSnapshotsSummary{Status: supplyread.StatusError}
		addErr("dash_snapshots: %v", dsErr)
	}
	snap.DashSnapshots = ds

	// spawn_canary: same unified lanes truth as dash/lane-ledger. Opt-in because
	// opening a WAL DB read-only still touches its shared-memory index; the
	// passive snapshot default must not write to the observed state tree.
	if cfg.SpawnCanaryEnabled {
		sc, scErr := lanelledger.ReadSpawnCanary(context.Background(), cfg.BridgeDBPath, lanelledger.SpawnCanaryOptions{
			SinceMS: cfg.SpawnCanarySinceMS, Window: cfg.SpawnCanaryWindow,
		})
		if scErr != nil {
			sc = lanelledger.UnknownSpawnCanary(scErr.Error(), lanelledger.SpawnCanaryOptions{
				SinceMS: cfg.SpawnCanarySinceMS, Window: cfg.SpawnCanaryWindow,
			})
			addErr("spawn_canary: %v", scErr)
		}
		snap.SpawnCanary = &sc
	}

	snap.Rev = revOf(snap)
	return snap
}

// Marshal 编码快照，并施加输出大小上限。
func Marshal(snap Snapshot) ([]byte, error) {
	b, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxOutputBytes {
		return nil, fmt.Errorf("snapshot output %d bytes exceeds cap %d", len(b), MaxOutputBytes)
	}
	return b, nil
}

// memAvailableMB 解析 meminfo 文本里的 MemAvailable（kB -> MiB）。
func memAvailableMB(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, fmt.Errorf("%s: malformed MemAvailable line", path)
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb < 0 {
			return 0, fmt.Errorf("%s: invalid MemAvailable value %q", path, fields[1])
		}
		return kb / 1024, nil
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("%s: %v", path, err)
	}
	return 0, fmt.Errorf("%s: MemAvailable not found", path)
}

func defaultLockPaths(stateDir string) map[string]string {
	return map[string]string{
		"dispatch":     filepath.Join(stateDir, "dispatches.jsonl.lock"),
		"tasks":        filepath.Join(stateDir, "tasks.jsonl.lock"),
		"exec_queue":   filepath.Join(stateDir, "exec-queue.json.lock"),
		"lane_queue":   filepath.Join(stateDir, "lane-queue.db.serve.lock"),
		"sessions":     filepath.Join(stateDir, "sessions.jsonl.lock"),
		"leases":       filepath.Join(stateDir, "leases.json.lock"),
		"affinity":     filepath.Join(stateDir, "affinity.json.lock"),
		"colab_health": filepath.Join(stateDir, "colab-health.json.lock"),
		"reap_state":   filepath.Join(stateDir, "reap-state.json.lock"),
	}
}

func probeLock(path string) LockInfo {
	info := LockInfo{Path: path}
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return info
		}
		info.Error = err.Error()
		return info
	}
	info.Exists = true
	if st.IsDir() {
		info.Error = "lock path is a directory"
		return info
	}
	f, err := os.Open(path)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	defer f.Close()
	ok, err := fslock.TryLock(f, false)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	if ok {
		_ = fslock.Unlock(f)
		return info
	}
	// 共享锁拿不到：已有其他句柄持有排他锁。
	info.Held = true
	return info
}

func collectTranscripts(root string) (Transcripts, []string) {
	out := Transcripts{Path: root}
	var errs []string
	addErr := func(format string, args ...any) {
		if len(errs) >= maxErrors {
			return
		}
		s := fmt.Sprintf(format, args...)
		if len(s) > maxErrLen {
			s = s[:maxErrLen] + "..."
		}
		errs = append(errs, s)
	}
	st, err := os.Stat(root)
	if err != nil {
		addErr("%v", err)
		return out, errs
	}
	if !st.IsDir() {
		if st.Mode().IsRegular() {
			out.Bytes = st.Size()
			out.Mtime = st.ModTime().Unix()
			out.Files = 1
		} else {
			addErr("%s is not a regular file or directory", root)
		}
		return out, errs
	}
	capped := false
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			addErr("%s: %v", path, err)
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			addErr("%s: %v", path, ierr)
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if out.Files >= maxTranscriptFiles {
			capped = true
			return fs.SkipAll
		}
		out.Files++
		out.Bytes += info.Size()
		if m := info.ModTime().Unix(); m > out.Mtime {
			out.Mtime = m
		}
		return nil
	})
	if walkErr != nil {
		addErr("%s: %v", root, walkErr)
	}
	if capped {
		addErr("file count exceeds cap %d; totals truncated", maxTranscriptFiles)
	}
	return out, errs
}

// eventNameRe 与 deploy/lane_inbox.py 的事件文件名规则一致。
var eventNameRe = regexp.MustCompile(`^(\d+)-[a-z]+-\d{8}T\d{6}Z\.json$`)

func collectInbox(root string) (Inbox, []string) {
	out := Inbox{Path: root}
	var errs []string
	addErr := func(format string, args ...any) {
		if len(errs) >= maxErrors {
			return
		}
		s := fmt.Sprintf(format, args...)
		if len(s) > maxErrLen {
			s = s[:maxErrLen] + "..."
		}
		errs = append(errs, s)
	}
	st, err := os.Stat(root)
	if err != nil {
		addErr("%v", err)
		return out, errs
	}
	if !st.IsDir() {
		addErr("%s is not a directory", root)
		return out, errs
	}
	lanes, err := os.ReadDir(root)
	if err != nil {
		addErr("%v", err)
		return out, errs
	}
	malformed := 0
	for _, lane := range lanes {
		if !lane.IsDir() {
			continue
		}
		out.Lanes++
		lanePath := filepath.Join(root, lane.Name())
		events, err := os.ReadDir(lanePath)
		if err != nil {
			addErr("%s: %v", lanePath, err)
			continue
		}
		for _, ev := range events {
			if ev.IsDir() {
				continue
			}
			name := ev.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			m := eventNameRe.FindStringSubmatch(name)
			if m == nil {
				if strings.HasSuffix(name, ".json") {
					malformed++
				}
				continue
			}
			seq, err := strconv.Atoi(m[1])
			if err != nil {
				malformed++
				continue
			}
			out.Files++
			if seq > out.MaxSeq {
				out.MaxSeq = seq
			}
		}
	}
	if malformed > 0 {
		addErr("%d malformed event filename(s)", malformed)
	}
	return out, errs
}

// revOf 对规范化内容做稳定摘要：排除时间戳与 rev 本身，字段顺序由结构体
// 与 encoding/json 的 map 排序保证一致，因此只有内容变化时 rev 才变化。
func hasSupplyAlert(alerts []supplyread.Alert, dedupe string) bool {
	for _, a := range alerts {
		if a.DedupeKey == dedupe {
			return true
		}
	}
	return false
}

func collectSupply(dbPath string, nowMS int64) Supply {
	// All pools present in the v9 ledger are surfaced; only the core pools
	// (colab/kaggle/resident) gate the aggregate freshness status.
	allPools := []string{
		supplyread.PoolColab,
		supplyread.PoolKaggle,
		supplyread.PoolModelScope,
		supplyread.PoolResident,
	}
	out := Supply{
		Status:     supplyread.StatusNoData,
		Pools:      make([]supplyread.PoolView, 0, len(allPools)),
		OpenAlerts: []supplyread.Alert{},
	}
	summary, err := supplyread.Read(context.Background(), dbPath, nowMS)
	if err != nil {
		out.Status = supplyread.StatusError
		out.Error = err.Error()
		for _, pool := range allPools {
			out.Pools = append(out.Pools, supplyread.PoolView{Pool: pool, Status: supplyread.StatusError})
		}
		return out
	}
	var required []supplyread.PoolView
	for _, pool := range allPools {
		v := summary.View(pool, nowMS, supplyread.DefaultRelayMaxAgeMS)
		out.Pools = append(out.Pools, v)
		if pool != supplyread.PoolModelScope {
			required = append(required, v)
		}
		if v.AgeS != nil && (out.AgeS == nil || *v.AgeS > *out.AgeS) {
			age := *v.AgeS
			out.AgeS = &age
		}
	}
	out.Status = supplyread.AggregateStatus(required, nil)
	if summary.Available {
		at := summary.ObservedAtMS
		out.ObservedAtMS = &at
	}
	if len(summary.OpenAlerts) > 0 {
		out.OpenAlerts = append(out.OpenAlerts, summary.OpenAlerts...)
	}
	return out
}

func revOf(s Snapshot) string {
	core := s
	core.TS = 0
	core.Rev = ""
	b, err := json.Marshal(core)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
