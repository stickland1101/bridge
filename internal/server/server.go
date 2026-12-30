// Package server 实现 bridge 的执行端。
//
// 它只做三件事：跑命令、开会话、搬文件。
// 刻意不提供 shell 解释器入口——argv 直接 exec，杜绝 "cmd" 字符串拼接注入。
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/execcap"
	"github.com/stickland1101/bridge/internal/httpx"
	"github.com/stickland1101/bridge/internal/metrics"
	"github.com/stickland1101/bridge/internal/platform"
	"github.com/stickland1101/bridge/internal/proto"
	lifecycle "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/sysprobe"
	"github.com/stickland1101/bridge/internal/telemetry"
)

// Config 是执行端配置。执行端只跑在反向隧道上，自身不监听端口、不用证书。
type Config struct {
	Name  string // 后端名字，回传给客户端便于排障
	Token string // 共享密钥；为空则拒绝一切请求（fail-closed）
	// BridgeVersion 是本进程的构建版本（cmd/bridge 的 main.Version），
	// 由 handleHealth 以 bridge_version 上报。控制面用它判定租约上的
	// 执行端是否还是旧构建（旧构建什么都不报 = 空串），从而不会静默
	// 沿用一条旧租约。只含公开的短 commit/版本号，不含凭据。
	BridgeVersion string
	AllowedRoots  []string      // 允许的 cwd 前缀；为空表示不限制（仅建议本地用）
	MaxJobs       int           // 并发任务上限（一次性 exec / fs）
	MaxSessions   int           // 并发会话上限；<=0 表示不设上限
	SessionIdle   time.Duration // 会话空闲上限：超时未收到任何帧即回收；0 表示不回收
	JobTimeout    time.Duration // 单任务默认超时
	MaxOutput     int64         // 单任务输出上限（字节）
	AllowSession  bool          // 是否允许长驻会话
	ChildHome     string        // 子进程的 HOME；空表示 /tmp（容器/沙箱惯例）。测试用它隔离会话文件
	// EnvPassthrough 是从 serve 进程环境透传给子进程的变量名（如 Colab 的
	// LD_LIBRARY_PATH=NVIDIA 驱动库路径）。空表示不透传，保持原行为。
	EnvPassthrough []string
	ReadOnly       bool          // 只读模式：拒绝一切写操作（fs put / exec）
	ExecLinger     time.Duration // exit 帧后继续持有连接的时间，给慢链路留最后一帧；0 表示立即关

	// 会话韧性（R1：client 断开、host 存活）。默认全 0 = 关闭，保持旧行为。
	// 打开后：client 断开不立即杀进程，进入 SUSPENDED 保活 grace 时长，
	// 输出进 replay buffer；带 resume_token 重连可 attach 续传；超时才回收。
	SessionDetachGrace time.Duration // client 断开后的保活宽限期；0 表示关闭（断开即杀，旧行为）
	// SessionSuspendTTL 是宽限期过后再冻结多久。进程活着就 SIGSTOP 并释放会话槽位，
	// 期间重连立刻 SIGCONT 续传；超过这个时间才真的销毁。0 表示宽限期一到就销毁。
	SessionSuspendTTL  time.Duration
	SessionReplayBytes int           // 每会话输出环上限（字节）；0 用默认 2MiB
	SessionReplayCap   int           // 已废弃：旧的按帧数封顶参数，仅为兼容保留，不再生效
	SessionQueueWait   time.Duration // 会话槽位满时排队等待的最长时间；0 表示不排队（旧行为：直接 busy）

	// 动态会话容量：按宿主/cgroup 空余内存折算当前可接的会话数。
	// SessionMemMB<=0 时关闭，保持固定 MaxSessions（旧行为）。
	SessionMemMB           int64         // 单会话预估内存 MB（无成熟实测样本时的兜底）
	SessionMemReserveMB    int64         // 从宿主 MemAvailable 里留给其他负载的余量
	SessionMemSafety       float64       // 估算放大系数，给启动抖动留余量
	SessionMemWarmup       time.Duration // 会话启动后多久才纳入实测样本；<=0 用默认 30s
	SessionMaxCeiling      int           // 动态模式绝对上限；0/-1 都表示不设（0=不限，不把 256 当天花板）
	SessionMin             int           // 动态容量下限（<=0 用默认 1）
	SessionCapacityRefresh time.Duration // 内存采样 TTL

	// 孤儿扫描：会话 destroy 后带走残留进程（墓碑 + 定期扫描，见 orphan.go）。
	// OrphanScanInterval==0 时 New() 填默认 60s 并默认 dry-run；
	// 显式配了 interval 的调用方要自己配 DryRun；传负数关闭扫描。
	OrphanScanInterval time.Duration
	// OrphanScanDryRun 首发 true：只记日志不杀；确认预测与人工 ps 一致后
	// 再翻为 false。
	OrphanScanDryRun bool
	// OrphanScanMaxKills 是每 tick 最多杀的 PGID 数；<=0 表示不限；
	// PID 上限是其 5 倍，超了记 truncated。
	OrphanScanMaxKills int

	// 直接销毁（A 级，见 orphan.go destroyEscaped）：会话 destroy() 内同步补杀
	// 逃出 leader 进程组的进程（如自己 setsid 的 codeg-mcp），不等 60 秒扫描。
	// B 级文件删除不在此列——归属命名契约未落地，见 orphan.go 文件头说明。
	// DestroyMaxPgids==0（未配置）时 New() 填 dry-run true，数量不限；
	// 要 enforce：显式配 DestroyMaxPgids（哪怕配成默认值 10）并把 DestroyDryRun 设 false。
	// DestroyDryRun 首发 true：只记日志不杀；确认预测与人工 ps 一致后再翻为 false。
	// 注意：DestroyDryRun 只管新增的同步补杀，不管 destroy() 本就有的 terminateGroup
	// （leader 进程组照旧立即 TERM/KILL，那是会话生命周期的一部分，不是新功能）。
	DestroyDryRun bool
	// DestroyMaxPgids 是每次 destroy 最多补杀的逃逸进程组数；<=0 表示不限；
	// PID 上限是其 5 倍，超了记 truncated，剩余的留给 60 秒扫描。
	DestroyMaxPgids int

	// CredGate is the real spawn-path credential refresh/injection gate.
	// It runs before handleExec/startSession starts a child process. When
	// enabled or auto-activated for a credential-dispatch spawn, failure
	// rejects the spawn (fail-closed) instead of starting with 0/7 keys.
	CredGate *credgate.Gate
}

// Server 是执行端 HTTP 服务。
type Server struct {
	cfg Config
	sem chan struct{} // 任务槽

	// 会话槽：与任务槽分开计数。槽位跟进程走（进程退出才归还），满了进 FIFO 队列。
	qmu       sync.Mutex
	slotsUsed int
	waiters   []*slotWaiter
	queued    int64 // len(waiters) 的原子镜像，供 health 无锁读取
	started   time.Time
	upgrader  websocket.Upgrader
	active    int64           // 已占任务槽
	sessions  int64           // 已占会话槽
	probe     *sysprobe.Probe // 主机画像采集（保住上次采样才能算 cpu%/网速）

	// 动态容量：capProbe 可在测试里替换；capInputs 带 TTL 缓存。
	capMu     sync.Mutex
	capAt     time.Time
	capReady  bool
	capInputs capacityInputs
	capProbe  func() capacityInputs
	// capRSS 是会话内存实测钩子（测试注入）；nil 表示扫 /proc。
	capRSS func(sessions int) int64
	// capGroupRSS 是进程组 RSS 实测钩子（测试注入）；nil 表示扫 /proc。
	// 保留真实路径的默认行为，只让容量记账的单测可确定地造出冻结样本。
	capGroupRSS func(pgids []int) int64

	smgr   *sessionManager   // 全部存活会话（旧式 + 可恢复）
	replay *auth.ReplayCache // 时间窗内用过的 nonce，拒绝重放

	// 可恢复附件的探活参数：每 attachPing 发一次 ping，attachTimeout 内
	// 收不到任何帧（含 pong）即判定客户端失联并 detach。测试会调小。
	attachPing    time.Duration
	attachTimeout time.Duration

	// 孤儿扫描：stop 通道 + 启动守卫（见 orphan.go；Close() 停掉它）。
	orphanStop      chan struct{}
	orphanMu        sync.Mutex
	orphanStarted   bool
	orphanCloseOnce sync.Once
}

// New 构造服务端。
func New(cfg Config) *Server {
	// MaxJobs / MaxSessions <= 0 表示不设自设上限。
	if cfg.JobTimeout <= 0 {
		cfg.JobTimeout = 15 * time.Minute
	}
	if cfg.MaxOutput <= 0 {
		cfg.MaxOutput = 8 << 20
	}
	if cfg.Name == "" {
		cfg.Name = "bridge"
	}
	if cfg.ChildHome == "" {
		cfg.ChildHome = defaultChildHome()
	}
	// health 会把这个值原样发给控制面，shim 据此推导 pi 的配置/会话目录；
	// 必须是绝对路径，否则执行端 cwd 变化后两端会算出不同路径。
	if abs, err := filepath.Abs(cfg.ChildHome); err == nil {
		cfg.ChildHome = abs
	}
	if cfg.SessionReplayBytes <= 0 {
		cfg.SessionReplayBytes = defaultReplayBytes
	}
	if cfg.SessionReplayBytes < minReplayBytes {
		cfg.SessionReplayBytes = minReplayBytes
	}
	if cfg.SessionMemReserveMB < 0 {
		cfg.SessionMemReserveMB = 0
	}
	if cfg.SessionMemSafety <= 0 {
		cfg.SessionMemSafety = 1.0
	}
	if cfg.SessionMemWarmup <= 0 {
		cfg.SessionMemWarmup = 30 * time.Second
	}
	if cfg.SessionMaxCeiling < 0 {
		cfg.SessionMaxCeiling = 0
	}
	if cfg.SessionMin < 0 {
		cfg.SessionMin = 0
	}
	if cfg.SessionCapacityRefresh <= 0 {
		cfg.SessionCapacityRefresh = 5 * time.Second
	}
	// 孤儿扫描默认值：未配置（interval==0）时用 60s + dry-run + 10，
	// 保证零配置的调用方也不会一上来就杀进程。
	if cfg.OrphanScanInterval == 0 {
		cfg.OrphanScanInterval = defaultOrphanScanInterval
		cfg.OrphanScanDryRun = true
	}
	if cfg.OrphanScanMaxKills < 0 {
		cfg.OrphanScanMaxKills = 0
	}
	// 直接销毁默认值：未配置（DestroyMaxPgids==0）时用 dry-run + 10，
	// 保证零配置的调用方也不会一上来就杀进程。
	if cfg.DestroyMaxPgids == 0 {
		cfg.DestroyDryRun = true
	}
	if cfg.DestroyMaxPgids < 0 {
		cfg.DestroyMaxPgids = 0
	}
	// 根路径统一清洗，避免 "/work/" 与 "/work" 两种写法导致前缀判断漏判。
	for i, r := range cfg.AllowedRoots {
		cfg.AllowedRoots[i] = filepath.Clean(r)
	}
	var sem chan struct{}
	if cfg.MaxJobs > 0 {
		sem = make(chan struct{}, cfg.MaxJobs)
	}
	return &Server{
		cfg:     cfg,
		sem:     sem,
		started: time.Now(),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  32 << 10,
			WriteBufferSize: 32 << 10,
			// 非浏览器客户端不带 Origin；带了就必须同源，防止跨站 WebSocket 劫持。
			CheckOrigin: func(r *http.Request) bool {
				o := r.Header.Get("Origin")
				if o == "" {
					return true
				}
				return strings.Contains(o, r.Host)
			},
		},
		probe:    sysprobe.New(),
		capProbe: defaultCapacityInputs,
		smgr:     newSessionManager(),
		replay:   auth.NewReplayCache(),

		attachPing:    25 * time.Second,
		attachTimeout: 75 * time.Second,

		orphanStop: make(chan struct{}),
	}
}

// prepareSpawnEnv uses the same assembled environment for the spawn-time
// credential gate and the child, so refresh targets the config Git will read.
func (s *Server) prepareSpawnEnv(ctx context.Context, req credgate.SpawnRequest) ([]string, error) {
	env := buildEnvHome(s.cfg.ChildHome, req.ExtraEnv, s.cfg.EnvPassthrough...)
	if s.cfg.CredGate == nil {
		return env, nil
	}
	req.ChildEnv = env
	creds, _, err := s.cfg.CredGate.PrepareSpawn(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", proto.CredSpawnRejected, err)
	}
	// os/exec keeps the last entry for duplicate keys. Only the seven
	// credential keys are injected; Git config selectors cannot change here.
	for k, v := range creds {
		env = append(env, k+"="+v)
	}
	return env, nil
}

// Handler 返回带中间件的路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	// /v1/health 与 /metrics 刻意免签（取舍见 handleHealth / handleMetrics
	// 的注释）：只读、无写操作；执行端只跑在反向隧道上，不直接暴露公网。
	mux.HandleFunc("/v1/health", s.handleHealth)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/v1/sysinfo", s.auth(s.handleSysInfo))
	mux.HandleFunc("/v1/procs", s.auth(s.handleProcs))
	mux.HandleFunc("/v1/kill", s.auth(s.handleKill))
	mux.HandleFunc("/v1/exec", s.auth(s.handleExec))
	mux.HandleFunc("/v1/session", s.auth(s.handleSession))
	mux.HandleFunc("/v1/sessions", s.auth(s.handleSessions))
	// 执行端主动推送遥测（长连 websocket）：与 exec/fs 同一套 HMAC 保护。
	mux.HandleFunc("/v1/executor/telemetry", s.auth(s.handleExecutorTelemetry))
	mux.HandleFunc("/v1/sessions/kill", s.auth(s.handleSessionKill))
	mux.HandleFunc("/v1/fs/put", s.auth(s.handleFSPut))
	mux.HandleFunc("/v1/fs/get", s.auth(s.handleFSGet))
	mux.HandleFunc("/v1/fs/stat", s.auth(s.handleFSStat))
	mux.HandleFunc("/v1/fs/file", s.auth(s.handleFSFile))
	return mux
}

// auth 校验 HMAC 签名。
//
// 签名覆盖 method、path、规范化 query 与 JSON body 哈希，
// 这样 query 里的 argv/cwd/dest 被改写也能被发现。
// tar 上传是流式的，不参与哈希——完整性由 tar 结构与 TLS 保证。
// nonce 在校验通过后入重放缓存，同一份签名只能提交一次。
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Token == "" {
			// fail-closed：没有配置密钥时一律拒绝，避免裸奔。
			http.Error(w, "server misconfigured: no token", http.StatusServiceUnavailable)
			return
		}
		if v := r.Header.Get(auth.HeaderVer); v != auth.SigVersion {
			http.Error(w, "signature v2 required", http.StatusUnauthorized)
			return
		}
		ts := r.Header.Get(auth.HeaderTs)
		sig := r.Header.Get(auth.HeaderSig)
		nonce := r.Header.Get(auth.HeaderNonce)
		if ts == "" || sig == "" {
			http.Error(w, "missing signature", http.StatusUnauthorized)
			return
		}
		if nonce == "" {
			http.Error(w, "missing nonce", http.StatusUnauthorized)
			return
		}
		// 所有 JSON POST 的 body 都必须入签。只按 Content-Type 决定是否哈希
		// 会被绕过：中间人把 Content-Type 改成 text/plain 后，bodyHash 变空，
		// 签名仍然有效，而 handler 照样解析 JSON——等于允许改写 argv/pid。
		// /v1/fs/put 是流式 tar，无法整段读取，内容完整性由 TLS 保证。
		bodyHash := ""
		if r.Method == http.MethodPost && r.URL.Path != "/v1/fs/put" {
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				http.Error(w, "content-type must be application/json", http.StatusUnsupportedMediaType)
				return
			}
			buf, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
			if err != nil {
				http.Error(w, "read body", http.StatusBadRequest)
				return
			}
			if len(buf) > 1<<20 {
				http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
				return
			}
			bodyHash = auth.BodyHash(buf)
			r.Body = io.NopCloser(bytes.NewReader(buf))
		}
		now := time.Now()
		if err := auth.Verify(s.cfg.Token, ts, nonce, r.Method, r.URL.Path, r.URL.RawQuery, bodyHash, sig, now); err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !s.replay.Accept(nonce, now) {
			http.Error(w, "replayed request", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// 这个页面是免签的：只保留“我还活着”和端点说明，绝不渲染主机画像。
	// 内存/负载/磁盘/进程数会暴露机器规格与当前工作负载，统一走签名的
	// /v1/sysinfo 与 /v1/procs。
	fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><title>bridge runner</title>
<style>body{font:14px/1.6 ui-monospace,monospace;margin:40px;max-width:720px;color:#222}
code{background:#f4f4f4;padding:2px 6px;border-radius:4px}b{color:#0a7}</style>
<h2>bridge runner <b>up</b></h2>
<p>后端名：<code>%s</code>　并发上限：<code>%d</code>　会话上限：<code>%d</code>　运行时长：<code>%s</code></p>
<p>该端点仅接受 HMAC 签名请求：健康检查 <code>/v1/health</code>，主机画像 <code>/v1/sysinfo</code>，进程表 <code>/v1/procs</code>，终止进程 <code>POST /v1/kill</code>。</p>`,
		s.cfg.Name, s.cfg.MaxJobs, s.capacity().Limit, time.Since(s.started).Truncate(time.Second))
}

func capacityMode(sc sessionCapacity) string {
	if sc.Dynamic {
		return "dynamic"
	}
	return "fixed"
}

// credToolReady reads the resolved credential entry point; existence on PATH
// alone is not readiness (a stale generated shim pointing at a missing bridge
// must not make health advertise cred_helper/cred_lease).
func credToolReady(name string) bool {
	p := credtools.FindTool(name)
	if p == "" {
		return false
	}
	return credtools.ReadAndVerifyCredentialTool(name, p, "", os.ReadFile, os.Stat) == nil
}

// handleHealth 免签：只读健康信息。
//
// 取舍：该端点泄露会话数/容量/内存水位等只读信息，但不含 token、不含
// 主机画像、不含任何写操作；执行端只跑在反向隧道上，调用方是同一内网
// 的 relay/控制面，且健康探活必须在鉴权建立前就能跑（隧道刚接上时
// 还没有签名上下文），因此免签在内网可信环境可接受。不要在这里加
// token、密钥指纹或主机画像，否则免签的前提不再成立。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	metrics.RelayHealthCheck() // relay 的健康探活就是调这个端点
	cg := sysprobe.ReadCgroup("")
	rt := runtimeLeaseFromEnv()
	sessions := atomic.LoadInt64(&s.sessions)
	sc := s.capacity()
	free := sc.Limit - int(sessions)
	if free < 0 {
		free = 0
	}
	tel := sysprobe.ReadExecutorTelemetry()
	// PSI 帧：cgroup memory.pressure 优先；cgroup 读不到时用 /proc/pressure/memory。
	pressureSome, pressureFull := cg.PressureSome10, cg.PressureFull10
	if !cg.PressureOK && tel.MemPressureOK {
		pressureSome, pressureFull = tel.MemPressureSome, tel.MemPressureFull
	}
	now := time.Now()
	capturedAtMS := now.UnixMilli()
	snap := telemetry.NewMeasured(s.cfg.Name, capturedAtMS,
		tel.MemTotalMB, tel.MemTotalOK, tel.MemAvailMB, tel.MemAvailOK,
		tel.Load1, tel.Load1OK, sessions, true)
	// 帧口径：来源、PSI、每核负载、boot_id。缺失保持 nil/空串，不写 0。
	snap.MemSource = tel.MemSource
	if tel.MemPressureOK {
		v := tel.MemPressureSome
		snap.PressureSome10 = &v
		w := tel.MemPressureFull
		snap.PressureFull10 = &w
	}
	if tel.CPUPressureOK {
		v := tel.CPUPressureSome
		snap.PressureCPUSome10 = &v
		w := tel.CPUPressureFull
		snap.PressureCPUFull10 = &w
	}
	if tel.Load1OK {
		v := tel.LoadPerCPU
		snap.LoadPerCPU = &v
	}
	snap.BootID = tel.BootID
	body := map[string]any{
		"ok":                      true,
		"name":                    s.cfg.Name,
		"uptime_s":                int(time.Since(s.started).Seconds()),
		"active":                  atomic.LoadInt64(&s.active),
		"max_jobs":                s.cfg.MaxJobs,
		"sessions":                sessions,
		"max_sessions":            sc.Limit,
		"max_sessions_cap":        sc.Cap,
		"max_sessions_ceiling":    sc.Ceiling,
		"capacity_mode":           capacityMode(sc),
		"capacity_reason":         sc.Reason,
		"session_mem_mb":          sc.PerSessionMB,
		"session_mem_measured_mb": sc.MeasuredMB,
		"session_mem_samples":     sc.MeasuredCount,
		"session_mem_warmup_s":    int(s.cfg.SessionMemWarmup.Seconds()),
		"session_mem_reserve_mb":  s.cfg.SessionMemReserveMB,
		"mem_headroom_mb":         sc.HeadroomMB,
		"mem_budget_mb":           sc.BudgetMB,
		"free_sessions":           free,
		"session_idle_s":          int(s.cfg.SessionIdle.Seconds()),
		"session":                 s.cfg.AllowSession,
		"session_resume":          s.cfg.SessionDetachGrace > 0,
		"session_grace_s":         int(s.cfg.SessionDetachGrace.Seconds()),
		"session_suspend_ttl_s":   int(s.cfg.SessionSuspendTTL.Seconds()),
		"resumable_sessions":      s.smgr.count(),
		"suspended":               s.smgr.countState(lifecycle.StateSuspended),
		// 冻结会话（SIGSTOP）的常驻内存合计；它们不占槽位但仍占内存，
		// 动态容量已把这部分算进 MemAvailable 预算，这里只做可观测。
		"suspended_mem_mb":     sc.SuspendedMB,
		"queued":               atomic.LoadInt64(&s.queued),
		"session_queue_wait_s": int(s.cfg.SessionQueueWait.Seconds()),
		"proto":                proto.ProtocolVersion,
		"fs_file":              true,
		"host":                 hostname(),

		// 子进程 HOME 与 pi 实际读写的目录：控制面 shim 必须把 auth/models
		// 和会话文件同步到这里，不能再用固定的 /tmp 假设。旧客户端忽略。
		"child_home":      s.cfg.ChildHome,
		"pi_agent_dir":    piAgentDirFor(s.cfg.ChildHome),
		"pi_session_dir":  piSessionDirFor(piAgentDirFor(s.cfg.ChildHome)),
		"os":              string(platform.Current().Info().OS),
		"arch":            execcap.Local().Arch,
		"shell":           execcap.Local().Shell,
		"path_style":      execcap.Local().PathStyle,
		"process_model":   execcap.Local().ProcessModel,
		"signals":         execcap.Local().Signals,
		"service_manager": execcap.Local().ServiceManager,
		"env_type":        execcap.Local().EnvType,

		// —— 资源水位：调度器/路由的准入依据（旧客户端忽略）——
		// cgroup_readable=false 时下面四个 mem_*_mb 不可信（执行端容器里
		// 路径解析失败/旧内核），控制面展示要写 "-"，准入退回宿主内存。
		"cgroup_readable": cg.Readable(),
		"cgroup_path":     cg.Path,
		"mem_working_mb":  cg.WorkingMB,
		"mem_high_mb":     cg.HighMB,
		"mem_max_mb":      cg.MaxMB,
		"mem_high_events": cg.HighEvents,
		"mem_max_events":  cg.MaxEvents,
		"mem_oom_kills":   cg.OOMKills,
		"pressure_some10": pressureSome,
		"pressure_full10": pressureFull,
		"cpu":             runtime.NumCPU(),

		// —— 凭据面就绪度：控制面用它在 dispatch 前判定“这条租约够不够新”——
		// 旧执行端不报这些字段（空串/空数组/零值）→ capability-only 下会被
		// 拒绝而不是静默沿用旧二进制。只上报能力名/布尔/公开版本号，
		// 不包含任何 token、密钥指纹或主机画像（免签端点的前提不变）。
		"bridge_version":  s.cfg.BridgeVersion,
		"cred_plane":      credtools.Features(),
		"cred_helper":     credToolReady(credtools.HelperName),
		"cred_lease":      credToolReady(credtools.LeaseName),
		"cred_spawn_gate": s.cfg.CredGate != nil,

		// —— 运行时租约：Colab 等"临时执行端"由启动器注入环境变量 ——
		"runtime_kind":     rt.Kind,
		"runtime_id":       rt.ID,
		"lease_status":     rt.Status,
		"lease_expires_at": rt.ExpiresAt,
		"accelerator":      rt.Accelerator,

		// —— 执行端内存遥测（只读、可空；旧客户端忽略）——
		// missing/无法读取的值用 null 表示，绝不写成 0；显式来源与
		// 采集时间戳让读侧能区分 measured 与 synthetic/stale。
		"telemetry_ts": capturedAtMS,
		"telemetry":    snap,
	}
	if tel.MemTotalOK {
		body["mem_total_mb"] = tel.MemTotalMB
	}
	if tel.MemAvailOK {
		body["mem_avail_mb"] = tel.MemAvailMB
	}
	if tel.Load1OK {
		body["load1"] = tel.Load1
		body["load_per_cpu"] = tel.LoadPerCPU
	}
	if tel.MemSource != "" {
		body["mem_source"] = tel.MemSource
	}
	if tel.CPUPressureOK {
		body["pressure_cpu_some10"] = tel.CPUPressureSome
		body["pressure_cpu_full10"] = tel.CPUPressureFull
	}
	if tel.BootID != "" {
		body["boot_id"] = tel.BootID
	}
	body["disk_source"] = diskSourceForRuntime(rt.Kind)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(body)
}

// handleMetrics 返回进程内计数器与内存快照（JSON，免签，仅 GET）。
//
// 免签取舍与 /v1/health 同款：只读计数器（会话数、回收数、探活数）与
// 当前进程的 Go runtime/cgroup 水位，不含 token、不含主机画像、不含任何
// 写操作；执行端只跑在反向隧道上，调用方是同一内网的 relay/控制面。
// 不要在这里加高基数标签或主机画像（cgroup 路径也不输出），否则免签的
// 前提就不再成立。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	snap := metrics.Default.Snapshot()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{
		"name":                      s.cfg.Name,
		"uptime_s":                  int(time.Since(s.started).Seconds()),
		"sessions":                  atomic.LoadInt64(&s.sessions),
		"max_sessions":              s.capacity().Limit,
		"sessions_current":          snap.SessionsCurrent,
		"sessions_total":            snap.SessionsTotal,
		"reaps_queued":              snap.ReapsQueued,
		"reaps_zombie":              snap.ReapsZombie,
		"reaps_remote_idle":         snap.ReapsRemoteIdle,
		"relay_health_checks":       snap.RelayHealthChecks,
		"tool_result_truncated":     snap.ToolResultTruncated,
		"tool_result_deduped":       snap.ToolResultDeduped,
		"tool_result_breaker_trips": snap.ToolResultBreakerTrips,
		"tool_result_omitted_bytes": snap.ToolResultOmittedBytes,
		"memory":                    metrics.MemorySnapshot(),
	})
}

// runtimeLease 读取启动器注入的运行时身份。普通执行端全部为空。
//
// 这些字段只描述"我挂在什么 runtime 上"，不含 token；调度器据此做临期
// 排空和租约级 affinity，不能让 Colab 的临时性被当成常驻机器。
type runtimeLease struct {
	Kind        string
	ID          string
	Status      string
	ExpiresAt   int64
	Accelerator string
}

func runtimeLeaseFromEnv() runtimeLease {
	expires, _ := strconv.ParseInt(strings.TrimSpace(os.Getenv("BRIDGE_LEASE_EXPIRES_AT")), 10, 64)
	return runtimeLease{
		Kind:        strings.TrimSpace(os.Getenv("BRIDGE_RUNTIME_KIND")),
		ID:          strings.TrimSpace(os.Getenv("BRIDGE_RUNTIME_ID")),
		Status:      strings.TrimSpace(os.Getenv("BRIDGE_LEASE_STATUS")),
		ExpiresAt:   expires,
		Accelerator: strings.TrimSpace(os.Getenv("BRIDGE_ACCELERATOR")),
	}
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

// resolvePath 校验并规范化 cwd，越界直接拒绝。
func (s *Server) resolvePath(p string) (string, error) {
	if p == "" {
		p = defaultWorkDir()
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("path must be absolute")
	}
	clean := filepath.Clean(p)
	if len(s.cfg.AllowedRoots) == 0 {
		return clean, nil
	}
	// 只做字符串前缀判断不够：/work/link 可能是指向 /etc 的软链，
	// 随后 os.Stat/os.Open/exec 都会跟随它跑到白名单外。这里先解析
	// 路径中“已存在部分”的软链，再用解析后的真实路径与解析后的根目录
	// 比较；不存在的新建后缀按字面拼接（此时还没有软链可跟随）。
	resolved, err := resolveExistingPath(clean)
	if err != nil {
		return "", fmt.Errorf("resolve path %s: %w", clean, err)
	}
	for _, root := range s.cfg.AllowedRoots {
		rootResolved, err := resolveExistingPath(root)
		if err != nil {
			// 根目录本身此刻不可解析时退回字面值，避免把“暂时读不到”
			// 变成拒绝所有请求；候选路径仍然必须与字面根目录同前缀。
			rootResolved = root
		}
		if pathWithin(rootResolved, resolved) {
			return clean, nil
		}
	}
	return "", fmt.Errorf("path outside allowed roots: %s", clean)
}

// resolveExistingPath 返回 p 的软链真实路径。p 的尾部可以尚不存在。
//
// 不能简单地“对最长存在前缀 EvalSymlinks”：如果前缀本身是一个指向不存在
// 目标的悬空软链，EvalSymlinks 会返回 ENOENT，我们就把它当成“普通不存在
// 目录”原样拼回去，校验时看路径在根内、访问时内核却跟着软链跑到根外。
// 所以这里逐级走：遇到软链就展开目标（目标不存在也照样展开），只有真正
// 不存在的普通组件才按字面拼接。软链环按 ELOOP 拒绝。
func resolveExistingPath(p string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return "", err
	}
	resolved, rest := splitAbsPath(abs)
	hops := 0
	for len(rest) > 0 {
		comp := rest[0]
		rest = rest[1:]
		switch comp {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, comp)
		fi, err := os.Lstat(next)
		if err != nil {
			if !os.IsNotExist(err) {
				return "", err
			}
			// 不存在的普通组件（内核不会把它当软链），余下部分按字面拼接。
			return filepath.Join(append([]string{next}, rest...)...), nil
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > 255 {
				return "", errors.New("too many levels of symbolic links")
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", err
			}
			var targetParts []string
			target = filepath.Clean(target)
			if filepath.IsAbs(target) {
				resolved, targetParts = splitAbsPath(target)
			} else {
				targetParts = strings.Split(target, string(filepath.Separator))
			}
			// 软链目标里的 .. 交给下一轮统一处理，才能正确抵消已解析的层级。
			rest = append(targetParts, rest...)
			continue
		}
		resolved = next
	}
	return resolved, nil
}

// pathWithin 报告 p 是否等于 root 或位于 root 之下（按路径组件，不按字符串）。
func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

// acquire 拿并发槽位，带上下文取消，避免排队请求无限堆积。
func (s *Server) acquire(ctx context.Context) error {
	if s.sem == nil {
		atomic.AddInt64(&s.active, 1)
		return nil
	}
	select {
	case s.sem <- struct{}{}:
		atomic.AddInt64(&s.active, 1)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) release() {
	if s.sem != nil {
		<-s.sem
	}
	atomic.AddInt64(&s.active, -1)
}

// ---- 会话槽位与排队 ----
//
// 会话是长驻的，不能和一次性任务共享信号量：4 个空闲 pi 会话会把 max-jobs 占满，
// 新会话永远被判「饱和」而降级到本地。
//
// 槽位满时新会话进 FIFO 队列（借鉴 Slurm 的挂起排队）：先到先得，槽位释放时
// 直接移交给队首——不是让所有等待者一起抢，后来的也不能插队。

// slotWaiter 是一个排队中的会话请求（生命周期状态 QUEUED）。
type slotWaiter struct {
	id, cwd string
	since   time.Time
	ready   chan struct{} // 关闭表示槽位已移交给它
	moved   chan struct{} // 前面有人离开、位置变了（容量 1）
}

// tryAcquireSessionSlot 非阻塞拿会话槽位。有人在排队时一律失败：不许插队。
func (s *Server) tryAcquireSessionSlot() bool {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	if limit := s.effectiveMaxSessions(); limit > 0 && (len(s.waiters) > 0 || s.slotsUsed >= limit) {
		return false
	}
	s.slotsUsed++
	atomic.StoreInt64(&s.sessions, int64(s.slotsUsed))
	return true
}

// canFreeze 报告还能不能再冻结一条会话。
//
// 冻结不占槽位，但仍然占着进程内存，所以数量必须封顶：最多和会话槽位一样多。
// 否则一个反复抖动的客户端可以在执行端堆出一堆停住的进程。
func (s *Server) canFreeze() bool {
	if s.cfg.SessionSuspendTTL <= 0 {
		return false
	}
	limit := s.effectiveMaxSessions()
	n := 0
	for _, sess := range s.smgr.all() {
		sess.mu.Lock()
		f := sess.frozen
		sess.mu.Unlock()
		if f {
			n++
		}
	}
	return limit <= 0 || n < limit
}

// releaseSession 归还一个会话槽位；有人排队时直接移交给队首。
func (s *Server) releaseSession() {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	if len(s.waiters) > 0 {
		w := s.waiters[0]
		s.waiters[0] = nil
		s.waiters = s.waiters[1:]
		close(w.ready) // 槽位易主，占用数不变
		s.notifyMovedLocked()
		return
	}
	s.slotsUsed--
	atomic.StoreInt64(&s.sessions, int64(s.slotsUsed))
}

func (s *Server) notifyMovedLocked() {
	atomic.StoreInt64(&s.queued, int64(len(s.waiters)))
	for _, w := range s.waiters {
		select {
		case w.moved <- struct{}{}:
		default:
		}
	}
}

// leaveQueue 把 w 移出队列。若槽位在此之前已经移交给它，返回 true（调用方持有槽位）。
func (s *Server) leaveQueue(w *slotWaiter) (granted bool) {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	for i, x := range s.waiters {
		if x == w {
			s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
			s.notifyMovedLocked()
			return false
		}
	}
	return true // 不在队列里了：只可能是被 releaseSession 选中
}

func (s *Server) queuePos(w *slotWaiter) int {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	for i, x := range s.waiters {
		if x == w {
			return i + 1
		}
	}
	return 0
}

// queueKeepalive：排队期间即使位置没变也定期反馈一次。一是让客户端的握手
// 等待不超时，二是借写失败发现客户端已经走了。
const queueKeepalive = 3 * time.Second

// waitSessionSlot 拿会话槽位；满了就排队。
//
// onQueued 在入队时、每次位置变化时、以及每隔 queueKeepalive 被调用，参数是
// 当前排队位置（1 = 队首）。拿到槽位返回 nil；超过 SessionQueueWait 或 ctx
// 取消返回 error。SessionQueueWait<=0 时不排队，直接返回 busy（旧行为）。
func (s *Server) waitSessionSlot(ctx context.Context, onQueued func(pos int)) error {
	return s.waitSessionSlotFor(ctx, "", "", onQueued)
}

func (s *Server) waitSessionSlotFor(ctx context.Context, id, cwd string, onQueued func(pos int)) error {
	if s.tryAcquireSessionSlot() {
		return nil
	}
	if s.cfg.SessionQueueWait <= 0 {
		return errors.New("busy")
	}
	w := &slotWaiter{id: id, cwd: cwd, since: time.Now(), ready: make(chan struct{}), moved: make(chan struct{}, 1)}
	s.qmu.Lock()
	// 入队前再看一眼：上面那次尝试之后可能刚好有槽位空出来。
	if limit := s.effectiveMaxSessions(); len(s.waiters) == 0 && (limit <= 0 || s.slotsUsed < limit) {
		s.slotsUsed++
		atomic.StoreInt64(&s.sessions, int64(s.slotsUsed))
		s.qmu.Unlock()
		return nil
	}
	s.waiters = append(s.waiters, w)
	atomic.StoreInt64(&s.queued, int64(len(s.waiters)))
	pos := len(s.waiters)
	s.qmu.Unlock()
	logf("session queued backend=%s pos=%d cwd=%s", s.cfg.Name, pos, cwd)

	abandon := func(err error) error {
		if s.leaveQueue(w) {
			s.releaseSession() // 槽位刚移交过来我们却不要了：还回去（或给下一位）
		}
		return err
	}
	deadline := time.NewTimer(s.cfg.SessionQueueWait)
	defer deadline.Stop()
	keepalive := time.NewTicker(queueKeepalive)
	defer keepalive.Stop()
	// reported 是最近一次已反馈的位置（0 = 还没反馈过）。移交/自取槽位时
	// 若还没反馈过最后的位置 1，必须先补这一记再返回：ready 关闭的那一刻
	// waiter 可能正卡在 select 里、moved 也已就绪，醒来时 queuePos 已是 0，
	// 下一轮反馈会被 pos>0 守卫吞掉，客户端会跳过"位置 1"直接拿到欢迎帧。
	reported := 0
	for {
		// 动态容量可能在没有会话退出时变大（宿主回收了内存）。队首不需要等
		// releaseSession 的移交，自己就能把新增的槽位拿走；后面的会收到 moved。
		if s.tryTakeQueuedSlot(w) {
			if onQueued != nil && reported != 1 {
				onQueued(1)
			}
			logf("session dequeued backend=%s waited=%s cwd=%s (capacity)", s.cfg.Name, time.Since(w.since).Round(time.Millisecond), cwd)
			return nil
		}
		if onQueued != nil && pos > 0 {
			reported = pos
			onQueued(pos)
		}
		select {
		case <-w.ready:
			if onQueued != nil && reported != 1 {
				onQueued(1)
			}
			logf("session dequeued backend=%s waited=%s cwd=%s", s.cfg.Name, time.Since(w.since).Round(time.Millisecond), cwd)
			return nil
		case <-ctx.Done():
			return abandon(ctx.Err())
		case <-deadline.C:
			return abandon(errors.New("queue timeout"))
		case <-w.moved:
		case <-keepalive.C:
		}
		pos = s.queuePos(w)
	}
}

func logf(format string, args ...any) { log.Printf(format, args...) }

// writeJSON 统一 JSON 响应写出，编码失败时不再重复写头。
func writeJSON(w http.ResponseWriter, v any) { httpx.Encode(w, v) }
