package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/agents"
	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dash"
	"github.com/stickland1101/bridge/internal/dashcollect"
	"github.com/stickland1101/bridge/internal/enroll"
	"github.com/stickland1101/bridge/internal/execstate"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/keepersnap"
	"github.com/stickland1101/bridge/internal/laneinbox"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/placement"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/server"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/stateowner"
	"github.com/stickland1101/bridge/internal/sysprobe"
	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

// modelScopeCNLeasePath keeps -modelscope-cn-lease as an override of the
// legacy -modelscope-lease flag instead of freezing the latter's default at
// flag-definition time.
func modelScopeCNLeasePath(explicit, legacy string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	return legacy
}

// dashCollectWiring is the dash flag subset that feeds the in-process
// collect-dash loop. Keeping it in one place makes the flag -> Options wiring
// directly testable instead of hiding it in a composite literal at the call
// site.
type dashCollectWiring struct {
	DBPath            string
	Socket            string
	BackendsPath      string
	LeasesPath        string
	ColabLeasePath    string
	KaggleLeasePath   string
	ModelScopeCNLease string
	ModelScopeLease   string
	ModelScopeAILease string
	SessionsPath      string
	RelayStatusPath   string
	ProviderStatusDir string
}

func dashCollectOptions(w dashCollectWiring) dashcollect.Options {
	var providerDirs []string
	if strings.TrimSpace(w.ProviderStatusDir) != "" {
		providerDirs = []string{w.ProviderStatusDir}
	}
	return dashcollect.Options{
		ProviderStatusDirs:    providerDirs,
		DBPath:                w.DBPath,
		Socket:                w.Socket,
		BackendsPath:          w.BackendsPath,
		LeasesPath:            w.LeasesPath,
		ColabLeasePath:        w.ColabLeasePath,
		KaggleLeasePath:       w.KaggleLeasePath,
		ModelScopeLeasePath:   modelScopeCNLeasePath(w.ModelScopeCNLease, w.ModelScopeLease),
		ModelScopeAILeasePath: w.ModelScopeAILease,
		SessionsPath:          w.SessionsPath,
		RelayStatusPath:       w.RelayStatusPath,
	}
}

// cmdDash 在控制面跑只读面板：聚合全部后端的容量与主机画像。
//
// 它与 serve 是两种东西：serve 在执行端提供能力，dash 在控制面只看不干。
// 所以 dash 不需要 token，只认自己的 -auth；采集走各后端的 HMAC 客户端。
func cmdDash(args []string) {
	fs := flag.NewFlagSet("dash", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8765", "监听地址（默认仅回环）")
	auth := fs.String("auth", "", "HTTP Basic 认证 user:pass（已废弃：口令会出现在 ps/argv，请改用 -auth-file）")
	authFile := fs.String("auth-file", "", "HTTP Basic 凭据文件，内容 user:pass，权限必须 0600（优先于 -auth）")
	interval := fs.Int("interval", int(envInt64("BRIDGE_DASH_INTERVAL", int64(dash.DefaultInterval/time.Second))), "采集间隔秒（默认 10；env BRIDGE_DASH_INTERVAL）")
	hist := fs.Int("history", 90, "每个后端保留的趋势点数")
	procs := fs.Int("procs", 12, "每张卡片列出的进程数（0 表示不采集）")
	probeTiers := fs.String("probe-tiers", "", "探活分级配置 JSON 文件（空=用内置默认分档：priority>=20 关键 5s / 10-19 普通 15s / 其余低 30s；off=关闭分级，退回每轮全量采集）")
	state := fs.String("state", defaultStatePath(), "趋势历史读取路径（空表示只留内存）")
	legacyStateWriter := fs.Bool("legacy-state-writer", false, "兼容旧版：落盘趋势/lease-params 并清理注册表（只可在单个指定写者启用）")
	queuePath := fs.String("queue-state", defaultQueuePath(), "heavy-queue 状态文件（空表示不展示）")
	cfg := fs.String("config", "", "后端配置文件")
	adminFile := fs.String("admin-file", defaultDashAdminFile(), "管理员账号文件（空=仅用 -auth 单账号）")
	auditFile := fs.String("audit-file", defaultDashAuditFile(), "审计日志文件")
	logsFile := fs.String("logs-file", defaultDashLogsFile(), "日志源配置文件")
	eventsFile := fs.String("events-file", sessionlog.DefaultPath(), "会话生命周期事件文件（空表示不展示会话/失败视图）")
	trustProxy := fs.Bool("trust-proxy-auth", false, "信任反向代理透传的 X-Forwarded-User（仅回环来源，用于 nginx 已做 basic auth 的场景）")
	placementFile := fs.String("placement", placement.DefaultPath(), "会话放置规则文件（面板拖拽写入，shim 读取；空表示禁用拖拽）")
	schedFile := fs.String("sched", sched.DefaultPath(), "调度策略文件（空表示关闭调度视图）")
	leasesFile := fs.String("leases", sched.DefaultLeasesPath(), "调度租约文件")
	colabLease := fs.String("colab-lease", sched.DefaultColabLeasePath(), "Colab 生命周期租约文件（admin 发布）")
	kaggleLease := fs.String("kaggle-lease", sched.DefaultKaggleLeasePath(), "Kaggle 生命周期租约文件（只读）")
	modelScopeLease := fs.String("modelscope-lease", sched.DefaultModelScopeLeasePath(), "ModelScope 生命周期租约文件（只读）")
	modelScopeCNLease := fs.String("modelscope-cn-lease", "", "ModelScope 国内租约文件（只读；空=沿用 -modelscope-lease）")
	modelScopeAILease := fs.String("modelscope-ai-lease", "", "ModelScope 国际租约文件（只读；空表示无观测）")
	leaseParams := fs.String("lease-params", "", "lease-params.json 观测文件（只读）")
	colabControl := fs.String("colab-control", sched.DefaultColabControlPath(), "Colab 排空控制文件")
	colabHealth := fs.String("colab-health", sched.DefaultColabHealthPath(), "Colab 失败冷却文件")
	tasksFile := fs.String("tasks", tasklog.DefaultPath(), "trace 级任务历史 JSONL（空表示不展示）")
	tasksN := fs.Int("tasks-n", 50, "任务历史展示条数")
	execQueueFile := fs.String("exec-queue", taskqueue.DefaultPath(), "bridge exec/acp-remote 跨进程排队票据文件（空表示不展示）")
	laneQueueFile := fs.String("lane-queue", lanequeue.DefaultPath(), "bridge laneq 持久队列 SQLite 文件（空表示不展示）")
	bridgeDBFile := fs.String("bridge-db", bridgedb.ConfiguredPath("dash"), "phase-1 SQLite 兼容来源（默认不直连）")
	dashDBReadEnable := fs.Bool("dash-db-read-enable", false, "启用 dash 四个读域走 bridge.db（默认关；须过 shadow ledger 连续证据窗 >=30帧/>=30min；env BRIDGE_DASH_DB_READ_ENABLE，回滚 BRIDGE_DASH_DB_READ_DISABLED）")
	dashDBReadMarker := fs.String("dash-db-read-marker", strings.TrimSpace(os.Getenv(dash.DashDBReadMarkerEnv)), "dash DB 读切流 applied 持久 marker 路径（默认 env BRIDGE_DASH_DB_READ_MARKER 或 ~/.local/state/bridge/dash-db-read-applied.json）")
	dashDBReadShadowLedger := fs.String("dash-db-read-shadow-ledger", strings.TrimSpace(os.Getenv(dash.DashDBReadShadowLedgerEnv)), "dash db_read_shadow 追加式 JSONL 账本路径（空=关闭；env BRIDGE_DASH_DB_READ_SHADOW_LEDGER）")
	executorTelemetryDB := fs.String("executor-telemetry-db", bridgedb.WriteConfiguredPath("executor_telemetry"), "执行端内存遥测统一 DB 写入路径（空=关闭；health/JSON 始终权威，写失败不影响探活）")
	backpressureDB := fs.String("backpressure-db", bridgedb.WriteConfiguredPath("backpressure"), "heavy-queue 背压样本统一 DB 写入路径（空=回退 bridge-db，两者皆空关闭；queue 状态文件始终权威，写失败不影响采集）")
	laneLedgerFile := fs.String("lane-ledger-db", "", "lane 账本统一 DB 路径（/api/lane-ledger*；空=>bridge-db 或默认统一 DB）")
	bridgeDBSocket := fs.String("bridge-db-socket", os.Getenv(stateowner.SocketEnv), "relay 状态单写者 Unix socket（空则读 legacy JSON）")
	collectInterval := fs.Duration("collect-interval", envDuration("BRIDGE_DASH_COLLECT_INTERVAL", 0), "dash 进程内 collect-dash 间隔（默认 0=关闭；生产调度走 deploy-ensure 外部命令，不得同时启用；仅手动诊断用；env BRIDGE_DASH_COLLECT_INTERVAL）")
	collectTimeout := fs.Duration("collect-timeout", envDuration("BRIDGE_DASH_COLLECT_TIMEOUT", 50*time.Second), "dash 进程内 collect-dash 单轮超时（仅 -collect-interval>0 时生效；默认 50s；env BRIDGE_DASH_COLLECT_TIMEOUT）")
	legacySQLiteReads := fs.Bool("legacy-sqlite-reads", false, "兼容读取 live SQLite；即便 mode=ro 也可能触碰 WAL/SHM，不满足纯读验收")
	relayControl := fs.String("relay-control", relayctl.DefaultControlPath(), "relay 域控制文件（面板写入，relay 读取；空表示关闭启停视图）")
	relayStatus := fs.String("relay-status", relayctl.DefaultStatusPath(), "relay 域状态文件（relay 写入，面板读取；空表示关闭启停视图）")
	executorsState := fs.String("executors", executor.DefaultStatePath(), "executor apply 摘要文件 executors.json（面板只做对账清理 + 新鲜度展示，不再当卡片来源；空表示关闭对账）")
	executorDead := fs.String("executor-dead", execstate.DefaultDeadPath(), "relay 写的死亡标记 executor-dead.json（面板对账清理残留条目；空表示不清理）")
	proxyStatus := fs.String("proxy-status", defaultProxyStatusPath(), "colab_proxy 状态文件（面板只读：连接数/权重/模式；空表示不展示）")
	providerStatusDir := fs.String("provider-status-dir", "", "provider status discovery 目录（每 provider 一份 status JSON；空表示 ~/.config/bridge/provider-status.d 或 BRIDGE_PROVIDER_STATUS_DIR）")
	agentsOn := fs.Bool("agents", true, "启用 Agents 视图（remote agent 驱动状态 + 意向队列）")
	agentsManifest := fs.String("agents-manifest", agents.DefaultManifestPath(), "remote agent manifest 路径（期望态）")
	agentOps := fs.String("agent-ops", agents.DefaultOpsPath(), "agent 意向队列文件（面板只写不消费）")
	agentStatus := fs.String("agent-status", agents.DefaultStatusPath(), "agent 状态文件（reconcile 写、面板读）")
	executorConfig := fs.String("executor-config", dash.ExecutorConfigDirFromEnv(), "执行端安装配置目录（executor.yaml + manifests/ overlay；env BRIDGE_EXECUTOR_CONFIG_DIR）")
	credsBrokerSocket := fs.String("creds-broker-socket", firstNonEmpty(os.Getenv("BRIDGE_CREDS_BROKER_SOCKET"), os.Getenv("BRIDGE_CRED_ADMIN_SOCKET")), "cred-broker 管理面 unix socket；配置后 dash 不持有 master.key，密钥库操作全部经 broker")
	credsStore := fs.String("creds-store", "", "旧版直连凭据密钥库目录（逃生期保留；配置 -creds-broker-socket 时不使用）")
	credsKey := fs.String("creds-key-file", "", "旧版直连密钥库主密钥文件（32 字节，0600；配置 -creds-broker-socket 时不读取）")
	credsAudit := fs.String("creds-audit", "", "凭据密钥库审计日志（空=<creds-store>/audit.jsonl）")
	credsDB := fs.String("creds-db", "", "统一凭据事件库 bridge.db（空=BRIDGE_DB 或默认 ~/.local/state/bridge/bridge.db）")
	tempKeysModels := fs.String("temp-keys-models", os.Getenv("BRIDGE_TEMP_KEYS_MODELS"), "临时 key 单源生成的 models.json（空=BRIDGE_TEMP_KEYS_MODELS 或 PI_CODING_AGENT_DIR/models.json 或 ~/.pi/agent/models.json）")
	enrollStorePath := fs.String("enroll-store", envOr("BRIDGE_ENROLL_STORE", filepath.Join(bridgeConfigDir(), "enroll-codes.json")), "一次性注册码存储文件（只存 SHA-256，0600；空表示关闭注册码）")
	enrollServer := fs.String("enroll-server", envOr("BRIDGE_ENROLL_SERVER", "https://code.stickland.top"), "设备侧命令里的控制面地址")
	enrollRelayHost := fs.String("enroll-relay-host", envOr("BRIDGE_ENROLL_RELAY_HOST", "code.stickland.top"), "设备 serve 连接的 relay 主机名")
	enrollTokenDir := fs.String("enroll-token-dir", envOr("BRIDGE_ENROLL_TOKEN_DIR", bridgeConfigDir()), "设备 token 落盘目录")
	enrollDockerImage := fs.String("enroll-docker-image", envOr("BRIDGE_ENROLL_DOCKER_IMAGE", "bridge-executor:latest"), "Docker tab 命令里的执行端镜像")
	executorPolicyDir := fs.String("executor-policy-dir", "", "执行端策略目录（默认 ~/.config/bridge/executors）")
	snapDisk := fs.String("snapshot-disk", "", "keeper 快照磁盘路径（空=默认 /）")
	snapMeminfo := fs.String("snapshot-meminfo", "", "keeper 快照 meminfo 路径（空=默认 /proc/meminfo）")
	snapStateDir := fs.String("snapshot-state-dir", "", "keeper 快照锁文件状态目录（空=BRIDGE_STATE_DIR 或 ~/.local/state/bridge）")
	snapTranscripts := fs.String("snapshot-transcripts", "", "keeper 快照转录目录（空=CODEG_ACP_TRANSCRIPTS 或 ~/.local/share/codeg/acp-transcripts）")
	snapInbox := fs.String("snapshot-inbox", "", "keeper 快照 lane inbox 目录（空=<state-dir>/lane-inbox）")
	deviceStatePath := fs.String("device-state", envOr("BRIDGE_DEVICE_STATE", filepath.Join(bridgeConfigDir(), "devices.json")), "设备隐藏状态文件（0600；空表示不持久化隐藏）")
	deleteDrain := fs.Duration("device-delete-drain", 30*time.Second, "删除设备时停止新会话的排空窗口")
	deleteWait := fs.Duration("device-delete-wait", 15*time.Second, "删除设备时等待会话归零的上限")
	fs.Parse(args)
	if enabled, _ := dash.DashDBReadCutoverStatus(*dashDBReadEnable); enabled && strings.TrimSpace(*bridgeDBFile) == "" {
		*bridgeDBFile = bridgedb.DefaultPath()
	}
	if *collectInterval > 0 && strings.EqualFold(strings.TrimSpace(os.Getenv(bridgedb.ModeEnv)), "service") &&
		strings.TrimSpace(*bridgeDBSocket) == "" {
		fmt.Fprintln(os.Stderr, "bridge dash: BRIDGE_DB_MODE=service 时进程内 collect 需要 -bridge-db-socket/BRIDGE_DB_SOCKET（否则单写者锁会让采集静默停更）")
		os.Exit(2)
	}

	// 凭据解析：-auth-file 优先；两者同给时只提示覆盖，绝不回显口令值。
	if *authFile != "" && flagWasSet(fs, "auth") {
		fmt.Fprintln(os.Stderr, "提示: -auth 与 -auth-file 同时给出，以 -auth-file 为准（-auth 已废弃）")
	} else if *authFile == "" && flagWasSet(fs, "auth") {
		fmt.Fprintln(os.Stderr, "警告: -auth 已废弃，口令会出现在 ps/argv，请改用 -auth-file <0600 文件>")
	}
	authSpec, err := resolveDashAuth(*auth, *authFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "参数非法: %v\n", err)
		os.Exit(2)
	}

	opts := dash.Options{Listen: *listen, Interval: time.Duration(*interval) * time.Second, Auth: authSpec}
	if err := dash.CheckOptions(opts); err != nil {
		fmt.Fprintf(os.Stderr, "参数非法: %v\n", err)
		os.Exit(2)
	}

	// -config 为空时保存路径也要回退到默认配置（与 mustRouter 的读路径一致），
	// 否则 BackendsPath 为空，设置页 save_backends 永远报“未配置后端文件”。
	cfgPath := *cfg
	if cfgPath == "" {
		cfgPath = defaultConfigPath()
	}
	rt := mustRouter(cfgPath)
	localProbe := sysprobe.New()

	// 管理员/审计：账号文件不存在时自动回退到 -auth/-auth-file 单账号（admin），现有部署零改动。
	fbUser, fbPass, _ := strings.Cut(authSpec, ":")
	// 默认路径只在文件存在时才交给 AdminStore：缺省路径 + 文件不存在 = 没配多账号，
	// 回退 -auth / 纯回环。否则"什么都没配"会走进 fail-closed，面板谁都进不去
	// （默认参数不该把运维挡在门外）。显式 -admin-file 仍 fail-closed。
	adminOn := *adminFile != ""
	if adminOn && !flagWasSet(fs, "admin-file") {
		if st, statErr := os.Stat(*adminFile); statErr != nil || st.IsDir() {
			adminOn = false
		}
	}
	adminStore, err := dash.NewAdminStore(adminFileOrEmpty(adminOn, *adminFile), *auditFile, fbUser, fbPass)
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载管理员配置失败: %v\n", err)
		os.Exit(2)
	}
	// 日志源：配置作为显式白名单；同时从实际挂载的 state/config 目录自动发现
	// *.log，避免容器里 HOME 与宿主路径不一致时日志页全是“缺失”。
	home, _ := os.UserHomeDir()
	logStore, err := dash.NewLogStore(*logsFile, home,
		logRoots(*state, *eventsFile, *leasesFile, *relayStatus, *auditFile, *logsFile)...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载日志源配置失败: %v\n", err)
		os.Exit(2)
	}

	var placeStore *placement.Store
	if *placementFile != "" {
		var perr error
		placeStore, perr = placement.Load(*placementFile)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "加载放置规则失败: %v\n", perr)
			os.Exit(2)
		}
	}

	var enrollStore *enroll.Store
	if strings.TrimSpace(*enrollStorePath) != "" {
		enrollStore, err = enroll.OpenPassive(*enrollStorePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "注册码存储不可用: %v\n", err)
			os.Exit(1)
		}
	}
	polDir := *executorPolicyDir
	if polDir == "" {
		polDir = executor.DefaultDir()
	}
	ksCfg := keepersnap.DefaultConfig()
	if *snapDisk != "" {
		ksCfg.DiskPath = *snapDisk
	}
	if *snapMeminfo != "" {
		ksCfg.MeminfoPath = *snapMeminfo
	}
	if *snapStateDir != "" {
		ksCfg.StateDir = *snapStateDir
	}
	if *snapTranscripts != "" {
		ksCfg.TranscriptsPath = *snapTranscripts
	}
	if *snapInbox != "" {
		ksCfg.InboxPath = *snapInbox
	} else if *snapStateDir != "" {
		ksCfg.InboxPath = filepath.Join(*snapStateDir, "lane-inbox")
	}
	col := dash.New(rt, dash.Config{
		KeeperSnapshot:          &ksCfg,
		InboxWake:               &laneinbox.Config{Root: ksCfg.InboxPath},
		Placement:               placeStore,
		History:                 *hist,
		ProcsLimit:              *procs,
		StatePath:               *state,
		LegacyStateWriter:       *legacyStateWriter,
		QueuePath:               *queuePath,
		Version:                 "v" + Version,
		AdminStore:              adminStore,
		LogStore:                logStore,
		TrustProxy:              *trustProxy,
		SessionEventsPath:       *eventsFile,
		BackendsPath:            cfgPath,
		SchedPolicyPath:         *schedFile,
		LeasesPath:              *leasesFile,
		ColabLeasePath:          *colabLease,
		KaggleLeasePath:         *kaggleLease,
		ModelScopeCNLeasePath:   modelScopeCNLeasePath(*modelScopeCNLease, *modelScopeLease),
		ModelScopeAILeasePath:   *modelScopeAILease,
		LeaseParamsPath:         *leaseParams,
		ColabControlPath:        *colabControl,
		ColabHealthPath:         *colabHealth,
		TasksPath:               *tasksFile,
		TasksN:                  *tasksN,
		ExecQueuePath:           *execQueueFile,
		LaneQueuePath:           *laneQueueFile,
		BridgeDBPath:            *bridgeDBFile,
		DashDBReadEnable:        *dashDBReadEnable,
		DBReadMarkerPath:        *dashDBReadMarker,
		DBReadShadowLedgerPath:  *dashDBReadShadowLedger,
		LaneLedgerPath:          *laneLedgerFile,
		ExecutorTelemetryDBPath: *executorTelemetryDB,
		BackpressureDBPath:      *backpressureDB,
		BridgeDBSocket:          *bridgeDBSocket,
		LegacySQLiteReads:       *legacySQLiteReads,
		ProbeTiers:              probeTierPolicyOf(*probeTiers),
		RelayControlPath:        *relayControl,
		RelayStatusPath:         *relayStatus,
		ExecutorsPath:           *executorsState,
		ExecutorDeadPath:        *executorDead,
		ProxyStatusPath:         *proxyStatus,
		ProviderStatusDir:       *providerStatusDir,
		AgentsOn:                *agentsOn,
		AgentsManifestPath:      *agentsManifest,
		AgentOpsPath:            *agentOps,
		AgentStatusPath:         *agentStatus,
		ExecutorConfigDir:       *executorConfig,
		CredsBrokerSocket:       *credsBrokerSocket,
		CredsStorePath:          *credsStore,
		CredsKeyFile:            *credsKey,
		CredsAuditPath:          *credsAudit,
		CredsDBPath:             *credsDB,
		TempKeysModelsPath:      *tempKeysModels,
		EnrollStore:             enrollStore,
		EnrollServerURL:         *enrollServer,
		EnrollRelayHost:         *enrollRelayHost,
		EnrollTokenDir:          *enrollTokenDir,
		EnrollDockerImage:       *enrollDockerImage,
		ExecutorPolicyDir:       polDir,
		DeviceStatePath:         *deviceStatePath,
		DeleteDrainTimeout:      *deleteDrain,
		DeleteWaitTimeout:       *deleteWait,
		LocalSys: func() proto.SysInfo {
			return server.CollectSysInfo("local", "/")
		},
		// 本机进程表直接用 sysprobe：dash 与"local 后端"在同一台机器上，
		// 没有 serve 进程可问，走 HTTP 只会绕一圈还多一个端口。
		LocalProcs: func(limit int) proto.Procs {
			pr := localProbe.Procs(limit)
			pr.Name = "local"
			return pr
		},
	})

	srv := &http.Server{
		Addr:              *listen,
		Handler:           col.Handler(authSpec),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go col.Run(ctx, opts.Interval)
	// channel-health probe ticker: in-process, env-injected (see
	// channelhealth_ticker.go). No cron; off unless config/ticker env set.
	startChannelHealthTicker(ctx, *bridgeDBFile)
	if *collectInterval > 0 {
		// 生产调度由 deploy/collect-dash-cron/deploy-ensure.sh 安装的外部每分钟
		// collect-dash -once 提供（systemd timer 优先，cron 回退）。部署入口不得
		// 传 -collect-interval，否则重建后会同时跑两个采集器抢同一个 DB writer
		// lock；该 flag 仅保留为手动诊断 opt-in（默认 0）。
		collectOpts := dashCollectOptions(dashCollectWiring{
			DBPath:            *bridgeDBFile,
			Socket:            *bridgeDBSocket,
			BackendsPath:      cfgPath,
			LeasesPath:        *leasesFile,
			ColabLeasePath:    *colabLease,
			KaggleLeasePath:   *kaggleLease,
			ModelScopeCNLease: *modelScopeCNLease,
			ModelScopeLease:   *modelScopeLease,
			ModelScopeAILease: *modelScopeAILease,
			SessionsPath:      *eventsFile,
			RelayStatusPath:   *relayStatus,
			ProviderStatusDir: *providerStatusDir,
		})
		go func() {
			logger := log.New(os.Stderr, "dash-collect ", log.LstdFlags)
			_ = dashcollect.RunWithTimeout(ctx, collectOpts, *collectInterval, *collectTimeout, logger.Printf)
		}()
	}
	if *legacyStateWriter {
		col.StartLeaseParamsWriter(ctx)
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "监听 %s 失败: %v\n", *listen, err)
		os.Exit(1)
	}
	fmt.Printf("bridge dash 已启动: http://%s/  采集 %ds · 历史 %d 点 · 认证 %s\n",
		displayAddr(ln.Addr().String()), *interval, *hist,
		authMode(*trustProxy, adminStore, authSpec))
	if *state != "" {
		fmt.Printf("  趋势历史: %s (legacy writer=%v)\n", *state, *legacyStateWriter)
	}
	if *collectInterval > 0 {
		fmt.Printf("  内置采集: 每 %s · 单轮超时 %s\n", *collectInterval, *collectTimeout)
	}
	if enabled, reason := dash.DashDBReadCutoverStatus(*dashDBReadEnable); enabled || reason == "rollback_disabled" {
		fmt.Printf("  DB 读切流: %v (%s)\n", enabled, reason)
	}
	if *queuePath != "" {
		fmt.Printf("  串行闸门: %s\n", *queuePath)
	}
	if *laneQueueFile != "" {
		fmt.Printf("  Lane 队列: %s\n", *laneQueueFile)
	}
	if n, auto := logStore.Stats(); n+auto > 0 {
		fmt.Printf("  日志源: %d 配置 · %d 自动发现\n", n, auto)
	}

	go func() {
		<-ctx.Done()
		shut, c2 := context.WithTimeout(context.Background(), 3*time.Second)
		defer c2()
		_ = srv.Shutdown(shut)
	}()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "服务退出: %v\n", err)
		os.Exit(1)
	}
}

// logRoots 把各个数据文件所在目录变成日志发现根目录；空值自动忽略。
func logRoots(paths ...string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		out = append(out, filepath.Dir(p))
	}
	return out
}

// defaultDashAdminFile 返回管理员账号文件默认路径。
func defaultDashAdminFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "admins.json"
	}
	return dir + "/bridge/admins.json"
}

// defaultDashAuditFile 返回审计日志默认路径。
func defaultDashAuditFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "audit.jsonl"
	}
	return dir + "/bridge/audit.jsonl"
}

// defaultDashLogsFile 返回日志源配置默认路径。
func defaultDashLogsFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "logsources.json"
	}
	return dir + "/bridge/logsources.json"
}

// defaultStatePath 把趋势写到用户状态目录：重启面板后曲线能接上。
func defaultStatePath() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return dir + "/.local/state/bridge/dash-history.jsonl"
}

// defaultProxyStatusPath 返回 colab_proxy 的状态文件默认路径，与 colab-lab
// 的 config.state_dir() 保持一致（COLAB_LAB_STATE 可覆盖）。
// 文件不存在时租约卡只是不显示代理连接数，不影响面板。
func defaultProxyStatusPath() string {
	dir := os.Getenv("COLAB_LAB_STATE")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		dir = filepath.Join(home, ".local", "state", "colab-lab")
	}
	return filepath.Join(dir, "colab-proxy-status.json")
}

// defaultQueuePath 指向既有 heavy-queue 的状态文件；文件不存在时面板自动隐藏该卡片。
func defaultQueuePath() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return dir + "/memmon/queue_state.json"
}

// resolveDashAuth 解析面板的 Basic 凭据。
//
// -auth-file 优先于 -auth：文件内容是 user:pass，读取时去掉行尾换行；
// 权限必须 0600（组/其他位一律拒绝，避免同机其他账号读到口令）。
// 返回值和错误信息都不包含口令本身，便于安全地写日志/报错。
// 两个都没给时返回空串：仅回环监听允许无认证，由 dash.CheckOptions 把关。
func resolveDashAuth(inline, file string) (string, error) {
	if file == "" {
		return strings.TrimSpace(inline), nil
	}
	st, err := os.Stat(file)
	if err != nil {
		return "", fmt.Errorf("读取 -auth-file %s 失败: %w", file, err)
	}
	if st.IsDir() {
		return "", fmt.Errorf("-auth-file %s 是目录", file)
	}
	if perm := st.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("-auth-file %s 权限过宽（%04o），必须是 0600", file, perm)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("读取 -auth-file %s 失败: %w", file, err)
	}
	v := strings.TrimSpace(string(raw))
	if v == "" {
		return "", fmt.Errorf("-auth-file %s 为空（应含 user:pass）", file)
	}
	if !strings.Contains(v, ":") {
		return "", fmt.Errorf("-auth-file %s 内容必须是 user:pass 形式", file)
	}
	return v, nil
}

func authState(a string) string {
	if a == "" {
		return "关闭（仅回环）"
	}
	user, _, _ := strings.Cut(a, ":")
	return "Basic " + user
}

// authMode 报告真正生效的认证方式（不能只看 -auth，否则会出现
// "日志说认证关闭、请求却全 401" 这种最难查的自相矛盾）。
func authMode(trustProxy bool, st *dash.AdminStore, auth string) string {
	switch {
	case trustProxy:
		return "信任代理 X-Forwarded-User（仅回环）"
	case st != nil && st.Enabled():
		return "账号文件（多账号）"
	case st != nil && st.Configured():
		return "账号文件未配置=全部 401（-admin-file 指定但文件缺失）"
	default:
		return authState(auth)
	}
}

// adminFileOrEmpty 让"没配多账号"这条路真的走空，而不是把默认路径传进去。
func adminFileOrEmpty(on bool, path string) string {
	if on {
		return path
	}
	return ""
}

// displayAddr 把 0.0.0.0:8765 展示成 127.0.0.1:8765，免得运维以为要访问 0.0.0.0。
func displayAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return host + ":" + port
}

// probeTierPolicyOf 解析 -probe-tiers。
//
//   - 空串      → 内置默认分档（probe_tier.go 的 DefaultProbeTierPolicy）：
//     backends.json priority>=20 的后端 5s、10..19 的 15s、其余 30s；
//   - off/none/0 → 关闭分级，退回改动前的每轮全量采集（回滚开关）；
//   - 其它值     → 当 JSON 文件读（分档间隔 + 规则都可在文件里覆盖）。
func probeTierPolicyOf(spec string) *dash.ProbeTierPolicy {
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "off", "none", "0", "false":
		return nil
	}
	pol, err := dash.LoadProbeTierPolicy(strings.TrimSpace(spec))
	if err != nil {
		fmt.Fprintf(os.Stderr, "探活分级配置 %q: %v\n", spec, err)
		os.Exit(2)
	}
	return &pol
}
