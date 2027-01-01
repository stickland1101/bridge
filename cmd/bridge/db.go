package main

// Phase-1 unified-DB operations: health, migrate, and explicit import from the
// legacy lane-queue SQLite / relay-status JSON. All imports are opt-in; the
// legacy files remain authoritative and are only read here.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/credevents"
	"github.com/stickland1101/bridge/internal/dashcollect"
	"github.com/stickland1101/bridge/internal/execmodel"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/providerstatus"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/sched"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/stateowner"
)

func cmdDB(args []string) {
	fs := flag.NewFlagSet("db", flag.ExitOnError)
	dbPath := fs.String("db", bridgedb.DefaultPath(), "统一 DB 文件")
	socket := fs.String("socket", os.Getenv(stateowner.SocketEnv), "serve: 专用 Unix socket（父目录须为同 UID 私有目录）")
	laneqPath := fs.String("laneq", lanequeue.DefaultPath(), "legacy lanequeue SQLite（只读）")
	backendsPath := fs.String("backends", defaultConfigPath(), "import-dash: legacy backends.json（只读）")
	leasesPath := fs.String("leases", "", "import-dash: legacy leases.json（只读；空=默认路径）")
	colabLeasePath := fs.String("colab-lease", "", "import-dash/collect-dash: legacy colab-lease.json（只读；空=默认路径）")
	kaggleLeasePath := fs.String("kaggle-lease", "", "import-dash/collect-dash: legacy kaggle-lease.json（只读；空=默认路径）")
	modelScopeLeasePath := fs.String("modelscope-lease", "", "import-dash/collect-dash: legacy modelscope-lease.json（只读；空=默认路径）")
	modelScopeAILeasePath := fs.String("modelscope-ai-lease", "", "import-dash/collect-dash: legacy modelscope 国际池租约（只读；空=不观测）")
	sessionsPath := fs.String("sessions", "", "import-dash/collect-dash: legacy session-events.jsonl（只读；空=默认路径）")
	collectInterval := fs.Duration("interval", 10*time.Second, "collect-dash: 采集间隔")
	collectOnce := fs.Bool("once", false, "collect-dash: 只采集一轮后退出")
	collectLockTimeout := fs.Duration("lock-timeout", envDuration("BRIDGE_DASH_COLLECT_LOCK_TIMEOUT", dashcollect.DefaultLockTimeout), "collect-dash: 写锁/owner 重试上限（<=0 快速失败；env BRIDGE_DASH_COLLECT_LOCK_TIMEOUT）")
	statusPath := fs.String("relay-status", relayctl.DefaultStatusPath(), "legacy relay-status.json（只读）")
	providerStatusDir := fs.String("provider-status-dir", "", "provider-status JSON 目录（只读；空=按 dash 默认目录发现）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	supplyMaxAge := fs.Duration("max-age", 0, "supply: 超过该年龄视为 stale 并 exit 1（0=只显示）")
	dryRun := fs.Bool("dry-run", false, "import/prune: 只统计，不写统一 DB")
	credLane := fs.String("lane", "", "cred-events/cred-denials/cred-traffic: lane 过滤")
	credRepo := fs.String("repo", "", "cred-events/cred-denials/cred-traffic: repo 过滤")
	credRef := fs.String("ref", "", "cred-events/cred-denials: ref 过滤")
	credDecision := fs.String("decision", "", "cred-events: allow|deny 过滤")
	credCode := fs.String("code", "", "cred-events: code 过滤")
	credEntry := fs.String("entry", "", "cred-events/cred-denials/cred-traffic: entry 过滤")
	credOp := fs.String("op", "", "cred-traffic: fetch|push 过滤")
	credSinceMS := fs.Int64("since-ms", 0, "cred-events/cred-denials/cred-traffic: 起始 epoch ms（0=不限/默认窗口见子命令）")
	credUntilMS := fs.Int64("until-ms", 0, "cred-events/cred-denials/cred-traffic: 结束 epoch ms（0=不限）")
	credLimit := fs.Int("limit", 0, "cred-events/cred-denials/cred-traffic: 行数/桶上限（默认 200/20，clamp 2000/100）")
	relayReconcile := fs.Bool("reconcile", false, "relay-bytes: 与 -relay-status 的当前值对账（不一致时 exit 1）")
	pruneMaxAgeDays := fs.Int64("max-age-days", 0, "prune-cred-events/prune-events: 最大保留天数（0=默认 90 天 cred / 30 天 info events）")
	pruneSevereAgeDays := fs.Int64("max-severe-age-days", 0, "prune-events: warn/error/critical 最大保留天数（0=默认 90 天）")
	pruneMaxRows := fs.Int64("max-rows", 0, "prune-cred-events/prune-events/prune-lane-events/prune-lane-inbox: 最大保留行数（0=默认 cred 1000000 / events 1000000 / lane_events 200000 / lane_inbox 200000）")
	// prune-telemetry-history 用独立 flag：共享的 -max-age-days/-max-rows
	// 把 0 定义为"用默认"，而 telemetry history 要求 0=不限，故用 -1 哨兵
	// 表示未指定（再看 env，最后默认 30 天 / 200000 行）。
	telHistMaxAgeDays := fs.Int64("telemetry-max-age-days", -1, "prune-telemetry-history: 最大保留天数（-1=env BRIDGE_TELEMETRY_HISTORY_MAX_AGE_DAYS 或默认 30；0=不限）")
	telHistMaxRows := fs.Int64("telemetry-max-rows", -1, "prune-telemetry-history: 最大保留行数（-1=env BRIDGE_TELEMETRY_HISTORY_MAX_ROWS 或默认 200000；0=不限）")
	telHistBatchSize := fs.Int64("batch-size", 0, "prune-telemetry-history: 每批删除行数（0=默认 5000；批间不持长事务）")
	walMode := fs.String("wal-mode", "TRUNCATE", "checkpoint-wal: PASSIVE|FULL|RESTART|TRUNCATE")
	relayAgentMaxAgeMin := fs.Int64("max-age-minutes", 0, "prune-relay-agents: 过期行保留分钟数（0=默认 5 分钟）")
	canaryFile := fs.String("file", "", "deploy-canary-record: 结果 JSON 文件（<=64KiB）")
	backupRevision := fs.String("revision", "", "backup: 版本/sha7 命名（空=环境 BRIDGE_BUILD_COMMIT/BRIDGE_REVISION/dev）")
	backupPolicy := fs.String("policy", "", "backup/prune-backups: policy manifest 覆盖路径（回滚用；空=embed 或 BRIDGE_DB_BACKUP_POLICY）")
	backupNoPrune := fs.Bool("no-prune", false, "backup: 写入后不触发清理")
	backupApply := fs.Bool("apply", false, "prune-backups: 真正删除（默认 dry-run）")

	// executor-heartbeat：执行端主动推送遥测的期 1 shadow 消费者。
	hbExecutors := fs.String("executors", "", "executor-heartbeat: 逗号分隔的执行端基地址（http(s):// 或 ws(s)://）")
	hbNames := fs.String("executor-names", "", "executor-heartbeat: 与 -executors 对齐的名字（可空=用帧内名字）")
	hbTokenEnv := fs.String("token-env", "BRIDGE_EXECUTOR_TOKEN", "executor-heartbeat: 读取执行端 token 的环境变量")
	hbTokenFile := fs.String("token-file", "", "executor-heartbeat: 读取执行端 token 的文件（优先于 -token-env）")
	hbInterval := fs.Duration("hb-interval", 15*time.Second, "executor-heartbeat: 推送间隔")
	hbJitter := fs.Int("hb-jitter", execmodel.DefaultJitterPct, "executor-heartbeat: 间隔抖动百分比")
	hbSuspect := fs.Duration("hb-suspect-after", 0, "executor-heartbeat: 丢帧判 SUSPECT 的阈值（0=2x 间隔）")
	hbStale := fs.Duration("hb-stale-after", 0, "executor-heartbeat: 判 stale/UNKNOWN 的阈值（0=3x 间隔）")
	hbRecover := fs.Duration("hb-recover-after", 0, "executor-heartbeat: 恢复 HEALTHY 所需的持续健康跨度（0=2x 间隔）")
	hbFrames := fs.Int("hb-frames", 0, "executor-heartbeat: 每个执行端收到 N 帧后退出（0=长驻）")
	hbDuration := fs.Duration("hb-duration", 0, "executor-heartbeat: 运行时长后退出（0=长驻）")

	flagArgs, rest := splitFlags(args, "json", "dry-run", "no-prune", "apply")
	fs.Parse(flagArgs)
	sub := "help"
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	switch sub {
	case "serve":
		if len(rest) != 0 {
			fmt.Fprintln(os.Stderr, "db serve 不接受位置参数")
			os.Exit(2)
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := stateowner.Serve(ctx, *socket, bridgedb.Options{Path: *dbPath, Version: Version})
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "db serve: %v\n", err)
			os.Exit(1)
		}
	case "health":
		dbHealth(*dbPath, *jsonOut)
	case "owner-five":
		if code := dbOwnerFive(*dbPath, *jsonOut); code != 0 {
			os.Exit(code)
		}
	case "gate-run-record":
		if code := dbGateRunRecord(*dbPath, rest, *jsonOut); code != 0 {
			os.Exit(code)
		}
		rest = nil
	case "supply":
		dbSupply(*dbPath, *jsonOut, *supplyMaxAge)
	case "sched-telemetry":
		dbSchedTelemetry(*dbPath, *jsonOut)
	case "migrate":
		dbMigrate(*dbPath, *jsonOut)
	case "backup":
		dbBackup(*dbPath, *backupRevision, *backupPolicy, *backupNoPrune, *dryRun, *jsonOut)
	case "prune-backups":
		dbPruneBackups(*dbPath, *backupPolicy, *backupApply, *dryRun, *jsonOut)
	case "import-laneq":
		dbImportLaneq(*dbPath, *laneqPath, *jsonOut, *dryRun)
	case "import-relay":
		dbImportRelay(*dbPath, *statusPath, *jsonOut, *dryRun)
	case "import-provider-status":
		dbImportProviderStatus(*dbPath, *providerStatusDir, *jsonOut, *dryRun)
	case "import-dash":
		lp := *leasesPath
		if lp == "" {
			lp = sched.DefaultLeasesPath()
		}
		sp := *sessionsPath
		if sp == "" {
			sp = sessionlog.DefaultPath()
		}
		cp := *colabLeasePath
		if cp == "" {
			cp = sched.DefaultColabLeasePath()
		}
		kp := *kaggleLeasePath
		if kp == "" {
			kp = sched.DefaultKaggleLeasePath()
		}
		mp := *modelScopeLeasePath
		if mp == "" {
			mp = sched.DefaultModelScopeLeasePath()
		}
		mapi := *modelScopeAILeasePath
		dbImportDash(dashImportOptions{
			dbPath: *dbPath, backendsPath: *backendsPath, leasesPath: lp,
			colabLease: cp, kaggleLease: kp, modelScopeLease: mp, modelScopeAILease: mapi,
			sessionsPath: sp, laneqPath: *laneqPath,
			jsonOut: *jsonOut, dryRun: *dryRun,
		})
	case "collect-dash":
		lp := *leasesPath
		if lp == "" {
			lp = sched.DefaultLeasesPath()
		}
		cp := *colabLeasePath
		if cp == "" {
			cp = sched.DefaultColabLeasePath()
		}
		kp := *kaggleLeasePath
		if kp == "" {
			kp = sched.DefaultKaggleLeasePath()
		}
		mp := *modelScopeLeasePath
		if mp == "" {
			mp = sched.DefaultModelScopeLeasePath()
		}
		mapi := *modelScopeAILeasePath
		sp := *sessionsPath
		if sp == "" {
			sp = sessionlog.DefaultPath()
		}
		dbCollectDash(dashCollectCLIOptions{
			dbPath: *dbPath, socket: *socket, backendsPath: *backendsPath, leasesPath: lp,
			colabLease: cp, kaggleLease: kp, modelScopeLease: mp, modelScopeAILease: mapi,
			sessionsPath: sp, relayStatusPath: *statusPath, interval: *collectInterval, once: *collectOnce,
			jsonOut: *jsonOut, lockTimeout: *collectLockTimeout,
		})
	case "cred-events":
		dbCredEvents(*dbPath, *credLane, *credRepo, *credRef, *credDecision, *credCode, *credEntry, *credSinceMS, *credUntilMS, *credLimit, *jsonOut)
	case "cred-denials":
		dbCredDenials(*dbPath, *credLane, *credRepo, *credRef, *credEntry, *credSinceMS, *credUntilMS, *credLimit, *jsonOut)
	case "cred-traffic":
		dbCredTraffic(*dbPath, *credLane, *credRepo, *credEntry, *credOp, *credSinceMS, *credUntilMS, *credLimit, *jsonOut)
	case "relay-bytes":
		if code := dbRelayBytes(*dbPath, *statusPath, *credSinceMS, *relayReconcile, *jsonOut); code != 0 {
			os.Exit(code)
		}
	case "prune-cred-events":
		dbPruneCredEvents(*dbPath, *pruneMaxAgeDays, *pruneMaxRows, *dryRun, *jsonOut)
	case "prune-events":
		dbPruneEvents(*dbPath, *pruneMaxAgeDays, *pruneSevereAgeDays, *pruneMaxRows, *dryRun, *jsonOut)
	case "prune-lane-events":
		dbPruneLaneEvents(*dbPath, *pruneMaxAgeDays, *pruneMaxRows, *dryRun, *jsonOut)
	case "prune-lane-inbox":
		dbPruneLaneInbox(*dbPath, *pruneMaxAgeDays, *pruneMaxRows, *dryRun, *jsonOut)
	case "prune-telemetry-history":
		dbPruneTelemetryHistory(*dbPath, *telHistMaxAgeDays, *telHistMaxRows, *telHistBatchSize, *dryRun, *jsonOut)
	case "checkpoint-wal":
		dbCheckpointWAL(*dbPath, *walMode, *dryRun, *jsonOut)
	case "prune-relay-agents":
		dbPruneRelayAgents(*dbPath, *relayAgentMaxAgeMin, *dryRun, *jsonOut)
	case "deploy-canary-record":
		dbDeployCanaryRecord(*socket, *dbPath, *canaryFile, *jsonOut)
	case "executor-heartbeat":
		code := runExecutorHeartbeat(heartbeatIngestOptions{
			dbPath:     *dbPath,
			executors:  splitCSV(*hbExecutors),
			names:      splitCSV(*hbNames),
			token:      executorToken(*hbTokenEnv, *hbTokenFile),
			frameLimit: *hbFrames,
			duration:   *hbDuration,
			cfg: execmodel.Config{
				IntervalMS:     hbInterval.Milliseconds(),
				JitterPct:      *hbJitter,
				SuspectAfterMS: hbSuspect.Milliseconds(),
				StaleAfterMS:   hbStale.Milliseconds(),
				RecoverAfterMS: hbRecover.Milliseconds(),
			},
		})
		if code != 0 {
			os.Exit(code)
		}
	case "executor-heartbeat-list":
		if code := listExecutorHeartbeats(*dbPath, *jsonOut); code != 0 {
			os.Exit(code)
		}
	case "deploy-canary-list":
		dbDeployCanaryList(*socket, *dbPath, *credLimit, *jsonOut)
	case "help", "-h", "--help":
		dbUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "未知 db 子命令 %q\n", sub)
		dbUsage(os.Stderr)
		os.Exit(2)
	}
	if len(rest) > 0 && sub != "health" && sub != "migrate" && sub != "backup" && sub != "prune-backups" && sub != "import-laneq" && sub != "import-relay" && sub != "import-provider-status" && sub != "import-dash" && sub != "collect-dash" && sub != "supply" && sub != "sched-telemetry" && sub != "cred-events" && sub != "cred-denials" && sub != "cred-traffic" && sub != "relay-bytes" && sub != "prune-cred-events" && sub != "prune-events" && sub != "prune-relay-agents" && sub != "prune-lane-events" && sub != "prune-lane-inbox" && sub != "prune-telemetry-history" && sub != "checkpoint-wal" && sub != "deploy-canary-record" && sub != "deploy-canary-list" && sub != "owner-five" && sub != "gate-run-record" {
		fmt.Fprintf(os.Stderr, "db %s 不接受位置参数: %s\n", sub, strings.Join(rest, " "))
		os.Exit(2)
	}
}

func dbUsage(w io.Writer) {
	fmt.Fprint(w, `用法: bridge db <serve|health|migrate|backup|prune-backups|import-laneq|import-relay|import-provider-status|import-dash|collect-dash|supply|sched-telemetry|cred-events|cred-denials|cred-traffic|relay-bytes|prune-cred-events|prune-events|prune-relay-agents|prune-lane-events|prune-lane-inbox|prune-telemetry-history|checkpoint-wal|deploy-canary-record|deploy-canary-list|executor-heartbeat|executor-heartbeat-list|owner-five|gate-run-record> [flags]

serve                  [-db PATH] -socket PATH      前台运行单写者；v1 只接收 relay 状态镜像
health                 [-db PATH] [-json]           SQLite 只读检查；不创建主 DB、不迁移
migrate                [-db PATH] [-json]           创建/升级统一 DB（显式命令）
backup                 [-db PATH] [-revision SHA7] [-policy FILE] [-no-prune] [-dry-run] [-json]
                       在 DB 旁写 bridge.db.bak-pre<sha7>-<YYYYMMDD>，校验后同路径触发清理（最新备份永不删）
prune-backups          [-db PATH] [-policy FILE] [-apply] [-dry-run] [-json]
                       默认 dry-run 列出可清理旧备份；-apply 才真正删除（先校验最新备份 integrity_check）
import-laneq           [-db PATH] [-laneq PATH] [-dry-run] [-json]
                       从 legacy lanequeue 导入票据与事件元数据；不导入 prompt 正文/事件 detail
import-relay           [-db PATH] [-relay-status PATH] [-dry-run] [-json]
                       从 relay-status.json 导入 group 当前状态（JSON 仍是权威）
import-provider-status [-db PATH] [-provider-status-dir DIR] [-dry-run] [-json]
                       从 provider-status JSON 目录回填当前状态/历史/事件（JSON 仍是权威）
import-dash            [-db PATH] [-backends PATH] [-leases PATH] [-colab-lease PATH]
                       [-kaggle-lease PATH] [-modelscope-lease PATH] [-modelscope-ai-lease PATH]
                       [-sessions PATH] [-laneq PATH] [-dry-run] [-json]
                       从 dash legacy JSON/JSONL/lanequeue 回填 components/leases/sessions/events/lane_queue 快照与观测水位（缺失文件跳过，不伪造已观测空集）
collect-dash           [-db PATH] [-socket PATH] [-backends PATH] [-leases PATH] [-colab-lease PATH]
                       [-kaggle-lease PATH] [-modelscope-lease PATH] [-modelscope-ai-lease PATH] [-sessions PATH]
                       [-relay-status PATH] [-interval 10s] [-once] [-json]
                       常驻/单轮采集 components/leases/sessions/events 入统一 DB（配置 socket 时经 owner 单写者；缺失文件=空态不报错，不伪造已观测空集）
supply                 [-db PATH] [-json]   一行: 各池 relay agents + 未关告警（读取 schema v9 水位表）
sched-telemetry        [-db PATH] [-json]   只读调度期0埋点: 租约生死/删失 + 补齐端到端耗时（缺失 DB=空态，不建库）
cred-events            [-db PATH] [-lane X] [-repo X] [-ref X] [-decision allow|deny] [-code X] [-entry X]
                       [-since-ms N] [-until-ms N] [-limit N] [-json]
                       只读查询 cred_events（缺失 DB=空态，不建库）
cred-denials           [-db PATH] [-lane X] [-repo X] [-ref X] [-entry X] [-since-ms N] [-until-ms N] [-limit N] [-json]
                       只读拒绝分布聚合 by code/reason/entry/lane/repo/ref（缺失 DB=空态）
cred-traffic           [-db PATH] [-lane X] [-repo X] [-entry X] [-op fetch|push] [-since-ms N] [-until-ms N] [-limit N] [-json]
                       只读 git fetch/push 字节聚合 by repo/lane（traffic.git 行；缺失 DB=空态）
relay-bytes            [-db PATH] [-relay-status PATH] [-since-ms N] [-reconcile] [-json]
                       只读 per-pool/per-face relay wire 字节（metrics_samples 当前行）；-reconcile 与状态文件对账，UNKNOWN/缺失不判 PASS
prune-cred-events      [-db PATH] [-max-age-days N] [-max-rows N] [-dry-run] [-json]
                       双限保留清理：先删超龄（默认 90 天），再删超行数最旧行（默认 1000000 行）
prune-events           [-db PATH] [-max-age-days N] [-max-severe-age-days N] [-max-rows N] [-dry-run] [-json]
                       通用 events 双限清理：debug/info 默认 30 天、warn/error/critical 默认 90 天，再删超行数最旧行
prune-lane-events      [-db PATH] [-max-age-days N] [-max-rows N] [-dry-run] [-json]
prune-lane-inbox       [-db PATH] [-max-age-days N] [-max-rows N] [-dry-run] [-json]
                       清理 lane_events 增长（默认保留 30 天 / 最新 200000 行；dry-run 只读 passive 不写）
prune-telemetry-history [-db PATH] [-telemetry-max-age-days N] [-telemetry-max-rows N] [-batch-size N] [-dry-run] [-json]
                       清理 executor_telemetry_history 增长（默认保留 30 天 / 最新 200000 行，0=不限，env BRIDGE_TELEMETRY_HISTORY_MAX_AGE_DAYS/_MAX_ROWS 可配；只删 history，current 不动；dry-run 只报清单不删）
checkpoint-wal         [-db PATH] [-wal-mode TRUNCATE] [-dry-run] [-json]
                       对 bridge.db WAL 显式 checkpoint（TRUNCATE 回收 WAL 文件；dry-run 只报大小零写入）
prune-relay-agents     [-db PATH] [-max-age-minutes N] [-dry-run] [-json]
                       relay_agents 显式过期清理：按 last_seen_at 删除超龄行（默认 5 分钟），缺失 DB=空态不建库
deploy-canary-record   [-socket PATH] [-db PATH] -file PATH [-json]
                       经 state-owner socket（未配置时 fslock 直接写）记录部署 canary：四项判定/回滚/告警
owner-five             [-db PATH] [-json]           Owner五表探针: changes/trains/train_changes/gate_runs/pipeline_events 计数+新鲜度判 owner_five_ok
gate-run-record        [-db PATH] -run-id ID -parent SHA -head SHA -tree HASH -verdict GREEN|RED|UNKNOWN [-repo bridge] [-train-id ID] [-runner trunk-gate] [-json]
                       组合门运行落 gate_runs 不可变证据行
deploy-canary-list     [-socket PATH] [-db PATH] [-limit N] [-json]
                       查询部署 canary 结果（默认最新 20，最多 200）

默认 DB: `+bridgedb.DefaultPath()+`
phase 1 默认全部关闭：组件只在 BRIDGE_DB_ENABLE/BRIDGE_DB_DUAL_WRITE/BRIDGE_DB
显式开启时双写；读取还需 BRIDGE_DB_READ 列出域。任何失败都回退 legacy。
`)
}

func dbHealth(path string, jsonOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: path, Role: "db-cli", ReadOnly: true, NoRegister: true,
	})
	if err != nil {
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": false, "path": path, "error": err.Error()})
		} else {
			fmt.Fprintf(os.Stderr, "bridge db health: %v\n", err)
		}
		os.Exit(1)
	}
	defer store.Close()
	h := store.Health(ctx)
	if h.Status == "ok" {
		if pr, perr := bridgedb.PruneBackups(ctx, bridgedb.PruneOptions{DBPath: path, LockTimeout: 5 * time.Second}); perr != nil {
			fmt.Fprintf(os.Stderr, "bridge db migrate: backup retention failed (%s): %v\n", pr.FailureClass, perr)
		} else if pr.Deleted > 0 && !jsonOut {
			fmt.Printf("backup_retention: status=%s deleted=%d deleted_bytes=%d kept=%d\n", pr.Status, pr.Deleted, pr.DeletedBytes, pr.Kept)
		}
	}
	stats := map[string]any{}
	if h.Status == "ok" {
		if ls, err := store.LaneQueueStats(ctx); err == nil {
			stats["lane_queue"] = ls
		}
		if rg, err := store.ListRelayGroups(ctx); err == nil {
			stats["relay_groups"] = len(rg)
		}
		if ps, err := store.ListProviderStatus(ctx, ""); err == nil {
			stats["provider_status"] = len(ps)
		}
	}
	ok := h.Status == "ok"
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": ok, "health": h, "stats": stats})
	} else {
		fmt.Printf("db: %s\nstatus: %s\nschema: %d (binary %d)\nrole: %s\n",
			h.Path, h.Status, h.SchemaVersion, h.BinarySchemaVersion, h.Role)
		if h.DegradedReason != "" {
			fmt.Printf("degraded: %s\n", h.DegradedReason)
		}
		if lq, ok := stats["lane_queue"].(bridgedb.LaneQueueStats); ok {
			fmt.Printf("lane_queue: total=%d queued=%d granted=%d dispatched=%d depth=%d\n",
				lq.Total, lq.Queued, lq.Granted, lq.Dispatched, lq.Depth)
		}
		if n, ok := stats["relay_groups"].(int); ok {
			fmt.Printf("relay_groups: %d\n", n)
		}
		if n, ok := stats["provider_status"].(int); ok {
			fmt.Printf("provider_status: %d backend rows\n", n)
		}
	}
	if !ok {
		os.Exit(1)
	}
}

func dbMigrate(path string, jsonOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, Role: "db-cli"})
	if err != nil {
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": false, "path": path, "error": err.Error()})
		} else {
			fmt.Fprintf(os.Stderr, "bridge db migrate: %v\n", err)
		}
		os.Exit(1)
	}
	defer store.Close()
	h := store.Health(ctx)
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": h.Status == "ok", "health": h})
	} else {
		fmt.Printf("migrated: %s\nschema: %d (binary %d)\nstatus: %s\n",
			h.Path, h.SchemaVersion, h.BinarySchemaVersion, h.Status)
		if h.DegradedReason != "" {
			fmt.Printf("degraded: %s\n", h.DegradedReason)
		}
	}
	if h.Status != "ok" {
		os.Exit(1)
	}
}

func dbBackup(dbPath, revision, policyPath string, noPrune, pruneDryRun, jsonOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := bridgedb.CreateBackup(ctx, bridgedb.BackupOptions{
		DBPath: dbPath, Revision: revision, PolicyPath: policyPath,
		DisablePrune: noPrune, PruneDryRun: pruneDryRun,
	})
	if err != nil {
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": false, "error": err.Error(), "backup": res, "failure_class": bridgedb.ClassifyBackupFailure(err)})
		} else {
			fmt.Fprintf(os.Stderr, "bridge db backup: %v\n", err)
		}
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "backup": res, "retention": res.Retention})
		return
	}
	fmt.Printf("backup: %s\nsize: %d\nsha256: %s\nrevision: %s\nretention: status=%s mode=%s candidates=%d kept=%d deleted=%d deleted_bytes=%d newest_verified=%t\n",
		res.Path, res.Size, res.SHA256, res.Revision, res.Retention.Status, res.Retention.Mode,
		res.Retention.Candidates, res.Retention.Kept, res.Retention.Deleted, res.Retention.DeletedBytes, res.Retention.NewestVerified)
}

func dbPruneBackups(dbPath, policyPath string, apply, dryRun, jsonOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	modeDryRun := dryRun || !apply
	res, err := bridgedb.PruneBackups(ctx, bridgedb.PruneOptions{
		DBPath: dbPath, PolicyPath: policyPath, DryRun: modeDryRun,
	})
	if err != nil {
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": false, "error": err.Error(), "failure_class": bridgedb.ClassifyBackupFailure(err), "retention": res})
		} else {
			fmt.Fprintf(os.Stderr, "bridge db prune-backups: %v\n", err)
		}
		os.Exit(1)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "retention": res})
		return
	}
	fmt.Printf("db: %s mode=%s status=%s candidates=%d kept=%d would_delete=%d deleted=%d deleted_bytes=%d newest_verified=%t\n",
		res.DBPath, res.Mode, res.Status, res.Candidates, res.Kept, res.WouldDelete, res.Deleted, res.DeletedBytes, res.NewestVerified)
	if len(res.DeletedPaths) > 0 {
		for _, p := range res.DeletedPaths {
			fmt.Printf("deleted: %s\n", p)
		}
	}
}

func dbImportLaneq(dbPath, laneqPath string, jsonOut, dryRun bool) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(bridgedb.ModeEnv)), "service") {
		fmt.Fprintln(os.Stderr, "bridge db import-laneq: BRIDGE_DB_MODE=service 在 phase 1 未实现")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	exp, err := lanequeue.ExportSnapshot(ctx, laneqPath)
	if err != nil {
		dbImportErr("import-laneq", err, jsonOut)
	}
	result := map[string]any{
		"ok": true, "source": exp.Path, "tickets": len(exp.Tickets),
		"events": len(exp.Events), "dry_run": dryRun,
	}
	if dryRun {
		if jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("source: %s\ntickets: %d\nevents: %d\ndry-run: 未写入\n",
				exp.Path, len(exp.Tickets), len(exp.Events))
		}
		return
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
	if err != nil {
		dbImportErr("import-laneq", err, jsonOut)
	}
	defer store.Close()
	if h := store.Health(ctx); h.Status != "ok" {
		dbImportErr("import-laneq", fmt.Errorf("统一 DB degraded=%s，拒绝部分导入", h.DegradedReason), jsonOut)
	}
	importedTickets, importedEvents := 0, 0
	for _, t := range exp.Tickets {
		if _, err := store.UpsertLaneTicket(ctx, lanequeue.UnifiedLaneTicketForExport(t)); err != nil {
			dbImportErr("import-laneq", fmt.Errorf("ticket %s: %w", t.TicketID, err), jsonOut)
		}
		importedTickets++
	}
	for _, e := range exp.Events {
		payload, _ := json.Marshal(map[string]any{
			"legacy_event_id": e.ID, "ticket_id": e.TicketID, "dispatch_id": e.DispatchID,
		})
		if _, err := store.AppendEvent(ctx, bridgedb.EventInput{
			OccurredAt: e.TSMS, Level: "info", Kind: "laneq_" + e.Kind,
			Trace: e.DispatchID, PayloadJSON: string(payload),
			DedupeKey: fmt.Sprintf("laneq-event:%d", e.ID),
			Message:   "legacy lanequeue event (detail intentionally not imported)",
		}); err != nil {
			dbImportErr("import-laneq", fmt.Errorf("event %d: %w", e.ID, err), jsonOut)
		}
		importedEvents++
	}
	result["target"] = store.Path()
	result["imported_tickets"] = importedTickets
	result["imported_events"] = importedEvents
	if jsonOut {
		writeJSON(os.Stdout, result)
		return
	}
	fmt.Printf("source: %s\ntarget: %s\nimported tickets: %d\nimported events: %d\n",
		exp.Path, store.Path(), importedTickets, importedEvents)
}

func dbImportRelay(dbPath, statusPath string, jsonOut, dryRun bool) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(bridgedb.ModeEnv)), "service") {
		fmt.Fprintln(os.Stderr, "bridge db import-relay: BRIDGE_DB_MODE=service 在 phase 1 未实现")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := relayctl.LoadStatus(statusPath)
	if err != nil {
		dbImportErr("import-relay", err, jsonOut)
	}
	if len(st.Groups) == 0 {
		dbImportErr("import-relay", fmt.Errorf("%s 没有 relay group，拒绝清空统一表", statusPath), jsonOut)
	}
	result := map[string]any{
		"ok": true, "source": statusPath, "groups": len(st.Groups), "dry_run": dryRun,
	}
	if dryRun {
		if jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("source: %s\ngroups: %d\ndry-run: 未写入\n", statusPath, len(st.Groups))
		}
		return
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
	if err != nil {
		dbImportErr("import-relay", err, jsonOut)
	}
	defer store.Close()
	if h := store.Health(ctx); h.Status != "ok" {
		dbImportErr("import-relay", fmt.Errorf("统一 DB degraded=%s，拒绝部分导入", h.DegradedReason), jsonOut)
	}
	if err := relayctl.WriteUnifiedStatus(ctx, store, st); err != nil {
		dbImportErr("import-relay", err, jsonOut)
	}
	rows, err := store.ListRelayGroups(ctx)
	if err != nil {
		dbImportErr("import-relay", err, jsonOut)
	}
	result["target"] = store.Path()
	result["imported_groups"] = len(rows)
	if jsonOut {
		writeJSON(os.Stdout, result)
		return
	}
	fmt.Printf("source: %s\ntarget: %s\nimported groups: %d\n", statusPath, store.Path(), len(rows))
}

func dbImportProviderStatus(dbPath, statusDir string, jsonOut, dryRun bool) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(bridgedb.ModeEnv)), "service") {
		fmt.Fprintln(os.Stderr, "bridge db import-provider-status: BRIDGE_DB_MODE=service 在 phase 1 未实现")
		os.Exit(2)
	}
	dirs := []string{strings.TrimSpace(statusDir)}
	if dirs[0] == "" {
		dirs = providerstatus.DefaultDirs()
	}
	// Mirror dash discovery precedence: first directory wins per provider,
	// with newer updated_at preferred when the same provider appears twice.
	byProvider := map[string]providerstatus.Status{}
	order := []string{}
	for _, dir := range dirs {
		list, err := providerstatus.LoadDir(dir)
		if err != nil {
			dbImportErr("import-provider-status", err, jsonOut)
		}
		for _, st := range list {
			old, seen := byProvider[st.Provider]
			if !seen {
				order = append(order, st.Provider)
				byProvider[st.Provider] = st
				continue
			}
			if st.UpdatedAt > old.UpdatedAt {
				byProvider[st.Provider] = st
			}
		}
	}
	if len(order) == 0 {
		dbImportErr("import-provider-status", fmt.Errorf("目录 %s 没有 provider-status JSON，拒绝空导入", strings.Join(dirs, ":")), jsonOut)
	}
	statuses := make([]providerstatus.Status, 0, len(order))
	backends := 0
	for _, provider := range order {
		st := byProvider[provider]
		statuses = append(statuses, st)
		backends += len(st.Backends)
	}
	source := statusDir
	if source == "" {
		source = strings.Join(dirs, string(os.PathListSeparator))
	}
	result := map[string]any{
		"ok": true, "source": source, "providers": len(statuses),
		"backends": backends, "dry_run": dryRun,
	}
	if dryRun {
		if jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("source: %s\nproviders: %d\nbackends: %d\ndry-run: 未写入\n",
				source, len(statuses), backends)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
	if err != nil {
		dbImportErr("import-provider-status", err, jsonOut)
	}
	defer store.Close()
	if h := store.Health(ctx); h.Status != "ok" {
		dbImportErr("import-provider-status", fmt.Errorf("统一 DB degraded=%s，拒绝部分导入", h.DegradedReason), jsonOut)
	}
	total := providerstatus.MirrorStats{}
	for _, st := range statuses {
		stats, err := providerstatus.Mirror(ctx, store, st, providerstatus.MirrorOptions{})
		if err != nil {
			dbImportErr("import-provider-status", fmt.Errorf("provider %s: %w", st.Provider, err), jsonOut)
		}
		total.Backends += stats.Backends
		total.History += stats.History
		total.Events += stats.Events
		total.StateEvents += stats.StateEvents
	}
	result["target"] = store.Path()
	result["imported_backends"] = total.Backends
	result["history_rows"] = total.History
	result["events"] = total.Events
	result["state_events"] = total.StateEvents
	if jsonOut {
		writeJSON(os.Stdout, result)
		return
	}
	fmt.Printf("source: %s\ntarget: %s\nimported backends: %d\nhistory rows: %d\nevents: %d (state changes: %d)\n",
		source, store.Path(), total.Backends, total.History, total.Events, total.StateEvents)
}

// dbCredQueryStore opens an existing DB for cred query/prune subcommands.
// A missing file is empty state: callers render missing_db=true and exit 0
// without creating anything (fail-open, impl3 contract).
func dbCredQueryStore(sub, dbPath string, jsonOut bool) (*credevents.Store, bool) {
	st, existed, err := credevents.OpenForQuery(context.Background(), credevents.Options{Path: dbPath, Role: "db-cli"})
	if err != nil {
		dbImportErr(sub, err, jsonOut)
	}
	return st, !existed
}

func dbCredEvents(dbPath, lane, repo, ref, decision, code, entry string, sinceMS, untilMS int64, limit int, jsonOut bool) {
	decision = strings.ToLower(strings.TrimSpace(decision))
	if decision != "" && decision != "allow" && decision != "deny" {
		dbImportErr("cred-events", fmt.Errorf("decision must be allow|deny"), jsonOut)
	}
	st, missing := dbCredQueryStore("cred-events", dbPath, jsonOut)
	if missing {
		result := map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "count": 0, "events": []credevents.Event{}}
		if jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ncount: 0\n", dbPath)
		}
		return
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events, err := st.QueryEvents(ctx, credevents.EventQuery{
		SinceMS: sinceMS, UntilMS: untilMS, Decision: decision, Code: strings.TrimSpace(code),
		Entry: strings.TrimSpace(entry), Lane: strings.TrimSpace(lane), Repo: strings.TrimSpace(repo),
		Ref: strings.TrimSpace(ref), Limit: limit,
	})
	if err != nil {
		dbImportErr("cred-events", err, jsonOut)
	}
	if events == nil {
		events = []credevents.Event{}
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": st.Path(), "missing_db": false, "count": len(events), "events": events})
		return
	}
	fmt.Printf("db: %s\ncount: %d\n", st.Path(), len(events))
	for _, e := range events {
		fmt.Printf("%d %s %s decision=%s code=%s lane=%s repo=%s ref=%s entry=%s\n",
			e.TS, e.EventID, e.Event, e.Decision, e.Code, e.Lane, e.Repo, e.Ref, e.Entry)
	}
}

func dbCredDenials(dbPath, lane, repo, ref, entry string, sinceMS, untilMS int64, limit int, jsonOut bool) {
	st, missing := dbCredQueryStore("cred-denials", dbPath, jsonOut)
	if missing {
		since := sinceMS
		if since <= 0 {
			since = time.Now().Add(-24 * time.Hour).UnixMilli()
		}
		result := map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "denials": credevents.EmptyDenialStats(since, untilMS)}
		if jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ntotal=0 allowed=0 denied=0\n", dbPath)
		}
		return
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// CLI window: since-ms=0 means all time (0 bound), unlike the dash
	// default 24h window inside DenialStatsFor when explicitly composing
	// there. Pass through: DenialStatsFor defaults 0->now-24h, so resolve
	// all-time here to epoch 1 when the operator gave no bound.
	since := sinceMS
	if since <= 0 {
		since = 1
	}
	d, err := st.DenialStatsFor(ctx, credevents.DenialQuery{
		SinceMS: since, UntilMS: untilMS, RecentLimit: limit,
		Lane: strings.TrimSpace(lane), Repo: strings.TrimSpace(repo),
		Ref: strings.TrimSpace(ref), Entry: strings.TrimSpace(entry),
	})
	if err != nil {
		dbImportErr("cred-denials", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": st.Path(), "missing_db": false, "denials": d})
		return
	}
	fmt.Printf("db: %s since=%d until=%d\ntotal=%d allowed=%d denied=%d\n", st.Path(), d.SinceMS, d.UntilMS, d.Total, d.Allowed, d.Denied)
	for _, dim := range []struct {
		name string
		bs   []credevents.Bucket
	}{
		{"by_code", d.ByCode}, {"by_reason", d.ByReason}, {"by_entry", d.ByEntry},
		{"by_lane", d.ByLane}, {"by_repo", d.ByRepo}, {"by_ref", d.ByRef},
	} {
		for _, b := range dim.bs {
			fmt.Printf("%s %s=%d\n", dim.name, b.Key, b.Count)
		}
	}
}

func dbCredTraffic(dbPath, lane, repo, entry, op string, sinceMS, untilMS int64, limit int, jsonOut bool) {
	op = strings.ToLower(strings.TrimSpace(op))
	if op != "" && op != "fetch" && op != "push" {
		dbImportErr("cred-traffic", fmt.Errorf("op must be fetch|push"), jsonOut)
	}
	st, missing := dbCredQueryStore("cred-traffic", dbPath, jsonOut)
	if missing {
		result := map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "traffic": credevents.EmptyTrafficStats(sinceMS, untilMS)}
		if jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\nrequests=0 bytes_in=0 bytes_out=0\nattribution lane=0/0 (0.0%%) repo=0/0 (0.0%%)\n", dbPath)
		}
		return
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	traffic, err := st.TrafficStatsFor(ctx, credevents.TrafficQuery{
		SinceMS: sinceMS, UntilMS: untilMS, Lane: strings.TrimSpace(lane),
		Repo: strings.TrimSpace(repo), Entry: strings.TrimSpace(entry), Op: op, Limit: limit,
	})
	if err != nil {
		dbImportErr("cred-traffic", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": st.Path(), "missing_db": false, "traffic": traffic})
		return
	}
	fmt.Printf("db: %s since=%d until=%d\nrequests=%d bytes_in=%d bytes_out=%d\n",
		st.Path(), traffic.SinceMS, traffic.UntilMS, traffic.Requests, traffic.BytesIn, traffic.BytesOut)
	fmt.Printf("attribution lane=%d/%d (%.1f%%) repo=%d/%d (%.1f%%)\n",
		traffic.Attribution.Lane, traffic.Requests, traffic.Attribution.LanePct,
		traffic.Attribution.Repo, traffic.Requests, traffic.Attribution.RepoPct)
	for _, dim := range []struct {
		name string
		bs   []credevents.TrafficBucket
	}{
		{"by_repo", traffic.ByRepo}, {"by_lane", traffic.ByLane},
	} {
		for _, b := range dim.bs {
			fmt.Printf("%s %s requests=%d bytes_in=%d bytes_out=%d\n", dim.name, b.Key, b.Requests, b.BytesIn, b.BytesOut)
		}
	}
}

func dbPruneCredEvents(dbPath string, maxAgeDays, maxRows int64, dryRun, jsonOut bool) {
	if maxAgeDays < 0 || maxRows < 0 {
		dbImportErr("prune-cred-events", fmt.Errorf("max-age-days/max-rows must be >= 0"), jsonOut)
	}
	maxAgeMS := credevents.DefaultRetentionMaxAgeMS
	if maxAgeDays > 0 {
		maxAgeMS = maxAgeDays * int64(24*time.Hour/time.Millisecond)
	}
	if maxRows == 0 {
		maxRows = credevents.DefaultRetentionMaxRows
	}
	policy := credevents.RetentionPolicy{MaxAgeMS: maxAgeMS, MaxRows: maxRows, DryRun: dryRun}
	st, missing := dbCredQueryStore("prune-cred-events", dbPath, jsonOut)
	if missing {
		result := map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "deleted_by_age": 0, "deleted_by_cap": 0, "deleted_total": 0, "remaining": 0, "max_age_ms": maxAgeMS, "max_rows": maxRows, "dry_run": dryRun}
		if jsonOut {
			writeJSON(os.Stdout, result)
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ndeleted: 0 remaining: 0\n", dbPath)
		}
		return
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := st.PruneEvents(ctx, policy)
	if err != nil {
		dbImportErr("prune-cred-events", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": st.Path(), "missing_db": false, "prune": res})
		return
	}
	fmt.Printf("db: %s cutoff=%d max_age_ms=%d max_rows=%d dry-run=%v\ndeleted_by_age=%d deleted_by_cap=%d deleted_total=%d remaining=%d\n",
		st.Path(), res.CutoffMS, res.MaxAgeMS, res.MaxRows, res.DryRun, res.DeletedByAge, res.DeletedByCap, res.DeletedTotal, res.Remaining)
}

func dbPruneEvents(dbPath string, maxAgeDays, maxSevereAgeDays, maxRows int64, dryRun, jsonOut bool) {
	if maxAgeDays < 0 || maxSevereAgeDays < 0 || maxRows < 0 {
		dbImportErr("prune-events", fmt.Errorf("max-age-days/max-severe-age-days/max-rows must be >= 0"), jsonOut)
	}
	maxAgeMS := bridgedb.DefaultEventRetentionMaxAgeMS
	if maxAgeDays > 0 {
		maxAgeMS = maxAgeDays * int64(24*time.Hour/time.Millisecond)
	}
	maxSevereAgeMS := bridgedb.DefaultEventRetentionMaxSevereAgeMS
	if maxSevereAgeDays > 0 {
		maxSevereAgeMS = maxSevereAgeDays * int64(24*time.Hour/time.Millisecond)
	}
	if maxRows == 0 {
		maxRows = bridgedb.DefaultEventRetentionMaxRows
	}
	policy := bridgedb.EventRetentionPolicy{MaxAgeMS: maxAgeMS, MaxSevereAgeMS: maxSevereAgeMS, MaxRows: maxRows, DryRun: dryRun}
	if _, err := os.Stat(dbPath); err != nil {
		if !os.IsNotExist(err) {
			dbImportErr("prune-events", err, jsonOut)
		}
		res := bridgedb.EventPruneResult{MaxAgeMS: maxAgeMS, MaxSevereAgeMS: maxSevereAgeMS, MaxRows: maxRows, DryRun: dryRun}
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "prune": res})
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ndeleted: 0 remaining: 0\n", dbPath)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
	if err != nil {
		dbImportErr("prune-events", err, jsonOut)
	}
	defer store.Close()
	res, err := store.PruneEvents(ctx, policy)
	if err != nil {
		dbImportErr("prune-events", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": store.Path(), "missing_db": false, "prune": res})
		return
	}
	fmt.Printf("db: %s cutoff=%d severe_cutoff=%d max_age_ms=%d max_severe_age_ms=%d max_rows=%d dry-run=%v\ndeleted_by_age=%d deleted_by_severe_age=%d deleted_by_cap=%d deleted_total=%d remaining=%d\n",
		store.Path(), res.CutoffMS, res.SevereCutoffMS, res.MaxAgeMS, res.MaxSevereAgeMS, res.MaxRows, res.DryRun,
		res.DeletedByAge, res.DeletedBySevereAge, res.DeletedByCap, res.DeletedTotal, res.Remaining)
}

func dbPruneLaneEvents(dbPath string, maxAgeDays, maxRows int64, dryRun, jsonOut bool) {
	if maxAgeDays < 0 || maxRows < 0 {
		dbImportErr("prune-lane-events", fmt.Errorf("max-age-days/max-rows must be >= 0"), jsonOut)
	}
	maxAgeMS := bridgedb.DefaultLaneEventRetentionMaxAgeMS
	if maxAgeDays > 0 {
		maxAgeMS = maxAgeDays * int64(24*time.Hour/time.Millisecond)
	}
	if maxRows == 0 {
		maxRows = bridgedb.DefaultLaneEventRetentionMaxRows
	}
	policy := bridgedb.LaneEventRetentionPolicy{MaxAgeMS: maxAgeMS, MaxRows: maxRows, DryRun: dryRun}
	if _, err := os.Stat(dbPath); err != nil {
		if !os.IsNotExist(err) {
			dbImportErr("prune-lane-events", err, jsonOut)
		}
		res := bridgedb.LaneEventPruneResult{MaxAgeMS: maxAgeMS, MaxRows: maxRows, DryRun: dryRun}
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "prune": res})
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ndeleted: 0 remaining: 0\n", dbPath)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var store *bridgedb.Store
	var err error
	if dryRun {
		// A WAL-consistent snapshot: immutable=1 would ignore -wal and make
		// the dry-run inventory smaller than the apply scope.
		store, err = bridgedb.OpenSnapshotReadOnly(ctx, dbPath)
	} else {
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli", NoRegister: true})
	}
	if err != nil {
		dbImportErr("prune-lane-events", err, jsonOut)
	}
	defer store.Close()
	res, err := store.PruneLaneEvents(ctx, policy)
	if err != nil {
		dbImportErr("prune-lane-events", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": store.Path(), "missing_db": false, "prune": res})
		return
	}
	fmt.Printf("db: %s cutoff=%d max_age_ms=%d max_rows=%d dry-run=%v\ndeleted_by_age=%d deleted_by_cap=%d deleted_total=%d remaining=%d bytes_estimated=%d\n",
		store.Path(), res.CutoffMS, res.MaxAgeMS, res.MaxRows, res.DryRun,
		res.DeletedByAge, res.DeletedByCap, res.DeletedTotal, res.Remaining, res.BytesEstimated)
}

func dbPruneLaneInbox(dbPath string, maxAgeDays, maxRows int64, dryRun, jsonOut bool) {
	if maxAgeDays < 0 || maxRows < 0 {
		dbImportErr("prune-lane-inbox", fmt.Errorf("max-age-days/max-rows must be >= 0"), jsonOut)
	}
	maxAgeMS := bridgedb.DefaultLaneInboxRetentionMaxAgeMS
	if maxAgeDays > 0 {
		maxAgeMS = maxAgeDays * int64(24*time.Hour/time.Millisecond)
	}
	if maxRows == 0 {
		maxRows = bridgedb.DefaultLaneInboxRetentionMaxRows
	}
	policy := bridgedb.LaneInboxRetentionPolicy{MaxAgeMS: maxAgeMS, MaxRows: maxRows, DryRun: dryRun}
	if _, err := os.Stat(dbPath); err != nil {
		if !os.IsNotExist(err) {
			dbImportErr("prune-lane-inbox", err, jsonOut)
		}
		res := bridgedb.LaneInboxPruneResult{MaxAgeMS: maxAgeMS, MaxRows: maxRows, DryRun: dryRun}
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "prune": res})
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ndeleted: 0 remaining: 0\n", dbPath)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var store *bridgedb.Store
	var err error
	if dryRun {
		// Same WAL-consistent snapshot as prune-lane-events: the inventory
		// must cover every row apply can delete.
		store, err = bridgedb.OpenSnapshotReadOnly(ctx, dbPath)
	} else {
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli", NoRegister: true})
	}
	if err != nil {
		dbImportErr("prune-lane-inbox", err, jsonOut)
	}
	defer store.Close()
	res, err := store.PruneLaneInbox(ctx, policy)
	if err != nil {
		dbImportErr("prune-lane-inbox", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": store.Path(), "missing_db": false, "prune": res})
		return
	}
	fmt.Printf("db: %s cutoff=%d max_age_ms=%d max_rows=%d dry-run=%v\ndeleted_by_age=%d deleted_by_cap=%d deleted_total=%d remaining=%d bytes_estimated=%d\n",
		store.Path(), res.CutoffMS, res.MaxAgeMS, res.MaxRows, res.DryRun,
		res.DeletedByAge, res.DeletedByCap, res.DeletedTotal, res.Remaining, res.BytesEstimated)
}

// dbPruneTelemetryHistory resolves flag (-1=unset) -> env -> default for both
// retention dimensions. 0 means unlimited on that dimension (unlike the
// shared prune flags where 0 means default), so an operator can explicitly
// disable a limit. Invalid env values fail closed.
func dbPruneTelemetryHistory(dbPath string, maxAgeDays, maxRows, batchSize int64, dryRun, jsonOut bool) {
	resolve := func(flagVal int64, envKey string, def int64) int64 {
		if flagVal >= 0 {
			return flagVal
		}
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				dbImportErr("prune-telemetry-history", fmt.Errorf("%s must be an integer >= 0", envKey), jsonOut)
			}
			return n
		}
		return def
	}
	if batchSize < 0 {
		dbImportErr("prune-telemetry-history", fmt.Errorf("batch-size must be >= 0"), jsonOut)
	}
	days := resolve(maxAgeDays, "BRIDGE_TELEMETRY_HISTORY_MAX_AGE_DAYS",
		bridgedb.DefaultExecutorTelemetryHistoryMaxAgeMS/int64(24*time.Hour/time.Millisecond))
	rows := resolve(maxRows, "BRIDGE_TELEMETRY_HISTORY_MAX_ROWS",
		bridgedb.DefaultExecutorTelemetryHistoryMaxRows)
	policy := bridgedb.ExecutorTelemetryHistoryRetentionPolicy{
		MaxAgeMS:  days * int64(24*time.Hour/time.Millisecond),
		MaxRows:   rows,
		BatchSize: batchSize,
		DryRun:    dryRun,
	}
	if _, err := os.Stat(dbPath); err != nil {
		if !os.IsNotExist(err) {
			dbImportErr("prune-telemetry-history", err, jsonOut)
		}
		res := bridgedb.ExecutorTelemetryHistoryPruneResult{
			MaxAgeMS: policy.MaxAgeMS, MaxRows: policy.MaxRows, DryRun: dryRun,
		}
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "prune": res})
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ndeleted: 0 remaining: 0\n", dbPath)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var store *bridgedb.Store
	var err error
	if dryRun {
		// Same WAL-consistent snapshot as prune-lane-events: the inventory
		// must cover every row apply can delete, with zero writes.
		store, err = bridgedb.OpenSnapshotReadOnly(ctx, dbPath)
	} else {
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli", NoRegister: true})
	}
	if err != nil {
		dbImportErr("prune-telemetry-history", err, jsonOut)
	}
	defer store.Close()
	res, err := store.PruneExecutorTelemetryHistory(ctx, policy)
	if err != nil {
		dbImportErr("prune-telemetry-history", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": store.Path(), "missing_db": false, "prune": res})
		return
	}
	fmt.Printf("db: %s cutoff=%d max_age_ms=%d max_rows=%d batch_size=%d dry-run=%v\ndeleted_by_age=%d deleted_by_cap=%d deleted_total=%d would_delete=%d remaining=%d bytes_estimated=%d batches=%d oldest=%d newest=%d remaining_oldest=%d\n",
		store.Path(), res.CutoffMS, res.MaxAgeMS, res.MaxRows, res.BatchSize, res.DryRun,
		res.DeletedByAge, res.DeletedByCap, res.DeletedTotal, res.WouldDelete, res.Remaining,
		res.BytesEstimated, res.Batches, res.OldestObservedAtMS, res.NewestObservedAtMS,
		res.RemainingOldestObservedAtMS)
}

func dbCheckpointWAL(dbPath, mode string, dryRun, jsonOut bool) {
	// Validate the mode before the missing-DB shortcut: a bogus -wal-mode
	// must fail closed even when there is no database to inspect.
	res, err := bridgedb.InspectWALCheckpoint(dbPath, mode)
	if err != nil {
		dbImportErr("checkpoint-wal", err, jsonOut)
	}
	if _, err := os.Stat(dbPath); err != nil {
		if !os.IsNotExist(err) {
			dbImportErr("checkpoint-wal", err, jsonOut)
		}
		res.DryRun = dryRun
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "checkpoint": res})
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\nwal_bytes=0\n", dbPath)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if dryRun {
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": dbPath, "missing_db": false, "checkpoint": res})
		} else {
			fmt.Printf("db: %s mode=%s dry-run=true wal_bytes_before=%d wal_bytes_after=%d bytes_freed=0\n",
				dbPath, res.Mode, res.WALBytesBefore, res.WALBytesAfter)
		}
		return
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli", NoRegister: true})
	if err != nil {
		dbImportErr("checkpoint-wal", err, jsonOut)
	}
	defer store.Close()
	res, err = store.CheckpointWAL(ctx, mode, false)
	if err != nil {
		dbImportErr("checkpoint-wal", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": store.Path(), "missing_db": false, "checkpoint": res})
		return
	}
	fmt.Printf("db: %s mode=%s busy=%d log_frames=%d checkpointed_frames=%d wal_bytes_before=%d wal_bytes_after=%d bytes_freed=%d\n",
		store.Path(), res.Mode, res.Busy, res.LogFrames, res.Checkpointed, res.WALBytesBefore, res.WALBytesAfter, res.BytesFreed)
}

func dbPruneRelayAgents(dbPath string, maxAgeMin int64, dryRun, jsonOut bool) {
	if maxAgeMin < 0 {
		dbImportErr("prune-relay-agents", fmt.Errorf("max-age-minutes must be >= 0"), jsonOut)
	}
	maxAgeMS := bridgedb.DefaultRelayAgentRetentionMS
	if maxAgeMin > 0 {
		maxAgeMS = maxAgeMin * int64(time.Minute/time.Millisecond)
	}
	policy := bridgedb.RelayAgentRetentionPolicy{MaxAgeMS: maxAgeMS, DryRun: dryRun}
	if _, err := os.Stat(dbPath); err != nil {
		if !os.IsNotExist(err) {
			dbImportErr("prune-relay-agents", err, jsonOut)
		}
		res := bridgedb.RelayAgentPruneResult{MaxAgeMS: maxAgeMS, DryRun: dryRun}
		if jsonOut {
			writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": dbPath, "missing_db": true, "prune": res})
		} else {
			fmt.Printf("db: %s (missing: empty state, nothing created)\ndeleted: 0 remaining: 0\n", dbPath)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "db-cli"})
	if err != nil {
		dbImportErr("prune-relay-agents", err, jsonOut)
	}
	defer store.Close()
	res, err := store.PruneRelayAgents(ctx, policy)
	if err != nil {
		dbImportErr("prune-relay-agents", err, jsonOut)
	}
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": true, "db_path": store.Path(), "missing_db": false, "prune": res})
		return
	}
	fmt.Printf("db: %s cutoff=%d max_age_ms=%d dry-run=%v\ndeleted=%d remaining=%d\n",
		store.Path(), res.CutoffMS, res.MaxAgeMS, res.DryRun, res.Deleted, res.Remaining)
}

func dbImportErr(sub string, err error, jsonOut bool) {
	if jsonOut {
		writeJSON(os.Stdout, map[string]any{"ok": false, "error": err.Error()})
	} else {
		fmt.Fprintf(os.Stderr, "bridge db %s: %v\n", sub, err)
	}
	os.Exit(1)
}
