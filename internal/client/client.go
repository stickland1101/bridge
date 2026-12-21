// Package client 是控制面侧的 bridge 客户端。
// 所有请求都带 HMAC 签名，token 不出现在请求头里。
package client

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/telemetry"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/auth"
)

// Backend 描述一个执行端。
//
// 唯一的挂载方式是 relay 反向隧道：URL 指向控制面本机 relay 的后端端口，
// 因此不需要证书钉扎，也不需要任何启停/唤醒命令。
type Backend struct {
	Name string `json:"name"`
	URL  string `json:"url"` // relay 后端地址，如 http://127.0.0.1:19001；本地后端留空
	// FallbackURL 是主 URL 连不上时的直连回退（热轮转：url 指向 colab_proxy
	// :19000 时，这里填直连 relay 的 http://127.0.0.1:19002）。只在 TCP
	// 拨号失败时试一次；留空表示没有回退。
	FallbackURL   string            `json:"fallback_url,omitempty"`
	Token         string            `json:"token"`      // 共享密钥（不建议写盘）
	TokenEnv      string            `json:"token_env"`  // 从环境变量读取密钥
	TokenFile     string            `json:"token_file"` // 从文件读取密钥（推荐，避免密钥进 DB/env）
	Priority      int               `json:"priority"`
	Session       bool              `json:"session"` // 是否支持长驻会话
	Exec          bool              `json:"exec"`    // 是否支持一次性任务
	MaxConcurrent int               `json:"max_concurrent"`
	Local         bool              `json:"local"`         // true 表示直接本机执行，不走网络
	Env           map[string]string `json:"env,omitempty"` // 下发到远端执行进程的环境变量（如 PATH）
	// Agents 声明该执行端具备哪些 agent 的远端运行环境（如 ["pi","claude"]）。
	// 空表示只支持 pi（bridge 的默认能力）；claude 远端需要显式声明，
	// 避免把 claude 发到一个没有二进制/认证的机器上。
	Agents []string `json:"agents,omitempty"`
	// Kind 标注执行端的运行时类型；目前用于 "colab"（临时 CPU runtime，
	// 有租约/TTL）。留空表示普通常驻执行端，走通用调度规则。
	Kind string `json:"kind,omitempty"`
	// EnvTier 标注该执行端所属环境分级（prod/staging/backtest，空=prod）。
	// 回测专用执行端必须显式标 backtest，普通 lane 不会选中它，回测也不会
	// 占用普通 lane 的会话槽位。
	EnvTier string `json:"env_tier,omitempty"`
	// Provider 是厂商名（如 prized）；apply 仅对显式 provider 的策略写入，
	// legacy 条目没有这个键（字节级零回归）。
	Provider string `json:"provider,omitempty"`
}

// Client 绑定一个远端后端。
type Client struct {
	B  Backend
	hc *http.Client

	// StickyTrace 是本次派发的粘性键（即 env 文件名里的 acp-<trace>，已清洗）。
	// 非空时，PutTar 与 session/new 会带上 X-Bridge-Sticky 请求头，代理
	// 把同一派发的两次调用 pin 到同一租约，消除 env 分裂。留空则不带头，
	// 行为与旧版一致。签名只覆盖 method/path/query/bodyHash，不含该头，
	// 因此加头不影响 HMAC。
	StickyTrace string

	noFileEndpoint atomic.Bool // 对端没有 /v1/fs/file（旧版执行端），之后直接走 tar

	// fallbackUsed 记录本次 Client 是否曾经回退到直连（排障/面板用）。
	fallbackUsed atomic.Bool

	// token_file 的 mtime 缓存：长驻进程（dash、常驻 shim）在租约轮换 token 后
	// 仍拿旧密钥签名，会被执行端以 401 unauthorized 顶回来——而 /v1/health 是
	// 免签名接口，面板就呈现成「在线 + 401」这种自相矛盾的状态。
	tokMu   sync.Mutex
	tokVal  string
	tokMod  time.Time
	tokSize int64
}

// token 返回当前应使用的共享密钥。
//
// 优先级：token_file 的实时内容 > 配置里写死的 token。文件一旦 mtime/size 变化
// 就重读，因此租约重建换了 token 之后，下一次签名就会用上新值，不需要重启进程。
func (c *Client) token() string {
	if c.B.TokenFile == "" {
		return c.B.Token
	}
	st, err := os.Stat(c.B.TokenFile)
	if err != nil {
		return c.B.Token
	}
	c.tokMu.Lock()
	defer c.tokMu.Unlock()
	if c.tokVal != "" && st.ModTime().Equal(c.tokMod) && st.Size() == c.tokSize {
		return c.tokVal
	}
	raw, err := os.ReadFile(c.B.TokenFile)
	if err != nil {
		return c.B.Token
	}
	val := strings.TrimSpace(string(raw))
	if val == "" {
		return c.B.Token
	}
	c.tokVal, c.tokMod, c.tokSize = val, st.ModTime(), st.Size()
	return val
}

// New 构造客户端。
func New(b Backend) *Client {
	c := &Client{B: b}
	tr := &http.Transport{
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	if b.FallbackURL != "" {
		// 只有配了回退的后端才换 DialContext，其它后端走默认拨号。
		tr.DialContext = c.dialContext
	}
	c.hc = &http.Client{
		Timeout:   0, // 流式接口需要长连接，超时由 ctx 控制
		Transport: tr,
	}
	return c
}

// dialContext 是带直连回退的拨号：主 URL（热轮转时是 colab_proxy :19000）
// 连不上时改拨 FallbackURL（直连 relay :19002），只重试一次。
// 代理是新增的单点故障；回退保证代理进程挂了 colab 后端还能用，而不是
// 直接断掉。注意：回退只发生在 TCP 拨号失败时——代理在但上游拒绝/超时
// 不属于拨号失败，走正常健康探测/冷却；回退成功会记在 UsedFallback() 里。
func (c *Client) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{}
	conn, err := d.DialContext(ctx, network, addr)
	if err == nil || c.B.FallbackURL == "" {
		return conn, err
	}
	fb, ferr := url.Parse(c.B.FallbackURL)
	if ferr != nil || fb.Host == "" || fb.Host == addr {
		return conn, err
	}
	fbConn, fbErr := d.DialContext(ctx, network, fb.Host)
	if fbErr != nil {
		return conn, err // 返回原始错误，排障时看到的是代理的失败
	}
	c.fallbackUsed.Store(true)
	return fbConn, nil
}

// UsedFallback 报告本次 Client 是否曾经回退到直连（排障/面板用）。
func (c *Client) UsedFallback() bool { return c.fallbackUsed.Load() }

// signPath 返回用于签名的路径：剥掉 base URL 里的路径前缀。
// 若 relay 后端挂在某个路径前缀下，代理会把前缀吃掉再转发，
// 服务端 r.URL.Path 只见到 /v1/xxx；客户端签名必须用同样的相对路径，否则失配。
func (c *Client) signPath(path string) string {
	u, err := url.Parse(c.B.URL)
	if err == nil && u.Path != "" && u.Path != "/" {
		prefix := strings.TrimRight(u.Path, "/")
		if strings.HasPrefix(path, prefix+"/") {
			return strings.TrimPrefix(path, prefix)
		}
	}
	return path
}

// signHeader 生成签名头。查询串一起入签：/v1/session 的 argv/cwd、/v1/fs/* 的路径都在 query 里，
// 只签 path 等于把执行内容暴露给任何能改写请求的中间层。nonce 保证同一签名只能用一次。
func (c *Client) signHeader(method, path, query, bodyHash string) (http.Header, error) {
	nonce, err := auth.NewNonce()
	if err != nil {
		return nil, fmt.Errorf("new nonce: %w", err)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig := auth.Sign(c.token(), ts, nonce, method, c.signPath(path), query, bodyHash)
	hdr := http.Header{}
	hdr.Set(auth.HeaderVer, auth.SigVersion)
	hdr.Set(auth.HeaderNonce, nonce)
	hdr.Set(auth.HeaderTs, ts)
	hdr.Set(auth.HeaderSig, sig)
	hdr.Set(auth.HeaderAuth, "Bridge "+c.B.Name)
	return hdr, nil
}

// sign 为请求加上版本、nonce、时间戳与签名。
func (c *Client) sign(req *http.Request, bodyHash string) error {
	hdr, err := c.signHeader(req.Method, req.URL.Path, req.URL.RawQuery, bodyHash)
	if err != nil {
		return fmt.Errorf("sign request: %w", err)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	return nil
}

// Health 探测执行端。
type Health struct {
	OK          bool   `json:"ok"`
	Name        string `json:"name"`
	UptimeS     int    `json:"uptime_s"`
	Active      int64  `json:"active"`
	MaxJobs     int    `json:"max_jobs"`
	Sessions    int64  `json:"sessions"`
	MaxSessions int    `json:"max_sessions"`
	// 动态容量：max_sessions 是当前有效上限，max_sessions_cap 是固定配置值，
	// max_sessions_ceiling 是动态模式的绝对安全上限。
	MaxSessionsCap       int    `json:"max_sessions_cap,omitempty"`
	MaxSessionsCeiling   int    `json:"max_sessions_ceiling,omitempty"`
	CapacityMode         string `json:"capacity_mode,omitempty"`
	CapacityReason       string `json:"capacity_reason,omitempty"`
	SessionMemMB         int64  `json:"session_mem_mb,omitempty"`          // 有效单会话预算（已乘 safety）
	SessionMemMeasuredMB int64  `json:"session_mem_measured_mb,omitempty"` // 实测单会话占用；-1=未知
	SessionMemSamples    int    `json:"session_mem_samples,omitempty"`
	SessionMemWarmupS    int    `json:"session_mem_warmup_s,omitempty"`
	SessionMemReserveMB  int64  `json:"session_mem_reserve_mb,omitempty"`
	MemHeadroomMB        int64  `json:"mem_headroom_mb,omitempty"`
	MemBudgetMB          int64  `json:"mem_budget_mb,omitempty"`
	SessionIdleS         int    `json:"session_idle_s"` // 空闲会话回收阈值（秒）
	Session              bool   `json:"session"`
	// 会话韧性（R1/P2）可观测字段。
	SessionResume      bool   `json:"session_resume"`        // 是否启用可恢复会话
	SessionGraceS      int    `json:"session_grace_s"`       // detach 保活宽限期（秒）
	SessionSuspendTTLS int    `json:"session_suspend_ttl_s"` // 宽限期后冻结保活的时长（秒）；0=宽限期到即销毁
	SuspendedMemMB     int64  `json:"suspended_mem_mb"`      // 冻结会话常驻内存合计（MiB）；-1=测不到
	ResumableSessions  int    `json:"resumable_sessions"`    // 当前存活的可恢复会话数
	SessionQueueWaitS  int    `json:"session_queue_wait_s"`  // 排队等待上限（秒）
	Suspended          int    `json:"suspended"`             // 断线保活中的会话数
	Queued             int    `json:"queued"`                // 排队等槽位的会话数
	Proto              int    `json:"proto"`                 // 会话协议版本；旧执行端不报（0）
	FSFile             bool   `json:"fs_file"`               // 是否支持 /v1/fs/file 单文件读取
	Host               string `json:"host"`
	// 子进程 HOME 与 pi 的实际配置目录。旧执行端不报，调用方回退 /tmp。
	// shim 用它决定 auth/models 推送目标与会话文件远端根，避免 -child-home
	// 改动后与固定路径假设漂移（2026-11-22 Pi auth_required 事故）。
	ChildHome    string `json:"child_home,omitempty"`
	PiAgentDir   string `json:"pi_agent_dir,omitempty"`
	PiSessionDir string `json:"pi_session_dir,omitempty"`
	OS           string `json:"os,omitempty"` // 执行端 GOOS；旧执行端不报

	// —— 凭据面就绪度（CRED-DISPATCH-LANE-ENV-20261214）——
	// 旧执行端一律不报：BridgeVersion 为空串、CredPlane 为 nil。控制面在
	// capability-only 模式下据此拒绝「旧二进制租约」，不静默沿用。
	// 只含公开版本号/能力名/布尔，不含任何 token 或凭据值。
	BridgeVersion string   `json:"bridge_version,omitempty"`
	CredPlane     []string `json:"cred_plane,omitempty"`
	CredHelper    bool     `json:"cred_helper,omitempty"`
	CredLease     bool     `json:"cred_lease,omitempty"`

	// —— 资源水位（新执行端才报；旧执行端为零，路由自动退回槽位口径）——
	FreeSessions int   `json:"free_sessions,omitempty"`
	MemTotalMB   int64 `json:"mem_total_mb,omitempty"`
	MemAvailMB   int64 `json:"mem_avail_mb,omitempty"`
	// CgroupReadable 是新执行端才报的显式标志。nil（旧执行端不报）时保持
	// "有数字就当可用"的旧口径；非 nil 且为 false 时 MemWorkingMB/High/Max
	// 都不可信，展示写 "-"，准入只看 MemAvailMB。
	CgroupReadable *bool   `json:"cgroup_readable,omitempty"`
	MemWorkingMB   int64   `json:"mem_working_mb,omitempty"`
	MemHighMB      int64   `json:"mem_high_mb,omitempty"`
	MemMaxMB       int64   `json:"mem_max_mb,omitempty"`
	MemHighEvents  uint64  `json:"mem_high_events,omitempty"`
	MemMaxEvents   uint64  `json:"mem_max_events,omitempty"`
	MemOOMKills    uint64  `json:"mem_oom_kills,omitempty"`
	PressureSome10 float64 `json:"pressure_some10,omitempty"`
	PressureFull10 float64 `json:"pressure_full10,omitempty"`
	Load1          float64 `json:"load1,omitempty"`
	CPU            int     `json:"cpu,omitempty"`
	// 内存帧口径：空串=旧执行端。cgroup 是实测硬限；meminfo 退化读侧可见。
	MemSource         string  `json:"mem_source,omitempty"`
	PressureCPUSome10 float64 `json:"pressure_cpu_some10,omitempty"`
	PressureCPUFull10 float64 `json:"pressure_cpu_full10,omitempty"`
	LoadPerCPU        float64 `json:"load_per_cpu,omitempty"`
	BootID            string  `json:"boot_id,omitempty"`
	DiskSource        string  `json:"disk_source,omitempty"`

	// —— 运行时租约（Colab 等临时执行端自报；普通执行端为空）——
	// Kind 来自 backends.json，其余来自执行端 /v1/health。
	RuntimeKind    string `json:"runtime_kind,omitempty"`
	RuntimeID      string `json:"runtime_id,omitempty"`
	LeaseStatus    string `json:"lease_status,omitempty"`
	LeaseExpiresAt int64  `json:"lease_expires_at,omitempty"`
	Accelerator    string `json:"accelerator,omitempty"`

	// Telemetry is the normalized executor memory telemetry parsed from the
	// same /v1/health response. It is nil only when the response could not be
	// parsed at all; old backends get a legacy+missing snapshot rather than
	// an invented fresh measurement.
	Telemetry *telemetry.Snapshot `json:"-"`

	ErrText  string `json:"-"`
	LatencyM int64  `json:"-"`

	// 失败分类与状态码：ErrText 给人读，这两项给上层做语义判断
	//（比如 relay 空载 503 与端口连不上是两种完全不同的故障），
	// 避免上层去匹配错误字符串。成功时两者均为零值。
	StatusCode int    `json:"-"`
	Failure    string `json:"-"`
}

// MemTelemetryStale reports whether this health row's telemetry has an
// explicit capture timestamp older than staleAfter. Missing timestamps and
// legacy payloads return false: old executors keep their previous accounting
// instead of being silently treated as UNKNOWN.
func (h Health) MemTelemetryStale(now time.Time, staleAfter time.Duration) bool {
	if h.Telemetry == nil || h.Telemetry.CapturedAtMS == nil {
		return false
	}
	return telemetry.Evaluate(*h.Telemetry, now, staleAfter).Stale
}

// Health.Failure 的取值。
const (
	FailTimeout     = "timeout"     // 探活超时（对端无响应）
	FailRefused     = "refused"     // 连接被拒绝（端口没人监听）
	FailUnreachable = "unreachable" // 其它网络错误（路由/DNS/本机错误）
	FailHTTP        = "http"        // 拿到了非 200 响应（看 StatusCode）
	FailDecode      = "decode"      // 200 但响应不是可解析的 Health
)

// HTTPStatusError 是非 200 响应。错误文案保持旧格式（status: body），
// 额外携带状态码，供上层把“503 空载”和“超时/拒连”分开处理，
// 而不是对着字符串做二次解析。
type HTTPStatusError struct {
	Status string // 如 "503 Service Unavailable"
	Code   int    // 如 503
	Body   string // 已截断的响应体（可空）
}

func (e *HTTPStatusError) Error() string {
	if e.Body == "" {
		return e.Status
	}
	return e.Status + ": " + e.Body
}

// IsCredSpawnRejected distinguishes the pre-stream credential gate from a
// generic 503 (a busy backend or an empty relay).
func IsCredSpawnRejected(err error) bool {
	var e *HTTPStatusError
	return errors.As(err, &e) && e.Code == http.StatusServiceUnavailable &&
		strings.HasPrefix(e.Body, proto.CredSpawnRejected+":")
}

// FailureOf 把一次客户端错误的失败分类归到 Health.Failure 常量。
// 逐后端展示（agent status / reconcile）用它把“超时”与“HTTP 503”分开标，
// 单个后端失败只影响它自己那一行。
func FailureOf(err error) string {
	if err == nil {
		return ""
	}
	var he *HTTPStatusError
	if errors.As(err, &he) {
		return FailHTTP
	}
	if errors.Is(err, context.Canceled) {
		return ""
	}
	return classifyConnFailure(err)
}

// classifyConnFailure 把 HTTP 客户端的连接错误归到 Failure 常量。
// 先看 context/超时，再看 ECONNREFUSED：超时在探活里意味着“黑洞端口”，
// 与“端口没人听”对运维是两条完全不同的排查路径。
func classifyConnFailure(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return FailTimeout
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return FailTimeout
	}
	if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(strings.ToLower(err.Error()), "connection refused") {
		return FailRefused
	}
	return FailUnreachable
}

// Health 发起健康检查（免签名，方便探针）。
func (c *Client) Health(ctx context.Context) Health {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.B.URL+"/v1/health", nil)
	if err != nil {
		return Health{ErrText: err.Error(), Failure: FailUnreachable}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return Health{ErrText: err.Error(), Failure: classifyConnFailure(err),
			LatencyM: time.Since(start).Milliseconds()}
	}
	defer resp.Body.Close()
	// 代理/网关经常用非 200 的 JSON 或裸数字回包（如 gradio 的 404 文本、
	// 负载均衡的 `403`），直接解码只会得到「cannot unmarshal ... into client.Health」
	// 这种对排障毫无帮助的错误，先把状态码本身报出来。
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(body))
		if len(msg) > 120 {
			msg = msg[:120]
		}
		text := fmt.Sprintf("http %d: %s", resp.StatusCode, msg)
		if msg == "" {
			// relay 在后端空载（没有执行端挂载）时按设计回最小 503、不带
			// body。旧文案是 "http 503: empty body"，被用户读成前端故障；
			// 这里给人话，同时保留状态码给日志/上层判断。
			text = fmt.Sprintf("relay %d（后端空载）", resp.StatusCode)
		}
		return Health{ErrText: text, StatusCode: resp.StatusCode, Failure: FailHTTP,
			LatencyM: time.Since(start).Milliseconds()}
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if readErr != nil {
		return Health{ErrText: readErr.Error(), Failure: FailDecode}
	}
	var h Health
	if err := json.Unmarshal(raw, &h); err != nil {
		return Health{ErrText: err.Error(), Failure: FailDecode}
	}
	name := strings.TrimSpace(h.Name)
	if name == "" {
		name = c.B.Name
	}
	snap, _ := telemetry.ParseHealthJSON(name, raw)
	h.Telemetry = &snap
	h.LatencyM = time.Since(start).Milliseconds()
	return h
}

// SysInfo 是执行端主机画像（定义在 proto，与 server 共用）。
type SysInfo = proto.SysInfo

// Procs 是执行端进程快照（定义在 proto，与 server 共用）。
type Procs = proto.Procs

// Proc 是 /v1/procs 的单条记录（PID/RSS/命令），供 exec 的 -v 采样复用。
type Proc = proto.Proc

// killReq 与 server.killReq 对应。
type killReq struct {
	PID    int    `json:"pid"`
	Signal string `json:"signal"`
}

// SysInfo 拉取执行端主机画像。失败时 ErrText 非空、其余字段为零值。
func (c *Client) SysInfo(ctx context.Context) SysInfo {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.B.URL+"/v1/sysinfo", nil)
	if err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	if err := c.sign(req, ""); err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return SysInfo{ErrText: fmt.Sprintf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}
	}
	var si SysInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&si); err != nil {
		return SysInfo{ErrText: err.Error()}
	}
	return si
}

// Procs 拉取执行端进程快照（面板进程表）。
func (c *Client) Procs(ctx context.Context, limit int) Procs {
	return c.ProcsFor(ctx, 0, limit)
}

// ProcsFor 只取某个 PID 及其子孙，避免全局 Top-N 截断把长任务挤掉。
func (c *Client) ProcsFor(ctx context.Context, root, limit int) Procs {
	u := c.B.URL + "/v1/procs"
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if root > 0 {
		q.Set("pid", strconv.Itoa(root))
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Procs{ErrText: err.Error()}
	}
	if err := c.sign(req, ""); err != nil {
		return Procs{ErrText: err.Error()}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return Procs{ErrText: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Procs{ErrText: fmt.Sprintf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}
	}
	var pr Procs
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&pr); err != nil {
		return Procs{ErrText: err.Error()}
	}
	return pr
}

// Kill 让执行端终止一个进程。signal 为空时用 TERM。
//
// 走专门端点而不是 `exec kill`：exec 会占任务槽、写日志、还要解 NDJSON，
// 而"停一个吃满内存的进程"本身是毫秒级操作，不该排队等并发槽。
func (c *Client) Kill(ctx context.Context, pid int, signal string) error {
	if signal == "" {
		signal = "TERM"
	}
	body, err := json.Marshal(killReq{PID: pid, Signal: signal})
	if err != nil {
		return fmt.Errorf("marshal kill request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.B.URL+"/v1/kill", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("new kill request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.sign(req, auth.BodyHash(body)); err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("kill %d on %s: %w", pid, c.B.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// Sessions 是执行端的会话生命周期列表（定义在 proto，与 server 共用）。
type Sessions = proto.Sessions

// Sessions 拉取执行端当前全部会话（排队中 / 运行中 / 已挂起 / 已退出待取）。
// 旧版执行端没有这个端点，ErrText 会是 "http 404: ..."。
func (c *Client) Sessions(ctx context.Context) Sessions {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.B.URL+"/v1/sessions", nil)
	if err != nil {
		return Sessions{ErrText: err.Error()}
	}
	if err := c.sign(req, ""); err != nil {
		return Sessions{ErrText: err.Error()}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return Sessions{ErrText: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Sessions{ErrText: fmt.Sprintf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}
	}
	var out Sessions
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return Sessions{ErrText: err.Error()}
	}
	return out
}

// KillSession 按 id 销毁执行端上的一条会话。
func (c *Client) KillSession(ctx context.Context, id string) error {
	body, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		return fmt.Errorf("marshal kill-session request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.B.URL+"/v1/sessions/kill", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("new kill-session request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.sign(req, auth.BodyHash(body)); err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("kill session %s on %s: %w", id, c.B.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// Event 与 server.execEvent 对应。
type Event struct {
	T         string `json:"t"`
	PID       int    `json:"pid"`
	Cwd       string `json:"cwd"`
	D         string `json:"d"`
	Code      int    `json:"code"`
	DurMS     int64  `json:"dur_ms"`
	Truncated bool   `json:"truncated"`
	Err       string `json:"error"`
	// Trace 由服务端从 X-Bridge-Trace 回显；用于把控制面提交、执行端日志
	// 和面板上的同一次任务对上。
	Trace string `json:"trace,omitempty"`
}

// Bytes 解码 base64 负载。
func (e Event) Bytes() []byte {
	b, _ := base64.StdEncoding.DecodeString(e.D)
	return b
}

// ExecReq 提交请求。
type ExecReq struct {
	Argv     []string          `json:"argv"`
	Cwd      string            `json:"cwd"`
	Env      map[string]string `json:"env,omitempty"`
	TimeoutS int               `json:"timeout_s,omitempty"`
	Stdin    string            `json:"stdin,omitempty"`
	// Trace 是控制面生成的短 id；作为 X-Bridge-Trace 头发送，服务端会在
	// meta/exit 事件和日志里回显，失败时便于定位具体执行端/进程。
	Trace string `json:"trace,omitempty"`
	// SkipBackendEnv uses the session's env defaults for maintenance Execs.
	// Only affects client-side assembly; it is not part of the wire request.
	SkipBackendEnv bool `json:"-"`
}

// Exec 提交一次性任务并逐条回调事件；返回退出码。
func (c *Client) Exec(ctx context.Context, r ExecReq, onEvent func(Event)) (int, error) {
	// 合并后端声明的环境变量；请求里显式给的 env 优先级更高。
	if !r.SkipBackendEnv && len(c.B.Env) > 0 {
		merged := make(map[string]string, len(c.B.Env)+len(r.Env))
		for k, v := range c.B.Env {
			merged[k] = v
		}
		for k, v := range r.Env {
			merged[k] = v
		}
		r.Env = merged
	}
	body, _ := json.Marshal(r)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.B.URL+"/v1/exec", strings.NewReader(string(body)))
	if err != nil {
		return -1, fmt.Errorf("new exec request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if r.Trace != "" {
		req.Header.Set("X-Bridge-Trace", r.Trace)
	}
	if err := c.sign(req, auth.BodyHash(body)); err != nil {
		return -1, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return -1, fmt.Errorf("exec on %s: %w", c.B.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return -1, &HTTPStatusError{Status: resp.Status, Code: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	code := -1
	for sc.Scan() {
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue
		}
		if onEvent != nil {
			onEvent(ev)
		}
		if ev.T == "exit" {
			code = ev.Code
		}
	}
	if err := sc.Err(); err != nil {
		return code, fmt.Errorf("exec on %s: stream read: %w", c.B.Name, err)
	}
	return code, nil
}

// SessionWithEnvTraced 在 SessionTraced 基础上把嵌套环境变量透传到执行端
// （仅用于白名单键；值走 query，不写日志）。
func (c *Client) SessionWithEnvTraced(ctx context.Context, cwd string, argv []string, trace string, env map[string]string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, envQuery(traceQuery(nil, trace), env))
}

// SessionResumableWithEnvTraced 是带嵌套环境透传的可恢复会话。
func (c *Client) SessionResumableWithEnvTraced(ctx context.Context, cwd string, argv []string, trace string, env map[string]string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, envQuery(traceQuery(map[string]string{"resume": "1"}, trace), env))
}

func envQuery(extra map[string]string, env map[string]string) map[string]string {
	if len(env) == 0 {
		return extra
	}
	out := make(map[string]string, len(extra)+1)
	for k, v := range extra {
		out[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "" || strings.ContainsAny(k, "=\x00\n\r") {
			continue
		}
		if strings.ContainsAny(env[k], "\x00\n\r") {
			continue
		}
		out["env"] = appendEnvQuery(out["env"], k+"="+env[k])
	}
	return out
}

func appendEnvQuery(prev, kv string) string {
	if prev == "" {
		return kv
	}
	return prev + "\n" + kv
}

// Session 建立双工会话，返回已连接的 WS。
func (c *Client) Session(ctx context.Context, cwd string, argv []string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, nil)
}

// SessionTraced 与 Session 相同，但把 trace id 带进 query，执行端会写进
// session start/end 日志。旧执行端会忽略未知 query，不影响兼容性。
func (c *Client) SessionTraced(ctx context.Context, cwd string, argv []string, trace string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, traceQuery(nil, trace))
}

// SessionResumable 建立一条启用可恢复会话（R1）的 WS。
// 老的 server 会忽略 resume 参数并走旧路径；新 server 启用 grace 后走解耦路径。
func (c *Client) SessionResumable(ctx context.Context, cwd string, argv []string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, map[string]string{"resume": "1"})
}

// SessionResumableTraced 同时带 resume=1 与 trace。
func (c *Client) SessionResumableTraced(ctx context.Context, cwd string, argv []string, trace string) (*websocket.Conn, error) {
	return c.sessionWithQuery(ctx, cwd, argv, traceQuery(map[string]string{"resume": "1"}, trace))
}

func traceQuery(extra map[string]string, trace string) map[string]string {
	trace = strings.TrimSpace(trace)
	if trace == "" {
		return extra
	}
	out := make(map[string]string, len(extra)+1)
	for k, v := range extra {
		out[k] = v
	}
	out["trace"] = trace
	return out
}

// sessionWithQuery 是 Session 的实现，extra 用于附加额外 query（如 resume=1）。
func (c *Client) sessionWithQuery(ctx context.Context, cwd string, argv []string, extra map[string]string) (*websocket.Conn, error) {
	u, err := url.Parse(c.B.URL)
	if err != nil {
		return nil, fmt.Errorf("parse backend url %q: %w", c.B.URL, err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	// 保留 base URL 的路径前缀（如 /gradio），WS 才能经反向代理到达服务端。
	// 签名仍用剥掉前缀的 /v1/session —— 与服务端 r.URL.Path 一致。
	prefix := strings.TrimRight(u.Path, "/")
	u.Path = prefix + "/v1/session"
	q := u.Query()
	q.Set("cwd", cwd)
	for _, a := range argv {
		q.Add("arg", a)
	}
	for k, v := range extra {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()

	hdr, err := c.signHeader(http.MethodGet, "/v1/session", u.RawQuery, "")
	if err != nil {
		return nil, err
	}
	// 粘性：同一派发的 session/new 与先行的 env PUT 带同一 trace 头，
	// 代理把两次调用 pin 到同一租约。直连时该头无用（直连本就是确定
	// 租约），但带上也无害。
	if c.StickyTrace != "" {
		hdr.Set("X-Bridge-Sticky", c.StickyTrace)
	}

	d := websocket.Dialer{
		HandshakeTimeout: 20 * time.Second,
		ReadBufferSize:   32 << 10,
		WriteBufferSize:  32 << 10,
		// 与 HTTP 共用带回退的拨号：代理挂了会话 WS 也改拨直连。
		// 没有 FallbackURL 时 dialContext 就是普通拨号，行为不变。
		NetDialContext: c.dialContext,
	}
	conn, resp, err := d.DialContext(ctx, u.String(), hdr)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("dial %s: %w (http %d)", u.Host, err, resp.StatusCode)
		}
		return nil, fmt.Errorf("dial %s: %w", u.Host, err)
	}
	return conn, nil
}

// PutTar 上传 tar.gz 到 dest。
//
// body 长度未知时走 chunked（历史行为）。需要 Content-Length 的调用方（预同步
// 推工作区）用 putTar 并显式给 size：relay/代理对 chunked 请求体支持不完整。
func (c *Client) PutTar(ctx context.Context, dest string, r io.Reader) error {
	return c.putTar(ctx, dest, r, -1, nil)
}

// putTar 是 PutTar 的实现。size>0 时显式置 Content-Length（不发 chunked）；
// getBody 非 nil 时交给 net/http 用于重定向重放。
func (c *Client) putTar(ctx context.Context, dest string, r io.Reader, size int64, getBody func() (io.ReadCloser, error)) error {
	u := c.B.URL + "/v1/fs/put?dest=" + url.QueryEscape(dest)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, r)
	if err != nil {
		return fmt.Errorf("new put request: %w", err)
	}
	if size > 0 {
		req.ContentLength = size
	}
	req.GetBody = getBody
	req.Header.Set("Content-Type", "application/gzip")
	if err := c.sign(req, ""); err != nil {
		return err
	}
	// 粘性：与后续 session/new 带同一 trace 头，代理把两次调用 pin 到
	// 同一租约，消除 env 分裂。签名不含该头，加头不影响 HMAC。
	if c.StickyTrace != "" {
		req.Header.Set("X-Bridge-Sticky", c.StickyTrace)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("put tar to %s: %w", dest, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// GetTar 下载 src 的 tar.gz（普通工作区同步，保持跳过 .git）。
func (c *Client) GetTar(ctx context.Context, src string) (io.ReadCloser, error) {
	return c.getTar(ctx, src, false)
}

// GetTarWithGit 下载 src 的 tar.gz，并要求执行端连同 .git 元数据一起打包
// （迁移隔离目录保留 clone/worktree 的 git 状态用）。旧执行端不认识该参数
// 时仍会返回不含 .git 的旧包，调用方按原有恢复探针降级告警。
func (c *Client) GetTarWithGit(ctx context.Context, src string) (io.ReadCloser, error) {
	return c.getTar(ctx, src, true)
}

func (c *Client) getTar(ctx context.Context, src string, includeGit bool) (io.ReadCloser, error) {
	u := c.B.URL + "/v1/fs/get?src=" + url.QueryEscape(src)
	if includeGit {
		u += "&include_git=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("new get request: %w", err)
	}
	if err := c.sign(req, ""); err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get tar %s: %w", src, err)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return resp.Body, nil
}

// ErrNoBackend 表示没有可用后端。
var ErrNoBackend = errors.New("no available backend")

// StatResp 是远端路径探测结果。
type StatResp struct {
	Exists  bool   `json:"exists"`
	IsDir   bool   `json:"is_dir"`
	Entries int    `json:"entries"`
	Path    string `json:"path"`
}

// Stat 探测远端路径是否存在/是否为空。
func (c *Client) Stat(ctx context.Context, p string) (StatResp, error) {
	u := c.B.URL + "/v1/fs/stat?path=" + url.QueryEscape(p)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return StatResp{}, fmt.Errorf("new stat request: %w", err)
	}
	if err := c.sign(req, ""); err != nil {
		return StatResp{}, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return StatResp{}, fmt.Errorf("stat %s: %w", p, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return StatResp{}, &HTTPStatusError{Status: resp.Status, Code: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	var out StatResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return StatResp{}, fmt.Errorf("decode stat response for %s: %w", p, err)
	}
	return out, nil
}

// countingReader 统计实际传输字节。
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// PushDir 把本地目录以 tar.gz 推到远端；返回压缩后字节数。
func (c *Client) PushDir(ctx context.Context, localDir, remoteDir string) (int64, error) {
	pr, pw := io.Pipe()
	go func() {
		stats := &archive.SkipStats{}
		err := archive.TarGz(pw, localDir, archive.Options{
			MaxFileSize: 256 << 20,
			SkipStats:   stats,
			Logf:        log.Printf,
		})
		if stats.Any() {
			log.Printf("push: %s skipped %s", localDir, stats)
		}
		pw.CloseWithError(err)
	}()
	cr := &countingReader{r: pr}
	err := c.PutTar(ctx, remoteDir, cr)
	return cr.n, err
}

// PushDirBuffered 与 PushDir 相同，但先在内存里生成完整 tar.gz，再用
// bytes.Reader 上传。这样 HTTP 请求带 Content-Length，不依赖分块传输；
// 某些 relay/代理对 chunked 请求体支持不完整，会把 body 丢掉。
// maxBytes<=0 表示不限制。
//
// Deprecated: 改用 PushDirStream。现在等价，只是不再"在内存里"缓冲，
// 名字与签名保留以免打断已有调用方/测试替身。
func (c *Client) PushDirBuffered(ctx context.Context, localDir, remoteDir string, maxBytes int64) (int64, error) {
	return c.PushDirStream(ctx, localDir, remoteDir, maxBytes)
}

// errPushTooLarge 表示 tar.gz 输出已超过 maxBytes。
// 用它把"超限"从真实的打包/写盘错误里区分出来，好保持旧文案。
var errPushTooLarge = errors.New("push: tar.gz exceeds size limit")

// limitWriter 统计已写字节，超过 max 立即失败（max<=0 表示不限制）。
// 超限要在压缩过程中就拦住：旧实现是整包压完才比大小，超大工作区照样
// 会先在内存里长到整个压缩体积。
type limitWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.max > 0 && l.n+int64(len(p)) > l.max {
		return 0, errPushTooLarge
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}

// pushSpoolDir 返回推送暂存目录；空字符串表示 os.TempDir()。
// tar.gz 只是上传前的中转，不需要跨重启保留，所以默认落在系统临时目录。
func pushSpoolDir() string {
	return strings.TrimSpace(os.Getenv("BRIDGE_SYNC_SPOOL_DIR"))
}

// PushDirStream 把本地目录流式打包上传：tar → gzip → 本地暂存文件 → 网络，
// 整包再不进 bytes.Buffer。
//
// 为什么还落一次盘：/v1/fs/put 必须带准确的 Content-Length（relay/代理对
// chunked 请求体支持不完整，会把 body 丢掉）。旧实现为此把整个 tar.gz 压进
// 内存拿长度，那正是 HIBERNATE-P1 平台期的分配源：148MiB/2527 文件的工作区
// 压成 31.4MiB，bytes.Buffer 翻倍扩容累计分配约 63MiB，推送结束后没有新分配
// 触发 GC，旧缓冲驻留成 RSS 平台（实测 92–93MiB、~250s）。
// “边压边写暂存文件”同样拿得到准确长度，而堆占用从“压缩后体积×2”降到 flate
// 窗口量级（约 1MiB）；代价是一次本地盘写+读回，对 31MiB 级包可忽略。
//
// 协议与对端兼容性完全不变：仍是 POST /v1/fs/put?dest=… + Content-Type:
// application/gzip，body 仍是 archive.TarGz 产出的同一份字节（同一 walk 顺序、
// 同一 MaxFileSize=256MiB、同一 gzip 参数），因此解包结果与旧实现逐字节一致；
// 变的只有“长度从哪来”（bytes.Buffer.Len → 暂存文件 Stat）。
//
// 失败语义：暂存文件在返回前一定删除，成功/失败都不留半成品；maxBytes>0 时
// 压缩一旦超限立刻停手并显式报错，既不先占满内存，也不把半个包推上去。
// 返回的 size 是暂存文件字节数（超限失败时是中止前已写字节数）。
//
// 进程退出安全（HIB-STREAM-PUSH-FIX）：CreateTemp 成功后立即 unlink 名字、只保留
// 打开的 fd。此后目录里根本没有 `bridge-push-*.tar.gz` 这个目录项，进程无论以
// 何种方式退出（正常返回、SIGTERM、SIGKILL、panic、OOM）都不会留下名字残留——
// defer 是否执行已无关紧要。上传/回绕/Stat 都走这个 fd（unlink 不影响已打开的
// fd，fstat/seek 语义照常），GetBody 用 io.NewSectionReader 基于该 fd 的 pread
// 生成独立偏移的读取器，重定向重放与首次发送互不干扰。
func (c *Client) PushDirStream(ctx context.Context, localDir, remoteDir string, maxBytes int64) (int64, error) {
	spool, err := os.CreateTemp(pushSpoolDir(), "bridge-push-*.tar.gz")
	if err != nil {
		return 0, fmt.Errorf("创建推送暂存文件失败（可用 BRIDGE_SYNC_SPOOL_DIR 指定可写目录）: %w", err)
	}
	// 立即 unlink：目录项此刻就消失，进程任何退出方式都不会留名字残留。
	// fd 仍有效（unlink 只摘目录项，不影响已打开的文件描述符里那份 inode）。
	// 失败也继续（下面 defer 仍会兜底删），不因此让整次推送失败——最坏退回
	// 旧语义（defer 清理），而不是在只有 Windows 式语义的平台上直接不可用。
	path := spool.Name()
	_ = os.Remove(path)
	// 半成品清理：unlink 已把名字摘掉，这里再 os.Remove(path) 是幂等兜底
	// （路径已不存在时返回 ENOENT，被忽略），并保证 fd 一定关闭、不泄漏。
	// 顺序：先 Close（defer 后注册先执行），再 Remove（幂等，无副作用）。
	defer os.Remove(path)
	defer spool.Close()

	lw := &limitWriter{w: spool, max: maxBytes}
	stats := &archive.SkipStats{}
	err = archive.TarGz(lw, localDir, archive.Options{
		MaxFileSize: 256 << 20,
		SkipStats:   stats,
		Logf:        log.Printf,
	})
	if stats.Any() {
		log.Printf("push: %s skipped %s", localDir, stats)
	}
	if err != nil {
		if errors.Is(err, errPushTooLarge) {
			return lw.n, fmt.Errorf("目录压缩后超过上限 %d bytes（写到 %d bytes 时中止）", maxBytes, lw.n)
		}
		return 0, fmt.Errorf("archive %s: %w", localDir, err)
	}
	st, err := spool.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat 推送暂存文件: %w", err)
	}
	size := st.Size()
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return size, fmt.Errorf("回绕推送暂存文件: %w", err)
	}
	// GetBody 供重定向重放：返回基于同一 fd 的 SectionReader（pread，独立偏移，
	// 不与主 fd 的读游标打架），无需重新 open 已 unlink 的路径。
	// 注意：body 包成 io.NopCloser(spool)，不让 transport 在首发送完后关闭
	// 这个 fd——否则 307 重定向时 GetBody 会读一个已关闭的文件。fd 由本函数的
	// defer spool.Close() 统一关闭。
	getBody := func() (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(spool, 0, size)), nil
	}
	return size, c.putTar(ctx, remoteDir, io.NopCloser(spool), size, getBody)
}

// PullDir 从远端拉取目录并解压到本地；返回文件数。
func (c *Client) PullDir(ctx context.Context, remoteDir, localDir string) (int, error) {
	body, err := c.GetTar(ctx, remoteDir)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	n, err := archive.ExtractTarGz(body, localDir)
	if err != nil {
		return 0, fmt.Errorf("extract tar to %s: %w", localDir, err)
	}
	return n, nil
}

// ErrNotFound 表示执行端上没有这个文件。
var ErrNotFound = errors.New("remote file not found")

// fileHeader 与 server.HeaderFile 对应：有它才说明应答来自 /v1/fs/file。
const fileHeader = "X-Bridge-File"

// GetFile 读取执行端单个文件的内容。
//
// 优先走 /v1/fs/file 直接取；旧版执行端没有这个端点（回一个不带标记头的 404），
// 此时退回"拉父目录的 tar 再从里面挑"的老办法，并记住这一点。
func (c *Client) GetFile(ctx context.Context, path string) ([]byte, error) {
	if !c.noFileEndpoint.Load() {
		data, supported, err := c.getFileDirect(ctx, path, 0)
		if supported {
			return data, err
		}
		c.noFileEndpoint.Store(true)
	}
	return c.getFileViaTar(ctx, path)
}

// GetFileFrom 只取文件 offset 之后的部分（追加写的 JSONL 增量拉取）。
// 对端不支持单文件端点时返回 supported=false，调用方应改用 GetFile。
func (c *Client) GetFileFrom(ctx context.Context, path string, offset int64) (data []byte, supported bool, err error) {
	if c.noFileEndpoint.Load() {
		return nil, false, nil
	}
	data, supported, err = c.getFileDirect(ctx, path, offset)
	if !supported {
		c.noFileEndpoint.Store(true)
	}
	return data, supported, err
}

func (c *Client) getFileDirect(ctx context.Context, path string, offset int64) (data []byte, supported bool, err error) {
	q := url.Values{"path": {path}}
	if offset > 0 {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.B.URL+"/v1/fs/file?"+q.Encode(), nil)
	if err != nil {
		return nil, true, fmt.Errorf("new file request: %w", err)
	}
	if err := c.sign(req, ""); err != nil {
		return nil, true, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("get file %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.Header.Get(fileHeader) == "" {
		return nil, false, nil
	}
	switch resp.StatusCode {
	case http.StatusOK:
		data, err = io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if err != nil {
			return nil, true, fmt.Errorf("read file %s: %w", path, err)
		}
		return data, true, nil
	case http.StatusNotFound:
		return nil, true, fmt.Errorf("%w: %s", ErrNotFound, path)
	default:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, true, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
}

// getFileViaTar 拉取父目录的 tar.gz，从中取出文件名匹配的常规文件。
func (c *Client) getFileViaTar(ctx context.Context, path string) ([]byte, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

	body, err := c.GetTar(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer body.Close()

	gz, err := gzip.NewReader(body)
	if err != nil {
		return nil, fmt.Errorf("open tar for %s: %w", dir, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar for %s: %w", dir, err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if filepath.Base(hdr.Name) != base {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, 64<<20))
		if err != nil {
			return nil, fmt.Errorf("read %s from tar: %w", base, err)
		}
		return data, nil
	}
	return nil, fmt.Errorf("%w: %s not in %s", ErrNotFound, base, dir)
}

// PutFile 以 tar 单文件形式上传一个小文件，用于同步认证配置、会话文件等。
func (c *Client) PutFile(ctx context.Context, remoteDir, name string, data []byte, mode int64) error {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Mode:     mode,
		Size:     int64(len(data)),
	}); err != nil {
		return fmt.Errorf("write tar header for %s: %w", name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write tar entry %s: %w", name, err)
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close tar for %s: %w", name, err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("close gzip for %s: %w", name, err)
	}
	return c.PutTar(ctx, remoteDir, &buf)
}
