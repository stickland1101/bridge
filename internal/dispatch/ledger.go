// Package dispatch 是派发层幂等总账（A-v1，2026-11-27）：派发登记
// （dispatch ledger）+ 完成收据（receipt store）的落盘实现。
//
// 背景：传输层（sessionclient/pump + 执行端 session.go）早已实现
// CommandID 幂等、stdin 字节偏移续发、输出 seq 重放、1006 重连；
// 缺的是派发层身份——codeg 的 acp_connect + acp_prompt 每次都是新会话、
// 新 trace，两次派发撞上同一任务时没有任何一层能认出“这是同一份工作”
// （2026-11-27 13:53 双派撞车 719/707 就是这么发生的）。
//
// 本包补三张薄表（A 报告 §3）：
//   - dispatch ledger：~/.local/state/bridge/dispatches.jsonl，
//     append-only JSONL，flock 串行化，超 8MB 改名 .1 只保留一代；
//   - receipts：~/.local/state/bridge/receipts.jsonl，只索引 transcript，
//     不复制 transcript，按月归档、保留 90 天；
//   - unknown 判定：已接受命令中断后的状态标记 + agent 自查通知文本
//     （文本本身在 internal/sessionclient，见 UnknownNoticeText）。
//
// 五条不变量（A §3.1，写进代码注释与测试断言）：
//  1. 同一个 dispatch_id 在 ledger 里最多有一行 started 且未终结；
//     第二份 claim 必须返回已有的那一行（或其收据），绝不启动第二个 agent。
//  2. 完成收据一旦写入就不可变；重试复用收据时不重新执行、不重新写 transcript。
//  3. 已接受（accepted）的命令永不自动重发；只能由 agent 在收到 unknown
//     通知后自行决定核查或重试。
//  4. 未接受（not accepted）的命令可以安全重发——判定标准见
//     docs/dispatch-idempotency.md §3.6，不是凭感觉。
//  5. 传输层（pump/server）不认识 dispatch；dispatch 层不碰字节流。
//     两层之间只通过 trace 与 external_id 关联。
//
// 失败降级（fail-open）：ledger/receipts 写失败时调用方只观测、不拦截——
// 宁可双派，不可把全部派发卡死。本包的写操作返回 error，但 acp-remote
// 与派发脚本在写失败时都只记日志、继续派发。
package dispatch

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/procutil"
)

// 事件 kind（A §3.4）。
const (
	KindStarted   = "started"    // claim 成功
	KindDuplicate = "duplicate"  // 第二份 claim 被拒，detail 含已有的那一行 seq
	KindAccepted  = "accepted"   // Welcome 收到（或 claim 被接管）
	KindTurnRetry = "turn_retry" // B 层注入继续 prompt，attempt+1
	KindTurnEnd   = "turn_end"   // transcript 见 turn_end，stopReason 附后
	KindReceipt   = "receipt"    // 完成收据写入，receipt_id 附后
	KindUnknown   = "unknown"    // 已接受命令中断，detail 含 unknown 清单
	KindAbandoned = "abandoned"  // 人工放弃，detail 含原因
	// KindSettled 是队列/外部权威的终结记录（无 transcript 收据时用）：
	// 它只终结它之前那条 started，语义与 abandoned 同为“不再进行中”，
	// 但表示正常终结而不是放弃。
	KindSettled = "settled"
	// 统一 Ask（GUGU-ASK-SANDBOX）：所有“等人/等授权”的等待只写这一种
	// 记录。KindAsk 的 detail 是 AskRecord JSON；KindAskClosed 的 detail
	// 引用同一 ask_id，记录 resolved/withdrawn/expired 的结果。
	KindAsk       = "ask"        // 打开等待
	KindAskClosed = "ask_closed" // 等待终结（保留原行，不删记录）
)

// MaxBytes 是 ledger 单文件轮转阈值；超过就把当前文件改名为 .1
// （只保留一代），与 tasklog.MaxBytes 同款策略。
const MaxBytes = 8 << 20

// DefaultStateDir 返回 ~/.local/state/bridge（BRIDGE_STATE_DIR 可覆盖，
// 与 cmd/bridge 的 stateDir 口径一致）。
func DefaultStateDir() string {
	if d := os.Getenv("BRIDGE_STATE_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/tmp/bridge-state"
	}
	return filepath.Join(home, ".local", "state", "bridge")
}

// DefaultLedgerPath 返回 ledger 默认路径（BRIDGE_DISPATCH_LEDGER 可覆盖）。
func DefaultLedgerPath() string {
	if v := os.Getenv("BRIDGE_DISPATCH_LEDGER"); v != "" {
		return v
	}
	return filepath.Join(DefaultStateDir(), "dispatches.jsonl")
}

// DefaultReceiptsPath 返回收据默认路径（BRIDGE_DISPATCH_RECEIPTS 可覆盖）。
func DefaultReceiptsPath() string {
	if v := os.Getenv("BRIDGE_DISPATCH_RECEIPTS"); v != "" {
		return v
	}
	return filepath.Join(DefaultStateDir(), "receipts.jsonl")
}

// dispatchIDRe 是 dispatch_id 的格式约束，照抄 SoduWork
// dispatch_identity.py 的 clean_dispatch_id：首字符字母数字，
// 其余字母数字/._:-，总长 8–128。
var dispatchIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{7,127}$`)

// CleanDispatchID 校验 dispatch_id：合法时原样返回，否则返回 ""。
// 为空时不享受幂等（只记观测，不做 claim 检查）——与 SoduWork 的
// clean_dispatch_id 返回空字符串的行为一致。
func CleanDispatchID(id string) string {
	id = strings.TrimSpace(id)
	if !dispatchIDRe.MatchString(id) {
		return ""
	}
	return id
}

// ExecutionRef 把 dispatch_id 映射成所有机器上相同的执行引用：
// sha256("bridge-dispatch-v1:"+dispatch_id) 的前 32 hex 字符。
// SoduWork 用 uuid5（命名空间 UUID + SHA-1）；bridge 用 SHA-256 前缀等价，
// 且 Go 标准库就能算，不引新依赖。execution_ref 不含 task、user、
// credential 数据，可安全持久化与记日志。
func ExecutionRef(dispatchID string) string {
	sum := sha256.Sum256([]byte("bridge-dispatch-v1:" + dispatchID))
	return hex.EncodeToString(sum[:])[:32]
}

// PromptSHA256 返回 prompt 文本的 SHA-256 hex（完整 64 字符；
// ledger 里只存前 16，见 Event.PromptSHA256）。
func PromptSHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// NewDispatchID 生成一个可读的 dispatch_id：dsp-YYYYMMDD-<12 hex>。
func NewDispatchID() string {
	return fmt.Sprintf("dsp-%s-%s", time.Now().Format("20060102"), randHex(6))
}

// NewClaimToken 生成一个 claim 绑定 token（16 hex）：派发脚本写进 ledger
// started 行的 detail，同时写进 prompt 首行的 [dispatch:id:token] 标记；
// acp-remote 凭 token 认出“这份 started 就是派给我的那份”，
// 凭 token 不同认出“这是另一路派发”。没有 token 的 claim
// （手工 prompt）按 external_id + prompt 哈希走 v1 回退键。
func NewClaimToken() string {
	return randHex(8)
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// Event 是 ledger 里的一行：一个 dispatch 的一个事件。
// seq 为该 dispatch 内的单调序号，从 1 起。
type Event struct {
	DispatchID   string `json:"dispatch_id"`
	ExecutionRef string `json:"execution_ref"`
	Seq          int    `json:"seq"`
	TsMS         int64  `json:"ts_ms"`
	Kind         string `json:"kind"`
	Trace        string `json:"trace,omitempty"`
	Agent        string `json:"agent,omitempty"`
	WorkingDir   string `json:"working_dir,omitempty"`
	Backend      string `json:"backend,omitempty"`
	ExternalID   string `json:"external_id,omitempty"`
	LaneID       string `json:"lane_id,omitempty"`
	PromptSHA256 string `json:"prompt_sha256,omitempty"`
	Attempt      int    `json:"attempt,omitempty"`
	Detail       string `json:"detail,omitempty"`
	// PID 是认领这条 started 的 acp-remote 进程（HIB-WAKE-FIX）。
	// 进程被外层超时 SIGKILL 后可以立即判定“持有者已死”，不必等一个
	// 可能比唤醒间隔还长的 TTL；旧行没有 PID 时仍按时间兜底。
	PID int `json:"pid,omitempty"`
}

// claimTokenDetail 是 started 行 detail 里绑定 token 的格式。
const claimTokenPrefix = "claim-token:"

// ClaimTokenDetail 把 token 编进 started 行的 detail。
func ClaimTokenDetail(token string) string {
	if token == "" {
		return ""
	}
	return claimTokenPrefix + token
}

// ParseClaimToken 从 started 行的 detail 里取出绑定的 token（没有时 ""）。
func ParseClaimToken(detail string) string {
	if rest, ok := strings.CutPrefix(detail, claimTokenPrefix); ok {
		return strings.TrimSpace(rest)
	}
	return ""
}

// ---- 统一 Ask 记录（GUGU-ASK-SANDBOX-DONE 的 dispatch 落点）----
//
// 过去各处“等人/等授权”各写各的 detail，缺字段时既看不出谁在等、也不知道
// 从哪条任务书/规则来、怎么撤回。这里收敛成唯一的 AskRecord + OpenAsk/
// CloseAsk 入口：字段不齐直接失败（fail-closed），终结只追加一行，旧等待
// 行永不删除，和 ledger/receipt 的 append-only 语义一致。

// AskRecord 是统一的等待记录：谁在等、等什么、来源、超时、撤回路径。
// SourceKind 取值建议 "task"/"rule"/"gate0"，只作检索用；Source 必须写清
// 来源标识（任务书 id 或规则名），不能为空。
type AskRecord struct {
	AskID        string `json:"ask_id"`
	DispatchID   string `json:"dispatch_id,omitempty"`
	Requester    string `json:"requester"` // 谁在等
	WaitFor      string `json:"wait_for"`  // 等什么（能力/授权/人工确认）
	Source       string `json:"source"`    // 哪条任务书/哪条规则
	SourceKind   string `json:"source_kind,omitempty"`
	TimeoutMS    int64  `json:"timeout_ms"`    // 必须 >0，0 视为声明缺失
	WithdrawPath string `json:"withdraw_path"` // 撤回/关闭路径，CloseAsk 会校验
	CreatedAtMS  int64  `json:"created_at_ms,omitempty"`
	Status       string `json:"status,omitempty"` // waiting/resolved/withdrawn/expired
	Reason       string `json:"reason,omitempty"`
}

// Validate 对字段完整性做 fail-closed 校验：返回的错误逐项列出缺的字段，
// 避免“不知道谁在等/不知道怎么撤回”的等待被静默记下来。
func (a AskRecord) Validate() error {
	missing := make([]string, 0, 6)
	if strings.TrimSpace(a.AskID) == "" {
		missing = append(missing, "ask_id")
	}
	if strings.TrimSpace(a.Requester) == "" {
		missing = append(missing, "requester")
	}
	if strings.TrimSpace(a.WaitFor) == "" {
		missing = append(missing, "wait_for")
	}
	if strings.TrimSpace(a.Source) == "" {
		missing = append(missing, "source")
	}
	if a.TimeoutMS <= 0 {
		missing = append(missing, "timeout_ms")
	}
	if strings.TrimSpace(a.WithdrawPath) == "" {
		missing = append(missing, "withdraw_path")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %s", ErrIncompleteAsk, strings.Join(missing, ", "))
	}
	return nil
}

// ErrIncompleteAsk 是 AskRecord 字段不全时的哨兵错误。
var ErrIncompleteAsk = errors.New("incomplete-ask")

// NewAskID 生成 ask id：ask-YYYYMMDD-<12 hex>。
func NewAskID() string {
	return fmt.Sprintf("ask-%s-%s", time.Now().Format("20060102"), randHex(6))
}

const askDetailPrefix = "ask-v1:"

// askEventDetail 是 Ask 事件 detail 的唯一编码格式。
type askEventDetail struct {
	Record AskRecord `json:"ask"`
	Action string    `json:"action"` // open/resolved/withdrawn/expired
	Reason string    `json:"reason,omitempty"`
}

func encodeAskDetail(action string, a AskRecord, reason string) string {
	a.Status = action
	if reason != "" {
		a.Reason = reason
	}
	raw, _ := json.Marshal(askEventDetail{Record: a, Action: action, Reason: reason})
	return askDetailPrefix + string(raw)
}

// DecodeAskDetail 解析 Ask 事件 detail。非 Ask 格式返回错误，
// 不把别人的 detail 猜成 Ask（fail-closed）。
func DecodeAskDetail(detail string) (AskRecord, string, string, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(detail), askDetailPrefix)
	if !ok {
		return AskRecord{}, "", "", fmt.Errorf("%w: detail is not an Ask record", ErrIncompleteAsk)
	}
	var d askEventDetail
	if err := json.Unmarshal([]byte(rest), &d); err != nil {
		return AskRecord{}, "", "", fmt.Errorf("%w: malformed Ask detail: %v", ErrIncompleteAsk, err)
	}
	return d.Record, d.Action, d.Reason, nil
}

// OpenAsk 打开一条等待。字段不全或无法落盘时返回错误；重复 ask_id 的
// 未终结等待原样返回（同一份等待不写第二行）。
func OpenAsk(ledgerPath string, a AskRecord) (*Event, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	if open, err := FindOpenAsk(ledgerPath, a.AskID); err != nil {
		return nil, err
	} else if open != nil {
		return nil, fmt.Errorf("ask %s already open (seq=%d)", a.AskID, open.Seq)
	}
	a.CreatedAtMS = time.Now().UnixMilli()
	ev, err := AppendEvent(ledgerPath, Event{
		DispatchID: a.DispatchID,
		Kind:       KindAsk,
		Agent:      a.Requester,
		Detail:     encodeAskDetail("waiting", a, ""),
	})
	return ev, err
}

// AskClose 是一次等待终结的入参。Withdraw/expire 必须走 AskRecord 里
// 声明的 WithdrawPath，防止旁路“口头撤回”。
type AskClose struct {
	Action string // resolved | withdrawn | expired
	Via    string // 关闭路径；withdrawn/expired 必须与 WithdrawPath 相同
	Reason string
}

// CloseAsk 追加一行 ask_closed；原 ask 行保留。找不到未终结等待或撤回
// 路径不符时返回错误，不写成功行。
func CloseAsk(ledgerPath, askID string, c AskClose) (*Event, error) {
	switch c.Action {
	case "resolved", "withdrawn", "expired":
	default:
		return nil, fmt.Errorf("%w: unsupported close action %q", ErrIncompleteAsk, c.Action)
	}
	views, err := ReadAsks(ledgerPath)
	if err != nil {
		return nil, err
	}
	var found *AskView
	for i := range views {
		if views[i].Record.AskID == askID && views[i].Status == "waiting" {
			found = &views[i]
			break
		}
	}
	if found == nil {
		return nil, fmt.Errorf("ask %s has no open record", askID)
	}
	if c.Action != "resolved" && strings.TrimSpace(c.Via) != found.Record.WithdrawPath {
		return nil, fmt.Errorf("ask %s withdraw path mismatch: declared=%q got=%q",
			askID, found.Record.WithdrawPath, c.Via)
	}
	return AppendEvent(ledgerPath, Event{
		DispatchID: found.Record.DispatchID,
		Kind:       KindAskClosed,
		Agent:      found.Record.Requester,
		Detail:     encodeAskDetail(c.Action, found.Record, c.Reason),
	})
}

// AskView 是一条 Ask 的当前视图（打开行 + 最近终结行）。
type AskView struct {
	Record   AskRecord `json:"ask"`
	Seq      int       `json:"seq"`
	Status   string    `json:"status"`
	Reason   string    `json:"reason,omitempty"`
	ClosedMS int64     `json:"closed_ms,omitempty"`
}

// ReadAsks 读全部 Ask 记录（按打开顺序）。非 Ask 行跳过，损坏的 Ask 行
// 跳过；终结行覆盖同一 ask_id 的状态。
func ReadAsks(ledgerPath string) ([]AskView, error) {
	events, err := readAllEvents(ledgerPath)
	if err != nil {
		return nil, err
	}
	out := make([]AskView, 0)
	idx := make(map[string]int)
	for _, e := range events {
		if e.Kind != KindAsk && e.Kind != KindAskClosed {
			continue
		}
		rec, action, reason, err := DecodeAskDetail(e.Detail)
		if err != nil || rec.AskID == "" {
			continue
		}
		if e.Kind == KindAsk {
			idx[rec.AskID] = len(out)
			out = append(out, AskView{
				Record: rec, Seq: e.Seq, Status: rec.Status, Reason: reason,
			})
			continue
		}
		if i, ok := idx[rec.AskID]; ok {
			out[i].Record.Status = action
			out[i].Record.Reason = reason
			out[i].Status = action
			out[i].Reason = reason
			out[i].ClosedMS = e.TsMS
		}
	}
	return out, nil
}

// FindOpenAsk 按 ask_id 找未终结的等待。
func FindOpenAsk(ledgerPath, askID string) (*AskView, error) {
	views, err := ReadAsks(ledgerPath)
	if err != nil {
		return nil, err
	}
	for i := range views {
		if views[i].Record.AskID == askID && views[i].Status == "waiting" {
			return &views[i], nil
		}
	}
	return nil, nil
}

// ---- 能力/授权缺失 fail-closed ----

var (
	// ErrCapabilityUnknown 表示“不知道有没有权限/预算”，不得当无待办或全通过。
	ErrCapabilityUnknown = errors.New("capability-unknown")
	// ErrCapabilityUnauthorized 表示明确没有授权/凭据。
	ErrCapabilityUnauthorized = errors.New("capability-unauthorized")
	// ErrAuthorityMissing 表示结果没有权威来源（空成功、空列表、旧值顶替）。
	ErrAuthorityMissing = errors.New("authority-missing")
)

// CapabilityFailure 是显式失败的结构化原因；Code 只会是 unknown /
// unauthorized / authority-missing，不会伪装成“无待办/全部通过”。
type CapabilityFailure struct {
	Code       string // unknown | unauthorized | authority-missing
	Field      string // capability | credential | budget | authority | stale | empty
	Source     string // 后端/声明来源
	Capability string
	Detail     string
}

func (f CapabilityFailure) Error() string {
	return fmt.Sprintf("capability-denied code=%s field=%s source=%s capability=%s detail=%s",
		f.Code, f.Field, f.Source, f.Capability, f.Detail)
}

// Is 让调用方用 errors.Is 区分未知与未授权。
func (f CapabilityFailure) Is(target error) bool {
	switch f.Code {
	case "unknown":
		return target == ErrCapabilityUnknown || target == ErrAuthorityMissing
	case "unauthorized":
		return target == ErrCapabilityUnauthorized
	default:
		return target == ErrAuthorityMissing
	}
}

// CapabilityCheck 是一次能力核查的输入。三个布尔量都必须为 true 才放行：
// 后端返回了 capability、凭据已配置、预算已知。
type CapabilityCheck struct {
	Backend              string
	Capability           string
	Source               string
	Returned             bool // 后端是否真的返回了 capability
	CredentialConfigured bool
	BudgetKnown          bool
}

// Verify 返回显式失败，绝不把缺失解释成“无待办/全部通过”。
func (c CapabilityCheck) Verify() error {
	if !c.CredentialConfigured {
		return CapabilityFailure{
			Code: "unauthorized", Field: "credential", Source: c.Source,
			Capability: c.Capability, Detail: "credential not configured",
		}
	}
	if !c.Returned {
		return CapabilityFailure{
			Code: "unknown", Field: "capability", Source: c.Source,
			Capability: c.Capability, Detail: "backend did not return capability",
		}
	}
	if !c.BudgetKnown {
		return CapabilityFailure{
			Code: "unknown", Field: "budget", Source: c.Source,
			Capability: c.Capability, Detail: "budget unknown",
		}
	}
	return nil
}

// Ask 把一次能力核查变成统一的 Ask 记录（字段自动补齐，调用方只描述
// 来源与等待对象），避免各处再写一套等待结构。
func (c CapabilityCheck) Ask(requester string) AskRecord {
	source := c.Source
	if source == "" {
		source = c.Backend
	}
	return AskRecord{
		AskID:        NewAskID(),
		Requester:    requester,
		WaitFor:      "capability " + c.Capability + " from backend " + c.Backend,
		Source:       source,
		SourceKind:   "rule",
		TimeoutMS:    30 * 60 * 1000,
		WithdrawPath: "dispatch ask close --via rule:" + source,
	}
}

// AuthorityCheck 防止把“没有权威来源的空响应/旧值”伪装成成功。
type AuthorityCheck struct {
	Authoritative bool
	Source        string
	Count         int
	EmptyVerified bool // 只有明确说明“空就是已核实结果”才允许 0 条
	Stale         bool // 旧值顶替
}

// Verify 对结果做 fail-closed 校验。
func (a AuthorityCheck) Verify() error {
	if !a.Authoritative {
		return CapabilityFailure{
			Code: "authority-missing", Field: "authority", Source: a.Source,
			Detail: "response has no authoritative source",
		}
	}
	if a.Stale {
		return CapabilityFailure{
			Code: "authority-missing", Field: "stale", Source: a.Source,
			Detail: "stale snapshot must not replace current result",
		}
	}
	if a.Count == 0 && !a.EmptyVerified {
		return CapabilityFailure{
			Code: "authority-missing", Field: "empty", Source: a.Source,
			Detail: "empty success/list is not proof of completion",
		}
	}
	return nil
}

// ClaimRequest 是一次 claim 请求。
type ClaimRequest struct {
	DispatchID   string // 可为空；为空时只做 (external_id+prompt 哈希) 回退键
	ClaimToken   string // prompt 标记里的 token；为空表示手工 prompt
	Agent        string
	WorkingDir   string
	Backend      string
	ExternalID   string // session/new 的 sessionId
	LaneID       string // 已知时带上，供 lane reconciler 做身份 join
	PromptSHA256 string // prompt 文本 SHA-256 hex（ledger 只存前 16）
	Trace        string // 本 acp-remote 进程的 trace
	// WelcomeDetail 是接管时写进 accepted 行的 Welcome 摘要
	//（如 "welcome stdin_off=123 resumed=false"），可为空。
	WelcomeDetail string
	// PID 是本次 claim 的进程号；服务端/下一次唤醒据此清理死进程留下的
	// started 行（HIB-WAKE-FIX）。0 表示旧调用方，不做进程判活。
	PID int
}

// ClaimStatus 是 Claim 的结果状态。
const (
	ClaimStarted   = "started"   // 本次 claim 成功，started 行已落盘
	ClaimAdopted   = "adopted"   // 接管了派发脚本预写的 started 行
	ClaimDuplicate = "duplicate" // 已有未终结的 claim，duplicate 行已落盘
)

// ClaimResult 是 Claim 的返回。
type ClaimResult struct {
	Status   string // ClaimStarted | ClaimAdopted | ClaimDuplicate
	Existing *Event // duplicate/adopted 时，已有的那一行 started
}

// AppendEvent 追加一条事件：seq 按该 dispatch 已有最大 seq +1
// （同一把 flock 内读 + 写，保证 seq 单调与 check-then-claim 原子性）。
// 调用方只需填 DispatchID/Kind 与业务字段；ExecutionRef/Seq/TsMS 自动补全。
// dispatch_id 为空时只记观测（seq 按 "__legacy__" 分组单调）。
func AppendEvent(ledgerPath string, e Event) (*Event, error) {
	if ledgerPath == "" {
		ledgerPath = DefaultLedgerPath()
	}
	var out *Event
	err := withLedgerLock(ledgerPath, func() error {
		events, err := readLedgerLocked(ledgerPath)
		if err != nil {
			return err
		}
		key := seqKey(e.DispatchID)
		seq := 1
		for _, ev := range events {
			if seqKey(ev.DispatchID) == key && ev.Seq >= seq {
				seq = ev.Seq + 1
			}
		}
		e.Seq = seq
		e.TsMS = time.Now().UnixMilli()
		if e.DispatchID != "" && e.ExecutionRef == "" {
			e.ExecutionRef = ExecutionRef(e.DispatchID)
		}
		if err := appendEventLocked(ledgerPath, e); err != nil {
			return err
		}
		out = &e
		return nil
	})
	return out, err
}

// SettleRequest 是一条终结记录请求：不依赖 transcript 收据，由队列/
// 外部权威在确认票据终结后写入。
//
// 路 3 接缝：自动结算检测只需调 Settle（幂等），不需要重写队列状态机。
type SettleRequest struct {
	DispatchID string
	Trace      string
	Agent      string
	WorkingDir string
	Backend    string
	ExternalID string
	Detail     string
}

// Settle 给未终结的 started 行补一条 settled 终结记录。它不按 PID 判活
// （调用方已确认票据终结），只要求 started 之后还没有 receipt/abandoned/
// settled。幂等：已有终结记录或没有 started 时返回 false, nil。
func Settle(ledgerPath string, req SettleRequest) (bool, error) {
	if ledgerPath == "" {
		ledgerPath = DefaultLedgerPath()
	}
	if req.DispatchID == "" {
		return false, nil
	}
	written := false
	err := withLedgerLock(ledgerPath, func() error {
		events, err := readLedgerLocked(ledgerPath)
		if err != nil {
			return err
		}
		if terminal(events, req.DispatchID) {
			return nil
		}
		st := lastStarted(events, req.DispatchID)
		if st == nil {
			return nil
		}
		e := Event{
			DispatchID: req.DispatchID, ExecutionRef: st.ExecutionRef,
			Seq: nextSeq(events, req.DispatchID) + 1, TsMS: time.Now().UnixMilli(),
			Kind: KindSettled, Trace: req.Trace, Agent: req.Agent,
			WorkingDir: req.WorkingDir, Backend: req.Backend,
			ExternalID: req.ExternalID, Detail: req.Detail,
		}
		if e.Trace == "" {
			e.Trace = st.Trace
		}
		if e.Agent == "" {
			e.Agent = st.Agent
		}
		if e.WorkingDir == "" {
			e.WorkingDir = st.WorkingDir
		}
		if e.Backend == "" {
			e.Backend = st.Backend
		}
		if e.ExternalID == "" {
			e.ExternalID = st.ExternalID
		}
		if err := appendEventLocked(ledgerPath, e); err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

// lastStarted 返回某 dispatch 最后一条 started 行。
func lastStarted(events []Event, dispatchID string) *Event {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].DispatchID == dispatchID && events[i].Kind == KindStarted {
			return &events[i]
		}
	}
	return nil
}

// ReadEvents 读某 dispatch 的全部事件（按 seq 正序）；损坏行跳过。
// ledgerPath 为空时用默认路径。dispatch_id 为空时返回空（不读全表）。
func ReadEvents(ledgerPath, dispatchID string) ([]Event, error) {
	if dispatchID == "" {
		return nil, nil
	}
	events, err := readAllEvents(ledgerPath)
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0)
	for _, e := range events {
		if e.DispatchID == dispatchID {
			out = append(out, e)
		}
	}
	return out, nil
}

// FindByKey 按 v1 回退键 (external_id + prompt 哈希) 查未终结的 started 行。
// promptHash 可传完整 hex 或前 16；external_id 与 promptHash 任一为空时返回 nil。
func FindByKey(ledgerPath, externalID, promptHash string) (*Event, error) {
	if externalID == "" || promptHash == "" {
		return nil, nil
	}
	events, err := readAllEvents(ledgerPath)
	if err != nil {
		return nil, err
	}
	want := shortHash(promptHash)
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Kind != KindStarted || e.ExternalID != externalID {
			continue
		}
		if e.PromptSHA256 != "" && shortHash(e.PromptSHA256) == want {
			if terminal(events, e.DispatchID) {
				continue
			}
			ev := e
			return &ev, nil
		}
	}
	return nil, nil
}

// UnfinishedStarted 返回某 dispatch_id 未终结的 started 行（没有时 nil）：
// 启动时显式 dispatch_id 检查与 `bridge dispatch show` 的状态判定用。
// 终结（已有 receipt/abandoned 行）后返回 nil——复用走收据路径，不走拒绝。
func UnfinishedStarted(ledgerPath, dispatchID string) (*Event, error) {
	if dispatchID == "" {
		return nil, nil
	}
	events, err := readAllEvents(ledgerPath)
	if err != nil {
		return nil, err
	}
	return findUnfinishedStarted(events, dispatchID), nil
}

// TurnRetryCount 返回某 dispatch 的 turn_retry 事件数（即 B 层已注入次数）。
// 进程重启后 TurnRetrier 从这里恢复 attempts：只恢复次数，不恢复 held 响应。
func TurnRetryCount(ledgerPath, dispatchID string) (int, error) {
	events, err := ReadEvents(ledgerPath, dispatchID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range events {
		if e.Kind == KindTurnRetry {
			n++
		}
	}
	return n, nil
}

// LatestUnknown 返回某 dispatch 最新一条 unknown 事件的清单
// （detail 是 UnknownDetail 编的 JSON；没有 unknown 事件时返回 nil）。
func LatestUnknown(ledgerPath, dispatchID string) ([]string, error) {
	events, err := ReadEvents(ledgerPath, dispatchID)
	if err != nil {
		return nil, err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == KindUnknown {
			return ParseUnknownDetail(events[i].Detail), nil
		}
	}
	return nil, nil
}

// Claim 在同一把 flock 内完成 check-then-claim：读 ledger、判定、
// 写 started/duplicate/accepted 行，三步原子完成，
// 两路同时 claim 不会都通过（第二路在锁内复查到已存在行即拒）。
//
// 判定顺序：
//  1. dispatch_id 非空：找同 dispatch_id 未终结的 started 行。
//     有 → token 匹配（或 started 行为脚本预写、trace 为空且 token 为空）
//     则接管（append accepted 行，ClaimAdopted）；否则 append duplicate 行，
//     ClaimDuplicate。
//  2. 否则（或 dispatch_id 无匹配行）按 v1 回退键 external_id + prompt 哈希找：
//     有未终结行 → duplicate；无 → 写 started 行，ClaimStarted。
//  3. dispatch_id 与 external_id/prompt 哈希全空：只记观测 started 行，
//     不做 claim 检查（legacy 调用，不享受幂等）。
func Claim(ledgerPath string, c ClaimRequest) (ClaimResult, error) {
	if ledgerPath == "" {
		ledgerPath = DefaultLedgerPath()
	}
	var res ClaimResult
	err := withLedgerLock(ledgerPath, func() error {
		events, err := readLedgerLocked(ledgerPath)
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		appendLocked := func(e Event) error {
			e.Seq = nextSeq(events, e.DispatchID) + 1
			// append 后本地 events 也要跟上，否则同锁内第二次 nextSeq 会重号。
			events = append(events, e)
			return appendEventLocked(ledgerPath, e)
		}
		mkEvent := func(kind string) Event {
			return Event{
				DispatchID: c.DispatchID, ExecutionRef: refOf(c.DispatchID),
				TsMS: now, Kind: kind, Trace: c.Trace, Agent: c.Agent,
				WorkingDir: c.WorkingDir, Backend: c.Backend,
				ExternalID: c.ExternalID, LaneID: c.LaneID, PromptSHA256: shortHash(c.PromptSHA256),
				PID: c.PID,
			}
		}
		// HIB-WAKE-FIX：先清理持有进程已经不在的 started 行。外层超时
		// SIGKILL 掉 acp-remote 时它来不及写 abandoned；不清理的话，下一次
		// 唤醒会被“已有进行中的派发”直接拒绝，且要等很久才过期。
		// 清理失败 fail-open，下面的 find 仍会按 PID/年龄把死行当成已过期。
		if reaped, rerr := reapStaleLocked(events, ledgerPath, time.UnixMilli(now)); rerr == nil {
			events = reaped
		} else {
			events = reaped
		}
		// 1. 显式 dispatch_id 优先。
		if c.DispatchID != "" {
			if st := findUnfinishedStarted(events, c.DispatchID); st != nil {
				if adoptable(st, c.ClaimToken) {
					ev := mkEvent(KindAccepted)
					ev.Detail = "claim-adopted"
					if c.WelcomeDetail != "" {
						ev.Detail += "; " + c.WelcomeDetail
					}
					if err := appendLocked(ev); err != nil {
						return err
					}
					res = ClaimResult{Status: ClaimAdopted, Existing: st}
					return nil
				}
				ev := mkEvent(KindDuplicate)
				ev.Detail = fmt.Sprintf("已有进行中的派发 dispatch_id=%s trace=%s seq=%d",
					st.DispatchID, st.Trace, st.Seq)
				if err := appendLocked(ev); err != nil {
					return err
				}
				res = ClaimResult{Status: ClaimDuplicate, Existing: st}
				return nil
			}
		}
		// 2. v1 回退键：external_id + prompt 哈希。
		if c.ExternalID != "" && c.PromptSHA256 != "" {
			if st := findUnfinishedByKey(events, c.ExternalID, c.PromptSHA256); st != nil {
				// 同一个 dispatch_id 的接管已在第 1 步处理；这里是另一路
				// 用同一 external_id + 同一 prompt 文本重复派发。
				ev := mkEvent(KindDuplicate)
				ev.Detail = fmt.Sprintf("已有进行中的派发 dispatch_id=%s trace=%s seq=%d",
					st.DispatchID, st.Trace, st.Seq)
				if err := appendLocked(ev); err != nil {
					return err
				}
				res = ClaimResult{Status: ClaimDuplicate, Existing: st}
				return nil
			}
		}
		// 3. 无冲突：写 started 行（dispatch_id 为空时只记观测）。
		ev := mkEvent(KindStarted)
		if c.ClaimToken != "" {
			ev.Detail = ClaimTokenDetail(c.ClaimToken)
		}
		if err := appendLocked(ev); err != nil {
			return err
		}
		res = ClaimResult{Status: ClaimStarted}
		return nil
	})
	return res, err
}

// adoptable 判断已有的 started 行能否被本次 claim 接管：
// 只有脚本预写的占位行（trace 为空）才能接管，且 token 须对上
// （占位行没写 token 时只允许无 token 的 claim 接管，避免手工 prompt
// 冒领脚本的 claim）。
func adoptable(st *Event, token string) bool {
	if st == nil || st.Trace != "" {
		return false
	}
	return ParseClaimToken(st.Detail) == token
}

// terminal 判断某 dispatch 是否已终结：已有 receipt 行，或 started 之后
// 有 abandoned/settled 行。终结后同一 dispatch_id 的新 claim 不再算
// duplicate（复用走收据路径）。
func terminal(events []Event, dispatchID string) bool {
	if dispatchID == "" {
		return false
	}
	lastStarted, lastTerm := -1, -1
	for i, e := range events {
		if e.DispatchID != dispatchID {
			continue
		}
		switch e.Kind {
		case KindReceipt:
			// 收据是终态：同一 dispatch 不再重开。
			return true
		case KindStarted:
			lastStarted = i
		case KindAbandoned, KindSettled:
			lastTerm = i
		}
	}
	// 自动过期/终结写的行只终结它之前那条 started；如果之后已经重新
	// claim（HIB-WAKE-FIX 的死持有者重试），这条 dispatch 又活了。
	return lastTerm > lastStarted
}

// findUnfinishedStarted 找某 dispatch_id 未终结的 started 行（最新的一行）。
func findUnfinishedStarted(events []Event, dispatchID string) *Event {
	if dispatchID == "" || terminal(events, dispatchID) {
		return nil
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == KindStarted && events[i].DispatchID == dispatchID {
			ev := events[i]
			if !startedLiveAt(ev, time.Now()) {
				return nil
			}
			return &ev
		}
	}
	return nil
}

// findUnfinishedByKey 按 (external_id, prompt 哈希) 找未终结的 started 行。
func findUnfinishedByKey(events []Event, externalID, promptHash string) *Event {
	want := shortHash(promptHash)
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Kind != KindStarted || e.ExternalID != externalID {
			continue
		}
		if e.PromptSHA256 != "" && shortHash(e.PromptSHA256) == want {
			if terminal(events, e.DispatchID) || !startedLiveAt(e, time.Now()) {
				continue
			}
			ev := e
			return &ev
		}
	}
	return nil
}

// startedMaxAge 是旧 started 行（没有 PID 或 PID 被复用）的最后兜底期限。
// 24h 大于任何正常单次派发；超过即视为持有者已死，允许同一 dispatch 重新认领。
const startedMaxAge = 24 * time.Hour

// startedLiveAt 判断一条 started 行的持有进程是否还活着。
//   - PID 为 0（旧版本写的行）：无法判活，交给 24h 年龄兜底；
//   - PID 存在：kill(pid,0) 成功或 EPERM（属于别人但进程在）都算活；
//   - 记录太老：即使 PID 被复用也不再把整条派发永远卡住。
func startedLiveAt(e Event, now time.Time) bool {
	if e.TsMS > 0 && now.Sub(time.UnixMilli(e.TsMS)) > startedMaxAge {
		return false
	}
	if e.PID <= 0 {
		return true
	}
	return procutil.Alive(e.PID)
}

// acceptedOwner 判断一条 started 行之后是否已有 accepted 行：执行端已经接
// 手，所有权归 ledger/收据/显式终结，不再由写 started 的短命进程 PID 判死。
func acceptedOwner(events []Event, startedIdx int) bool {
	if startedIdx < 0 || startedIdx >= len(events) {
		return false
	}
	id := events[startedIdx].DispatchID
	for i := startedIdx + 1; i < len(events); i++ {
		if events[i].DispatchID == id && events[i].Kind == KindAccepted {
			return true
		}
	}
	return false
}

// reapStaleLocked 为持有进程已死的 started 行补写 abandoned（调用方持锁）。
// 返回补写的行数；写失败只返回错误，不影响调用方继续按“已过期”处理。
func reapStaleLocked(events []Event, ledgerPath string, now time.Time) ([]Event, error) {
	reaped := 0
	// 只看每个 dispatch 最新的一条 started：旧 attempt 的 started 在重新
	// claim 之后仍然留在 ledger 里，不能再被当成“当前持有者”反复补 abandoned。
	latest := make(map[string]int, len(events))
	for i, e := range events {
		if e.Kind == KindStarted {
			latest[e.DispatchID] = i
		}
	}
	for i, e := range events {
		if e.Kind != KindStarted || latest[e.DispatchID] != i ||
			terminal(events, e.DispatchID) || startedLiveAt(e, now) {
			continue
		}
		// accepted 之后不再按 PID 判死：serve 是短命进程（serve -once 每轮
		// 一个新 PID），否则已完成/已接受的派发会被下一进程误标 abandoned。
		// 真崩溃（started 后没有 accepted）仍然回收。
		if acceptedOwner(events, i) {
			continue
		}
		ev := Event{
			DispatchID: e.DispatchID, ExecutionRef: e.ExecutionRef,
			TsMS: now.UnixMilli(), Kind: KindAbandoned, Trace: e.Trace,
			Agent: e.Agent, WorkingDir: e.WorkingDir, Backend: e.Backend,
			ExternalID: e.ExternalID,
			Detail:     fmt.Sprintf("stale-owner pid=%d seq=%d（持有进程已不在，自动过期）", e.PID, e.Seq),
		}
		ev.Seq = nextSeq(events, ev.DispatchID) + 1
		if err := appendEventLocked(ledgerPath, ev); err != nil {
			return events, err
		}
		events = append(events, ev)
		reaped++
	}
	_ = reaped
	return events, nil
}

// ExpireStale 是给启动清理/运维命令用的显式入口：把持有进程已死的
// started 行补成 abandoned。返回补写行数。ledger 读失败时原样返回错误。
func ExpireStale(ledgerPath string, now time.Time) (int, error) {
	if ledgerPath == "" {
		ledgerPath = DefaultLedgerPath()
	}
	if now.IsZero() {
		now = time.Now()
	}
	n := 0
	err := withLedgerLock(ledgerPath, func() error {
		events, err := readLedgerLocked(ledgerPath)
		if err != nil {
			return err
		}
		before := len(events)
		reaped, err := reapStaleLocked(events, ledgerPath, now)
		if err != nil {
			return err
		}
		n = len(reaped) - before
		return nil
	})
	return n, err
}

func refOf(dispatchID string) string {
	if dispatchID == "" {
		return ""
	}
	return ExecutionRef(dispatchID)
}

func seqKey(dispatchID string) string {
	if dispatchID == "" {
		return "__legacy__"
	}
	return dispatchID
}

func nextSeq(events []Event, dispatchID string) int {
	key := seqKey(dispatchID)
	seq := 0
	for _, e := range events {
		if seqKey(e.DispatchID) == key && e.Seq > seq {
			seq = e.Seq
		}
	}
	return seq
}

func shortHash(h string) string {
	if len(h) > 16 {
		return h[:16]
	}
	return h
}

// readAllEvents 读 ledger 主文件 + .1 轮转代（损坏行跳过，不整文件作废）。
func readAllEvents(ledgerPath string) ([]Event, error) {
	if ledgerPath == "" {
		ledgerPath = DefaultLedgerPath()
	}
	events, err := readLedgerFile(ledgerPath)
	if err != nil {
		return nil, err
	}
	if old, err := readLedgerFile(ledgerPath + ".1"); err == nil {
		events = append(old, events...)
	}
	return events, nil
}

// readLedgerLocked 在持锁状态下读主文件 + .1 轮转代。
func readLedgerLocked(ledgerPath string) ([]Event, error) {
	events, err := readLedgerFile(ledgerPath)
	if err != nil {
		return nil, err
	}
	if old, err := readLedgerFile(ledgerPath + ".1"); err == nil {
		events = append(old, events...)
	}
	return events, nil
}

func readLedgerFile(path string) ([]Event, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Event
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue // 损坏行跳过并记日志由调用方决定；不整文件作废
		}
		out = append(out, e)
	}
	return out, nil
}

// appendEventLocked 在持锁状态下追加一行：超 8MB 先把当前文件改名 .1
// （只保留一代），与 tasklog 同款策略。
func appendEventLocked(ledgerPath string, e Event) error {
	dir := filepath.Dir(ledgerPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if st, err := os.Stat(ledgerPath); err == nil && MaxBytes > 0 && st.Size() >= MaxBytes {
		_ = os.Remove(ledgerPath + ".1")
		_ = os.Rename(ledgerPath, ledgerPath+".1")
	}
	f, err := os.OpenFile(ledgerPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	return err
}

// withLedgerLock 在 path+".lock" 独立锁文件上持 flock 执行 fn：
// rotate 会 rename 数据文件，继续锁旧 inode 会让并发写者往已被替换的
// 文件里写，行就丢了——所以锁文件与数据文件分离（sessionlog 同款做法）。
func withLedgerLock(ledgerPath string, fn func() error) error {
	dir := filepath.Dir(ledgerPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(ledgerPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := fslock.Lock(lock, true); err != nil {
		return err
	}
	defer fslock.Unlock(lock)
	return fn()
}
