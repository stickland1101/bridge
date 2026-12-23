package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/stickland1101/bridge/internal/keepersnap"
	"github.com/stickland1101/bridge/internal/lanelledger"
)

// cmdSnapshot 输出 keeper 每轮消费的只读复合快照。
//
// 一次调用只做本地 stat/解析：不 watch、不发网络请求、不读写独立缓存；
// 单个来源缺失只写进 errors，不改变退出码。默认输出 JSON，兼容
// `bridge snapshot -json`。
func cmdSnapshot(args []string) {
	def := keepersnap.DefaultConfig()
	fs := flag.NewFlagSet("snapshot", flag.ExitOnError)
	jsonOut := fs.Bool("json", true, "输出 JSON（默认）")
	diskPath := fs.String("disk-path", def.DiskPath, "磁盘可用空间采样路径")
	meminfo := fs.String("meminfo", def.MeminfoPath, "meminfo 文件路径")
	stateDir := fs.String("state-dir", def.StateDir, "锁文件所在状态目录（默认 BRIDGE_STATE_DIR 或 ~/.local/state/bridge）")
	transcripts := fs.String("transcripts", def.TranscriptsPath, "转录目录（默认 CODEG_ACP_TRANSCRIPTS 或 ~/.local/share/codeg/acp-transcripts）")
	inbox := fs.String("inbox", "", "lane inbox 目录（默认 <state-dir>/lane-inbox）")
	diskAlertStatus := fs.String("disk-alert-status", "", "磁盘告警 writer 状态文件（回退通道；默认 <state-dir>/disk-watermark-governor.json）")
	bridgeDB := fs.String("bridge-db", def.BridgeDBPath, "统一 DB 路径（只读读取 schema v9 pool_watermark；缺失=no_data 不是错误）")
	spawnCanary := fs.Bool("spawn-canary", false, "打开 unified DB 计算 spawn canary 计数（默认关，保持被动快照零写）")
	spawnCanarySince := fs.String("spawn-canary-since", "", "spawn canary 窗口起点（RFC3339 或 Unix ms；空=全历史）")
	spawnCanaryWindow := fs.Int("spawn-canary-window", lanelledger.DefaultSpawnCanaryWindow, "spawn canary 连续成功窗口")
	out := fs.String("out", "", "写入文件（0600，原子替换；空=stdout）")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "bridge snapshot: 不接受位置参数: %v\n", fs.Args())
		os.Exit(2)
	}

	cfg := def
	cfg.DiskPath = *diskPath
	cfg.MeminfoPath = *meminfo
	cfg.StateDir = *stateDir
	cfg.TranscriptsPath = *transcripts
	cfg.BridgeDBPath = *bridgeDB
	sinceMS, err := parseSinceMS(*spawnCanarySince)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge snapshot: %v\n", err)
		os.Exit(2)
	}
	cfg.SpawnCanaryEnabled = *spawnCanary
	cfg.SpawnCanarySinceMS = sinceMS
	cfg.SpawnCanaryWindow = *spawnCanaryWindow
	if *inbox != "" {
		cfg.InboxPath = *inbox
	} else {
		cfg.InboxPath = filepath.Join(*stateDir, "lane-inbox")
	}
	if *diskAlertStatus != "" {
		cfg.DiskAlertStatusPath = *diskAlertStatus
	} else {
		cfg.DiskAlertStatusPath = filepath.Join(*stateDir, "disk-watermark-governor.json")
	}

	snap := keepersnap.Collect(cfg)
	if !*jsonOut {
		printSnapshotText(snap)
		return
	}
	b, err := keepersnap.Marshal(snap)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge snapshot: 编码失败: %v\n", err)
		os.Exit(1)
	}
	if *out != "" {
		if err := writeSnapshotFile(*out, b); err != nil {
			fmt.Fprintf(os.Stderr, "bridge snapshot: 写入 %s 失败: %v\n", *out, err)
			os.Exit(1)
		}
		return
	}
	if _, err := os.Stdout.Write(append(b, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "bridge snapshot: 输出失败: %v\n", err)
		os.Exit(1)
	}
}

func writeSnapshotFile(path string, data []byte) error {
	if len(data) > keepersnap.MaxOutputBytes {
		return fmt.Errorf("output %d bytes exceeds cap %d", len(data), keepersnap.MaxOutputBytes)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".keeper-snapshot-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Chmod(path, 0o600)
}

func optPtr[T any](p *T) string {
	if p == nil {
		return "unknown"
	}
	return fmt.Sprint(*p)
}

func printSnapshotText(snap keepersnap.Snapshot) {
	held := 0
	for _, l := range snap.Locks {
		if l.Held {
			held++
		}
	}
	fmt.Printf("df_free_gb: %.2f\n", snap.DFFreeGB)
	fmt.Printf("mem_available_mb: %d\n", snap.MemAvailableMB)
	fmt.Printf("locks_held: %d\n", held)
	fmt.Printf("transcripts_bytes: %d\n", snap.Transcripts.Bytes)
	fmt.Printf("transcripts_mtime: %d\n", snap.Transcripts.Mtime)
	fmt.Printf("inbox_max_seq: %d\n", snap.Inbox.MaxSeq)
	if sc := snap.SpawnCanary; sc != nil {
		fmt.Printf("spawn_canary: verdict=%s pass=%v streak=%d/%d remaining=%d pending=%d source=%s\n",
			sc.Verdict, sc.Pass, sc.Streak, sc.Window, sc.Remaining, sc.Pending, sc.Source)
	} else {
		fmt.Println("spawn_canary: disabled")
	}
	fmt.Printf("disk_alert: state=%s freshness=%s age_s=%s free_gib=%s unacked=%s source=%s fallback=%v\n",
		snap.DiskAlert.State, snap.DiskAlert.Freshness,
		optPtr(snap.DiskAlert.AgeS), optPtr(snap.DiskAlert.FreeGiB), optPtr(snap.DiskAlert.Unacked),
		snap.DiskAlert.Source, snap.DiskAlert.Fallback)
	if snap.DiskAlert.Marker != "" {
		fmt.Printf("disk_alert_marker: %s\n", snap.DiskAlert.Marker)
	}
	fmt.Printf("supply_status: %s\n", snap.Supply.Status)
	for _, p := range snap.Supply.Pools {
		agents := "-"
		if p.RelayAgents != nil {
			agents = fmt.Sprintf("%d", *p.RelayAgents)
		}
		fmt.Printf("supply[%s]: status=%s relay_agents=%s\n", p.Pool, p.Status, agents)
	}
	fmt.Printf("supply_open_alerts: %d\n", len(snap.Supply.OpenAlerts))
	fmt.Printf("dash_snapshots_status: %s\n", snap.DashSnapshots.Status)
	if snap.DashSnapshots.Latest != nil {
		fmt.Printf("dash_snapshots_latest: snapshot_id=%s rev=%s collected_at=%d\n",
			snap.DashSnapshots.Latest.SnapshotID, snap.DashSnapshots.Latest.Rev, snap.DashSnapshots.Latest.CollectedAtMS)
	}
	fmt.Printf("errors: %d\n", len(snap.Errors))
	for _, e := range snap.Errors {
		fmt.Printf("  - %s\n", e)
	}
}
