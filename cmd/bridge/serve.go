package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/logx"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/selfuninstall"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// cmdServe 只做一件事：以反向模式主动外连 relay，把本地 handler 跑在反向隧道上。
//
// 设计取舍（彻底单一反向）：
//   - 执行端不监听任何入站端口、不需要证书、不需要公网 IP；
//   - 只有一条到 relay 的出站 WSS，适合 NAT / 防火墙 / 沙箱；
//   - -connect 必填，缺失即 fail-fast，避免悄悄起了一个没人能连的进程。
func cmdServe(args []string) {
	// 结构化日志只在这里安装一次（logx.Install 幂等）；
	// 旧 log.Printf 调用点逐步迁移，清单见 docs/observability-and-security-tradeoffs.md。
	logger := logx.Install()
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	name := fs.String("name", "agent", "后端名（需与 relay -backend 的名字一致）")
	tokenEnv := fs.String("token-env", "BRIDGE_TOKEN", "存放共享密钥的环境变量名")
	tokenFile := fs.String("token-file", envOr("BRIDGE_TOKEN_FILE", ""), "从文件读取共享密钥（优先于 -token-env；用于 Windows 计划任务，避免把 token 写进任务 XML）")
	roots := fs.String("roots", defaultRootsFlag(), "允许的 cwd 前缀，逗号分隔；空表示不限制")
	maxJobs := fs.Int("max-jobs", 0, "并发任务上限；0 表示不设上限")
	maxSessions := fs.Int("max-sessions", 0, "并发会话上限；0 表示不设上限")
	sessionIdle := fs.Duration("session-idle", 0, "会话空闲回收时长（如 40m）；0 表示不回收（env BRIDGE_SESSION_IDLE）")
	sessionGrace := fs.Duration("session-detach-grace", 0, "client 断线后会话保活宽限期（默认 90s）；0 表示关闭可恢复会话（断开即杀进程组）（env BRIDGE_SESSION_DETACH_GRACE）")
	sessionSuspendTTL := fs.Duration("session-suspend-ttl", 2*time.Hour, "宽限期过后把仍在运行的会话 SIGSTOP 冻结多久（默认 2h，释放槽位、可重连续传）；0 表示宽限期一到就销毁（env BRIDGE_SESSION_SUSPEND_TTL）")
	replayBytes := fs.Int("session-replay-bytes", 2<<20, "每会话输出环上限（字节）；0 用默认 2MiB")
	replayCap := fs.Int("session-replay-cap", 0, "已废弃，不再生效：请改用 -session-replay-bytes")
	queueWait := fs.Duration("session-queue-wait", 0, "会话槽位满时排队等待最长时间（如 2m）；0 表示不排队（env BRIDGE_SESSION_QUEUE_WAIT）")
	sessionMem := fs.Int64("session-mem-mb", envInt64("BRIDGE_SESSION_MEM_MB", 0), "动态会话容量：单会话预估内存 MB；0 表示关闭（env BRIDGE_SESSION_MEM_MB）")
	sessionMemReserve := fs.Int64("session-mem-reserve-mb", envInt64("BRIDGE_SESSION_MEM_RESERVE_MB", 0), "动态容量：宿主 MemAvailable 中留给其他负载的余量 MB（env BRIDGE_SESSION_MEM_RESERVE_MB）")
	sessionMemSafety := fs.Float64("session-mem-safety", envFloat64("BRIDGE_SESSION_MEM_SAFETY", 1.0), "动态容量：测不到实测占用时对声明值的放大系数；实测均值不乘（env BRIDGE_SESSION_MEM_SAFETY）")
	sessionMemWarmup := fs.Duration("session-mem-warmup", envDuration("BRIDGE_SESSION_MEM_WARMUP", 30*time.Second), "动态容量：会话启动后多久才纳入实测样本（env BRIDGE_SESSION_MEM_WARMUP）")
	sessionMaxCeiling := fs.Int("session-max-ceiling", int(envInt64("BRIDGE_SESSION_MAX_CEILING", 0)), "动态容量的绝对安全上限；0 不设上限（env BRIDGE_SESSION_MAX_CEILING）")
	sessionMin := fs.Int("session-min", int(envInt64("BRIDGE_SESSION_MIN", 0)), "动态容量下限；0 不设下限（env BRIDGE_SESSION_MIN）")
	capacityRefresh := fs.Duration("session-capacity-refresh", envDuration("BRIDGE_SESSION_CAPACITY_REFRESH", 5*time.Second), "动态容量内存采样 TTL（env BRIDGE_SESSION_CAPACITY_REFRESH）")
	orphanInterval := fs.Duration("orphan-scan-interval", envDuration("BRIDGE_ORPHAN_SCAN_INTERVAL", 60*time.Second), "孤儿扫描间隔：会话 destroy 后定期复查墓碑、杀残留进程；<=0 关闭（env BRIDGE_ORPHAN_SCAN_INTERVAL）")
	orphanDryRun := fs.Bool("orphan-dry-run", envBool("BRIDGE_ORPHAN_DRY_RUN", true), "孤儿扫描 dry-run：只记日志不杀；确认预测与人工 ps 一致后再翻为 false（env BRIDGE_ORPHAN_DRY_RUN）")
	orphanMaxKills := fs.Int("orphan-max-kills", int(envInt64("BRIDGE_ORPHAN_MAX_KILLS", 0)), "孤儿扫描每 tick 最多杀的 PGID 数；0=不限（PID 上限是其 5 倍）（env BRIDGE_ORPHAN_MAX_KILLS）")
	destroyDryRun := fs.Bool("destroy-dry-run", envBool("BRIDGE_DESTROY_DRY_RUN", true), "直接销毁 dry-run：destroy 内同步补杀逃逸进程时只记日志不杀；确认预测与人工 ps 一致后再翻为 false（env BRIDGE_DESTROY_DRY_RUN）")
	destroyMaxPgids := fs.Int("destroy-max-pgids", int(envInt64("BRIDGE_DESTROY_MAX_PGIDS", 0)), "每次 destroy 最多补杀的逃逸进程组数；0=不限（PID 上限是其 5 倍）（env BRIDGE_DESTROY_MAX_PGIDS）")
	timeout := fs.Duration("timeout", 15*time.Minute, "单任务默认超时")
	maxOut := fs.Int64("max-output", 8<<20, "单任务输出上限（字节）")
	execLinger := fs.Duration("exec-linger", 0, "任务 exit 帧后继续持有连接多久（如 250ms），给慢链路留出最后一帧的送达时间")
	session := fs.Bool("session", true, "允许长驻会话")
	readOnly := fs.Bool("read-only", false, "只读模式，拒绝执行与写入")
	childHome := fs.String("child-home", envOr("BRIDGE_CHILD_HOME", defaultChildHomeFlag()), "子进程的 HOME（claude 等需要持久 HOME 的 agent）；pi 的配置/会话目录另由 PI_CODING_AGENT_DIR 固定为 <child-home>/.pi/agent（env BRIDGE_REMOTE_AGENT_DIR）")
	envPass := fs.String("env-passthrough", envOr("BRIDGE_ENV_PASSTHROUGH", ""), "逗号分隔：从 serve 环境透传给子进程的变量（如 Colab 的 LD_LIBRARY_PATH）")
	connect := fs.String("connect", "", "必填：relay 注册端点，如 wss://relay:8780/v1/tunnel/register")
	leaseID := fs.String("lease-id", envOr("BRIDGE_LEASE_ID", envOr("BRIDGE_RUNTIME_ID", "")), "租约标识：colab 执行端注册时带给 relay 校验（env BRIDGE_LEASE_ID，缺省回落到 BRIDGE_RUNTIME_ID——colab bootstrap 已把租约 ID 写进该变量）；常驻执行端留空")
	reconnectDelay := fs.Duration("reconnect-delay", reconnectMinDelay, "断线重连基础间隔（指数退避，下限 1s，封顶 5m）")
	watchdog := fs.Duration("watchdog-timeout", envDuration("BRIDGE_WATCHDOG_TIMEOUT", 3*time.Minute), "隧道连续失联超过此时长就退出（让 systemd 重启）；0 关闭（env BRIDGE_WATCHDOG_TIMEOUT）")
	tunnelFlags := addTunnelTuningFlags(fs)
	fs.Parse(normalizeBoolFlags(args))

	// 环境变量优先于默认值、但不覆盖显式旗标：只想加回收时不用改 systemd unit。
	if !flagWasSet(fs, "session-detach-grace") {
		if d := durationEnv("BRIDGE_SESSION_DETACH_GRACE"); d > 0 {
			*sessionGrace = d
		}
	}
	if !flagWasSet(fs, "session-suspend-ttl") {
		if d := durationEnv("BRIDGE_SESSION_SUSPEND_TTL"); d > 0 {
			*sessionSuspendTTL = d
		}
	}
	// 默认值在 env 之后落：显式 `-session-detach-grace=0` 仍能关掉可恢复会话。
	if !flagWasSet(fs, "session-detach-grace") && *sessionGrace == 0 {
		*sessionGrace = 90 * time.Second
	}
	if !flagWasSet(fs, "session-suspend-ttl") && *sessionSuspendTTL == 0 {
		*sessionSuspendTTL = 2 * time.Hour
	}
	if *sessionGrace <= 0 {
		*sessionSuspendTTL = 0 // 不能恢复的会话没有"冻结等待重连"可言
	}

	if *sessionIdle == 0 {
		if s := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_IDLE")); s != "" {
			if d, err := time.ParseDuration(s); err == nil && d > 0 {
				*sessionIdle = d
			}
		}
	}
	if *queueWait == 0 {
		if s := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_QUEUE_WAIT")); s != "" {
			if d, err := time.ParseDuration(s); err == nil && d > 0 {
				*queueWait = d
			}
		}
	}

	registerURL := strings.TrimSpace(*connect)
	if registerURL == "" {
		log.Fatalf("-connect 必填：反向模式下执行端必须指定 relay 注册端点")
	}
	u, err := url.Parse(registerURL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") {
		log.Fatalf("-connect 必须是 ws:// 或 wss:// 地址，收到 %q", registerURL)
	}

	token := os.Getenv(*tokenEnv)
	if *tokenFile != "" {
		raw, err := os.ReadFile(*tokenFile)
		if err != nil {
			log.Fatalf("读取 -token-file %s 失败：%v（fail-closed）", *tokenFile, err)
		}
		token = strings.TrimSpace(string(raw))
		if token == "" {
			log.Fatalf("-token-file %s 为空：拒绝在无密钥状态下启动（fail-closed）", *tokenFile)
		}
	}
	if token == "" {
		log.Fatalf("环境变量 %s 为空且未指定 -token-file：拒绝在无密钥状态下启动（fail-closed）", *tokenEnv)
	}
	if len(token) < 24 {
		log.Fatalf("密钥长度 %d 过短，至少 24 字符", len(token))
	}

	var rootList []string
	for _, r := range strings.Split(*roots, ",") {
		if r = strings.TrimSpace(r); r != "" {
			rootList = append(rootList, r)
		}
	}

	cfg := server.Config{
		Name:               *name,
		Token:              token,
		BridgeVersion:      Version,
		AllowedRoots:       rootList,
		MaxJobs:            *maxJobs,
		MaxSessions:        *maxSessions,
		SessionIdle:        *sessionIdle,
		JobTimeout:         *timeout,
		MaxOutput:          *maxOut,
		ExecLinger:         *execLinger,
		AllowSession:       *session,
		ReadOnly:           *readOnly,
		ChildHome:          *childHome,
		EnvPassthrough:     splitComma(*envPass),
		SessionDetachGrace: *sessionGrace,
		SessionSuspendTTL:  *sessionSuspendTTL,
		SessionReplayBytes: *replayBytes,
		SessionReplayCap:   *replayCap,
		SessionQueueWait:   *queueWait,

		SessionMemMB:           *sessionMem,
		SessionMemReserveMB:    *sessionMemReserve,
		SessionMemSafety:       *sessionMemSafety,
		SessionMemWarmup:       *sessionMemWarmup,
		SessionMaxCeiling:      *sessionMaxCeiling,
		SessionMin:             *sessionMin,
		SessionCapacityRefresh: *capacityRefresh,

		OrphanScanInterval: *orphanInterval,
		OrphanScanDryRun:   *orphanDryRun,
		OrphanScanMaxKills: *orphanMaxKills,

		DestroyDryRun:   *destroyDryRun,
		DestroyMaxPgids: *destroyMaxPgids,

		CredGate: credgate.NewFromEnvForHome(Version, *childHome, log.Printf),
	}
	srv := server.New(cfg)
	// 凭据面自安装（CRED-DISPATCH-LANE-ENV）：单二进制 lane（Colab/Kaggle）
	// 只收到 bridge 一个文件，而 cred-git-helper/cred-lease 历史上只存在于
	// docker lane 镜像 → 这类租约静默没有凭据面（git 仍指向暂存 PAT）。
	// serve 启动时补齐两个同名 shim，现网升级到本版本即自动到位，不依赖
	// 跨仓 bootstrap 改动。默认只在凭据面开启时生效，BRIDGE_CRED_SELF_INSTALL
	// 可显式覆盖；失败只记日志，doctor/派发门禁仍会拦住。
	credtools.SelfInstall(os.Getenv, "", log.Printf)
	// 孤儿扫描：destroy 后复查墓碑、杀残留进程（见 internal/server/orphan.go）。
	// 同步销毁（destroy 内直接补杀逃逸进程）是主力，扫描降级为验证器：
	// 复查墓碑幸存者，死干净即摘除，仍活着按原判定补杀。
	// 首发 dry-run（默认 true），只记日志不杀。
	srv.StartOrphanSweeper()

	// token 只放在 serve 的环境变量里，但同 uid 的子进程默认能读
	// /proc/<ppid>/environ。关掉 dumpable 后内核会拒绝这条读取路径；
	// 失败只告警，不让一个加固项把执行端启动搞死。
	if err := server.HardenNoDump(); err != nil {
		log.Printf("WARN 关闭 /proc 可读性失败（token 仍可能被子进程读取）: %v", err)
	}

	// 会话模式下的静默故障：执行端能挂载、/v1/health 也 ok，但真正 fork
	// agent 时才发现二进制不存在（典型是 Docker 镜像里没装 claude/pi），
	// 客户端只会看到 start_failed 并整条会话退出。
	//
	// 一个跑不了 agent 的执行端比“没有这个执行端”更糟：它会持续吸引流量。
	// 所以声明了 BRIDGE_PREFLIGHT_BINS 就启动即校验，缺失直接拒绝挂载。
	if cfg.AllowSession {
		bins := splitComma(os.Getenv("BRIDGE_PREFLIGHT_BINS"))
		if len(bins) > 0 {
			if missing := missingBins(bins, exec.LookPath); len(missing) > 0 {
				log.Printf("PREFLIGHT-FAIL 缺少会话运行时 %v（BRIDGE_PREFLIGHT_BINS=%s）：拒绝以 session 模式挂载；补齐二进制，或用 -session=false（容器读 BRIDGE_SESSION=false）只做 exec 执行端",
					missing, strings.Join(bins, ","))
				os.Exit(1)
			}
			log.Printf("preflight ok: session runtimes %v", bins)
		} else if runtime.GOOS == "windows" {
			// Windows 云桌面没有 WSL：给出原生探测与安装指引，但不拒绝挂载
			// （有些设备只跑 exec，或 agent 路径由 serve.cmd 的 PATH 提供）。
			warnWindowsAgentPrereqs(exec.LookPath, log.Printf)
		}
	}
	// 远端 claude 的 --resume/auth 需要持久 HOME；/tmp 在 PrivateTmp 下重启即丢。
	if cfg.ChildHome != "" {
		if err := os.MkdirAll(cfg.ChildHome, 0o700); err != nil {
			log.Printf("创建 child-home %s 失败: %v", cfg.ChildHome, err)
		}
	}
	handler := srv.Handler()
	// 退出时回收所有会话的进程组，别把子进程留成孤儿。
	defer srv.Close()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	log.Printf("bridge serve [reverse] name=%s relay=%s roots=%v session=%v read_only=%v max_jobs=%d max_sessions=%d session_idle=%s",
		cfg.Name, registerURL, rootList, cfg.AllowSession, cfg.ReadOnly, cfg.MaxJobs, cfg.MaxSessions, cfg.SessionIdle)
	logger.Info("bridge serve starting", "name", cfg.Name, "relay", registerURL, "session", cfg.AllowSession, "read_only", cfg.ReadOnly, "max_jobs", cfg.MaxJobs, "max_sessions", cfg.MaxSessions, "session_idle", cfg.SessionIdle.String())
	if cfg.SessionMemMB > 0 {
		log.Printf("session capacity: dynamic session_mem=%dMB reserve=%dMB safety=%.2f warmup=%s ceiling=%d min=%d refresh=%s",
			cfg.SessionMemMB, cfg.SessionMemReserveMB, cfg.SessionMemSafety, cfg.SessionMemWarmup, cfg.SessionMaxCeiling, cfg.SessionMin, cfg.SessionCapacityRefresh)
	} else {
		log.Printf("session capacity: fixed max_sessions=%d（设置 BRIDGE_SESSION_MEM_MB 可改为动态）", cfg.MaxSessions)
	}
	// 设备被控制面删除/吊销后，relay 会明确回答 ERR deregistered/unauthorized。
	// 此时清掉本地 token/注册元数据/Windows 计划任务并退出，不再无限重连；
	// 网络/5xx 仍走 runReverse 原有的退避重连（cleanup 不会被调用）。
	cleanup := func() error {
		return selfuninstall.Cleanup(selfuninstall.Options{
			Name:      *name,
			Token:     token,
			TokenFile: *tokenFile,
			ConfigDir: bridgeConfigDir(),
			Logf:      log.Printf,
		})
	}
	code := runReverseWithCleanup(registerURL, *name, token, strings.TrimSpace(*leaseID), handler, *reconnectDelay, *watchdog, sig, srv.LiveSessions, cleanup, tunnelFlags.options())
	if code != 0 {
		// watchdog 主动退出：先把会话进程组收掉，再让 systemd 重启我们。
		srv.Close()
		os.Exit(code)
	}
}

func envInt64(k string, def int64) int64 {
	s := strings.TrimSpace(os.Getenv(k))
	if s == "" {
		return def
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return def
	}
	return n
}

// envBool 读一个布尔环境变量；非法值当没写（回默认值）。
func envBool(k string, def bool) bool {
	s := strings.TrimSpace(os.Getenv(k))
	if s == "" {
		return def
	}
	v, err := strconv.ParseBool(s)
	if err != nil {
		return def
	}
	return v
}

func envFloat64(k string, def float64) float64 {
	s := strings.TrimSpace(os.Getenv(k))
	if s == "" {
		return def
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return def
	}
	return v
}

func envDuration(k string, def time.Duration) time.Duration {
	s := strings.TrimSpace(os.Getenv(k))
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return def
	}
	return d
}

// 重连退避边界：下限 1s 避免 -reconnect-delay=0 变成紧循环，
// 上限 5m 避免 relay 长时间不可用时执行端疯狂重注册。
const (
	reconnectMinDelay = 1 * time.Second
	reconnectMaxDelay = 5 * time.Minute
)

// stableAfter：隧道存活超过这个时长才算"连稳了"，退避清零。
// 注册成功就清零的话，"接上即断"（例如代理每次都在握手后掐线）会变成 1s 一次的紧循环。
const stableAfter = 30 * time.Second

// shortLiveMinDelay 是"连上又很快断掉"时的退避下限。
// 过去只靠 delay*=2，但第一次断线时 delay 仍是 baseDelay(1s)，
// 多个注册方各自持有一份状态，就出现观测到的 1s 重注册风暴。
// 存活不足 stableAfter 的会话一律至少隔 shortLiveMinDelay 再重连。
const shortLiveMinDelay = 5 * time.Second

// backoffAfterSession 根据这次隧道存活时长给出下一次重连的基础间隔。
// reset=true 表示连稳了，调用方应把退避清零回 baseDelay。
func backoffAfterSession(delay, uptime time.Duration) (time.Duration, bool) {
	if uptime >= stableAfter {
		return delay, true
	}
	if delay < shortLiveMinDelay {
		return shortLiveMinDelay, false
	}
	return delay, false
}

// runReverse 执行端主动连接 relay 并注册，随后把本地 handler 跑在反向隧道上。
// 断线后按指数退避 + 抖动自动重连；relay 重启后自愈。收到退出信号才停止。
//
// watchdog > 0 时启用内建看门狗（替代 deploy/watchdog/tunnel-watchdog.sh）：
// 「曾经连上过、之后连续失联超过 watchdog」就返回 1，由 systemd 重启进程。
// 这比外部 curl /v1/agents 轮询更准——serve 自己就知道隧道挂没挂。
//
// 但如果执行端还有存活/冻结的会话，绝不能因为隧道断了几分钟就退出：
// systemd 重启会连带杀掉整个 cgroup，把本可重连续传的会话一起埋掉。
// 因此 watchdog 超时且 liveSessions()>0 时只告警并继续重连；等会话彻底
// 回收（session-suspend-ttl 到点）后才允许重启。
//
// 从未连上过（relay 还没发布、DNS 没起来）只告警不退出：重启既解决不了
// 配置错，还会把 systemd 打进 start-limit 失败态，反而更难自愈。
func runReverse(registerURL, name, token, lease string, handler http.Handler, baseDelay, watchdog time.Duration, sig <-chan os.Signal, liveSessions func() int, tunnelOpt ...tunnel.Options) int {
	return runReverseWithCleanup(registerURL, name, token, lease, handler, baseDelay, watchdog, sig, liveSessions, nil, tunnelOpt...)
}

// runReverseWithCleanup 与 runReverse 相同，但允许在“控制面永久拒绝注册”
// （设备删除/策略消失/token 吊销）时调用 cleanup 一次，然后返回 0 停止重连。
// cleanup 为 nil 供旧单测使用；临时网络/5xx 失败绝不会调用它。
func runReverseWithCleanup(registerURL, name, token, lease string, handler http.Handler, baseDelay, watchdog time.Duration, sig <-chan os.Signal, liveSessions func() int, cleanup func() error, tunnelOpt ...tunnel.Options) int {
	if baseDelay < reconnectMinDelay {
		baseDelay = reconnectMinDelay
	}
	var topt tunnel.Options
	if len(tunnelOpt) > 0 {
		topt = tunnelOpt[0]
	}
	delay := baseDelay
	consecFail := 0
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	// 阶段 3：runID 是实例身份（每次进程启动生成一次，重连时复用），relay
	// 据此拒绝“不同实例同名顶替”；idKey 每次注册尝试都换，保证真正的断线
	// 重连不会被 2 分钟去重窗口挡住，只有同一请求的重复提交才被去重。
	runID, err := auth.NewNonce()
	if err != nil {
		runID = strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	startedAt := time.Now()
	var downSince time.Time // 零值 = 当前在线，或还没连过
	everConnected := false  // 区分「隧道假死」与「从来没连上」：后者不能重启
	neverWarned := false
	var holdWarned time.Time

	for {
		select {
		case <-sig:
			log.Printf("shutting down reverse agent...")
			return 0
		default:
		}

		if watchdogExceeded(downSince, time.Now(), watchdog) {
			live := 0
			if liveSessions != nil {
				live = liveSessions()
			}
			if live > 0 {
				// 会话还在冻结保活窗口内：重启执行端必然丢会话，宁可继续重连。
				if holdWarned.IsZero() || time.Since(holdWarned) >= 30*time.Second {
					log.Printf("watchdog: 隧道已失联 %s（阈值 %s），但仍有 %d 个会话在保活；暂不退出，继续重连",
						time.Since(downSince).Round(time.Second), watchdog, live)
					holdWarned = time.Now()
				}
			} else {
				log.Printf("watchdog: 隧道连续失联 %s（阈值 %s），退出让 systemd 重启",
					time.Since(downSince).Round(time.Second), watchdog)
				return 1
			}
		}

		if consecFail > 0 {
			// 从未连上过时的告警：不退出，但要让配置写错在日志里显形。
			if watchdog > 0 && downSince.IsZero() && !neverWarned && time.Since(startedAt) > watchdog {
				log.Printf("watchdog: 启动后 %s 仍未注册成功，继续重试（检查 relay 地址/token/网络）",
					time.Since(startedAt).Round(time.Second))
				neverWarned = true
			}
			// ±20% 抖动：多个执行端在 relay 重启后不会踩着同一个节拍一起回来。
			wait := delay - delay/5 + time.Duration(rng.Int63n(int64(delay)*2/5+1))
			log.Printf("reverse: reconnecting in %s (failures=%d)...", wait.Round(10*time.Millisecond), consecFail)
			select {
			case <-sig:
				return 0
			case <-time.After(wait):
			}
			if delay *= 2; delay > reconnectMaxDelay {
				delay = reconnectMaxDelay
			}
		}

		idKey, ierr := auth.NewNonce()
		if ierr != nil {
			idKey = strconv.FormatInt(time.Now().UnixNano(), 10)
		}
		dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
		// 阶段 3 身份/fencing + beta 的 tunnel 调参：两者都要传下去。
		tm, err := relay.DialWithIdentity(dctx, registerURL, name, token, lease,
			relay.Identity{RunID: runID, IDKey: idKey}, topt)
		dcancel()
		if err != nil {
			if errors.Is(err, relay.ErrRegisterDeregistered) || errors.Is(err, relay.ErrRegisterUnauthorized) {
				log.Printf("reverse: registration permanently rejected (%v); stop reconnecting and clean local registration", err)
				if cleanup != nil {
					if cerr := cleanup(); cerr != nil {
						log.Printf("reverse: local cleanup incomplete: %v", cerr)
					}
				}
				return 0
			}
			log.Printf("reverse: register failed: %v", err)
			consecFail++
			// 从未连上过不算失联：地址/token 写错要靠告警显形，不是靠重启。
			if everConnected && downSince.IsZero() {
				downSince = time.Now()
			}
			continue
		}
		connectedAt := time.Now()
		everConnected = true
		downSince = time.Time{}
		neverWarned = false
		log.Printf("reverse: connected name=%s relay=%s mux=v%d", name, registerURL, muxVersion(tm))

		// 把隧道包装成 net.Listener 直接喂给 http.Server，
		// /v1/exec、/v1/session（WS upgrade）、/v1/fs/* 全部复用同一套 handler。
		ln := tunnel.NewListener(tm, "tunnel://"+name)
		srv := &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return context.Background() },
		}
		serveErr := make(chan error, 1)
		go func() { serveErr <- srv.Serve(ln) }()

		select {
		case <-tm.Done():
			log.Printf("reverse: tunnel closed by relay (断联) err=%v", tm.Err())
		case err := <-serveErr:
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				log.Printf("reverse: serve error: %v", err)
			}
		case <-sig:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = srv.Shutdown(ctx)
			cancel()
			tm.Close()
			return 0
		}
		ln.Close()
		tm.Close()
		_ = srv.Close()
		if everConnected && downSince.IsZero() {
			downSince = time.Now()
		}
		// 真退避：活过 stableAfter 才算连稳；短命隧道不允许以 baseDelay 重试。
		if d, reset := backoffAfterSession(delay, time.Since(connectedAt)); reset {
			delay = baseDelay
			consecFail = 0
		} else {
			delay = d
		}
		consecFail++
	}
}

// watchdogExceeded 判断失联是否已经超过阈值。downSince 为零值表示
// 当前在线、或从未连上，两种情况都不该触发退出。
func watchdogExceeded(downSince, now time.Time, limit time.Duration) bool {
	if limit <= 0 || downSince.IsZero() {
		return false
	}
	return now.Sub(downSince) > limit
}

func muxVersion(m *tunnel.Mux) int {
	if m.V2() {
		return 2
	}
	return 1
}

// flagWasSet 报告某个旗标是否被显式写过（命令行或 env 展开）。
// 用它区分“没写，走默认值/环境变量”和“显式写了 0，表示关闭”。
func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

// durationEnv 读一个 time.Duration 环境变量；非法值当没写。
func durationEnv(name string) time.Duration {
	if s := strings.TrimSpace(os.Getenv(name)); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return 0
}

// splitComma 解析逗号分隔的环境变量名。
func splitComma(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// missingBins 返回声明了但实际找不到的可执行文件。look 注入成 exec.LookPath，
// 便于单测覆盖“缺二进制”这条分支（真的 os.Exit 不好测）。
func missingBins(bins []string, look func(string) (string, error)) []string {
	var missing []string
	for _, b := range bins {
		if _, err := look(b); err != nil {
			missing = append(missing, b)
		}
	}
	return missing
}

// warnWindowsAgentPrereqs 在 Windows 原生执行端上探测 node/pi 并给出机器级
// 安装指引。只告警不退出：设备可能只跑 exec，或 PATH 由 serve.cmd 注入。
func warnWindowsAgentPrereqs(look func(string) (string, error), logf func(string, ...any)) {
	for _, p := range []struct{ bin, hint string }{
		{"node", "winget install OpenJS.NodeJS.LTS（或 nodejs.org 的 MSI，装到机器级 PATH）"},
		{"pi", "npm install -g @earendil-works/pi-coding-agent（SYSTEM 计划任务看不到用户级 %APPDATA% 安装）"},
	} {
		if _, err := look(p.bin); err != nil {
			logf("WINDOWS-AGENT-PREREQ missing %s：会话启动会失败；安装：%s", p.bin, p.hint)
		}
	}
}
