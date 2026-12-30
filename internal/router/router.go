// Package router 负责在后端之间做选择。
//
// 策略是「优先级 + 容量 + 能力」三段过滤，而不是简单轮询。
// 本仓库只保留一种挂载方式：执行端通过 relay 反向隧道挂载，
// 挂载即在线、掉线即空载，不做任何云主机启停/唤醒。
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/backendname"
	"github.com/stickland1101/bridge/internal/channelhealth"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/envsep"
	"github.com/stickland1101/bridge/internal/execcap"
	"github.com/stickland1101/bridge/internal/pathmap"
	"github.com/stickland1101/bridge/internal/remotepath"
	"github.com/stickland1101/bridge/internal/sched"
)

// Logf 由调用方注入（shim 写自己的日志文件），默认丢弃，避免污染协议流。
var Logf = func(format string, a ...any) {}

// Config 是路由配置。
type Config struct {
	Backends      []client.Backend  `json:"backends"`
	HealthTTLS    int               `json:"health_ttl_s"`
	FallbackLocal bool              `json:"fallback_local"`
	LocalBin      string            `json:"local_bin"`    // 本地兜底时执行的二进制
	PathMap       map[string]string `json:"path_map"`     // 本地前缀 -> 远端前缀
	AutoPush      bool              `json:"auto_push"`    // 远端缺目录时自动推送
	SyncPiAuth    bool              `json:"sync_pi_auth"` // 会话前同步 pi 认证到远端
	// —— 资源准入（新执行端上报 health 资源字段后生效；旧执行端自动退回槽位）——
	RemoteReserveMB int64   `json:"remote_reserve_mb"` // 给执行端同机其他 workload 的余量
	MemSafety       float64 `json:"mem_safety"`        // 会话预算安全系数
	MaxLoadPerCPU   float64 `json:"max_load_per_cpu"`
	// —— 通用失败冷却（不只 Colab 有；语义与 sched.ColabPolicy 同名）——
	// 连续失败达到阈值后，该后端在冷却期内直接判不健康（跳过探测），
	// 冷却到期自动恢复；成功一次即清零（已被健康去抖标 unhealthy 的除外，
	// 见 health_debounce：恢复需连续 N 次成功）。
	// 例外：ws 1006 类“后端级瞬断”不计入阈值（见 IsTransientDisconnect），
	// 只给 TransientCooldownS 的短冷却，避免一次集群闪断换来 5 分钟不可用。
	FailureThreshold int `json:"failure_threshold"`
	FailureCooldownS int `json:"failure_cooldown_s"`
	// TransientCooldownS 是瞬断失败后的冷却秒数（默认 30）。
	TransientCooldownS int `json:"transient_cooldown_s"`
	// —— 健康去抖（2026-11-25 Colab 掉线 P1）——
	// agent 健康曾因单次探测失败就翻转 unhealthy，把新会话误逼到 Colab。
	// healthy() 每次判定内连续探测 HealthDebounce 次：单次失败只记一次
	// 告警并立即重探，全部失败才判 unhealthy；已被标 unhealthy 的后端，
	// 恢复时也要连续 HealthDebounce 次成功才标回 healthy。
	// 代价只在失败路径：真故障时本次判定最多多等 (N-1)×(4s 单次超时+间隔)，
	// 默认约 10s；健康路径首探即成功，零额外开销。判定内完成去抖，所以
	// 一次性进程（acp-remote 预检、bridge sched why，每次新建 Router）
	// 同样生效；长驻进程（dash 每 5s 采集、成功缓存 health_ttl_s）里，
	// 真故障也在一次采集内即被标 unhealthy，不会拖到 N 个缓存周期。
	HealthDebounce int `json:"health_debounce"`
	// 两次去抖探测之间的等待，毫秒。默认 1000。
	HealthDebounceIntervalMS int `json:"health_debounce_interval_ms"`
	// —— 远端 adapter 路径准入（P0，Colab 掉线调查 §2.2/§4）——
	// AllowedRoots 是后端名 -> 该后端执行端允许的 adapter/cwd 前缀，
	// 与执行端 serve -roots 对应（如 colab 的 /work,/tmp,/content）。
	// 未配置的后端不做检查（fail-open，服务端 resolvePath 仍是最终防线）。
	AllowedRoots map[string][]string `json:"allowed_roots"`
	// ChannelHealth optionally gates dispatch candidates by the read-only
	// channel-health breaker state. The gate never probes or writes state;
	// it only reads the state file (and config) on the dispatch path.
	ChannelHealth *ChannelHealthConfig `json:"channel_health,omitempty"`
}

// ChannelHealthConfig wires internal/router to internal/channelhealth.
//
// Backends map to channels through client.Backend.ChannelID (or an exact
// case-insensitive name match against a configured channel id). Enabled=false
// keeps the legacy behavior byte for byte. When enabled, Unmapped decides what
// happens to a backend with no channel mapping: "allow" (default; UNKNOWN
// never kills) or explicit "deny". A missing/unreadable state or config file
// is likewise UNKNOWN and allows — the gate denies only on positive evidence
// (open breaker in cooldown, forbidden model, unobserved placeholder).
//
// Mode selects the consumption stage: "shadow" only observes and logs the
// would-deny decisions, while "enforce" (the default) also removes denied
// backends from the candidate set. Shadow must carry a bounded outlet:
// CutoverAtMS inside (now, now+MaxShadowWindow]. A missing or beyond-ceiling
// deadline has no outlet and enforces immediately — the previous rolling
// "now+24h" clamp recomputed the deadline on every decision, so shadow
// never expired.
//
// Every denial / would-deny and one summary per routing decision land as
// JSONL true rows in DecisionLogPath (default: env
// BRIDGE_CHANNEL_HEALTH_DECISION_LOG, else channel-health-decisions.jsonl
// next to the state file) with channel/classification/action/reason.
type ChannelHealthConfig struct {
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode,omitempty"`
	CutoverAtMS     int64  `json:"cutover_at_ms,omitempty"`
	ConfigPath      string `json:"config_path,omitempty"`
	StatePath       string `json:"state_path,omitempty"`
	Unmapped        string `json:"unmapped,omitempty"`
	DecisionLogPath string `json:"decision_log_path,omitempty"`
}

// MaxShadowWindow is the hard ceiling for shadow-only channel-health routing.
const MaxShadowWindow = 24 * time.Hour

// EffectiveCutoverMS returns the millisecond deadline at which shadow mode
// starts enforcing. Non-shadow modes have no shadow outlet and return 0. A
// deadline inside (now, now+MaxShadowWindow] is honoured; an already-passed
// deadline enforces. A missing deadline, or one beyond the 24h ceiling, has
// no bounded outlet and enforces immediately (returns now): clamping to a
// rolling now+24h would recompute the deadline on every decision and shadow
// would never expire.
func (c ChannelHealthConfig) EffectiveCutoverMS(now time.Time) int64 {
	if !strings.EqualFold(strings.TrimSpace(c.Mode), "shadow") {
		return 0
	}
	if c.CutoverAtMS <= 0 || c.CutoverAtMS > now.Add(MaxShadowWindow).UnixMilli() {
		return now.UnixMilli()
	}
	return c.CutoverAtMS
}

// defaultTransientCooldownS 是瞬断短冷却的默认值（秒）。
const defaultTransientCooldownS = 30

// Request 是一次选路请求。EstMB 为 0 时退回旧的「只看槽位」行为。
type Request struct {
	NeedSession bool
	Agent       string
	EstMB       int64 // 该 agent 在执行端的预估常驻内存
	NeedRemote  bool  // agent 是否具备远端能力
	// AdapterPath 是本次会话要用的远端 adapter 绝对路径（spec -adapter，
	// 如 /work/pi-acp-pkg.mjs）。非空时 CandidatesFor 在准入阶段做
	// allowed-roots 可达性检查（见 AdapterFits）；为空表示调用方未提供，
	// 不做检查（保持旧行为，服务端 resolvePath 仍是最终防线）。
	AdapterPath string
	// Routing 为空时等价于零值 RoutingPolicy（priority、无 Order，
	// 行为与改动前完全一致）。
	Routing *sched.RoutingPolicy
	// EnvTier 是请求的环境分级（空=prod）。执行端只匹配同分级，backtest
	// 后端因此不会进入普通 lane 的候选集，反之亦然。
	EnvTier string
	// Only 非空时只探测/返回这些后端名。显式钉住一个后端
	// （-backend NAME / placement）不应该为了过滤而把其它后端都探一遍：
	// 每次失败探测是 HealthDebounce 次请求，黑洞后端会放大成探活风暴。
	// 空=不过滤（保持旧行为）。
	Only []string
	// Require 是任务能力需求（os/arch/shell/path_style）：已知不匹配的
	// 执行端不进候选（如需 posix shell 的任务不落 Windows 端）；全空时
	// 回落 BRIDGE_REQUIRE_* 环境变量，再空则无要求。旧端不报=unknown
	// 兼容放行（execcap.Match）。
	Require execcap.Capability
}

// onlyMatches 报告后端是否在 Only 里；Only 为空时全部匹配。
func onlyMatches(only []string, name string) bool {
	if len(only) == 0 {
		return true
	}
	for _, n := range only {
		if backendname.Equal(n, name) {
			return true
		}
	}
	return false
}

// onlyMatchesBackend 是 onlyMatches 的别名感知版：Only 里写被折叠的
// 别名名也算命中该端点候选。
func onlyMatchesBackend(only []string, b client.Backend) bool {
	if len(only) == 0 {
		return true
	}
	for _, n := range only {
		if BackendMatchesName(b, n) {
			return true
		}
	}
	return false
}

// routingCandidate 是过了健康/准入门、待排序的一台执行端。
type routingCandidate struct {
	b     client.Backend
	h     client.Health
	score float64 // priority 口径
	key   float64 // balance 口径
}

type cached struct {
	h  client.Health
	at time.Time
}

// failureState 是单个后端的连续失败计数与冷却截止（与健康缓存分开记，
// 失败不缓存的语义不变：冷却状态单独记，不与 health_ttl 缓存混淆）。
type failureState struct {
	count         int
	cooldownUntil time.Time
	lastErr       string // 最近一次失败的原始原因（冷却期的拒绝原因也要带上它）
}

// healthState 是单个后端的去抖标记：是否已被判 unhealthy，以及自标记后
// 连续成功的探测次数。只在 Router 进程内有效；一次性进程每轮新建 Router，
// 去抖靠 healthy() 判定内的连续重探完成（见 probeDebounced）。
type healthState struct {
	unhealthy bool // 已被去抖判定为 unhealthy（需连续 N 次 ok 才恢复）
	okStreak  int  // 自 unhealthy 标记后连续成功的探测次数
}

// debouncedStateLocked 取（不存在则建）后端的去抖状态；调用方须持有 r.mu。
func (r *Router) debouncedStateLocked(name string) *healthState {
	if r.debounce == nil {
		r.debounce = map[string]*healthState{}
	}
	st, ok := r.debounce[name]
	if !ok {
		st = &healthState{}
		r.debounce[name] = st
	}
	return st
}

// debounceAttempts 返回每次健康判定内的连续探测次数（默认 3；
// 零值 Router 也按默认走，不依赖 Load 的默认值填充）。
func (r *Router) debounceAttempts() int {
	if r.cfg.HealthDebounce <= 0 {
		return 3
	}
	return r.cfg.HealthDebounce
}

// debounceInterval 返回两次去抖探测之间的等待（默认 1s）。
func (r *Router) debounceInterval() time.Duration {
	if r.cfg.HealthDebounceIntervalMS <= 0 {
		return time.Second
	}
	return time.Duration(r.cfg.HealthDebounceIntervalMS) * time.Millisecond
}

// Router 持有后端列表与健康缓存。
type Router struct {
	cfg      Config
	mu       sync.Mutex
	cache    map[string]cached
	failures map[string]failureState
	// debounce 是各后端的去抖标记（见 healthState）；与健康缓存、失败冷
	// 却分开记。Reload / ResetFailures 会随失败状态一起清掉。
	debounce map[string]*healthState
	// clients 按后端名复用 http.Client/Transport。旧实现每次健康探测都
	// client.New 新建一条 Transport：探测是无连接池的短请求，频繁新建
	// 会不断创建/丢弃空闲连接，既增加 TIME_WAIT 也让探测更慢。
	clients map[string]*client.Client
	// emptyLogged 记已打过 empty_backend_skip 机器行的空载后端，
	// 同一空载期只打一行（dash 高频采集不刷屏）；探活成功即清，
	// 下次转空载再打。Reload/ResetFailures 随失败状态一起清。
	emptyLogged map[string]bool
}

// resolveTokenFile 解析 token_file 的实际路径。
//
// backends.json 里的 token_file 通常写成宿主绝对路径（如
// /home/collin/.config/bridge/ecs.token）。当 bridge 被容器化、配置目录被挂载到
// 容器内另一路径（如 /home/bridge/.config/bridge）时，配置文件里的宿主绝对路径
// 在容器内不存在，读不到密钥 → HMAC 签名用空密钥 → 需要签名的 /v1/sysinfo 等接口
// 返回 401，而免签的 /v1/health 仍报在线，面板呈现「在线 + 401」的自相矛盾状态。
//
// 解析优先级（改动对宿主零影响，纯增量回退）：
//  1. 原路径可用 → 原样返回（宿主部署行为完全不变）；
//  2. ~ 开头 → 按 HOME 展开后再判断；
//  3. 原路径不可用且为绝对路径 → 回退到「配置文件所在目录 / 同名文件」，
//     这正是容器挂载后密钥文件实际所在的位置；
//  4. 仍不可用 → 返回原路径（保持原有报错/降级行为）。
func resolveTokenFile(configPath, tokenFile string) string {
	if tokenFile == "" {
		return ""
	}
	if _, err := os.Stat(tokenFile); err == nil {
		return tokenFile
	}
	// ~ 展开（相对当前 HOME）。
	if strings.HasPrefix(tokenFile, "~/") || tokenFile == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			expanded := filepath.Join(home, strings.TrimPrefix(tokenFile, "~/"))
			if _, err := os.Stat(expanded); err == nil {
				return expanded
			}
		}
	}
	// 容器回退：配置文件同目录下的同名文件。
	if filepath.IsAbs(tokenFile) && configPath != "" {
		candidate := filepath.Join(filepath.Dir(configPath), filepath.Base(tokenFile))
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return tokenFile
}

// LoadConfig 从文件读取并归一化配置，不构造 Router、不发起健康探测。
// 设置页用它取“磁盘上的生效值”：手改文件或其他实例保存后，GET 不再
// 拿本进程内存里的旧配置冒充当前值。
func LoadConfig(path string) (Config, error) {
	var cfg Config
	if path == "" {
		return cfg, fmt.Errorf("缺少后端配置文件路径")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, err
	}
	normalizeConfig(&cfg, path)
	return cfg, nil
}

// Load 从文件加载配置；支持 token_env 间接引用，避免密钥落盘。
//
// 同 endpoint 别名在 Router 构造时折叠（F 集成 2026-12-24）：
// Config().Backends 按端点计，台数/饱和/拒绝段口径统一；
// LoadConfig 保持磁盘原样，设置页仍显示未清理的别名条目，
// 删别名走部署认领单的配置清理。ordered() 再折叠一次为幂等兜底
// （零值/手工构造 Router 的 cfg 未经 Load 时仍按端点枚举）。
func Load(path string) (*Router, error) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	cfg.Backends = foldAliases(cfg.Backends)
	return &Router{cfg: cfg, cache: map[string]cached{}, debounce: map[string]*healthState{}}, nil
}

// normalizeConfig 填入缺省值并解析 token 来源，Load/LoadConfig 共用。
func normalizeConfig(cfg *Config, path string) {
	names := make([]string, 0, len(cfg.Backends))
	for _, b := range cfg.Backends {
		names = append(names, b.Name)
	}
	for _, c := range backendname.Conflicts(names) {
		Logf("BACKEND-NAME-CONFLICT canonical=%s names=%v action=keep-all exit=2027-01-04", c.Canonical, c.Names)
	}
	logAliasFolds(cfg.Backends)
	for i := range cfg.Backends {
		b := &cfg.Backends[i]
		if b.Token == "" && b.TokenEnv != "" {
			b.Token = os.Getenv(b.TokenEnv)
		}
		if b.Token == "" && b.TokenFile != "" {
			b.TokenFile = resolveTokenFile(path, b.TokenFile)
			if raw, err := os.ReadFile(b.TokenFile); err == nil {
				b.Token = strings.TrimSpace(string(raw))
			}
		}
		if b.Priority == 0 {
			b.Priority = 10
		}
		if b.MaxConcurrent < 0 {
			b.MaxConcurrent = 0
		}
	}
	if cfg.HealthTTLS <= 0 {
		cfg.HealthTTLS = 30
	}
	if cfg.RemoteReserveMB < 0 {
		cfg.RemoteReserveMB = 0
	}
	if cfg.MemSafety < 1 {
		cfg.MemSafety = 1.0
	}
	if cfg.MaxLoadPerCPU < 0 {
		cfg.MaxLoadPerCPU = 0
	}
	if cfg.FailureThreshold <= 0 {
		cfg.FailureThreshold = 2
	}
	if cfg.FailureCooldownS <= 0 {
		cfg.FailureCooldownS = 300
	}
	if cfg.TransientCooldownS <= 0 {
		cfg.TransientCooldownS = defaultTransientCooldownS
	}
	if cfg.HealthDebounce <= 0 {
		cfg.HealthDebounce = 3
	}
	if cfg.HealthDebounceIntervalMS <= 0 {
		cfg.HealthDebounceIntervalMS = 1000
	}
	for name, roots := range cfg.AllowedRoots {
		cleaned := roots[:0]
		for _, r := range roots {
			if r = strings.TrimSpace(r); r != "" {
				cleaned = append(cleaned, filepath.Clean(r))
			}
		}
		cfg.AllowedRoots[name] = cleaned
	}
	if cfg.LocalBin == "" {
		cfg.LocalBin = "/usr/local/bin/pi"
	}
}

// Config 返回只读配置副本。
func (r *Router) Config() Config {
	if r == nil {
		return Config{}
	}
	return r.cfg
}

// Reload 从文件重新加载配置并换掉当前 cfg，同时清空健康缓存、失败冷却
// 计数与复用的 HTTP 客户端（token 改了也要生效）。调用方（dash Settings
// 保存）负责先落盘；加载失败时保持原配置不变并返回错误。
// Collector 持有 *Router 指针，换 cfg 不用重建 Collector。
func (r *Router) Reload(path string) error {
	nr, err := Load(path)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = nr.cfg
	r.cache = map[string]cached{}
	r.failures = map[string]failureState{}
	r.debounce = map[string]*healthState{}
	r.clients = map[string]*client.Client{}
	r.emptyLogged = map[string]bool{}
	return nil
}

// ordered 返回按优先级降序排列的后端。
func (r *Router) ordered() []client.Backend {
	bs := append([]client.Backend(nil), r.cfg.Backends...)
	sort.SliceStable(bs, func(i, j int) bool { return bs[i].Priority > bs[j].Priority })
	// 同 endpoint 别名折叠为一候选：台数/饱和/拒绝段按端点计，
	// 不按 backends.json 条目计（见 alias.go）。
	return foldAliases(bs)
}

// channelHealthGate is one read-only snapshot of channel-health config/state
// for a single routing decision. It is nil when the gate is disabled.
type channelHealthGate struct {
	cfg             *channelhealth.Config
	state           *channelhealth.StateFile
	unmapped        string
	lookup          func(string) (string, bool)
	now             time.Time
	err             string
	mode            string
	cutoverAtMS     int64
	decisionLogPath string
	checked         int
	wouldDeny       int
	denied          int
}

// newChannelHealthGate loads the gate inputs once per routing decision. It
// never probes and never takes the channel-health state write lock.
func (r *Router) newChannelHealthGate(now time.Time) *channelHealthGate {
	hc := r.cfg.ChannelHealth
	if hc == nil || !hc.Enabled {
		return nil
	}
	g := &channelHealthGate{unmapped: hc.Unmapped, lookup: os.LookupEnv, now: now.UTC()}
	if strings.EqualFold(strings.TrimSpace(hc.Mode), "shadow") {
		g.mode = "shadow"
		g.cutoverAtMS = hc.EffectiveCutoverMS(g.now)
	} else {
		g.mode = "enforce"
	}
	cfg, _, err := channelhealth.LoadConfig(hc.ConfigPath)
	if err != nil {
		g.err = "config_error"
		g.decisionLogPath = channelHealthDecisionLogPath(hc, "")
		return g
	}
	g.cfg = cfg
	statePath := hc.StatePath
	if statePath == "" {
		statePath = cfg.EffectiveStatePath()
	}
	g.decisionLogPath = channelHealthDecisionLogPath(hc, statePath)
	st, err := channelhealth.LoadState(statePath)
	if err != nil {
		// Missing/unreadable state is UNKNOWN: allow, never kill-all.
		g.err = "state_error"
		g.state = &channelhealth.StateFile{Version: 1, Channels: map[string]*channelhealth.ChannelState{}}
		return g
	}
	g.state = st
	return g
}

// channelHealthDecisionLogPath resolves the decision-log true-row sink:
// explicit config, then BRIDGE_CHANNEL_HEALTH_DECISION_LOG, then next to the
// state file. Empty only when no anchor exists (config error, no state path).
func channelHealthDecisionLogPath(hc *ChannelHealthConfig, statePath string) string {
	if p := strings.TrimSpace(hc.DecisionLogPath); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("BRIDGE_CHANNEL_HEALTH_DECISION_LOG")); p != "" {
		return p
	}
	if strings.TrimSpace(statePath) != "" {
		return filepath.Join(filepath.Dir(statePath), channelhealth.DefaultDecisionLogName)
	}
	return ""
}

// logDecision lands one decision-log true row. A write failure is logged,
// never fatal to routing.
func (g *channelHealthGate) logDecision(b client.Backend, d channelhealth.GateDecision, action string) {
	if g == nil || g.decisionLogPath == "" {
		return
	}
	rec := channelhealth.DecisionLogRecord{
		GeneratedAtMS:  g.now.UnixMilli(),
		Channel:        d.Channel,
		Backend:        b.Name,
		Classification: string(d.Classification),
		ErrorClass:     string(d.ErrorClass),
		Action:         action,
		Reason:         d.Reason,
		Mode:           g.mode,
		CutoverAtMS:    g.cutoverAtMS,
	}
	if err := channelhealth.AppendDecisionLog(g.decisionLogPath, rec); err != nil {
		Logf("router: channel-health decision log append failed: %v", err)
	}
}

// allow returns whether backend b may enter the candidate set plus the gate
// decision detail (reason/classification/error class) for dispatch logging.
// A nil gate (disabled) always allows. In shadow mode a denial is logged with
// its reason and the cutover deadline but the backend is still allowed, so
// routing stays unchanged until the outlet is reached; after the deadline the
// same decision is enforced.
func (g *channelHealthGate) allow(b client.Backend) (bool, channelhealth.GateDecision) {
	if g == nil {
		return true, channelhealth.GateDecision{Allow: true}
	}
	g.checked++
	d := g.decide(b)
	if d.Allow {
		return true, d
	}
	if g.shadowActive() {
		g.wouldDeny++
		Logf("router: channel-health shadow would deny backend %s: %s (cutover_at_ms=%d)", b.Name, d.Reason, g.cutoverAtMS)
		g.logDecision(b, d, "shadow_would_deny")
		return true, d
	}
	g.denied++
	g.logDecision(b, d, "deny")
	return false, d
}

// shadowActive reports whether this decision is still inside the bounded
// shadow window. At or after the cutover the gate enforces.
func (g *channelHealthGate) shadowActive() bool {
	return g != nil && g.mode == "shadow" && g.now.UnixMilli() < g.cutoverAtMS
}

// logShadowSummary records one routing decision's consumption evidence: a
// decision-log summary true row in both modes (checked/would_deny/denied),
// plus the shadow Logf line. It never writes channel-health state.
func (g *channelHealthGate) logShadowSummary() {
	if g == nil || g.checked == 0 {
		return
	}
	if g.mode == "shadow" {
		Logf("router: channel-health shadow summary: checked=%d would_deny=%d cutover_at_ms=%d enforced=%t",
			g.checked, g.wouldDeny, g.cutoverAtMS, g.now.UnixMilli() >= g.cutoverAtMS)
	}
	if g.decisionLogPath == "" {
		return
	}
	rec := channelhealth.DecisionLogRecord{
		GeneratedAtMS: g.now.UnixMilli(),
		Action:        "summary",
		Reason:        g.err,
		Mode:          g.mode,
		CutoverAtMS:   g.cutoverAtMS,
		Checked:       g.checked,
		WouldDeny:     g.wouldDeny,
		Denied:        g.denied,
	}
	if err := channelhealth.AppendDecisionLog(g.decisionLogPath, rec); err != nil {
		Logf("router: channel-health decision log append failed: %v", err)
	}
}

func (g *channelHealthGate) decide(b client.Backend) channelhealth.GateDecision {
	if g.err == "config_error" {
		// Broken config is UNKNOWN, not evidence against any backend.
		return channelhealth.GateDecision{
			Allow: true, Channel: strings.TrimSpace(b.ChannelID),
			Reason: g.err, Classification: channelhealth.ClassNoData,
			ErrorClass: channelhealth.ClassNoData.ErrorClass(),
		}
	}
	id := strings.TrimSpace(b.ChannelID)
	if id == "" {
		for _, ch := range g.cfg.Channels {
			if backendname.Equal(ch.ID, b.Name) {
				id = ch.ID
				break
			}
		}
	}
	if id == "" {
		// Unmapped is UNKNOWN and allows by default; only an explicit
		// unmapped="deny" kills an unmapped backend.
		if strings.EqualFold(strings.TrimSpace(g.unmapped), "deny") {
			return channelhealth.GateDecision{
				Channel: b.Name,
				Reason:  "unmapped_backend", Classification: channelhealth.ClassNoData,
				ErrorClass: channelhealth.ClassNoData.ErrorClass(),
			}
		}
		return channelhealth.GateDecision{
			Allow: true, Channel: b.Name, Reason: "unmapped_backend",
			Classification: channelhealth.ClassNoData,
			ErrorClass:     channelhealth.ClassNoData.ErrorClass(),
		}
	}
	return channelhealth.GateDetailed(g.cfg, g.state, id, g.now, g.lookup)
}

// probeDebounced 在一次 healthy() 判定内连续探测后端至多 attempts 次。
// 单次失败只记一次告警（Logf）并立即重探；任一次成功即返回成功结果；
// 全部失败才返回失败结果。重试间隔内若调用方 ctx 已到期，立即返回失败，
// 本次判定的总耗时因此受调用方超时约束（如 sched why 的 10s）。
func (r *Router) probeDebounced(ctx context.Context, b client.Backend, attempts int, interval time.Duration) (client.Health, bool) {
	var h client.Health
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return client.Health{OK: false, Name: b.Name, ErrText: ctx.Err().Error()}, false
			case <-time.After(interval):
			}
		}
		hctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		h = r.clientFor(b).Health(hctx)
		cancel()
		if h.OK {
			return h, true
		}
		if sched.IsEmptyBackendReason(h.ErrText) {
			// 空载是确定状态，去抖重探只会白等间隔；立即返回，
			// 机器行由 healthy() 的空载分支打（empty_backend_skip）。
			return h, false
		}
		Logf("health probe %s failed (attempt %d/%d): %s", b.Name, i+1, attempts, h.ErrText)
	}
	return h, false
}

// healthy 返回后端可用性，带 TTL 缓存，避免每个会话都打一次健康检查。
//
// 去抖（2026-11-25 Colab 掉线 P1）：单次探测失败不再立刻判 unhealthy——
// 一次判定内连续探测 HealthDebounce 次（默认 3），单次失败只记一次告警
// 并立即重探，全部失败才判 unhealthy；已被标 unhealthy 的后端，恢复时
// 也要连续 HealthDebounce 次成功才标回 healthy。一次判定内完成去抖，
// 所以一次性进程（acp-remote 预检、bridge sched why，每次新建 Router）
// 同样生效；真故障的代价只是本次判定多等 (N-1)×(4s 单次超时+间隔)。
func (r *Router) healthy(ctx context.Context, b client.Backend) (client.Health, bool) {
	if b.Local {
		return client.Health{OK: true, Name: b.Name, Session: true, MaxJobs: b.MaxConcurrent}, true
	}
	now := time.Now()
	r.mu.Lock()
	// 失败冷却：连续失败达到阈值后，冷却期内直接判不健康、跳过探测。
	if h, cooling := r.cooldownHealthLocked(b.Name, now); cooling {
		r.mu.Unlock()
		return h, false
	}
	if c, ok := r.cache[b.Name]; ok && time.Since(c.at) < time.Duration(r.cfg.HealthTTLS)*time.Second {
		r.mu.Unlock()
		return c.h, c.h.OK
	}
	attempts := r.debounceAttempts()
	interval := r.debounceInterval()
	r.mu.Unlock()

	h, ok := r.probeDebounced(ctx, b, attempts, interval)

	r.mu.Lock()
	defer r.mu.Unlock()
	if ok {
		if st := r.debouncedStateLocked(b.Name); st.unhealthy {
			// 恢复去抖：本次成功只计一次，仍报 unhealthy（带恢复进度），
			// 且不写成功缓存——否则下次调用命中缓存会跳过计数。
			st.okStreak++
			if st.okStreak < attempts {
				return client.Health{OK: false, Name: b.Name, ErrText: fmt.Sprintf("recovering: %d/%d ok", st.okStreak, attempts)}, false
			}
			st.unhealthy = false
			st.okStreak = 0
		}
		r.cache[b.Name] = cached{h: h, at: time.Now()}
		delete(r.failures, b.Name)
		delete(r.emptyLogged, b.Name)
		return h, true
	}
	// relay 空载（503 无 body、无执行端注册）是供给状态不是候选故障
	// （F 集成 2026-12-24，分类单点 sched.IsEmptyBackendReason）：
	// 不进失败计数、不触发 cooldown、不标去抖 unhealthy（执行端一
	// 注册下轮探活即恢复，不等恢复去抖）；选择层据此跳过换候选。
	// 机器行每空载期一行，waited_ms=0 表示入队前跳过未烧排队预算。
	if sched.IsEmptyBackendReason(h.ErrText) {
		delete(r.cache, b.Name)
		if st := r.debouncedStateLocked(b.Name); st.unhealthy {
			st.unhealthy = false
			st.okStreak = 0
		}
		if r.emptyLogged == nil {
			r.emptyLogged = map[string]bool{}
		}
		if !r.emptyLogged[b.Name] {
			r.emptyLogged[b.Name] = true
			Logf("empty_backend_skip endpoint=%s failure_class=empty_backend error_code=empty_backend waited_ms=0", b.Name)
		}
		return h, false
	}
	// 断联即时感知：失败不缓存，下一次探测必定重来。
	// 这样执行端掉线后，最多一个探测周期就会被判空载并回落本地，
	// 不会因缓存了失败/成功状态而把会话继续压给已断联的挂载。
	// 注意：这里的“失败”是判定内 N 次连续探测全败，冷却计数按“次判定”
	// 累加（见 noteFailureLocked），语义与改动前一致，只是每次判定
	// 本身已经过去抖。
	delete(r.cache, b.Name)
	st := r.debouncedStateLocked(b.Name)
	st.unhealthy = true
	st.okStreak = 0
	r.noteFailureLocked(b.Name, h.ErrText, time.Now())
	return h, false
}

// cooldownHealthLocked 合成失败冷却期的健康值。第二个返回值表示“正处于
// 冷却期”（调用方要跳过探测）。调用方必须持有 r.mu。
//
// 抽出来是为了让“不发起探测、只读缓存”的路径（AllDue 的非到点后端）与
// healthy 的冷却判定完全一致：否则面板上同一个后端会因为走哪条路径而
// 一个显示冷却错误、一个显示缓存里的旧值。
func (r *Router) cooldownHealthLocked(name string, now time.Time) (client.Health, bool) {
	fs, ok := r.failures[name]
	if !ok || fs.cooldownUntil.IsZero() || !now.Before(fs.cooldownUntil) {
		return client.Health{}, false
	}
	errText := "failure cooldown until " + fs.cooldownUntil.Format(time.RFC3339)
	if fs.lastErr != "" {
		errText = fs.lastErr + " (" + errText + ")"
	}
	return client.Health{OK: false, Name: name, ErrText: errText}, true
}

// ResetFailures 清掉某个后端的失败计数与冷却，同时清去抖标记。
//
// 只给“显式重试循环”用（preflight.Wait 每轮本来就会清健康缓存重探，
// 冷却不应把它堵死）；一次性的选路决策不调它，冷却在那里正常生效。
// 去抖标记同理：Wait 每轮都是有意的重新探测，恢复不应被“连续 N 次 ok”拖住。
func (r *Router) ResetFailures(name string) {
	r.mu.Lock()
	delete(r.failures, name)
	delete(r.debounce, name)
	delete(r.emptyLogged, name)
	r.mu.Unlock()
}

// IsTransientDisconnect 判断一次失败是否属于“后端级瞬断”：WebSocket
// 1006 异常关闭（abnormal closure / unexpected EOF）这类传输层瞬间断开。
//
// 依据是 Colab 掉线调查 §2.1：30 次 ws 1006 全部成簇出现（同一后端多会话
// 毫秒级同死），是共享传输通道闪断，不是单个会话或后端本身坏掉。
// 这类失败只配短冷却（见 noteFailureLocked），不计入 FailureThreshold。
//
// 注意：只放宽这一类。403、资源不足、健康检查持续失败、租约丢失等
// “真正的后端错误”不在此列，仍走阈值 + 300s 长冷却。
func IsTransientDisconnect(errText string) bool {
	s := strings.ToLower(errText)
	return strings.Contains(s, "1006") ||
		strings.Contains(s, "abnormal closure") ||
		strings.Contains(s, "unexpected eof")
}

// noteFailureLocked 记录一次探测失败；调用方须持有 r.mu。
// 达到阈值后进入冷却（固定时长，与 Colab 的指数退避不同：通用后端
// 不应因一次长抖动被越罚越久）。
//
// 瞬断（IsTransientDisconnect 为真）不计入连续失败计数，只给
// TransientCooldownS 的短冷却：一次 ws 1006 集群失败不应让后端
// 5 分钟不可用；短冷却到期后下一次探测即恢复。反复瞬断只会不断
// 刷新短冷却窗口，不会累积成长冷却；真正坏掉的后端（持续报 403 等
// 硬错误）仍按阈值进入长冷却。
func (r *Router) noteFailureLocked(name string, errText string, now time.Time) {
	threshold := r.cfg.FailureThreshold
	if threshold <= 0 {
		threshold = 2
	}
	cooldown := r.cfg.FailureCooldownS
	if cooldown <= 0 {
		cooldown = 300
	}
	if r.failures == nil {
		r.failures = map[string]failureState{}
	}
	fs := r.failures[name]
	if errText != "" {
		fs.lastErr = errText
	}
	if IsTransientDisconnect(errText) {
		transient := r.cfg.TransientCooldownS
		if transient <= 0 {
			transient = defaultTransientCooldownS
		}
		fs.cooldownUntil = now.Add(time.Duration(transient) * time.Second)
		r.failures[name] = fs
		return
	}
	fs.count++
	if fs.count >= threshold {
		fs.cooldownUntil = now.Add(time.Duration(cooldown) * time.Second)
	}
	r.failures[name] = fs
}

// clientFor 返回后端复用的 HTTP 客户端（懒初始化，兼容零值 Router）。
func (r *Router) clientFor(b client.Backend) *client.Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clients == nil {
		r.clients = make(map[string]*client.Client)
	}
	if c := r.clients[b.Name]; c != nil {
		return c
	}
	c := client.New(b)
	r.clients[b.Name] = c
	return c
}

// capacity 返回用于容量判断的（已用, 上限）。
//
// 会话看 sessions/max_sessions：执行端把长驻会话与一次性任务分开计槽后，
// 4 个空闲 pi 会话不会再被判成「4/4 饱和」而把新会话赶回本机。
// 旧版本执行端不报这两项，退回 jobs 口径，行为不变。
func capacity(h client.Health, needSession bool) (int64, int) {
	if needSession && h.MaxSessions > 0 {
		return h.Sessions, h.MaxSessions
	}
	return h.Active, h.MaxJobs
}

func saturated(h client.Health, needSession bool) bool {
	active, limit := capacity(h, needSession)
	return limit > 0 && active >= int64(limit)
}

// Pick 选出第一个可用后端（旧接口，等价于 EstMB=0 的 PickFor）。
func (r *Router) Pick(ctx context.Context, needSession bool) (client.Backend, client.Health, error) {
	return r.PickFor(ctx, Request{NeedSession: needSession})
}

// PickFor 选出第一个可用后端；EstMB>0 时额外做内存/负载准入。
func (r *Router) PickFor(ctx context.Context, req Request) (client.Backend, client.Health, error) {
	cands := r.CandidatesFor(ctx, req)
	if len(cands) > 0 {
		b := cands[0]
		h, _ := r.healthy(ctx, b)
		return b, h, nil
	}
	if r.cfg.FallbackLocal {
		for _, b := range r.ordered() {
			if b.Local {
				return b, client.Health{OK: true, Name: b.Name}, nil
			}
		}
	}
	return client.Backend{}, client.Health{}, client.ErrNoBackend
}

// Candidates 返回按优先级排序的可用后端列表（旧接口）。
func (r *Router) Candidates(ctx context.Context, needSession bool) []client.Backend {
	return r.CandidatesFor(ctx, Request{NeedSession: needSession})
}

type probeResult struct {
	h                 client.Health
	ok                bool
	channelHealth     channelhealth.GateDecision
	channelHealthDeny bool
}

// rowFromProbe preserves the channel-health gate detail on the row returned to
// preflight/status, so dispatch rejections can report the classification and
// transient/permanent error class instead of a generic relay failure.
func rowFromProbe(b client.Backend, pr probeResult) Row {
	row := Row{Backend: b, Health: pr.h, OK: pr.ok}
	if pr.channelHealthDeny {
		row.ChannelHealthDenied = true
		row.ChannelHealthReason = pr.channelHealth.Reason
		row.ChannelHealthClassification = string(pr.channelHealth.Classification)
		row.ChannelHealthErrorClass = string(pr.channelHealth.ErrorClass)
	}
	return row
}

// probeAll 并发探测一批后端。健康探测是纯网络等待，串行时 3 个黑洞后端
// 会把一次路由决策拖到 3×4s；shim 还会紧接着调用 QueuedCandidatesFor，
// 再串行重复一遍。结果按输入下标返回，调用方不再二次探测失败后端。
func (r *Router) probeAll(ctx context.Context, bs []client.Backend) []probeResult {
	out := make([]probeResult, len(bs))
	// Single consumption point: the read-only channel-health gate runs before
	// any transport probe. Denied backends get a synthetic unhealthy result and
	// are never dialed; allowed backends keep the existing concurrent probing.
	gate := r.newChannelHealthGate(time.Now())
	probeIdx := make([]int, 0, len(bs))
	probeBs := make([]client.Backend, 0, len(bs))
	for i, b := range bs {
		if ok, decision := gate.allow(b); !ok {
			out[i] = probeResult{
				h:                 client.Health{OK: false, Name: b.Name, ErrText: "channel-health: " + decision.Reason},
				channelHealth:     decision,
				channelHealthDeny: true,
			}
			Logf("router: backend %s skipped: channel-health %s", b.Name, decision.Reason)
			continue
		}
		probeIdx = append(probeIdx, i)
		probeBs = append(probeBs, b)
	}
	var wg sync.WaitGroup
	for j := range probeBs {
		j := j
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, ok := r.healthy(ctx, probeBs[j])
			out[probeIdx[j]] = probeResult{h: h, ok: ok}
		}()
	}
	wg.Wait()
	gate.logShadowSummary()
	return out
}

// routingOf 返回本次请求生效的分流策略；nil 等价于零值（priority、无 Order）。
func routingOf(req Request) sched.RoutingPolicy {
	if req.Routing == nil {
		return sched.RoutingPolicy{Mode: sched.RoutingModePriority, BalanceMetric: sched.BalanceMetricScore}
	}
	return *req.Routing
}

// RoutingTier 返回后端在 Order 中的层级；未列出的排最后（Order 长度）。
// preflight 与 CandidatesFor 共用同一分层，保证两处选端结果一致。
func RoutingTier(order []string, name string) int {
	for i, n := range order {
		if backendname.Equal(n, name) {
			return i
		}
	}
	return len(order)
}

// BalanceKey 返回 balance 模式下的排序键（越大越优先）；priority 模式下
// 等价于 score()。score 口径沿用 score()；sessions 口径取会话占用率的
// 负值（越空越优先）；load 口径取每核负载的负值（越闲越优先）。
func (r *Router) BalanceKey(b client.Backend, h client.Health, req Request) float64 {
	switch routingOf(req).BalanceMetric {
	case sched.BalanceMetricSessions:
		if h.MaxSessions > 0 {
			return -float64(h.Sessions) / float64(h.MaxSessions)
		}
		return -float64(h.Sessions)
	case sched.BalanceMetricLoad:
		if h.CPU > 0 {
			return -h.Load1 / float64(h.CPU)
		}
		return -h.Load1
	default:
		return r.score(b, h, req)
	}
}

// CandidatesFor 返回可用后端。EstMB>0 时按「余量/负载/优先级」排序，
// 并在内存不足时跳过该后端；旧执行端没有资源字段，行为与原来一致。
//
// Routing 语义：
//   - Order 非空时即为候选集全集：未列出的后端不参与派发（也不参与
//     排队）；Order 为空时按 backends.json 的 priority 排序（全部参与）。
//   - priority + Order：Order 分层先于负载打分（同层内 EstMB>0 时再按
//     score 排），修复“priority 在 EstMB>0 时几乎失效”的问题；
//     Order 为空且 EstMB==0 时保持纯 priority 序。
//   - balance：全体按 BalanceMetric 打分；local 默认不参与均衡
//     （除非 IncludeLocal=true），只做兜底；Order 只过滤远端后端。
func (r *Router) CandidatesFor(ctx context.Context, req Request) []client.Backend {
	req.Require = execcap.ResolveRequirement(req.Require)
	rp := routingOf(req)
	dynamic := rp.DynamicEnabled()
	balance := rp.IsBalance()
	reqTier, err := envsep.ParseTier(req.EnvTier)
	if err != nil {
		return nil // 非法分级 fail-closed，不匹配任何后端
	}
	var eligible []client.Backend
	for _, b := range r.ordered() {
		bTier, err := envsep.ParseTier(b.EnvTier)
		if err != nil || bTier != reqTier {
			continue // 环境分级隔离：普通 lane 与回测执行端互不串用
		}
		if req.NeedSession && !b.Session {
			continue
		}
		if !req.NeedSession && !b.Exec {
			continue
		}
		if balance && b.Local && !rp.IncludeLocalEnabled() {
			continue // balance 模式下本地默认不参与，只做兜底
		}
		if len(rp.Order) > 0 && orderIndexFor(rp, b) < 0 &&
			(!dynamic || (len(rp.DynamicPoolsNormalized()) > 0 &&
				!rp.DynamicPoolApplied(sched.DynamicSource(b.Kind, ""), b.Local))) {
			continue // Order 白名单（别名感知 orderIndexFor）：全池动态豁免；单池 applied 只有池成员豁免
		}
		if !sched.CanaryAllows(b.Canary) {
			Logf("router: backend %s skipped: canary=%q not passed", b.Name, b.Canary)
			continue // canary 未 PASS 的执行端不进入候选集（不是打分降权）
		}
		if !onlyMatchesBackend(req.Only, b) {
			continue // 显式钉住的后端：其余后端连探活都不做
		}
		eligible = append(eligible, b)
	}
	probes := r.probeAll(ctx, eligible)
	var out []routingCandidate
	for i, b := range eligible {
		h, ok := probes[i].h, probes[i].ok
		// 只有“探测成功但已饱和”才立刻重探一次：容量可能在探测后释放。
		// 先前失败的后端不重探，否则串行第二遍会把并发探测省下的时间又赔回去。
		if ok && saturated(h, req.NeedSession) {
			r.Invalidate(b.Name)
			h, ok = r.healthy(ctx, b)
		}
		if !ok || saturated(h, req.NeedSession) {
			continue
		}
		if !r.resourceFits(h, req) {
			continue
		}
		// P0：adapter 路径准入。不通过的后端直接跳过、不进入候选，
		// 也不消耗该后端的失败计数（这里不碰 r.failures），避免
		// “放进来、远端工件准备才 403、还触发冷却”（trace a2d919bf）。
		if !r.adapterFitsFor(b, h, req.AdapterPath) {
			Logf("router: backend %s skipped: adapter %s outside allowed roots", b.Name, req.AdapterPath)
			continue
		}
		if ok, reason := execcap.Match(b.EffectiveCapability(h), req.Require); !ok {
			Logf("router: backend %s skipped: %s", b.Name, reason)
			continue
		}
		out = append(out, routingCandidate{b: b, h: h, score: r.score(b, h, req), key: r.BalanceKey(b, h, req)})
	}
	var bs []client.Backend
	if dynamic {
		bs = r.dynamicOrder(out, rp, req)
		logManifestShadow(out, bs, req)
		return bs
	}
	switch {
	case balance:
		sort.SliceStable(out, func(i, j int) bool { return out[i].key > out[j].key })
	case len(rp.Order) > 0:
		sort.SliceStable(out, func(i, j int) bool {
			ti, tj := routingTierFor(rp.Order, out[i].b), routingTierFor(rp.Order, out[j].b)
			if ti != tj {
				return ti < tj
			}
			if req.EstMB > 0 {
				return out[i].score > out[j].score
			}
			return false
		})
	case req.EstMB > 0:
		sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	}
	bs = make([]client.Backend, 0, len(out))
	for _, x := range out {
		bs = append(bs, x.b)
	}
	logManifestShadow(out, bs, req)
	return bs
}

// dynamicOrder 是动态候选/打分的排序入口：候选集已经由准入决定，这里只
// 按可解释分数排序，并把每台执行端的输入、分项、UNKNOWN/降权原因写进
// 决策日志；同时输出旧逻辑的 shadow 决策，便于灰度期逐条比对。
func (r *Router) dynamicOrder(out []routingCandidate, rp sched.RoutingPolicy, req Request) []client.Backend {
	if len(out) == 0 {
		return nil
	}
	now := time.Now()
	inputs := make([]sched.DynamicInput, 0, len(out))
	for i, x := range out {
		failures, cooldown, _ := r.FailureSnapshot(x.b.Name)
		cooldownUnix := int64(0)
		if !cooldown.IsZero() && cooldown.After(now) {
			cooldownUnix = cooldown.Unix()
		}
		remaining := int64(-1)
		if x.h.LeaseExpiresAt > 0 {
			remaining = x.h.LeaseExpiresAt - now.Unix()
		}
		inputs = append(inputs, sched.DynamicInput{
			Index:           i,
			Name:            x.b.Name,
			Source:          sched.DynamicSource(x.b.Kind, x.h.RuntimeKind),
			Local:           x.b.Local,
			Priority:        x.b.Priority,
			OrderIndex:      orderIndexFor(rp, x.b),
			CPUCores:        x.h.CPU,
			MemTotalMB:      x.h.MemTotalMB,
			MemAvailMB:      x.h.MemAvailMB,
			MemBudgetMB:     cgroupHeadroom(x.h),
			Load1:           x.h.Load1,
			Sessions:        x.h.Sessions,
			MaxSessions:     x.h.MaxSessions,
			FreeSessions:    x.h.FreeSessions,
			EstMB:           req.EstMB,
			UptimeS:         x.h.UptimeS,
			LeaseRemainingS: remaining,
			Failures:        failures,
			CooldownUntil:   cooldownUnix,
			SpawnSuccess:    -1,
			OS:              x.h.OS,
			AdapterFits:     true,
		})
	}
	if pools := rp.DynamicPoolsNormalized(); len(pools) > 0 {
		// 单池 applied：legacy 序先算（池成员未列入 order 时排最后层，
		// 不被白名单删掉），池内动态重排回填，非池位置逐字不变。
		legacy := legacyOrderCandidates(out, rp, req.EstMB > 0)
		byIndex := make(map[int]sched.DynamicInput, len(inputs))
		for _, in := range inputs {
			byIndex[in.Index] = in
		}
		legacyInputs := make([]sched.DynamicInput, 0, len(legacy))
		for _, x := range legacy {
			for i := range out {
				if out[i].b.Name == x.b.Name {
					legacyInputs = append(legacyInputs, byIndex[i])
					break
				}
			}
		}
		applied := sched.ApplyDynamicPools(legacyInputs, pools, now.Unix())
		applied.LogApplied(Logf)
		bs := make([]client.Backend, 0, len(applied.Order))
		for _, idx := range applied.Order {
			bs = append(bs, out[idx].b)
		}
		return bs
	}
	decisions := sched.RankDynamic(inputs, now.Unix())
	for _, d := range decisions {
		Logf("%s", d.Line())
	}
	dispatched := sched.DynamicDispatchable(decisions)
	old := oldShadowOrder(out, rp, req.EstMB > 0)
	newNames := sched.DynamicNames(dispatched)
	Logf("DYN-SHADOW order=%v old=%v new=%v changed=%v", rp.Order, old, newNames, !sameNames(old, newNames))
	bs := make([]client.Backend, 0, len(dispatched))
	for _, d := range dispatched {
		bs = append(bs, out[d.Input.Index].b)
	}
	return bs
}

// oldShadowOrder 复现旧 CandidatesFor 的排序（含 order 白名单过滤），只用于
// 动态模式的 shadow 日志，不参与真实决策。
// legacyOrderCandidates 按旧固定序规则排序（不做白名单过滤）：balance 按
// key、order 分层（未列出排最后层，别名感知 routingTierFor）、EstMB 时层内按 score。
func legacyOrderCandidates(out []routingCandidate, rp sched.RoutingPolicy, hasEst bool) []routingCandidate {
	kept := append([]routingCandidate(nil), out...)
	switch {
	case rp.IsBalance():
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].key > kept[j].key })
	case len(rp.Order) > 0:
		sort.SliceStable(kept, func(i, j int) bool {
			ti, tj := routingTierFor(rp.Order, kept[i].b), routingTierFor(rp.Order, kept[j].b)
			if ti != tj {
				return ti < tj
			}
			if hasEst {
				return kept[i].score > kept[j].score
			}
			return false
		})
	case hasEst:
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].score > kept[j].score })
	}
	return kept
}

func oldShadowOrder(out []routingCandidate, rp sched.RoutingPolicy, hasEst bool) []string {
	kept := make([]routingCandidate, 0, len(out))
	for _, x := range out {
		if len(rp.Order) > 0 && orderIndexFor(rp, x.b) < 0 {
			continue
		}
		kept = append(kept, x)
	}
	kept = legacyOrderCandidates(kept, rp, hasEst)
	names := make([]string, 0, len(kept))
	for _, x := range kept {
		names = append(names, x.b.Name)
	}
	return names
}

func sameNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// FailureSnapshot 返回某后端当前连续失败计数、冷却截止与最近错误，供动态
// 打分把“实测不稳定”作为降权输入（读锁快照，不发起探测）。
func (r *Router) FailureSnapshot(name string) (count int, cooldownUntil time.Time, lastErr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fs := r.failures[name]
	return fs.count, fs.cooldownUntil, fs.lastErr
}

// resourceFits 判断执行端能否立即接一个 EstMB 的会话。
//
// host 与 cgroup 两本账分开：MemAvailable 里留 RemoteReserveMB 给同机其他
// workload；cgroup 的 high/max 是硬约束，只留 64MB 启动抖动。
func (r *Router) resourceFits(h client.Health, req Request) bool {
	if req.EstMB <= 0 || !hasResource(h) {
		return true
	}
	reserve := r.cfg.RemoteReserveMB
	safety := r.cfg.MemSafety
	if safety < 1 {
		safety = 1.0
	}
	host, cg := h.MemAvailMB, cgroupHeadroom(h)
	need := int64(float64(req.EstMB) * safety)
	if host > 0 && (host-reserve <= 0 || host-reserve < need) {
		return false
	}
	if cg > 0 && cg < need {
		return false
	}
	if r.cfg.MaxLoadPerCPU > 0 && h.CPU > 0 && h.Load1 > float64(h.CPU)*r.cfg.MaxLoadPerCPU {
		return false
	}
	return true
}

func hasResource(h client.Health) bool {
	return h.MemTotalMB > 0 || h.MemAvailMB > 0 || h.MemHighMB > 0 || h.MemMaxMB > 0
}

// cgroupHeadroom 返回执行端 cgroup 到 high（未设置则 max）的余量。
//
// 返回 0 表示"没有可用的 cgroup 约束"，调用方只按宿主 MemAvailable 判。
// 两份调用（resourceFits/score）以前各抄一遍减法，且默认把 cgroup 视为有约束；
// 执行端 cgroup 读不到时 mem_working_mb 是假的 0，减出来等于满额余量——把
// "未知"当成"无约束"。这里统一：显式报 cgroup_readable=false 或一个限制都没
// 设时都返回 0，绝不拿不可信的 working 去减。
// CgroupHeadroom 暴露 cgroup 余量计算，供 preflight 动态打分复用同一口径。
func CgroupHeadroom(h client.Health) int64 { return cgroupHeadroom(h) }

func cgroupHeadroom(h client.Health) int64 {
	if h.CgroupReadable != nil && !*h.CgroupReadable {
		return 0
	}
	var limit int64
	switch {
	case h.MemHighMB > 0:
		limit = h.MemHighMB
	case h.MemMaxMB > 0:
		limit = h.MemMaxMB
	default:
		return 0
	}
	cg := limit - h.MemWorkingMB
	if cg < 0 {
		cg = 0
	}
	return cg
}

// AdapterFits 报告 adapterPath 是否在后端 b 的 allowed roots 内，供
// preflight 与选路共用同一套路径判断（与 ResourceFits 的暴露方式一致）。
// 调用方尚未接线传 adapter 时（AdapterPath 为空）或该后端未配置
// AllowedRoots 时返回 true（fail-open，服务端 resolvePath 仍是最终防线）。
func (r *Router) AdapterFits(b client.Backend, adapterPath string) bool {
	return r.adapterFitsFor(b, client.Health{}, adapterPath)
}

// AdapterFitsFor is AdapterFits with the executor health of this request. A
// Windows executor reports C:\... roots while the adapter is still spelled
// with control-plane Linux paths (/work/...); the path check must map into the
// executor's shape before comparing, exactly like acp-remote does at spawn.
func (r *Router) AdapterFitsFor(b client.Backend, h client.Health, adapterPath string) bool {
	return r.adapterFitsFor(b, h, adapterPath)
}

// CwdFits 报告 cwd 是否在后端 b 的 allowed_roots 内。语义与 AdapterFits
// 完全一致（同一套 resolvePath/pathWithin 前缀判断；未配置 roots 的后端
// fail-open）。本地执行用它把工作目录收进白名单：远端后端由执行端
// serve -roots 兜底，本地后端原本无任何 cwd 限制（runLocalExec 直接
// chdir），这里是本地侧的准入检查。
func (r *Router) CwdFits(b client.Backend, cwd string) bool {
	return r.adapterFitsFor(b, client.Health{}, cwd)
}

// adapterFits 是 AdapterFits 的实现：复用服务端 resolvePath
// （internal/server/server.go:486）的清洗与 allowed-roots 前缀判断逻辑。
//
//   - filepath.Clean：/work/ 与 /work 等价，/work/../work/x 归一化；
//   - 按路径组件比较（pathWithin），不是字符串前缀：/workx 不在 /work 内；
//   - 软链：resolveExistingPath 逐级展开已存在部分的软链（目标不存在也展开，
//     悬空软链不被当成普通不存在目录），软链环按 ELOOP 拒绝。
//     解析失败（软链环等）时 fail-closed，返回 false。
//   - 相对路径无法对应远端根目录，直接拒绝（服务端同样要求绝对路径）。
//
// 轻量：纯路径判断，只做本地 Lstat（远端路径通常不存在，直接按字面拼接，
// 不发网络、不读远端文件），每次建会话调用一次的开销可忽略。
//
// 局限：软链解析只看得到运行 router 的本机文件系统；远端独有的软链
// （本机不存在）在本层按字面路径判断，仍由服务端 resolvePath 在远端
// 执行时兜底拒绝。本层挡的是“配置即错”的情况（如 a2d919bf 的
// /opt/bridge/pi-acp-pkg/dist/index.js 发往只允许 /work 的 Colab）。
func (r *Router) adapterFits(b client.Backend, adapterPath string) bool {
	return r.adapterFitsFor(b, client.Health{}, adapterPath)
}

// adapterFitsFor is the path-shape-aware implementation. When the target is
// Windows (either health says so or its allowed roots are C:\...), the Linux
// adapter spelling is mapped through the same pathmap rules acp-remote uses,
// then compared as a case-insensitive Windows path. The local symlink walk is
// only meaningful for the control plane's own filesystem, so it is skipped for
// remote Windows roots.
func (r *Router) adapterFitsFor(b client.Backend, h client.Health, adapterPath string) bool {
	if adapterPath == "" {
		return true
	}
	roots := r.cfg.AllowedRoots[b.Name]
	if len(roots) == 0 {
		return true
	}
	win := pathmap.IsWindows(h.OS)
	if !win {
		for _, root := range roots {
			if remotepath.IsWindowsAbs(root) {
				win = true
				break
			}
		}
	}
	if win {
		return r.windowsAdapterFits(h, roots, adapterPath)
	}
	if !filepath.IsAbs(adapterPath) {
		return false
	}
	clean := filepath.Clean(adapterPath)
	resolved, err := resolveExistingPath(clean)
	if err != nil {
		return false
	}
	for _, root := range roots {
		rootResolved, err := resolveExistingPath(root)
		if err != nil {
			// 根目录本身此刻不可解析时退回字面值，避免把“暂时读不到”
			// 变成拒绝所有请求；候选路径仍然必须与字面根目录同前缀。
			rootResolved = root
		}
		if pathWithin(rootResolved, resolved) {
			return true
		}
	}
	return false
}

// windowsAdapterFits maps an adapter path into the executor's Windows shape
// and checks it against the backend's allowed roots. It uses WindowsRoot (the
// same function acp-remote uses for -cwd/-adapter) so the router and the spawn
// path cannot disagree about where the adapter will actually live.
func (r *Router) windowsAdapterFits(h client.Health, roots []string, adapterPath string) bool {
	tgt := pathmap.Target{Windows: true, Root: pathmap.WindowsRoot(h.ChildHome, r.cfg.PathMap)}
	mapped := pathmap.MapTarget(adapterPath, r.cfg.PathMap, tgt)
	if !remotepath.IsWindowsAbs(mapped) {
		return false
	}
	for _, root := range roots {
		rootWin := root
		if !remotepath.IsWindowsAbs(rootWin) {
			// Allowed roots may still be written in Linux spelling (e.g. /work)
			// for a Windows executor; map them the same way.
			rootWin = pathmap.MapTarget(root, r.cfg.PathMap, tgt)
		}
		if remotepath.IsWindowsAbs(rootWin) && windowsPathWithin(rootWin, mapped) {
			return true
		}
	}
	return false
}

// windowsPathWithin reports whether p equals root or is below it, comparing
// Windows paths case-insensitively and accepting either separator.
func windowsPathWithin(root, p string) bool {
	root = strings.TrimRight(remotepath.Clean(root), `\/`)
	p = strings.TrimRight(remotepath.Clean(p), `\/`)
	if strings.EqualFold(root, p) {
		return true
	}
	if len(p) <= len(root) || !strings.EqualFold(p[:len(root)], root) {
		return false
	}
	return p[len(root)] == '\\' || p[len(root)] == '/'
}

// resolveExistingPath 返回 p 的软链真实路径。p 的尾部可以尚不存在。
//
// 与 internal/server/server.go 的同名函数同一实现（router 不能 import
// server，会形成引入环，故移植；改动一处时请同步另一处）。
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
	resolved := string(filepath.Separator)
	rest := strings.Split(strings.TrimPrefix(abs, string(filepath.Separator)), string(filepath.Separator))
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
				resolved = string(filepath.Separator)
				targetParts = strings.Split(strings.TrimPrefix(target, string(filepath.Separator)), string(filepath.Separator))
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
// 与 internal/server/server.go 的同名函数同一实现。
func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

// Saturated 暴露槽位判定，供 preflight 生成“为什么没选它”的原因。
func (r *Router) Saturated(h client.Health, needSession bool) bool {
	return saturated(h, needSession)
}

// ResourceFits 暴露内存/负载准入，供 preflight 与选路共用同一套阈值。
func (r *Router) ResourceFits(h client.Health, req Request) bool {
	return r.resourceFits(h, req)
}

// ScoreFor 暴露候选打分，供 preflight 在有 EstMB 时按余量/负载排序。
func (r *Router) ScoreFor(b client.Backend, h client.Health, req Request) float64 {
	return r.score(b, h, req)
}

func (r *Router) score(b client.Backend, h client.Health, req Request) float64 {
	host, cg := h.MemAvailMB, cgroupHeadroom(h)
	usable := int64(0)
	if host > 0 {
		usable = host - r.cfg.RemoteReserveMB
	}
	if cg > 0 && (usable <= 0 || cg < usable) {
		usable = cg
	}
	ratio := 0.0
	if req.EstMB > 0 && usable > 0 {
		ratio = float64(usable) / float64(req.EstMB)
	}
	load := 0.0
	if h.CPU > 0 {
		load = h.Load1 / float64(h.CPU)
	}
	return ratio - 10*load + float64(b.Priority)/1000
}

// QueuedCandidates 返回健康但已饱和的远端后端（旧接口）。
func (r *Router) QueuedCandidates(ctx context.Context, needSession bool) []client.Backend {
	return r.QueuedCandidatesFor(ctx, Request{NeedSession: needSession})
}

// QueuedCandidatesFor 返回健康但槽位已满的远端后端。
// 内存已经不够的不要排队：排队等到槽位也不会变出内存。
// Order 非空时只对 Order 里的后端排队（未列出的后端不参与派发）。
func (r *Router) QueuedCandidatesFor(ctx context.Context, req Request) []client.Backend {
	req.Require = execcap.ResolveRequirement(req.Require)
	rp := routingOf(req)
	dynamic := rp.DynamicEnabled()
	var eligible []client.Backend
	for _, b := range r.ordered() {
		if b.Local {
			continue
		}
		if req.NeedSession && !b.Session {
			continue
		}
		if !req.NeedSession && !b.Exec {
			continue
		}
		if len(rp.Order) > 0 && orderIndexFor(rp, b) < 0 &&
			(!dynamic || (len(rp.DynamicPoolsNormalized()) > 0 &&
				!rp.DynamicPoolApplied(sched.DynamicSource(b.Kind, ""), b.Local))) {
			continue // Order 白名单（别名感知 orderIndexFor）：全池动态豁免；单池 applied 只有池成员豁免
		}
		if !sched.CanaryAllows(b.Canary) {
			continue // canary 未 PASS 的执行端也不进入排队
		}
		if !onlyMatchesBackend(req.Only, b) {
			continue // 与 CandidatesFor 一致：显式钉住时不探测其它后端
		}
		eligible = append(eligible, b)
	}
	probes := r.probeAll(ctx, eligible)
	var out []client.Backend
	for i, b := range eligible {
		h, ok := probes[i].h, probes[i].ok
		if !ok {
			continue // 不健康的不排队：排队也轮不到它
		}
		if ok, _ := execcap.Match(b.EffectiveCapability(h), req.Require); !ok {
			continue // 能力不匹配的不排队：等到槽位也跑不了
		}
		if saturated(h, req.NeedSession) && r.resourceFits(h, req) {
			out = append(out, b)
		}
	}
	return out
}

// Row 是状态表的一行（后端 + 最新健康快照）。
type Row struct {
	Backend client.Backend
	Health  client.Health
	OK      bool
	// ChannelHealthDenied 表示该行在传输探活前被 channel-health 只读门拒绝；
	// Reason/Classification/ErrorClass 原样来自 GateDetailed，供派发决策透传。
	ChannelHealthDenied         bool
	ChannelHealthReason         string
	ChannelHealthClassification string
	ChannelHealthErrorClass     string
}

// All 返回全部后端（含不可用），用于状态展示。
func (r *Router) All(ctx context.Context) []Row {
	bs := r.ordered()
	probes := r.probeAll(ctx, bs)
	out := make([]Row, 0, len(bs))
	for i, b := range bs {
		out = append(out, rowFromProbe(b, probes[i]))
	}
	return out
}

// AllDue 与 All 相同，但对 due 判定为假的后端不发起任何网络探活，
// 直接用缓存里的健康快照合成行。
//
// 用途：dash 的探活分级（internal/dash 的 probe_tier.go）。dash 按后端
// 重要性决定“这一轮到点没有”，到点的交给 AllDue 真探（先清掉该后端的
// 健康缓存，让 healthy 不会因 HealthTTLS 命中旧值），没到点的只读缓存，
// 于是探活请求量随档位下降。
//
// due 为 nil 时退化成 All（全探），语义与调用方未启用分级时一致。
// 路由决策路径（Candidates/CandidatesFor）不经过这里，判定语义不变。
func (r *Router) AllDue(ctx context.Context, due func(client.Backend) bool) []Row {
	if due == nil {
		return r.All(ctx)
	}
	bs := r.ordered()
	out := make([]Row, len(bs))
	filled := make([]bool, len(bs))
	probeIdx := make([]int, 0, len(bs))
	dueBs := make([]client.Backend, 0, len(bs))
	for i, b := range bs {
		if due(b) {
			probeIdx = append(probeIdx, i)
			dueBs = append(dueBs, b)
		}
	}
	if len(dueBs) > 0 {
		// 到点的后端先清健康缓存：healthy 会按 HealthTTLS 复用缓存，
		// 不清就等不到“真的再探一次”。失败冷却不受影响（healthy 先判冷却）。
		r.mu.Lock()
		for _, b := range dueBs {
			delete(r.cache, b.Name)
		}
		r.mu.Unlock()
		probes := r.probeAll(ctx, dueBs)
		for j, idx := range probeIdx {
			out[idx] = rowFromProbe(bs[idx], probes[j])
			filled[idx] = true
		}
	}
	// 未到点的后端：只读缓存/冷却状态，不发请求。
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, b := range bs {
		if !filled[i] {
			out[i] = r.cachedRowLocked(b, now)
		}
	}
	return out
}

// cachedRowLocked 用缓存与失败冷却合成一行，不发起任何探活（持锁调用）。
//
// 缓存缺失时返回“尚未探活”而不是“在线”：慢档后端刚启动、还没轮到
// 第一次探活时，面板应该显示未确认，不能凭空给一个绿色。
func (r *Router) cachedRowLocked(b client.Backend, now time.Time) Row {
	if b.Local {
		return Row{Backend: b, Health: client.Health{OK: true, Name: b.Name, Session: true, MaxJobs: b.MaxConcurrent}, OK: true}
	}
	if h, cooling := r.cooldownHealthLocked(b.Name, now); cooling {
		return Row{Backend: b, Health: h, OK: false}
	}
	if c, ok := r.cache[b.Name]; ok {
		return Row{Backend: b, Health: c.h, OK: c.h.OK}
	}
	return Row{Backend: b, Health: client.Health{Name: b.Name, ErrText: "尚未探活"}, OK: false}
}

// Cached 返回最近一次成功探测到的健康快照（不发起探测）。
// Candidates 刚返回的后端一定有；shim 用它读取后端声明的能力。
func (r *Router) Cached(name string) (client.Health, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.cache[name]; ok {
		return c.h, true
	}
	for k, c := range r.cache {
		if backendname.Equal(k, name) {
			return c.h, true
		}
	}
	return client.Health{}, false
}

// Invalidate 清掉某个后端的健康缓存，用于失败后立刻重探。
func (r *Router) Invalidate(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	for k := range r.cache {
		if backendname.Equal(k, name) {
			delete(r.cache, k)
		}
	}
	r.mu.Unlock()
}
