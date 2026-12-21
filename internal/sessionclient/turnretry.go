// Turn 级重试：网关 504/502/503/429 打死 turn 的 durable fix（2026-11-25；
// 2026-11-27 按 D 报告收敛：分类表扩到 500/408/402 + 上下文耗尽/413/
// 预算耗尽否决，full-jitter 换确定性抖动 80–120%，Retry-After 机会性解析）。
//
// 背景：Claude 收到网关 504 后把 "API Error: 504..." 当普通文本发出来，
// 立即以 stopReason "rejected" 结束 turn，不重试；acp-remote 之前根本不
// 解析 turn 结束原因（stopReason 引用数为 0），一个 rejected 的 turn 在它
// 看来就是一次正常完成的交互。
//
// 做法：在 ACP 字节流里识别 turn 边界与失败原因，可重试时扣住这次
// session/prompt 的响应（不转发给 codeg），按确定性抖动指数退避等一
// 会儿，再向**同一 agent**重发一个“继续”prompt（不是原样重放原 prompt，
// 避免重复副作用）；重试 turn 成功后把它的响应改回原请求 id 再转发，
// codeg 看到的就是一个变长了的正常 turn。
//
// 关键不变量：
// - 只重试 stopReason 为 "rejected"/"error" 且错误文本含可重试信号的
// turn；400/401/402/403/404/422、上下文耗尽、413、预算/配额耗尽一律
// 不重试（否决优先于可重试码）；unknown（无信号）默认不重试。
// - 例外：stopReason 为 "end_turn" 时，只有 agent 文本含明确的 504 错误
// 信号（"API Error: 504" / origin_gateway_timeout / 504 紧邻 gateway
// time-out）才重试——agent 把 504 当文本输出、turn 却正常结束的形态
// （2026-11-27）。裸 "504"、"1,504"、"overloaded" 一词都不算；
// 响应自带的 error.message 也不算：qoder 响应常带几百字符的 routine
// error.message（内容不可考），turn 成功做完工作时它也可能在场，
// 按它重试会重复副作用（见 isEndTurn504Text）。
// - 绝不走 handleSessionResult 的换后端/本地回落逻辑：504 时 agent 往往
// 已写文件，换后端重跑会重复副作用；只在同一 agent 上继续。
// - 退避是独立的确定性抖动函数 deterministicTurnBackoff（80–120%，
// FNV 种子 sessionID:attempt），不用 internal/session.Backoff（传输层
// WS 重连的 full-jitter 不动）；默认 base 120s / cap 480s / 3 次，
// 等待区间 96–144 / 192–288 / 384–576 秒，总计 672–1008 秒。
// - codeg 在 turn 结束前不会发下一个 prompt，所以扣住响应期间不会有
// 新 prompt 抢跑；session/cancel 到达时放弃重试、原样放行扣住的响应。
//
// L4（2026-12-02）：补齐「网关瞬断 → pi 重试耗尽 → turn 以 end_turn 零产出
// 结束」这条漏网路径。2026-12-01 的 13:40/14:03/16:00 三次事故里，网关
// 429/502/503 瞬断 1–3 分钟，pi 内置重试（默认 3 次、2s 基数）耗尽后把 run
// 收尾成 end_turn；ACP 侧看到的就是一个「正常结束、零产出」的 turn，
// rejected/error 判定完全触发不到，会话直接死亡（16:00 一次杀 5 路）。
// 因此 end_turn 判定再多一条：本 turn 无实质产出（无 tool_call，且除
// 适配器的重试/错误提示外没有 agent 文本）+ 本 turn 出现供应商瞬断证据
// （429/502/503/504 文本、overloaded、或 pi-acp 适配器的
// "Retrying (attempt N/M, waiting Ns)..." / "Retry finished, resuming."
// 标记）→ 与 rejected/error 走同一条重发 continue 的路径、同一预算。
// 400/401/402/403/404/422、上下文耗尽/413/预算耗尽一律不重试；只要本 turn
// 有实质产出（tool_call 或非提示文本）就不重试——正常空 turn（agent 只回
// 一句短文）不会被打扰。
//
// settle 宽限层（pump 第二层防御，2026-12-06）：pi-acp 旧 bundle 在 Pi
// auto_retry 退避期（agent_end 后 2s settleFallback）误发 end_turn，
// codeg 关回合后 agent 续跑的工具调用落入前端后台桶。与上面 L4 路径
// 互斥的另一形态：本 turn 有 pi 重试证据（既有 retryMarkerRe 或
// _meta.piAcp 重试字段）+ end_turn/empty + tool_call≥1（实质产出）→
// 扣住响应不转发、不注入 continue，终局信号（session_info_update 且
// _meta.piAcp.running==false）/静默窗（默认 180s）/总上限（默认 30min）/
// cancel 等终局至多 5s/会话结束任一命中时原样放行一次。详见
// holdGraceLocked 一节。无实质产出时走既有 L4 路径不变；无重试证据的
// turn 响应直通。
package sessionclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/sessionfile"
)

// TurnRetryConfig 是 turn 级重试的预算。Attempts<=0 表示关闭。
type TurnRetryConfig struct {
	Attempts  int
	BaseDelay time.Duration
	MaxDelay  time.Duration
	// EmptyBackoffFloor 是 empty 回合落在「Pi 自动重试退避窗口内」时的
	// 最小等待（扩容 A，12-04/12-05 证据）：Pi 自己还在退避里重试同一个
	// 上游请求时注入 continue，只会再撞一次同样的 empty。0 表示用
	// DefaultEmptyBackoffFloor（35s，覆盖 Pi 的 30s 退避档）。
	EmptyBackoffFloor time.Duration
	// SettleGraceQuiet 是 pump settle 宽限层的静默窗（见文件头 settle grace
	// 一节）：扣住误收尾的 prompt 响应后，距最后一条 session/update 超过
	// 该时长即放行。0 表示用 DefaultSettleGraceQuiet（180s）。
	SettleGraceQuiet time.Duration
	// SettleGraceCap 是宽限层的总扣留上限：扣住起超过该时长必放行。
	// 0 表示用 DefaultSettleGraceCap（30min）。
	SettleGraceCap time.Duration
}

// DefaultEmptyBackoffFloor 是 empty 回合在 Pi 退避窗口内的默认最小等待：
// Pi 的内置 auto_retry 退避档位最高 30s，加 5s 余量确保「等过 Pi 这一档」。
const DefaultEmptyBackoffFloor = 35 * time.Second

// EmptyRetryLimit 是 empty 回合的重试上限（扩容 A：有界 ≤3 次）。
// 与 cfg.Attempts 取小：显式配更小的预算时以配置为准。
const EmptyRetryLimit = 3

// migrateContinueBackoffWindow 是「刚发生迁移 continue 注入」的有效窗口：
// 迁移接管后的头一个 empty 回合，Pi 往往还在原退避里，按退避期处理。
const migrateContinueBackoffWindow = 5 * time.Minute

// DefaultSettleGraceQuiet 是宽限层默认静默窗：180s 无 session/update
// 即认定 agent 已真正收尾，放行扣住的响应。须大于 pi-acp settleFallback
// 的 2s 误发窗与 pi auto_retry 的退避档（最高 30s），又远小于 codeg 的
// idle timeout 1800s。
const DefaultSettleGraceQuiet = 180 * time.Second

// DefaultSettleGraceCap 是宽限层默认总扣留上限：30min。codeg idle
// timeout 为 1800s，扣满上限放行时仍能让 codeg 正常关回合。
const DefaultSettleGraceCap = 30 * time.Minute

// settleGraceCancelWait 是宽限层在 session/cancel 后等终局信号的上限：
// cancel 转发后至多再等该时长，终局信号（running=false）未到即放行。
const settleGraceCancelWait = 5 * time.Second

// settleQuiet 返回生效的宽限层静默窗。
func (c TurnRetryConfig) settleQuiet() time.Duration {
	if c.SettleGraceQuiet > 0 {
		return c.SettleGraceQuiet
	}
	return DefaultSettleGraceQuiet
}

// settleCap 返回生效的宽限层总扣留上限。
func (c TurnRetryConfig) settleCap() time.Duration {
	if c.SettleGraceCap > 0 {
		return c.SettleGraceCap
	}
	return DefaultSettleGraceCap
}

// DefaultTurnRetryConfig 是默认预算：初始 120s（对齐 504 响应体的
// retry_after=120），倍数 2，上限 480s，最多 3 次；确定性抖动下总等待
// 672–1008 秒（期望 840 秒）。codeg 的 idle timeout 已调到 1800s，
// 3 次退避 + 4 个 turn 各自的运行时间仍在窗内。
func DefaultTurnRetryConfig() TurnRetryConfig {
	return TurnRetryConfig{
		Attempts:          3,
		BaseDelay:         120 * time.Second,
		MaxDelay:          480 * time.Second,
		EmptyBackoffFloor: DefaultEmptyBackoffFloor,
		SettleGraceQuiet:  DefaultSettleGraceQuiet,
		SettleGraceCap:    DefaultSettleGraceCap,
	}
}

// emptyBackoffFloor 返回生效的 empty 退避下限。
func (c TurnRetryConfig) emptyBackoffFloor() time.Duration {
	if c.EmptyBackoffFloor > 0 {
		return c.EmptyBackoffFloor
	}
	return DefaultEmptyBackoffFloor
}

// TurnRetryConfigFromEnv 从 BRIDGE_TURN_RETRY_* 读预算（沿用 BRIDGE_* 风格）。
// BRIDGE_TURN_RETRY_ATTEMPTS：最大重试次数，默认 3，0 关闭，上限 10。
// BRIDGE_TURN_RETRY_BASE_DELAY：初始退避，默认 120s（"120s"/"2m" 或纯秒数）。
// BRIDGE_TURN_RETRY_MAX_DELAY：单次退避上限，默认 480s（格式同上）。
// BRIDGE_TURN_RETRY_EMPTY_FLOOR：empty 回合在 Pi 退避窗口内的最小等待，
// 默认 35s（扩容 A）。
// BRIDGE_SETTLE_GRACE_QUIET：settle 宽限层静默窗，默认 180s
// （"180s"/"3m" 或纯秒数）；非法值退回默认。
// BRIDGE_SETTLE_GRACE_CAP：settle 宽限层总扣留上限，默认 30min
// （"30m" 或纯秒数）；非法值退回默认。
// 非法值退回默认值，不致命。
func TurnRetryConfigFromEnv(getenv func(string) (string, bool)) TurnRetryConfig {
	cfg := DefaultTurnRetryConfig()
	if getenv == nil {
		return cfg
	}
	if v, ok := getenv("BRIDGE_TURN_RETRY_ATTEMPTS"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			cfg.Attempts = n
		}
	}
	if v, ok := getenv("BRIDGE_TURN_RETRY_BASE_DELAY"); ok {
		if d, ok := parseRetryDelay(v); ok {
			cfg.BaseDelay = d
		}
	}
	if v, ok := getenv("BRIDGE_TURN_RETRY_MAX_DELAY"); ok {
		if d, ok := parseRetryDelay(v); ok {
			cfg.MaxDelay = d
		}
	}
	if v, ok := getenv("BRIDGE_TURN_RETRY_EMPTY_FLOOR"); ok {
		if d, ok := parseRetryDelay(v); ok {
			cfg.EmptyBackoffFloor = d
		}
	}
	if cfg.EmptyBackoffFloor <= 0 {
		cfg.EmptyBackoffFloor = DefaultEmptyBackoffFloor
	}
	if cfg.Attempts < 0 {
		cfg.Attempts = 0
	}
	if cfg.Attempts > 10 {
		cfg.Attempts = 10
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = DefaultTurnRetryConfig().BaseDelay
	}
	if v, ok := getenv("BRIDGE_SETTLE_GRACE_QUIET"); ok {
		if d, ok := parseRetryDelay(v); ok {
			cfg.SettleGraceQuiet = d
		}
	}
	if v, ok := getenv("BRIDGE_SETTLE_GRACE_CAP"); ok {
		if d, ok := parseRetryDelay(v); ok {
			cfg.SettleGraceCap = d
		}
	}
	if cfg.SettleGraceQuiet <= 0 {
		cfg.SettleGraceQuiet = DefaultSettleGraceQuiet
	}
	if cfg.SettleGraceCap <= 0 {
		cfg.SettleGraceCap = DefaultSettleGraceCap
	}
	if cfg.MaxDelay < cfg.BaseDelay {
		cfg.MaxDelay = cfg.BaseDelay
	}
	return cfg
}

// parseRetryDelay 解析 "120s"/"2m" 或纯秒数 "120"。
func parseRetryDelay(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d, true
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return time.Duration(n) * time.Second, true
	}
	return 0, false
}

var (
	// retryableCodeRe：明确的瞬时/过载状态码。529（Claude overloaded）
	// 不在这里，由下面的 overloaded 关键词覆盖；500/408 是 D 收敛新增
	// （Omnara 把全部 ≥500 归为供应商不可用；408 与 504 同族），409 不加
	// （agent/codeg 语境里常是会话绑定冲突等状态冲突）。
	// 状态码前一位不能是字母/数字/下划线/逗号/点："1,504"/"1504"/
	// "2.504" 里的 504 是千分位/版本号，不是 HTTP 状态码（2026-11-27
	// ce3fce98 的 "1,504 instruments" 曾被误认成 HTTP 504）。
	// RE2 没有 lookbehind，用 (?:^|[^\w,.]) 前缀 + 子组取码。
	retryableCodeRe = regexp.MustCompile(`(?:^|[^\w,.])(408|429|500|502|503|504)\b`)
	// nonRetryableCodeRe：客户端确定性错误。出现时只要没有可重试码就不重试；
	// 402 是 D 收敛新增（计费/用量问题，重试无意义且可能继续扣费）。
	nonRetryableCodeRe = regexp.MustCompile(`(?:^|[^\w,.])(400|401|402|403|404|422)\b`)
	// retryableKeywordRe：状态码之外的过载/网关超时表述。
	// overloaded 要整词：CLAUDE_CODE_OVERLOADED_RETRY 这样的变量名里
	// 也含 OVERLOADED（2026-11-27 cb851f84 的正常 turn 曾被误认）。
	retryableKeywordRe = regexp.MustCompile(`(?i)\boverloaded\b|gateway\s*time-?out|service unavailable|too many requests|rate[ _-]?limit`)
	// contextWindowVetoRe：上下文耗尽信号（D §3.1 否决规则）。命中时即使
	// 同时含 504/429 也不重试——输入本身有问题，重试也不会变。
	contextWindowVetoRe = regexp.MustCompile(`(?i)context\s+window|context\s+length|maximum\s+context|prompt\s+too\s+long|input\s+too\s+long|token\s+limit|exceeds[^.\n]{0,60}context`)
	// payloadTooLargeRe：413（payload_too_large），与上下文耗尽同属否决。
	payloadTooLargeRe = regexp.MustCompile(`\b413\b`)
	// budgetExhaustedRe：预算/配额/点数耗尽语义（F §4.3(a)，对标 OpenSail
	// 的 BudgetExhaustedError）。只认“耗尽语义”——budget/quota/credit
	// 附近 50 字符内有 exhausted/exceeded/depleted/insufficient 等词，
	// 或 insufficient_quota 这类下划线 token；裸提 budget/quota/credit
	// 不算，避免任务文本里的正常讨论被误判。
	budgetExhaustedRe = regexp.MustCompile(`(?i)(budget|quota|credits?)\b[^.\n]{0,50}\b(exhausted|exceeded|depleted|insufficient|over\s+limit|ran\s+out|out\s+of|no\s+longer)\b|\b(exhausted|exceeded|depleted|insufficient|out\s+of)\b[^.\n]{0,50}\b(budget|quota|credits?)\b|insufficient[_-]?quota|insufficient[_-]?credits?|quota[_-]?exceeded|budget[_-]?exceeded|credit[_-]?exceeded`)
	// silentGatewayCodeRe：L4 的 end_turn 零产出路径只认这四个瞬断码
	// （429/502/503/504）。500/408 仍只走 rejected/error 的旧路径：门面
	// 网关把上游故障统一翻成 502/503/504，裸 500 更可能是 agent 侧 bug，
	// 零产出时重试风险大于收益。
	silentGatewayCodeRe = regexp.MustCompile(`(?:^|[^\w,.])(429|502|503|504)\b`)
	// retryMarkerRe：pi-acp 适配器把 pi 的 auto_retry_start / auto_retry_end
	// 翻成 agent_message_chunk 文本（pi-acp-pkg.cjs 的 formatAutoRetryMessage
	// 与 "Retry finished, resuming."），是「本 turn 里发生过供应商瞬断重试」
	// 最直接的证据。
	retryMarkerRe = regexp.MustCompile(`(?i)retrying\s*\(\s*(?:attempt\s*)?\d+\s*/|retry\s+finished\b`)
	// providerEvidenceRe 在 ACP 行流里找 L4 证据片段（agent 文本、适配器
	// 状态提示、以及 response 的 error.message）。工具输出也在扫描范围内，
	// 但那种 turn 有 tool_call（sawToolCall），L4 判定不会触发。
	providerEvidenceRe = regexp.MustCompile(`(?i)(?:^|[^\w,.])(?:429|502|503|504)\b|\boverloaded\b|retrying\s*\(\s*(?:attempt\s*)?\d+\s*/|retry\s+finished\b`)
	// providerNoticeLineRe：适配器在供应商瞬断时输出的「状态提示」行。
	// 这些行不算实质产出（否则 pi 式序列「Retrying ×N → end_turn 零产出」
	// 会因为提示文本非空而永远不触发）。判定从严：只认行首的重试标记 /
	// "Retry finished"/"API Error: <code>"，正常回复里提到 503 不会命中。
	providerNoticeLineRe = regexp.MustCompile(`(?i)^(?:retrying\s*\(|retry\s+finished\b|api\s+error\s*:\s*(?:429|500|502|503|504)\b|(?:429|500|502|503|504)\s+[a-z]|queued\s+message\b|starting\s+queued\s+message\b)`)
	// retryAfterRe：errText 里机会性出现的 retry_after/retry-after 秒数
	// （D §3.3）。acp-remote 看不到 HTTP 响应头，这是唯一通道。
	retryAfterRe = regexp.MustCompile(`(?i)retry[-_]after\s*[:=]\s*(\d+)`)
)

// 扩容 B（12-04 证据）：两类「上游明确不让继续」的失败——freeblock 通知与
// billing 类 401/402 或明确的计费/配额失败。它们以前都会被归成「不可重试」然后静默放行，
// codeg 只看到 turn 正常结束（end_turn/empty），会话就死了。
const (
	// ProviderFatalFreeblock：网关 freeblock 通知（HTTP 200 正常返回）。
	ProviderFatalFreeblock = "provider_freeblock"
	// ProviderFatalBilling：上游鉴权或计费/配额类确定性失败。
	ProviderFatalBilling = "provider_billing_blocked"
)

var (
	// freeblockNoticeRe：freeblock 通知的三路判据（任一命中即认）：
	//   - id 前缀 chatcmpl-freeblock（HTTP 200 的 chat completions 形状）；
	//   - model=notice（通知型号，不是真模型）；
	//   - 正文「当前客户端不支持…」。
	freeblockNoticeRe = regexp.MustCompile(`(?i)chatcmpl-freeblock|"model"\s*:\s*"notice"|当前客户端不支持`)
	// An HTTP 403 is not billing evidence. Some providers use it for quota
	// failures, but it is also the credential broker's authorization response.
	billingStatusRe    = regexp.MustCompile(`(?i)(?:api\s+error\s*:\s*|status(?:_code)?["']?\s*[:=]\s*)(401|402)\b|\b(?:401\s+unauthorized|402\s+payment\s+required)\b`)
	billingKeywordRe   = regexp.MustCompile(`(?i)insufficient[_-]?quota|insufficient[_-]?credits?|payment\s+required|\bbilling\b[^.\n]{0,40}\b(?:required|blocked|disabled|error|failed|issue|exhausted)\b`)
	repoNotAllowedRe   = regexp.MustCompile(`(?i)\brepo[-_]not[-_]allowed\b`)
	forbiddenStatusRe  = regexp.MustCompile(`\b403\b`)
	permissionDeniedRe = regexp.MustCompile(`(?i)\b(?:(?:permission|access)[_ -]denied|insufficient[_ -](?:permissions?|scope)|not[_ -]authorized|scope[_ -]exceeded|protected[_ -]ref)\b`)
)

// ClassifyProviderFatal 判断一段文本是否属于「可见 fatal」类上游失败，返回
// 分类码（空串=不是）。判定只看文本，不改变 turn 级重试判定（重试判定仍然
// 认 401/402/403 为不可重试）；显形与停止重试循环由调用方做。
func ClassifyProviderFatal(text string) (string, bool) {
	if strings.TrimSpace(text) == "" {
		return "", false
	}
	if freeblockNoticeRe.MatchString(text) {
		return ProviderFatalFreeblock, true
	}
	if billingStatusRe.MatchString(text) {
		return ProviderFatalBilling, true
	}
	// A permission denial can mention billing (e.g. denied access to billing
	// settings). Keep the original error instead of synthesizing a fatal notice.
	if billingKeywordRe.MatchString(text) && !repoNotAllowedRe.MatchString(text) &&
		!(forbiddenStatusRe.MatchString(text) && permissionDeniedRe.MatchString(text)) {
		return ProviderFatalBilling, true
	}
	return "", false
}

// providerFatalNotice 拼发给 codeg 的可见错误文本（agent_message_chunk）。
func providerFatalNotice(sessionID, code string) []byte {
	reason := "上游返回确定性失败，重试无意义"
	switch code {
	case ProviderFatalFreeblock:
		reason = "上游网关 freeblock（HTTP 200 通知：model=notice / chatcmpl-freeblock / 当前客户端不支持），本回合无法继续；请更换模型或升级客户端后重发"
	case ProviderFatalBilling:
		reason = "上游鉴权或计费/配额失败，自动重试无意义且可能继续扣费；请检查凭据、余额或配额后重发"
	}
	return AgentMessageChunk(sessionID, fmt.Sprintf("会话中断 (error_code=%s): %s", code, reason))
}

// end_turn 文本里才认的明确 504 信号（严格版，见 isEndTurn504Text）：
//   - "API Error: 504"（Claude 式错误前缀）；
//   - origin_gateway_timeout（Cloudflare error_name）；
//   - 504 与 gateway time-out 在 120 字符内相邻（Cloudflare 标题
//     "Error 504: Gateway time-out" / "504 Gateway Time-out"）。
//
// 裸 "504"、"1,504"、"overloaded"、单独的 "gateway time-out"
// 都不算——正常 turn 的文本里常出现这些（2026-11-27 ce3fce98 的
// "1,504 instruments"、cb851f84 的 CLAUDE_CODE_OVERLOADED_RETRY）。
var (
	endTurnAPIError504Re = regexp.MustCompile(`(?i)api\s+error:\s*504\b`)
	endTurnOriginGwRe    = regexp.MustCompile(`(?i)origin_gateway_timeout`)
	endTurn504NearGwRe   = regexp.MustCompile(`(?i)504[\s\S]{0,120}?gateway\s*time-?out|gateway\s*time-?out[\s\S]{0,120}?504`)
)

// isEndTurn504Text 判断 end_turn 的 agent 文本是否含明确的 504 错误信号。
// 只看 agent 文本（调用方须传 agent 文本，不要传 combined）：响应自带
// 的 error.message 不算，见文件头注释。
func isEndTurn504Text(errText string) bool {
	return endTurnAPIError504Re.MatchString(errText) ||
		endTurnOriginGwRe.MatchString(errText) ||
		endTurn504NearGwRe.MatchString(errText)
}

// isSubstantiveAgentText 判断一段 agent 文本是不是「实质产出」。
// 逐行看：去掉空行与适配器的状态提示行（重试标记 / "Retry finished" /
// "API Error: <code>" / 排队提示）后还剩非空内容，才算实质产出。
// 目的：pi 式死亡序列里唯一的「文本」就是
// "Retrying (attempt 1/3, waiting 4s)..." 这类提示，它非空但不是产出。
func isSubstantiveAgentText(text string) bool {
	for _, ln := range strings.Split(text, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if providerNoticeLineRe.MatchString(ln) {
			continue
		}
		return true
	}
	return false
}

// decideSilentEndTurnRetry 判定「end_turn + 零产出 + 供应商瞬断证据」是否
// 重试（L4）。agentText 是本 turn 累积的 agent 文本（否决判定用），
// evidence 是行流里命中的证据片段（判定用）。
//
// 判定顺序与 decideTurnRetry 一致：否决优先（上下文耗尽/413/预算耗尽），
// 然后不重试码（400/401/402/403/404/422）优先于可重试码，最后才是证据
// （429/502/503/504 → overloaded → pi 重试标记）。rule 一律带
// "end_turn_silent_" 前缀，便于日志里与旧路径（end_turn_text_504 / code:503）
// 区分。
func decideSilentEndTurnRetry(agentText, evidence string) turnRetryDecision {
	if strings.TrimSpace(evidence) == "" {
		return turnRetryDecision{rule: "no-signal"}
	}
	for _, s := range []string{agentText, evidence} {
		if contextWindowVetoRe.MatchString(s) {
			return turnRetryDecision{rule: "veto:context-window"}
		}
		if payloadTooLargeRe.MatchString(s) {
			return turnRetryDecision{rule: "veto:payload-too-large"}
		}
		if budgetExhaustedRe.MatchString(s) {
			return turnRetryDecision{rule: "veto:budget-exhausted"}
		}
	}
	if m := nonRetryableCodeRe.FindStringSubmatch(agentText + "\n" + evidence); m != nil {
		return turnRetryDecision{rule: "end_turn_silent_non-retryable:" + m[1]}
	}
	if m := silentGatewayCodeRe.FindStringSubmatch(evidence); m != nil {
		return turnRetryDecision{retry: true, rule: "end_turn_silent_code:" + m[1], cause: "HTTP " + m[1]}
	}
	if retryMarkerRe.MatchString(evidence) {
		return turnRetryDecision{retry: true, rule: "end_turn_silent_retry_marker", cause: "pi 重试标记"}
	}
	if m := retryableKeywordRe.FindString(evidence); m != "" {
		return turnRetryDecision{retry: true, rule: "end_turn_silent_keyword:" + normalizeRetryKeyword(m), cause: m}
	}
	return turnRetryDecision{rule: "no-signal"}
}

// turnRetryDecision 是 turn 级重试的一次判定：是否重试、命中规则、原因文本。
// rule 的取值（结构化日志用，D §5）：code:504、keyword:overloaded、
// retry-after:120、veto:context-window、veto:payload-too-large、
// veto:budget-exhausted、non-retryable:401、no-signal、not-failed。
type turnRetryDecision struct {
	retry bool
	rule  string
	cause string // 可重试原因（"HTTP 504" 或关键词），不可重试时为空
}

// decideTurnRetry 按 D §3.1 的判定顺序给一个已结束的 turn 定性：
//  1. 否决（上下文耗尽 / 413 / 预算耗尽）→ 停；
//  2. 可重试码（429|500|502|503|504|408）→ 重试；
//  3. 不重试码（400|401|402|403|404|422）→ 停；
//  4. 关键词（overloaded|gateway timeout|service unavailable|
//     too many requests|rate limit）→ 重试；
//  5. 其余 → 停（unknown 默认不重试，由 A 层事后兜底）。
//
// 注意：状态码用 FindStringSubmatch 取子组（m[1]），因为
// retryableCodeRe / nonRetryableCodeRe 带 (?:^|[^\w,.]) 前缀守卫，
// FindString 会把前导字符也带回来（" 504"），rule/cause 会多空格。
// end_turn 不走这里（decideTurnRetry 对 end_turn 返回 not-failed），
// 由 IsRetryableTurnFailure / ObserveServerLine 单独处理。
func decideTurnRetry(stopReason, errText string) turnRetryDecision {
	switch stopReason {
	case "rejected", "error":
	default:
		return turnRetryDecision{rule: "not-failed"}
	}
	if contextWindowVetoRe.MatchString(errText) {
		return turnRetryDecision{rule: "veto:context-window"}
	}
	if payloadTooLargeRe.MatchString(errText) {
		return turnRetryDecision{rule: "veto:payload-too-large"}
	}
	if budgetExhaustedRe.MatchString(errText) {
		return turnRetryDecision{rule: "veto:budget-exhausted"}
	}
	if m := retryableCodeRe.FindStringSubmatch(errText); m != nil {
		return turnRetryDecision{retry: true, rule: "code:" + m[1], cause: "HTTP " + m[1]}
	}
	if m := nonRetryableCodeRe.FindStringSubmatch(errText); m != nil {
		return turnRetryDecision{rule: "non-retryable:" + m[1]}
	}
	if m := retryableKeywordRe.FindString(errText); m != "" {
		return turnRetryDecision{retry: true, rule: "keyword:" + normalizeRetryKeyword(m), cause: m}
	}
	return turnRetryDecision{rule: "no-signal"}
}

// normalizeRetryKeyword 把命中的关键词统一成小写空格形式，供 rule= 用。
func normalizeRetryKeyword(m string) string {
	m = strings.ToLower(m)
	m = strings.ReplaceAll(m, "-", " ")
	return strings.Join(strings.Fields(m), " ")
}

// IsRetryableTurnFailure 判断一个已结束的 turn 是否值得重试。
//
// stopReason 为 "rejected"/"error"（turn 失败）时按 decideTurnRetry
// 判定（否决优先于可重试码）；"cancelled" 等一律不重试。
// 例外：stopReason 为 "end_turn" 时，只有 agent 文本含明确的 504 错误
// 信号才重试（isEndTurn504Text，Step 7，live 已证实）；此时调用方应
// 保证 errText 就是 agent 文本（ObserveServerLine 对 end_turn 传
// agent 文本，不传 combined）。
func IsRetryableTurnFailure(stopReason, errText string) bool {
	if stopReason == "end_turn" {
		return isEndTurn504Text(errText)
	}
	return decideTurnRetry(stopReason, errText).retry
}

// RetryableCause 返回 errText 里命中的可重试原因（"HTTP 504" 或关键词），
// 用于日志与"继续"prompt；空表示不可重试。
//
// stopReason 决定用哪套信号，必须与 IsRetryableTurnFailure 的判定一致
// （调用方须传判定用的同一份文本：end_turn 传 agent 文本，其余传
// combined）：
//   - end_turn：只有 isEndTurn504Text 的明确 504 信号才有 cause；
//   - rejected/error：与 decideTurnRetry 同一套判定（否决时 cause 为空）；
//   - 其余 stopReason 一律无 cause。
//
// isEndTurn504Text 的兜底（裸 origin_gateway_timeout）只在 end_turn 分支
// 有效；以前不分 stopReason 地调用，会在 error turn 上写出
// "cause=HTTP 504 + retryable=false" 的自相矛盾日志（2026-11-27 探针 5）。
func RetryableCause(stopReason, errText string) string {
	switch stopReason {
	case "end_turn":
		if isEndTurn504Text(errText) {
			return "HTTP 504"
		}
		return ""
	case "rejected", "error":
		return decideTurnRetry(stopReason, errText).cause
	default:
		return ""
	}
}

// deterministicTurnBackoff 返回第 attempt 次（从 1 计）重试的等待时长
// （D §3.2/§3.4：Omnara 式确定性抖动；不改 internal/session.Backoff，
// 传输层 WS 重连的 full-jitter 不动）。
//
// 标称值 min(cap, base·2^(attempt-1))，再乘 80–120% 的确定性抖动：
// 百分比由 FNV-1a(sessionID:attempt) 决定，同一会话同一 attempt 永远算出
// 同一等待时长，可复现、可单测、可从日志复核。默认 120s/480s 时等待区间
// 为第 1 次 96–144 秒、第 2 次 192–288 秒、第 3 次 384–576 秒，
// 总计 672–1008 秒，仍在 idle 1800 秒窗内。
func deterministicTurnBackoff(base, cap time.Duration, attempt int, sessionID string) time.Duration {
	if base <= 0 {
		base = DefaultTurnRetryConfig().BaseDelay
	}
	if cap < base {
		cap = base
	}
	if attempt < 1 {
		attempt = 1
	}
	nominal := base
	for i := 1; i < attempt; i++ {
		if nominal >= cap {
			nominal = cap
			break
		}
		nominal *= 2
		if nominal > cap {
			nominal = cap
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(sessionID + ":" + strconv.Itoa(attempt)))
	pct := 80 + int(h.Sum32()%41) // 80–120
	return nominal * time.Duration(pct) / 100
}

// parseRetryAfterSeconds 从判定用 errText 里机会性解析 retry_after /
// retry-after 的秒数（D §3.3）。命中率预计很低（Claude 的 "API Error:
// 504" 文本通常不带这字段），但零成本；找不到时返回 false。
func parseRetryAfterSeconds(errText string) (int64, bool) {
	m := retryAfterRe.FindStringSubmatch(errText)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// computeRetryDelay 算本次重试的等待时长与最终 rule：先取确定性退避，
// errText 里的 retry_after 若更大则取大者，但封顶 MaxDelay（D §3.3；
// Omnara 对 Retry-After 不设上限，bridge 必须封顶，否则一次
// retry_after=3600 会直接撑爆 idle 1800 秒窗口）。
// 只有 retry_after 真正决定了等待时长时 rule 才写成 retry-after:<秒>，
// 否则保持判定本身的 rule（code:504 / keyword:overloaded）。
func computeRetryDelay(cfg TurnRetryConfig, attempt int, sessionID, errText string, dec turnRetryDecision) (time.Duration, string) {
	delay := deterministicTurnBackoff(cfg.BaseDelay, cfg.MaxDelay, attempt, sessionID)
	rule := dec.rule
	if secs, ok := parseRetryAfterSeconds(errText); ok {
		eff := time.Duration(secs) * time.Second
		if eff > cfg.MaxDelay {
			eff = cfg.MaxDelay
		}
		if eff > delay {
			delay = eff
			rule = "retry-after:" + strconv.FormatInt(int64(eff/time.Second), 10)
		}
	}
	return delay, rule
}

// errTextCap 是每 turn 累积的 agent 文本上限：只用来找错误信号，不必全留。
const errTextCap = 16 << 10

// turnRetryIDPrefix 是注入的“继续”prompt 的请求 id 前缀：
// 响应 id 带此前缀的就是重试 turn 的响应，转发给 codeg 时要改回原 prompt id。
const turnRetryIDPrefix = "bridge-turn-retry-"

// continuePromptText 是“继续”prompt 的正文：语义是“从停下的地方继续”，
// 不是原样重放原 prompt，避免重复副作用；agent 上下文里已有失败记录，
// 它自己知道做到哪了。
func continuePromptText(cause string) string {
	if cause == "" {
		cause = "网关错误"
	}
	return fmt.Sprintf("上一个 turn 因网关错误（%s）未能完成。请从停下的地方继续完成任务，不要从头重做已完成的工作；已写入磁盘的内容以磁盘现状为准。", cause)
}

// silentLengthCause is the retry cause used when a silent end_turn is
// confirmed by the pi session-file tail as stopReason=length.
const silentLengthCause = "silent_length_end_turn"

// silentLengthContinuePromptText is the one-shot self-heal prompt for a
// silent length end_turn: checkpoint existing work first, forbid whole-file
// reads, and split the remaining work into small pieces.
func silentLengthContinuePromptText() string {
	return "上一个 turn 因输出上限被截断（stopReason=length），没有产生任何实质回复。请按以下顺序继续，不要从头重做：\n" +
		"1. 先 checkpoint-push 已有工作：检查 git status，提交并推送当前分支上已完成的改动（不要丢弃任何已有改动）；\n" +
		"2. 禁止整文件读取（不要 cat/read 整个大文件；用 rg 定位 + sed 小片段读取）；\n" +
		"3. 把剩余工作拆成小块，一步一步完成，每完成一小块就 checkpoint，避免再次撑爆上下文/输出上限。"
}

func silentLengthBlockedText(info sessionfile.TailAssistantInfo, streak int) string {
	return fmt.Sprintf("会话中断 (error_code=silent_length_end_turn): 连续 %d 次收到 end_turn 但最后一条 assistant 无实质文本，且会话文件尾确认 stopReason=length（output_tokens=%d）。已停止自动继续；请先压缩上下文或降低推理档，保存并 checkpoint-push 已完成后重发。",
		streak, info.OutputTokens)
}

func silentLengthTailUnknownText(reason string) string {
	if strings.TrimSpace(reason) == "" {
		reason = "unknown"
	}
	return fmt.Sprintf("会话提示 (error_code=silent_length_tail_unknown): end_turn 后没有实质文本，但无法读取 pi 会话文件尾确认 stopReason（%s）；按 UNKNOWN 处理，不自动继续、不当作正常完成。", reason)
}

// UnknownNoticeText 是 unknown 通知（A §3.6）：上一次执行在传输中断时
// 丢失联系，以下命令可能已经执行、结果未知。无清单时返回 ""，
// 调用方此时用 continuePromptText 的原有文案，不做任何改动（防回归）。
//
// 清单取自 transcript 尾部未闭合的 turn，可能不全——文本里写明这一点，
// agent 自查的第一步就是先读全 transcript 尾部再动手。
func UnknownNoticeText(items []string) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("上一次执行在传输中断时丢失联系，以下命令**可能已经执行、结果未知**，请勿直接重做：")
	for _, it := range items {
		b.WriteString("\n- " + it)
	}
	b.WriteString("\n（清单取自 transcript 尾部未闭合的 turn，截至最后可见帧，可能不全；请先读全 transcript 尾部再动手。）")
	b.WriteString("请先只读核查（`git status`、相关文件是否存在与内容、相关进程是否还在），然后如实报告：哪些已完成、哪些未完成、哪些无法确认；只对确认未完成的做下一步；对无法确认的，说明你是怎么判断的，不要猜。")
	b.WriteString(" destructive 命令（删除、覆盖、提交、推送、部署）禁止在 unknown 状态下凭推测重做，须先报出计划等下一条指令。")
	return b.String()
}

// ContinuePromptTextWithUnknown 是带 unknown 清单的“继续”prompt：
// 有清单时 prompt 首段即 unknown 通知（A §3.6），再接原有继续文案；
// 无清单时与 continuePromptText 完全一致。
func ContinuePromptTextWithUnknown(cause string, unknown []string) string {
	base := continuePromptText(cause)
	if len(unknown) == 0 {
		return base
	}
	return UnknownNoticeText(unknown) + "\n\n" + base
}

// buildContinuePrompt 拼一个 session/prompt 请求行（带换行）。
func buildContinuePrompt(id, sessionID, text string) []byte {
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    []any{map[string]any{"type": "text", "text": text}},
		},
	}
	b, _ := json.Marshal(req)
	return append(b, '\n')
}

// clientRequest 是客户端（codeg）发来的 JSON-RPC 请求。
type clientRequest struct {
	id        string // id 的原始 JSON（如 5 或 "abc"）
	method    string
	sessionID string
}

// parseClientRequest 解析一行客户端 JSON-RPC 请求；通知（无 id）与非 JSON 行返回 false。
func parseClientRequest(line []byte) (clientRequest, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte(`"method"`)) {
		return clientRequest{}, false
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params *struct {
			SessionID string `json:"sessionId"`
		} `json:"params"`
	}
	if json.Unmarshal(trimmed, &msg) != nil || msg.Method == "" || len(msg.ID) == 0 {
		return clientRequest{}, false
	}
	out := clientRequest{id: string(msg.ID), method: msg.Method}
	if msg.Params != nil {
		out.sessionID = msg.Params.SessionID
	}
	return out, true
}

// isClientCancel 判断一行是不是 session/cancel 通知。
func isClientCancel(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte("session/cancel")) {
		return false
	}
	var msg struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(trimmed, &msg) != nil {
		return false
	}
	return msg.Method == "session/cancel"
}

// serverResponse 是服务端（agent）回来的 JSON-RPC 响应。
type serverResponse struct {
	id         string // id 的原始 JSON
	stopReason string // session/prompt result.stopReason
	errMsg     string // JSON-RPC error.message
	sessionID  string // session/new result.sessionId
	hasError   bool
}

// parseServerResponse 解析一行服务端 JSON-RPC 响应；请求/通知/非 JSON 行返回 false。
func parseServerResponse(line []byte) (serverResponse, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' || bytes.Contains(trimmed, []byte(`"method"`)) {
		return serverResponse{}, false
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(trimmed, &msg) != nil || len(msg.ID) == 0 {
		return serverResponse{}, false
	}
	if len(msg.Result) == 0 && msg.Error == nil {
		return serverResponse{}, false
	}
	out := serverResponse{id: string(msg.ID)}
	if msg.Error != nil {
		out.hasError = true
		out.errMsg = msg.Error.Message
	}
	if len(msg.Result) > 0 {
		var res struct {
			StopReason string `json:"stopReason"`
			SessionID  string `json:"sessionId"`
		}
		if json.Unmarshal(msg.Result, &res) == nil {
			out.stopReason = res.StopReason
			out.sessionID = res.SessionID
		}
	}
	return out, true
}

// parseAgentMessageChunk 从 session/update 通知里取 agent_message_chunk 的文本。
// 只有 agent 自己发出的消息文本参与可重试判定：工具输出（tool_call_update
// 里也可能含 "504" 字样）不算，避免假阳性。
func parseAgentMessageChunk(line []byte) (string, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte("agent_message_chunk")) {
		return "", false
	}
	var msg struct {
		Method string `json:"method"`
		Params *struct {
			Update *struct {
				SessionUpdate string `json:"sessionUpdate"`
				Content       *struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"update"`
		} `json:"params"`
	}
	if json.Unmarshal(trimmed, &msg) != nil || msg.Method != "session/update" ||
		msg.Params == nil || msg.Params.Update == nil {
		return "", false
	}
	if msg.Params.Update.SessionUpdate != "agent_message_chunk" {
		return "", false
	}
	c := msg.Params.Update.Content
	if c == nil || c.Type != "text" {
		return "", false
	}
	return c.Text, true
}

// TurnRetrier 是 turn 级重试的状态机：
// - ObserveClientLine 看 codeg 发来的行：记 prompt 请求 id/sessionId，
// cancel 或新 prompt 到达时放弃待重试并放行扣住的响应。
// - ObserveServerLine 看 agent 回来的行：累积 agent 文本；prompt 响应
// 可重试时扣住它并按退避排期注入“继续”prompt，否则原样放行；
// 重试 turn 的响应成功/不可重试时改回原 id 再放行。
//
// 注入靠 inject 回调把请求行追加到 stdin 日志（Input.Append）：stdin
// 发送协程会把它发给远端；断线重连时按已确认偏移续发，不会重复提交。
// 所有方法对 nil 接收者安全（未启用时直接放行）。
type TurnRetrier struct {
	cfg    TurnRetryConfig
	logf   func(string, ...any)
	inject func([]byte)

	mu            sync.Mutex
	promptID      string            // 原 prompt 请求 id（原始 JSON）
	sessionID     string            // 当前会话 id
	traceID       string            // run 级 trace：决策日志带 trace=，便于按 run 归因
	pendingMethod map[string]string // 请求 id 原始 JSON -> method（只记 session/prompt 与 session/new）
	errText       strings.Builder   // 本 turn 累积的 agent 文本
	// L4：end_turn 零产出判定的 turn 内状态，每个 turn 开头/注入重试时重置。
	evidence                 strings.Builder // 本 turn 命中的供应商瞬断证据片段（429/502/503/504/overloaded/重试标记）
	sawToolCall              bool            // 本 turn 是否出现过 tool_call（实质产出）
	sawText                  bool            // 本 turn 是否出现过实质 agent 文本（实质产出）
	sawTextAfterTool         bool            // 最后一次 tool_call 之后是否出现过实质 agent 文本
	sawAgentText             bool
	silentLengthStreak       int // 本轮 prompt 连续确认 silent length 的次数
	localCwd                 string
	silentLengthProbe        func(sessionID string) (sessionfile.TailAssistantInfo, string, string)
	onSilentLengthBlocked    func(sessionID, detail string)
	usageSession             string
	contextUsed, contextSize int64
	attempts                 int    // 当前 prompt 已注入的重试次数
	held                     []byte // 扣住的 rejected 响应（重试排期中）
	heldID                   string // 扣住的响应的 id（原始 JSON）：注入 id 时放行要改回原 prompt id
	retryCause               string // 本次重试的原因
	timer                    *time.Timer
	gen                      int // 代际：每次放弃/新 prompt +1，过期定时器靠它认出自己已失效
	// migrateContinueAt 是最近一次迁移 continue 注入的时间（零值=从未注入）。
	// 扩容 A：注入后的头一个 empty 回合按「Pi 还在退避」处理，continue 前
	// 至少等 EmptyBackoffFloor，不要立刻再撞一次 empty。
	migrateContinueAt time.Time
	// providerFatal 是本 turn 识别出的「可见 fatal」分类（freeblock / billing，
	// 扩容 B）。非空时停止重试循环，并把可见错误文本发给 codeg，不得以
	// end_turn/empty 静默收尾。
	providerFatal   string
	fatalNoticeSent bool // 本 turn 已发过可见 fatal 文本（防重）
	// unknown 是已接受命令中断后的未闭合 tool_call 清单（A §3.6）：
	// 注入“继续”prompt 时首段即 unknown 通知。由 acp-remote 在首个
	// prompt 到达时从 ledger 读入；为空时注入文案与原来完全一致。
	unknown []string
	// onBeforeInject 在注入排期前调用：返回 false 即否决本次注入
	//（例如该 dispatch 已有完成收据），原响应直接放行。回调在状态机
	// 锁内调用，不得再调 TurnRetrier 的方法。
	onBeforeInject func(attempt int) bool
	// onRetryScheduled 在注入排期成功后调用（attempt 为本次次数）：
	// 调用方据此把 turn_retry 事件落盘。同样在锁内调用。
	onRetryScheduled func(attempt int, cause string)
	// resumePending 是迁移后补 continue prompt 的请求 id -> 原 prompt id。
	// 与 turn_retry 的预算无关（迁移不是重试），即使 Attempts=0 也要能改回
	// 原 id，否则 codeg 等不到那条 prompt 的响应。
	resumePending map[string]string
	// --- settle 宽限层（第二层防御，2026-12-06）---
	// 状态随 TurnRetrier 生命周期存活：TurnRetryWriter 与 TurnRetrier 都在
	// pump 的 serve 重连/迁移之外（acp-remote 复用同一 writer），故扣留期
	// 断线重连或迁移接管时状态不丢、不重复放行（见各释放路径的恰好一次
	// 清除）。graceHeld 与重试的 held 互斥（触发条件要求 tool_call≥1，
	// L4/empty 重试要求零产出），同一时刻至多一个非空。
	sawPiRetryMeta  bool      // 本 turn 出现过 _meta.piAcp 重试字段证据
	graceHeld       []byte    // 宽限层扣住的 session/prompt 响应（原行）
	graceHeldID     string    // 扣住响应的请求 id（原始 JSON）
	graceOrigID     string    // 扣住时对应的原 prompt id（注入 id 时改回它）
	graceStart      time.Time // 扣留开始时刻（nowFn）
	graceLastUpdate time.Time // 最后一条 session/update 到达时刻（nowFn）
	graceCancelAt   time.Time // 扣留期收到 session/cancel 的时刻（零值=未收到）
	graceGen        int       // 宽限代际：每次扣留/放行/丢弃 +1，过期定时器靠它失效
	graceTimer      settleTimer
	graceReady      []byte // 定时器已放行但 emit 未设时暂存、待下次 Observe/Flush 带出
	graceErrPath    bool   // 错误路径扣留（2026-12-07 假关修复）：本次扣住的是 error/rejected 结算；终局行对它不可信，只刷新静默窗
	// nowFn/afterFunc 是宽限层时钟注入点（默认真实时钟/AfterFunc）；
	// 测试用 fake clock 确定性推进，生产路径不变。重试定时器不走这里。
	nowFn     func() time.Time
	afterFunc func(time.Duration, func()) settleTimer
	// emitDownstream 由 TurnRetryWriter 在构造时注册：定时器放行时把扣住的
	// 响应直接写到下游（writer 的输出端），避免等下一帧才放行。
	emitDownstream func([]byte)

	// 7414 心跳工具状态：当前未闭合工具、开始时刻、waiting_token、数据面进展。
	// 状态在 ACP 行观察器内维护，心跳协程只做短锁快照，不阻塞。
	curToolID     string
	curToolTitle  string
	curToolStart  time.Time
	waitingToken  string
	lastServerAt  time.Time
	lastProgress  time.Time
	lastHeartbeat time.Time
}

// settleTimer 是宽限层单一定时器的句柄（*time.Timer 与测试 fake timer 共同满足）。
type settleTimer interface{ Stop() bool }

// NewTurnRetrier 构造重试器。logf 为 nil 时不打日志；inject 为 nil 时不注入
// （只做判定，测试用）。
func NewTurnRetrier(cfg TurnRetryConfig, logf func(string, ...any), inject func([]byte)) *TurnRetrier {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if cfg.Attempts <= 0 {
		// 关闭状态也要留一行：否则“一次都没触发”与“根本没开启”无法区分。
		logf("TURN-RETRY-DISABLED attempts=%d", cfg.Attempts)
	} else {
		logf("TURN-RETRY-CONFIG attempts=%d base=%s max=%s", cfg.Attempts, cfg.BaseDelay, cfg.MaxDelay)
	}
	return &TurnRetrier{
		cfg:           cfg,
		logf:          logf,
		inject:        inject,
		pendingMethod: map[string]string{},
		resumePending: map[string]string{},
		nowFn:         time.Now,
		afterFunc: func(d time.Duration, fn func()) settleTimer {
			return time.AfterFunc(d, fn)
		},
	}
}

func (t *TurnRetrier) disabled() bool { return t == nil || t.cfg.Attempts <= 0 }

// SetTraceID 记 run 级 trace（F §4.3(a)，对标 OpenSail 的 X-Tesslate-Run-Id）。
// 设置后 SCHEDULED/SKIP/OUTCOME/INJECT 决策日志都会带 trace=；未设置时不带。
// 由 cmd/acp-remote 在构造后调用（cfg.trace）。
func (t *TurnRetrier) SetTraceID(id string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.traceID = id
	t.mu.Unlock()
}

// SetLocalCwd points the silent-length tail probe at the control-plane
// session directory for this workspace.
func (t *TurnRetrier) SetLocalCwd(cwd string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.localCwd = cwd
	t.mu.Unlock()
}

// SetSilentLengthTailProbe overrides the tail probe (tests/special callers).
// fn returns (info, state, reason) where state is "ok", "length", or "unknown".
func (t *TurnRetrier) SetSilentLengthTailProbe(fn func(sessionID string) (sessionfile.TailAssistantInfo, string, string)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.silentLengthProbe = fn
	t.mu.Unlock()
}

// SetOnSilentLengthBlocked registers the lane-inbox/fatal hook invoked when
// the second consecutive silent length end_turn is confirmed.
func (t *TurnRetrier) SetOnSilentLengthBlocked(fn func(sessionID, detail string)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.onSilentLengthBlocked = fn
	t.mu.Unlock()
}

// SetUnknown 记 unknown 清单：注入“继续”prompt 时首段即 unknown 通知。
// 由 cmd/acp-remote 在首个 prompt 到达时从 ledger 读入；
// 清单为空时注入文案不变。
func (t *TurnRetrier) SetUnknown(items []string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.unknown = append([]string(nil), items...)
	t.mu.Unlock()
}

// SetOnBeforeInject 注册注入前否决回调：返回 false 即否决本次注入，
// 原响应直接放行（例如该 dispatch 已有完成收据时不注入）。
// 回调在状态机锁内调用，不得再调 TurnRetrier 的方法。
func (t *TurnRetrier) SetOnBeforeInject(fn func(attempt int) bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.onBeforeInject = fn
	t.mu.Unlock()
}

// SetOnRetryScheduled 注册注入排期成功回调：调用方据此把 turn_retry
// 事件落盘（A §3.4：落盘先于注入，崩溃后恢复能查到）。
// 回调在状态机锁内调用，不得再调 TurnRetrier 的方法。
func (t *TurnRetrier) SetOnRetryScheduled(fn func(attempt int, cause string)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.onRetryScheduled = fn
	t.mu.Unlock()
}

// RestoreAttempts 从 ledger 恢复已注入次数（A §3.3 L3）：
// 只恢复次数，不恢复 held 响应；重启后的第一次重试视为新 turn 的重试，
// held 为空即不扣响应、直接注入。恢复后的次数计入预算：
// 已达上限时不再注入。n<=0 时不做任何事。
// 注意 v1 按 dispatch 恢复（不是按 turn）：resume 后的首个新 turn
// 会继承已耗尽的预算——宁可少重试一次，不多重试一次。
func (t *TurnRetrier) RestoreAttempts(n int) {
	if t == nil || n <= 0 {
		return
	}
	t.mu.Lock()
	if n > t.attempts {
		t.attempts = n
	}
	t.mu.Unlock()
}

// Attempts 返回当前 prompt 已注入的重试次数（测试与日志用）。
func (t *TurnRetrier) Attempts() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.attempts
}

// resetTurnStateLocked 清空 turn 内观察状态（新 prompt / 注入重试时）。
// 调用方持有 t.mu。
func (t *TurnRetrier) ResumeInterruptedTurn(cause, lastPrompt string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	if t.sessionID == "" || t.promptID == "" {
		t.mu.Unlock()
		return false
	}
	// 迁移接管的是原 prompt：之前若扣着一条失败响应，丢弃它（继续 turn
	// 的响应才是 codeg 要等的东西）。
	t.stopTimerLocked()
	t.held, t.heldID = nil, ""
	// settle 宽限层与迁移 continue 共存时不得重复放行：扣住的响应直接
	// 丢弃不转发（continue turn 的响应改回原 id 后才是 codeg 的答案）。
	t.discardGraceLocked("migrate-resume")
	t.gen++
	t.attempts = 0
	t.retryCause = ""
	t.errText.Reset()
	t.resetTurnStateLocked()
	// 扩容 A：记下迁移 continue 刚注入的时刻。注入后的头一个 empty
	// 回合按「Pi 还在退避」处理，continue 前排到 ≥EmptyBackoffFloor。
	t.migrateContinueAt = time.Now()
	id := turnRetryIDPrefix + "migrate"
	rawID := strconv.Quote(id)
	t.pendingMethod[rawID] = "session/prompt"
	t.resumePending[rawID] = t.promptID
	sid := t.sessionID
	unknown := append([]string(nil), t.unknown...)
	traceSuffix := ""
	if t.traceID != "" {
		traceSuffix = " trace=" + t.traceID
	}
	t.mu.Unlock()

	text := ContinuePromptTextWithUnknown(cause, unknown)
	if p := strings.TrimSpace(lastPrompt); p != "" {
		if len(p) > 2000 {
			p = p[:2000] + "\n…（原文已截断）"
		}
		text += "\n\n原始任务（仅供定位，不要从头重做）：\n" + p
	}
	t.logf("TURN-RETRY-RESUME session=%s cause=%s%s", sid, cause, traceSuffix)
	if t.inject != nil {
		t.inject(buildContinuePrompt(id, sid, text))
	}
	return true
}

// observeResumeResponse 在 turn retry 关闭时也能把迁移 continue 的响应 id
// 改回原 prompt id。
func (t *TurnRetrier) observeResumeResponse(line []byte) []byte {
	resp, ok := parseServerResponse(line)
	if !ok {
		return line
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	orig, ok := t.resumePending[resp.id]
	if !ok {
		return line
	}
	delete(t.resumePending, resp.id)
	if rewritten := rewriteResponseID(line, resp.id, orig); rewritten != nil {
		return rewritten
	}
	return line
}

func (t *TurnRetrier) resetTurnStateLocked() {
	t.evidence.Reset()
	t.sawToolCall = false
	t.sawText = false
	t.sawTextAfterTool = false
	t.sawAgentText = false
	t.sawPiRetryMeta = false
	t.providerFatal = ""
	t.fatalNoticeSent = false
}

// turnInPiAutoRetryBackoffLocked 报告本回合是否落在 Pi 自动重试的退避窗口内
// （扩容 A，12-05 证据）：
//   - 本回合转录里出现 Pi 适配器的重试标记（"Retrying (attempt N/M, waiting Ns)"
//     / "Retry finished, resuming."）：Pi 自己正等退避档重试同一个上游请求；
//   - 或本回合落在上次迁移 continue 注入后的 migrateContinueBackoffWindow 内：
//     刚接手的租约上 Pi 往往还在原退避里。
//
// 这两种情况下立刻注入 continue 只会再撞一次 empty，必须先等过 Pi 的退避档。
// 调用方持有 t.mu。
func (t *TurnRetrier) turnInPiAutoRetryBackoffLocked() bool {
	if retryMarkerRe.MatchString(t.errText.String()) || retryMarkerRe.MatchString(t.evidence.String()) {
		return true
	}
	if !t.migrateContinueAt.IsZero() && time.Since(t.migrateContinueAt) < migrateContinueBackoffWindow {
		return true
	}
	return false
}

// applyEmptyBackoffFloor 把 empty 回合在 Pi 退避窗口内的等待抬到
// cfg.EmptyBackoffFloor（默认 35s，覆盖 Pi 30s 退避档）。不在退避窗口内
// 时原样返回（普通 empty 仍用确定性退避）。
func applyEmptyBackoffFloor(cfg TurnRetryConfig, delay time.Duration, rule string, inPiBackoff bool) (time.Duration, string) {
	if !inPiBackoff {
		return delay, rule
	}
	if floor := cfg.emptyBackoffFloor(); delay < floor {
		return floor, rule + "+pi-backoff-floor"
	}
	return delay, rule
}

// emptyBudgetExhaustedText 是 empty 回合重试预算用尽后的可见错误文本
// （扩容 A：连续 empty 不得以 end_turn/empty 静默收尾）。
func emptyBudgetExhaustedText(attempts int) string {
	return fmt.Sprintf("会话中断 (error_code=empty_turn_exhausted): 连续 %d 次 empty 回合（Pi 自动重试退避窗口内已按 ≥35s 等待）仍无任何产出，已停止自动重试；请检查上游网关/模型状态后重发。", attempts)
}

// surfaceProviderFatalDisabled 是 turn 重试关闭（Attempts=0）时的显形路径：
// 识别到 freeblock/billing 类可见 fatal 时，在行前插一条可见错误文本。
// 本会话已显形过时返回 nil（防重）。
func (t *TurnRetrier) surfaceProviderFatalDisabled(line []byte) []byte {
	text := string(line)
	if chunk, ok := parseAgentMessageChunk(line); ok {
		text = chunk
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fatalNoticeSent {
		return nil
	}
	code, ok := ClassifyProviderFatal(text)
	if !ok {
		return nil
	}
	t.providerFatal = code
	t.fatalNoticeSent = true
	t.logf("TURN-RETRY-VISIBLE-ERROR code=%s session=%s（turn 重试关闭，仍显形）", code, t.sessionID)
	return append(providerFatalNotice(t.sessionID, code), line...)
}

// detectProviderFatalLocked 识别这一行是否带「可见 fatal」信号（扩容 B）：
// freeblock 通知或鉴权/计费/配额失败。首次命中时返回要写给 codeg 的
// 可见错误文本（可能带上已扣住的响应，避免 codeg 等不到响应）并在内部
// 停掉重试循环；其余情况返回 nil。调用方持有 t.mu。
func (t *TurnRetrier) detectProviderFatalLocked(raw []byte, text string) []byte {
	if t.providerFatal != "" {
		return nil
	}
	code, ok := ClassifyProviderFatal(text)
	if !ok {
		code, ok = ClassifyProviderFatal(string(raw))
	}
	if !ok {
		return nil
	}
	t.providerFatal = code
	out := providerFatalNotice(t.sessionID, code)
	if !t.fatalNoticeSent {
		t.fatalNoticeSent = true
		t.logf("TURN-RETRY-VISIBLE-ERROR code=%s session=%s attempts=%d（freeblock/billing 显形，停止重试循环）",
			code, t.sessionID, t.attempts)
	}
	// 停止重试循环：停定时器、作废已排期的注入、把扣住的响应放行，
	// 不把会话拖到「end_turn/empty 静默结束」。
	t.stopTimerLocked()
	t.gen++
	if held := t.takeHeldLocked(); held != nil {
		return append(out, held...)
	}
	return out
}

// observeToolStateLocked 从 ACP 行流维护当前工具状态（与 dispatch.InspectTranscript
// / lanelledger 的工具语义一致）：tool_call 打开，tool_call_update 终态 /
// tool_result / turn_end / 新 prompt 关闭。即使 TurnRetrier 关闭也执行，
// 这样心跳里的当前工具不依赖重试配置。调用方持有 t.mu。
func (t *TurnRetrier) observeToolStateLocked(line []byte) {
	now := time.Now()
	if t.nowFn != nil {
		now = t.nowFn()
	}
	txt := string(line)
	if strings.Contains(txt, "session/update") || strings.Contains(txt, "agent_message_chunk") {
		t.lastServerAt = now
		t.lastProgress = now
	}
	if tok := extractWaitingToken(line); tok != "" {
		t.waitingToken = tok
	}
	if req, ok := parseClientRequest(line); ok && req.method == "session/prompt" {
		t.clearToolLocked()
		return
	}
	if strings.Contains(txt, "tool_result") || strings.Contains(txt, "turn_end") ||
		strings.Contains(txt, `"stopReason"`) {
		t.clearToolLocked()
		return
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				SessionUpdate string `json:"sessionUpdate"`
				ToolCallID    string `json:"toolCallId"`
				Title         string `json:"title"`
				ToolName      string `json:"toolName"`
				Status        string `json:"status"`
			} `json:"update"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &msg) != nil || msg.Method != "session/update" {
		return
	}
	if t.sessionID == "" && msg.Params.SessionID != "" {
		t.sessionID = msg.Params.SessionID
	}
	u := msg.Params.Update
	title := u.Title
	if title == "" {
		title = u.ToolName
	}
	switch u.SessionUpdate {
	case "tool_call":
		id := u.ToolCallID
		if id == "" {
			id = title
		}
		if t.curToolID == "" || t.curToolID != id {
			t.curToolID = id
			t.curToolTitle = title
			t.curToolStart = now
		} else if title != "" {
			t.curToolTitle = title
		}
		if t.curToolTitle == "" {
			t.curToolTitle = "tool"
		}
	case "tool_call_update":
		if u.ToolCallID != "" && t.curToolID != "" && u.ToolCallID != t.curToolID {
			return
		}
		if t.curToolTitle == "" && title != "" {
			t.curToolTitle = title
		}
		switch strings.ToLower(u.Status) {
		case "completed", "failed", "cancelled", "canceled", "error":
			t.clearToolLocked()
		}
	}
}

func (t *TurnRetrier) clearToolLocked() {
	t.curToolID, t.curToolTitle, t.curToolStart = "", "", time.Time{}
	// waiting_token 只属于当前工具/等待；工具闭合或新 turn 时清掉。
	t.waitingToken = ""
}

// extractWaitingToken 在 ACP 行里递归查找 waiting_token / waitingToken（深度<=5）。
func extractWaitingToken(line []byte) string {
	var v any
	if json.Unmarshal(line, &v) != nil {
		return ""
	}
	return findWaitingToken(v, 0)
}

func findWaitingToken(v any, depth int) string {
	if depth > 5 {
		return ""
	}
	switch x := v.(type) {
	case map[string]any:
		for _, k := range []string{"waiting_token", "waitingToken"} {
			if raw, ok := x[k]; ok {
				if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		for _, raw := range x {
			if s := findWaitingToken(raw, depth+1); s != "" {
				return s
			}
		}
	case []any:
		for _, raw := range x {
			if s := findWaitingToken(raw, depth+1); s != "" {
				return s
			}
		}
	}
	return ""
}

// HeartbeatFields 返回当前工具状态快照（供 7414 心跳帧填充）。
// 只做短锁拷贝，满足心跳协程“立即返回”约束。
func (t *TurnRetrier) HeartbeatFields() (tool, toolCallID string, elapsedMS int64, waiting string, progress bool) {
	if t == nil {
		return "", "", 0, "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.nowFn != nil {
		now = t.nowFn()
	}
	tool, toolCallID, waiting = t.curToolTitle, t.curToolID, t.waitingToken
	if !t.curToolStart.IsZero() && now.After(t.curToolStart) {
		elapsedMS = now.Sub(t.curToolStart).Milliseconds()
	}
	since := t.lastHeartbeat
	if since.IsZero() {
		since = now.Add(-30 * time.Second)
	}
	progress = !t.lastProgress.IsZero() && !t.lastProgress.Before(since)
	t.lastHeartbeat = now
	return
}

// SessionID 返回当前 ACP 会话 ID（断流显式失败回包定位 sid 用）。
func (t *TurnRetrier) SessionID() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionID
}

// observeTurnStateLocked 按行累计 L4 判定需要的 turn 状态：供应商瞬断
// 证据、是否出现过 tool_call、是否出现过实质 agent 文本。
// 证据从整个 ACP 行流取（agent 文本、适配器状态提示、response 的
// error.message 都覆盖），只留命中的片段，字节上限沿用 errTextCap。
// 工具输出里出现的 503 也会被收进来，但那种 turn 一定有 tool_call，
// L4 判定不会触发（与 TestTurnRetrierToolOutput504NotRetried 一致）。
// 调用方持有 t.mu。
func (t *TurnRetrier) observeTurnStateLocked(line []byte) {
	t.observeToolStateLocked(line)
	if bytes.Contains(line, []byte(`"usage_update"`)) {
		var msg struct {
			Method string `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Update    struct {
					Kind string `json:"sessionUpdate"`
					Used int64  `json:"used"`
					Size int64  `json:"size"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &msg) == nil && msg.Method == "session/update" &&
			msg.Params.SessionID == t.sessionID && msg.Params.Update.Kind == "usage_update" &&
			msg.Params.Update.Used >= 0 && msg.Params.Update.Size > 0 {
			t.usageSession = msg.Params.SessionID
			t.contextUsed, t.contextSize = msg.Params.Update.Used, msg.Params.Update.Size
		}
	}
	if bytes.Contains(line, []byte(`"tool_call"`)) || bytes.Contains(line, []byte(`"tool_call_update"`)) {
		t.sawToolCall = true
		// A tool event ends the previous assistant text segment; only text
		// emitted after the last tool completion counts as the wrap-up.
		t.sawTextAfterTool = false
	}
	// settle 宽限层证据：_meta.piAcp 里的重试字段（适配器版本不同，字段名
	// 不固定，见 piAcpHasRetry）。判定须在 errTextCap 早退之前做：证据行
	// 本身可能不含 providerEvidenceRe 命中的片段。
	if !t.sawPiRetryMeta && bytes.Contains(line, []byte(`"piAcp"`)) && piAcpHasRetry(line) {
		t.sawPiRetryMeta = true
	}
	if t.evidence.Len() >= errTextCap {
		return
	}
	m := providerEvidenceRe.Find(line)
	if m == nil {
		return
	}
	ev := strings.TrimSpace(string(m))
	if ev == "" {
		return
	}
	if rem := errTextCap - t.evidence.Len(); len(ev) > rem {
		ev = ev[:rem]
	}
	t.evidence.WriteString(ev)
	t.evidence.WriteByte('\n')
}

// ObserveClientLine 处理一行客户端发来的原始行。返回需要立即转发给 codeg
// 的行（仅在放弃待重试时为扣住的响应），其余返回 nil。
// 调用方须把返回的行绕开 turnRetryWriter 直接写给下游，否则它会被再次扣住。
func (t *TurnRetrier) ObserveClientLine(line []byte) []byte {
	if t == nil {
		return nil
	}
	if t.disabled() {
		// 重试关闭时仍要记 prompt/session：迁移后的 continue prompt 不是
		// turn 重试，但它必须能改回原 prompt id（conv 1819）。
		if req, ok := parseClientRequest(line); ok {
			t.mu.Lock()
			switch req.method {
			case "session/prompt":
				t.promptID = req.id
				// 新的 turn：清掉上一 turn 的显形状态（扩容 B）及工具状态。
				t.providerFatal = ""
				t.fatalNoticeSent = false
				t.silentLengthStreak = 0
				t.clearToolLocked()
				if req.sessionID != "" {
					t.sessionID = req.sessionID
				}
			case "session/new":
				if req.sessionID != "" {
					t.sessionID = req.sessionID
				}
			}
			t.mu.Unlock()
		}
		return nil
	}
	if isClientCancel(line) {
		// settle 宽限层：扣留期 cancel 只记时刻并等终局信号（至多
		// settleGraceCancelWait 秒，见 graceDueLocked），不立即放行——
		// adapter 收到 cancel 后会发 session_info_update running=false，
		// 那才是真终局。cancel 行本身由调用方照常转发给 adapter
		//（本函数返回 nil 即不额外产生下游字节）。
		if t.noteGraceCancel() {
			return nil
		}
		return t.abort("client cancel")
	}
	req, ok := parseClientRequest(line)
	if !ok {
		return nil
	}
	switch req.method {
	case "session/prompt":
		t.mu.Lock()
		var fwd []byte
		if t.held != nil {
			// 协议上 codeg 不会没等到响应就发新 prompt；万一来了，先放行
			// 旧响应（旧 turn 已有结论），再跟踪新 prompt。
			fwd = t.takeHeldLocked()
			t.stopTimerLocked()
		}
		t.gen++
		t.promptID = req.id
		if req.sessionID != "" {
			t.sessionID = req.sessionID
		}
		t.errText.Reset()
		t.resetTurnStateLocked()
		t.clearToolLocked()
		t.attempts = 0
		t.silentLengthStreak = 0
		t.retryCause = ""
		t.pendingMethod[req.id] = "session/prompt"
		sid := t.sessionID
		t.mu.Unlock()
		t.logf("TURN-RETRY-TRACK method=session/prompt id=%s session=%s held=%v", req.id, sid, fwd != nil)
		return fwd
	case "session/new":
		t.mu.Lock()
		if req.sessionID != "" {
			t.sessionID = req.sessionID
		}
		t.pendingMethod[req.id] = "session/new"
		sid := t.sessionID
		t.mu.Unlock()
		t.logf("TURN-RETRY-TRACK method=session/new id=%s session=%s", req.id, sid)
	}
	return nil
}

// probeSilentLengthLocked checks the local pi session file tail for the
// current session. state is "length" only when the last assistant message is
// confirmed stopReason=length; unreadable/missing/no-assistant tails return
// "unknown" with a reason (never false-positive as length, never fake OK).
func (t *TurnRetrier) probeSilentLengthLocked(sessionID string) (sessionfile.TailAssistantInfo, string, string) {
	if t.silentLengthProbe != nil {
		return t.silentLengthProbe(sessionID)
	}
	if sessionID == "" {
		return sessionfile.TailAssistantInfo{}, "unknown", "no_session_id"
	}
	path := sessionfile.FindByID(sessionID, t.localCwd, "", true)
	if path == "" {
		return sessionfile.TailAssistantInfo{}, "unknown", "session_file_not_found"
	}
	info, err := sessionfile.ReadTailAssistantFile(path)
	if err != nil {
		return sessionfile.TailAssistantInfo{}, "unknown", "read_error:" + err.Error()
	}
	if !info.Found {
		return info, "unknown", "no_assistant_tail"
	}
	if strings.EqualFold(info.StopReason, "length") || strings.EqualFold(info.StopReason, "max_tokens") {
		return info, "length", "stopReason=" + info.StopReason
	}
	return info, "ok", "stopReason=" + info.StopReason
}

// ObserveServerLine 处理一行服务端回来的原始行。返回要写给 codeg 的字节：
// nil 表示扣住（进入重试排期），其余原样或改 id 后放行。
func (t *TurnRetrier) ObserveServerLine(line []byte) (out []byte) {
	if t == nil {
		return line
	}
	if t.disabled() {
		// 扩容 B：显形与重试开关无关——重试关闭时 freeblock/billing 类失败
		// 仍要发可见错误文本，不能静默放行 end_turn/empty。
		if surfaced := t.surfaceProviderFatalDisabled(line); surfaced != nil {
			return surfaced
		}
		t.mu.Lock()
		t.observeToolStateLocked(line)
		t.mu.Unlock()
		return t.observeResumeResponse(line)
	}
	// settle 宽限层：先收走已到期（定时器已放行暂存 / 本帧到达时刚到期）
	// 的扣住响应，挂到本次返回前面；本次返回若为 nil（本帧又被扣），
	// defer 把它放回暂存，保证恰好一次、不丢行。
	pre := t.collectGraceDue()
	defer func() {
		if len(pre) == 0 {
			return
		}
		if out == nil {
			t.mu.Lock()
			t.graceReady = append(append([]byte(nil), pre...), t.graceReady...)
			t.mu.Unlock()
			return
		}
		out = append(pre, out...)
	}()
	if text, ok := parseAgentMessageChunk(line); ok {
		t.mu.Lock()
		t.sawAgentText = t.sawAgentText || strings.TrimSpace(text) != ""
		if t.errText.Len() < errTextCap {
			if rem := errTextCap - t.errText.Len(); len(text) > rem {
				text = text[:rem]
			}
			t.errText.WriteString(text)
			t.errText.WriteByte('\n')
		}
		t.observeTurnStateLocked(line)
		if isSubstantiveAgentText(text) {
			t.sawText = true
			t.sawTextAfterTool = true
		}
		// 扩容 B：agent 文本里出现 freeblock 通知 / billing 类确定性
		// 失败时立即显形，并停掉重试循环（不再扣响应、不再注入）。
		released := t.detectProviderFatalLocked(line, text)
		// settle 宽限层：更新行刷新静默窗；终局信号立即放行扣住响应
		//（排在本行之后）；可见 fatal 出现时一并放行（真终局已到）。
		graceRel := t.graceOnUpdateLineLocked(line, released != nil)
		t.mu.Unlock()
		if released != nil {
			return append(append(released, line...), graceRel...)
		}
		if graceRel != nil {
			return append(append([]byte(nil), line...), graceRel...)
		}
		return line
	}
	resp, ok := parseServerResponse(line)
	if !ok {
		t.mu.Lock()
		t.observeTurnStateLocked(line)
		released := t.detectProviderFatalLocked(line, string(line))
		graceRel := t.graceOnUpdateLineLocked(line, released != nil)
		t.mu.Unlock()
		if released != nil {
			return append(append(released, line...), graceRel...)
		}
		if graceRel != nil {
			return append(append([]byte(nil), line...), graceRel...)
		}
		return line
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.observeTurnStateLocked(line)
	// 扩容 B：freeblock / billing 类确定性失败统一显形为可见 fatal，
	// 不得以 end_turn/empty 静默收尾。
	t.detectProviderFatalLocked(line, string(line))
	method := t.pendingMethod[resp.id]
	delete(t.pendingMethod, resp.id)
	if method == "" {
		// 错误路径宽限扣留期间的同一 prompt 后续响应：pi-acp 在一条
		// session/prompt 上可能先 error 结算、agent 循环继续后再发
		// end_turn（或再发一条终局错误）。首条响应已删 pendingMethod，
		// 这里按 graceHeldID/promptID 认领，保证该 prompt 只结算一次。
		if t.graceErrPath && t.graceHeld != nil &&
			(resp.id == t.graceHeldID || resp.id == t.promptID) {
			stopReason := resp.stopReason
			if stopReason == "" && resp.hasError {
				stopReason = "error"
			}
			combined := t.errText.String()
			if resp.errMsg != "" {
				combined += "\n" + resp.errMsg
			}
			if t.errorGraceCandidateLocked(stopReason, combined) {
				// 又一条终局错误：替换扣留并重置静默窗（单会话内两次
				// 注入终局错误也不提前结算，只认真正终局）。
				t.holdGraceLocked(resp.id, stopReason, line)
				t.graceErrPath = true
				return nil
			}
			// 合法结算（end_turn 等）：作废此前的 error 扣留，本条
			// 作为唯一且最终的结果放行（S6 守卫在下游出口照常生效）。
			t.discardGraceLocked("superseded-final")
			return line
		}
		// 不是跟踪中的请求（例如 agent 主动发的请求响应、或注入 id 没对上）：
		// 不碰，直接放行。留行：否则“响应没被跟踪”在生产上完全不可见。
		t.logf("TURN-RETRY-UNTRACKED id=%s stopReason=%s hasError=%v", resp.id, resp.stopReason, resp.hasError)
		return line
	}
	if method == "session/new" {
		if resp.sessionID != "" {
			t.sessionID = resp.sessionID
		}
		t.logf("TURN-RETRY-SESSION id=%s session=%s", resp.id, t.sessionID)
		return line
	}
	// method == "session/prompt"：turn 边界。
	injected := isRetryID(resp.id)
	stopReason := resp.stopReason
	if stopReason == "" && resp.hasError {
		// JSON-RPC error 响应没有 stopReason，按失败 turn 处理。
		stopReason = "error"
	}
	combined := t.errText.String()
	if resp.errMsg != "" {
		combined += "\n" + resp.errMsg
	}
	// 扩容 B：识别到 freeblock / billing 类确定性失败后不再进入任何重试
	// 分支：本次响应原样放行（若尚未发过可见错误文本，先补一条），
	// 绝不以 end_turn/empty 静默收尾。
	if code, fatal := ClassifyProviderFatal(combined); fatal && t.providerFatal == "" {
		t.providerFatal = code
		t.logf("TURN-RETRY-VISIBLE-ERROR code=%s session=%s attempts=%d（响应文本判定）", code, t.sessionID, t.attempts)
	}
	errCandidate := t.errorGraceCandidateLocked(stopReason, combined)
	if t.providerFatal != "" {
		var out []byte
		if !t.fatalNoticeSent {
			t.fatalNoticeSent = true
			out = providerFatalNotice(t.sessionID, t.providerFatal)
		}
		// settle 宽限层错误路径扩展：有 pi 重试证据 + 工具产出时，
		// freeblock/billing 的 error 结算同样暂缓（agent 循环可能仍在
		// 继续）；可见 fatal 文本仍照常显形，但结算本身不当场放行。
		// 其它情形保持既有「可见 fatal 即真终局」语义。
		var graceRel []byte
		heldNow := false
		if errCandidate && t.graceHeld == nil && t.held == nil {
			t.holdGraceLocked(resp.id, stopReason, line)
			t.graceErrPath = true
			heldNow = true
		} else {
			t.stopTimerLocked()
			t.gen++
			t.held, t.heldID = nil, ""
			// 可见 fatal 即真终局，先放行更早扣住的响应（在本次
			// 响应之前），保证不悬挂、不重复。
			graceRel = t.releaseGraceLocked("session-end")
		}
		// 留可观测日志：显形不等于静默，SKIP/OUTCOME 照旧要能查到（rule= 仍写
		// 底层判定规则，另加 fatal= 标记显形分类）。
		fatalTrace := ""
		if t.traceID != "" {
			fatalTrace = " trace=" + t.traceID
		}
		fatalRule := decideTurnRetry(stopReason, combined).rule
		t.logf("TURN-RETRY-SKIP stopReason=%s rule=%s fatal=%s session=%s%s（可见 fatal，不重试）",
			stopReason, fatalRule, t.providerFatal, t.sessionID, fatalTrace)
		t.logf("TURN-RETRY-OUTCOME skipped attempts=%d/%d session=%s rule=%s fatal=%s%s",
			t.attempts, t.cfg.Attempts, t.sessionID, fatalRule, t.providerFatal, fatalTrace)
		if heldNow {
			// 可见错误文本已显形；结算响应扣在宽限层，等真终局。
			return out
		}
		if injected && t.promptID != "" {
			if rewritten := rewriteResponseID(line, resp.id, t.promptID); rewritten != nil {
				return append(append(graceRel, out...), rewritten...)
			}
		}
		return append(append(graceRel, out...), line...)
	}
	// settle 宽限层（第二层防御）：pi 在 auto_retry 退避期被旧 bundle
	// settleFallback 误发 end_turn/empty 时，agent 其实还在同一 prompt
	// 里续跑。此时扣住响应不转发（codeg 保持 prompting，后续 update 落
	// 前台），不注入 continue（agent 已自行续跑，注入会双倍驱动）。
	// 互斥：本层要求 sawToolCall（实质产出），L4/empty 重试要求零产出，
	// 两条路径不可能同 turn 命中；与 end_turn_text_504 同 turn 命中时
	// 本层优先——pi 自己的重试已在途，再注入 continue 是重复驱动。
	// 重试已扣住（held 非空）或宽限已扣住时不叠加，转既有判定。
	if (stopReason == "end_turn" || stopReason == "empty") && t.sawToolCall &&
		t.graceHeld == nil && t.held == nil && t.hasPiRetryEvidenceLocked() {
		t.holdGraceLocked(resp.id, stopReason, line)
		return nil
	}
	// 错误路径假关守卫（2026-12-07，conv 4045/4050 实查证据）：pi 的
	// 「Pi auto-retry exhausted」是单次 LLM 调用级失败信号，agent 循环
	// 随后可能仍在继续（新一轮调用/工具结果驱动）。本 turn 有 pi 重试
	// 证据 + 实质产出（tool_call）时，error/rejected 结算若未被 L4 重试
	// 路径接管（不可重试判定 / 预算耗尽 / 无 sessionId / 注入否决），
	// 先扣进宽限层而不立即转发：错误后 thought/tool 活动持续则静默窗
	// 不断刷新、扣住不结算，codeg 保持 prompting，会话不会被标 cancelled；
	// 真终局则在静默窗/总上限/cancel 等待/session-end 放行为合法 JSON-RPC
	// error（stopReason 守卫照常放行 error 响应，S6 不受影响）。
	if errCandidate && t.graceHeld == nil && t.held == nil {
		t.holdGraceLocked(resp.id, stopReason, line)
		t.graceErrPath = true
		return nil
	}
	// end_turn 只按 agent 文本判定（不含 errMsg）：响应 error.message
	// 里可能带陈旧的 turn 中错误，而 turn 本身已成功（见文件头注释）。
	// 其余 stopReason 沿用 combined（含 errMsg）。
	// end_turn 的 504 信号走 isEndTurn504Text（Step 7，live 已证实）；
	// L4 再加一条「零产出 + 瞬断证据」；rejected/error 走 decideTurnRetry
	// （Tier 1 收敛判定：否决优先）。
	var dec turnRetryDecision
	form := "rejected"
	// emptyInPiBackoff：本回合 empty 是否落在 Pi 自动重试退避窗口内（扩容 A）。
	emptyInPiBackoff := false
	if stopReason == "end_turn" || stopReason == "max_tokens" {
		if stopReason == "end_turn" && isEndTurn504Text(t.errText.String()) {
			dec = turnRetryDecision{retry: true, rule: "end_turn_text_504", cause: "HTTP 504"}
			form = "end_turn_text_504"
		} else if !t.sawTextAfterTool {
			// 静默 length 嫌疑：end_turn + 最后一次工具完成后没有实质
			// agent 文本（完全没有工具时即零文本）。动作前读 pi 会话
			// 文件尾确认 stopReason=length；UNKNOWN 不误报也不装正常。
			info, state, reason := t.probeSilentLengthLocked(t.sessionID)
			switch state {
			case "length":
				t.silentLengthStreak++
				if t.silentLengthStreak >= 2 {
					notice := AgentMessageChunk(t.sessionID, silentLengthBlockedText(info, t.silentLengthStreak))
					trace := ""
					if t.traceID != "" {
						trace = " trace=" + t.traceID
					}
					t.logf("TURN-RETRY-VISIBLE-ERROR code=silent_length_end_turn attempts=%d session=%s output_tokens=%d streak=%d%s",
						t.attempts, t.sessionID, info.OutputTokens, t.silentLengthStreak, trace)
					if t.onSilentLengthBlocked != nil {
						detail := fmt.Sprintf("session=%s streak=%d output_tokens=%d stopReason=length trace=%s", t.sessionID, t.silentLengthStreak, info.OutputTokens, t.traceID)
						t.onSilentLengthBlocked(t.sessionID, detail)
					}
					if injected && t.promptID != "" {
						if rw := rewriteResponseID(line, resp.id, t.promptID); rw != nil {
							return append(notice, rw...)
						}
					}
					return append(notice, line...)
				}
				dec = turnRetryDecision{retry: true, rule: "end_turn_silent_length", cause: silentLengthCause}
				form = "end_turn_silent_length"
				trace := ""
				if t.traceID != "" {
					trace = " trace=" + t.traceID
				}
				t.logf("TURN-RETRY-SILENT-LENGTH session=%s streak=%d output_tokens=%d state=%s%s",
					t.sessionID, t.silentLengthStreak, info.OutputTokens, reason, trace)
			case "unknown":
				trace := ""
				if t.traceID != "" {
					trace = " trace=" + t.traceID
				}
				// 既有的零产出+L4 证据路径和已注入重试的收尾路径保持原行为：
				// 该重试继续重试，不因拿不到会话文件而拦死。
				if !t.sawToolCall && !t.sawText {
					dec = decideSilentEndTurnRetry(t.errText.String(), t.evidence.String())
					if dec.retry {
						form = "end_turn_silent_gateway_error"
						break
					}
				}
				if injected || (!t.sawToolCall && !t.sawText) {
					dec = turnRetryDecision{rule: "not-failed"}
					break
				}
				// 有工具调用、最后一次工具后无实质文本，但会话文件不可读：
				// 不误判为 length，也不假装正常完成，显形说明降级。
				notice := AgentMessageChunk(t.sessionID, silentLengthTailUnknownText(reason))
				t.logf("TURN-RETRY-UNKNOWN rule=end_turn_silent_length_tail_unknown reason=%s session=%s%s",
					reason, t.sessionID, trace)
				if injected && t.promptID != "" {
					if rw := rewriteResponseID(line, resp.id, t.promptID); rw != nil {
						return append(notice, rw...)
					}
				}
				return append(notice, line...)
			default:
				if !t.sawToolCall && !t.sawText {
					// 旧 L4：零产出 + 瞬断证据。
					dec = decideSilentEndTurnRetry(t.errText.String(), t.evidence.String())
					if dec.retry {
						form = "end_turn_silent_gateway_error"
					}
				} else {
					dec = turnRetryDecision{rule: "not-failed"}
				}
			}
		} else {
			dec = turnRetryDecision{rule: "not-failed"}
		}
	} else if stopReason == "empty" {
		dec = turnRetryDecision{rule: "empty-with-output"}
		if !t.sawText && !t.sawToolCall {
			dec = turnRetryDecision{retry: true, rule: "empty-turn", cause: "empty turn"}
			// 扩容 A：empty 回合的重试要感知 Pi 自动重试退避。
			// 注意判定看 sawText（实质产出）而不是 sawAgentText（任何文本）：
			// 12-05 证据里退避期 empty 回合唯一的「文本」就是适配器的
			// "Retrying (attempt 1/3, waiting 30s)..." 状态提示，它不算产出；
			// 用 sawAgentText 会把本回合误判成有产出、永不重试。
			emptyInPiBackoff = t.turnInPiAutoRetryBackoffLocked()
			// floor(size * 0.9) without multiplying the full int64 size.
			threshold := t.contextSize/10*9 + t.contextSize%10*9/10
			if t.sessionID != "" && t.usageSession == t.sessionID && t.contextUsed > threshold {
				dec = turnRetryDecision{rule: "veto:context-usage>90%"}
				text := fmt.Sprintf("上下文用量已超过 90%%（%d/%d），请先压缩上下文或新建会话后继续。", t.contextUsed, t.contextSize)
				defer func() { out = append(AgentMessageChunk(t.sessionID, text), out...) }()
			}
		}
	} else {
		dec = decideTurnRetry(stopReason, combined)
	}
	limit := t.cfg.Attempts
	if stopReason == "empty" {
		// 扩容 A：empty 回合有界重试 ≤3 次（配置更小时以配置为准）。
		limit = min(limit, EmptyRetryLimit)
	}
	traceSuffix := ""
	if t.traceID != "" {
		traceSuffix = " trace=" + t.traceID
	}
	if dec.retry && t.attempts < limit {
		if t.sessionID == "" {
			// 没有 sessionId 拼不出“继续”prompt：不扣，直接放行。
			t.logf("TURN-RETRY-SKIP stopReason=%s cause=%s rule=%s%s（无 sessionId）", stopReason, dec.cause, dec.rule, traceSuffix)
			t.logf("TURN-RETRY-OUTCOME skipped attempts=%d/%d session=%s rule=%s%s",
				t.attempts, t.cfg.Attempts, t.sessionID, dec.rule, traceSuffix)
			return line
		}
		if t.onBeforeInject != nil && !t.onBeforeInject(t.attempts+1) {
			// 注入前否决（A §3.3 L3：该 turn 已有收据，或 ledger 恢复的
			// attempts 已达上限）：原响应直接放行，不扣、不排期。
			t.logf("TURN-RETRY-SKIP stopReason=%s cause=%s rule=%s session=%s%s（注入前否决）",
				stopReason, dec.cause, dec.rule, t.sessionID, traceSuffix)
			t.logf("TURN-RETRY-OUTCOME skipped attempts=%d/%d session=%s rule=%s%s",
				t.attempts, t.cfg.Attempts, t.sessionID, dec.rule, traceSuffix)
			return line
		}
		t.attempts++
		t.retryCause = dec.cause
		t.held = append([]byte(nil), line...)
		t.heldID = resp.id
		delay, rule := computeRetryDelay(t.cfg, t.attempts, t.sessionID, combined, dec)
		delay, rule = applyEmptyBackoffFloor(t.cfg, delay, rule, emptyInPiBackoff)
		gen := t.gen
		t.timer = time.AfterFunc(delay, func() { t.fireRetry(gen) })
		t.logf("TURN-RETRY-SCHEDULED attempt=%d/%d delay=%s stopReason=%s cause=%s rule=%s form=%s session=%s%s",
			t.attempts, limit, delay, stopReason, dec.cause, rule, form, t.sessionID, traceSuffix)
		if t.onRetryScheduled != nil {
			// 落盘先于注入（A §3.4）：崩溃后恢复能查到这次排期。
			t.onRetryScheduled(t.attempts, dec.cause)
		}
		return nil
	}
	if dec.retry && t.attempts >= limit {
		// 预算用尽：原 rejected 放行（重试 turn 的放行要改回原 id）。
		// 扩容 A：empty 回合预算用尽时不得以 empty 静默收尾——先发一条可见
		// 错误文本，再把原响应放行。
		var notice []byte
		if stopReason == "empty" {
			notice = AgentMessageChunk(t.sessionID, emptyBudgetExhaustedText(t.attempts))
			t.logf("TURN-RETRY-VISIBLE-ERROR code=empty_turn_exhausted attempts=%d/%d session=%s%s",
				t.attempts, limit, t.sessionID, traceSuffix)
		}
		if injected {
			rewritten := rewriteResponseID(line, resp.id, t.promptID)
			if rewritten == nil {
				t.logf("TURN-RETRY-ID-REWRITE-MISS id=%s（原样放行）", resp.id)
				return append(notice, line...)
			}
			t.logf("TURN-RETRY-OUTCOME exhausted attempts=%d/%d session=%s rule=%s%s",
				t.attempts, t.cfg.Attempts, t.sessionID, dec.rule, traceSuffix)
			return append(notice, rewritten...)
		}
		t.logf("TURN-RETRY-OUTCOME exhausted attempts=%d/%d session=%s rule=%s%s",
			t.attempts, t.cfg.Attempts, t.sessionID, dec.rule, traceSuffix)
		return append(notice, line...)
	}
	if injected {
		// 重试 turn 的响应：成功或不可重试时，改回原 prompt id 再放行，
		// codeg 看到的就是原 turn 的一次正常结束。
		if t.promptID == "" {
			return line
		}
		rewritten := rewriteResponseID(line, resp.id, t.promptID)
		if rewritten == nil {
			t.logf("TURN-RETRY-ID-REWRITE-MISS id=%s（原样放行）", resp.id)
			return line
		}
		if stopReason == "end_turn" {
			// 重试 turn 以 end_turn 结束：这次重试救了 turn。
			t.logf("TURN-RETRY-OUTCOME saved attempts=%d/%d session=%s%s",
				t.attempts, t.cfg.Attempts, t.sessionID, traceSuffix)
		} else {
			t.logf("TURN-RETRY-OUTCOME skipped attempts=%d/%d session=%s rule=%s%s",
				t.attempts, t.cfg.Attempts, t.sessionID, dec.rule, traceSuffix)
		}
		return rewritten
	}
	// 原 prompt 的响应：成功或不可重试/预算用尽，原样放行。
	// 原 prompt 的响应：成功或不可重试/预算用尽，原样放行。
	// 留一行判定日志：否则“不可重试”与“根本没走到判定”无法区分。
	t.logf("TURN-RETRY-NO-RETRY stopReason=%s cause=%s retryable=%v attempts=%d/%d session=%v errTextLen=%d injected=%v",
		stopReason, dec.cause, dec.retry, t.attempts, t.cfg.Attempts, t.sessionID != "", len(combined), injected)
	// 失败 turn 才记 SKIP（成功 turn 不是“跳过”，只是没有重试可做）；
	// 每次 turn 结束都记一条 OUTCOME，闭环“重试是否救了 turn”。
	if stopReason == "rejected" || stopReason == "error" {
		t.logf("TURN-RETRY-SKIP stopReason=%s cause=%s rule=%s session=%s%s",
			stopReason, dec.cause, dec.rule, t.sessionID, traceSuffix)
	}
	t.logf("TURN-RETRY-OUTCOME skipped attempts=%d/%d session=%s rule=%s%s",
		t.attempts, t.cfg.Attempts, t.sessionID, dec.rule, traceSuffix)
	return line
}

// abort 放弃待重试：停掉定时器、放行扣住的响应。无待重试时返回 nil。
func (t *TurnRetrier) abort(reason string) []byte {
	if t.disabled() {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.held == nil {
		return nil
	}
	t.gen++
	t.stopTimerLocked()
	held := t.takeHeldLocked()
	t.logf("TURN-RETRY-ABORT reason=%s（放行扣住的响应）", reason)
	return held
}

// Flush 在会话结束时调用：放行扣住的响应（重试扣住与宽限层扣住各至多
// 一条，互斥）并带出定时器已放行暂存的字节，调用方负责写出。adapter
// 退出/传输死亡走既有 result 路径最终落到这里，不悬挂。
// 之后状态机仍可用于下一次会话（新 prompt 会重置每 turn 状态）。
func (t *TurnRetrier) Flush() []byte {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []byte
	if t.graceReady != nil {
		out = append(out, t.graceReady...)
		t.graceReady = nil
	}
	if rel := t.releaseGraceLocked("session-end"); rel != nil {
		out = append(out, rel...)
	}
	if t.held != nil {
		t.gen++
		t.stopTimerLocked()
		out = append(out, t.takeHeldLocked()...)
		t.logf("TURN-RETRY-ABORT reason=%s（放行扣住的响应）", "session end")
	}
	return out
}

func (t *TurnRetrier) stopTimerLocked() {
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
}

// takeHeldLocked 取出扣住的响应并清空。扣住的是重试 turn 的响应时，
// id 要改回原 prompt id 再放行，否则 codeg 等不到它那次 prompt 的响应。
func (t *TurnRetrier) takeHeldLocked() []byte {
	held := t.held
	t.held = nil
	if held == nil {
		return nil
	}
	heldID := t.heldID
	t.heldID = ""
	if isRetryID(heldID) && t.promptID != "" {
		if rewritten := rewriteResponseID(held, heldID, t.promptID); rewritten != nil {
			return rewritten
		}
		t.logf("TURN-RETRY-ID-REWRITE-MISS id=%s（原样放行）", heldID)
	}
	return held
}

// fireRetry 是退避到期后的注入动作（定时器回调）。代际不符说明期间已有
// 新 prompt/放弃动作，本次注入已失效，直接丢弃。
func (t *TurnRetrier) fireRetry(gen int) {
	t.mu.Lock()
	if gen != t.gen || t.held == nil || t.sessionID == "" {
		t.mu.Unlock()
		return
	}
	cause := t.retryCause
	attempt := t.attempts
	sid := t.sessionID
	unknown := append([]string(nil), t.unknown...)
	traceSuffix := ""
	if t.traceID != "" {
		traceSuffix = " trace=" + t.traceID
	}
	t.errText.Reset()
	t.resetTurnStateLocked()
	// 注入即接管：扣住的原响应已被重试 turn 取代，之后不再放行它
	// （重试 turn 的响应才是 codeg 要等的答案）；同时把注入请求的 id
	// 登记到 pendingMethod，否则重试响应会对不上号而被原样放行。
	// held 在同一把锁内清掉，所以 abort/Flush 不可能插在“检查通过”与
	// “注入”之间造成重复动作。
	t.held = nil
	t.heldID = ""
	id := turnRetryIDPrefix + strconv.Itoa(attempt)
	t.pendingMethod[strconv.Quote(id)] = "session/prompt"
	t.mu.Unlock()
	promptText := ContinuePromptTextWithUnknown(cause, unknown)
	if cause == silentLengthCause {
		promptText = silentLengthContinuePromptText()
		if len(unknown) > 0 {
			promptText = UnknownNoticeText(unknown) + "\n\n" + promptText
		}
	}
	line := buildContinuePrompt(id, sid, promptText)
	t.logf("TURN-RETRY-INJECT attempt=%d session=%s cause=%s%s", attempt, sid, cause, traceSuffix)
	if t.inject != nil {
		t.inject(line)
	}
}

// isRetryID 判断响应 id 是不是注入的重试 prompt 的 id。
func isRetryID(rawID string) bool {
	var s string
	if err := json.Unmarshal([]byte(rawID), &s); err != nil {
		return false
	}
	return strings.HasPrefix(s, turnRetryIDPrefix)
}

// rewriteResponseID 把响应行里的 "id":<oldRaw> 换成 "id":<newRaw>，其余字节不动。
// 找不到原样 id 时返回 nil。
func rewriteResponseID(line []byte, oldRaw, newRaw string) []byte {
	needle := []byte(`"id":` + oldRaw)
	if i := bytes.Index(line, needle); i >= 0 {
		out := append([]byte(nil), line[:i]...)
		out = append(out, []byte(`"id":`+newRaw)...)
		out = append(out, line[i+len(needle):]...)
		return out
	}
	return nil
}

// --- settle 宽限层（pump 第二层防御，2026-12-06）---
//
// 背景：pi-acp 旧 bundle 在 Pi 自动重试退避期（agent_end 后 2s
// settleFallback）误发 end_turn，codeg 关回合后 agent 续跑的工具调用
// 落入前端后台活动桶。第一层修复在 bundle 重建+repin；本层在 pump 的
// TurnRetrier 扣响应机制上扩展，对任何 adapter 的同类误收尾生效：
// 本 turn 有 pi 重试证据（Retrying (attempt N/M / Retry finished,
// resuming. / _meta.piAcp 重试字段）且 stopReason ∈ {end_turn, empty}
// 且 tool_call≥1（实质产出，与 L4 零产出路径互斥）时，扣住该
// session/prompt 响应不转发 codeg，继续转发后续 session/update，
// 不注入 continue。释放任一命中即以原请求 id、原 stopReason 放行
// 一次：终局信号（session_info_update 且 _meta.piAcp.running==false）、
// 静默窗（距最后 session/update > SettleGraceQuiet，默认 180s）、总
// 上限（SettleGraceCap，默认 30min）、扣留期 cancel 等终局至多 5s、
// 会话结束 Flush（adapter 退出/传输死亡随既有路径）。无重试证据的
// turn 响应直通，零新增延迟。
//
// 错误路径扩展（第三层防御，2026-12-07，conv 4045/4050/4042/4048/4049/3906
// 实查）：pi 报告「Pi auto-retry exhausted; the turn failed」时 pi-acp 以
// JSON-RPC error 立即结算 session/prompt，但该信号只是单次 LLM 调用级
// 失败——agent 循环随后仍继续（rejected 后 1s 起 thought/tool 持续数千行），
// codeg 却已把会话标成 cancelled。因此 error/rejected 结算在「本 turn 有
// pi 重试证据 + tool_call≥1 + 未被 L4 重试接管」时同样扣进宽限层
// （graceErrPath=true），放行只靠 静默窗/总上限/cancel 等待/session-end：
// 错误后活动持续则静默窗不断刷新、扣住不结算；真终局（错误后循环真正
// 结束、无后续活动）在静默窗到期后放行，仍是合法 JSON-RPC error 响应，
// stopReason 守卫（S6）不受影响。错误路径下 running:false 终局行不可信
// （pi-acp 在同一 settleTurn 里即发出），对 graceErrPath 扣留只刷新静默窗、
// 不触发 terminal 放行。

// SetDownstreamEmit 注册定时器放行的下游写回调（TurnRetryWriter 在
// 构造时注册）。未注册时定时器放行暂存 graceReady，由下一次
// ObserveServerLine/Flush 带出。
func (t *TurnRetrier) SetDownstreamEmit(fn func([]byte)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.emitDownstream = fn
	t.mu.Unlock()
}

// nowLocked 取当前时刻（时钟注入点，带兜底）。调用方持有 t.mu。
func (t *TurnRetrier) nowLocked() time.Time {
	if t.nowFn != nil {
		return t.nowFn()
	}
	return time.Now()
}

// hasPiRetryEvidenceLocked 报告本 turn 是否出现 pi 重试证据（复用既有
// retryMarkerRe 文本标记判定，外加 _meta.piAcp 重试字段）。调用方持有 t.mu。
func (t *TurnRetrier) hasPiRetryEvidenceLocked() bool {
	return t.sawPiRetryMeta ||
		retryMarkerRe.MatchString(t.errText.String()) ||
		retryMarkerRe.MatchString(t.evidence.String())
}

// errorGraceCandidateLocked 报告本次 error/rejected 结算是否符合错误路径
// 宽限扣留条件：pi 重试证据 + tool_call 实质产出 + L4 不接管。调用方持有 t.mu。
func (t *TurnRetrier) errorGraceCandidateLocked(stopReason, combined string) bool {
	return (stopReason == "error" || stopReason == "rejected") &&
		t.sawToolCall && t.hasPiRetryEvidenceLocked() &&
		!t.l4WillRetryLocked(stopReason, combined)
}

// l4WillRetryLocked 预判 L4 重试路径是否会接管本次 error/rejected 结算
// （与 ObserveServerLine 的 L4 分支取用条件一致：可重试判定 + 预算未耗尽
// + 有 sessionId + 注入未被否决）。只读预判；onBeforeInject 回调本身是
// 只读收据检查（fail-open），重复调用安全。调用方持有 t.mu。
func (t *TurnRetrier) l4WillRetryLocked(stopReason, combined string) bool {
	if stopReason != "error" && stopReason != "rejected" {
		return false
	}
	if !decideTurnRetry(stopReason, combined).retry {
		return false
	}
	if t.attempts >= t.cfg.Attempts {
		return false
	}
	if t.sessionID == "" {
		return false
	}
	if t.onBeforeInject != nil && !t.onBeforeInject(t.attempts+1) {
		return false
	}
	return true
}

// holdGraceLocked 扣住本条 prompt 响应并开始宽限计时（单一定时器按
// 最近到期点武装）。调用方持有 t.mu。
func (t *TurnRetrier) holdGraceLocked(respID, stopReason string, line []byte) {
	now := t.nowLocked()
	t.graceHeld = append([]byte(nil), line...)
	t.graceHeldID = respID
	t.graceOrigID = t.promptID
	t.graceStart = now
	t.graceLastUpdate = now
	t.graceCancelAt = time.Time{}
	t.graceErrPath = false
	t.graceGen++
	t.armGraceTimerLocked()
	traceSuffix := ""
	if t.traceID != "" {
		traceSuffix = " trace=" + t.traceID
	}
	t.logf("SETTLE-GRACE-HOLD id=%s origID=%s stopReason=%s quiet=%s cap=%s%s",
		respID, t.graceOrigID, stopReason, t.cfg.settleQuiet(), t.cfg.settleCap(), traceSuffix)
}

// releaseGraceLocked 取出宽限扣住的响应并恰好放行一次（状态先清、代际
// 先进，再拼字节），无扣留时返回 nil。reason ∈ terminal/quiet/cap/
// cancel/session-end，进日志含 prompt id 与扣留时长。调用方持有 t.mu。
func (t *TurnRetrier) releaseGraceLocked(reason string) []byte {
	if t.graceHeld == nil {
		return nil
	}
	held := t.graceHeld
	heldID := t.graceHeldID
	origID := t.graceOrigID
	heldFor := t.nowLocked().Sub(t.graceStart)
	if heldFor < 0 {
		heldFor = 0
	}
	t.graceHeld = nil
	t.graceHeldID = ""
	t.graceOrigID = ""
	t.graceCancelAt = time.Time{}
	t.graceErrPath = false
	t.graceGen++
	t.stopGraceTimerLocked()
	traceSuffix := ""
	if t.traceID != "" {
		traceSuffix = " trace=" + t.traceID
	}
	t.logf("SETTLE-GRACE-RELEASE reason=%s id=%s origID=%s heldFor=%s%s",
		reason, heldID, origID, heldFor, traceSuffix)
	// 注入的重试/迁移响应的 id 带前缀：放行时改回原 prompt id（与
	// takeHeldLocked 同规则）；原 prompt 的响应 id 已在字节里，不变。
	if isRetryID(heldID) && origID != "" {
		if rewritten := rewriteResponseID(held, heldID, origID); rewritten != nil {
			return rewritten
		}
		t.logf("SETTLE-GRACE-ID-REWRITE-MISS id=%s（原样放行）", heldID)
	}
	return held
}

// discardGraceLocked 丢弃宽限扣留不转发（迁移 continue 接管时用：
// continue turn 的响应才是答案，扣住响应若再放行会重复）。调用方持有 t.mu。
func (t *TurnRetrier) discardGraceLocked(reason string) {
	if t.graceHeld == nil && t.graceReady == nil {
		return
	}
	heldFor := t.nowLocked().Sub(t.graceStart)
	if heldFor < 0 {
		heldFor = 0
	}
	id := t.graceHeldID
	t.graceHeld = nil
	t.graceHeldID = ""
	t.graceOrigID = ""
	t.graceCancelAt = time.Time{}
	t.graceErrPath = false
	t.graceReady = nil
	t.graceGen++
	t.stopGraceTimerLocked()
	t.logf("SETTLE-GRACE-DISCARD reason=%s id=%s heldFor=%s（不转发，以最终响应为准）", reason, id, heldFor)
}

func (t *TurnRetrier) stopGraceTimerLocked() {
	if t.graceTimer != nil {
		t.graceTimer.Stop()
		t.graceTimer = nil
	}
}

// graceDueLocked 按当前时刻判定时间类释放是否到期，优先级 cancel > cap
// > quiet（同帧多到期取最严）。返回 (原因, 是否到期)。调用方持有 t.mu。
func (t *TurnRetrier) graceDueLocked() (string, bool) {
	if t.graceHeld == nil {
		return "", false
	}
	now := t.nowLocked()
	if !t.graceCancelAt.IsZero() && !now.Before(t.graceCancelAt.Add(settleGraceCancelWait)) {
		return "cancel", true
	}
	if !now.Before(t.graceStart.Add(t.cfg.settleCap())) {
		return "cap", true
	}
	if !now.Before(t.graceLastUpdate.Add(t.cfg.settleQuiet())) {
		return "quiet", true
	}
	return "", false
}

// graceNextDeadlineLocked 返回最近的时间类到期点。调用方持有 t.mu 且
// graceHeld 非空。
func (t *TurnRetrier) graceNextDeadlineLocked() time.Time {
	d := t.graceLastUpdate.Add(t.cfg.settleQuiet())
	if capEnd := t.graceStart.Add(t.cfg.settleCap()); capEnd.Before(d) {
		d = capEnd
	}
	if !t.graceCancelAt.IsZero() {
		if cancelEnd := t.graceCancelAt.Add(settleGraceCancelWait); cancelEnd.Before(d) {
			d = cancelEnd
		}
	}
	return d
}

// armGraceTimerLocked 按最近到期点重武装单一定时器。调用方持有 t.mu。
func (t *TurnRetrier) armGraceTimerLocked() {
	t.stopGraceTimerLocked()
	if t.graceHeld == nil {
		return
	}
	d := t.graceNextDeadlineLocked().Sub(t.nowLocked())
	if d < 0 {
		d = 0
	}
	gen := t.graceGen
	after := t.afterFunc
	if after == nil {
		after = func(d time.Duration, fn func()) settleTimer { return time.AfterFunc(d, fn) }
	}
	t.graceTimer = after(d, func() { t.onGraceTimer(gen) })
}

// onGraceTimer 是单一定时器回调：到期则放行（恰好一次，经 emitDownstream
// 直达下游；未注册 emit 时暂存 graceReady），未到期（提前触发/竞态）则重武装。
func (t *TurnRetrier) onGraceTimer(gen int) {
	t.mu.Lock()
	if gen != t.graceGen || t.graceHeld == nil {
		t.mu.Unlock()
		return
	}
	reason, due := t.graceDueLocked()
	if !due {
		t.armGraceTimerLocked()
		t.mu.Unlock()
		return
	}
	rel := t.releaseGraceLocked(reason)
	emit := t.emitDownstream
	if emit == nil {
		t.graceReady = append(t.graceReady, rel...)
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	// 锁外 emit：下游可能阻塞在 writer 锁上，此刻不得持有状态机锁。
	emit(rel)
}

// collectGraceDue 在每次 ObserveServerLine 入口收走到期/已放行的扣留响应：
// 定时器先放行暂存的 graceReady 优先，其次按当前时刻惰性判定到期。
func (t *TurnRetrier) collectGraceDue() []byte {
	if t == nil || t.disabled() {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.graceReady != nil {
		ready := t.graceReady
		t.graceReady = nil
		return ready
	}
	if reason, due := t.graceDueLocked(); due {
		return t.releaseGraceLocked(reason)
	}
	return nil
}

// noteGraceCancel 在扣留期收到 session/cancel 时记时刻并重武装定时器
// （至多等 settleGraceCancelWait 秒终局信号）。无扣留时返回 false。
func (t *TurnRetrier) noteGraceCancel() bool {
	if t == nil || t.disabled() {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.graceHeld == nil {
		return false
	}
	if t.graceCancelAt.IsZero() {
		t.graceCancelAt = t.nowLocked()
		t.armGraceTimerLocked()
		t.logf("SETTLE-GRACE-CANCEL id=%s（等终局信号至多 %s）", t.graceHeldID, settleGraceCancelWait)
	}
	return true
}

// graceOnUpdateLineLocked 处理扣留期的 session/update 行：普通更新刷新
// 静默窗；终局信号（session_info_update 且 piAcp.running==false）或
// fatal （force）立即放行并返回放行字节（排在当前行之后由调用方拼接）。
// 无扣留时返回 nil。调用方持有 t.mu。
func (t *TurnRetrier) graceOnUpdateLineLocked(line []byte, force bool) []byte {
	if t.graceHeld == nil {
		return nil
	}
	// 错误路径下可见 fatal（force）也不是可信终局：pi-acp 在 settleTurn
	// 里即发 fatal 文本，循环仍可能继续；只刷新静默窗，不提前结算。
	if force && !t.graceErrPath {
		return t.releaseGraceLocked("session-end")
	}
	// 错误路径扣留（graceErrPath）：pi-acp 在发出 error 结算的同一个
	// settleTurn 里就会发 session_info_update running:false，false-close
	// 现场里这条终局行后面照样有 thought/tool 活动，因此对错误路径扣留
	// 终局行不可信——只按普通 session/update 刷新静默窗，放行交给
	// 静默窗/总上限/cancel/session-end（graceDueLocked）。
	if !t.graceErrPath && isSettleTerminalLine(line) {
		return t.releaseGraceLocked("terminal")
	}
	if isSessionUpdateLine(line) {
		t.graceLastUpdate = t.nowLocked()
		t.armGraceTimerLocked()
	}
	return nil
}

// isSessionUpdateLine 报告一行是否 session/update 通知（方法字段精确判定，
// 解析失败时退化为子串判定）。
func isSessionUpdateLine(line []byte) bool {
	var msg struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &msg) == nil && msg.Method != "" {
		return msg.Method == "session/update"
	}
	return bytes.Contains(line, []byte(`"session/update"`))
}

// isSettleTerminalLine 报告一行是否为宽限层终局信号：session/update 且
// update.sessionUpdate == "session_info_update" 且 _meta.piAcp.running
// ==false（pi-acp 真终态；running=true 的同类行不放行）。_meta 可挂在
// update 或 params 等层级，判定只看 piAcp.running 本身。
func isSettleTerminalLine(line []byte) bool {
	if !bytes.Contains(line, []byte(`"session_info_update"`)) {
		return false
	}
	var msg struct {
		Method string `json:"method"`
		Params *struct {
			Update *struct {
				SessionUpdate string `json:"sessionUpdate"`
			} `json:"update"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &msg) != nil || msg.Method != "session/update" ||
		msg.Params == nil || msg.Params.Update == nil ||
		msg.Params.Update.SessionUpdate != "session_info_update" {
		return false
	}
	return piAcpRunningIs(line, false)
}

// piAcpRunningIs 在行内任意 _meta.piAcp 对象中找 running 字段并与 want 比对。
func piAcpRunningIs(line []byte, want bool) bool {
	var v any
	if json.Unmarshal(line, &v) != nil {
		return false
	}
	found := false
	var walk func(x any)
	walk = func(x any) {
		if found {
			return
		}
		switch m := x.(type) {
		case map[string]any:
			for k, val := range m {
				if k == "piAcp" {
					if pm, ok := val.(map[string]any); ok {
						if r, ok := pm["running"].(bool); ok && r == want {
							found = true
							return
						}
					}
				}
				walk(val)
			}
		case []any:
			for _, e := range m {
				walk(e)
			}
		}
	}
	walk(v)
	return found
}

// piAcpHasRetry 报告行内的 _meta.piAcp 对象是否带重试证据：含 retr* 键
// 且值非空/非 false，或任意字符串值命中既有 retryMarkerRe。running/
// queueDepth/notify/startupInfo 等常规字段不命中。
func piAcpHasRetry(line []byte) bool {
	var v any
	if json.Unmarshal(line, &v) != nil {
		return false
	}
	hit := false
	var walkValue func(x any)
	walkValue = func(x any) {
		switch val := x.(type) {
		case map[string]any:
			for k, sub := range val {
				low := strings.ToLower(k)
				if strings.Contains(low, "retr") && piAcpTruthy(sub) {
					hit = true
				}
				walkValue(sub)
				if hit {
					return
				}
			}
		case []any:
			for _, e := range val {
				walkValue(e)
				if hit {
					return
				}
			}
		case string:
			if retryMarkerRe.MatchString(val) {
				hit = true
			}
		}
	}
	var walk func(x any)
	walk = func(x any) {
		if hit {
			return
		}
		switch m := x.(type) {
		case map[string]any:
			for k, val := range m {
				if k == "piAcp" {
					walkValue(val)
					if hit {
						return
					}
					continue
				}
				walk(val)
				if hit {
					return
				}
			}
		case []any:
			for _, e := range m {
				walk(e)
				if hit {
					return
				}
			}
		}
	}
	walk(v)
	return hit
}

func piAcpTruthy(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case float64:
		return val != 0
	case string:
		return strings.TrimSpace(val) != ""
	case map[string]any:
		return len(val) > 0
	case []any:
		return len(val) > 0
	}
	return true
}

// acpLegalStopReasons 是 ACP 规范允许出现在 result.stopReason 里的取值集合，
// 与 codeg 的反序列化器以及 pi-acp bundle 侧的 ACP_LEGAL_STOP_REASONS
// （deploy/docker/pi-acp-mcp-patched-dist.js）保持一致。"empty" 不在集合内
// （历史遗留值），由出口守卫就地映射为 "end_turn"。
var acpLegalStopReasons = map[string]bool{
	"end_turn":          true,
	"max_tokens":        true,
	"max_turn_requests": true,
	"refusal":           true,
	"cancelled":         true,
}

// stopReasonValueRe 定位行内 "stopReason":"..." 的取值字节段（容忍空白）。
var stopReasonValueRe = regexp.MustCompile(`"stopReason"\s*:\s*"([^"]*)"`)

// guardStopReasonLine 是 pump 转发出口的 stopReason 合法性守卫，只作用于最终
// 写给下游（codeg）的帧，不影响 TurnRetrier 内部的扣留与重试分类：
//   - 非 JSON-RPC 响应 / result 无 stopReason 的行（请求、通知、JSON-RPC
//     error 响应、残行）原样放行；
//   - stopReason 合法 → 原样放行；
//   - stopReason == "empty" → 只改写该取值字节为 "end_turn"，其余不动；
//   - 其余非法值（error/rejected/unknown/...）→ 整行改写为同 id 的
//     JSON-RPC error 响应（code -32603，message 优先取行内 error.message，
//     否则带原 stopReason），codeg 永远看不到非法 stopReason。
//
// 返回改写后的行与是否发生过改写。
func guardStopReasonLine(line []byte) ([]byte, bool) {
	resp, ok := parseServerResponse(line)
	if !ok || resp.stopReason == "" {
		return line, false
	}
	switch {
	case acpLegalStopReasons[resp.stopReason]:
		return line, false
	case resp.stopReason == "empty":
		m := stopReasonValueRe.FindSubmatchIndex(line)
		if m == nil {
			return line, false
		}
		out := append([]byte(nil), line[:m[2]]...)
		out = append(out, "end_turn"...)
		out = append(out, line[m[3]:]...)
		return out, true
	default:
		msg := fmt.Sprintf("agent turn ended with non-ACP stopReason %q", resp.stopReason)
		if resp.errMsg != "" {
			msg = resp.errMsg + " (stopReason=" + strconv.Quote(resp.stopReason) + ")"
		}
		out := []byte(`{"jsonrpc":"2.0","id":` + resp.id +
			`,"error":{"code":-32603,"message":` + strconv.Quote(msg) + `}}` + "\n")
		return out, true
	}
}

// guardStopReasonOut 对一段可能含多行的转发字节逐行过守卫，返回改写后的
// 字节与改写行数。无 "stopReason" 字样时原样返回（零开销快速路）。
func guardStopReasonOut(out []byte) ([]byte, int) {
	if !bytes.Contains(out, []byte(`"stopReason"`)) {
		return out, 0
	}
	var res []byte
	rewrites := 0
	for len(out) > 0 {
		i := bytes.IndexByte(out, '\n')
		var line []byte
		if i < 0 {
			line = out
			out = nil
		} else {
			line = out[:i+1]
			out = out[i+1:]
		}
		g, n := guardStopReasonLine(line)
		res = append(res, g...)
		rewrites += boolToInt(n)
	}
	return res, rewrites
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// writeDownstream 是 TurnRetryWriter 唯一的下游写出口：先过 stopReason
// 合法性守卫再写出，保证到 codeg 的最终转发帧一定合法。
func (w *TurnRetryWriter) writeDownstream(b []byte) error {
	out, rewrites := guardStopReasonOut(b)
	if rewrites > 0 && w.tr != nil {
		w.tr.logf("STOPREASON-GUARD rewrites=%d（非法 stopReason 已改写，不出下游）", rewrites)
	}
	_, err := w.out.Write(out)
	return err
}

// turnRetryWriter 是包在 stdout 外层的按行 writer：把服务端回来的每行先过
// TurnRetrier（扣住/改写 prompt 响应），其余原样写给下游。
// 部分行（无换行）缓存在内，Flush 时原样放行。
type TurnRetryWriter struct {
	mu   sync.Mutex
	out  io.Writer
	tr   *TurnRetrier
	part []byte
}

// NewTurnRetryWriter 构造 writer；tr 为 nil 时就是透传。构造时把 writer
// 注册为 TurnRetrier 的定时器放行通道（settle 宽限层 quiet/cap/cancel
// 到期直接写下游，不等下一帧）。
func NewTurnRetryWriter(out io.Writer, tr *TurnRetrier) *TurnRetryWriter {
	w := &TurnRetryWriter{out: out, tr: tr}
	if tr != nil {
		tr.SetDownstreamEmit(w.emitAsync)
	}
	return w
}

// emitAsync 供宽限层定时器回调使用：把放行的响应行直接写到下游。
// 与 Write 同锁串行，字节序与同步路径一致（恰好一次由状态机保证）。
func (w *TurnRetryWriter) emitAsync(b []byte) {
	if len(b) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.writeDownstream(b)
}

func (w *TurnRetryWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.part = append(w.part, p...)
	for {
		i := bytes.IndexByte(w.part, '\n')
		if i < 0 {
			break
		}
		line := append([]byte(nil), w.part[:i+1]...)
		w.part = w.part[i+1:]
		var out []byte
		if w.tr != nil {
			out = w.tr.ObserveServerLine(line)
		} else {
			out = line
		}
		if out == nil {
			continue
		}
		if err := w.writeDownstream(out); err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}

// Flush 写出残行与会话结束时扣住的响应（若有）。残行是不完整 JSON，直接放行。
func (w *TurnRetryWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.part) > 0 {
		line := w.part
		w.part = nil
		if err := w.writeDownstream(line); err != nil {
			return err
		}
	}
	if w.tr != nil {
		if held := w.tr.Flush(); held != nil {
			return w.writeDownstream(held)
		}
	}
	return nil
}
