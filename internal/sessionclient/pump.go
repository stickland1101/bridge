package sessionclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/session"
	sessionlog "github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/tasklog"
)

// ResumeState 是一条可跨进程恢复的执行端会话凭据。
//
// SessionID 是执行端 server/session.go 分配的会话 id，ResumeToken 是服务端
// 在首个 Welcome 下发的令牌；LastSeen 是上次已交付的输出序号，跨进程重连
// 时**不应**沿用（新进程要从 0 重放输出），保留字段仅供诊断。
type ResumeState struct {
	SessionID   string
	ResumeToken string
	LastSeen    uint64
}

// Config 配置一次会话转发。
type Config struct {
	// Dial 建立一条到执行端 /v1/session 的 WebSocket。Resume 为真时调用方
	// 应带上 resume=1。
	Dial func(ctx context.Context) (*websocket.Conn, error)
	// DialFresh, when set, prepares and dials a new process, including
	// retries after start_failed. Dial still handles persisted attach and
	// redials of a known session. Both may use resume=1 on the wire.
	DialFresh func(ctx context.Context) (*websocket.Conn, error)
	// Resume 表示执行端声明支持可恢复会话（health.session_resume）。
	// 为假时走旧式直通：不握手、不重连。
	Resume bool

	// Env 是嵌套会话首次创建时要继承的显式环境变量；随 Hello 发送，
	// 服务端仅在新会话启动时合并，重连不改变已运行进程的环境。
	Env map[string]string

	// ResumeFrom 是跨进程唤醒时从持久状态恢复的执行端会话凭据
	//（HIB-WAKE-FIX）。非空时首帧 Hello 直接带 SessionID + ResumeToken，
	// 让执行端把新 adapter 接回挂起前的会话（服务端 attach 时会 thaw）。
	//
	// 与「先建新会话、失败再试恢复」不同：凭据一旦给出就只走 attach，
	// 服务端返回 unknown_session / bad_resume_token 时 Run 以
	// resume_expired 结束，绝不会静默新建一个会话冒充满血恢复。
	// 调用方负责把 SessionID/ResumeToken 持久化到进程外。
	ResumeFrom *ResumeState

	// OnHead 在收到输出帧、seen 水位前进时调用（每个新序号一次）。acp-remote
	// 用它把 LastSeen 持久化，跨进程 attach 时执行端不必从很旧的 head 重放。
	OnHead func(uint64)

	Input  *Input
	Stdout io.Writer
	Stderr io.Writer

	// Backend 是本次会话的目标后端名（acp-remote/shim 填 targets 里的名字），
	// 只用于断开日志里的定位字段；为空时日志里不带 backend。
	Backend string

	Logf func(format string, args ...any)
	// Event 记录生命周期事件（sessionlog 的 Kind*）；可为 nil。
	Event func(kind, reason string, fail bool)
	// OnResume 在每次成功接回既有会话后调用（用于触发会话文件增量同步）；可为 nil。
	OnResume func()
	// StdinBase 是 Input 的起始偏移（默认 0）。跨租约迁移后新执行端的
	// stdin 偏移从 0 开始编号，而 Input 的绝对偏移从 Rebase() 处继续，
	// 接回（Welcome.StdinOff）时要加上这个基数才能定位到同一条日志位置。
	StdinBase uint64

	// TermDisplay 是工具结果显示回传面的限流策略（nil = 0=不限/关）。
	// 阈值必须由调用方带来源传入，代码里不写估算帽。
	TermDisplay *TermDisplayPolicy

	// Takeover 在“迁到新执行端”时使用：仅在本次 Run 的第一条连接握手成功
	// 之后、进入转发循环之前调用一次，给调用方一个同步读写远端 stdio 的
	// 通道，用来在新 adapter 上重建 ACP 会话（initialize + session/load）。
	//
	// 为什么不能靠重放 stdin：新 adapter 是全新进程，重放 initialize /
	// session/new 会让 codeg 收到重复响应、session/load 的回放也会把历史
	// 消息重复推给 codeg。接管期间读到的帧一律由调用方消费（不转发），
	// 握手完成后从下一个序号继续正常转发。
	//
	// 返回错误表示这条租约建不起会话（例如新执行端也找不到会话文件）：
	// Run 会立即以 migration_takeover_failed 结束，由调用方决定换租约。
	Takeover TakeoverFunc

	// OnMeta 在收到远端 Meta 帧时调用（含远端 PID）；可为 nil。
	// acp-remote 用它启动 RSS 采样，任务日志据此记录峰值内存。
	OnMeta func(pid int)
	// OnWelcome 在每次成功握手（首连或重连接回）后调用，带 Welcome
	//（StdinOff/Resumed/Head）；可为 nil。acp-remote 用它写 ledger
	// accepted 行（A §3.4：Welcome 收到即 accepted）。legacy 直通
	// 没有 Welcome，不调用。
	OnWelcome func(wel proto.Welcome)
	// OnReady runs once for a new session, after a successful handshake
	// (including legacy Meta) and any Takeover, before forwarding stdin.
	OnReady func()

	// 重连预算：连续失败 MaxAttempts 次或累计等待超过 MaxTotalWait 即放弃。
	// 每次成功接回后清零——长会话不会因为一天里零星抖动几十次而被判死。
	MaxAttempts  int
	MaxTotalWait time.Duration
	BaseDelay    time.Duration
	MaxDelay     time.Duration
	// FirstAttempts 是会话尚未建立时的尝试次数。后端压根连不上时应尽快让位给
	// 下一个后端或本地，而不是把完整的重连预算耗在一个死后端上。
	FirstAttempts int
	// StartRetryAttempts 专给"执行端拒绝启动、但原因看起来是暂时的"这一类失败
	// （cwd 目录不可达的 EACCES/EAGAIN、fd 用光、磁盘满……）。
	// 这类失败与 FirstAttempts 的语义相反：不该立刻让位，而应多等一会儿——
	// 2026-11-23 事故里执行端 workspace 属主被临时改成别的 uid，chdir 返回
	// EACCES，一次抖动就把整条会话判死并回落本地，本地内存随即被吃满。
	// 0 表示不重试（保持旧行为）。
	StartRetryAttempts int

	// AbnormalCloseRetries 是 ws 1006（abnormal closure）专用的重连预算：
	// 已建立的可恢复会话在传输层异常断开时，按 AbnormalCloseDelays 退避重连，
	// 而不是像其它失败那样直接走 MaxAttempts/FirstAttempts 的通用预算。
	//
	// 只对 1006 这类异常断开生效，不对正常关闭（正常 close 帧、TypeExit 帧）
	// 生效；且只在 Resume 且非 legacy 时生效——没有恢复点时重拨会新建会话、
	// 重发 prompt，等同于把工具调用再执行一遍，所以宁可直接放弃。
	//
	// 0 表示关闭（默认：shim 等调用方保持原有通用预算行为）。
	// 预算在每次成功接回（attached）后清零，长会话不会因零星抖动被判死。
	AbnormalCloseRetries int
	// AbnormalCloseDelays 是每次异常断开重连前的等待时长，按 attempt 顺序取，
	// 超出表长时取最后一项。默认 5s/15s/30s：三者合计 50s，小于执行端默认的
	// 90s detach grace，重连时服务端会话一般还在，可原样接回。
	AbnormalCloseDelays []time.Duration

	// PingEvery 是保活间隔；3 倍间隔内收不到任何帧即判定链路失联。
	PingEvery time.Duration
	// MaxSilence 是数据面无进展上限（stdout/stderr/meta/snapshot）。即使
	// 应用层心跳持续有应答，超过此上限也主动断开并走既有重连/resume。
	// 默认 20m；BRIDGE_ACP_MAX_SILENCE 可覆盖（如 300ms），0 表示关闭。
	MaxSilence time.Duration
	// OnHeartbeat 在每个保活心跳节拍调用（与 ping/应用层心跳同一 ticker）；
	// 可为 nil。acp-remote 用它按同一节拍滑动续期派发能力：续期与心跳同
	// 节拍，且由调用方保证单飞与失败退避（不另起 watcher）。回调在保活
	// 协程里同步执行，实现必须立即返回，不能阻塞心跳。
	OnHeartbeat func()
	// Retain limits sent stdin history for peers without live stdin ACKs.
	// With ACKs, Input's capacity bounds upstream reads and the ACK sets its base.
	Retain int
}

func (c Config) withDefaults() Config {
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 20
	}
	if c.MaxTotalWait <= 0 {
		c.MaxTotalWait = 5 * time.Minute
	}
	if c.BaseDelay <= 0 {
		c.BaseDelay = 500 * time.Millisecond
	}
	if c.MaxDelay <= 0 {
		c.MaxDelay = 15 * time.Second
	}
	if c.FirstAttempts <= 0 {
		c.FirstAttempts = 2
	}
	if c.PingEvery <= 0 {
		c.PingEvery = 25 * time.Second
	}
	if c.MaxSilence == 0 {
		c.MaxSilence = defaultACPMaxSilence
	}
	if v := os.Getenv("BRIDGE_ACP_MAX_SILENCE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			c.MaxSilence = d
		}
	}
	if len(c.AbnormalCloseDelays) == 0 {
		c.AbnormalCloseDelays = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}
	}
	if c.Retain <= 0 {
		c.Retain = 4 << 20
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	if c.Event == nil {
		c.Event = func(string, string, bool) {}
	}
	if c.Stdout == nil {
		c.Stdout = io.Discard
	}
	if c.Stderr == nil {
		c.Stderr = io.Discard
	}
	return c
}

// Result 是一次会话的收敛结果。
type Result struct {
	// Code 是远端进程的退出码；未能拿到时为 255。
	Code int
	// Exited 表示收到了远端的 exit 帧（Code 可信）。
	Exited bool
	// NeverConnected 表示从头到尾没能建立会话：调用方应换下一个后端。
	NeverConnected bool
	// Fallback 表示改在本地从头执行是安全的：远端没有产生过任何输出，
	// 且输入从第 0 字节起仍完整保留。
	Fallback bool
	// Reason 说明未正常退出的原因。
	Reason string
	// ErrorCode 是 Reason 的稳定机器可读分类，供 codeg/UI 与日志聚合。
	// 例如 adapter_start_failed / resume_expired / backend_busy / queue_timeout。
	ErrorCode string
	// StderrTail 是执行端转发的 stderr 尾部（已脱敏、限长）。退出/Initialize
	// 失败时由调用方写进 tasks.jsonl，避免第三方 adapter 只往 stderr 报错时
	// 控制面完全看不到原因。
	StderrTail string
	// RemotePID 是执行端 Meta 帧里的进程 PID（拿不到时为 0）。
	RemotePID int
	// Migratable 表示这次失败属于“执行端/租约级传输死亡”：会话已经建立
	// 过（确认远端进程存在），没有收到 exit 帧，死因是传输异常（1006、
	// RST、读超时）或同租约 resume 已被执行端判死（resume_expired）。
	//
	// 租约整个消失时，真正看到的第一条错误是 1006/RST，之后重拨只会得到
	// 拨号错误（connection refused / dial timeout）。这种情况下也判可迁移：
	// 记在 pump.transportDeath 里的第一次传输死亡就足以说明是租约死了，
	// 不能因为最后一条错误长得像“连不上”就把整条会话当成不可迁移。
	//
	// 这类失败可以跨租约迁移续跑：把会话文件推到健康租约后用 session/load
	// 恢复。agent 正常退出（Exited）、协议错误、准入拒绝都不属于此类。
	Migratable bool
}

// ClassifyError 把执行端/传输层的 reason 映射成稳定错误码。
//
// 保持“宁可归到 remote_error，也不丢原始 reason”：UI 可以只显示 error code，
// 日志里仍保留完整 reason 供排障。
func ClassifyError(reason string, neverConnected bool) string {
	r := strings.ToLower(reason)
	switch {
	case strings.Contains(r, proto.CredSpawnRejected+":"), strings.Contains(r, "start_failed: cred spawn rejected:"):
		return proto.CredSpawnRejected
	case strings.Contains(r, "start_failed"):
		return "adapter_start_failed"
	case strings.Contains(r, "unknown_session"), strings.Contains(r, "bad_resume_token"):
		return "resume_expired"
	case strings.Contains(r, "duplicate_session"):
		return "duplicate_session"
	case strings.Contains(r, "already_exited"):
		return "already_exited"
	case strings.Contains(r, "takeover"):
		// 迁移接管失败：新租约上建不起会话（会话文件没到位/adapter 拒绝）。
		// 调用方按“这条租约不行”处理，换下一条租约继续迁移。
		return "migration_takeover_failed"
	case strings.Contains(r, "replay_gap"):
		return "replay_gap"
	case strings.Contains(r, "abnormal closure"), strings.Contains(r, "abnormal close"), strings.Contains(r, "close 1006"):
		// ws 1006 异常断开：传输层闪断，不是 agent 报错也不是后端拒绝。
		// 单独成码，供 tasks.jsonl 聚合与后续“冷却按错误类型区分”使用。
		// 必须排在 429/503 之前：异常断开的 reason 会带上底层 TCP 错误，
		// 其中的端口号可能恰好含 429/503，不能把传输闪断降级成后端限流。
		return "transport_abnormal_close"
	case strings.Contains(r, "queued"), strings.Contains(r, "queue_timeout"):
		return "queue_timeout"
	case strings.Contains(r, "busy"), hasStandaloneCode(r, "429"):
		return "backend_busy"
	case hasStandaloneCode(r, "503"), strings.Contains(r, "service unavailable"):
		return "backend_unavailable"
	case strings.Contains(r, "cancelled"), strings.Contains(r, "context canceled"):
		return "cancelled"
	case neverConnected:
		return "connect_failed"
	}
	return "remote_error"
}

// ClassifyErrorWithStderr 在 reason 之外结合子进程 stderr 做分类：
// 模型 503 / PATH 环境问题常常只出现在 stderr，reason 本身只有 exit code。
func ClassifyErrorWithStderr(reason string, neverConnected bool, stderr string) string {
	base := ClassifyError(reason, neverConnected)
	switch base {
	case "adapter_start_failed", proto.CredSpawnRejected, "resume_expired",
		"duplicate_session", "already_exited", "migration_takeover_failed",
		"replay_gap", "transport_abnormal_close", "queue_timeout",
		"backend_busy", "cancelled":
		// These are explicit protocol/executor classes already decided by the
		// reason; keep them stable (missing adapter executable stays
		// adapter_start_failed, not path_env).
		return base
	}
	if c := tasklog.ClassifyStderr(reason); c != "" {
		return c
	}
	if c := tasklog.ClassifyStderr(stderr); c != "" {
		return c
	}
	return base
}

// ClassifyExitError 给收到 exit 帧但非 0 的会话一个稳定 error_code。
// detail 可传 stderr 尾部、reason 或错误文本；识别不出具体类别时回退
// adapter_exited，绝不返回空串。
func ClassifyExitError(code int, detail string) string {
	if code == 0 {
		return ""
	}
	if code == 137 {
		return "memory_overflow"
	}
	if c := tasklog.ClassifyStderr(detail); c != "" {
		return c
	}
	if c := ClassifyError(detail, false); c != "remote_error" {
		return c
	}
	return "adapter_exited"
}

// hasStandaloneCode 判断 code 是否作为独立数字出现在 s 中。
//
// 不能直接用 strings.Contains：TCP 端口/序号里也可能包含 "429"/"503"
// （例如 127.0.0.1:35036、127.0.0.1:42998），否则链路一抖、reason 里带上
// 随机端口，就会被误判成 backend_unavailable/backend_busy。
func hasStandaloneCode(s, code string) bool {
	for from := 0; from+len(code) <= len(s); {
		i := strings.Index(s[from:], code)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(code)
		leftOK := i == 0 || s[i-1] < '0' || s[i-1] > '9'
		rightOK := end == len(s) || s[end] < '0' || s[end] > '9'
		if leftOK && rightOK {
			return true
		}
		from = i + 1
	}
	return false
}

// IsAbnormalClose 判断一次传输失败是否属于 ws 1006（abnormal closure）类异常断开。
//
// 1006 表示 TCP/WebSocket 在没有正常 close 帧的情况下断了：relay 重启、
// 隧道被顶替、Colab runtime 抖动、控制面到后端的网络闪断都会长这样。
// 这类断开只断传输层：执行端进程一般还活着（grace 内），重拨 + resume 令牌
// 就能接回，不会重复提交已发出的 prompt，所以值得用专用预算重试。
//
// gorilla 在对端无 close 帧就断开时返回 Code=1006 的 *CloseError；
// TCP RST（connection reset by peer）与半截帧（unexpected EOF）是同一类
// 现象在更底层的表现，也算进来。正常 close（1000/1001）、读超时、
// 上下文取消都不属于此类。
func IsAbnormalClose(err error) bool {
	if err == nil {
		return false
	}
	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		return ce.Code == websocket.CloseAbnormalClosure
	}
	s := strings.ToLower(err.Error())
	for _, mark := range []string{
		"close 1006", "abnormal closure", "abnormal close",
		"connection reset by peer", "unexpected eof", "broken pipe",
		// 本地 ws.Close() 只发生在写路径传输失败或 ctx 取消时（见 noteWriteErr）；
		// ctx 取消会在 Run 里先被拦截，所以走到重连判定时它只可能是前者。
		"use of closed network connection",
	} {
		if strings.Contains(s, mark) {
			return true
		}
	}
	return false
}

// TakeoverIO 是接管期间对执行端会话的同步读写通道。
type TakeoverIO interface {
	// WriteLine 把一行 ACP 报文写进远端 stdin（自动补 \n）。
	WriteLine(p []byte) error
	// ReadLine 读一行远端 stdout；超过 timeout 没有数据时返回错误。
	// 迁移接管期间读到的帧不会转发给上游。
	ReadLine(timeout time.Duration) ([]byte, error)
}

// TakeoverFunc 见 Config.Takeover。
type TakeoverFunc func(io TakeoverIO) error

// IsTransportDeath 判断一次会话失败是否属于“执行端/租约级传输死亡”。
//
// 与 IsAbnormalClose 的区别：resume_expired（执行端已经不认识这个会话了，
// grace 过期或 runtime 被回收）也属于可迁移类；但它不是 1006，不参与
// 同租约重拨预算。协议错误（stdin 偏移越界、adapter 拒绝）不在其中。
func IsTransportDeath(reason string) bool {
	r := strings.ToLower(reason)
	for _, mark := range []string{
		"resume_expired",
		"unknown_session",
		"bad_resume_token",
		"abnormal closure",
		"abnormal close",
		"close 1006",
		"connection reset by peer",
		"unexpected eof",
		"broken pipe",
		"ws read:",
		"ws write:",
		"use of closed network connection",
		"i/o timeout",
	} {
		if strings.Contains(r, mark) {
			return true
		}
	}
	return false
}

const (
	ackEveryBytes        = 16 << 10
	ackEvery             = 250 * time.Millisecond
	writeWait            = 30 * time.Second
	helloWait            = 30 * time.Second
	defaultACPMaxSilence = 20 * time.Minute
)

type outcomeKind int

const (
	outExit   outcomeKind = iota // 收到 exit 帧
	outRetry                     // 链路断了，值得重连
	outFatal                     // 重连也没用
	outReload                    // stdin 偏移无法续传，调用方需要 session/load
)

type outcome struct {
	kind     outcomeKind
	code     int
	err      error
	attached bool // 本次连接完成过握手（重连预算清零）
}

type pump struct {
	cfg   Config
	id    string
	token string

	established bool // 至少完成过一次握手：远端进程存在（过）
	// establishedBefore 是本次拨号之前是否已建立过会话：Takeover 只在
	// 迁移后的首条连接上执行一次（重连时会话已经接管过了）。
	establishedBefore bool
	exited            bool // 收到过 exit 帧（正常退出，不可迁移）
	legacy            bool // 对端按旧式帧序列应答：没有握手、不能重连
	hasOutput         bool
	remotePID         int
	seen              atomic.Uint64 // 已交付下游的最大输出序号
	sentOff           uint64        // 已写进连接的 stdin 字节数（对端不报偏移时用）
	takeoverBytes     uint64        // 接管请求只计入执行端的 stdin 偏移
	stdinAck          bool          // 当前附件支持实时 stdin 确认
	stdinWriteEnd     atomic.Uint64 // 当前附件已开始写出的本地偏移上界

	// transportDeath 记下本次会话第一次「传输层死亡」的原因（1006/RST/读超时/
	// 写失败……）。租约整体消失后，重拨只会得到拨号错误，最后一条错误里已经
	// 看不到真正的死因；没有这个记录，一次租约级死亡会在重拨预算耗尽时被
	// 误判成“不可迁移”，迁移通道就永远走不到（见 Result.Migratable）。
	transportDeath string

	lastFrameUnixNano atomic.Int64 // 最近一次收到对端帧（握手/业务帧）的 UnixNano；0=从未收到
	lastDataUnixNano  atomic.Int64 // 最近一次数据面进展（stdout/stderr/meta/snapshot）的 UnixNano
	abnFails          int          // 当前异常断开恢复期内的连续失败次数
	abnormalRecovery  bool         // 正在 1006 恢复期内：后续失败也计入同一预算
	abnormalErr       error        // 本恢复期第一次异常断开的原始错误（耗尽时写入结果）

	wmu      sync.Mutex // 保护 writeErr
	writeErr error      // 某条写路径先看到的传输失败（见 noteWriteErr）

	// termDisp 是终端工具调用显示归一化器（见 termdisplay.go）：随 pump
	// 生命周期存活、跨重连保留累积状态；重连重放已被 seq 去重挡住，
	// 不会重复累积。仅 readLoop/Run 收尾的同一 goroutine 访问。
	termDisp *termDisplay
	// lastCapMetrics 避免收尾多次 flush 时重复写同一行指标日志。
	lastCapMetrics string

	// stderrTail 捕获远端转发的 stderr 尾部，用于退出故障分类与 tasks.jsonl。
	stderrTail *tasklog.TailBuffer
}

func (p *pump) captureStderr(data []byte) {
	if p.stderrTail == nil {
		p.stderrTail = tasklog.NewTail(4096)
	}
	_, _ = p.stderrTail.Write(data)
}

func (p *pump) stderrTailString() string {
	if p.stderrTail == nil {
		return ""
	}
	return tasklog.TailText(tasklog.RedactSecrets(p.stderrTail.String()), 4096)
}

// termDisplayTransformer 取（懒建）本 pump 的显示归一化器。
func (p *pump) termDisplayTransformer() *termDisplay {
	if p.termDisp == nil {
		cfg := resultCapConfigFromEnv()
		if p.id != "" {
			// 原文落盘按会话隔离：临时目录回退到 /tmp 时也不会互相踩。
			cfg.SpoolDir = filepath.Join(cfg.SpoolDir, safeSpoolName(p.id))
		}
		policy := DefaultTermDisplayPolicy()
		if p.cfg.TermDisplay != nil {
			policy = *p.cfg.TermDisplay
		}
		p.termDisp = newTermDisplayWithPolicyAndConfig(cfg, policy)
	}
	return p.termDisp
}

// flushTermDisplay 冲刷归一化器里未拼完的半行到 Stdout（原样），
// 供会话收尾时绝不丢行；半行已写出则计入 hasOutput。
func (p *pump) flushTermDisplay() {
	if p.termDisp == nil {
		return
	}
	if b := p.termDisp.flush(); len(b) > 0 {
		if p.cfg.Stdout != nil {
			_, _ = p.cfg.Stdout.Write(b)
		}
		p.hasOutput = true
	}
	if line := p.termDisp.toolCapMetricsLine(); line != "" && line != p.lastCapMetrics {
		p.lastCapMetrics = line
		if p.cfg.Logf != nil {
			p.cfg.Logf("%s", line)
		}
	}
}

// noteWriteErr 记下某条写路径（stdin/心跳/ping）先看到的传输失败。
//
// 为什么需要它：写失败后发送方会立刻 ws.Close()，读循环随后读到的就不再是
// 真正的死因（1006/RST），而是 "use of closed network connection"。
// 不记下来，重连判定就会把一次真正的 1006 误判成“本地关掉的连接”而不重试——
// 2026-11-25 全量 -race 回测里正是这个竞态让断线后回显测试超时：
// stdin 写 "after-cut" 先撞上 RST，读循环只剩本地关闭错误。
// 只记第一次失败；"use of closed network connection" 本身不是死因，不覆盖。
func (p *pump) noteWriteErr(err error) {
	if err == nil || strings.Contains(strings.ToLower(err.Error()), "use of closed network connection") {
		return
	}
	p.wmu.Lock()
	if p.writeErr == nil {
		p.writeErr = err
	}
	p.wmu.Unlock()
}

// takeWriteErr 取出已记录的写失败（读循环构造 outcome 时优先用它）。
func (p *pump) takeWriteErr() error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	return p.writeErr
}

// resetWriteErr 在每条新连接开始时清空写失败记录：上一条连接的死因
// 不能污染下一条连接的读错误判定。
func (p *pump) resetWriteErr() {
	p.wmu.Lock()
	p.writeErr = nil
	p.wmu.Unlock()
}

// noteFrame 记下“刚收到对端一帧”的时间，供断开日志定位“死前最后一次活动”。
func (p *pump) noteFrame() {
	p.lastFrameUnixNano.Store(time.Now().UnixNano())
}

func (p *pump) noteData() {
	p.lastDataUnixNano.Store(time.Now().UnixNano())
}

// lastFrameAgo 返回距最后一次收到帧的时间；从未收到过帧时为 "n/a"。
func (p *pump) lastFrameAgo() string {
	if v := p.lastFrameUnixNano.Load(); v != 0 {
		return time.Since(time.Unix(0, v)).Round(time.Millisecond).String()
	}
	return "n/a"
}

// logPrefix 是断开/重连日志的定位前缀：后端（调用方提供时）+ 远端会话 id。
// 远端会话 id 与服务端 "session detached ... id=" 是同一个值，两边能对上。
func (p *pump) logPrefix() string {
	if p.cfg.Backend != "" {
		return "backend=" + p.cfg.Backend + " id=" + p.id
	}
	return "id=" + p.id
}

// abnormalDelay 取第 n（1 起）次异常断开重连前的等待时长，超出表长取最后一项。
func (c Config) abnormalDelay(n int) time.Duration {
	delays := c.AbnormalCloseDelays
	if len(delays) == 0 {
		return 5 * time.Second
	}
	if n <= 1 {
		return delays[0]
	}
	if n > len(delays) {
		return delays[len(delays)-1]
	}
	return delays[n-1]
}

func (p *pump) noteRemoteMeta(data []byte) {
	var meta proto.Meta
	if json.Unmarshal(data, &meta) != nil || meta.PID <= 0 || p.remotePID != 0 {
		return
	}
	p.remotePID = meta.PID
	if p.cfg.OnMeta != nil {
		p.cfg.OnMeta(meta.PID)
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// Run 转发一次会话直到远端进程退出、判定不可恢复或 ctx 取消。
//
// ctx 取消表示调用方要走了（shim 收到终止信号）：会通知执行端立即回收会话，
// 而不是让远端进程空等一个 detach 宽限期。
func Run(ctx context.Context, cfg Config) Result {
	p := &pump{cfg: cfg.withDefaults(), id: randHex(8), token: randHex(16), stderrTail: tasklog.NewTail(4096)}
	cfg = p.cfg
	if rf := cfg.ResumeFrom; rf != nil && rf.SessionID != "" && rf.ResumeToken != "" {
		// 跨进程唤醒：从持久状态恢复身份，首帧即按 attach 走。
		// 必须同时有 id 与 token：只有 id 会被服务端当成 create/duplicate。
		p.id, p.token = rf.SessionID, rf.ResumeToken
		p.established = true
		cfg.Logf("SESSION-RESUME-FROM id=%s last_seen=%d（持久凭据）", p.id, rf.LastSeen)
	}
	bo := session.NewBackoff(cfg.BaseDelay, cfg.MaxDelay, 2, time.Now().UnixNano())
	fails, waited := 0, time.Duration(0)
	startFails := 0 // 暂时性启动失败的独立预算（见 Config.StartRetryAttempts）

	for {
		if ctx.Err() != nil {
			return p.resultTerminal("cancelled")
		}
		var out outcome
		p.establishedBefore = p.established
		dial := cfg.Dial
		if cfg.DialFresh != nil && !(cfg.Resume && p.established) {
			dial = cfg.DialFresh
		}
		conn, err := dial(ctx)
		if err != nil {
			// 拨号失败本身不记死因：只有在会话建立过、并且之前已经看到过
			// 传输层死亡（transportDeath）时，它才说明“租约没了”。
			out = outcome{kind: outRetry, err: fmt.Errorf("dial: %w", err)}
		} else {
			out = p.serve(ctx, conn)
			if out.kind == outRetry && out.err != nil && IsTransportDeath(out.err.Error()) && p.transportDeath == "" {
				p.transportDeath = out.err.Error()
			}
		}

		switch out.kind {
		case outExit:
			return p.exitResult(out.code)
		case outReload:
			p.flushTermDisplay()
			cfg.Logf("SESSION-RELOAD %v", out.err)
			cfg.Event(sessionlog.KindDisconnect, out.err.Error(), true)
			return Result{Code: 255, Reason: out.err.Error(), ErrorCode: "stdin_offset_gap", Migratable: true, RemotePID: p.remotePID}
		case outFatal:
			cfg.Logf("SESSION-LOST %v", out.err)
			cfg.Event(sessionlog.KindDisconnect, out.err.Error(), true)
			// 对端明确拒绝（resume 过期之外）/接管失败/协议错误：这次的判决就是
			// 最终原因，不看历史死因，避免把“先 1006 再被拒”误判成可迁移。
			return p.resultTerminal(out.err.Error())
		}
		if ctx.Err() != nil {
			return p.resultTerminal("cancelled")
		}
		cfg.Logf("SESSION-DISCONNECT %s established=%v last_frame_ago=%s err=%v",
			p.logPrefix(), p.established, p.lastFrameAgo(), out.err)
		cfg.Event(sessionlog.KindDisconnect, out.err.Error(), !p.established)

		if out.attached {
			fails, waited, startFails = 0, 0, 0
			p.abnFails, p.abnormalRecovery, p.abnormalErr = 0, false, nil
			bo.Reset()
		}
		// ws 1006 异常断开的专用恢复（见 Config.AbnormalCloseRetries）。
		//
		// 只重连传输层：重拨时握手带 resume 令牌，服务端从 last_seen 重放输出、
		// 从 StdinOff 续发 stdin，已发出的 prompt 不会重提交，工具调用不会
		// 重执行——“断点续跑”，不是“从头重跑”。2026-11-25 Wave 3/4 的
		// 4 会话同秒全死、3 会话 3ms 内全死都是这类断开：relay/隧道一抖，
		// 共享传输上的全部会话同时 1006，没有重连就只能人工重派。
		//
		// 恢复期内（relay 重启时重拨也可能被拒）后续失败同样计入本预算，
		// 直到一次成功接回（attached）清零。预算用尽后不直接返回，而是把
		// 原始异常原因包进 out.err 再走通用路径：MaxAttempts=1 的调用方
		// （acp-remote）会就此放弃并以 transport_abnormal_close 上报，
		// 通用预算更大的调用方（shim）则继续按原有预算重试。
		if cfg.Resume && !p.legacy && p.established && cfg.AbnormalCloseRetries > 0 {
			var te transientError
			if !errors.As(out.err, &te) && (IsAbnormalClose(out.err) || p.abnormalRecovery) {
				if p.abnFails < cfg.AbnormalCloseRetries {
					p.abnFails++
					p.abnormalRecovery = true
					if p.abnormalErr == nil {
						p.abnormalErr = out.err
					}
					d := cfg.abnormalDelay(p.abnFails)
					cfg.Logf("SESSION-ABNORMAL-CLOSE %s attempt=%d/%d backoff=%s last_frame_ago=%s err=%v",
						p.logPrefix(), p.abnFails, cfg.AbnormalCloseRetries, d, p.lastFrameAgo(), out.err)
					cfg.Event(sessionlog.KindRetry, "abnormal close: "+out.err.Error(), false)
					t := time.NewTimer(d)
					select {
					case <-ctx.Done():
						t.Stop()
						return p.resultTerminal("cancelled")
					case <-t.C:
					}
					continue
				}
				cfg.Logf("SESSION-ABNORMAL-CLOSE-GIVEUP %s attempts=%d last_frame_ago=%s err=%v",
					p.logPrefix(), p.abnFails, p.lastFrameAgo(), p.abnormalErr)
				out.err = fmt.Errorf("abnormal close (1006) after %d retries: %w", p.abnFails, p.abnormalErr)
				p.abnormalRecovery = false
			}
		}
		// 暂时性的启动失败（见 Config.StartRetryAttempts）走独立预算：
		// 不占用 FirstAttempts，也不因为它就把会话判死。
		if te := (transientError{}); errors.As(out.err, &te) && cfg.StartRetryAttempts > 0 {
			startFails++
			if startFails <= cfg.StartRetryAttempts && waited < cfg.MaxTotalWait {
				d := bo.Next()
				waited += d
				cfg.Logf("SESSION-START-RETRY attempt=%d/%d backoff=%s err=%v",
					startFails, cfg.StartRetryAttempts, d, out.err)
				cfg.Event(sessionlog.KindRetry, "start retry: "+out.err.Error(), false)
				t := time.NewTimer(d)
				select {
				case <-ctx.Done():
					t.Stop()
					return p.resultTerminal("cancelled")
				case <-t.C:
				}
				continue
			}
			cfg.Logf("SESSION-START-RETRY 预算用尽（%d 次）：按失败处理", startFails)
		}
		fails++
		limit := cfg.MaxAttempts
		if !p.established {
			limit = cfg.FirstAttempts
		}
		// 旧式会话没有恢复点：连接就是会话，断了就是没了。
		if !cfg.Resume || p.legacy || fails >= limit || waited >= cfg.MaxTotalWait {
			cfg.Logf("SESSION-GIVEUP fails=%d waited=%s established=%v", fails, waited, p.established)
			return p.result(out.err.Error())
		}
		d := bo.Next()
		waited += d
		cfg.Logf("SESSION-RETRY attempt=%d backoff=%s", fails, d)
		cfg.Event(sessionlog.KindRetry, "backoff "+d.String(), false)
		t := time.NewTimer(d)
		select {
		case <-ctx.Done():
			t.Stop()
			return p.resultTerminal("cancelled")
		case <-t.C:
		}
	}
}

// result 汇总一次“重拨预算耗尽”的失败：会话建立过、没收到 exit 帧、之前
// 看到过传输层死亡（哪怕最后一条错误是拨号失败）都算可迁移。
func (p *pump) result(reason string) Result { return p.resultWith(reason, false) }

// resultTerminal 汇总一次“判决已定”的失败（取消、对端拒绝、接管失败）：
// 只看本次原因，不把早先的传输抖动当成可迁移的依据。
func (p *pump) resultTerminal(reason string) Result { return p.resultWith(reason, true) }

func (p *pump) exitResult(code int) Result {
	tail := p.stderrTailString()
	res := Result{Code: code, Exited: true, RemotePID: p.remotePID, StderrTail: tail}
	if code != 0 {
		res.Reason = fmt.Sprintf("adapter exited with code %d", code)
		res.ErrorCode = ClassifyExitError(code, tail)
	}
	return res
}

func (p *pump) resultWith(reason string, terminal bool) Result {
	// 收尾冲刷未拼完的显示归一化半行，绝不丢行（重连重试期不走这里）。
	p.flushTermDisplay()
	res := Result{
		Code:           255,
		NeverConnected: !p.established,
		// 旧式会话中途断开不回落：远端可能已经执行了一部分，本地重跑会重复副作用。
		// 可恢复会话在"从未输出"时回落，与旧实现一致。
		Fallback: !p.hasOutput && p.cfg.Input.Base() == 0 && (!p.established || !p.legacy),
		Reason:   reason,
	}
	res.StderrTail = p.stderrTailString()
	res.ErrorCode = ClassifyErrorWithStderr(reason, res.NeverConnected, res.StderrTail)
	res.RemotePID = p.remotePID
	// 只有“会话建立过 + 没有 exit 帧 + 传输类死因”才可迁移：agent 正常
	// 退出、协议错误、从未连上都保持原有处置（换后端/本地回落/致命）。
	//
	// 预算耗尽时还要看历史死因：租约整体消失后重拨只会得到 connection
	// refused / dial timeout，最后一条错误已经不是死因本身，但它前面的
	// 1006/RST 已经足以认定这是租约级死亡。
	res.Migratable = p.established && !p.exited &&
		(IsTransportDeath(reason) || (!terminal && p.transportDeath != ""))
	return res
}

// conn 包一层写锁：gorilla 不允许并发 WriteMessage，而这里有 stdin、ack、控制帧三个写入方。
type conn struct {
	ws  *websocket.Conn
	wmu sync.Mutex
}

func (c *conn) write(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(writeWait))
	return c.ws.WriteMessage(websocket.BinaryMessage, b)
}

// serve 在一条连接上完成握手并转发，直到它结束。
func (p *pump) serve(ctx context.Context, ws *websocket.Conn) (out outcome) {
	cfg := p.cfg
	p.resetWriteErr()
	c := &conn{ws: ws}
	ws.SetReadLimit(proto.MaxFrame + 1024)

	done := make(chan struct{})
	var bg sync.WaitGroup
	defer func() {
		close(done)
		ws.Close()
		bg.Wait() // 后台协程全部退出后才返回：下一条连接开始时没有上一条的残留写入方
	}()

	seqMode, ackMode, stdinOff, out, ok := p.serveHandshake(ctx, c)
	if !ok {
		return out
	}
	out.attached = true

	// 链路探活。
	//
	// 可恢复会话（seqMode）必须用**应用层心跳**判断数据路径是否活着：
	// WS 的 ping/pong 由 gorilla 的读循环直接应答，完全不经过执行端的
	// 输出 sink。旧执行端在写失败或旧附件 detach 后会出现「读循环还在、
	// sink 已死」的状态——此时 pong 照常返回，但业务数据永远不再下发。
	// 只用 pong 续命会让 shim 永远发现不了，用户看到的就是静默断流。
	//
	// TypeHeartbeat 的应答走执行端的真实输出路径（sink / writeLoop），
	// 收不到就说明数据面死了：读 deadline 到期 -> 重连 -> 重新 attach。
	// 旧式直通会话没有恢复点，且旧执行端不一定回应心跳，保持原行为。
	appHeartbeat := seqMode
	alive := setupHeartbeat(ws, appHeartbeat, cfg.PingEvery)
	// 跨租约迁移：在新执行端上重建 ACP 会话（initialize + session/load）。
	// 只在迁移后的第一条连接上做一次；接管期间读到的帧由调用方消费
	//（session/load 会回放历史消息，转发会让 codeg 看到重复内容）。
	if cfg.Takeover != nil && !p.establishedBefore {
		if err := p.runTakeover(c, ws, seqMode); err != nil {
			cfg.Logf("SESSION-TAKEOVER-FAILED %s err=%v", p.logPrefix(), err)
			cfg.Event(sessionlog.KindDisconnect, "takeover failed: "+err.Error(), true)
			return outcome{kind: outFatal, err: fmt.Errorf("takeover failed: %w", err)}
		}
		alive() // takeover reads use their own shorter deadlines
		cfg.Logf("SESSION-TAKEOVER-OK %s", p.logPrefix())
	}
	if cfg.OnReady != nil && !p.establishedBefore {
		cfg.OnReady()
	}
	p.noteData()
	if seqMode && cfg.MaxSilence > 0 {
		// 数据面进展上限：读 deadline 仍允许心跳帧续链路层超时，但绝不
		// 允许心跳把 deadline 推过 lastData + MaxSilence。超过即读超时，
		// readLoop 返回 outRetry，Run 走既有重连/resume/thaw。
		alive = func() {
			now := time.Now()
			d := now.Add(3 * cfg.PingEvery)
			if last := p.lastDataUnixNano.Load(); last != 0 {
				if md := time.Unix(0, last).Add(cfg.MaxSilence); md.Before(d) {
					d = md
				}
			}
			_ = ws.SetReadDeadline(d)
		}
		alive()
	}
	p.startStdinSender(&bg, done, c, ws, stdinOff)
	p.startKeepalive(&bg, done, ctx, c, ws, seqMode, appHeartbeat, ackMode)
	out = p.readLoop(c, ws, seqMode, ackMode, alive)
	out.attached = true
	return out
}

// serveHandshake 做握手并处理 legacy / resync / 已建立会话的恢复记账。
// ok=false 时调用方应直接返回 out（握手失败，连接未 attach）。
func (p *pump) serveHandshake(ctx context.Context, c *conn) (seqMode, ackMode bool, stdinOff uint64, out outcome, ok bool) {
	cfg := p.cfg
	stdinOff = p.sentOff
	var wel proto.Welcome
	welOK := false
	if cfg.Resume && !p.legacy {
		handshakeWel, legacy, err := p.handshake(c)
		wel, welOK = handshakeWel, err == nil
		if err != nil {
			var fe fatalError
			if errors.As(err, &fe) {
				return false, false, stdinOff, outcome{kind: outFatal, err: err}, false
			}
			return false, false, stdinOff, outcome{kind: outRetry, err: err}, false
		}
		if legacy {
			if cfg.DialFresh != nil && p.established {
				// An attach dial need not supply a launch command. Never
				// accept a new legacy process in place of the old session.
				return false, false, stdinOff, outcome{kind: outFatal, err: fatalError{"unknown_session: attach requires a resumable executor"}}, false
			}
			// 对端没走可恢复路径（未配置 grace，或是不认识 resume=1 的旧版本）。
			p.legacy = true
			cfg.Logf("SESSION-LEGACY server answered without handshake; resume disabled for this session")
		} else {
			seqMode = true
			ackMode = wel.Protocol >= 2
			p.stdinAck = ackMode && wel.StdinAck
			if ackMode && wel.Reason != "already_exited" {
				// 对端报了它收下的 stdin 偏移：从那里接着发，不丢不重。
				// 迁移后的新执行端从 0 开始编号，加上 Input 的基数才是
				// 控制面日志里的绝对偏移（见 Config.StdinBase）。
				var valid bool
				stdinOff, valid = p.inputOffset(wel.StdinOff)
				if !valid {
					return false, false, stdinOff, outcome{kind: outReload, err: fmt.Errorf("invalid remote stdin offset %d", wel.StdinOff)}, false
				}
				if cfg.ResumeFrom != nil && wel.Resumed {
					// 跨进程 attach：本进程的输入日志只有 codeg 这次重连发来的
					// initialize/session/load，而执行端已经收过旧进程的 stdin。
					// 把新字节平移到执行端的偏移之后接着发；否则新日志的
					// [0,end) 与 StdinOff=N 不重叠，会被判成 fatal 并丢掉会话。
					if cfg.Input.Base() != stdinOff {
						cfg.Input.RebaseTo(stdinOff)
						cfg.Logf("SESSION-RESUME-REBASE stdin_off=%d（新进程输入接在旧 stdin 之后）", stdinOff)
					}
				} else if stdinOff < cfg.Input.Base() || stdinOff > cfg.Input.End() {
					return false, false, stdinOff, outcome{kind: outReload, err: fmt.Errorf(
						"stdin offset %d outside retained range [%d,%d]", stdinOff, cfg.Input.Base(), cfg.Input.End())}, false
				}
				if p.stdinAck {
					cfg.Input.Release(stdinOff)
				}
			}
			if wel.Resync && wel.Reason != "already_exited" {
				// 输出环里已经没有我们的恢复点：中间有一段输出永久丢失。
				// 只能从对端现存最老的帧接着收；下游的协议流可能因此损坏。
				cfg.Logf("SESSION-RESYNC reason=%s head=%d last_seen=%d: output gap", wel.Reason, wel.Head, p.seen.Load())
				cfg.Event(sessionlog.KindDisconnect, "output gap: "+wel.Reason, true)
				p.seen.Store(0)
			}
			if p.established && wel.Reason != "already_exited" {
				cfg.Logf("SESSION-RESUMED id=%s last_seen=%d stdin_off=%d", p.id, p.seen.Load(), stdinOff)
				cfg.Event(sessionlog.KindResume, "", false)
				if cfg.OnResume != nil {
					cfg.OnResume()
				}
			}
		}
	}
	if cfg.OnWelcome != nil && welOK {
		// OnWelcome may reject the lease's dispatch capability (repo probe).
		// Abort before marking the session established or starting stdin, so
		// a transient failure can switch leases without leaking a half-bound
		// session or forwarding the prompt twice.
		cfg.OnWelcome(wel)
		if err := ctx.Err(); err != nil {
			return false, false, stdinOff, outcome{kind: outRetry, err: fmt.Errorf("dispatch repo probe retry")}, false
		}
	}
	if !p.established {
		p.established = true
		// 记下执行端的会话 id：`bridge session ps` 里看到的就是它，两边能对上。
		note := ""
		if seqMode {
			note = "remote=" + p.id
		}
		cfg.Event(sessionlog.KindConnect, note, false)
	}
	return seqMode, ackMode, stdinOff, outcome{}, true
}

// inputOffset translates an executor offset into the local input log.
func (p *pump) inputOffset(remote uint64) (uint64, bool) {
	if remote < p.takeoverBytes {
		return 0, false
	}
	off := remote - p.takeoverBytes + p.cfg.StdinBase
	return off, off >= p.cfg.StdinBase
}

// setupHeartbeat 装好读 deadline 与 ping/pong 处理，返回续命函数。
// 可恢复会话不用 pong 续命（见 serve 的注释），只靠应用层心跳。
func setupHeartbeat(ws *websocket.Conn, appHeartbeat bool, pingEvery time.Duration) (alive func()) {
	alive = func() { _ = ws.SetReadDeadline(time.Now().Add(3 * pingEvery)) }
	alive()
	ws.SetPongHandler(func(string) error {
		if !appHeartbeat {
			alive()
		}
		return nil
	})
	ws.SetPingHandler(func(data string) error {
		if !appHeartbeat {
			alive()
		}
		return ws.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(5*time.Second))
	})
	return alive
}

// startStdinSender 起 stdin -> 对端发送协程。每条连接一个，从约定的偏移
// 开始读输入日志。
func (p *pump) startStdinSender(bg *sync.WaitGroup, done chan struct{}, c *conn, ws *websocket.Conn, stdinOff uint64) {
	cfg := p.cfg
	bg.Add(1)
	go func() {
		defer bg.Done()
		off := stdinOff
		p.stdinWriteEnd.Store(off)
		for {
			data, eof, err := cfg.Input.Read(off, 32<<10, done)
			if err != nil {
				return
			}
			if eof {
				// 半关闭：告诉远端不会再有输入，让它自己收尾。重连后会再发一次，幂等。
				_ = c.write(proto.CtrlFrame(proto.Ctrl{EOF: true}))
				return
			}
			// The ACK can arrive before WriteMessage returns.
			p.stdinWriteEnd.Store(off + uint64(len(data)))
			if err := c.write(proto.New(proto.TypeStdin, data)); err != nil {
				p.noteWriteErr(err)
				ws.Close()
				return
			}
			off += uint64(len(data))
			p.sentOff = off
			if !p.stdinAck && off > uint64(cfg.Retain) {
				cfg.Input.Release(off - uint64(cfg.Retain))
			}
		}
	}()
}

// startKeepalive 起保活 ping 协程；可恢复会话顺带周期性确认输出。
func (p *pump) startKeepalive(bg *sync.WaitGroup, done chan struct{}, ctx context.Context, c *conn, ws *websocket.Conn, seqMode, appHeartbeat, ackMode bool) {
	cfg := p.cfg
	bg.Add(1)
	go func() {
		defer bg.Done()
		ping := time.NewTicker(cfg.PingEvery)
		defer ping.Stop()
		var ackC <-chan time.Time
		if ackMode {
			t := time.NewTicker(ackEvery)
			defer t.Stop()
			ackC = t.C
		}
		acked := p.seen.Load()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				// 调用方要走了：让执行端立刻回收，不必等宽限期。旧服务端不认识 close，
				// 随后的断开会按它自己的规则处理。
				if seqMode {
					_ = c.write(proto.CtrlFrame(proto.Ctrl{Close: true}))
				}
				ws.Close()
				return
			case <-ping.C:
				// WS 控制帧给中间设备/NAT 续命；应用层心跳用来验证
				// 执行端的输出路径（见 serve 上面的注释）。
				if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
					p.noteWriteErr(err)
					ws.Close()
					return
				}
				if appHeartbeat {
					if err := c.write(proto.HeartbeatFrame(proto.Heartbeat{TS: time.Now().UnixNano()})); err != nil {
						p.noteWriteErr(err)
						ws.Close()
						return
					}
				}
				// 同一节拍的滑动续期钩子（acp-remote 凭据 heartbeat）。
				// 放在心跳帧之后：链路都不通时不做无谓的 broker 调用。
				if cfg.OnHeartbeat != nil {
					cfg.OnHeartbeat()
				}
			case <-ackC:
				if s := p.seen.Load(); s > acked {
					if c.write(proto.AckFrame(s)) != nil {
						ws.Close()
						return
					}
					acked = s
				}
			}
		}
	}()
}

// readLoop 把对端帧转发到 stdout/stderr，直到收到 Exit 帧或读失败。
func (p *pump) readLoop(c *conn, ws *websocket.Conn, seqMode, ackMode bool, alive func()) (out outcome) {
	cfg := p.cfg
	var pending uint64
	hasSeq := false
	unacked := 0
	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			noProgress := false
			if seqMode && cfg.MaxSilence > 0 {
				if last := p.lastDataUnixNano.Load(); last != 0 && time.Since(time.Unix(0, last)) >= cfg.MaxSilence {
					noProgress = true
				}
			}
			if noProgress {
				last := time.Unix(0, p.lastDataUnixNano.Load())
				out.kind = outRetry
				out.err = fmt.Errorf("pump no-progress: no data for %s (max_silence=%s): ws read: %w",
					time.Since(last).Round(time.Millisecond), cfg.MaxSilence, err)
				cfg.Logf("pump no-progress %s no_data_for=%s max_silence=%s",
					p.logPrefix(), time.Since(last).Round(time.Millisecond), cfg.MaxSilence)
				return out
			}
			// 写路径可能先撞上真正的死因（RST/1006）并已记录：读循环这里
			// 读到的常常只是随后本地 Close 带来的附带错误，用写错误为准。
			if werr := p.takeWriteErr(); werr != nil {
				out.kind, out.err = outRetry, fmt.Errorf("ws write: %w", werr)
			} else {
				out.kind, out.err = outRetry, fmt.Errorf("ws read: %w", err)
			}
			return out
		}
		p.noteFrame()
		f, err := proto.Parse(data)
		if err != nil {
			alive()
			continue
		}
		switch f.Type {
		case proto.TypeStdout, proto.TypeStderr, proto.TypeMeta, proto.TypeSnapshot:
			// 只有数据面进展才刷新无进展上限；心跳应答只续链路层 deadline。
			p.noteData()
		}
		alive()
		switch f.Type {
		case proto.TypeSeq:
			if s, ok := proto.ParseSeq(f.Data); ok {
				pending, hasSeq = s, true
			}
		case proto.TypeStdout, proto.TypeStderr:
			if seqMode && hasSeq {
				hasSeq = false
				if pending <= p.seen.Load() {
					continue // 重放的帧，已经输出过
				}
				p.seen.Store(pending)
				if p.cfg.OnHead != nil {
					p.cfg.OnHead(pending)
				}
			}
			w := cfg.Stdout
			if f.Type == proto.TypeStderr {
				p.captureStderr(f.Data)
				w = cfg.Stderr
				_, _ = w.Write(f.Data)
			} else {
				// seq 去重之后、写出之前做终端显示归一化（见 termdisplay.go）：
				// 跨 WS 帧拼行，只处理 session/update 的 tool_call(-update)，
				// 其余字节原样透传。hasOutput/ack 记账仍按原始帧长度。
				if out := p.termDisplayTransformer().feed(f.Data); len(out) > 0 {
					_, _ = w.Write(out)
				}
			}
			p.hasOutput = true
			if ackMode {
				if unacked += len(f.Data); unacked >= ackEveryBytes {
					unacked = 0
					_ = c.write(proto.AckFrame(p.seen.Load()))
				}
			}
		case proto.TypeStdinAck:
			if ack, ok := proto.ParseSeq(f.Data); p.stdinAck && ok {
				if off, valid := p.inputOffset(ack); valid && off <= p.stdinWriteEnd.Load() {
					cfg.Input.Release(off)
				}
			}
		case proto.TypeMeta:
			cfg.Logf("REMOTE-META %s", f.Data)
			p.noteRemoteMeta(f.Data)
		case proto.TypeExit:
			code, ok := proto.ParseExit(f.Data)
			if !ok {
				code = 1
			}
			p.exited = true
			// 退出前冲刷未拼完的半行（原样），绝不丢行。
			p.flushTermDisplay()
			out.kind, out.code = outExit, code
			return out
		}
	}
}

// fatalError 标记重连也无济于事的失败。
type fatalError struct{ msg string }

func (e fatalError) Error() string { return e.msg }

// transientError 标记"对端拒绝，但过一会儿可能就好了"的失败。
//
// 与 fatalError 的区别只在重试策略：它不会走 fatalError 的立即放弃分支，
// 而是由 Run 用 Config.StartRetryAttempts 的独立预算重试。
type transientError struct{ msg string }

func (e transientError) Error() string { return e.msg }

// transientStartFailure 判断执行端的拒绝理由是否属于"暂时性启动失败"。
//
// 执行端现在把原因带在 `start_failed: <cause>` 里（见 internal/server/session.go），
// 于是这里能区分两类完全不同的东西：
//   - 可执行文件缺失、参数非法、cwd 不存在 → 重试无用，照旧立即放弃；
//   - 目录/文件属主不对（EACCES）、资源暂时不足（EAGAIN/ENOSPC/ETXTBSY）→
//     执行端侧修一下（例如属主自愈 cron）就能好，值得等几十秒。
//
// 2026-11-23：workspace 属主抖动 → chdir EACCES → 会话秒回落本地 → 本地内存吃满 →
// 调度 headroom=0 → 全站排队。把这一分钟等过去，整条链路就不会崩。
func transientStartFailure(reason string) bool {
	r := strings.ToLower(reason)
	if !strings.Contains(r, "start_failed") || ClassifyError(r, true) == proto.CredSpawnRejected {
		return false
	}
	for _, mark := range []string{
		"permission denied",
		"operation not permitted",
		"resource temporarily unavailable",
		"too many open files",
		"text file busy",
		"no space left",
		"device or resource busy",
	} {
		if strings.Contains(r, mark) {
			return true
		}
	}
	return false
}

// handshake 发 Hello 并等待应答。
//
// 返回 legacy=true 表示对端回的是旧式首帧（Meta）——它没有走可恢复路径。
func (p *pump) handshake(c *conn) (wel proto.Welcome, legacy bool, err error) {
	hello := proto.Hello{
		StdinAck:  true,
		SessionID: p.id, LastSeen: p.seen.Load(), Protocol: proto.ProtocolVersion,
	}
	if p.established {
		hello.ResumeToken = p.token
	} else {
		// "不存在就创建"。id 与 command_id 固定，Welcome 丢了重试仍是同一个会话。
		//
		// 首次建连**不发** ResumeToken：旧执行端（协议 1）在"新会话 + 非空令牌"
		// 时会把令牌与它自己生成的令牌比较，判定 bad_resume_token 并拒绝。
		// 旧 shim 的做法就是首帧不带令牌；这里保持一致，靠 command_id 实现幂等。
		hello.CommandID = "create-" + p.id
		if len(p.cfg.Env) > 0 {
			hello.Env = proto.EncodeHelloEnv(p.cfg.Env)
		}
	}
	if err := c.write(proto.HelloFrame(hello)); err != nil {
		return wel, false, fmt.Errorf("send hello: %w", err)
	}
	for {
		// 排队期间对端每隔一会儿发一帧 queued，每帧都重置等待时限。
		_ = c.ws.SetReadDeadline(time.Now().Add(helloWait))
		_, data, err := c.ws.ReadMessage()
		if err != nil {
			// 1013 Try Again Later 是执行端在排队超时/无排队能力时的明确拒绝：
			// 再重试也只是把同样的等待再走一遍，交给上层换后端或回落本地。
			var ce *websocket.CloseError
			if errors.As(err, &ce) && ce.Code == websocket.CloseTryAgainLater {
				return wel, false, fatalError{"server busy: " + ce.Text}
			}
			return wel, false, fmt.Errorf("wait welcome: %w", err)
		}
		p.noteFrame()
		f, err := proto.Parse(data)
		if err != nil {
			continue
		}
		switch f.Type {
		case proto.TypeMeta:
			p.cfg.Logf("REMOTE-META %s", f.Data)
			p.noteRemoteMeta(f.Data)
			return wel, true, nil
		case proto.TypeWelcome:
			wel, err = proto.ParseWelcome(f.Data)
			if err != nil {
				return wel, false, fmt.Errorf("bad welcome: %w", err)
			}
			if strings.HasPrefix(wel.Reason, "queued") {
				p.cfg.Logf("SESSION-QUEUED %s", wel.Reason)
				continue
			}
			if wel.Resync && wel.Reason != "replay_gap" && wel.Reason != "already_exited" {
				// unknown_session / bad_resume_token / duplicate_session：
				// 对端明确拒绝，再试多少次都一样。
				// already_exited 是旧执行端的正常终态：会话在断线宽限期内跑完了，
				// 它随后会补发 Exit 帧。当成致命错误会把最后几帧和退出码一起丢掉。
				//
				// start_failed 要分两类：执行端把原因带在 reason 里，属主/资源类的
				// 抖动过一会儿就好（transientError，交给 StartRetryAttempts），
				// 缺可执行文件、参数非法之类重试无用（fatalError）。
				if transientStartFailure(wel.Reason) {
					return wel, false, transientError{"server refused session (transient): " + wel.Reason}
				}
				return wel, false, fatalError{"server refused session: " + wel.Reason}
			}
			if wel.SessionID != "" {
				p.id = wel.SessionID
			}
			if wel.ResumeToken != "" {
				p.token = wel.ResumeToken
			}
			return wel, false, nil
		}
	}
}
