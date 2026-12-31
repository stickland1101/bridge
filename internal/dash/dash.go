// Package dash 提供一个只读的 bridge 控制面面板：把各后端容量 + 主机画像 +
// 进程表 + 趋势 + 串行闸门状态聚合成一个页面。
//
// 数据全部来自执行端的 HMAC 端点（/v1/health、/v1/sysinfo、/v1/procs）与本地
// 只读文件（趋势 JSONL、heavy-queue 状态）。面板唯一的写操作是"停进程"。
//
// 为什么放在控制面而不是执行端：面板要回答的是"这些后端里谁还能接活"，
// 只有控制面同时看得见全部后端；执行端跑 serve 时只能看见自己。
//
// 采集是后台定时做的，页面每个请求只读内存里的快照——浏览器刷新再频繁
// 也不会把 N 个后端的健康检查打成风暴。
package dash

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credevents"
	"github.com/stickland1101/bridge/internal/enroll"
	"github.com/stickland1101/bridge/internal/httpx"
	"github.com/stickland1101/bridge/internal/keepersnap"
	"github.com/stickland1101/bridge/internal/laneinbox"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/placement"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/supplyread"
	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
	"github.com/stickland1101/bridge/internal/telemetry"
	"github.com/stickland1101/bridge/internal/tempkeygate"
)

// Sample 是一个时间点的趋势样本（只存画曲线要用的几个数，省内存）。
type Sample struct {
	TS       int64   `json:"ts"`
	MemUsed  float64 `json:"mem"`  // 内存占用 %
	SwapUsed int64   `json:"swap"` // Swap 已用 MB
	Load1    float64 `json:"load"` // 1 分钟负载
	Procs    int     `json:"procs"`
}

// Backend 是面板上的一张卡片。
type Backend struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Local     bool   `json:"local"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Active    int64  `json:"active"`
	MaxJobs   int    `json:"max_jobs"`
	Sessions  int64  `json:"sessions"`
	// SessionsObserved 表示该卡的 sessions 数字有真实来源（新鲜探活响应带
	// sessions 字段、provider status 显式 active、或确实计算过租约）；
	// DB components 快照没有 sessions 字段时保持 false，聚合必须报 UNKNOWN。
	SessionsObserved   bool          `json:"sessions_observed,omitempty"`
	MaxSessions        int           `json:"max_sessions"`
	MaxSessionsUnknown bool          `json:"max_sessions_unknown,omitempty"` // provider 契约 max=null/0（容量未知，不冒充 0）
	SessionIdleS       int           `json:"session_idle_s"`
	Note               string        `json:"note"`
	Err                string        `json:"err"`
	Sys                proto.SysInfo `json:"sys"`
	History            []Sample      `json:"history"`

	Procs      []proto.Proc `json:"procs"`
	ProcsTotal int          `json:"procs_total"`
	ProcsErr   string       `json:"procs_err"`

	// ProbeTS/Fresh 是探活分级（probe_tier.go）的采样痕迹：
	// ProbeTS 是这张卡片最近一次真采样的 Unix 秒，0 表示从未采过；
	// Fresh 表示这一轮真的打了请求（曲线追加一个点），false 表示本轮
	// 用上一轮样本回填（档位未到点）。增量推送靠它决定要不要补趋势点。
	ProbeTS int64 `json:"probe_ts,omitempty"`
	Fresh   bool  `json:"fresh,omitempty"`

	// —— 动态执行端卡片 ——
	// Kind 区分卡片来源：空 = backends.json 的传统卡片；"colab" = 一条
	// Colab 租约；"server" = 一台常驻服务器执行端。前端据此选择渲染方式，
	// 并且只对传统卡片保留"离线隐藏"规则。
	Kind string `json:"kind,omitempty"`
	// Provider/ProviderKind 是 discovery 动态卡片的归属：provider 名与类别
	//（resident|leased）全部来自 provider status 文件，前端只显示不判定。
	Provider     string `json:"provider,omitempty"`
	ProviderKind string `json:"provider_kind,omitempty"`
	// Priority 参与卡片排序（降序、健康优先）：backends.json 后端取其配置
	// 优先级，discovery 卡片取 status 文件 priority 或同名后端优先级。
	Priority int `json:"priority,omitempty"`
	// MemPct 是 status 文件直接上报的内存占用百分比（动态卡片无 mem 总量时用）。
	MemPct float64 `json:"mem_pct,omitempty"`
	// Balance/Region/Size/InstanceID 是契约里 resident 后端的展示字段。
	Balance    *ProviderBalance `json:"balance,omitempty"`
	Region     string           `json:"region,omitempty"`
	Size       string           `json:"size,omitempty"`
	InstanceID string           `json:"instance_id,omitempty"`
	// Colab 租约元数据。
	Account       string `json:"account,omitempty"`
	Role          string `json:"role,omitempty"`
	RoleBadge     string `json:"role_badge,omitempty"` // active/warm/pool/draining
	Status        string `json:"status,omitempty"`
	ExpiresAt     int64  `json:"expires_at,omitempty"`
	RemainingS    int64  `json:"remaining_s,omitempty"` // 负数表示已过期
	Expired       bool   `json:"expired,omitempty"`
	Draining      bool   `json:"draining,omitempty"`
	DrainUntil    int64  `json:"drain_until,omitempty"`
	CooldownUntil int64  `json:"cooldown_until,omitempty"`
	Degraded      bool   `json:"degraded,omitempty"`
	// Stale 表示元数据来源（relay 心跳）已过期，卡片仍展示。
	Stale bool `json:"stale,omitempty"`
	// Roots 是服务器执行端允许访问的根目录（executors/ 策略）。
	Roots []string `json:"roots,omitempty"`
	// Proxy 是 colab_proxy 状态里与这条租约相关的连接数/权重/模式。
	Proxy *ProxyInfo `json:"proxy,omitempty"`
	// 负载/会话/内存画像：动态卡片用一次有界 /v1/health 探测填充，
	// 不依赖 sysinfo（租约探不到时只留元数据）。
	Load1      float64 `json:"load1,omitempty"`
	CPU        int     `json:"cpu,omitempty"`
	MemTotalMB int64   `json:"mem_total_mb,omitempty"`
	MemAvailMB int64   `json:"mem_avail_mb,omitempty"`
	// Telemetry is the read-only executor memory telemetry projection with
	// nullable fields, explicit source/synthetic markers and staleness derived
	// from captured_at_ms. It reserves dash/placement fields only and never
	// participates in scheduling or placement decisions.
	Telemetry *telemetry.View `json:"telemetry,omitempty"`

	// —— 探活语义（ROOTFIX-DASHFIX）——
	// State 是机器可读的探活/监听状态：online/starting/unmounted/recycled/
	// draining/degraded/timeout/refused/unreachable/http/decode/bind_failed/no_port。
	// StateText 是给用户看的一句话；前端卡片主文案只展示它，
	// Err/ProbeErr 里的原始错误只留在详情/日志（裸 "http 503: empty body"
	// 曾被用户读成前端故障）。
	State     string `json:"state,omitempty"`
	StateText string `json:"state_text,omitempty"`
	// ProbeErr 是最近一次探活的原始错误（排障用）。
	ProbeErr string `json:"probe_err,omitempty"`
	// ProfileAgeS/ProfileStale 表示当前画像来自上一次成功探测：
	// 探活失败时保留数值并标注年龄，而不是整卡只剩错误。
	ProfileAgeS  int64 `json:"profile_age_s,omitempty"`
	ProfileStale bool  `json:"profile_stale,omitempty"`
	// RelayReject 是 relay 回报的最近一次 REGISTER 被拒原因（该后端）。
	RelayReject   string `json:"relay_reject,omitempty"`
	RelayRejectAt int64  `json:"relay_reject_at,omitempty"`

	// —— 稳定身份卡（P0）——
	// IdentityKey = provider/region/账号别名/租约短 id；host hex 只做小字副标。
	IdentityKey          string `json:"identity_key,omitempty"`
	AccountAlias         string `json:"account_alias,omitempty"`
	AccountAliasFallback bool   `json:"account_alias_fallback,omitempty"`
	LeaseIDShort         string `json:"lease_id_short,omitempty"`
	HostHex              string `json:"host_hex,omitempty"`
	// Online/OnlineSource/LastSeenAt/OfflineForS 是三源派生值，不落快照。
	Online        bool   `json:"online,omitempty"`
	OnlineSource  string `json:"online_source,omitempty"`
	LastSeenAt    int64  `json:"last_seen_at,omitempty"`
	OfflineForS   int64  `json:"offline_for_s,omitempty"`
	HealthPending bool   `json:"health_pending,omitempty"`
	ProbeOK       bool   `json:"probe_ok,omitempty"` // 本次有成功探活落地（首帧覆盖判断用）
	// —— 首帧快照（P3）——
	NeedsConfirm   bool `json:"needs_confirm,omitempty"`   // 快照旧值，待后台重探确认
	SnapshotBacked bool `json:"snapshot_backed,omitempty"` // 该卡来自首帧快照
	// Version 是执行端自报版本（首帧字段之一）；Serviceable/FreeSessions
	// 是渲染派生值，只算不进快照。
	Version      string `json:"version,omitempty"`
	FreeSessions int    `json:"free_sessions,omitempty"`
	Serviceable  bool   `json:"serviceable,omitempty"`

	// Hidden 是面板“只隐藏不注销”标记（device_state.go）：默认列表不渲染，
	// 不影响调度、不断连、不删策略。DeviceOp 是异步删除任务的当前状态。
	Hidden   bool      `json:"hidden,omitempty"`
	DeviceOp *DeviceOp `json:"device_op,omitempty"`
	// Deletable 表示这是有 resident 策略的常驻设备，面板可以走删除流程；
	// 租约/colab 卡与无法确认策略的成员不给删除入口。
	Deletable bool `json:"deletable,omitempty"`

	// —— 运行时身份（DASH-IDENTITY）——
	// RuntimeKind 是展示用的运行时类型：执行端上报的 runtime_kind 优先，
	// 其次策略/backends.json 的配置 kind（kaggle/colab/modelscope/resident）。
	// 它和 Kind 不是一回事：Kind 是卡片类别（server/colab/空），决定前端
	// 渲染方式；RuntimeKind 只决定徽标文案——server 卡也要显示 "kaggle"。
	RuntimeKind string `json:"runtime_kind,omitempty"`
	// RuntimeID/Host 是执行端 /v1/health 自报的实例 id 与主机名。
	RuntimeID string `json:"runtime_id,omitempty"`
	Host      string `json:"host,omitempty"`
	// HealthName 是执行端自报的注册名（身份校验用，不是卡片名）。
	HealthName string `json:"health_name,omitempty"`
	// IdentityMismatch 表示同一端口上应答的是另一台执行端：不得以旧名
	// 显示在线（幽灵在线），必须降级并给出真实名字。
	IdentityMismatch bool `json:"identity_mismatch,omitempty"`
	// Aliases 是同一 backend_url 上的其它注册名：只展示，不单独出卡，
	// 也不参与调度/删除判定（调度读 backends.json，不受展示层影响）。
	Aliases []string `json:"aliases,omitempty"`
	// MetaUnknown 记录仍未知的展示字段及原因（not_reported/not_applicable），
	// 前端据此显示"未上报/不适用"，只有真的没有数据才回落 unknown。
	MetaUnknown []MetaGap `json:"meta_unknown,omitempty"`
	// Updated 是这张卡片元数据的最新观测时刻（策略 mtime/relay 状态/探活）。
	Updated int64 `json:"updated,omitempty"`
}

// Viewer 是当前访问者的身份信息，下发到前端做权限控制。
type Viewer struct {
	User       string `json:"user"`
	Role       string `json:"role"`
	IsAdmin    bool   `json:"is_admin"`
	AdminOn    bool   `json:"admin_on"`    // 是否启用了账号文件
	LogsOn     bool   `json:"logs_on"`     // 是否启用了日志源配置
	SessionsOn bool   `json:"sessions_on"` // 是否启用了会话事件视图
	// PlacementOn 表示服务端配置了放置规则文件：会话卡片可以拖拽到后端上。
	PlacementOn bool `json:"placement_on"`
	// RelayOn 表示服务端配置了 relay 控制/状态文件：可以展示并启停 relay 域。
	RelayOn bool `json:"relay_on"`
	// SettingsOn 表示服务端配置了分流/后端配置文件：可以展示设置页。
	SettingsOn bool `json:"settings_on"`
	// AgentsOn 表示服务端配置了 remote agent 相关路径：可以展示 Agents 页。
	AgentsOn bool `json:"agents_on"`
	// CredsOn 表示服务端启用了凭据密钥库视图（仅 admin 可见）。
	CredsOn bool `json:"creds_on"`
	// ExecutorOn 表示启用了执行端安装控制层（读写 colab-lab 契约目录）。
	ExecutorOn bool `json:"executor_on"`
	// DevicesOn 表示启用了设备注册码/删除/隐藏控制（管理员可写）。
	DevicesOn bool `json:"devices_on"`
	// HiddenCount 是当前被隐藏的设备数（用于“显示已隐藏”开关）。
	HiddenCount int `json:"hidden_count,omitempty"`
}

// Snapshot 是一次完整采集的结果。
type Snapshot struct {
	TS int64 `json:"ts"`
	// Rev 是结构性状态指纹的递增号（event_push.go）。客户端把上一轮的 rev
	// 带在 ?rev= 里，服务端据此决定推全量还是增量。
	Rev      int64      `json:"rev"`
	Version  string     `json:"version"`
	Backends []Backend  `json:"backends"`
	Queue    QueueState `json:"queue"`
	// Backpressure 是 DB 中各队列当前背压样本（trunk-gate-12）；无样本为空。
	Backpressure []bridgedb.BackpressureSample `json:"backpressure,omitempty"`
	HistoryErr   string                        `json:"history_err"`
	Sessions     []sessionlog.Session          `json:"sessions"`            // 会话生命周期（最近 N 个）
	Failures     []sessionlog.Event            `json:"failures"`            // 失败事件（最近 N 条）
	EventsErr    string                        `json:"events_err"`          // 事件文件读取错误
	TasksErr     string                        `json:"tasks_err,omitempty"` // 任务历史读取错误
	Me           Viewer                        `json:"me,omitempty"`        // 当前访问者身份（Handler 注入，不落采集缓存）
	// Pins 是会话放置规则（key → 目标后端）。面板据此在会话卡片上显示
	// "将在哪运行"，并支持拖拽修改。
	Pins map[string]placement.Pin `json:"pins,omitempty"`
	// Sched 是资源调度视图：本地水位 + 租约 + 策略。
	Sched *SchedState `json:"sched,omitempty"`
	// ThreePool 是四个 leased-runtime 供给源的只读观测视图。
	ThreePool *ThreePoolState `json:"three_pool,omitempty"`
	// Providers 是 discovery 到的每 provider 一份 status 快照（原文契约形），
	// 前端日志过滤/事件行与卡片徽标都从这里取数据，不写死任何 provider。
	Providers []ProviderStatus `json:"providers,omitempty"`
	// Relay 是 relay group 的启停控制视图。
	Relay *RelayState `json:"relay,omitempty"`
	// Tasks 是 trace 级任务历史（bridge exec / acp-remote 写入，最近 N 条）。
	Tasks []tasklog.Record `json:"tasks,omitempty"`
	// TasksOn 表示面板配置了任务历史文件（即使暂时为空）。
	TasksOn bool `json:"tasks_on,omitempty"`
	// ExecQueue 是 bridge exec/acp-remote 的跨进程 FIFO 票据队列。
	ExecQueue []taskqueue.Ticket `json:"exec_queue,omitempty"`
	// ExecQueueOn 表示面板配置了票据文件。
	ExecQueueOn     bool   `json:"exec_queue_on,omitempty"`
	ExecQueueStatus string `json:"exec_queue_status,omitempty"`
	ExecQueueErr    string `json:"exec_queue_err,omitempty"`
	// LaneQueue 是 lane 持久队列的只读视图（SQLite，bridge laneq 写）。
	LaneQueue    *lanequeue.View `json:"lane_queue,omitempty"`
	LaneQueueOn  bool            `json:"lane_queue_on,omitempty"`
	LaneQueueErr string          `json:"lane_queue_err,omitempty"`
	// DeviceOps 是异步删除任务（按设备名）。
	DeviceOps map[string]DeviceOp `json:"device_ops,omitempty"`
	// DevicesOn 表示服务端启用了设备管理（注册码/删除/隐藏）。
	DevicesOn bool `json:"devices_on,omitempty"`
	// Registry 是控制面注册表（executors.json）的对账/新鲜度视图。
	Registry *RegistryState `json:"registry,omitempty"`
	// Overview 是概览瓦片的聚合口径：覆盖全部池、隐藏排除、同 URL 别名去重、
	// 探活失败标不完整；按池拆分之和恒等于总计（overview.go）。
	Overview *OverviewSummary `json:"overview,omitempty"`
	// DBReadShadow 是同输入双算 legacy 概览 vs bridge.db 只读对照；
	// applied 恒为 false，只记录 diff/新鲜度/出口条件，不参与切流。
	DBReadShadow *DBReadShadowReport `json:"db_read_shadow,omitempty"`
	// SessionRegistry 是 sessions.jsonl 连接态归并 + 转录增长并集出的
	// live session 对账结果（按池拆分、UUID 去重）。
	SessionRegistry *SessionRegistry `json:"session_registry,omitempty"`
	// SessionTranscripts 是磁盘转录（.jsonl）live 统计。
	SessionTranscripts *SessionTranscripts `json:"session_transcripts,omitempty"`
	// CodegConnections is the independent Codeg API observation.
	CodegConnections *CodegConnections `json:"codeg_connections,omitempty"`
	// SessionReconcile 是 registry / relay agents / codeg connections 三源对账。
	SessionReconcile *SessionReconciliation `json:"session_reconcile,omitempty"`
	// DataSources 是每个采集数据源的聚合信封（status/age/error/口径）；
	// 期望清单独立于观测固定输出，缺失显式 no_data，读取失败显式 error。
	DataSources []DataSourceEnvelope `json:"data_sources,omitempty"`
	// RelayAgents 是 relay_agents 真实行的只读新鲜度视图（by_pool）；
	// stale=UNKNOWN 不带 by_pool，不探测 relay，不写库。
	RelayAgents supplyread.RelayAgentsSummary `json:"relay_agents"`
	// DashSnapshots 是 dash_snapshots 真实行的只读新鲜度视图；
	// stale/no_data 为显式 UNKNOWN，不返回 last-known 计数。
	DashSnapshots supplyread.DashSnapshotsSummary `json:"dash_snapshots"`
	// CredsOn 表示凭据库已配置（broker socket 或旧 store+key）；五项真行
	// 验收字段，恒输出不 omitempty，false 是诚实值不是缺失。
	CredsOn bool `json:"creds_on"`
	// FirstFrame 是 relay 首帧观测状态（observed/no_data），恒输出。
	FirstFrame *FirstFrameState `json:"first_frame"`
}

// SchedState 是面板用的调度快照。
type SchedState struct {
	Mode           string  `json:"mode"`
	PolicyPath     string  `json:"policy_path"`
	LeasesPath     string  `json:"leases_path"`
	CgroupPath     string  `json:"cgroup_path"`
	WorkingMB      int64   `json:"working_mb"`
	HighMB         int64   `json:"high_mb"`
	MaxMB          int64   `json:"max_mb"`
	HeadroomMB     int64   `json:"headroom_mb"`
	MemAvailMB     int64   `json:"mem_avail_mb"`
	PressureFull10 float64 `json:"pressure_full10"`
	LocalCLI       int     `json:"local_cli"`
	LocalAdapters  int     `json:"local_adapters"`
	MaxLocalCLI    int     `json:"max_local_cli"`
	MaxAdapters    int     `json:"max_local_adapters"`
	// AdaptersStatus/Err/Scope 显式标注进程数据源状态：ok、no_data、
	// error 或 degraded；缺失/失败不当成真实 0。
	AdaptersStatus string `json:"adapters_status,omitempty"`
	AdaptersErr    string `json:"adapters_err,omitempty"`
	// PolicyStatus/PolicyError 显式标注调度策略数据源状态（同 AdaptersStatus
	// 口径）：ok、no_data（文件缺失/为空/null/未配置）或 error（损坏/不可读）。
	// 非 ok 时 Mode/MaxLocalCLI/MaxAdapters 等 policy 数字是 DefaultPolicy
	// 回退值，不得当真值展示。
	PolicyStatus  string                 `json:"policy_status,omitempty"`
	PolicyError   string                 `json:"policy_error,omitempty"`
	AdaptersScope string                 `json:"adapters_scope,omitempty"`
	Admission     *sched.AdmissionStatus `json:"admission,omitempty"`
	Leases        []sched.Lease          `json:"leases"`
	LeasesStatus  string                 `json:"leases_status"`
	LeasesError   string                 `json:"leases_error,omitempty"`
	// Affinities 是跨 codeg 重启的落点记忆（只读展示，身份字段已脱敏）。
	Affinities       []sched.Affinity `json:"affinities"`
	AffinityPath     string           `json:"affinity_path"`
	AffinitiesStatus string           `json:"affinities_status"`
	AffinitiesError  string           `json:"affinities_error,omitempty"`
	// Colab 是临时执行端的租约/排空/失败冷却视图。没有配置/没有文件时为 nil。
	Colab *ColabState `json:"colab,omitempty"`
	// ColabPool 是租约池汇总（在线台数、总负载、最闲的一台），
	// Sched 卡片用它替代"只贴第一条租约"的旧展示。
	ColabPool *ColabPoolSummary `json:"colab_pool,omitempty"`
}

// ColabState 是面板用的 Colab 生命周期快照（不含任何 token）。
type ColabState struct {
	Leases  []sched.ColabLease            `json:"leases"`
	Control map[string]sched.ColabControl `json:"control,omitempty"`
	Health  map[string]sched.ColabHealth  `json:"health,omitempty"`
}

// Config 是采集器参数。
type Config struct {
	History    int    // 每个后端保留的样本数（默认 90）
	ProcsLimit int    // 每张卡片列多少进程（默认 12，0 表示不采集）
	StatePath  string // legacy history to replay, empty for memory only
	// LegacyStateWriter explicitly enables legacy history persistence and
	// registry pruning. Leave false on observation-only dash instances.
	LegacyStateWriter bool
	// LegacySQLiteReads permits compatibility reads of live WAL databases.
	// SQLite mode=ro may still create or touch WAL/SHM; passive is the default.
	LegacySQLiteReads bool
	QueuePath         string                // heavy-queue 状态文件，空表示不展示
	LocalSys          func() proto.SysInfo  // local 后端画像（cmd 注入，避免依赖 server 包）
	LocalProcs        func(int) proto.Procs // local 后端进程表
	Version           string                // 版本号，显示在页脚

	AdminStore *AdminStore // 管理员/审计（可选，nil 表示不启用写接口鉴权增强）
	LogStore   *LogStore   // 日志源（可选，nil 表示不启用日志页）

	// SessionEventsPath 会话生命周期事件文件（shim 写）。空表示不展示会话视图。
	SessionEventsPath string
	SessionEventsN    int // 读取的事件条数上限，<=0 用默认 500
	// TranscriptsDir 是 codeg acp-transcripts 根目录（递归扫描每个 agent
	// 子目录下的 .jsonl）。空则用 KeeperSnapshot.TranscriptsPath / 环境变量 /
	// 默认 ~/.local/share/codeg/acp-transcripts。
	TranscriptsDir       string
	TranscriptStaleAfter time.Duration
	// CodegAPI 可注入 codeg 连接源（单测用）。nil 时按本机环境发现。
	CodegAPI sched.CodegConnectionAPI

	// TasksPath 是 tasklog 的 JSONL（bridge exec / acp-remote 写）。
	// 空表示不展示任务历史。
	TasksPath string
	TasksN    int // 最近多少条，<=0 用默认 50

	// ExecQueuePath 是 taskqueue 的票据文件（bridge exec/acp-remote -wait）。
	// 空表示不展示跨进程排队。
	ExecQueuePath string

	// LaneQueuePath 是 lanequeue 的 SQLite 数据库（bridge laneq）。
	// 空表示不展示 lane 队列。
	LaneQueuePath string
	// BridgeDBPath is the optional phase-1 (direct SQLite) compatibility path.
	BridgeDBPath string
	// DashDBReadEnable is the approved dash DB-read cutover flag (CLI flag
	// default false; env BRIDGE_DASH_DB_READ_ENABLE; rollback wins via
	// BRIDGE_DASH_DB_READ_DISABLED). Applied additionally requires the
	// continuous shadow-ledger evidence window; there is no date gate.
	DashDBReadEnable bool
	// DBReadMarkerPath overrides the persistent applied-state marker path.
	// Empty uses BRIDGE_DASH_DB_READ_MARKER or ~/.local/state/bridge/...
	DBReadMarkerPath string
	// DBReadShadowLedgerPath enables the append-only JSONL shadow ledger.
	DBReadShadowLedgerPath string
	// ExecutorTelemetryDBPath enables best-effort persistence of executor
	// memory telemetry into the unified DB. Empty preserves legacy behavior;
	// JSON/health remains authoritative and write failures never break probes.
	ExecutorTelemetryDBPath string
	// BackpressureDBPath enables best-effort persistence of heavy-queue
	// backpressure samples into the unified DB on every Refresh
	// (trunk-gate-12 writer). Empty falls back to BridgeDBPath; both empty
	// disables writing (never implicitly creates DefaultPath). Queue state
	// file stays authoritative; write failures never break collection.
	BackpressureDBPath string
	// LaneLedgerPath is the unified DB read by /api/lane-ledger* (default:
	// BridgeDBPath, then bridgedb.DefaultPath()). Missing file => empty state.
	LaneLedgerPath string
	// BridgeDBSocket is the opt-in v1 owner reader for relay current state.
	BridgeDBSocket string

	// BackendsPath 是后端配置文件（backends.json）：设置页保存后端后
	// 调 Router.Reload() 热重载。空表示设置页不提供后端保存。
	BackendsPath string

	// 资源调度视图：策略文件与租约文件。任一为空则关闭调度卡片/接口。
	SchedPolicyPath string
	LeasesPath      string
	// Colab 生命周期文件。空表示用 bridge 的标准路径（BRIDGE_COLAB_* 可覆盖）。
	ColabLeasePath        string
	KaggleLeasePath       string
	ModelScopeCNLeasePath string
	ModelScopeAILeasePath string
	LeaseParamsPath       string
	ColabControlPath      string
	ColabHealthPath       string

	// Relay 控制/状态文件：控制文件由面板写入、relay 读取；状态文件反向。
	// 任一为空则关闭面板的“Relay 域”启停视图。
	RelayControlPath string
	RelayStatusPath  string

	// ExecutorsPath 是 `bridge executor apply` 写的摘要文件（executors.json）。
	//
	// DASH-IDENTITY 起它不再是卡片的事实来源（服务器卡改读 executors/
	// 策略目录 + backends.json + relay-status 三源），但仍被 CLI（executor
	// ls/drift）读取，所以面板负责对账清理残留条目、并报告 updated 新鲜度。
	// 空表示关闭对账（不读不写）。
	ExecutorsPath string
	// ExecutorDeadPath 是 relay 写的 executor-dead.json（死亡标记）。
	// 空表示不清理（库调用方不传就不动这个文件）。
	ExecutorDeadPath string
	// ProxyStatusPath 是 colab_proxy 写的状态文件（连接数/权重/模式）。
	// 空表示租约卡不展示代理信息。
	ProxyStatusPath string
	// ProviderStatusDir 是 provider status discovery 目录（每 provider 一份
	// status JSON）。为空时走 defaultProviderStatusDir()（环境变量或
	// ~/.config/bridge/provider-status.d）。目录缺失只是不发现新 provider。
	ProviderStatusDir string
	// LeaseURL 可覆盖租约健康探测地址（测试或多实例部署用）。
	// 为空时按 colab-a…d → 127.0.0.1:19002…19005 的固定表推导。
	LeaseURL func(sched.ColabLease) string

	// TrustProxy 信任反向代理透传的 X-Forwarded-User（仅当请求来自回环）。
	// 用于「nginx 已做 basic auth、dash 只负责角色映射」的部署：
	// 浏览器 → nginx(basic auth) → dash(回环)，nginx 认证通过后把用户名放进头，
	// dash 据此认定 admin。因 dash 只监听回环，外部无法伪造该头。
	TrustProxy bool

	// Placement 是会话放置规则存储（可为 nil，表示面板不提供拖拽放置）。
	Placement *placement.Store

	// ExecutorConfigDir 是 colab-lab 执行端运行时配置目录（executor.yaml +
	// manifests/ overlay）。空表示 BRIDGE_EXECUTOR_CONFIG_DIR 或契约默认路径。
	ExecutorConfigDir string
	// ExecutorFetch 可注入导入拉取（单测用）。nil 表示走 SSRF 防护的生产拉取。
	ExecutorFetch func(ctx context.Context, url string) ([]byte, string, error)

	// AgentsOn 表示启用 Agents 视图（remote agent 驱动管理）。
	AgentsOn bool
	// AgentsManifestPath 是 remote-agents.yaml（期望态）。
	AgentsManifestPath string
	// AgentOpsPath 是意向队列 agent-ops.jsonl（面板只写不消费）。
	AgentOpsPath string
	// AgentStatusPath 是 reconcile/status 写回的状态文件（面板只读）。
	AgentStatusPath string

	// CredsBrokerSocket 是 cred-broker 0600 管理面 unix socket（如
	// <state>/cred-broker/admin.sock）。配置后 dash 的密钥库列表/增删改轮换
	// 全部走 broker 接口，dash 进程无需也不持有 master.key。
	CredsBrokerSocket string
	// CredsStorePath 是旧版直连密钥库目录（含 keys.json）。仅在未配置
	// CredsBrokerSocket 的逃生期保留；与 CredsKeyFile 同时给出才启用。
	CredsStorePath string
	// CredsKeyFile 是旧版直连主密钥文件（32 字节，0600）。配置了
	// CredsBrokerSocket 时不再读取；缺失/权限不对时旧路径只报错不降级。
	CredsKeyFile string
	// CredsAuditPath 是旧版密钥库审计日志路径（空=<store>/audit.jsonl）。
	CredsAuditPath string
	// CredsDBPath 是统一凭据事件库路径（bridge.db；空=BRIDGE_DB/默认）。
	// 凭据事件与当前态元数据写入 cred_events/cred_capabilities 表，
	// audit.jsonl 仅保留为双写过渡（BRIDGE_CRED_AUDIT_JSONL=off 后停写）。
	CredsDBPath string
	// TempKeysModelsPath 是临时 key 单源生成的 models.json 路径（空则按
	// BRIDGE_TEMP_KEYS_MODELS / PI_CODING_AGENT_DIR / ~/.pi/agent 解析）。
	TempKeysModelsPath string

	// FirstFramePath 是首帧快照落盘路径。空表示不启用首帧旧值回填。
	FirstFramePath string
	// FirstFrameConfirmAfter 是快照条目保持可信的时长；超过则标待确认。
	FirstFrameConfirmAfter time.Duration

	// ProbeTiers 是探活分级策略（probe_tier.go）。nil 表示不启用分级，
	// 保持改动前的“每轮全量 5s 采集”（单测与 -probe-tiers=off 走这条）。
	ProbeTiers *ProbeTierPolicy

	// —— 设备 enrollment / 管理（2026-12-14）——
	// EnrollStore 为 nil 表示关闭注册码。EnrollServerURL 是设备侧命令里的
	// 控制面地址（留空按请求 Host 推导）；EnrollRelayHost 是 relay 主机名。
	EnrollStore        *enroll.Store
	EnrollServerURL    string
	EnrollRelayHost    string
	EnrollTokenDir     string // 设备 token 落盘目录，空用 ~/.config/bridge
	EnrollDockerImage  string // Docker tab 命令里的镜像
	ExecutorPolicyDir  string // 执行端策略目录，空用 executor.DefaultDir()
	DeviceStatePath    string // 隐藏状态文件，空表示不持久化
	DeleteDrainTimeout time.Duration
	DeleteWaitTimeout  time.Duration

	// KeeperSnapshot 是只读复合快照的采集路径配置（nil 使用默认路径）。
	// 每次 GET /api/keeper/snapshot 现场采集，不缓存、不写文件。
	KeeperSnapshot *keepersnap.Config

	// InboxWake 是 lane inbox 唤醒状态的只读查询配置（nil 时使用
	// KeeperSnapshot.InboxPath 或默认状态目录）。GET /api/keeper/inbox-wake
	// 每次现场 Peek，不写文件、不推进水位。
	InboxWake *laneinbox.Config
}

// Collector 定时采集并保留环形历史。
type Collector struct {
	rt  *router.Router
	cfg Config

	hist *historyStore

	mu   sync.RWMutex
	snap Snapshot
	ring map[string][]Sample

	// syncMu 串行化配置保存与 mtime 轮询；stamps 记录本实例上次同步到的
	// 磁盘版本（backends/sched），避免每次 GET 都无条件 Reload 健康缓存。
	syncMu sync.Mutex
	stamps map[string]fileStamp

	// schedMu 保护复用的 Manager。sched admission 校准节流状态保存在
	// Manager->AdmissionLedger 内；若每轮 Refresh 新建 Manager，lastRefresh
	// 每次都是零值，calibrate_interval_s 会失效并每次采集都打一条校准日志。
	schedMu     sync.Mutex
	schedMgr    *sched.Manager
	schedUsage  func() sched.LocalUsage // 测试注入；nil 时用全机 /proc 口径
	schedLogger *slog.Logger            // 测试注入；nil 时用 logx.Default()

	// profiles 缓存每个执行端最近一次成功的 Health（含时间）。动态卡片
	// 探活失败时用它保鲜画像——数值继续展示、标注“画像为 Ns 前”。
	// 与 hist 的分工：hist/ring 是给传统卡片的趋势采样（SysInfo，落盘），
	// 这里只留一份内存快照，不落盘、不进曲线，避免两套历史互相打架。
	profMu   sync.Mutex
	profiles map[string]profileSample

	// health 保存 relay_view/lease_probe/executor_dialin 三源证据；在线态
	// 每次 Derive，不缓存布尔值。
	health HealthLedger

	// shadowMu 只用于节流 db 读 shadow 日志；applied 仅在显式切流并落盘 marker 后为 true。
	shadowMu            sync.Mutex
	shadowLogLine       string
	shadowLogAt         time.Time
	shadowLedgerLastMS  int64
	shadowLedgerLastKey string

	// tempKeyGateState is the S3 auto-removal gate. It owns only process-local
	// in-flight leases and the shadow anchor; DB/config mutations stay in the
	// dash handler.
	tempKeyGateMu    sync.Mutex
	tempKeyGateState *tempkeygate.Gate
	// tempKeyApplyMu serializes the manual endpoint and the autonomous sweep so
	// two apply passes cannot interleave DB/models/keystore mutations.
	tempKeyApplyMu sync.Mutex

	// threePoolMu 保护三池页的 60 秒缓存。三池采集读多个状态文件，
	// 页面请求只拿缓存副本，避免并发 Refresh 或调用方改写缓存。
	threePoolMu       sync.Mutex
	threePoolCached   *ThreePoolState
	threePoolCachedAt time.Time
	threePoolNow      func() time.Time
	threePoolCollect  func() (*ThreePoolState, error)

	// 凭据事件库共享写句柄（惰性打开；Open 失败时内部降级到本地 spool）。
	credsSinkOnce sync.Once
	credsSink     *credevents.Sink

	// executor telemetry 统一 DB 写句柄（惰性打开；失败只降级为不落库）。
	telemetryDBOnce sync.Once
	telemetryDB     *bridgedb.Store

	// gate 是探活分级门（probe_tier.go）；nil 表示未启用分级。
	gate *probeGate
	// probeAudit 是逐目标探活对账账本（probe_audit.go）。
	probeAudit probeAudit
	// sysSamples/procsSamples 缓存未到点轮次的画像与进程表，避免慢档
	// 后端在面板上变成空卡片。sampleMu 保护这两个 map。
	sampleMu     sync.Mutex
	sysSamples   map[string]sysSample
	procsSamples map[string]procsSample
	// cardsNow/cardsPrev 是动态卡片（colab/server）上一轮与本轮的探活结果，
	// 供未到点轮次回填（carryPrevCard）。
	cardsNow  map[string]Backend
	cardsPrev map[string]Backend

	// 事件化推送（event_push.go）：eventMu 保护 rev/sig。
	eventMu  sync.Mutex
	rev      int64
	sig      uint64
	sigValid bool
	// 推送计数用原子操作，避免在 Handler 里抢 eventMu。
	fullPushes     int64
	heartbeats     int64
	fullBytes      int64
	heartbeatBytes int64

	// 设备管理（device_enroll.go / device_ops.go）。
	enroll        *enroll.Store
	enrollLimiter *enroll.Limiter
	provisionMu   sync.Mutex
	deviceState   *deviceStateStore
	deviceMu      sync.Mutex
	deviceOps     map[string]DeviceOp
}

// sysSample / procsSample 是分级采样缓存。
type sysSample struct {
	sys proto.SysInfo
	at  time.Time
}

type procsSample struct {
	procs proto.Procs
	at    time.Time
}

// principalFrom 从请求上下文取认证主体。
func principalFrom(r interface{ Context() context.Context }) *Principal {
	p, _ := r.Context().Value(principalKey{}).(*Principal)
	return p
}

// New 构造采集器。
func New(rt *router.Router, cfg Config) *Collector {
	if cfg.History <= 0 {
		cfg.History = 90
	}
	switch {
	case cfg.ProcsLimit < 0:
		cfg.ProcsLimit = 0 // 显式关闭进程采集
	case cfg.ProcsLimit == 0:
		cfg.ProcsLimit = 12
	}
	c := &Collector{
		rt:            rt,
		cfg:           cfg,
		hist:          newHistoryStore(cfg.StatePath),
		ring:          map[string][]Sample{},
		snap:          Snapshot{TS: time.Now().Unix()},
		stamps:        map[string]fileStamp{},
		profiles:      map[string]profileSample{},
		threePoolNow:  time.Now,
		enroll:        cfg.EnrollStore,
		enrollLimiter: enroll.NewLimiter(0, 0),
		deviceState:   newDeviceStateStore(cfg.DeviceStatePath),
		deviceOps:     map[string]DeviceOp{},
	}
	c.threePoolCollect = func() (*ThreePoolState, error) {
		return collectThreePool(c.cfg, c.cfg.SchedPolicyPath, nil), nil
	}
	if cfg.ProbeTiers != nil {
		pol := cfg.ProbeTiers.normalized()
		c.gate = newProbeGate(pol)
	}
	// 起始指纹：构造时的 Router 刚从同一份文件加载，不必再 Reload 一次。
	for _, kind := range []string{"backends", "sched"} {
		if st, err := fileStampOf(c.configPath(kind)); err == nil {
			c.stamps[kind] = st
		}
	}
	// 先把上次运行的历史读回来，重启后曲线是接上的而不是从零开始。
	c.hist.load(func(name string, s Sample) {
		h := append(c.ring[name], s)
		if len(h) > cfg.History {
			h = h[len(h)-cfg.History:]
		}
		c.ring[name] = h
	})
	return c
}

// Snapshot 返回最近一次采集结果的深拷贝（调用方可以随便改）。
func (c *Collector) Snapshot() Snapshot {
	// Supply watermark is read before taking the snapshot lock (local
	// read-only SQLite query; missing DB/table is no_data, never an error
	// that blocks the overview). Explicit BridgeDBPath wins; otherwise the
	// unified default DB is consulted so production dash needs no extra flag.
	supplyPath := strings.TrimSpace(c.cfg.BridgeDBPath)
	if supplyPath == "" {
		supplyPath = bridgedb.DefaultPath()
	}
	nowMS := time.Now().UnixMilli()
	supplySnap, supplyErr := supplyread.Read(context.Background(), supplyPath, nowMS)
	relayAgentsSnap, relayAgentsErr := supplyread.ReadRelayAgents(context.Background(), supplyPath, nowMS, supplyread.DefaultRelayMaxAgeMS)
	dashSnapshotsSnap, dashSnapshotsErr := supplyread.ReadDashSnapshots(context.Background(), supplyPath, nowMS, supplyread.DefaultDashSnapshotMaxAgeMS)

	c.mu.RLock()
	defer c.mu.RUnlock()
	out := Snapshot{
		TS:                 c.snap.TS,
		Rev:                c.snap.Rev,
		Version:            c.snap.Version,
		HistoryErr:         c.snap.HistoryErr,
		Queue:              c.snap.Queue,
		EventsErr:          c.snap.EventsErr,
		TasksErr:           c.snap.TasksErr,
		TasksOn:            c.snap.TasksOn,
		ExecQueue:          append([]taskqueue.Ticket{}, c.snap.ExecQueue...),
		ExecQueueOn:        c.snap.ExecQueueOn,
		ExecQueueStatus:    c.snap.ExecQueueStatus,
		ExecQueueErr:       c.snap.ExecQueueErr,
		LaneQueueOn:        c.snap.LaneQueueOn,
		LaneQueueErr:       c.snap.LaneQueueErr,
		Sessions:           append([]sessionlog.Session{}, c.snap.Sessions...),
		SessionRegistry:    cloneSessionRegistry(c.snap.SessionRegistry),
		SessionTranscripts: cloneSessionTranscripts(c.snap.SessionTranscripts),
		CodegConnections:   cloneCodegConnections(c.snap.CodegConnections),
		SessionReconcile:   cloneSessionReconciliation(c.snap.SessionReconcile),
		DataSources:        copyDataSources(c.snap.DataSources),
		Tasks:              append([]tasklog.Record{}, c.snap.Tasks...),
		Failures:           append([]sessionlog.Event{}, c.snap.Failures...),
		Backends:           make([]Backend, len(c.snap.Backends)),
		RelayAgents:        relayAgentsSnap,
		DashSnapshots:      dashSnapshotsSnap,
		Backpressure:       readBackpressure(supplyPath),
	}
	c.applySnapshotFields(&out, c.snap.Relay)
	if relayAgentsErr != nil {
		out.RelayAgents = supplyread.RelayAgentsSummary{Status: supplyread.StatusError}
	}
	if dashSnapshotsErr != nil {
		out.DashSnapshots = supplyread.DashSnapshotsSummary{Status: supplyread.StatusError}
	}
	if c.snap.LaneQueue != nil {
		lv := *c.snap.LaneQueue
		lv.Tickets = append([]lanequeue.Ticket{}, c.snap.LaneQueue.Tickets...)
		out.LaneQueue = &lv
	}
	if c.snap.ThreePool != nil {
		out.ThreePool = cloneThreePoolState(c.snap.ThreePool)
	}
	out.Providers = cloneProviderStatuses(c.snap.Providers)
	if c.snap.Sched != nil {
		s := *c.snap.Sched
		s.Leases = append([]sched.Lease{}, c.snap.Sched.Leases...)
		if c.snap.Sched.ColabPool != nil {
			cp := *c.snap.Sched.ColabPool
			s.ColabPool = &cp
		}
		if c.snap.Sched.Colab != nil {
			s.Colab = &ColabState{
				Leases:  append([]sched.ColabLease{}, c.snap.Sched.Colab.Leases...),
				Control: map[string]sched.ColabControl{},
				Health:  map[string]sched.ColabHealth{},
			}
			for k, v := range c.snap.Sched.Colab.Control {
				s.Colab.Control[k] = v
			}
			for k, v := range c.snap.Sched.Colab.Health {
				s.Colab.Health[k] = v
			}
		}
		out.Sched = &s
	}
	if c.snap.Relay != nil {
		r := *c.snap.Relay
		r.Groups = append([]RelayGroup{}, c.snap.Relay.Groups...)
		for i := range r.Groups {
			r.Groups[i].Members = append([]string{}, r.Groups[i].Members...)
			r.Groups[i].Backends = append([]string{}, r.Groups[i].Backends...)
			r.Groups[i].BackendStates = append([]RelayBackendState{}, r.Groups[i].BackendStates...)
		}
		out.Relay = &r
	}
	if c.snap.Registry != nil {
		reg := *c.snap.Registry
		reg.Pruned = append([]PruneAction{}, c.snap.Registry.Pruned...)
		out.Registry = &reg
	}
	if c.cfg.Placement != nil {
		_ = c.cfg.Placement.Reload()
		out.Pins = c.cfg.Placement.All()
	}
	copy(out.Backends, c.snap.Backends)
	for i := range out.Backends {
		out.Backends[i].History = append([]Sample{}, c.snap.Backends[i].History...)
		out.Backends[i].Procs = append([]proto.Proc{}, c.snap.Backends[i].Procs...)
		out.Backends[i].Roots = append([]string{}, c.snap.Backends[i].Roots...)
		out.Backends[i].Aliases = append([]string{}, c.snap.Backends[i].Aliases...)
		out.Backends[i].MetaUnknown = append([]MetaGap{}, c.snap.Backends[i].MetaUnknown...)
		if c.snap.Backends[i].Proxy != nil {
			pi := *c.snap.Backends[i].Proxy
			out.Backends[i].Proxy = &pi
		}
		if c.snap.Backends[i].Balance != nil {
			bl := *c.snap.Backends[i].Balance
			out.Backends[i].Balance = &bl
		}
	}
	out.Queue.Running = append([]QueueItem{}, c.snap.Queue.Running...)
	out.Queue.Queued = append([]QueueItem{}, c.snap.Queue.Queued...)
	// 隐藏标记与删除任务不写入采集缓存，读取时叠加：重启保留隐藏状态，
	// 删除进度也不会被下一次 Refresh 覆盖。
	out.DevicesOn = c.cfg.EnrollStore != nil && c.cfg.DeviceStatePath != ""
	if hidden := c.deviceState.hiddenNames(); len(hidden) > 0 {
		for i := range out.Backends {
			if hidden[out.Backends[i].Name] {
				out.Backends[i].Hidden = true
			}
		}
	}
	if ops := c.deviceOpSnapshot(); len(ops) > 0 {
		out.DeviceOps = ops
		for i := range out.Backends {
			if op, ok := ops[out.Backends[i].Name]; ok {
				cp := op
				out.Backends[i].DeviceOp = &cp
			}
		}
	}
	// 概览在隐藏/删除叠加之后计算，与卡片列表口径同源；live session
	// registry 与 provider-status 事实源一起传入，缺 colab.json 显式标缺源。
	out.Overview = aggregateOverviewWith(out.Backends, overviewSources{
		Registry:                  c.snap.SessionRegistry,
		Providers:                 c.snap.Providers,
		CheckColabProviderSource:  true,
		CheckKaggleProviderSource: true,
		DataSources:               c.snap.DataSources,
		Reconcile:                 c.snap.SessionReconcile,
		Now:                       out.TS,
		Supply:                    supplySnap,
		SupplyErr:                 supplyErr,
	})
	// Shadow DB read compare: computed from the same overview snapshot. It is
	// observe-only unless the explicit cutover switch and the continuous
	// ledger-evidence gate pass, and only then does a persisted marker allow
	// applied=true. Explicit BridgeDBPath wins; otherwise the unified
	// default DB is consulted.
	shadowPath := strings.TrimSpace(c.cfg.BridgeDBPath)
	if shadowPath == "" {
		shadowPath = bridgedb.DefaultPath()
	}
	if shadowPath != "" {
		rep := buildDBReadShadowReport(context.Background(), shadowPath, out.Overview, time.Now().UnixMilli(), c.snap.Providers, out.Backends)
		if c.dashDBReadCutoverEnabled() {
			// Post-cutover the overview feeding the "legacy" side is itself
			// DB-derived: label it instead of presenting a self-compare as
			// an independent legacy-vs-DB match.
			rep.LegacySource = DBReadShadowDBSource
		}
		c.applyDBReadCutoverState(&rep)
		if ledgerPath := c.dbReadShadowLedgerPath(); ledgerPath != "" {
			if err := c.appendDBReadShadowLedgerThrottled(ledgerPath, &rep); err != nil {
				fmt.Fprintf(os.Stderr, "dash: db-read-shadow-ledger write failed: %v\n", err)
			}
		}
		out.DBReadShadow = &rep
		c.logDBReadShadow(&rep)
	}
	return out
}

// DefaultInterval 是采集/页面轮询默认间隔（第二部署内存优化：5s -> 10s，
// 可用 -interval 或 BRIDGE_DASH_INTERVAL 覆盖回 5s）。降频减少采集与
// 快照序列化频率，预计 dash 进程省 1-3MiB 峰值 RSS 并降低 CPU。
const DefaultInterval = 10 * time.Second

// Run 后台定时采集，直到 ctx 结束。首轮立即执行，页面不会先空一拍。
func (c *Collector) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	// 采集间隔就是“最快刷新粒度”：-interval 被调得比 critical 档大时，
	// 关键后端的变更→显示会退化到采集间隔。这里只说一声，不默默改配置。
	if g := c.probeGateOf(); g != nil {
		if crit := g.policy.Interval(ProbeTierCritical); interval > crit {
			fmt.Fprintf(os.Stderr, "dash: 采集间隔 %s 大于 critical 档 %s，关键后端显示延迟会受采集间隔限制\n",
				interval, crit)
		}
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	st := time.NewTicker(configSyncInterval)
	defer st.Stop()
	// The S3 apply sweep is independent of the collection interval: shadow mode
	// (the default) returns 0 and keeps the gate observational only.
	// Cold start: converge models.json with the durable temp-key pool before
	// the first tick. This repairs a projection left stale by a crash or an
	// older process without touching pool rows or secrets.
	if err := c.reconcileTempKeyModels(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "dash: temp-key models reconcile: %v\n", err)
	}
	gateEvery := tempKeyGateSweepInterval()
	var gateT *time.Ticker
	var gateC <-chan time.Time
	if gateEvery > 0 {
		gateT = time.NewTicker(gateEvery)
		defer gateT.Stop()
		gateC = gateT.C
	}
	c.Refresh(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Refresh(ctx)
		case <-gateC:
			if errs := c.tempKeyGateSweep(ctx); len(errs) > 0 {
				fmt.Fprintf(os.Stderr, "dash: temp-key gate sweep: %s\n", strings.Join(errs, "; "))
			}
		case <-st.C:
			// 另一个 dash 实例/手工改了配置时，本实例的 Router 内存也要
			// 跟上；失败只记日志，下一轮继续试。
			if err := c.SyncConfigsFromDisk(); err != nil {
				fmt.Fprintf(os.Stderr, "dash: 配置同步失败: %v\n", err)
			}
		}
	}
}

// Refresh 采集一轮：容量来自 router 的健康缓存，画像/进程现拉。
//
// 启用探活分级（probe_tier.go）时，只有到点的后端才真发请求：健康检查走
// Router.AllDue，画像/进程表用上一轮样本回填，卡片上带 Fresh=false。
func (c *Collector) Refresh(ctx context.Context) Snapshot {
	dbSources := c.loadUnifiedDashSources(ctx)
	// relay 状态先读：它既是渲染事实，也是“哪些目标是 relay 后端端口、
	// 一律不做 TCP 探活”的判定依据（relay_sessions.go）。
	relayState := c.collectRelay(ctx)
	relayTargets := newRelayTargetSet(relayState)
	relayFacts := relaySessionFacts(relayState, time.Now())
	rows, _, due := c.probeRows(ctx, relayState)
	freshRow := func(name string) bool {
		if due == nil {
			return true // 未启用分级：保持改动前的每轮全量采样
		}
		return due[name]
	}
	byName := make(map[string]router.Row, len(rows))
	// legacyProbed 只收“本轮真的打过 /v1/health”的旧后端名：动态卡片
	// （server/租约）指向同一 URL 时复用它，避免同一轮对同一后端探两次
	//（问题清单 #48：kaggle 每后端约 23 次/分 = 两处探活叠加）。
	legacyProbed := make(map[string]client.Health, len(rows))
	for _, r := range rows {
		byName[r.Backend.Name] = r
		if (due == nil || due[r.Backend.Name]) && !relayTargets.matches(r.Backend.URL) {
			legacyProbed[r.Backend.Name] = r.Health
		}
	}

	// 按优先级排序展示，与 CLI status 的顺序一致。
	backends := c.rt.Config().Backends
	ordered := append([]client.Backend(nil), backends...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Priority > ordered[j].Priority })

	out := Snapshot{TS: time.Now().Unix(), Version: c.cfg.Version, Backends: make([]Backend, 0, len(ordered))}
	// 调度快照先算：local 卡片的会话数从这里取（见下）。
	schedState := c.collectSched()
	// Unified DB leases replace the legacy lease snapshot when enabled;
	// missing/unobserved data stays explicitly no_data.
	applyUnifiedLeases(dbSources, &schedState)
	// 动态执行端视图：colab 租约展开成一条一卡，服务器执行端一台一卡。
	// 两者都在这里一次性算好，旧 backends.json 卡片只负责"没被展开的部分"。
	var registry *RegistryState
	if c.cfg.LegacyStateWriter {
		registry = c.reconcileState(relayState, time.Now())
	} else {
		registry = c.registryView(time.Now())
	}
	proxy := loadProxyStatusReadOnly(c.cfg.ProxyStatusPath)
	c.beginCardRound()
	// discovery 视图先加载：Colab 租约卡在本地探活失败时用 Colab lane
	// 发布的 provider-status 事实（health_ok/sessions）兜底，随后同一份
	// provider 状态再展开成 discovery 卡片（同名不重复出卡）。
	providerStatuses := c.providerStatusesOf()
	colabCards, colabNames := c.collectColabCards(ctx, schedState, proxy, relayState, providerStatuses)
	serverCards, serverNames := c.collectServerCards(ctx, relayState, colabNames, legacyProbed)
	priorityByName := map[string]int{}
	for _, b := range ordered {
		priorityByName[b.Name] = b.Priority
	}
	providerCards := providerCards(providerStatuses, priorityByName, time.Now())
	providerNames := providerNameSet(providerStatuses)
	// colab 策略/后端由租约卡负责（一条租约一张卡），旧卡片必须让位。
	// 这里只用策略目录，不再读 executors.json。
	colabExecs := map[string]bool{}
	if pcards, _ := loadPolicyCards(c.policyDir()); len(pcards) > 0 {
		for name, pc := range pcards {
			if pc.Kind == "colab" {
				colabExecs[name] = true
			}
		}
	}
	// suppressed 决定一条 backends.json 旧卡片是否让位给动态卡片：
	//   - 已被租约卡/per-执行端卡覆盖的名字；
	//   - backends.json 里 kind=colab 的代理入口；
	//   - 有租约卡时那条历史遗留的 "colab" 单卡。
	// server 视图只在 relay 有实际上报时生效；relay 状态缺失时保持今天的
	// backends.json 行为（不合成 server 卡，也不抑制旧卡）。
	suppressed := func(name, kind string) bool {
		// 没有任何租约卡时（租约文件缺失/全为终态），旧 colab 卡片保持
		// 今天的展示，不能因为 backends.json 写了 kind=colab 就整块消失。
		if len(colabCards) > 0 {
			if colabNames[name] || colabExecs[name] {
				return true
			}
			if strings.EqualFold(strings.TrimSpace(kind), "colab") || name == "colab" {
				return true
			}
		}
		if len(serverCards) > 0 && serverNames[name] {
			return true
		}
		// discovery 卡片已覆盖同名 backend 时旧卡片让位（status 文件是
		// provider 侧的最新事实）；文件删除（offboard）后自动恢复旧卡。
		if len(providerCards) > 0 && providerNames[name] {
			return true
		}
		return false
	}
	for _, b := range ordered {
		if suppressed(b.Name, b.Kind) {
			continue
		}
		row := byName[b.Name]
		isFresh := freshRow(b.Name)
		allowProbe := !relayTargets.matches(b.URL)
		sys, sysAt, sysFresh := c.sampleSys(ctx, row, isFresh, allowProbe)
		e := Backend{
			Name:  b.Name,
			URL:   b.URL,
			Local: b.Local,
			// 保留配置里的运行时/厂商归属：归池与概览不能只看 backend 名。
			RuntimeKind:      normalizeRuntimeKind(b.Kind),
			Provider:         b.Provider,
			OK:               row.OK,
			LatencyMS:        row.Health.LatencyM,
			Active:           row.Health.Active,
			MaxJobs:          row.Health.MaxJobs,
			Sessions:         row.Health.Sessions,
			SessionsObserved: row.Health.SessionsObserved || row.Health.Sessions > 0,
			MaxSessions:      row.Health.MaxSessions,
			SessionIdleS:     row.Health.SessionIdleS,
			Note:             row.Health.ErrText,
			Sys:              sys,
			Priority:         b.Priority,
			Fresh:            sysFresh,
			ProbeTS:          sysAt,
		}
		if e.Local {
			e.Note = "本机执行"
			if schedState != nil {
				// local 后端的健康检查是本地合成的，不带会话数
				//（router.healthy 只填 MaxJobs），所以卡片上的会话
				// 仪表一直显示 "—"。从租约里数活的本地会话：死租约
				// 要等下次 Decide 的 reap 才清，必须用 Alive() 过滤。
				var live int64
				for _, l := range schedState.Leases {
					if l.Mode == "local" && l.Alive() {
						live++
					}
				}
				e.Sessions = live
				e.SessionsObserved = true
				if schedState.MaxLocalCLI > 0 {
					e.MaxSessions = schedState.MaxLocalCLI
				}
			}
		}
		// 两类错误分开展示：note 是"后端连不上"，err 是"后端活着但吐不出画像"
		// （典型是旧版本执行端）。混在一起会让人以为服务挂了。
		e.Err = e.Sys.ErrText

		// 画像都拿不到就别再问进程表了，省一个超时等待。
		if e.Sys.OK && c.cfg.ProcsLimit > 0 {
			if sysFresh {
				pr, _ := c.sampleProcs(ctx, row, allowProbe)
				e.Procs = pr.List
				e.ProcsTotal = pr.Total
				e.ProcsErr = pr.ErrText
			} else if pr, ok := c.cachedProcs(b.Name); ok {
				// 未到点：用上一轮的进程表，不重打请求。
				e.Procs = pr.List
				e.ProcsTotal = pr.Total
				e.ProcsErr = pr.ErrText
			}
			if e.Procs == nil {
				e.Procs = []proto.Proc{}
			}
		} else {
			e.Procs = []proto.Proc{}
		}
		if !allowProbe {
			if f, ok := relayFacts[b.Name]; ok {
				applyRelaySessionFact(&e, f, time.Now())
			} else {
				e.OK, e.Online, e.ProbeOK, e.Fresh = false, false, false, false
				e.State = "unknown"
				e.StateText = "relay 后端端口不做探活；relay-status 无该后端事实：在线态 UNKNOWN"
				e.HealthPending = true
				e.Stale = true
			}
		}
		out.Backends = append(out.Backends, e)
	}

	// 动态卡片排在旧卡片之后：概览先给 backends.json 的主执行端，
	// 再列 colab 租约与服务器执行端。
	out.Backends = append(out.Backends, colabCards...)
	out.Backends = append(out.Backends, serverCards...)
	// discovery 卡片最后追加（已在 providerCards 内按 priority 降序、
	// 健康优先排好）；某 backend 已被租约/服务器卡覆盖时不重复出卡。
	// 注意只看本轮真正生成的租约卡（terminated 租约仍在 colabNames 里，
	// 但已不出卡，不能让它继续压掉 provider 状态里的同名 backend）。
	colabCardNames := make(map[string]bool, len(colabCards))
	for _, card := range colabCards {
		colabCardNames[card.Name] = true
	}
	for _, pc := range providerCards {
		if colabCardNames[pc.Name] || serverNames[pc.Name] {
			continue
		}
		out.Backends = append(out.Backends, pc)
	}
	if dbSources.active && dbSources.components.enabled {
		// The unified components table is authoritative for the card list
		// when explicitly enabled; never fall back to hidden legacy cards.
		out.Backends = append([]Backend{}, dbSources.backends...)
	}
	out.Providers = providerStatuses
	if schedState != nil {
		schedState.ColabPool = summarizeColabPool(colabCards)
	}

	out.TS = time.Now().Unix()
	out.Queue = readQueue(c.cfg.QueuePath)
	c.recordQueueBackpressure(out.Queue, time.Now())
	out.Sched = schedState
	out.Relay = relayState
	c.applySnapshotFields(&out, relayState)
	out.Registry = registry
	out.ThreePool = c.cachedThreePool()
	if out.ThreePool != nil {
		out.ThreePool.LeaseReconcile = reconcileLeasePools(out.ThreePool, dbSources)
	}

	// backend 名→池的权威映射：以最终卡片（租约/provider/server/legacy）为准，
	// 再补 backends.json 配置里的归属（被动态卡抑制/未出卡的 backend 也能命中）。
	backendPools := backendPoolsOf(out.Backends)
	if c.rt != nil {
		for _, b := range c.rt.Config().Backends {
			key := backendPoolKey(b.Name)
			if key == "" {
				continue
			}
			pool := overviewPoolOf(&Backend{
				Name:        b.Name,
				Local:       b.Local,
				RuntimeKind: normalizeRuntimeKind(b.Kind),
				Provider:    b.Provider,
			})
			if cur := backendPools[key]; cur == "" || (cur == OverviewPoolDevice && pool != OverviewPoolDevice) {
				backendPools[key] = pool
			}
		}
	}

	// 会话生命周期事件：从 shim 写的 JSONL 读尾部，聚合成会话与失败列表，
	// 并从同一批事件归并 live session registry（供概览 live 会话数口径）。
	out.Sessions = []sessionlog.Session{}
	out.Failures = []sessionlog.Event{}
	out.SessionRegistry = nil
	out.SessionTranscripts = nil
	out.CodegConnections = nil
	out.SessionReconcile = nil
	sidPool := map[string]string{}
	var eventReg *SessionRegistry
	var registryReadError string
	unifiedSessions := dbSources.active && (dbSources.sessions.enabled || dbSources.events.enabled)
	if unifiedSessions {
		var readErr error
		for _, d := range []*unifiedDomainObs{&dbSources.sessions, &dbSources.events} {
			if d.enabled && d.err != nil {
				readErr = d.err
				break
			}
		}
		if readErr != nil {
			out.EventsErr = "事件库不可读: " + readErr.Error()
			registryReadError = out.EventsErr
		} else {
			now := time.Now()
			events := dbSources.sessionEvs
			out.Sessions = sessionlog.BuildSessionsAt(events, now, sessionlog.ShimAlive)
			if dbSources.sessions.enabled && dbSources.sessions.observed && len(dbSources.sessionRows) > 0 {
				out.Sessions = append([]sessionlog.Session{}, dbSources.sessionRows...)
			}
			out.Failures = sessionlog.FailureEvents(events)
			if len(events) > 0 || (dbSources.events.enabled && dbSources.events.observed) {
				eventReg = buildSessionRegistry(events, now, sessionlog.ShimAlive, backendPools)
				eventReg.Source = "bridge.db"
				updated := dbSources.events.updatedAt
				if dbSources.sessions.updatedAt > updated {
					updated = dbSources.sessions.updatedAt
				}
				if updated > 0 {
					eventReg.UpdatedAt = updated
					eventReg.AgeS = dataSourceAge(out.TS, eventReg.UpdatedAt)
				}
			}
			for i := range events {
				e := &events[i]
				if e.Backend == "" {
					continue
				}
				pool := poolOfBackend(e.Backend, backendPools)
				for _, id := range []string{e.SID, e.Trace} {
					if key := normalizeSessionID(id); key != "" {
						sidPool[key] = pool
					}
				}
			}
		}
	} else if c.cfg.SessionEventsPath != "" {
		n := c.cfg.SessionEventsN
		if n <= 0 {
			n = 500
		}
		events, updated, err := sessionlog.ReadTailChecked(c.cfg.SessionEventsPath, n)
		if err != nil {
			out.EventsErr = "事件文件不可读: " + err.Error()
			if !errors.Is(err, os.ErrNotExist) {
				registryReadError = out.EventsErr
			}
		} else {
			now := time.Now()
			out.Sessions = sessionlog.BuildSessionsAt(events, now, sessionlog.ShimAlive)
			out.Failures = sessionlog.FailureEvents(events)
			eventReg = buildSessionRegistry(events, now, sessionlog.ShimAlive, backendPools)
			eventReg.Source = c.cfg.SessionEventsPath
			eventReg.UpdatedAt = updated.Unix()
			eventReg.AgeS = dataSourceAge(out.TS, eventReg.UpdatedAt)
			for i := range events {
				e := &events[i]
				if e.Backend == "" {
					continue
				}
				pool := poolOfBackend(e.Backend, backendPools)
				for _, id := range []string{e.SID, e.Trace} {
					if key := normalizeSessionID(id); key != "" {
						sidPool[key] = pool
					}
				}
			}
		}
	}
	// 磁盘转录增长口径：与事件流并集（按 UUID 去重），只把 mtime 新鲜且
	// 尾部不是 turn_end/仅 usage_update 的 .jsonl 当 live；写不进去/缺失
	// 显示 No Data/Error，不静默当 0。
	staleAfter := c.cfg.TranscriptStaleAfter
	if staleAfter <= 0 {
		staleAfter = transcriptFreshAfter
	}
	staleIDs := map[string]bool{}
	if eventReg != nil {
		for _, sid := range eventReg.StaleSIDs {
			if key := normalizeSessionID(sid); key != "" {
				staleIDs[key] = true
			}
		}
	}
	tr := scanTranscriptSessions(c.transcriptDir(), time.Unix(out.TS, 0), staleAfter, sidPool, staleIDs)
	out.SessionTranscripts = tr
	// Preserve the transcript-enriched overview, but never reuse it as an
	// independent observation in reconciliation.
	liveReg := mergeTranscriptsIntoRegistry(cloneSessionRegistry(eventReg), tr, out.TS)
	if liveReg != nil {
		if liveReg.Source == "" {
			liveReg.Source = c.transcriptDir()
		}
		if liveReg.UpdatedAt == 0 {
			liveReg.UpdatedAt = out.TS
		}
		liveReg.AgeS = dataSourceAge(out.TS, liveReg.UpdatedAt)
	}
	out.SessionRegistry = liveReg
	out.CodegConnections = collectCodegConnections(ctx, c.cfg.CodegAPI, out.TS)
	out.SessionReconcile = buildSessionReconciliation(eventReg, registryReadError, relayState, out.CodegConnections, out.TS)

	// trace 级任务历史：bridge exec / acp-remote 每 10s 内写入 start/end。
	out.Tasks = []tasklog.Record{}
	out.TasksOn = c.cfg.TasksPath != ""
	if c.cfg.TasksPath != "" {
		n := c.cfg.TasksN
		if n <= 0 {
			n = 50
		}
		recs, err := tasklog.Read(c.cfg.TasksPath, n)
		if err != nil {
			out.TasksErr = "任务历史不可读: " + err.Error()
		} else {
			out.Tasks = append(out.Tasks, recs...)
		}
	}

	// 跨进程 FIFO 票据：bridge exec/acp-remote 的 -wait 队列。
	out.ExecQueueOn = c.cfg.ExecQueuePath != ""
	if c.cfg.ExecQueuePath != "" {
		tickets, err := taskqueue.Open(c.cfg.ExecQueuePath).Snapshot()
		switch {
		case errors.Is(err, os.ErrNotExist):
			out.ExecQueueStatus = DataSourceStatusNoData
		case err != nil:
			out.ExecQueueStatus = DataSourceStatusError
			out.ExecQueueErr = "执行队列不可读: " + err.Error()
		default:
			out.ExecQueueStatus = DataSourceStatusOK
			out.ExecQueue = tickets
		}
	}

	if dbSources.active && dbSources.laneQueue.enabled {
		out.LaneQueueOn = true
		if dbSources.laneQueue.err != nil {
			out.LaneQueueErr = "lane 队列不可读: " + dbSources.laneQueue.err.Error()
		} else if dbSources.laneQueue.observed {
			out.LaneQueue = dbSources.laneQueueView
		}
	} else if view, enabled, err := c.observeLaneQueue(ctx); enabled {
		out.LaneQueueOn = true
		if err != nil {
			out.LaneQueueErr = "lane 队列不可读: " + err.Error()
		} else {
			out.LaneQueue = view
		}
	}
	// trunk-gate-12: lane-queue 真实 Stats 入背压样本（heavy-queue 缺席时
	// 仍有生产者）；Missing/未观测不写，缺失保持 UNKNOWN。
	c.recordLaneQueueBackpressure(out.LaneQueue, time.Now())

	// 聚合数据源信封：期望清单固定，缺失=no_data / 读取失败=error，
	// 并带 age/口径；放在快照与概览上供接口与页面显式降级。
	out.DataSources = c.buildDataSources(&out, schedState, relayState, providerStatuses, out.ThreePool, len(out.Backends), out.TS, dbSources)

	c.mu.Lock()
	for i := range out.Backends {
		e := &out.Backends[i]
		// 只有本轮真采的样本才进趋势：慢档后端回填的旧样本再追加一次
		// 会在曲线上造出“同一秒两个点”的假台阶。
		if e.Sys.OK && e.Fresh {
			s := Sample{TS: out.TS, MemUsed: e.Sys.MemUsedP, SwapUsed: e.Sys.SwapUsedM,
				Load1: e.Sys.Load1, Procs: e.Sys.Procs}
			h := append(c.ring[e.Name], s)
			if len(h) > c.cfg.History {
				h = h[len(h)-c.cfg.History:]
			}
			c.ring[e.Name] = h
			if c.cfg.LegacyStateWriter {
				c.hist.append(e.Name, s)
			}
		}
		// 用空切片而非 nil：JSON 里给前端 [] 比 null 好处理。
		e.History = append([]Sample{}, c.ring[e.Name]...)
	}
	if c.cfg.LegacyStateWriter && c.hist.shouldCompact() {
		c.hist.compact(c.ring)
	}
	out.HistoryErr = c.hist.errText()
	// 事件化推送：结构性状态变了才推下一份全量（event_push.go）。
	out.Rev, _ = c.noteStateSignature(out)
	c.snap = out
	c.mu.Unlock()
	c.maybeLogProbeStats()

	// 不能在持写锁时调 Snapshot：RWMutex 不可重入，会自己把自己锁死。
	return c.Snapshot()
}

// sysFor 取单个后端的画像：local 走注入的采集函数，远端走 HTTP。
func (c *Collector) sysFor(ctx context.Context, row router.Row) proto.SysInfo {
	if row.Backend.Local {
		if c.cfg.LocalSys == nil {
			return proto.SysInfo{Name: row.Backend.Name, ErrText: "本地采集未启用"}
		}
		return c.cfg.LocalSys()
	}
	// 后端连健康检查都过不了时不要再打一次 sysinfo，省一个超时等待。
	if !row.OK {
		return proto.SysInfo{Name: row.Backend.Name, ErrText: orDefault(row.Health.ErrText, "unreachable")}
	}
	si := client.New(row.Backend).SysInfo(ctx)
	si.Name = row.Backend.Name
	return si
}

func (c *Collector) procsFor(ctx context.Context, row router.Row) proto.Procs {
	if row.Backend.Local {
		if c.cfg.LocalProcs == nil {
			return proto.Procs{Name: row.Backend.Name, ErrText: "本地进程采集未启用"}
		}
		return c.cfg.LocalProcs(c.cfg.ProcsLimit)
	}
	pr := client.New(row.Backend).Procs(ctx, c.cfg.ProcsLimit)
	pr.Name = row.Backend.Name
	return pr
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// Options 是面板服务的参数。
type Options struct {
	Listen   string        // 监听地址
	Interval time.Duration // 采集间隔
	Auth     string        // "user:pass"，空表示不做认证（仅允许回环监听）
}

// CheckOptions 校验参数并在不安全组合时拒绝启动。
//
// 安全默认：面板暴露内存/进程等主机信息，绑到非回环地址却不设认证
// 等于把这些数据公开到公网，因此宁可拒绝启动也不"默认无密"。
func CheckOptions(o Options) error {
	if o.Listen == "" {
		return fmt.Errorf("缺少监听地址")
	}
	host, _, err := net.SplitHostPort(o.Listen)
	if err != nil {
		return fmt.Errorf("监听地址 %q 非法: %w", o.Listen, err)
	}
	if o.Auth == "" {
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("监听 %s 不是回环地址，必须用 -auth user:pass 加认证", o.Listen)
		}
		return nil
	}
	if !strings.Contains(o.Auth, ":") {
		return fmt.Errorf("-auth 必须是 user:pass 形式")
	}
	return nil
}

// Handler 返回面板的 HTTP 处理链：页面 + /api/state + /api/kill +
// /api/logs* + /api/admin/*。
//
// 路径按"后缀"匹配，是为了能挂在任意前缀后面（nginx 的 /dash/ 之类）：
// 反代时前缀会被剥掉或保留，后缀匹配两种都能用，前端则用相对路径取数。
//
// authSpec 为旧的 "user:pass"（兼容）；若配置了 AdminStore 则优先走多账号校验。
func (c *Collector) Handler(authSpec string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		raw := r.URL.Path
		p := strings.TrimSuffix(raw, "/")
		switch {
		case p == "/healthz" || strings.HasSuffix(p, "/healthz"):
			// Liveness only: never let the SPA fallback answer healthz with HTML 200.
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
		case strings.HasSuffix(p, "/api/keeper/inbox-wake"):
			c.handleKeeperInboxWake(w, r)
		case strings.HasSuffix(p, "/api/keeper/snapshot") || strings.HasSuffix(p, "/api/snapshot"):
			c.handleKeeperSnapshot(w, r)
		case strings.HasSuffix(p, "/api/lane-ledger") || strings.HasSuffix(p, "/api/lane-ledger/snapshot") ||
			strings.HasSuffix(p, "/api/lane-ledger/lanes") || strings.Contains(p, "/api/lane-ledger/lanes/") ||
			strings.HasSuffix(p, "/api/lane-ledger/evaluations") || strings.HasSuffix(p, "/api/lane-ledger/evals") ||
			strings.HasSuffix(p, "/api/lane-ledger/events") ||
			strings.HasSuffix(p, "/api/lane-ledger/export.md") || strings.HasSuffix(p, "/api/lane-ledger/export") ||
			strings.HasSuffix(p, "/api/lane-ledger/lane"):
			c.handleLaneLedger(w, r)
		case strings.HasSuffix(p, "/api/state"):
			// 事件化推送：带上一轮 rev 且状态未变时只回增量（heartbeat），
			// 首屏/rev 不匹配/?full=1 时回全量。见 event_push.go。
			payload, full := c.stateResponse(stateRevParam(r), r.URL.Query().Get("full") != "", c.viewerOf(r))
			b, err := json.Marshal(payload)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if full {
				c.countFullPush(len(b))
			} else {
				c.countHeartbeat(len(b))
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(b)
		case strings.HasSuffix(p, "/api/devices/enroll"):
			c.handleEnrollGenerate(w, r)
		case strings.HasSuffix(p, "/api/devices/enroll/list"):
			c.handleEnrollList(w, r)
		case strings.HasSuffix(p, "/api/devices/enroll/revoke"):
			c.handleEnrollRevoke(w, r)
		case strings.HasSuffix(p, "/api/devices/hidden"):
			c.handleDeviceHidden(w, r)
		case strings.HasSuffix(p, "/api/devices/delete"):
			c.handleDeviceDelete(w, r)
		case strings.HasSuffix(p, "/api/devices/roots"):
			c.handleDeviceRoots(w, r)
		case strings.HasSuffix(p, "/api/device/enroll"):
			c.handleDeviceRedeem(w, r)
		case strings.HasSuffix(p, "/api/dash/probe-stats"):
			// 探活分级 + 事件化推送的计数口径（复测用）。
			writeJSON(w, struct {
				ProbeStats
				StatePushes StatePushStats `json:"state_pushes"`
			}{ProbeStats: c.ProbeStats(), StatePushes: c.StatePushStats()})
		case strings.HasSuffix(p, "/api/kill"):
			c.handleKill(w, r)
		case strings.HasSuffix(p, "/api/sessions"):
			c.handleSessions(w, r)
		case strings.Contains(p, "/api/sessions/") && strings.HasSuffix(p, "/share-bundle"):
			// /api/sessions/<id>/share-bundle（下载）；id 为空的畸形路径由 handler 回 404。
			c.handleShareBundle(w, r, p)
		case strings.HasSuffix(p, "/api/share") || strings.Contains(p, "/api/share/"):
			c.handleShare(w, r, p)
		case strings.HasSuffix(p, "/api/sched"):
			snap := c.Snapshot()
			if snap.Sched == nil {
				http.Error(w, "scheduler view disabled", http.StatusNotFound)
				return
			}
			writeJSON(w, snap.Sched)
		case strings.HasSuffix(p, "/api/relay/groups"):
			c.handleRelayGroups(w, r)
		case strings.HasSuffix(p, "/api/placement"):
			c.handlePlacement(w, r)
		case strings.HasSuffix(p, "/api/settings"):
			c.handleSettings(w, r)
		case strings.HasSuffix(p, "/api/executor/config"):
			c.handleExecutorConfig(w, r)
		case strings.HasSuffix(p, "/api/executor/import"):
			c.handleExecutorImport(w, r)
		case strings.HasSuffix(p, "/api/agents"):
			c.handleAgents(w, r)
		case strings.HasSuffix(p, "/api/creds/events"):
			c.handleCredsEvents(w, r)
		case strings.HasSuffix(p, "/api/creds/audit"):
			c.handleCredsAudit(w, r)
		case strings.HasSuffix(p, "/api/creds/denials"):
			c.handleCredsDenials(w, r)
		case strings.HasSuffix(p, "/api/creds/renewals"):
			c.handleCredsRenewals(w, r)
		case strings.HasSuffix(p, "/api/creds"):
			c.handleCreds(w, r)
		case strings.HasSuffix(p, "/api/temp-keys/outcome"):
			c.handleTempKeyOutcome(w, r)
		case strings.HasSuffix(p, "/api/temp-keys/gate"):
			c.handleTempKeyGate(w, r)
		case strings.HasSuffix(p, "/api/temp-keys"):
			c.handleTempKeys(w, r)
		case strings.HasSuffix(p, "/api/failures"):
			c.handleFailures(w, r)
		case strings.HasSuffix(p, "/api/dash/health-ledger"):
			c.handleHealthLedger(w, r)
		case strings.HasSuffix(p, "/api/tasks"):
			c.handleTasks(w, r)
		case strings.HasSuffix(p, "/api/logs/sources"):
			c.handleLogSources(w, r)
		case strings.HasSuffix(p, "/api/logs"):
			c.handleLogs(w, r)
		case strings.HasSuffix(p, "/api/admin/users"):
			c.handleAdminUsers(w, r)
		case strings.HasSuffix(p, "/api/admin/audit"):
			c.handleAdminAudit(w, r)
		case raw == "/" || strings.HasSuffix(raw, "/") || strings.HasSuffix(p, "/index.html"):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(Page))
		case p == "/favicon.ico" || strings.HasSuffix(p, "/favicon.ico"):
			// 浏览器打开面板时总会探一次 favicon：静默 204，
			// 避免每次访问都在日志里刷一条 404 噪音。后缀匹配以兼容
			// 反代保留前缀（/dash/favicon.ico）的形态。
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	// 认证：信任代理 > AdminStore 多账号 > 旧的 single user:pass。
	var auth http.Handler = mux
	var user, pass string
	if authSpec != "" {
		user, pass, _ = strings.Cut(authSpec, ":")
	}
	if c.cfg.TrustProxy {
		// 反向代理模式：信任 nginx 透传的 X-Forwarded-User（仅回环来源）。
		auth = c.proxyAuth(mux, c.cfg.AdminStore)
	} else if c.cfg.AdminStore != nil && (c.cfg.AdminStore.Configured() || c.cfg.AdminStore.Enabled() || user != "") {
		// Configured() 很关键：-admin-file 指向的文件暂时不存在时也必须走
		// authMiddleware（回退 -auth，或全部 401），而不是直接裸奔。
		st := c.cfg.AdminStore
		auth = c.authMiddleware(mux, st, user, pass)
	} else if authSpec != "" {
		auth = singleAuth(mux, user, pass)
	}
	// 设备兑换必须能在无管理员凭据时调用（设备只有一次性注册码）。
	// 只放行 POST /api/device/enroll；其它路径仍走原认证链。
	if c.enroll != nil {
		auth = c.allowDeviceRedeem(auth)
	}
	return auth
}

func (c *Collector) allowDeviceRedeem(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/api/device/enroll") {
			c.handleDeviceRedeem(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// proxyAuth 信任反向代理透传的用户名（仅回环来源）。角色优先从 admins.json
// 查（可用账号文件精细控制谁有管理权）；账号文件不存在则该用户视为 admin。
func (c *Collector) proxyAuth(next http.Handler, st *AdminStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := r.Header.Get("X-Forwarded-User")
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		loopback := ip != nil && ip.IsLoopback()
		if user == "" || !loopback {
			w.Header().Set("WWW-Authenticate", `Basic realm="bridge dash"`)
			http.Error(w, "401 unauthorized (proxy auth required)", http.StatusUnauthorized)
			return
		}
		role := RoleAdmin
		if st != nil && st.Enabled() {
			if p := st.RoleOf(user); p != "" {
				role = p
			} else {
				// 账号文件存在但该用户不在表中：拒绝。
				http.Error(w, "403 user not allowed", http.StatusForbidden)
				return
			}
		}
		ctx := context.WithValue(r.Context(), principalKey{}, &Principal{User: user, Role: role})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// viewerOf 构造当前访问者身份。
func (c *Collector) viewerOf(r *http.Request) Viewer {
	p := principalFrom(r)
	v := Viewer{}
	if p != nil {
		v.User = p.User
		v.Role = p.Role
		v.IsAdmin = p.IsAdmin()
	}
	if c.cfg.AdminStore != nil {
		v.AdminOn = c.cfg.AdminStore.Enabled()
	}
	if c.cfg.LogStore != nil {
		v.LogsOn = true
	}
	if c.cfg.SessionEventsPath != "" {
		v.SessionsOn = true
	}
	v.DevicesOn = c.cfg.EnrollStore != nil && c.cfg.DeviceStatePath != ""
	v.HiddenCount = len(c.deviceState.list())
	v.PlacementOn = c.cfg.Placement != nil
	v.RelayOn = c.cfg.RelayControlPath != "" || c.cfg.RelayStatusPath != "" || c.cfg.BridgeDBSocket != ""
	v.SettingsOn = c.cfg.SchedPolicyPath != "" || c.cfg.BackendsPath != ""
	v.AgentsOn = c.agentsEnabled()
	v.CredsOn = c.credsEnabled()
	v.ExecutorOn = c.executorConfigDir() != ""
	return v
}

// authMiddleware 从 Basic 提取账号，交给 AdminStore 校验，注入主体到上下文。
func (c *Collector) authMiddleware(next http.Handler, st *AdminStore, fbUser, fbPass string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		var principal *Principal
		if ok {
			// 兼容回退：若账号文件未启用，用 -auth 的单账号校验参数。
			if !st.Enabled() {
				fb := NewFallbackStore(fbUser, fbPass)
				principal = fb.Authenticate(u, p)
			} else {
				principal = st.Authenticate(u, p)
			}
		}
		if principal == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="bridge dash"`)
			http.Error(w, "401 unauthorized", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), principalKey{}, principal)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// singleAuth 保留旧的单账号认证（无 AdminStore 时用），注入 admin 主体。
func singleAuth(next http.Handler, user, pass string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="bridge dash"`)
			http.Error(w, "401 unauthorized", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), principalKey{}, &Principal{User: u, Role: RoleAdmin})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// NewFallbackStore 构造一个仅含单账号的临时 AdminStore（用于回退认证）。
func NewFallbackStore(user, pass string) *AdminStore {
	return &AdminStore{fallbackUser: user, fallbackPass: pass}
}

// writeJSON 输出 JSON。
func writeJSON(w http.ResponseWriter, v any) { httpx.WriteJSON(w, v) }

// writeJSONStatus 以指定状态码输出 JSON（先写状态码再写 body）。
func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	httpx.WriteJSONStatus(w, code, v)
}

// requireAdmin 校验管理员门禁（含 CSRF 头），失败返回 false 并记审计。
func (c *Collector) requireAdmin(w http.ResponseWriter, r *http.Request, action, target string) bool {
	if r.Method == http.MethodGet {
		// GET 由调用方单独处理（只读接口也要角色门禁）。
	}
	if r.Header.Get("X-Bridge-Dash") != "1" {
		c.audit(r, action, target, false, "missing csrf header")
		http.Error(w, "缺少 X-Bridge-Dash 头", http.StatusForbidden)
		return false
	}
	p := principalFrom(r)
	if !p.IsAdmin() {
		c.audit(r, action, target, false, "forbidden")
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": "需要管理员权限"})
		return false
	}
	return true
}

// audit 记一条审计。
func (c *Collector) audit(r *http.Request, action, target string, ok bool, reason string) {
	if c.cfg.AdminStore == nil {
		return
	}
	c.cfg.AdminStore.Audit(principalFrom(r), action, target, ok, reason, r.RemoteAddr)
}

// redactAffinityKey 隐藏 sid: 的完整 id。session id 与可推导的 command id
// 组合后接近凭据，面板/API 不需要完整值。
func redactAffinityKey(key string) string {
	id := strings.TrimPrefix(key, "sid:")
	if id == key {
		return key
	}
	if len(id) > 8 {
		return "sid:" + id[:8] + "…"
	}
	if len(id) > 2 {
		return "sid:" + id[:len(id)/2] + "…"
	}
	return "sid:…"
}

// collectSched observes cgroup and published scheduler snapshots without
// creating lockfiles, reserving resources, or exposing resume credentials.
func (c *Collector) collectSched() *SchedState {
	if c.cfg.SchedPolicyPath == "" && c.cfg.LeasesPath == "" {
		return nil
	}
	pol, err := sched.LoadPolicy(c.cfg.SchedPolicyPath)
	if err != nil {
		pol = sched.DefaultPolicy()
	}
	// LoadPolicy 对缺失/空/null 静默回退默认、损坏才报错；面板必须把
	// 回退显形，否则默认 policy 数字会被当真值（E3）。
	policyStatus, policyError := schedPolicyStatus(c.cfg.SchedPolicyPath, err)
	c.schedMu.Lock()
	defer c.schedMu.Unlock()
	if c.schedMgr == nil {
		mgr := sched.NewManager(pol, sched.OpenStore(c.cfg.LeasesPath))
		// dash 以 pid:host 运行，/proc 看到宿主进程；按 cgroup 过滤会把
		// codeg 容器里的 adapter 全部筛掉。面板展示用全机 /proc 口径，
		// 并复用同一 Manager 以保持校准节流。
		mgr.Usage = func() sched.LocalUsage {
			if c.schedUsage != nil {
				return c.schedUsage()
			}
			return sched.SnapshotLocalAllProcs(mgr.Policy.Local.CgroupPath)
		}
		c.schedMgr = mgr
	} else {
		c.schedMgr.Policy = pol
	}
	if c.schedLogger != nil {
		c.schedMgr.AdmissionLedger().Logger = c.schedLogger
	}
	mgr := c.schedMgr
	st, leaseErr, affErr := mgr.ObserveStatus()
	leases := st.Leases
	leaseStatus, leaseError := observationStatus(leaseErr)
	affStatus, affError := observationStatus(affErr)
	if st.AffinityPath == "" {
		affStatus = DataSourceStatusNoData
	}
	// 面板只读展示，绝不下发 resume token；session id 也按接近凭据处理。
	for i := range leases {
		leases[i].ResumeToken = ""
		leases[i].SessionID = ""
	}
	affs := st.Affinities
	for i := range affs {
		affs[i].ResumeToken = ""
		affs[i].SessionID = ""
		affs[i].Key = redactAffinityKey(affs[i].Key)
	}
	adm := st.Admission
	return &SchedState{
		Mode:             pol.Mode,
		PolicyPath:       c.cfg.SchedPolicyPath,
		LeasesPath:       c.cfg.LeasesPath,
		CgroupPath:       st.Usage.Cgroup.Path,
		WorkingMB:        st.Usage.Cgroup.WorkingMB,
		HighMB:           st.Usage.Cgroup.HighMB,
		MaxMB:            st.Usage.Cgroup.MaxMB,
		HeadroomMB:       st.HeadroomMB,
		MemAvailMB:       st.Usage.MemAvailMB,
		PressureFull10:   st.Usage.Cgroup.PressureFull10,
		LocalCLI:         st.Usage.CLICount,
		LocalAdapters:    st.Usage.AdapterCount,
		MaxLocalCLI:      pol.Local.MaxLocalCLI,
		MaxAdapters:      pol.Local.MaxLocalAdapters,
		AdaptersStatus:   adm.AdaptersStatus,
		AdaptersErr:      adm.AdaptersErr,
		PolicyStatus:     policyStatus,
		PolicyError:      policyError,
		AdaptersScope:    adm.ScanFilter,
		Admission:        &adm,
		Leases:           leases,
		LeasesStatus:     leaseStatus,
		LeasesError:      leaseError,
		Affinities:       affs,
		AffinityPath:     st.AffinityPath,
		AffinitiesStatus: affStatus,
		AffinitiesError:  affError,
		Colab:            collectColab(c.cfg),
	}
}

func applyUnifiedLeases(db *unifiedDashSources, sp **SchedState) {
	if db == nil || !db.active || !db.leases.enabled {
		return
	}
	if *sp == nil {
		*sp = &SchedState{
			Leases:           []sched.Lease{},
			LeasesStatus:     DataSourceStatusNoData,
			Affinities:       []sched.Affinity{},
			AffinitiesStatus: DataSourceStatusNoData,
		}
	}
	st := *sp
	st.LeasesPath = db.path
	switch {
	case db.leases.err != nil:
		st.Leases = []sched.Lease{}
		st.LeasesStatus = DataSourceStatusError
		st.LeasesError = db.leases.err.Error()
	case !db.leases.observed:
		st.Leases = []sched.Lease{}
		st.LeasesStatus = DataSourceStatusNoData
		st.LeasesError = ""
	default:
		st.Leases = append([]sched.Lease{}, db.schedLeases...)
		st.LeasesStatus = DataSourceStatusOK
		st.LeasesError = ""
	}
	if st.Colab == nil {
		st.Colab = &ColabState{Leases: []sched.ColabLease{}}
	}
	st.Colab.Leases = append([]sched.ColabLease{}, db.colabLeases...)
}

// schedPolicyStatus classifies the policy file behind collectSched using the
// same ok/no_data/error vocabulary as AdaptersStatus. sched.LoadPolicy
// silently substitutes DefaultPolicy for a missing, empty or JSON-null file
// (null unmarshals as a no-op) and only errors on corrupt content, so the
// file itself is inspected here: anything that did not actually configure
// the policy is no_data, corrupt/unreadable is error, and in both cases the
// detail says the panel numbers are defaults, not truth.
func schedPolicyStatus(path string, loadErr error) (status, detail string) {
	if loadErr != nil {
		return DataSourceStatusError, "policy 加载失败，面板数字为默认值: " + loadErr.Error()
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return DataSourceStatusNoData, "未配置 policy 文件，面板数字为默认值"
	}
	switch strings.ToLower(trimmed) {
	case "off", "0", "false", "none":
		// Explicit operator off-switch (see sched.LoadPolicyWithStatus).
		return DataSourceStatusOK, ""
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DataSourceStatusNoData, "policy 文件缺失，面板数字为默认值"
	}
	if err != nil {
		return DataSourceStatusError, "policy 文件不可读，面板数字为默认值: " + err.Error()
	}
	switch strings.TrimSpace(string(raw)) {
	case "":
		return DataSourceStatusNoData, "policy 文件为空，面板数字为默认值"
	case "null":
		return DataSourceStatusNoData, "policy 文件为 null，面板数字为默认值"
	}
	return DataSourceStatusOK, ""
}

func observationStatus(err error) (status, detail string) {
	switch {
	case err == nil:
		return DataSourceStatusOK, ""
	case errors.Is(err, os.ErrNotExist):
		return DataSourceStatusNoData, ""
	default:
		return DataSourceStatusError, err.Error()
	}
}

// collectColab 读取 admin 发布的租约/排空/冷却视图。三个文件都不含 token；
// 缺失/损坏按空状态处理，不影响面板其余部分。
func collectColab(cfg Config) *ColabState {
	lp := cfg.ColabLeasePath
	if lp == "" {
		lp = sched.DefaultColabLeasePath()
	}
	cp := cfg.ColabControlPath
	if cp == "" {
		cp = sched.DefaultColabControlPath()
	}
	hp := cfg.ColabHealthPath
	if hp == "" {
		hp = sched.DefaultColabHealthPath()
	}
	st := sched.LoadColabRuntimeStateFrom(lp, cp, hp)
	leases := st.ColabLeases()
	if leases == nil {
		leases = []sched.ColabLease{}
	}
	return &ColabState{Leases: leases, Control: st.Control, Health: st.Health}
}
