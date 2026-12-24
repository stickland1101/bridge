// Package relay 是反向挂载模式下的汇聚点。
//
//	执行端  serve -connect ws://relay/v1/tunnel/register   主动外连并注册
//	控制面  shim / dash 按普通 HTTP/WS 访问某个"后端端口"
//
// relay 为每个后端在本机开一个 TCP 端口，把进来的每条连接映射成反向隧道上的
// 一条逻辑流，字节原样透传——它不解析业务字节，所以 shim 与执行端之间的
// HMAC 签名首尾一致，relay 也不需要理解任何上层协议。
//
// 空载语义：没有执行端挂载时该后端"不存在"，后端端口上的连接立即收到 503。
// shim 的健康探测因此判它不可用，会话回落本地。不唤醒、不启停、不等待。
package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/metrics"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// RegisterPath 是执行端注册的 WS 端点。
const RegisterPath = "/v1/tunnel/register"

// DefaultMaxConns 是每个后端端口允许的并发连接数上限。
// 正常负载是个位数（几条会话 + dash 的 keep-alive）；上限只为挡住失控的调用方。
// 可用环境变量 BRIDGE_RELAY_MAX_CONNS 或 -max-conns 覆盖。
const DefaultMaxConns = 0

// 转发缓冲默认值（第二部署容器内存优化，可独立回滚）：
//   - CopyBufferSize 是每条逻辑流每个方向 io.Copy 的缓冲，原为 32KiB；
//     降到 16KiB，每条活跃连接双向省 32KiB 堆。预计 20 条并发省 ~0.6MiB，
//     峰值更多。风险：大流量时拷贝次数增加，吞吐影响 <5%。
//   - WSBufferSize 是注册 WS 连接的读写缓冲，原为 32KiB；降到 16KiB。
//     预计每执行端省 32KiB。风险：注册帧很小，无实质影响。
//
// 两者均可用 BRIDGE_RELAY_COPY_BUFFER / BRIDGE_RELAY_WS_BUFFER 或旗标覆盖，
// 上下限 4KiB..1MiB。
const (
	DefaultCopyBufferSize = 16 << 10
	DefaultWSBufferSize   = 16 << 10
	MinRelayBufferSize    = 4 << 10
	MaxRelayBufferSize    = 1 << 20
)

// nextAddrOwner 给没有显式 AddrOwner 的 Server 分配进程内唯一身份。
var nextAddrOwner atomic.Uint64

// Config 配置 relay。
type Config struct {
	// Token 是启动时的共享密钥（没有 TokenSource 时用它）。
	Token string
	// TokenSource 在每次校验时取当前密钥。用它可以从文件读取，从而跟住
	// token 轮换：执行端换了新密钥并重连后，relay 不需要重启也能认。
	TokenSource func() string
	// TokenSourceFor 按执行端名取密钥（按名 token，2026-12-14 设备 enrollment）。
	// 非 nil 时优先于 TokenSource：每个后端可以有自己的 token 文件，控制面
	// 新增设备只需写策略，不再要求整组共用一个密钥。返回空串表示该名字没有
	// 可用密钥，注册会被拒绝（不会回落到共享 Token，避免意外放行）。
	TokenSourceFor func(name string) string
	// Backends 是允许注册的后端名；不在表里的名字一律拒绝，避免任意执行端占位。
	Backends []string
	// BackendsSource 让后端集合变成动态的：每次 SyncBackends 读一次，新增的名字
	// 立刻开监听并允许注册，消失的名字关监听并把挂在它上面的执行端踢下线。
	// 一份执行端策略就是一条后端——加账号不用重启 relay。
	//
	// 返回 nil 的语义是“这一轮读不到真相源”（目录暂时不可读/解析失败）：
	// SyncBackends 会保持现状不动。要表示“一个后端都没有”，请返回非 nil 空切片。
	BackendsSource func() []BackendSpec
	// BackendsFileStatsSource 返回 backends.json 热加载源的计数快照（单 relay
	// 直配模式用；nil 表示该模式没有文件源）。只用于 /v1/stats 可观测性，
	// 不参与后端集合决策。
	BackendsFileStatsSource func() BackendsFileStats
	// MaxConns 是每个后端的并发连接上限；<=0 取 BRIDGE_RELAY_MAX_CONNS
	// 或 DefaultMaxConns。
	MaxConns int
	// CopyBufferSize 是每条逻辑流每方向转发缓冲；<=0 取环境变量
	// BRIDGE_RELAY_COPY_BUFFER 或 DefaultCopyBufferSize，范围 4KiB..1MiB。
	CopyBufferSize int
	// WSBufferSize 是注册 WS 的读写缓冲；<=0 取环境变量
	// BRIDGE_RELAY_WS_BUFFER 或 DefaultWSBufferSize，范围 4KiB..1MiB。
	WSBufferSize int
	// Tunnel 调整隧道参数（测试用来缩短心跳）；V2 字段由握手协商决定，这里的值被忽略。
	Tunnel tunnel.Options
	// DetachDrain 控制后端从热加载真相源移除时是否先 drain 在途流再关闭旧隧道。
	// nil（默认）读环境变量 BRIDGE_RELAY_DETACH_DRAIN（缺省 true）。显式设为
	// false 或 BRIDGE_RELAY_DETACH_DRAIN=0 是运维逃生开关：恢复旧行为，立即
	// 关闭旧隧道，在途流会按 tunnel-closed 记 RELAY-STREAM-DROP。
	DetachDrain *bool
	// GroupKind 是本 relay group 的类型："colab"/"kaggle"/"modelscope" 或 "agent"
	// （空=未标注，测试默认）。leased-runtime 组的注册额外校验租约；agent 组注册
	// 成功会打告警（执行端本应已下线）。
	GroupKind string
	// LeaseFile 是活跃租约元数据文件（colab 组用来校验注册方呈现的 lease 标识），
	// 与 executor.Policy.LeaseFile 对应，格式见 sched 发布的 colab-lease.json。
	LeaseFile string
	// LeaseFiles 是 group 内全部策略的租约文件（去重）。组 B 同时挂 kaggle 与
	// modelscope 时两者租约文件不同，注册校验逐个文件匹配；为空时只用 LeaseFile。
	LeaseFiles []string
	// LeaseFilesByName 是注册名 -> 该执行端策略绑定的租约文件（去重）。
	// 非空时 verifyLease 只查 name 对应的文件；具名槽位注册（kaggle-<slug>[-N]）
	// 必须条目 Backend==name 且 ID==lease 逐租约绑定。仅遗留共享隧道名
	// （组类别名 colab/kaggle/modelscope 与旧探针名 kaggle-probe）保留 4:1
	// 兼容：条目 Backend 是槽位名，可与共享隧道名不同，如 kaggle-probe 对
	// kaggle-balsercamps{,-2,-3,-4}。未被任何策略枚举的槽位名走动态租约名
	// 路径（allowedName 的 leaseBackedName + verifyLease 严格扫描兜底）。
	// 为空时逐字回退 LeaseFiles/LeaseFile 旧语义。
	LeaseFilesByName map[string][]string
	// RequireLease 为 true 时，colab 组注册必须呈现与 LeaseFile 中活跃租约一致的
	// lease 标识，否则拒绝（无活跃租约或标识不符）。agent 组不走这条校验。
	RequireLease bool
	// LeaseGrace 为 true 时，colab 组允许缺省 lease 标识的注册（仅告警），供执行端
	// 升级的过渡窗口使用；lease 标识存在但不符时仍然拒绝。
	LeaseGrace bool
	// RegisterDedupeWindow 是注册幂等键的去重窗口；<=0 取
	// DefaultRegisterDedupeWindow（2 分钟）。只有带 id_key 的新执行端参与。
	RegisterDedupeWindow time.Duration
	// RegisterPaths 是额外的注册端点路径（按 provider 推导的
	// /v1/tunnel/register-<provider>）。默认 RegisterPath 始终注册；
	// 这里列出的路径与默认路径指向同一个 handleRegister。空 = 只有默认路径
	// （legacy 行为逐字不变）。
	RegisterPaths []string
	// Provider 是本组厂商名（组内策略 provider 一致时由 relaygroups 填），
	// 仅用于生命周期日志 schema 的 provider 字段；为空不影响路由。
	Provider string
	// ZstdMode is the relay data-plane codec state. Accepts "off", "shadow", or "on".
	// When empty, resolved from BRIDGE_RELAY_ZSTD env var (defaults to off, safe: no wire change).
	ZstdMode string
	// ZstdLevel is the zstd encoder level (1-22); <=0 means env default (3).
	ZstdLevel int
	// ZstdPlainBelow is the first-write plaintext cutoff (bytes); streams smaller than this
	// use plaintext. Set from BRIDGE_RELAY_ZSTD_PLAIN_BELOW env var.
	ZstdPlainBelow int
	// LifecycleLogf 接收一行结构化生命周期日志（单行 JSON，字段见
	// logLifecycle）。为空时回落到 Logf（带前缀的多组模式请显式设置，
	// 以便日志行保持纯 JSON 可解析）。旧的 Logf 文本行逐字保留。
	LifecycleLogf func(line string)
	// DeathSink 接收异常断开的死亡信号（写共享事件文件 + 死亡标记文件）。
	// nil 时只在内存里记一份（/v1/agents 的 dead 可见），不落盘。
	DeathSink DeathSink
	// AddrLocks 是同一进程内跨 group 共享的端口占用表。`executor relay -all`
	// 传入同一实例，避免两个 group 把同一个 listen.backend 各绑一次。
	// 单 group / 老调用方不传时 New 会建私有表，行为逐字不变。
	AddrLocks *AddrLocks
	// AddrOwner / AddrLabel 是上面那张表里本 Server 的身份与日志名。
	// 多 group 传 group id（如 "18883"），日志会显示 relay[18883]。
	// 空 Owner 由 New 分配进程内唯一值。
	AddrOwner string
	AddrLabel string
	// Logf 默认写标准 log。
	Logf func(format string, args ...any)
}

// BackendSpec 是一个后端名与它在本机的监听地址（shim 把 url 指向这个地址）。
type BackendSpec struct {
	Name string
	Addr string
}

// listenRetryBackoff 是绑端口失败后的最短重试间隔。策略是每 2 秒扫一次的，
// 没有退避时一个坏地址会把日志刷屏（2026-11-27 的 19002 双绑事故）。
const listenRetryBackoff = 30 * time.Second

type listenFailure struct {
	addr string
	at   time.Time
	err  string
}

// addrConflict 记录本 group 想绑的端口被同进程另一个 group 占住。
// 与 listenFailure 分开：冲突不是 net.Listen 失败，不该触发 30s 退避，
// 占用者一释放，下一轮 SyncBackends 就该立刻接管。
//
// 这个结构也进 relay-status.json 的 BackendStatus.Error，让面板能区分
// "同进程重复声明" 与 "外部进程抢占"。
type addrConflict struct {
	addr  string
	owner string
	at    time.Time
}

// rejectInfo 是最近一次 REGISTER 被拒的记录。name 为空表示握手阶段就失败、
// 还没解析出后端名（停用、upgrade/首帧失败等）。
type rejectInfo struct {
	reason string
	at     time.Time
}

// BackendStatus 是单个后端的监听/注册状态快照，供 relay-status.json 透出。
//
// 为什么需要它：绑端口失败（address in use）过去只写日志，面板只能看到
// "连不上"，分不清“端口被别的进程占着”和“没有执行端挂载”。这里把
// 监听是否成功、失败原因/时间、最近一次注册被拒原因一起交出去。
type BackendStatus struct {
	Name     string `json:"name"`
	Addr     string `json:"addr,omitempty"`
	Listen   bool   `json:"listen"`
	Error    string `json:"error,omitempty"`     // 监听失败原因（如 address already in use）
	FailedAt int64  `json:"failed_at,omitempty"` // 最近一次监听失败时间（unix 秒）
	Reject   string `json:"reject,omitempty"`    // 最近一次 REGISTER 被拒原因
	RejectAt int64  `json:"reject_at,omitempty"`
}

// StreamDropStats 是 RELAY-STREAM-DROP 的累计口径（进程内单调递增，重启清零）。
//
// 与日志口径分开：remote-rst 的日志按 backend 限频（5 分钟一行），
// Total/ByClass 仍是每一次计数，LogSuppressed 记录被限频吞掉的日志条数。
// 回测时日志行数用于和 727-916 行/4h 基线对比，本结构用于确认计数没有被
// 日志抑制掩盖。
type StreamDropStats struct {
	Total         uint64            `json:"total"`
	ByClass       map[string]uint64 `json:"by_class,omitempty"`
	LogSuppressed uint64            `json:"log_suppressed,omitempty"`
	LastAt        int64             `json:"last_at,omitempty"`
}

// RegisterRejectStats 是 REGISTER 拒绝的可观测口径：total 是真实拒绝次数
// （不受日志限频影响），logged/log_suppressed 是文本与生命周期日志的放行/
// 抑制拆分，by_reason 保留每个原因的次数，last_at 是最近一次拒绝时间。
type RegisterRejectStats struct {
	Total         uint64            `json:"total"`
	Logged        uint64            `json:"logged"`
	LogSuppressed uint64            `json:"log_suppressed"`
	ByReason      map[string]uint64 `json:"by_reason,omitempty"`
	LastAt        int64             `json:"last_at,omitempty"`
}

// RegisterRejectStatsView 把两类 REGISTER 拒绝分开：lease（租约缺失/不符/
// 失活）与 identity（runID 身份不符）。两者互不冲刷抑制窗口。
type RegisterRejectStatsView struct {
	Lease    RegisterRejectStats `json:"lease"`
	Identity RegisterRejectStats `json:"identity"`
}

// rejectCounters 是 RegisterRejectStats 的内部累加器。日志可能被限频，
// 这里的 total/by_reason 每次都增长；by_reason 的键是有限的原因文案。
type rejectCounters struct {
	total      atomic.Uint64
	logged     atomic.Uint64
	suppressed atomic.Uint64
	lastUnix   atomic.Int64
	reasons    sync.Map // reason -> *atomic.Uint64
}

func (c *rejectCounters) note(reason string, logged bool) {
	c.total.Add(1)
	if logged {
		c.logged.Add(1)
	} else {
		c.suppressed.Add(1)
	}
	c.lastUnix.Store(time.Now().Unix())
	if reason != "" {
		v, _ := c.reasons.LoadOrStore(reason, &atomic.Uint64{})
		v.(*atomic.Uint64).Add(1)
	}
}

func (c *rejectCounters) snapshot() RegisterRejectStats {
	out := RegisterRejectStats{
		Total:         c.total.Load(),
		Logged:        c.logged.Load(),
		LogSuppressed: c.suppressed.Load(),
		LastAt:        c.lastUnix.Load(),
	}
	c.reasons.Range(func(key, value any) bool {
		reason, ok := key.(string)
		if !ok || reason == "" {
			return true
		}
		counter, ok := value.(*atomic.Uint64)
		if !ok {
			return true
		}
		if out.ByReason == nil {
			out.ByReason = make(map[string]uint64)
		}
		out.ByReason[reason] = counter.Load()
		return true
	})
	return out
}

// HotReloadStats 是 SyncBackends 热加载路径的累计口径。
// LastAdded/LastRemoved 只保留最近一次产生变更的结果；Syncs 每轮都会增长，
// 用来区分“轮询停了”和“轮询正常但后端没变”。
type HotReloadStats struct {
	Syncs             uint64   `json:"syncs"`
	Added             uint64   `json:"added"`
	Removed           uint64   `json:"removed"`
	SourceUnavailable uint64   `json:"source_unavailable,omitempty"`
	LastSyncAt        int64    `json:"last_sync_at,omitempty"`
	LastChangeAt      int64    `json:"last_change_at,omitempty"`
	LastAdded         []string `json:"last_added,omitempty"`
	LastRemoved       []string `json:"last_removed,omitempty"`
}

// hotReloadCounters 是 HotReloadStats 的内部累加器。计数用 atomic，
// 最近变更列表用短锁：SyncBackends 可能同时被轮询、REGISTER 兜底和
// SIGHUP 触发。
type hotReloadCounters struct {
	syncs             atomic.Uint64
	added             atomic.Uint64
	removed           atomic.Uint64
	sourceUnavailable atomic.Uint64
	lastSyncUnix      atomic.Int64
	lastChangeUnix    atomic.Int64

	mu          sync.Mutex
	lastAdded   []string
	lastRemoved []string
}

func (h *hotReloadCounters) noteChange(added, removed []string) {
	if len(added) == 0 && len(removed) == 0 {
		return
	}
	h.added.Add(uint64(len(added)))
	h.removed.Add(uint64(len(removed)))
	h.lastChangeUnix.Store(time.Now().Unix())
	h.mu.Lock()
	h.lastAdded = append([]string(nil), added...)
	h.lastRemoved = append([]string(nil), removed...)
	h.mu.Unlock()
}

func (h *hotReloadCounters) snapshot() HotReloadStats {
	out := HotReloadStats{
		Syncs:             h.syncs.Load(),
		Added:             h.added.Load(),
		Removed:           h.removed.Load(),
		SourceUnavailable: h.sourceUnavailable.Load(),
		LastSyncAt:        h.lastSyncUnix.Load(),
		LastChangeAt:      h.lastChangeUnix.Load(),
	}
	h.mu.Lock()
	out.LastAdded = append([]string(nil), h.lastAdded...)
	out.LastRemoved = append([]string(nil), h.lastRemoved...)
	h.mu.Unlock()
	return out
}

// Reject 是最近一次 REGISTER 被拒的外部视图。
type Reject struct {
	Name   string
	Reason string
	At     time.Time
}

// Server 持有已注册的执行端并负责转发。
type Server struct {
	cfg     Config
	wire *wireCounters
	started time.Time
	enabled atomic.Bool // 面板/控制文件可以停用一个 group；false 时拒绝新注册
	// backendsReady 表示最近一次读取 BackendsSource 成功（空表也算；静态
	// cfg.Backends 恒为 true）。读不到真相源（nil）时注册拒绝只是瞬时故障，
	// 不能告诉执行端“设备已删除”，否则 relay 启动/策略目录抖动会把仍有效
	// 的设备自卸载。
	backendsReady atomic.Bool
	allowed       map[string]bool
	replay        *auth.ReplayCache
	upgrader      websocket.Upgrader
	copyPool      sync.Pool

	mu      sync.RWMutex
	agents  map[string]*agent
	dead    map[string]DeadInfo      // 异常断开、尚未重新注册的执行端（ROOTFIX-L2）
	slots   map[string]chan struct{} // 每后端的连接配额
	rejects map[string]rejectInfo    // 后端名 -> 最近一次 REGISTER 被拒原因（"" = 握手期）
	regs    map[string]regRecord     // 后端名 -> 最近一次接受的注册（幂等键 / runID / fence）

	// 阶段 3 fencing：generation 进程内全局单调；streamDrops 统计顶替/断联
	// 期间被杀的流，测试用它区分“drain”与“RST”。
	nextGeneration atomic.Uint64
	streamDrops    atomic.Uint64

	// STREAM-DROP 可观测口径：按 class 累计、被限频吞掉的日志条数、
	// 最近一次计数时间。与 streamDrops 总量一起进 /v1/stats 与
	// relay-status.json，回测不再只能靠 grep 日志。
	streamDropClasses    sync.Map // class -> *atomic.Uint64
	streamDropSuppressed atomic.Uint64
	streamDropLastUnix   atomic.Int64

	// 动态后端热加载计数：每轮 SyncBackends 自增，新增/移除累计，
	// 最近一次变更列表供 enroll 回测确认“免重启认新 backend”。
	hotReload hotReloadCounters

	// 关闭屏障：closing 置位后拒绝新注册；Close 会等所有注册处理器退出才
	// 返回。否则进程/测试退出时处理器还在异步写死亡标记（events.jsonl 等），
	// 轻则丢事件，重则写进一个已经被删掉的临时目录。
	// handlerMu 只用来保证 handlers.Add 与 Close 里的 Wait 有确定的先后。
	closing   atomic.Bool
	handlerMu sync.Mutex
	handlers  sync.WaitGroup
	// detached 记录已被同名注册顶替、正在 drain 的旧隧道。它们不在 agents
	// 表里，但 Close 必须一起收掉，否则对应处理器会一直等 mux.Done。
	detached map[*agent]struct{}

	// detachDrain 是解析后的后端移除 drain 开关（默认 true；false=逃生开关
	// 立即关）。仅作用于 detachBackend，不影响同名顶替/租约轮换的 drain 语义。
	detachDrain bool

	// 动态后端：specMu 保护 specs/listeners，不与上面的 agents 锁混用，
	// 避免「关监听」时阻塞注册/转发。
	specMu     sync.Mutex
	specs      map[string]string // 后端名 -> 本机监听地址
	listeners  map[string]net.Listener
	addrs      map[string]string        // 本机地址 -> 占用它的后端名（"" = 本进程保留，如 group 注册端口）
	listenFail map[string]listenFailure // 后端名 -> 最近一次绑端口失败（退避用）

	// 跨 group 端口锁：与 addrs（本 group 可见）互补，specMu -> addrLocks.mu。
	addrLocks     *AddrLocks
	addrOwner     string
	addrLabel     string
	addrConflicts map[string]addrConflict // 后端名 -> 被同进程哪个 group 占住

	emptyLog sync.Map // 后端名 -> *rateLog，空载拒绝日志限频
	// leaseRejectLog 记录 REGISTER lease reject 的限频状态，键是
	// "name\x00lease"。租约轮换后旧执行端会用旧 lease 标识反复重试，
	// 按 backend+旧标识 60s 抑制，窗口内只留首条并在下一次放行时带出计数。
	leaseRejectLog   sync.Map
	leaseRejectStats rejectCounters
	// idRejectLog 记录 REGISTER-ID-REJECT 的限频状态，键是
	// "name\x00reason"。不同 runID 抢健康同名隧道时，执行端会按退避节奏
	// 持续重试；拒绝判定不变，但同一原因只留首条日志，并累计可观测计数。
	idRejectLog   sync.Map
	idRejectStats rejectCounters
	// fenceRejectLog 记录 FENCE-REJECT 的限频状态，键是 "op\x00name"。
	// 空载后端被探活方反复 forward 时，同一个 name 的拒绝曾经每 5 秒刷一行
	// （问题清单 #48）；按 (op,name) 抑制 + 空载快速路径后，只有真 stale
	// forward 会走到这里，仍保留首条与窗口汇总。
	fenceRejectLog sync.Map
	// streamDropLog 记录 RELAY-STREAM-DROP 的限频状态，键是 backend 名。
	// 只用于 err=<nil> 的“正常关闭但流已作废”这一类：执行端处理完请求
	// 主动 RST 是常态，健康探活每 5 秒一次，逐条记会刷满日志（问题清单 #48）。
	// err 非 nil 的真异常（隧道断开/流被复位）仍逐条记录，不进这里。
	streamDropLog sync.Map
}

type agent struct {
	name   string
	mux    *tunnel.Mux
	remote string
	since  time.Time

	// fence 是本次注册的持有凭证：(全局单调 generation, 随机 token)。
	// 关闭/注销/转发都要带它，relay 在 mu 下原子比对，旧持有者写回被拒。
	fence fence
	// runID 是 frp 风格实例身份：同实例重连可顶替，不同实例同名拒绝。
	// idKey 是 NATS 风格幂等键，2 分钟内重复请求按去重处理。
	runID string
	idKey string
	// lease 是注册时绑定的租约标识（RequireLease 组非空）。租约轮换后
	// 旧 lease 的注册失效，新 lease 注册接管旧隧道。
	lease string
	// closeFIN 表示注册方声明正常关流会先发 FIN（新执行端）。只有这类
	// 对端发来的 RST 才能判定为真异常；旧执行端正常 Close 也只发 RST。
	closeFIN bool

	// retiring 标记这条隧道已被同名新注册顶替、正在 drain 旧流。
	// handleConn 取到旧 agent 时会重新解析到当前 agent，避免顶替竞态里
	// 新连接落到马上要关的隧道上。
	retiring atomic.Bool

	// closed 记录 relay 自己关闭这条隧道的原因（空 = 对端断开）。
	// 断开分类（planned/abnormal）靠它区分“运维动作”与“执行端真死了”。
	// 由 s.mu 保护。
	closed string
}

// retirePollInterval 是旧隧道 drain 时的轮询间隔。抽成变量便于单测缩短等待。
var retirePollInterval = 200 * time.Millisecond

// legacySharedTunnelNames 是仍兼容的共享隧道名：组类别名与旧探针名。
// 这些名字下多台租约共用一个隧道名（4:1），条目 Backend 是槽位名而非
// 隧道名，故只豁免 Backend==name；ID==lease 且活跃仍必须成立。具名槽位
// 注册名（kaggle-balsercamps、colab-a 等）不在此列，须逐租约绑定。
var legacySharedTunnelNames = map[string]bool{
	"colab": true, "kaggle": true, "kaggle-probe": true, "modelscope": true,
}

func isLegacySharedTunnelName(name string) bool {
	return legacySharedTunnelNames[name]
}

// allowedName 报告某个后端名当前是否允许注册。
// 除策略白名单外，活跃租约文件里有 Backend==name 条目的具名槽位也放行
// （动态每租约名）：新账号/新槽位策略未枚举时不挡注册，端口由策略
// 热加载补上；仍须过 HMAC 验签与 verifyLease 绑定校验。
func (s *Server) allowedName(name string) bool {
	s.mu.RLock()
	ok := s.allowed[name]
	s.mu.RUnlock()
	if ok {
		return true
	}
	return s.leaseBackedName(name)
}

// leaseFilesUnion 返回本 group 全部租约文件（去重、确定性顺序）。
func (s *Server) leaseFilesUnion() []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	names := make([]string, 0, len(s.cfg.LeaseFilesByName))
	for n := range s.cfg.LeaseFilesByName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, f := range s.cfg.LeaseFilesByName[n] {
			add(f)
		}
	}
	for _, f := range s.cfg.LeaseFiles {
		add(f)
	}
	add(s.cfg.LeaseFile)
	return out
}

// leaseBackedName 报告 name 是否是租约文件里 Backend==name 的活跃条目。
// 只读本机小文件；注册是低频路径，文件读失败按未命中处理。
func (s *Server) leaseBackedName(name string) bool {
	if name == "" {
		return false
	}
	now := time.Now().Unix()
	for _, file := range s.leaseFilesUnion() {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var doc leaseFileDoc
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		for _, l := range doc.Leases {
			if l.Backend == name && l.leaseActive(now) {
				return true
			}
		}
	}
	return false
}

// slotFor 返回某个后端的连接配额（动态后端按需创建）；未设上限返回 nil。
func (s *Server) slotFor(name string) chan struct{} {
	if s.cfg.MaxConns <= 0 {
		return nil
	}
	s.mu.RLock()
	slot := s.slots[name]
	s.mu.RUnlock()
	if slot != nil {
		return slot
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slot = s.slots[name]; slot == nil && s.cfg.MaxConns > 0 {
		slot = make(chan struct{}, s.cfg.MaxConns)
		s.slots[name] = slot
	}
	return slot
}

// SyncBackends 把「期望的后端集合」对齐到实际监听：新增的开端口、消失的关端口。
//
// 这是 relay 的热加载入口。执行端策略是唯一真相源（executor apply 写出来的
// backends.json 与策略目录），relay 只负责让端口与白名单跟上，所以加一个账号
// 不需要重启 relay —— 已经在跑的会话也不会被打断。
//
// 端口起不来（被占用）时只跳过这一个后端并记日志：一个坏策略不能拖垮整个 relay，
// 其它后端继续服务。返回本次新增/移除的名字，便于调用方打日志、测试断言。
func (s *Server) SyncBackends() (added, removed []string) {
	if !s.Enabled() {
		// 停用中的 group 不重新打开后端端口；启用时调用方会再同步一次。
		return nil, nil
	}
	if s.cfg.BackendsSource == nil {
		return nil, nil
	}
	items := s.cfg.BackendsSource()
	s.hotReload.syncs.Add(1)
	s.hotReload.lastSyncUnix.Store(time.Now().Unix())
	if items == nil {
		// nil 表示“这次读不到真相源”（目录暂时不可读/解析失败）：
		// 保持现有后端不动，不能因为一次瞬时错误把所有在线执行端踢下线；
		// 同时把 ready 置回 false，让拒绝保持瞬时语义。
		s.hotReload.sourceUnavailable.Add(1)
		s.backendsReady.Store(false)
		return nil, nil
	}
	s.backendsReady.Store(true)
	want := make(map[string]string)
	for _, spec := range items {
		if spec.Name == "" || spec.Addr == "" {
			continue
		}
		if spec.Addr != "" && !strings.Contains(spec.Addr, ":") {
			s.cfg.Logf("BACKEND %s 地址缺少端口：%q，跳过", spec.Name, spec.Addr)
			continue
		}
		want[spec.Name] = spec.Addr
	}

	s.specMu.Lock()
	defer s.specMu.Unlock()

	for name, ln := range s.listeners {
		if _, ok := want[name]; ok {
			continue
		}
		addr := s.specs[name]
		if s.sharedByOther(name, ln) {
			// 地址被别的后端复用：只摘掉自己的条目，别关共享的 socket。
			delete(s.listeners, name)
			delete(s.specs, name)
			if cur, ok := s.addrs[addr]; ok && cur == name {
				for other, oln := range s.listeners {
					if oln == ln {
						s.addrs[addr] = other
						break
					}
				}
			}
			s.detachBackend(name)
			delete(s.addrConflicts, name)
			removed = append(removed, name)
			continue
		}
		// 后端被移除：先关监听（新请求立即失败），再踢掉已挂载的执行端。
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			// 关不掉就保留条目，下一轮再试；不能让 map 与实际 socket 脱节。
			s.cfg.Logf("BACKEND %s 关闭监听 %s 失败：%v（保留条目，稍后重试）", name, addr, err)
			continue
		}
		delete(s.listeners, name)
		delete(s.specs, name)
		delete(s.listenFail, name)
		delete(s.addrConflicts, name)
		s.addrLocks.Release(addr, s.addrOwner)
		if cur, ok := s.addrs[addr]; ok && cur == name {
			delete(s.addrs, addr)
		}
		s.detachBackend(name)
		removed = append(removed, name)
	}
	// 策略里已经删掉的后端不再需要退避记录：否则状态文件会一直报一个
	// 早已不存在的端口的绑失败。
	for name := range s.listenFail {
		if _, ok := want[name]; !ok {
			delete(s.listenFail, name)
		}
	}
	for name := range s.addrConflicts {
		if _, ok := want[name]; !ok {
			delete(s.addrConflicts, name)
		}
	}
	for name, addr := range want {
		curAddr, listening := s.specs[name]
		ln, hasLn := s.listeners[name]
		if hasLn && listening && sameAddr(curAddr, addr) {
			continue
		}

		// 目标地址已被本进程持有：别的后端绑着就复用它的 listener；被保留
		// （group 注册端口）就静默跳过。两者都不调 net.Listen、不记错误。
		if holder, ok := s.holderOf(addr); ok {
			if holder == "" {
				continue
			}
			if hln := s.listeners[holder]; hln != nil {
				s.listeners[name] = hln
				s.specs[name] = addr
				s.attachBackend(name)
				delete(s.listenFail, name)
				if hasLn && ln != hln {
					s.closeOld(name, curAddr, ln)
				}
				s.cfg.Logf("BACKEND %s 复用本进程已绑定的地址 %s（由后端 %s 持有）", name, addr, holder)
				added = append(added, name)
				continue
			}
			delete(s.addrs, addr) // 索引陈旧：持有者的监听已经不在了
		}

		// 同名后端改了监听地址、或首次开端口。先在新地址开监听，成功后再关
		// 旧端口：端口写错时旧后端仍然可用，不会因为一次坏配置把在线执行端断掉。
		//
		// 先占进程级端口锁再 net.Listen。`-all` 下另一个 group 可能已经因
		// canonical/backends.json 重复声明绑了同一端口；本 group 看到占用就跳过，
		// 而不是让内核给出 bind: address already in use（监听者其实是本进程）。
		if ok, owner := s.addrLocks.Claim(addr, s.addrOwner, s.addrLabel); !ok {
			c := s.addrConflicts[name]
			if c.owner != owner || c.addr != addr {
				s.cfg.Logf("BACKEND %s 跳过 listen %s：本进程 relay[%s] 已绑定（跨 group 重复声明，避免二次 bind）", name, addr, owner)
				s.addrConflicts[name] = addrConflict{addr: addr, owner: owner, at: time.Now()}
			}
			continue
		}
		delete(s.addrConflicts, name)
		if !s.mayListen(name, addr) {
			s.addrLocks.Release(addr, s.addrOwner)
			continue
		}
		nln, err := net.Listen("tcp", addr)
		if err != nil {
			s.addrLocks.Release(addr, s.addrOwner)
			s.listenFail[name] = listenFailure{addr: addr, at: time.Now(), err: err.Error()}
			s.cfg.Logf("BACKEND %s listen %s: %v（%s 后重试）", name, addr, err, listenRetryBackoff)
			continue
		}
		s.listeners[name] = nln
		s.specs[name] = addr
		s.addrs[addr] = name
		s.attachBackend(name)
		delete(s.listenFail, name)
		if hasLn && ln != nil {
			s.closeOld(name, curAddr, ln)
			s.cfg.Logf("relay backend %s -> %s（地址热更新，旧端口 %s 已释放）", name, nln.Addr(), curAddr)
		} else {
			s.cfg.Logf("relay backend %s -> %s（热加载）", name, nln.Addr())
		}
		go s.ServeBackend(nln, name)
		added = append(added, name)
	}
	sort.Strings(added)
	sort.Strings(removed)
	s.hotReload.noteChange(added, removed)
	return added, removed
}

// ReserveAddr 把 addr 记为本进程已持有的地址（例如 group 自己的注册端口）。
// 之后任何期望绑定同一地址的动态后端都会被静默跳过，不会再每 2 秒
// net.Listen 失败一次刷日志。
func (s *Server) ReserveAddr(addr string) {
	if addr == "" {
		return
	}
	s.specMu.Lock()
	if s.addrs == nil {
		s.addrs = map[string]string{}
	}
	s.addrs[addr] = ""
	// 跨 group 也可见：另一个 group 的策略若也声明这个端口，直接跳过。
	if ok, owner := s.addrLocks.Claim(addr, s.addrOwner, s.addrLabel); !ok {
		s.cfg.Logf("保留地址 %s 已被本进程 relay[%s] 占用（仍以本 group 已绑定为准）", addr, owner)
	}
	s.specMu.Unlock()
}

// attachBackend 放开注册白名单并准备连接配额。
func (s *Server) attachBackend(name string) {
	s.mu.Lock()
	s.allowed[name] = true
	if s.cfg.MaxConns > 0 && s.slots[name] == nil {
		s.slots[name] = make(chan struct{}, s.cfg.MaxConns)
	}
	s.mu.Unlock()
}

// detachBackend 撤销白名单、配额，并排空挂在该名下的执行端。
//
// 策略文件重写/账号轮换时后端可能短暂从 BackendsSource 消失：监听端口要
// 立即关闭并摘牌，不再接新注册/新连接；但旧隧道上的在途请求不能随控制面
// 一起被直接切断（否则每条在途流都被记成 tunnel-closed STREAM-DROP）。
// 与同名顶替一致，先把旧 agent 摘牌、挂进 detached，等它自然排空后再关。
func (s *Server) detachBackend(name string) {
	s.mu.Lock()
	delete(s.allowed, name)
	delete(s.slots, name)
	ag := s.agents[name]
	delete(s.agents, name)
	delete(s.regs, name)
	if ag != nil {
		if s.detached == nil {
			s.detached = make(map[*agent]struct{})
		}
		s.detached[ag] = struct{}{}
		ag.retiring.Store(true)
		if ag.closed == "" {
			ag.closed = "backend-removed"
		}
	}
	var streams int
	if ag != nil {
		streams = ag.mux.Stats().Streams
	}
	s.mu.Unlock()
	if ag != nil {
		if !s.detachDrain {
			s.cfg.Logf("BACKEND-REMOVED name=%s remote=%s old_streams=%d action=close escape=true",
				name, ag.remote, streams)
			s.closeDetached(ag, "backend-removed")
			return
		}
		s.cfg.Logf("BACKEND-REMOVED name=%s remote=%s old_streams=%d action=drain",
			name, ag.remote, streams)
		s.retireAgent(ag)
	}
}

// retireAgent 回收被同名新注册顶替的旧隧道。
//
// 关键点：**不主动杀流**。旧隧道已从 agents 表摘下、retiring 已置位，
// 不会再有新的控制面连接落到它上面；在途的流交给对端自然结束（HTTP
// 请求完成 / 会话关闭）。等 Streams 归零后才关隧道。已经死掉的隧道
// 直接 Close 释放资源。这样重注册风暴不再制造 RELAY-STREAM-DROP。
func (s *Server) retireAgent(ag *agent) {
	if ag == nil {
		return
	}
	if ag.mux.Err() != nil {
		// 旧隧道已经死了，它的 Done goroutine 会记 DISCONNECT；这里只回收资源。
		s.closeDetached(ag, "replaced-dead")
		return
	}
	// 在启动 goroutine 前读一次轮询间隔：单测在 Cleanup 里恢复这个全局变量，
	// goroutine 里再读会与 Cleanup 写竞争。
	poll := retirePollInterval
	go func() {
		t := time.NewTicker(poll)
		defer t.Stop()
		for {
			select {
			case <-ag.mux.Done():
				return
			case <-t.C:
			}
			if ag.mux.Err() != nil {
				return
			}
			if ag.mux.Stats().Streams > 0 {
				continue
			}
			// Streams==0 且旧隧道再也不会接新流，可以安全关闭。
			s.cfg.Logf("REGISTER-RETIRE name=%s old_remote=%s streams=0（旧隧道已排空，关闭）",
				ag.name, ag.remote)
			s.closeDetached(ag, "replaced-drained")
			return
		}
	}()
}

// sharedByOther 报告除 name 之外是否还有后端用着同一个 listener。
func (s *Server) sharedByOther(name string, ln net.Listener) bool {
	for other, oln := range s.listeners {
		if other != name && oln == ln {
			return true
		}
	}
	return false
}

// holderOf 返回本进程已经占用 addr 的后端名；"" 表示已被保留但不是后端。
func (s *Server) holderOf(addr string) (string, bool) {
	for a, name := range s.addrs {
		if sameAddr(a, addr) {
			return name, true
		}
	}
	return "", false
}

// mayListen 实现绑端口失败的退避：同一地址失败后 30 秒内不再重试；期望
// 地址变了则立即重试。
func (s *Server) mayListen(name, addr string) bool {
	f, ok := s.listenFail[name]
	if !ok {
		return true
	}
	if !sameAddr(f.addr, addr) {
		return true
	}
	return time.Since(f.at) >= listenRetryBackoff
}

// closeOld 关闭改地址前的旧监听；失败只记日志、不动新条目。
func (s *Server) closeOld(name, addr string, ln net.Listener) {
	if ln == nil {
		return
	}
	if s.sharedByOther(name, ln) {
		// 还有别的后端在用它：不关 socket，但要把地址归属转给仍在用的后端，
		// 否则索引会指向已改地址的 name。
		if cur, ok := s.addrs[addr]; ok && cur == name {
			for other, oln := range s.listeners {
				if other != name && oln == ln {
					s.addrs[addr] = other
					break
				}
			}
		}
		return
	}
	if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		s.cfg.Logf("BACKEND %s 关闭旧监听 %s 失败：%v（保留地址索引）", name, addr, err)
		return
	}
	s.addrLocks.Release(addr, s.addrOwner)
	if cur, ok := s.addrs[addr]; ok && cur == name {
		delete(s.addrs, addr)
	}
}

// sameAddr 判断两个监听地址是否指向同一端口。空 host / 0.0.0.0 / :: 视为
// 通配，和任何 host 的同端口地址都算冲突。
func sameAddr(a, b string) bool {
	if a == b {
		return true
	}
	ah, ap, err1 := net.SplitHostPort(a)
	bh, bp, err2 := net.SplitHostPort(b)
	if err1 != nil || err2 != nil || ap != bp {
		return false
	}
	return ah == bh || isWildcardHost(ah) || isWildcardHost(bh)
}

func isWildcardHost(h string) bool {
	return h == "" || h == "0.0.0.0" || h == "::"
}

// CloseBackends 关掉动态后端的所有监听（静态后端由调用方自己管）。
// 关不掉的条目保留在 map 里，避免与实际 socket 脱节。
func (s *Server) CloseBackends() {
	s.specMu.Lock()
	defer s.specMu.Unlock()
	seen := make(map[net.Listener]bool)
	for name, ln := range s.listeners {
		if seen[ln] {
			delete(s.listeners, name)
			delete(s.specs, name)
			continue
		}
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			s.cfg.Logf("BACKEND %s 关闭监听失败：%v（保留条目）", name, err)
			continue
		}
		seen[ln] = true
		addr := s.specs[name]
		delete(s.listeners, name)
		delete(s.specs, name)
		s.addrLocks.Release(addr, s.addrOwner)
		if cur, ok := s.addrs[addr]; ok && cur == name {
			delete(s.addrs, addr)
		}
	}
}

// token 返回当前用于校验的共享密钥（按名 token 见 tokenFor）。
func (s *Server) token() string {
	if s.cfg.TokenSource != nil {
		return s.cfg.TokenSource()
	}
	return s.cfg.Token
}

// tokenFor 返回某个执行端名对应的密钥。按名 token 源存在时绝不回落共享
// token：否则一个误配置就会让所有设备共用同一把钥匙。
func (s *Server) tokenFor(name string) string {
	if s.cfg.TokenSourceFor != nil {
		return strings.TrimSpace(s.cfg.TokenSourceFor(name))
	}
	return s.token()
}

// leaseFileEntry 是活跃租约文件里的单条租约（只取校验需要的字段）。
// 与 sched.ColaLease / colab-lease.json 对齐；这里用最小本地结构避免 relay
// 反向依赖 sched（会引入更粗的耦合）。
type leaseFileEntry struct {
	Backend   string `json:"backend"`
	ID        string `json:"id"`
	Status    string `json:"status"`
	Relay     string `json:"relay,omitempty"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
}

type leaseFileDoc struct {
	Leases []leaseFileEntry `json:"leases"`
}

// leaseActive 报告一条租约是否处于可注册的活跃态：status 为 active/running，
// 或控制器已签发但平台 deploying 窗口尚未翻 active 的 starting（旧文件未写
// status 时亦按活跃处理），且未过 expires_at。starting 只是注册时可接受的
// 活跃态：注册仍需 HMAC token 校验、精确 lease id 与未过期三项绑定，
// draining/lost/stopped 与过期条目仍拒绝。
func (l leaseFileEntry) leaseActive(now int64) bool {
	if l.ExpiresAt != 0 && l.ExpiresAt < now {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(l.Status)) {
	case "", "active", "running", "starting":
		return true
	default:
		return false
	}
}

// verifyLease 校验注册方呈现的 lease 标识是否与活跃租约文件一致。
// 返回空串表示通过；否则返回拒绝原因（用于 noteReject + 日志）。
//
// 语义：
//   - lease 为空：LeaseGrace 过渡期放行（仅告警）；否则拒绝（缺 lease 标识）。
//   - LeaseFilesByName 非空且 name 有绑定：只查 name 绑定的租约文件；
//     具名槽位注册须条目 Backend==name 且 ID==lease 且活跃（逐租约绑定），
//     仅遗留共享名（isLegacySharedTunnelName）豁免 Backend==name 走 4:1。
//   - name 无绑定文件：动态每租约名兜底——全组租约文件按 Backend==name
//     严格扫描（与 allowedName 的 leaseBackedName 同口径）。
//   - LeaseFilesByName 为空：回退旧语义（LeaseFiles/LeaseFile + backend==name + id==lease）。
//     两种路径都区分"无活跃租约"与"标识不符"以便排查。
func (s *Server) verifyLease(name, lease string) string {
	// lease 是 opaque 标识，首尾空白不携带身份语义：环境变量行尾、JSON 缩进
	// 残留都可能把同一个 ID 变成“不符”的误拒。只做归一化，不改变精确匹配。
	lease = strings.TrimSpace(lease)
	if lease == "" {
		if s.cfg.LeaseGrace {
			s.cfg.Logf("WARN REGISTER lease grace: name=%s 未带 lease 标识（过渡期放行，请尽快升级执行端）", name)
			return ""
		}
		return "缺少 lease 标识"
	}
	if len(s.cfg.LeaseFilesByName) > 0 {
		files, ok := s.cfg.LeaseFilesByName[name]
		if !ok || len(files) == 0 {
			// 动态每租约名：策略尚未枚举该槽位时全组严格扫描兜底。
			files = s.leaseFilesUnion()
			if len(files) == 0 {
				return "无活跃租约"
			}
			return s.verifyLeaseInFiles(name, lease, files, true)
		}
		return s.verifyLeaseInFiles(name, lease, files, false)
	}
	if len(s.cfg.LeaseFiles) == 0 && s.cfg.LeaseFile == "" {
		return "relay group 未配置 lease_file，无法校验租约"
	}
	files := s.cfg.LeaseFiles
	if len(files) == 0 {
		files = []string{s.cfg.LeaseFile}
	}
	return s.verifyLeaseInFiles(name, lease, files, true)
}

// verifyLeaseInFiles 在给定文件集合里查活跃租约。requireBackend 为 true 走
// 严格语义（条目 Backend 必须等于注册名且 ID==lease 且活跃）；为 false 时
// 按 ID..活跃找条目，具名槽位另须 Backend==name，遗留共享名豁免此项。
// scopedSeen 记下"命中过范围"的条目：旧语义下是 backend==name，新语义下是
// id==lease；用于把"ID 不活跃/不符"与"根本没有活跃租约"区分开。
func (s *Server) verifyLeaseInFiles(name, lease string, files []string, requireBackend bool) string {
	now := time.Now().Unix()
	scopedSeen := false
	readErr := ""
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			readErr = "读取活跃租约文件失败: " + err.Error()
			continue
		}
		var doc leaseFileDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			readErr = "活跃租约文件解析失败: " + err.Error()
			continue
		}
		for _, l := range doc.Leases {
			leaseID := strings.TrimSpace(l.ID)
			if requireBackend {
				if l.Backend != name {
					continue
				}
				scopedSeen = true
				if leaseID == lease && l.leaseActive(now) {
					return ""
				}
				continue
			}
			if leaseID != lease {
				continue
			}
			scopedSeen = true
			// 具名槽位须 Backend==name 逐租约绑定；遗留共享名（组类别名/
			// kaggle-probe）保留 4:1：槽位 Backend 可不同于共享隧道名。
			if (l.Backend == name || isLegacySharedTunnelName(name)) && l.leaseActive(now) {
				return ""
			}
		}
	}
	if scopedSeen {
		return "lease 标识与活跃租约不符"
	}
	if readErr != "" {
		return readErr
	}
	return "无活跃租约"
}

// leaseRejectLogWindow 是 REGISTER lease reject 的抑制窗口。租约轮换后旧
// 执行端会带着旧 lease 标识持续重试，不抑制会按重试频率刷屏；默认 60s。
// 与其它限频窗口一样用 atomic 保存，测试可缩短窗口验证计数语义。
var leaseRejectLogWindowNanos atomic.Int64

func leaseRejectLogWindow() time.Duration {
	return time.Duration(leaseRejectLogWindowNanos.Load())
}

func setLeaseRejectLogWindow(d time.Duration) {
	leaseRejectLogWindowNanos.Store(int64(d))
}

func leaseLogValue(v string) string {
	if v == "" {
		return `"missing"`
	}
	if len(v) > 80 {
		v = v[:80] + "..."
	}
	return strconv.Quote(v)
}

// expectedLeaseSummary 返回当前租约文件里该注册名期望的活跃 lease id 摘要，
// 仅用于拒绝日志的 expected/actual 对照，不参与校验判定。
func (s *Server) expectedLeaseSummary(name string) string {
	now := time.Now().Unix()
	var files []string
	requireBackend := true
	if len(s.cfg.LeaseFilesByName) > 0 {
		if bound, ok := s.cfg.LeaseFilesByName[name]; ok && len(bound) > 0 {
			files = bound
			requireBackend = false
		} else {
			files = s.leaseFilesUnion()
		}
	} else if len(s.cfg.LeaseFiles) > 0 {
		files = s.cfg.LeaseFiles
	} else if s.cfg.LeaseFile != "" {
		files = []string{s.cfg.LeaseFile}
	}
	seen := map[string]bool{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var doc leaseFileDoc
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		for _, l := range doc.Leases {
			id := strings.TrimSpace(l.ID)
			if !l.leaseActive(now) || id == "" {
				continue
			}
			if requireBackend {
				if l.Backend != name {
					continue
				}
			} else if !isLegacySharedTunnelName(name) && l.Backend != name {
				continue
			}
			seen[id] = true
		}
	}
	if len(seen) == 0 {
		return "none"
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// logLeaseReject 记录一次 lease 校验拒绝：同 backend+旧 lease 标识 60s 内
// 只记首条，窗口结束时把此前抑制次数一并带出；文本日志与生命周期日志共用
// 同一个放行判定，避免只压住其中一路。日志带 expected/actual 摘要便于直接
// 对照“期望哪个租约、实际带了哪个”。
func (s *Server) logLeaseReject(name, lease, reason string) {
	v, _ := s.leaseRejectLog.LoadOrStore(name+"\x00"+lease, &rateLog{})
	rl := v.(*rateLog)
	ok, note := rl.allow(time.Now().Unix(), leaseRejectLogWindow())
	s.leaseRejectStats.note(reason, ok)
	if !ok {
		return
	}
	expected := leaseLogValue(s.expectedLeaseSummary(name))
	actual := leaseLogValue(lease)
	s.cfg.Logf("REGISTER lease reject name=%s lease=%s expected=%s actual=%s: %s%s",
		name, actual, expected, actual, reason, note)
	s.logLifecycle("error", "error", name, fmt.Sprintf(
		"registration rejected: lease check failed: expected=%s actual=%s: %s%s",
		expected, actual, reason, note))
}

// invalidateStaleLeaseRegistration 在旧 lease 重试被拒时摘掉仍挂在同一
// backend 上的旧注册：若当前隧道绑定的 lease 已经不在活跃租约文件里，说明
// 租约已轮换，旧注册不再接收新控制面连接。但**不能立刻关闭旧隧道**：它
// 上面还有在途流，直接 Close 会把每条流变成 tunnel-closed（STREAM-DROP）。
// 与同名顶替一致，摘牌后 drain，等在途流自然结束后再关。只处理确认失活/
// 不符的旧 lease 注册；新 lease 注册（当前 agent lease 仍有效）不受旧重试
// 影响。
func (s *Server) invalidateStaleLeaseRegistration(name, presented string) {
	if !s.cfg.RequireLease {
		return
	}
	s.mu.RLock()
	ag := s.agents[name]
	s.mu.RUnlock()
	if ag == nil || ag.lease == "" {
		return
	}
	reason := s.verifyLease(name, ag.lease)
	if reason != "lease 标识与活跃租约不符" && reason != "无活跃租约" {
		return
	}
	s.mu.Lock()
	if s.agents[name] != ag {
		s.mu.Unlock()
		return
	}
	delete(s.agents, name)
	delete(s.regs, name)
	if s.detached == nil {
		s.detached = make(map[*agent]struct{})
	}
	s.detached[ag] = struct{}{}
	ag.retiring.Store(true)
	if ag.closed == "" {
		ag.closed = "lease-rotated"
	}
	st := ag.mux.Stats()
	s.mu.Unlock()
	s.cfg.Logf("REGISTER lease invalidated name=%s old_lease=%s presented=%s old_streams=%d reason=rotated action=drain",
		name, leaseLogValue(ag.lease), leaseLogValue(presented), st.Streams)
	s.retireAgent(ag)
}

// Enabled 报告这个 relay group 当前是否接受新注册。
func (s *Server) Enabled() bool { return s.enabled.Load() }

// BackendNames 返回当前允许注册的后端名（按名字排序）。
// 面板用它展示 group 成员；策略删除/新增后 SyncBackends 会同步这张表。
func (s *Server) BackendNames() []string {
	s.mu.RLock()
	out := make([]string, 0, len(s.allowed))
	for name := range s.allowed {
		out = append(out, name)
	}
	s.mu.RUnlock()
	sort.Strings(out)
	return out
}

// noteReject 记下最近一次 REGISTER 被拒的原因（按后端名，"" 表示握手期）。
func (s *Server) noteReject(name, reason string) {
	r := rejectInfo{reason: reason, at: time.Now()}
	s.mu.Lock()
	if s.rejects == nil {
		s.rejects = make(map[string]rejectInfo)
	}
	s.rejects[strings.TrimSpace(name)] = r
	s.mu.Unlock()
}

// LastReject 返回最近一次 REGISTER 被拒（含握手期未解析出名字的情况）。
func (s *Server) LastReject() (Reject, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var best rejectInfo
	var bestName string
	found := false
	for name, r := range s.rejects {
		if !found || r.at.After(best.at) {
			best, bestName, found = r, name, true
		}
	}
	if !found {
		return Reject{}, false
	}
	return Reject{Name: bestName, Reason: best.reason, At: best.at}, true
}

// BackendStatuses 返回每个后端的监听/注册状态，按名字排序。
//
// 只读快照：relay 进程把它写进 relay-status.json，dash 据此把“端口被占用”
// 与“执行端未挂载”分开呈现。拼接顺序固定，方便文件内容稳定对比。
func (s *Server) BackendStatuses() []BackendStatus {
	s.specMu.Lock()
	listening := make(map[string]string, len(s.listeners))
	for name := range s.listeners {
		listening[name] = s.specs[name]
	}
	fails := make(map[string]listenFailure, len(s.listenFail))
	for name, f := range s.listenFail {
		fails[name] = f
	}
	conflicts := make(map[string]addrConflict, len(s.addrConflicts))
	for name, c := range s.addrConflicts {
		conflicts[name] = c
	}
	s.specMu.Unlock()

	s.mu.RLock()
	rejects := make(map[string]rejectInfo, len(s.rejects))
	for name, r := range s.rejects {
		rejects[name] = r
	}
	s.mu.RUnlock()

	names := make(map[string]bool, len(listening)+len(fails)+len(conflicts)+len(rejects))
	for name := range listening {
		names[name] = true
	}
	for name := range fails {
		names[name] = true
	}
	for name := range conflicts {
		names[name] = true
	}
	for name := range rejects {
		if name != "" {
			names[name] = true
		}
	}
	out := make([]BackendStatus, 0, len(names))
	for name := range names {
		st := BackendStatus{Name: name, Addr: listening[name], Listen: listening[name] != ""}
		if f, ok := fails[name]; ok {
			if st.Addr == "" {
				st.Addr = f.addr
			}
			// 仍在监听时以实际监听为准：旧的失败记录只留作退避，不再上报
			// 为错误（地址改回来后已经恢复了）。
			if !st.Listen {
				st.Error = f.err
				st.FailedAt = f.at.Unix()
			}
		}
		if c, ok := conflicts[name]; ok && !st.Listen {
			if st.Addr == "" {
				st.Addr = c.addr
			}
			st.Error = "本进程 relay[" + c.owner + "] 已绑定 " + c.addr + "（跨 group 重复声明，未二次 bind）"
			st.FailedAt = c.at.Unix()
		}
		if r, ok := rejects[name]; ok {
			st.Reject = r.reason
			st.RejectAt = r.at.Unix()
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// SetEnabled 停用/启用一个 relay group。
//
// 停用时：立即拒绝新注册，断开已挂载的执行端，并关闭动态后端监听；
// 注册端点本身保持存活，这样 /v1/health 仍能报告 enabled=false，面板不会
// 因为端口消失而误判进程死亡。启用时只恢复标志，后端端口由调用方随后
// SyncBackends 重开（SyncBackends 在停用状态下是 no-op，避免定时轮询
// 把刚关掉的端口又打开）。
func (s *Server) SetEnabled(on bool) {
	if on {
		s.enabled.Store(true)
		return
	}
	s.enabled.Store(false)
	s.closeAll("group-disabled")
	s.CloseBackends()
}

// TokenSourceFromFile 返回一个跟随文件轮换的密钥读取器。
//
// 为什么不只在启动时读一次：执行端租约重建会轮换 token，而 relay 是常驻进程。
// 2026-11-22 就因此出现过“端口有人守着、注册永远 401”的死链——控制面用旧密钥
// 验签。现在按 mtime+size 缓存重读，同秒内重写也能识别；文件临时读不到时沿用
// 上一次的值（瞬时 IO 错误不应该把在线执行端全部踢下线）。
func TokenSourceFromFile(path string) func() string {
	var mu sync.Mutex
	var last string
	var mod time.Time
	var size int64
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		st, err := os.Stat(path)
		if err == nil && (last == "" || !st.ModTime().Equal(mod) || st.Size() != size) {
			if raw, rerr := os.ReadFile(path); rerr == nil {
				if v := strings.TrimSpace(string(raw)); v != "" {
					last, mod, size = v, st.ModTime(), st.Size()
				}
			}
		}
		return last
	}
}

// New 构造 relay。
func New(cfg Config) *Server {
	if cfg.MaxConns < 0 {
		cfg.MaxConns = 0
	}
	if cfg.CopyBufferSize <= 0 {
		cfg.CopyBufferSize = envPositiveInt("BRIDGE_RELAY_COPY_BUFFER", DefaultCopyBufferSize)
	}
	cfg.CopyBufferSize = normalizeBufferSize(cfg.CopyBufferSize, DefaultCopyBufferSize)
	if cfg.WSBufferSize <= 0 {
		cfg.WSBufferSize = envPositiveInt("BRIDGE_RELAY_WS_BUFFER", DefaultWSBufferSize)
	}
	cfg.WSBufferSize = normalizeBufferSize(cfg.WSBufferSize, DefaultWSBufferSize)
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	detachDrain := true
	if cfg.DetachDrain != nil {
		detachDrain = *cfg.DetachDrain
	} else {
		detachDrain = envBool("BRIDGE_RELAY_DETACH_DRAIN", true)
	}
	locks := cfg.AddrLocks
	if locks == nil {
		locks = NewAddrLocks()
	}
	owner := cfg.AddrOwner
	if owner == "" {
		owner = fmt.Sprintf("relay-%d", nextAddrOwner.Add(1))
	}
	label := cfg.AddrLabel
	if label == "" {
		label = owner
	}
	s := &Server{
		cfg:           cfg,
		started:       time.Now(),
		allowed:       make(map[string]bool, len(cfg.Backends)),
		replay:        auth.NewReplayCache(),
		agents:        make(map[string]*agent),
		detached:      make(map[*agent]struct{}),
		detachDrain:   detachDrain,
		dead:          make(map[string]DeadInfo),
		rejects:       make(map[string]rejectInfo),
		regs:          make(map[string]regRecord),
		slots:         make(map[string]chan struct{}, len(cfg.Backends)),
		specs:         make(map[string]string, len(cfg.Backends)),
		listeners:     make(map[string]net.Listener, len(cfg.Backends)),
		addrs:         make(map[string]string, len(cfg.Backends)),
		listenFail:    make(map[string]listenFailure),
		addrLocks:     locks,
		addrOwner:     owner,
		addrLabel:     label,
		addrConflicts: make(map[string]addrConflict),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  cfg.WSBufferSize,
			WriteBufferSize: cfg.WSBufferSize,
			CheckOrigin:     func(*http.Request) bool { return true }, // 非浏览器客户端，靠 HMAC 鉴权
		},
	}
	s.copyPool.New = func() any {
		b := make([]byte, cfg.CopyBufferSize)
		return &b
	}
	s.wire = newWireCounters(resolveZstdMode(cfg))
	s.seedDeadFromSink()
	if cfg.BackendsSource == nil {
		// 静态 -backend 列表本身就是完整真相源（空列表也算显式配置）。
		s.backendsReady.Store(true)
	}
	for _, name := range cfg.Backends {
		s.allowed[name] = true
		if cfg.MaxConns > 0 {
			s.slots[name] = make(chan struct{}, cfg.MaxConns)
		}
	}
	s.enabled.Store(true)
	return s
}

// lifecycleLog 是日志 schema 的一行（与 executor.LifecycleLog 同形，
// dash 只按字段名解析）：{ts,level,provider,backend,kind,event,session_id?,msg}。
// ts 为 Unix 秒 int64，与 executor/sched 同形类型、dash logparse 的 int
// ts 示例及状态 schema 的 int 秒口径一致。
// event ∈ register|health|error（relay 只发这三类：注册到/断开/拒绝）。
type lifecycleLog struct {
	TS        int64  `json:"ts"`
	Level     string `json:"level"`
	Provider  string `json:"provider"`
	Backend   string `json:"backend"`
	Kind      string `json:"kind"`
	Event     string `json:"event"`
	SessionID string `json:"session_id,omitempty"`
	Msg       string `json:"msg"`
}

// logLifecycle 发一行结构化生命周期日志。kind 由 GroupKind 归一：
// colab/kaggle/modelscope/leased → "leased"，其余 → "resident"。
func (s *Server) logLifecycle(event, level, backend, msg string) {
	kind := "resident"
	switch s.cfg.GroupKind {
	case "colab", "kaggle", "modelscope", "leased":
		kind = "leased"
	}
	line, err := json.Marshal(lifecycleLog{
		TS: time.Now().Unix(), Level: level, Provider: s.cfg.Provider,
		Backend: backend, Kind: kind, Event: event, Msg: msg,
	})
	if err != nil {
		return
	}
	if s.cfg.LifecycleLogf != nil {
		s.cfg.LifecycleLogf(string(line))
	} else if s.cfg.Logf != nil {
		s.cfg.Logf("%s", string(line))
	}
}

// Handler 返回注册端点与只读状态端点。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(RegisterPath, s.handleRegister)
	seen := map[string]bool{RegisterPath: true}
	for _, p := range s.cfg.RegisterPaths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] || !validRegisterPath(p) {
			continue
		}
		seen[p] = true
		mux.HandleFunc(p, s.handleRegister)
	}
	// 设备 enrollment 会在运行中写入新的 register-<provider> 别名，不能要求
	// relay 重启才能接受。这里用前缀兜底 + validRegisterPath 严格校验；名字是否
	// 允许仍由 handleRegister 的白名单/token 决定。精确路径（上面）优先。
	mux.HandleFunc("/v1/tunnel/", func(w http.ResponseWriter, r *http.Request) {
		if !validRegisterPath(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		s.handleRegister(w, r)
	})
	mux.HandleFunc("/v1/agents", s.handleAgents)
	mux.HandleFunc("/v1/health", s.handleHealth)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/v1/stats", s.handleStats)
	return mux
}

// validRegisterPath 只接受 /v1/tunnel/register[-<provider>] 形态，避免把
// ServeMux 的通配/重定向语义（{}、尾随斜杠）当成注册端点。
func validRegisterPath(p string) bool {
	if !strings.HasPrefix(p, RegisterPath) {
		return false
	}
	rest := p[len(RegisterPath):]
	if rest == "" {
		return true
	}
	if !strings.HasPrefix(rest, "-") || len(rest) < 2 {
		return false
	}
	for _, r := range rest[1:] {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// registerMsg 是注册握手的首帧。Mux 是 v2 新增字段：旧 relay 会忽略它，
// 旧执行端不会发它，两种情况都自然落回 v1。
// Lease 是租约标识：colab 组（RequireLease）用它把注册绑定到活跃租约；
// 旧执行端不发（空串），relay 仅在该 group 要求时据此拒绝或按过渡期策略放行。
type registerMsg struct {
	Name  string `json:"name"`
	TS    string `json:"ts"`
	Nonce string `json:"nonce"`
	Sig   string `json:"sig"`
	Mux   int    `json:"mux,omitempty"`
	Lease string `json:"lease,omitempty"`
	// CloseFIN 声明本端正常关流先发 FIN 再补兼容 RST（旧执行端不发）。
	// relay 据此区分“旧端正常关闭的 RST 噪音”和“新端异常复位”。
	CloseFIN bool `json:"close_fin,omitempty"`

	// 阶段 3 新增（老执行端不发，行为保持旧语义）：RunID 是 frp 风格实例
	// 身份，同一实例重连才允许顶替同名隧道；IDKey 是 NATS 风格幂等键，
	// 2 分钟内同键请求去重为无操作。
	RunID string `json:"run_id,omitempty"`
	IDKey string `json:"id_key,omitempty"`
}

// sourceRemovedName 在 group 停用状态下直接读一次真相源，判断该设备是否
// 已被 offboard 删除。只有成功读到非 nil 表且表里确实没有该名字时才返回
// true；真相源瞬时读不到（nil）或带租约的动态组一律保守返回 false。
func (s *Server) sourceRemovedName(name string) bool {
	if name == "" || s.cfg.BackendsSource == nil || s.cfg.RequireLease {
		return false
	}
	items := s.cfg.BackendsSource()
	if items == nil {
		s.backendsReady.Store(false)
		return false
	}
	s.backendsReady.Store(true)
	for _, spec := range items {
		if spec.Name == name && spec.Addr != "" {
			return false
		}
	}
	return true
}

// rejectRegister 给注册被永久拒绝的执行端一个明确的机器可读应答，再关闭 WS。
// 旧执行端只看到普通断线，仍按原有退避重连；新执行端据 ERR 码停止重连。
func rejectRegister(ws *websocket.Conn, code string) {
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = ws.WriteMessage(websocket.TextMessage, []byte("ERR "+code))
	ws.Close()
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	// 关闭屏障：Close 之后不再受理注册，且 Close 会等这里已登记的处理器退出。
	if !s.beginHandler() {
		s.noteReject("", "relay shutting down")
		http.Error(w, "relay shutting down", http.StatusServiceUnavailable)
		return
	}
	defer s.endHandler()
	disabled := !s.Enabled()
	if disabled && (s.cfg.BackendsSource == nil || !websocket.IsWebSocketUpgrade(r)) {
		s.noteReject("", "relay group disabled")
		http.Error(w, "relay group disabled", http.StatusServiceUnavailable)
		return
	}
	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.noteReject("", "upgrade 失败: "+err.Error())
		s.cfg.Logf("REGISTER upgrade: %v", err)
		return
	}
	// 首帧必须是注册 JSON，10 秒内完成；限长防止未鉴权的对端塞大包。
	ws.SetReadLimit(4 << 10)
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	mt, data, err := ws.ReadMessage()
	if err != nil || mt != websocket.TextMessage {
		s.noteReject("", fmt.Sprintf("首帧读取失败: mt=%d err=%v", mt, err))
		s.cfg.Logf("REGISTER read: mt=%d err=%v", mt, err)
		s.logLifecycle("error", "error", "", "registration rejected: first frame read failed")
		ws.Close()
		return
	}
	var msg registerMsg
	if json.Unmarshal(data, &msg) != nil {
		s.noteReject("", "首帧不是合法注册 JSON")
		s.cfg.Logf("REGISTER bad json from %s", ws.RemoteAddr())
		s.logLifecycle("error", "error", "", "registration rejected: bad register json")
		ws.Close()
		return
	}
	if disabled {
		// 停用中的 group 仍要区分两种情况：
		//   - offboard 后策略已删（真相源为空/不含该名字）：回永久 ERR，
		//     执行端才能停止退避并自卸载，而不是永久吃 HTTP 503；
		//   - 运维临时停组但策略仍在：只普通断开，绝不误触发卸载。
		if s.sourceRemovedName(msg.Name) {
			s.noteReject(msg.Name, "relay group disabled; backend removed")
			s.cfg.Logf("REGISTER reject name=%q: relay group disabled and backend removed (offboard)", msg.Name)
			s.logLifecycle("error", "error", msg.Name, "registration rejected: backend removed after offboard")
			rejectRegister(ws, "deregistered")
		} else {
			s.noteReject(msg.Name, "relay group disabled")
			s.cfg.Logf("REGISTER reject name=%q: relay group disabled (maintenance)", msg.Name)
			s.logLifecycle("error", "error", msg.Name, "registration rejected: relay group disabled")
			ws.Close()
		}
		return
	}
	if !s.allowedName(msg.Name) {
		// 最后再同步一次：刚写好的策略应该立刻能用，而不是等下一轮定时刷新。
		s.SyncBackends()
	}
	if !s.allowedName(msg.Name) {
		s.noteReject(msg.Name, "不在后端白名单（策略里没有这个执行端）")
		s.cfg.Logf("REGISTER reject name=%q not in backend list", msg.Name)
		s.logLifecycle("error", "error", msg.Name, "registration rejected: backend not in allowlist")
		if s.backendsReady.Load() {
			rejectRegister(ws, "deregistered")
		} else {
			// 真相源还没读成功过：只按普通断线处理，执行端会退避重连。
			ws.Close()
		}
		return
	}
	now := time.Now()
	if err := auth.Verify(s.tokenFor(msg.Name), msg.TS, msg.Nonce, "REGISTER", msg.Name, "", "", msg.Sig, now); err != nil {
		s.noteReject(msg.Name, "验签失败: "+err.Error())
		s.cfg.Logf("REGISTER auth name=%s: %v", msg.Name, err)
		s.logLifecycle("error", "error", msg.Name, "registration rejected: signature verify failed")
		// 只有“签名不匹配”才等价于 token 被吊销/轮换。时钟偏差、重放、
		// 空 nonce 都是可修复的瞬时问题，不能据此让执行端自卸载。
		if errors.Is(err, auth.ErrSig) {
			// 老执行端不认识 ERR 帧，会在下一轮重连时继续按瞬时故障退避；
			// 新执行端据此停止重连并清理本地注册态（token 已吊销/设备已删除）。
			rejectRegister(ws, "unauthorized")
			return
		}
		ws.Close()
		return
	}
	if !s.replay.Accept(msg.Nonce, now) {
		s.noteReject(msg.Name, "nonce 重放")
		s.cfg.Logf("REGISTER replay nonce=%s name=%s", msg.Nonce, msg.Name)
		s.logLifecycle("error", "error", msg.Name, "registration rejected: nonce replay")
		ws.Close()
		return
	}
	// colab 组：注册必须绑定到活跃租约（共享 token 只证明"知道密钥"，不证明
	// "持有活跃租约"）。无活跃租约或 lease 标识不符一律拒绝并记日志。
	// lease 是 opaque 标识，先去掉环境变量/JSON 残留的首尾空白，再做精确匹配。
	msg.Lease = strings.TrimSpace(msg.Lease)
	if s.cfg.RequireLease {
		if reason := s.verifyLease(msg.Name, msg.Lease); reason != "" {
			s.invalidateStaleLeaseRegistration(msg.Name, msg.Lease)
			s.noteReject(msg.Name, reason)
			s.logLeaseReject(msg.Name, msg.Lease, reason)
			ws.Close()
			return
		}
	}

	v2 := msg.Mux >= 2
	ack := "OK " + msg.Name
	if v2 {
		ack += " mux=2"
	}

	// 阶段 3：先分配 fencing 凭证，再在 mu 下原子完成准入判定 + 提交。
	// 生成 token 失败是服务端瞬时错误：拒绝本次注册，不碰现有持有者。
	f, err := s.newFence()
	if err != nil {
		s.noteReject(msg.Name, "fencing token 生成失败: "+err.Error())
		s.cfg.Logf("REGISTER fence name=%s: %v", msg.Name, err)
		s.logLifecycle("error", "error", msg.Name, "registration rejected: fence token failure")
		ws.Close()
		return
	}
	d := s.admitRegister(msg.Name, msg.RunID, msg.IDKey, msg.Lease, now, f)
	switch d.action {
	case registerDedupe:
		ack += fmt.Sprintf(" gen=%d dedupe=1 noop=1", d.gen)
		_ = ws.SetWriteDeadline(now.Add(10 * time.Second))
		_ = ws.WriteMessage(websocket.TextMessage, []byte(ack))
		ws.Close()
		s.cfg.Logf("REGISTER-DEDUP name=%s key=%s gen=%d window=%s",
			msg.Name, msg.IDKey, d.gen, s.dedupeWindow())
		s.logLifecycle("register", "info", msg.Name, "duplicate registration in dedupe window; no tunnel replacement")
		return
	case registerNoop:
		ack += fmt.Sprintf(" gen=%d noop=1", d.gen)
		_ = ws.SetWriteDeadline(now.Add(10 * time.Second))
		_ = ws.WriteMessage(websocket.TextMessage, []byte(ack))
		ws.Close()
		s.cfg.Logf("REGISTER-NOOP name=%s runid=%s gen=%d reason=healthy-tunnel", msg.Name, msg.RunID, d.gen)
		s.logLifecycle("register", "info", msg.Name, "healthy tunnel already registered; same-name re-registration is a no-op")
		return
	case registerReject:
		s.noteReject(msg.Name, d.reason)
		v, _ := s.idRejectLog.LoadOrStore(msg.Name+"\x00"+d.reason, &rateLog{})
		ok, note := v.(*rateLog).allow(now.Unix(), leaseRejectLogWindow())
		s.idRejectStats.note(d.reason, ok)
		if ok {
			s.cfg.Logf("REGISTER-ID-REJECT name=%s runid=%s current_runid=%s gen=%d: %s%s",
				msg.Name, msg.RunID, s.agentRunID(msg.Name), d.gen, d.reason, note)
			s.logLifecycle("error", "error", msg.Name, "registration rejected: instance identity mismatch")
		}
		ws.Close()
		return
	}

	// 接受注册：ack 把本次凭证回给执行端，便于它随后用相同 token/generation
	// 做 compare-and-delete（关闭/注销），旧持有者拿不到这对值。
	// ack 写完才建 Mux：Mux 自带 pingLoop 会写同一条 WS，提前建会与 ack 写竞争。
	// 老执行端（不带身份字段）看到的 ack 必须与旧 relay 逐字一致。
	if msg.RunID != "" || msg.IDKey != "" {
		ack += fmt.Sprintf(" gen=%d token=%s", f.generation, f.token)
		if msg.RunID != "" {
			ack += " runid=" + msg.RunID
		}
	}
	_ = ws.SetWriteDeadline(now.Add(10 * time.Second))
	if err := ws.WriteMessage(websocket.TextMessage, []byte(ack)); err != nil {
		s.noteReject(msg.Name, "注册应答写入失败: "+err.Error())
		s.cfg.Logf("REGISTER ack write: %v", err)
		s.logLifecycle("error", "error", msg.Name, "registration rejected: ack write failed")
		ws.Close()
		return
	}
	_ = ws.SetWriteDeadline(time.Time{})
	opt := s.cfg.Tunnel
	opt.V2 = v2
	ag := &agent{
		name:     msg.Name,
		mux:      tunnel.NewWithOptions(ws, false, opt), // relay 侧主动 Open 流
		remote:   ws.RemoteAddr().String(),
		since:    now,
		fence:    f,
		runID:    msg.RunID,
		idKey:    msg.IDKey,
		lease:    msg.Lease,
		closeFIN: msg.CloseFIN,
	}
	old, ok := s.commitRegister(msg.Name, msg.RunID, msg.IDKey, now, f, ag)
	if !ok {
		// closing 时提交被拒属正常关闭路径，不能记成 fencing 冲突。
		reason := "register-fenced"
		if s.closing.Load() {
			reason = "relay-close"
		}
		s.closeDetached(ag, reason)
		return
	}
	if old == nil && d.prev.runID != "" && d.prev.runID != msg.RunID {
		// 旧隧道已经断开并摘牌：仍记一条顶替，便于把“1 次顶替 + N 次去重”
		// 的风控效果直接数日志。
		s.cfg.Logf("REGISTER-REPLACE name=%s old_runid=%s new_runid=%s gen=%d",
			msg.Name, d.prev.runID, msg.RunID, f.generation)
	}
	if old != nil && s.cfg.RequireLease && old.lease != ag.lease {
		// 租约轮换：新 lease 已通过活跃性校验并接管，旧 lease 的注册失效、
		// 不再接新流；但旧隧道上仍有在途流，必须同样 drain 后再关，不能
		// 直接 Close 制造一次轮换杀 N 条会话的 tunnel-closed。commitRegister
		// 已把旧 agent 置 retiring 并挂进 detached。
		st := old.mux.Stats()
		s.mu.Lock()
		if old.closed == "" {
			old.closed = "lease-rotated"
		}
		s.mu.Unlock()
		s.cfg.Logf("REGISTER-LEASE-ROTATE name=%s old_lease=%s new_lease=%s old_streams=%d action=drain",
			msg.Name, leaseLogValue(old.lease), leaseLogValue(ag.lease), st.Streams)
		s.retireAgent(old)
	} else if old != nil {
		// 同名重连：新隧道接管新连接，但**不再无条件关掉旧隧道**。
		// 旧注册方可能只是网络抖动后重连，旧隧道上的会话还活着；
		// 直接 close 会给每条流发 RST，制造“一次重注册杀 N 条会话”的
		// P0。这里改为 drain：旧隧道不再接新流，等它上面的流自然结束后
		// 再关闭。只有已经死掉的旧隧道才立即回收。
		// closedBy 先标为 replaced：drain 期间旧隧道若自己对端断开，也归
		// 计划类，不会误标执行端死亡。
		st := old.mux.Stats()
		s.mu.Lock()
		if old.closed == "" {
			old.closed = "replaced"
		}
		s.mu.Unlock()
		s.cfg.Logf("REGISTER-REPLACED name=%s old_remote=%s old_uptime=%s old_streams=%d old_opened=%d action=drain",
			msg.Name, old.remote, time.Since(old.since).Round(time.Second), st.Streams, st.Opened)
		s.logLifecycle("register", "warn", msg.Name, "previous tunnel superseded by re-registration; draining old streams")
		s.retireAgent(old)
	}
	s.cfg.Logf("REGISTER OK name=%s remote=%s mux=v%d close_fin=%v", msg.Name, ag.remote, muxVer(v2), msg.CloseFIN)
	s.logLifecycle("register", "info", msg.Name, fmt.Sprintf("tunnel registered from %s mux=v%d", ag.remote, muxVer(v2)))
	// agent 组（18880）的执行端 2026-11-28 已下线：此时仍有人用共享 token 注册
	// 成功，极可能是误配或伪造，打告警以便被抓出来核查。token 校验不变。
	if s.cfg.GroupKind == "agent" {
		s.cfg.Logf("WARN REGISTER agent 组注册成功 name=%s remote=%s（该组执行端本应已下线，请核查是否为误配/伪造）",
			msg.Name, ag.remote)
	}
	// 重新注册即恢复：清掉上一次异常断开留下的死亡标记（内存 + 共享文件）。
	if s.clearExecutorDead(msg.Name) {
		s.cfg.Logf("DEATH-SIGNAL name=%s cleared（重新注册成功）", msg.Name)
	}

	<-ag.mux.Done()
	s.mu.Lock()
	if s.agents[msg.Name] == ag {
		delete(s.agents, msg.Name)
	}
	// 这条隧道若是被顶替后 drain 完的旧隧道，处理器退出即从 detached 摘除。
	delete(s.detached, ag)
	closedBy := ag.closed
	s.mu.Unlock()
	// 隧道断开时的快照：streams 是断开瞬间还挂在隧道上的流数（= 同时被
	// 断掉的会话/请求数），uptime 与 err 用于判断是“刚建就死”还是“跑了
	// 很久后闪断”。Stats() 在隧道死后仍返回关闭瞬间快照到的流数。
	st := ag.mux.Stats()
	s.cfg.Logf("DISCONNECT name=%s remote=%s uptime=%s streams=%d opened=%d rtt_ms=%d err=%v (空载，后端暂停挂载)",
		msg.Name, ag.remote, time.Since(ag.since).Round(time.Second), st.Streams, st.Opened, st.RTT.Milliseconds(), ag.mux.Err())

	// ROOTFIX-L2：把断开归类。异常 → 立刻标死（内存 + 事件流 + 死亡标记），
	// sched 准入与 colab-lab 探活短路随后按秒级生效，不再等健康轮询。
	// 计划内（运维停 group、后端被删、同名顶替、进程退出）不标死。
	kind, reason := classifyDisconnect(ag.mux.Err(), closedBy)
	s.cfg.Logf("DISCONNECT-CLASS name=%s kind=%s dead=%v reason=%q",
		msg.Name, kind, kind == DisconnectAbnormal, reason)
	{
		level := "info"
		if kind == DisconnectAbnormal {
			level = "error"
		}
		s.logLifecycle("health", level, msg.Name, fmt.Sprintf("tunnel disconnected: class=%s reason=%s streams=%d opened=%d uptime=%s", kind, reason, st.Streams, st.Opened, time.Since(ag.since).Round(time.Second)))
	}
	if kind == DisconnectAbnormal {
		s.markExecutorDead(msg.Name, reason, ag.since)
	}
}

func muxVer(v2 bool) int {
	if v2 {
		return 2
	}
	return 1
}

// AgentView 是 /v1/agents 的一项。前四个字段是看门狗依赖的稳定契约，其余为 v2 新增。
type AgentView struct {
	Name     string `json:"name"`
	Remote   string `json:"remote"`
	Since    string `json:"since"`
	UptimeS  int64  `json:"uptime_s"`
	Mux      int    `json:"mux"`
	CloseFIN bool   `json:"close_fin"`
	Streams  int    `json:"streams"`
	Opened   uint64 `json:"opened"`
	RTTMs    int64  `json:"rtt_ms"`
	BytesIn  uint64 `json:"bytes_in"`
	BytesOut uint64 `json:"bytes_out"`
}

// Agents 返回当前挂载的执行端，按名字排序。
func (s *Server) Agents() []AgentView {
	s.mu.RLock()
	out := make([]AgentView, 0, len(s.agents))
	for _, a := range s.agents {
		st := a.mux.Stats()
		out = append(out, AgentView{
			Name: a.name, Remote: a.remote,
			Since:   a.since.Format(time.RFC3339),
			UptimeS: int64(time.Since(a.since).Seconds()),
			Mux:     muxVer(st.V2), CloseFIN: a.closeFIN, Streams: st.Streams, Opened: st.Opened,
			RTTMs:   st.RTT.Milliseconds(),
			BytesIn: st.BytesIn, BytesOut: st.BytesOut,
		})
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	out := s.Agents()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"agents": out, "count": len(out), "enabled": s.Enabled(),
		// dead 是 ROOTFIX-L2 新增：当前被判死、尚未重新注册的执行端。
		// 附加字段，老的看门狗只读 agents/count 不受影响。
		"dead": s.DeadExecutors(),
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	n := len(s.agents)
	s.mu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "role": "relay", "agents": n, "enabled": s.Enabled()})
}

// handleMetrics 返回 relay 进程内存与只读状态（JSON，免签，仅 GET）。
//
// 与 /v1/health 同一取舍：只读、无写操作、不含 token 与主机画像。
// relay 是控制面常驻进程，抓这里的内存/cgroup 水位用于第二部署优化回测。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	n := len(s.agents)
	s.mu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":     "relay",
		"uptime_s": int(time.Since(s.started).Seconds()),
		"agents":   n,
		"enabled":  s.Enabled(),
		"memory":   metrics.MemorySnapshot(),
	})
}

// StatsView 是 /v1/stats 的只读快照。字段命名与 relay-status 的
// stream_drops/hot_reload 对齐，回测脚本可以两处共用同一套解析。
type StatsView struct {
	OK              bool                    `json:"ok"`
	Role            string                  `json:"role"`
	PID             int                     `json:"pid"`
	Enabled         bool                    `json:"enabled"`
	Agents          int                     `json:"agents"`
	Backends        []string                `json:"backends"`
	BackendStates   []BackendStatus         `json:"backend_states,omitempty"`
	StreamDrops     StreamDropStats         `json:"stream_drops"`
	HotReload       HotReloadStats          `json:"hot_reload"`
	RegisterRejects RegisterRejectStatsView `json:"register_rejects"`
	BackendsFile    *BackendsFileStats      `json:"backends_file,omitempty"`
}

// handleStats 暴露回测需要的累计计数。只读、无鉴权，与 /v1/health、
// /v1/agents 同级；不包含 token 或流内容。
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	view := StatsView{
		OK:              true,
		Role:            "relay",
		PID:             os.Getpid(),
		Enabled:         s.Enabled(),
		Agents:          len(s.Agents()),
		Backends:        s.BackendNames(),
		BackendStates:   s.BackendStatuses(),
		StreamDrops:     s.StreamDropStats(),
		HotReload:       s.HotReloadStats(),
		RegisterRejects: s.RegisterRejectStats(),
	}
	if s.cfg.BackendsFileStatsSource != nil {
		st := s.cfg.BackendsFileStatsSource()
		view.BackendsFile = &st
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

// ServeBackend 在 ln 上接受连接并转发给执行端，直到 ln 关闭。
//
// name 只是启动时的名义持有者：同一端口可能被多个后端复用
// （SyncBackends 的 holderOf 路径），名义持有者死掉/被删后仍有别的
// 后端共用这个 listener。每条连接按当前状态解析实际应服务的后端
// （优先选已挂载执行端的），而不是沿用启动时捕获的 name，
// 否则死后端会一直吃掉该端口的流量（19002 上 colab 空载拒绝，
// 活着的 colab-a 永远收不到连接）。
func (s *Server) ServeBackend(ln net.Listener, name string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		backend := s.backendForListener(ln, name)
		// 生产路径不快照 fence（传零凭证）：连接是控制面打到“后端名”端口的，
		// 不是旧持有者写的回；accept 与 handleConn 之间若发生同名顶替，
		// 快照凭证会被误判 stale 而 503（RELAY-STREAMDROP-BACKTEST-1433：
		// gen=1 vs current=gen=2，现有 TestRelayDisconnectLogsLiveStreams
		// 在重注册风暴后偶发同类 503 flake）。零凭证让 handleConn 在 Open
		// 时原子采用当前持有者，与 agentForFence 既有的零凭证语义一致；
		// 显式 fence 的严格拒绝仍只适用于直接调用 handleConn 的路径。
		go s.handleConn(conn, backend, fence{})
	}
}

// backendForListener 返回当前应服务该 listener 的后端名。
// 在共用同一 listener 的后端里，优先选已挂载执行端（agents 里有）的；
// 都没挂载时回落到启动时的 name（handleConn 会按空载拒绝）。
// 只读快照：先取共用名（specMu），再查挂载（mu），两把锁不同时持有。
func (s *Server) backendForListener(ln net.Listener, fallback string) string {
	s.specMu.Lock()
	names := make([]string, 0, 4)
	for n, l := range s.listeners {
		if l == ln {
			names = append(names, n)
		}
	}
	s.specMu.Unlock()
	if len(names) == 0 {
		return fallback
	}
	sort.Strings(names)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, n := range names {
		if _, ok := s.agents[n]; ok {
			return n
		}
	}
	return fallback
}

// Close 断开所有执行端。挂起的请求随隧道关闭立即失败。
//
// 返回时保证不会再有注册处理器在跑（不会再写死亡标记），也不会再挂上新的
// 执行端：closing 先置位，closeAll 再连同 drain 中的旧隧道一起收掉，最后等
// 处理器退出。顺序不能反——先等处理器会死锁在 mux.Done 上。
func (s *Server) Close() {
	s.handlerMu.Lock()
	s.closing.Store(true)
	s.handlerMu.Unlock()
	s.closeAllWith("relay-close", true)
	s.handlers.Wait()
}

// beginHandler 登记一个注册处理器；false 表示 relay 正在关闭，调用方必须
// 立刻返回，不能再落任何状态。
func (s *Server) beginHandler() bool {
	s.handlerMu.Lock()
	defer s.handlerMu.Unlock()
	if s.closing.Load() {
		return false
	}
	s.handlers.Add(1)
	return true
}

func (s *Server) endHandler() { s.handlers.Done() }

// closeAll 以给定原因断开所有执行端（停用 group 等热路径用，不收 drain 中的
// 旧隧道：那些流应该继续自然结束）。
func (s *Server) closeAll(reason string) { s.closeAllWith(reason, false) }

// closeAllWith 以给定原因断开所有执行端；原因是计划类，不产生死亡信号。
// includeDraining 为 true 时连已顶替、仍在 drain 的旧隧道也一起收掉：
// Close 需要它，否则这些隧道上的处理器会一直阻塞在 mux.Done 上。
func (s *Server) closeAllWith(reason string, includeDraining bool) {
	s.mu.Lock()
	agents := s.agents
	s.agents = make(map[string]*agent)
	var draining []*agent
	if includeDraining {
		for a := range s.detached {
			draining = append(draining, a)
		}
	}
	s.mu.Unlock()
	for _, a := range agents {
		s.closeDetached(a, reason)
	}
	for _, a := range draining {
		// closed 在顶替时就已记为 replaced，closeDetached 不会覆盖它，
		// 断开分类仍是计划类。
		s.closeDetached(a, "replaced-drained")
	}
}

// StreamDrops 返回 relay 主动杀掉的流数量（RELAY-STREAM-DROP）。
// 健康隧道顶替必须是 drain，这个计数在顶替前后都不应增长。
func (s *Server) StreamDrops() uint64 { return s.streamDrops.Load() }

// StreamDropStats 返回按 class 拆分的 STREAM-DROP 累计快照。
func (s *Server) StreamDropStats() StreamDropStats {
	out := StreamDropStats{
		Total:         s.streamDrops.Load(),
		LogSuppressed: s.streamDropSuppressed.Load(),
		LastAt:        s.streamDropLastUnix.Load(),
	}
	s.streamDropClasses.Range(func(key, value any) bool {
		class, ok := key.(string)
		if !ok || class == "" {
			return true
		}
		counter, ok := value.(*atomic.Uint64)
		if !ok {
			return true
		}
		if out.ByClass == nil {
			out.ByClass = make(map[string]uint64)
		}
		out.ByClass[class] = counter.Load()
		return true
	})
	return out
}

// noteStreamDrop 记一次 STREAM-DROP 计数；class 同时进分项表。
// 日志与计数分开：streamDrop 可能被限频，计数不能。
func (s *Server) noteStreamDrop(class string) {
	s.streamDrops.Add(1)
	if class != "" {
		v, _ := s.streamDropClasses.LoadOrStore(class, &atomic.Uint64{})
		v.(*atomic.Uint64).Add(1)
	}
	s.streamDropLastUnix.Store(time.Now().Unix())
}

// RegisterRejectStats 返回 REGISTER 拒绝的累计快照（lease/identity 分开）。
// 文本日志被限频时 total/by_reason 仍然准确，排障先看 total 再看日志。
func (s *Server) RegisterRejectStats() RegisterRejectStatsView {
	return RegisterRejectStatsView{
		Lease:    s.leaseRejectStats.snapshot(),
		Identity: s.idRejectStats.snapshot(),
	}
}

// HotReloadStats 返回动态后端热加载计数快照。
func (s *Server) HotReloadStats() HotReloadStats { return s.hotReload.snapshot() }

const unavailable = "HTTP/1.1 503 Service Unavailable\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Cache-Control: no-store\r\n" +
	"Connection: close\r\n" +
	"Content-Length: 0\r\n\r\n"

// refuse 回一个最小的 503。对 WS 握手同样是失败，shim 会换后端或回落本地。
//
// 顺序很重要，两头都踩过坑：
//   - 不能抢在请求之前应答：Go 的 HTTP 客户端（shim/dash 的健康探测）会把它当成
//     "未经请求的响应"直接报错，调用方看到的就不是 503。所以先读到请求头结束。
//   - 不能写完就关：对端还有没读走的字节时 close 会触发 RST，客户端可能在读到
//     503 之前先看到 connection reset。所以先半关闭送出 FIN，再把余下的读掉。
//
// 全程限时限量，拒绝路径不会被慢客户端拖住。
func refuse(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	readRequestHead(conn)
	if _, err := io.WriteString(conn, unavailable); err != nil {
		return
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(conn, 1<<20))
}

// readRequestHead 读到 HTTP 请求头结束（空行）、8KB 或出错为止。
func readRequestHead(conn net.Conn) {
	var buf [1024]byte
	var tail [4]byte // 跨 Read 边界匹配 \r\n\r\n
	for total := 0; total < 8<<10; {
		n, err := conn.Read(buf[:])
		for _, c := range buf[:n] {
			tail = [4]byte{tail[1], tail[2], tail[3], c}
			if tail == [4]byte{'\r', '\n', '\r', '\n'} {
				return
			}
		}
		total += n
		if err != nil {
			return
		}
	}
}

// normalizeBufferSize 把配置夹到安全区间；<=0 回落到 def。
func normalizeBufferSize(n, def int) int {
	if n <= 0 {
		n = def
	}
	if n < MinRelayBufferSize {
		return MinRelayBufferSize
	}
	if n > MaxRelayBufferSize {
		return MaxRelayBufferSize
	}
	return n
}

// envBool 读一个布尔环境变量；空/非法值回落默认值（与 cmd/bridge 同口径）。
func envBool(key string, def bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return def
	}
	return v
}

func envPositiveInt(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func (s *Server) copyBuf(dst io.Writer, src io.Reader) error {
	bp := s.copyPool.Get().(*[]byte)
	_, err := io.CopyBuffer(struct{ io.Writer }{dst}, struct{ io.Reader }{src}, *bp)
	s.copyPool.Put(bp)
	return err
}

// handleConn 把一条来自控制面的连接接到执行端的一条逻辑流上。
func (s *Server) handleConn(conn net.Conn, name string, f fence) {
	defer conn.Close()

	ag, empty := s.agentForFence(name, f)
	if ag == nil {
		if empty {
			s.logEmpty(name)
		}
		refuse(conn)
		return
	}
	if slot := s.slotFor(name); slot != nil {
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		default:
			s.cfg.Logf("BACKEND %s 连接数达到上限 %d，拒绝 %s", name, cap(slot), conn.RemoteAddr())
			refuse(conn)
			return
		}
	}

	st, err := ag.mux.Open()
	if err != nil {
		s.cfg.Logf("BACKEND %s open stream: %v（断联）", name, err)
		refuse(conn)
		return
	}
	defer st.Close()

	// 控制面 -> 执行端。读到 EOF/出错都只做半关闭：响应可能还在路上。
	upDone := make(chan struct{})
	go func() {
		defer close(upDone)
		s.copyBuf(st, conn)
		_ = st.CloseWrite()
	}()

	// 执行端 -> 控制面。
	_ = s.copyBuf(conn, st)
	// 按隧道层记下的终止原因分类（DoneReason），不再用非阻塞 select 抢
	// st.Done()：那条路径靠时序猜——数据已全部送达后执行端随手 RST 与
	// 隧道中途死亡都会落到同一行 err=<nil|muxErr>，事后分不清常态与真
	// 故障（RELAY-STREAMDROP-1808）。原因非空 = 流已作废（对端 RST /
	// 本端溢出 abort / 隧道关闭），两个方向都没意义了，直接收尾
	//（defer 关 conn 会叫醒上行）。干净半关闭（仅对端 EOF）原因为空，
	// 走下面的等待上行路径。
	if reason := st.DoneReason(); reason != "" {
		// 对端正常整关闭（FIN）是请求完成的常态，不是 drop：不计数也不记日志。
		if reason == tunnel.TermRemoteClose {
			return
		}
		class, derr := streamDropClassForPeer(reason, ag.mux.Err(), ag.closeFIN)
		s.noteStreamDrop(class)
		s.streamDrop(name, conn.RemoteAddr(), class, derr)
		return
	}
	// 执行端只是半关闭：把 FIN 传给控制面，等它发完剩下的请求体或自己关闭。
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	// 等待必须有上限：过去无上限 select{upDone|st.Done}——执行端只 EOF
	// 不 RST（如 hijack 后 CloseWrite 的流）而控制面 keep-alive 不关连接
	// 时，handleConn 永远挂着，白占一个连接配额槽（半开泄漏）。响应已在
	// EOF 时送完，上行再等超过 streamUpWaitTimeout 视为对端不再需要，
	// 按 half-open-timeout 分类记日志并收尾（defer 关 conn + RST 流）。
	timer := time.NewTimer(streamUpWaitTimeout)
	defer timer.Stop()
	select {
	case <-upDone:
	case <-st.Done():
		// 响应已完整送达后对端正常整关闭（FIN）是正常清理，保持静默。
		// 只有不支持 FIN 的旧端，TermRemoteRST 才按旧语义视为正常清理；
		// FIN-capable 对端发 RST 仍是异常（它本应先发 FIN）。
		// 隧道关闭 / 本端溢出 abort 在这个窗口里发生则还有上行数据在飞，
		// 记为真 drop。
		reason := st.DoneReason()
		if reason == tunnel.TermRemoteClose || (reason == tunnel.TermRemoteRST && !ag.closeFIN) {
			return
		}
		class, derr := streamDropClassForPeer(reason, ag.mux.Err(), ag.closeFIN)
		s.noteStreamDrop(class)
		s.streamDrop(name, conn.RemoteAddr(), class, derr)
	case <-timer.C:
		s.noteStreamDrop("half-open-timeout")
		s.streamDrop(name, conn.RemoteAddr(), "half-open-timeout", errStreamUpWaitTimeout)
	}
}

// streamDropLogWindow 是 RELAY-STREAM-DROP(class=remote-rst) 的抑制窗口，与
// fenceRejectLogWindow 保持同一量级。新端正常 FIN 已不再产生 drop；这里
// 只兜旧执行端滚动升级期间的 RST 噪音（问题清单 #48）。
//
// 是变量而非常量，测试用短窗口验证抑制与计数语义。用 atomic 保存：
// 服务 goroutine 在读写，本变量曾在测试赋值与 logEmpty 读取间构成数据竞争。
var streamDropLogWindowNanos atomic.Int64

func streamDropLogWindow() time.Duration {
	return time.Duration(streamDropLogWindowNanos.Load())
}

func setStreamDropLogWindow(d time.Duration) {
	streamDropLogWindowNanos.Store(int64(d))
}

func init() {
	setStreamDropLogWindow(5 * time.Minute)
	setEmptyLogWindow(5 * time.Minute)
	setFenceRejectLogWindow(5 * time.Minute)
	setLeaseRejectLogWindow(60 * time.Second)
}

// streamUpWaitTimeout 是 handleConn 在下行已干净半关闭后等待上行收尾的
// 上限（见 handleConn 第二阶段）。120s 与执行端 http.Server IdleTimeout
// 同量级：正常请求响应送完后上行早已 EOF，只有半开连接会耗满它。
// 是变量而非常量，测试用短超时验证。
var streamUpWaitTimeout = 120 * time.Second

var errStreamUpWaitTimeout = errors.New("up-wait timeout: peer half-closed but control conn stayed open")

// streamDropClass 把隧道层终止原因 + 隧道错误映射成日志分类 class 与日志 err：
//
//   - remote-rst：对端 RST。旧执行端正常关流仍走此路（新端改发 FIN，
//     由 handleConn 直接跳过、不计数），保留分类仅用于滚动升级兼容。
//     数据在 RST 前已发完（缓冲先读完）。唯一可抑制的类别；err 恒 nil
//     （哪怕此刻隧道恰好也死了——RST 已先发生，按先因归类，不重复报）。
//   - remote-close / local-close：新端正常 FIN / 本端正常 Close。不是
//     drop，handleConn 在计数前直接收尾；分类函数保留它们只为可读性。
//   - tunnel-closed：整条隧道关闭带走所有流（对端断开/读超时/pong 超时），
//     err 为隧道错误，逐条可见绝不抑制。
//   - local-overflow：v2 接收缓冲超过窗口，本端慢消费者/对端无流控，
//     本端复位保内存。真异常，逐条可见（过去与 remote-rst 同为 err=nil
//     被抑制 5 分钟，根因不可见，这是本分类要修的遮蔽）。
//   - local-abort / accept-backlog：本端主动作废。真异常，逐条可见。
//   - unknown：原因未记录但隧道有错，保守按 tunnel-closed 逐条可见。
func streamDropClass(reason tunnel.TermReason, muxErr error) (string, error) {
	switch reason {
	case tunnel.TermRemoteRST:
		return "remote-rst", nil
	case tunnel.TermRemoteClose:
		return "remote-close", nil
	case tunnel.TermLocalClose:
		return "local-close", nil
	case tunnel.TermTunnelClosed:
		return "tunnel-closed", muxErr
	case tunnel.TermLocalOverflow:
		return "local-overflow", muxErr
	case tunnel.TermLocalAbort, tunnel.TermAcceptBacklog:
		return string(reason), muxErr
	default:
		if muxErr != nil {
			return "tunnel-closed", muxErr
		}
		return "unknown", nil
	}
}

// errRemoteResetAfterFIN 是 FIN-capable 对端仍直接发 RST 时的分类错误。
// 新执行端正常 Close 先发 FIN，对端收到后流已以 TermRemoteClose 收尾；
// 还能看到 TermRemoteRST 只可能是 abort/溢出/积压拒绝等真异常，不能
// 继续套用旧端 RST 的 5 分钟限频把它藏掉。
var errRemoteResetAfterFIN = errors.New("peer sent RST despite close_fin capability (abnormal reset)")

// streamDropClassForPeer 在通用分类前加上对端能力维度：只有声明了
// CloseFIN 的对端，其 RST 才确定是异常；旧端 RST 保留 remote-rst 兼容语义。
func streamDropClassForPeer(reason tunnel.TermReason, muxErr error, peerFIN bool) (string, error) {
	if peerFIN && reason == tunnel.TermRemoteRST {
		return "remote-reset", errRemoteResetAfterFIN
	}
	return streamDropClass(reason, muxErr)
}

// streamDropSuppressible 报告类别是否可进限频窗口：仅
// remote-rst（旧执行端正常关流）可抑制，真异常类别一律逐条可见。
func streamDropSuppressible(class string) bool { return class == "remote-rst" }

// streamDrop 记一条 RELAY-STREAM-DROP（带 class 分类字段）。
//
// remote-rst 按 backend 窗口抑制：首条立即记，窗口内只累加，下一次
// 放行时带出“此前 N 次未记录”。其余类别逐条记录，绝不抑制，也不
// 冲刷 remote-rst 的抑制计数。
func (s *Server) streamDrop(name string, remote net.Addr, class string, err error) {
	if !streamDropSuppressible(class) {
		s.cfg.Logf("RELAY-STREAM-DROP backend=%s remote=%s class=%s err=%v", name, remote, class, err)
		return
	}
	v, _ := s.streamDropLog.LoadOrStore(name, &rateLog{})
	rl := v.(*rateLog)
	ok, note := rl.allow(time.Now().Unix(), streamDropLogWindow())
	if !ok {
		s.streamDropSuppressed.Add(1)
		return
	}
	s.cfg.Logf("RELAY-STREAM-DROP backend=%s remote=%s class=%s err=%v%s", name, remote, class, err, note)
}

// rateLog 让一类周期性日志每个键每 window 最多记一行。
// dash 每 5 秒探测一次，不限频的话空载期间日志全是这一句。
type rateLog struct {
	// mu 串行化放行判定与 skipped 清零。否则放行者判定成功后、调用方
	// note 之前到达的并发 suppressed 会被提前抽走，既有行抢先带出本应
	// 属于下一窗口的计数，又会让最终 skipped 少算。
	mu      sync.Mutex
	last    atomic.Int64 // 上次放行的 Unix 秒
	skipped atomic.Int64 // 窗口内被抑制的次数
}

// allow 报告本次是否应记日志；不应记时把 skipped 加一。
// now-last < window 时抑制，保证并发下每个窗口最多一条。放行时在同一把
// 锁内取走此前窗口累计的 skipped 并生成注记后缀，未被抑制的调用不会
// 把并发新增的 skipped 卷进当前日志行。
func (rl *rateLog) allow(now int64, window time.Duration) (bool, string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if now-rl.last.Load() < int64(window/time.Second) {
		rl.skipped.Add(1)
		return false, ""
	}
	rl.last.Store(now)
	n := rl.skipped.Swap(0)
	if n > 0 {
		return true, fmt.Sprintf("（此前 %d 次未记录）", n)
	}
	return true, ""
}

// emptyLogWindow 是空载拒绝日志的抑制窗口。空载后端会被面板每 5 秒探活
// 一次，30 秒窗口时 5+ 个空载后端仍能持续刷出每分钟数行。这里延长到 5
// 分钟：首次空载立即记，之后按 backend 汇总“此前 N 次未记录”。
//
// 是变量而非常量，测试用短窗口验证抑制与计数语义。用 atomic 保存（同 streamDropLogWindow）。
var emptyLogWindowNanos atomic.Int64

func emptyLogWindow() time.Duration {
	return time.Duration(emptyLogWindowNanos.Load())
}

func setEmptyLogWindow(d time.Duration) {
	emptyLogWindowNanos.Store(int64(d))
}

func (s *Server) logEmpty(name string) {
	v, _ := s.emptyLog.LoadOrStore(name, &rateLog{})
	rl := v.(*rateLog)
	ok, note := rl.allow(time.Now().Unix(), emptyLogWindow())
	if !ok {
		return
	}
	s.cfg.Logf("BACKEND %s 空载（无执行端挂载），拒绝连接%s", name, note)
}
