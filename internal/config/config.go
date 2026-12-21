// Package config 集中管理 bridge 的环境变量配置。
//
// 背景：审计发现 os.Getenv 散落在 26 个文件、无集中校验，非法值（如
// BRIDGE_SESSION_MEM_SAFETY=abc、RELAY_LISTEN=0.0.0.0:18880）要么被
// 静默吞掉回落默认值、要么直到运行时才暴露。本包是唯一的 env 解析入口：
// 所有值在这里做类型/范围校验，非法值 fail-closed 返回 error，调用方在
// 启动时拒绝启动，而不是带着错误配置继续跑。
//
// 覆盖范围：token / relay 监听 / 后端与调度文件路径 / 租约身份 / 会话
// 容量与回收时限 / reaper 开关 / agent 模型默认值。未列入的变量（如
// ACP_REMOTE_*、PI_CODING_AGENT_DIR 等只在单个调用点透传的值）暂不收敛，
// 见 docs/observability-and-security-tradeoffs.md 的迁移清单。
//
// 使用：
//
//	cfg, err := config.LoadFromEnv()
//	if err != nil {
//		log.Fatalf("invalid config: %v", err)
//	}
//	if err := cfg.ValidateForServe(); err != nil { ... } // serve 另需 token
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 环境变量名。集中列出，便于审计“还有哪些 env 没被收敛”。
const (
	EnvToken               = "BRIDGE_TOKEN"
	EnvRelayListen         = "RELAY_LISTEN"
	EnvRelayPolicyDir      = "RELAY_POLICY_DIR"
	EnvSched               = "BRIDGE_SCHED"
	EnvLeases              = "BRIDGE_LEASES"
	EnvAffinity            = "BRIDGE_AFFINITY"
	EnvColabLease          = "BRIDGE_COLAB_LEASE"
	EnvColabControl        = "BRIDGE_COLAB_CONTROL"
	EnvColabHealth         = "BRIDGE_COLAB_HEALTH"
	EnvReapDisabled        = "BRIDGE_REAP_DISABLED"
	EnvReapLog             = "BRIDGE_REAP_LOG"
	EnvReapState           = "BRIDGE_REAP_STATE"
	EnvReapInterval        = "BRIDGE_REAP_INTERVAL"
	EnvStateDir            = "BRIDGE_STATE_DIR"
	EnvBackendsConfig      = "BRIDGE_CONFIG"
	EnvExecutorsDir        = "BRIDGE_EXECUTORS"
	EnvPlacement           = "BRIDGE_PLACEMENT"
	EnvRelayControl        = "BRIDGE_RELAY_CONTROL"
	EnvRelayStatus         = "BRIDGE_RELAY_STATUS"
	EnvSessionIdle         = "BRIDGE_SESSION_IDLE"
	EnvSessionQueueWait    = "BRIDGE_SESSION_QUEUE_WAIT"
	EnvSessionDetachGrace  = "BRIDGE_SESSION_DETACH_GRACE"
	EnvSessionSuspendTTL   = "BRIDGE_SESSION_SUSPEND_TTL"
	EnvSessionMemMB        = "BRIDGE_SESSION_MEM_MB"
	EnvSessionMemReserveMB = "BRIDGE_SESSION_MEM_RESERVE_MB"
	EnvSessionMemSafety    = "BRIDGE_SESSION_MEM_SAFETY"
	EnvSessionMemWarmup    = "BRIDGE_SESSION_MEM_WARMUP"
	EnvSessionMaxCeiling   = "BRIDGE_SESSION_MAX_CEILING"
	EnvSessionMin          = "BRIDGE_SESSION_MIN"
	EnvSessionCapacityRef  = "BRIDGE_SESSION_CAPACITY_REFRESH"
	EnvWatchdogTimeout     = "BRIDGE_WATCHDOG_TIMEOUT"
	EnvPreflightBins       = "BRIDGE_PREFLIGHT_BINS"
	EnvChildHome           = "BRIDGE_CHILD_HOME"
	EnvEnvPassthrough      = "BRIDGE_ENV_PASSTHROUGH"
	EnvRemoteAgentDir      = "BRIDGE_REMOTE_AGENT_DIR"
	EnvRemoteSessionDir    = "BRIDGE_REMOTE_SESSION_DIR"
	EnvLeaseExpiresAt      = "BRIDGE_LEASE_EXPIRES_AT"
	EnvRuntimeKind         = "BRIDGE_RUNTIME_KIND"
	EnvRuntimeID           = "BRIDGE_RUNTIME_ID"
	EnvLeaseStatus         = "BRIDGE_LEASE_STATUS"
	EnvAccelerator         = "BRIDGE_ACCELERATOR"
	EnvAdminPass           = "BRIDGE_ADMIN_PASS"
	EnvLogLevel            = "BRIDGE_LOG_LEVEL"
	EnvCodexModel          = "BRIDGE_CODEX_MODEL"
)

// 默认值与校验边界。与 cmd/bridge/serve.go 的旗标默认值保持一致，
// 避免“env 读到的默认值”和“旗标默认值”两套说法互相打架。
const (
	DefaultRelayListen       = "127.0.0.1:18880"
	DefaultChildHome         = "/tmp"
	DefaultSessionMemReserve = int64(0)
	DefaultSessionMemSafety  = 1.0
	DefaultSessionMemWarmup  = 30 * time.Second
	DefaultSessionMaxCeiling = 0
	DefaultSessionMin        = 0
	DefaultCapacityRefresh   = 5 * time.Second

	MinTokenLen     = 24 // 与 serve.go 的 fail-closed 长度一致
	MinAdminPassLen = 8

	// DefaultGatewayFlashModel 是网关当前存活的 flash 模型 id。
	// codex-remote 等驱动把它当作默认值；可用 BRIDGE_CODEX_MODEL 覆盖，
	// 避免模型下线时又被迫改源码。旧 flash 模型已下线，勿再回写。
	DefaultGatewayFlashModel = "deepseek-v4.1-flash"
)

// Config 是从环境变量集中解析出的配置。零值即默认值（Load 会填好）。
type Config struct {
	Token          string // BRIDGE_TOKEN；为空表示未配置
	TokenSet       bool   // 是否显式设置过（区分“未设”与“设为空”）
	AdminPass      string // BRIDGE_ADMIN_PASS；为空表示未配置
	RelayListen    string // RELAY_LISTEN；必须绑回环
	RelayPolicyDir string // RELAY_POLICY_DIR；非空时监听地址由策略保证回环

	// 文件路径类：相对路径一律拒绝（启动器 cwd 不可靠），
	// BRIDGE_SCHED 的 "off|0|false" 是策略关闭开关，不是路径，见 Load。
	SchedPath      string
	LeasesPath     string
	AffinityPath   string
	ColabLeasePath string
	ColabControl   string
	ColabHealth    string
	ReapLog        string
	ReapState      string
	StateDir       string
	BackendsConfig string
	ExecutorsDir   string
	PlacementPath  string
	RelayControl   string
	RelayStatus    string

	ReapDisabled bool
	ReapInterval time.Duration

	// 会话容量与回收时限。
	SessionIdle            time.Duration
	SessionQueueWait       time.Duration
	SessionDetachGrace     time.Duration
	SessionSuspendTTL      time.Duration
	SessionMemMB           int64
	SessionMemReserveMB    int64
	SessionMemSafety       float64
	SessionMemWarmup       time.Duration
	SessionMaxCeiling      int
	SessionMin             int
	SessionCapacityRefresh time.Duration
	WatchdogTimeout        time.Duration

	ChildHome        string
	EnvPassthrough   []string
	PreflightBins    []string
	RemoteAgentDir   string
	RemoteSessionDir string

	// 运行时租约身份（启动器注入，只描述“我挂在什么 runtime 上”，不含 token）。
	LeaseExpiresAt int64
	RuntimeKind    string
	RuntimeID      string
	LeaseStatus    string
	Accelerator    string

	LogLevel   string // BRIDGE_LOG_LEVEL：debug|info|warn|error
	CodexModel string // BRIDGE_CODEX_MODEL；为空时由调用方回落 DefaultGatewayFlashModel
}

// Lookup 从环境读取一个变量，供测试注入。os.LookupEnv 可直接传入。
type Lookup func(key string) (string, bool)

// LoadFromEnv 用真实进程环境解析配置。
func LoadFromEnv() (Config, error) {
	return Load(os.LookupEnv)
}

// Load 用给定的 lookup 解析配置并校验。非法值返回聚合 error
// （fail-closed：调用方不得忽略 err 继续启动）。
func Load(lookup Lookup) (Config, error) {
	var errs []error
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	get := func(key string) (string, bool) {
		v, ok := lookup(key)
		return strings.TrimSpace(v), ok
	}

	c := Config{
		RelayListen:            DefaultRelayListen,
		ChildHome:              DefaultChildHome,
		SessionMemReserveMB:    DefaultSessionMemReserve,
		SessionMemSafety:       DefaultSessionMemSafety,
		SessionMemWarmup:       DefaultSessionMemWarmup,
		SessionMaxCeiling:      DefaultSessionMaxCeiling,
		SessionMin:             DefaultSessionMin,
		SessionCapacityRefresh: DefaultCapacityRefresh,
		LogLevel:               "info",
		CodexModel:             DefaultGatewayFlashModel,
	}

	if v, ok := get(EnvToken); ok {
		c.Token, c.TokenSet = v, true
	}
	if v, ok := get(EnvAdminPass); ok {
		c.AdminPass = v
	}
	if v, ok := get(EnvRelayListen); ok && v != "" {
		c.RelayListen = v
	}
	if v, ok := get(EnvRelayPolicyDir); ok {
		c.RelayPolicyDir = v
	}
	if v, ok := get(EnvLogLevel); ok && v != "" {
		c.LogLevel = strings.ToLower(v)
	}
	if v, ok := get(EnvCodexModel); ok && v != "" {
		c.CodexModel = v
	}

	// 路径类：空表示“用各模块自己的默认路径”，只校验已给的值。
	paths := []struct {
		key string
		dst *string
	}{
		{EnvLeases, &c.LeasesPath},
		{EnvAffinity, &c.AffinityPath},
		{EnvColabLease, &c.ColabLeasePath},
		{EnvColabControl, &c.ColabControl},
		{EnvColabHealth, &c.ColabHealth},
		{EnvReapLog, &c.ReapLog},
		{EnvReapState, &c.ReapState},
		{EnvStateDir, &c.StateDir},
		{EnvBackendsConfig, &c.BackendsConfig},
		{EnvExecutorsDir, &c.ExecutorsDir},
		{EnvPlacement, &c.PlacementPath},
		{EnvRelayControl, &c.RelayControl},
		{EnvRelayStatus, &c.RelayStatus},
		{EnvChildHome, &c.ChildHome},
		{EnvRemoteAgentDir, &c.RemoteAgentDir},
		{EnvRemoteSessionDir, &c.RemoteSessionDir},
	}
	for _, p := range paths {
		if v, ok := get(p.key); ok && v != "" {
			*p.dst = v
			add(checkAbsPath(p.key, v))
		}
	}
	// BRIDGE_SCHED=off|0|false 是“关闭调度策略”的开关（internal/sched/policy.go），
	// 不是路径；其余值按路径校验。
	if v, ok := get(EnvSched); ok && v != "" {
		c.SchedPath = v
		if !isSchedOff(v) {
			add(checkAbsPath(EnvSched, v))
		}
	}
	// BRIDGE_CHILD_HOME 为空时各模块回落 /tmp；显式给空串不算非法。
	if v, ok := get(EnvChildHome); ok && v == "" {
		c.ChildHome = DefaultChildHome
	}

	if v, ok := get(EnvReapDisabled); ok && v != "" {
		b, err := parseBool(v)
		add(wrapErr(EnvReapDisabled, v, err))
		c.ReapDisabled = b
	}
	if v, ok := get(EnvReapInterval); ok && v != "" {
		d, err := time.ParseDuration(v)
		add(wrapErr(EnvReapInterval, v, err))
		c.ReapInterval = d
	}

	ints := []struct {
		key string
		dst *int64
	}{
		{EnvSessionMemMB, &c.SessionMemMB},
		{EnvSessionMemReserveMB, &c.SessionMemReserveMB},
		{EnvLeaseExpiresAt, &c.LeaseExpiresAt},
	}
	for _, iv := range ints {
		if v, ok := get(iv.key); ok && v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			add(wrapErr(iv.key, v, err))
			*iv.dst = n
		}
	}
	if v, ok := get(EnvSessionMaxCeiling); ok && v != "" {
		n, err := strconv.Atoi(v)
		add(wrapErr(EnvSessionMaxCeiling, v, err))
		c.SessionMaxCeiling = n
	}
	if v, ok := get(EnvSessionMin); ok && v != "" {
		n, err := strconv.Atoi(v)
		add(wrapErr(EnvSessionMin, v, err))
		c.SessionMin = n
	}
	if v, ok := get(EnvSessionMemSafety); ok && v != "" {
		f, err := strconv.ParseFloat(v, 64)
		add(wrapErr(EnvSessionMemSafety, v, err))
		c.SessionMemSafety = f
	}

	durs := []struct {
		key string
		dst *time.Duration
	}{
		{EnvSessionIdle, &c.SessionIdle},
		{EnvSessionQueueWait, &c.SessionQueueWait},
		{EnvSessionDetachGrace, &c.SessionDetachGrace},
		{EnvSessionSuspendTTL, &c.SessionSuspendTTL},
		{EnvSessionMemWarmup, &c.SessionMemWarmup},
		{EnvSessionCapacityRef, &c.SessionCapacityRefresh},
		{EnvWatchdogTimeout, &c.WatchdogTimeout},
	}
	for _, dv := range durs {
		if v, ok := get(dv.key); ok && v != "" {
			d, err := time.ParseDuration(v)
			add(wrapErr(dv.key, v, err))
			*dv.dst = d
		}
	}

	if v, ok := get(EnvPreflightBins); ok && v != "" {
		c.PreflightBins = splitComma(v)
	}
	if v, ok := get(EnvEnvPassthrough); ok && v != "" {
		c.EnvPassthrough = splitComma(v)
	}
	for _, kv := range []struct {
		key string
		dst *string
	}{
		{EnvRuntimeKind, &c.RuntimeKind},
		{EnvRuntimeID, &c.RuntimeID},
		{EnvLeaseStatus, &c.LeaseStatus},
		{EnvAccelerator, &c.Accelerator},
	} {
		if v, ok := get(kv.key); ok {
			*kv.dst = v
		}
	}

	add(c.Validate())
	return c, errors.Join(errs...)
}

// Validate 做范围校验（不含“必填”——必填由调用场景决定，见 ValidateForServe）。
// Load 已调用过它；直接构造 Config 的调用方也应调用。
func (c Config) Validate() error {
	var errs []error
	// relay 监听必须绑回环：0.0.0.0 会把无鉴权的注册端点暴露到公网。
	// 合并模式（RELAY_POLICY_DIR 非空）下监听地址由策略固定回环，见 CheckRelayEnv。
	if c.RelayPolicyDir == "" {
		host, port, err := net.SplitHostPort(c.RelayListen)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s=%q 不是合法 host:port: %v", EnvRelayListen, c.RelayListen, err))
		} else {
			if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
				errs = append(errs, fmt.Errorf("%s 端口 %q 超出 1-65535", EnvRelayListen, port))
			}
			if !isLoopbackHost(host) {
				errs = append(errs, fmt.Errorf("%s=%q 必须绑回环（127.0.0.1/::1/localhost），拒绝 %q", EnvRelayListen, c.RelayListen, host))
			}
		}
	}
	if c.AdminPass != "" && len(c.AdminPass) < MinAdminPassLen {
		errs = append(errs, fmt.Errorf("%s 长度 %d 过短，至少 %d 字符", EnvAdminPass, len(c.AdminPass), MinAdminPassLen))
	}
	if c.SessionMemMB < 0 {
		errs = append(errs, fmt.Errorf("%s=%d 不能为负", EnvSessionMemMB, c.SessionMemMB))
	}
	if c.SessionMemReserveMB < 0 {
		errs = append(errs, fmt.Errorf("%s=%d 不能为负", EnvSessionMemReserveMB, c.SessionMemReserveMB))
	}
	if c.SessionMemSafety < 1.0 {
		errs = append(errs, fmt.Errorf("%s=%v 不能小于 1.0（放大系数小于 1 会低估内存占用）", EnvSessionMemSafety, c.SessionMemSafety))
	}
	if c.SessionMemWarmup <= 0 {
		errs = append(errs, fmt.Errorf("%s=%s 必须大于 0", EnvSessionMemWarmup, c.SessionMemWarmup))
	}
	if c.SessionMaxCeiling < -1 {
		errs = append(errs, fmt.Errorf("%s=%d 非法（-1=不设上限，其余须 >=0）", EnvSessionMaxCeiling, c.SessionMaxCeiling))
	}
	if c.SessionMin < 0 {
		errs = append(errs, fmt.Errorf("%s=%d 不能为负（0=不设下限）", EnvSessionMin, c.SessionMin))
	}
	if c.SessionCapacityRefresh <= 0 {
		errs = append(errs, fmt.Errorf("%s=%s 必须大于 0", EnvSessionCapacityRef, c.SessionCapacityRefresh))
	}
	for _, dv := range []struct {
		key string
		val time.Duration
	}{
		{EnvSessionIdle, c.SessionIdle},
		{EnvSessionQueueWait, c.SessionQueueWait},
		{EnvSessionDetachGrace, c.SessionDetachGrace},
		{EnvSessionSuspendTTL, c.SessionSuspendTTL},
		{EnvWatchdogTimeout, c.WatchdogTimeout},
		{EnvReapInterval, c.ReapInterval},
	} {
		if dv.val < 0 {
			errs = append(errs, fmt.Errorf("%s=%s 不能为负", dv.key, dv.val))
		}
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("%s=%q 非法（debug|info|warn|error）", EnvLogLevel, c.LogLevel))
	}
	if c.CodexModel != "" {
		errs = append(errs, checkModelID(EnvCodexModel, c.CodexModel))
	}
	for _, b := range c.PreflightBins {
		if b == "" {
			errs = append(errs, fmt.Errorf("%s 含空项", EnvPreflightBins))
			break
		}
	}
	return errors.Join(errs...)
}

// ValidateForServe 在 Validate 之上追加 serve 的必填项：无 token 拒绝启动。
// 与 cmd/bridge/serve.go 原有的 fail-closed 规则一致（空、<24 字符都拒绝）。
func (c Config) ValidateForServe() error {
	if err := c.Validate(); err != nil {
		return err
	}
	if !c.TokenSet || c.Token == "" {
		return fmt.Errorf("%s 为空：拒绝在无密钥状态下启动（fail-closed）", EnvToken)
	}
	if len(c.Token) < MinTokenLen {
		return fmt.Errorf("%s 长度 %d 过短，至少 %d 字符", EnvToken, len(c.Token), MinTokenLen)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isSchedOff(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "0", "false":
		return true
	}
	return false
}

// ResolveCodexModel 解析 codex 驱动渲染 config.toml 时应使用的模型。
// BRIDGE_CODEX_MODEL 显式非空时用它（非法值 fail-closed），否则回落到
// DefaultGatewayFlashModel。供 internal/agents 复用集中 env 解析与校验。
func ResolveCodexModel(lookup Lookup) (string, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	v := ""
	if raw, ok := lookup(EnvCodexModel); ok {
		v = strings.TrimSpace(raw)
	}
	if v == "" {
		return DefaultGatewayFlashModel, nil
	}
	if err := checkModelID(EnvCodexModel, v); err != nil {
		return "", err
	}
	return v, nil
}

// checkModelID 拒绝会破坏 TOML/JSON/shell 配置的模型 id（空白、引号、反斜杠、
// 控制字符）；模型 id 本身的字符集不锁死，便于网关换模型时只改 env。
func checkModelID(key, v string) error {
	bad := strings.ContainsAny(v, " \t\r\n\"'\\") ||
		strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
	if bad {
		return fmt.Errorf("%s=%q 非法（模型 id 不能含空白、引号、反斜杠或控制字符）", key, v)
	}
	return nil
}

func checkAbsPath(key, v string) error {
	if !filepath.IsAbs(v) {
		return fmt.Errorf("%s=%q 必须是绝对路径", key, v)
	}
	return nil
}

func wrapErr(key, val string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s=%q 非法: %v", key, val, err)
}

func parseBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("不是布尔值")
	}
}

func splitComma(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// EnvKeys 返回本包覆盖的全部环境变量名，供文档与审计对照。
func EnvKeys() []string {
	return []string{
		EnvToken, EnvRelayListen, EnvRelayPolicyDir, EnvSched, EnvLeases,
		EnvAffinity, EnvColabLease, EnvColabControl, EnvColabHealth,
		EnvReapDisabled, EnvReapLog, EnvReapState, EnvReapInterval,
		EnvStateDir, EnvBackendsConfig, EnvExecutorsDir, EnvPlacement,
		EnvRelayControl, EnvRelayStatus, EnvSessionIdle, EnvSessionQueueWait,
		EnvSessionDetachGrace, EnvSessionSuspendTTL, EnvSessionMemMB,
		EnvSessionMemReserveMB, EnvSessionMemSafety, EnvSessionMemWarmup,
		EnvSessionMaxCeiling, EnvSessionMin, EnvSessionCapacityRef,
		EnvWatchdogTimeout, EnvPreflightBins, EnvChildHome, EnvEnvPassthrough,
		EnvRemoteAgentDir, EnvRemoteSessionDir, EnvLeaseExpiresAt,
		EnvRuntimeKind, EnvRuntimeID, EnvLeaseStatus, EnvAccelerator,
		EnvAdminPass, EnvLogLevel, EnvCodexModel,
	}
}
