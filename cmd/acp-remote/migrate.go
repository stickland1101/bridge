package main

// 跨租约会话迁移（ROOTFIX-L3）。
//
// 场景：codeg 侧一条 ACP 会话正在跑，执行端（Colab runtime）被突然回收——
// 1006 断开、同租约 resume 也判死（resume_expired）。以前 acp-remote 直接
// stepFatal，codeg 上就是一条 cancelled 的空壳。
//
// 现在：会话文件与 git 快照已经持续同步在控制面（见 session_sync.go），
// 于是可以换一条健康租约，把「会话文件 + 工作区 + git 状态」推过去，在新
// adapter 上 initialize + session/load 重建同一条 ACP 会话，然后继续把
// codeg 的字节流转发过去。对 codeg 来说 sessionId/trace/external_id 都没变，
// 会话继续跑。
//
// 预算是硬的：总时长 10 分钟、最多 3 条租约；只有预算耗尽才 fatal。
// BRIDGE_SESSION_MIGRATE=0 退回旧行为（传输死亡即致命）。
//
// 边界：不重放旧租约上已发出的 stdin（新 adapter 是全新进程，重放
// initialize/session/new 会造成重复响应与重复建会话）；被打断的终端命令
// 按「命令中断」处理，不伪造结果。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/piauth"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/procsample"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/sessionclient"
	"github.com/stickland1101/bridge/internal/sessionfile"
	"github.com/stickland1101/bridge/internal/sessionlog"
)

// migrationConfig 是迁移的预算参数（env 可覆盖，便于灰度/回滚）。
type migrationConfig struct {
	enabled   bool
	total     time.Duration // 总预算
	maxLeases int           // 最多换几条租约
	recheck   time.Duration // 没有健康租约时的再准入周期
	// takeoverAttempts 是同一目标租约上 session/load 超时/传输错误的重试次数。
	// 以前一次 i/o timeout 就换租约（colab-d 19005），白烧一条租约；
	// 单次超时很可能是目标端瞬间卡顿，预算内重试一次比换端便宜。
	takeoverAttempts int
	takeoverDelay    time.Duration

	// 加载阶段的四段时间预算（ROOTFIX-L3FIX4）。
	//
	// L5 判据是「死亡确认 + 加载/重试/降级 ≤ 120s」，所以加载阶段绝不能
	// 用一次长超时把预算全吃掉：首次 load 25s，短暂卡顿时原样重试 15s，
	// 还不行就降级成空会话（12s）并重放最后一条 user prompt。三者都受
	// loadBudget 硬约束，每次尝试的超时都会被剩余预算裁短。
	loadTimeout         time.Duration
	loadRetryTimeout    time.Duration
	loadDegradedTimeout time.Duration
	loadBudget          time.Duration
	// minLoadTimeout 是「还值得再试一次」的最小剩余预算。
	minLoadTimeout time.Duration

	// leaseRetries 是同一目标租约上「瞬时失败」的重试上限（FI-FIX-20261206）。
	// 一次 session/load i/o timeout 只是目标端瞬间卡顿，不该直接等于
	// 「这条租约作废」——旧实现就是这么把 3 条冷却中的租约烧成 exhausted 的。
	leaseRetries int
}

// loadPhaseWorstCase 是加载阶段（首次 + 重试 + 降级 + 两次间隔）的最坏总耗时。
//
// 用来对着 L5 判据做预算断言：死亡确认（实测 51s，按 55s 留余量）+ 这个
// 值必须 ≤ 120s。
func (c migrationConfig) loadPhaseWorstCase() time.Duration {
	return c.loadTimeout + c.takeoverDelay +
		c.loadRetryTimeout + c.takeoverDelay +
		c.loadDegradedTimeout
}

// deathConfirmReserve 是租约死亡确认（1006 + 同租约 resume 判死）的预算余量。
// L5R2 实测 51s（P3 conv 1857：00:35:41 死亡 -> 00:36:32 确认）。
const deathConfirmReserve = 55 * time.Second

// minCooldownMargin 是「等冷却」时必须给后续尝试留的余量：等到只剩
// 0 秒再去拨号，等于把最后一次机会扔掉。冷却等待最多等到
// deadline - minCooldownMargin。
const minCooldownMargin = 5 * time.Second

// maxMigrationCooldownWait 是单次「等冷却」的最长跨度（MIGRATION-COOLDOWN-0018）。
// 候选全冷却时按最短剩余冷却退避，但一次最多睡这么久就重选：期间可能有
// 新租约入池、健康翻转或大会话被取消，长睡会把它们全错过。
const maxMigrationCooldownWait = 30 * time.Second

// cooldownReserve 是等冷却后必须留在预算内的余量。固定 5s 余量会把秒级
// 冷却（如剩 1s）在预算边缘误判耗尽：1s 冷却留 1s 余量足够完成一次被
// 剩余预算裁短的接管尝试；长冷却仍按原来的 5s 余量走。
func cooldownReserve(cool time.Duration) time.Duration {
	if cool <= 0 {
		return 0
	}
	if cool < minCooldownMargin {
		return cool
	}
	return minCooldownMargin
}

// 预检拒绝文案里的剩余冷却（sched shortDuration 形式：1s / 12m / 2h05m）。
var cooldownLeftRe = regexp.MustCompile(`cooldown:?\s+([0-9]+h(?:[0-9]+m)?|[0-9]+m(?:[0-9]+s)?|[0-9]+s)\s+left`)
var cooldownUntilRe = regexp.MustCompile(`cooldown until\s+([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]+(?:Z|[+-][0-9:]+))`)

// shortestCooldownInText 从拒绝/原因文案里解析最短的剩余冷却。
func shortestCooldownInText(text string, now time.Time) time.Duration {
	var best time.Duration
	consider := func(d time.Duration) {
		if d > 0 && (best == 0 || d < best) {
			best = d
		}
	}
	for _, m := range cooldownLeftRe.FindAllStringSubmatch(text, -1) {
		if d, err := time.ParseDuration(m[1]); err == nil {
			consider(d)
		}
	}
	for _, m := range cooldownUntilRe.FindAllStringSubmatch(text, -1) {
		if t, err := time.Parse(time.RFC3339, m[1]); err == nil {
			consider(t.Sub(now))
		}
	}
	return best
}

type namedCooldown struct {
	name string
	left time.Duration
}

// cooldownProgress 跟踪「正在等的这条冷却」的绝对解冻点。正常冷却只会
// 随时间缩短；同一来源的解冻点反而后移，说明它被别的失败反复刷新，
// 再等下去也换不来尝试窗口。
type cooldownProgress struct {
	source   string
	deadline time.Time
	waited   time.Duration
}

// migrationHealthCooldowns 刷新并返回健康账本里仍在冷却的后端（按剩余
// 时长升序）。线上预检用的是每次现开的 Manager 读盘健康快照，冷却候选
// 根本不会出现在 targets 里，runner 自带 mgr 的内存快照又可能过期——
// 两边不一致正是 5294「候选全冷却只剩 1s 却判耗尽」的根因之一。
//
// exclude 是明确不再可能承接迁移的名字（源租约等）：它们的冷却与本次
// 迁移无关，等它们只会把预算睡光（PI-110：attempts=0 却被无关冷却吃满）。
func (r *acpRunner) migrationHealthCooldowns(now time.Time, exclude map[string]bool) []namedCooldown {
	if r == nil || r.mgr == nil || r.mgr.Colab == nil {
		return nil
	}
	r.mgr.Colab.Reload()
	var out []namedCooldown
	for name, h := range r.mgr.Colab.Health {
		if exclude[name] {
			continue
		}
		if h.CooldownUntil <= now.Unix() {
			continue
		}
		out = append(out, namedCooldown{name, time.Duration(h.CooldownUntil-now.Unix()) * time.Second})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].left != out[j].left {
			return out[i].left < out[j].left
		}
		return out[i].name < out[j].name
	})
	return out
}

// migrationDeadline 是 L5 判据：迁移总时长（含死亡确认）≤ 120s。
const migrationDeadline = 120 * time.Second

func migrationConfigFromEnv() migrationConfig {
	c := migrationConfig{
		enabled:   true,
		total:     10 * time.Minute,
		maxLeases: 3,
		recheck:   15 * time.Second,
		// 2 次真实 load = 首次 + 1 次原样重试；之后一定走降级。
		takeoverAttempts:    2,
		takeoverDelay:       2 * time.Second,
		loadTimeout:         25 * time.Second,
		loadRetryTimeout:    15 * time.Second,
		loadDegradedTimeout: 12 * time.Second,
		loadBudget:          60 * time.Second,
		minLoadTimeout:      200 * time.Millisecond,
		leaseRetries:        3,
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_MIGRATE")); v == "0" || strings.EqualFold(v, "off") || strings.EqualFold(v, "false") {
		c.enabled = false
	}
	if d := durationEnv("BRIDGE_SESSION_MIGRATE_BUDGET"); d > 0 {
		c.total = d
	}
	if n := atoiOrTolerant(envOr("BRIDGE_SESSION_MIGRATE_LEASES", "3"), 3); n > 0 {
		c.maxLeases = n
	}
	if d := durationEnv("BRIDGE_SESSION_MIGRATE_RECHECK"); d > 0 {
		c.recheck = d
	}
	if n := atoiOrTolerant(envOr("BRIDGE_SESSION_MIGRATE_TAKEOVER_ATTEMPTS", "2"), 2); n > 0 {
		c.takeoverAttempts = n
	}
	if d := durationEnv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY"); d > 0 {
		c.takeoverDelay = d
	}
	if d := durationEnv("BRIDGE_MIGRATE_LOAD_TIMEOUT"); d > 0 {
		c.loadTimeout = d
	}
	if d := durationEnv("BRIDGE_MIGRATE_LOAD_RETRY_TIMEOUT"); d > 0 {
		c.loadRetryTimeout = d
	}
	if d := durationEnv("BRIDGE_MIGRATE_LOAD_DEGRADED_TIMEOUT"); d > 0 {
		c.loadDegradedTimeout = d
	}
	if d := durationEnv("BRIDGE_MIGRATE_LOAD_BUDGET"); d > 0 {
		c.loadBudget = d
	}
	if n := atoiOrTolerant(envOr("BRIDGE_SESSION_MIGRATE_LEASE_RETRIES", "3"), 3); n >= 0 {
		c.leaseRetries = n
	}
	if c.loadBudget > c.total {
		c.loadBudget = c.total
	}
	return c
}

// reasonRetryable 判断失败原因是不是「目标端暂时卡住」类（可以原样重试）。
func reasonRetryable(reason string) bool {
	r := strings.ToLower(reason)
	for _, needle := range []string{"i/o timeout", "等待响应超时", "unexpected eof", "connection reset", "use of closed", "broken pipe"} {
		if strings.Contains(r, needle) {
			return true
		}
	}
	return false
}

// loadFailureRetryable 判断 session/load 的错误是否值得在同一租约上原样重试。
// 参数错误（-32602）、unknown sessionId 等 adapter 明确拒绝不重试。
func loadFailureRetryable(err error) bool {
	if err == nil {
		return false
	}
	if strings.Contains(strings.ToLower(err.Error()), "invalid params") {
		return false
	}
	return reasonRetryable(err.Error())
}

// takeoverRetryable 判断 session/load 失败是否是「目标端暂时卡住」类。
// adapter 明确拒绝（unknown sessionId 等）不重试，避免把预算烧在坏文件上。
func takeoverRetryable(reason string) bool {
	r := strings.ToLower(reason)
	if !strings.Contains(r, "takeover failed") {
		return false
	}
	return reasonRetryable(r)
}

func durationEnv(key string) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0
	}
	return d
}

// migrationOn 表示是否启用跨租约迁移。
func (r *acpRunner) migrationOn() bool {
	return migrationConfigFromEnv().enabled
}

// leaseKey identifies a runtime even when preflight returns it under another backend name.
func leaseKey(t preflight.Target) string {
	if t.Lease.ID != "" {
		return "id:" + t.Lease.ID
	}
	if t.Health.RuntimeID != "" {
		return "id:" + t.Health.RuntimeID
	}
	if t.Lease.Backend != "" {
		return "lease:" + t.Lease.Backend
	}
	return "backend:" + t.Backend.Name
}

type leaseGeneration struct {
	identity string
	started  int64
}

func migrationLeaseGeneration(t preflight.Target) leaseGeneration {
	return leaseGeneration{identity: leaseKey(t), started: t.Lease.Started}
}

// migrationTried tracks attempts within one observed candidate set. The source
// stays excluded until its generation changes or a health transition is observed.
type migrationTried struct {
	source   leaseGeneration
	attempts map[leaseGeneration]bool
	previous map[leaseGeneration]bool
	// excluded 是源租约的别名集合：健康账本里的这些冷却不再驱动等待。
	excluded map[string]bool
}

// newMigrationTried 构造一份以 source 为已排除源租约的 tried-set。
func newMigrationTried(source preflight.Target) *migrationTried {
	t := &migrationTried{source: migrationLeaseGeneration(source)}
	for _, name := range []string{source.Backend.Name, source.Lease.Backend} {
		if name == "" {
			continue
		}
		if t.excluded == nil {
			t.excluded = make(map[string]bool)
		}
		t.excluded[name] = true
	}
	return t
}

func (t *migrationTried) mark(target preflight.Target) {
	if t.attempts == nil {
		t.attempts = make(map[leaseGeneration]bool)
	}
	t.attempts[migrationLeaseGeneration(target)] = true
}

func (t *migrationTried) refresh(current map[leaseGeneration]bool) {
	if t.previous != nil {
		oldHealth, wasPresent := t.previous[t.source]
		newHealth, isPresent := current[t.source]
		if wasPresent && isPresent && oldHealth != newHealth {
			t.source = leaseGeneration{}
			// 源租约 generation 已翻新，同名后端可能是新的可迁移租约，
			// 不再把它的冷却排除在等待之外。
			t.excluded = nil
		}
		membershipChanged := len(t.previous) != len(current)
		for lease := range current {
			if _, present := t.previous[lease]; !present {
				membershipChanged = true
			}
		}
		if membershipChanged {
			clear(t.attempts)
		} else {
			for lease := range t.attempts {
				if current[lease] && !t.previous[lease] {
					delete(t.attempts, lease)
				}
			}
		}
	}
	t.previous = current
}

func (t *migrationTried) contains(lease leaseGeneration) bool {
	return lease == t.source || t.attempts[lease]
}

// migrationLeaseDead 判断一条候选租约是否已经不可能承接迁移，返回原因
// （空串=还活着）。这里只信租约文件里明确的终态/过期/排空信号，以及
// relay 已判死的执行端；不猜“可能快死了”。
func (r *acpRunner) migrationLeaseDead(t preflight.Target, now time.Time) string {
	l := t.Lease
	switch strings.ToLower(strings.TrimSpace(l.Status)) {
	case "", "active", "starting":
	default:
		return "lease " + l.Status
	}
	if l.Degraded {
		return "lease degraded"
	}
	if l.Draining {
		return "lease draining"
	}
	if l.ExpiresAt > 0 && l.ExpiresAt <= now.Unix() {
		return "lease expired"
	}
	// 被 kill 的租约在租约文件里可能还写着 active，但 relay 的死亡信号是
	// 秒级到的：直接排除，不等下一轮健康探测把候选标成 unhealthy。
	for _, name := range []string{t.Backend.Name, l.Backend} {
		if name == "" {
			continue
		}
		if mark, dead := r.mgr.ExecutorDead(name, now); dead {
			return sched.DeadReason(mark)
		}
	}
	return ""
}

// migrationLedger 把「尝试次数」与「墙钟」分开记账（FI-FIX-20261206）。
//
// 旧实现把两者混成同一笔：选中一条租约立刻 mark 成「已试」，一次
// session/load 的 i/o timeout 就吃掉一条租约名额；三条 admit 但实际在
// 健康冷却里的租约各烧一轮后，251s 就报「预算耗尽（10m0s）」，而墙钟
// 还剩 6 分钟没用。这里明确分开：
//   - attempts：真正占用「最多 N 条租约」名额的尝试（判定该租约不可用）；
//   - retries：同一租约上的瞬时失败重试（i/o timeout 类），不占名额；
//   - cooldownWaits：等某条租约冷却到期的时间，不占名额也不计失败。
//
// 三者都受墙钟 deadline 硬约束：账本只解释「为什么结束」，不放宽预算。
type migrationLedger struct {
	start         time.Time
	deadline      time.Time
	maxLeases     int
	roundUsed     int // 本轮已占用的租约名额（重驱时归零）
	attempts      int // 全程占用的租约名额合计
	retries       int // 同一租约瞬时重试次数
	maxRetries    int
	cooldownWaits int
	cooldownSpent time.Duration
}

func newMigrationLedger(start time.Time, cfg migrationConfig) *migrationLedger {
	return &migrationLedger{
		start: start, deadline: start.Add(cfg.total),
		maxLeases: cfg.maxLeases, maxRetries: cfg.leaseRetries,
	}
}

func (l *migrationLedger) wall() time.Duration { return time.Since(l.start) }

// slotsLeft 报告本轮还能不能再试一条租约。
func (l *migrationLedger) slotsLeft() bool { return l.roundUsed < l.maxLeases }

// canRetry 报告同一租约上的瞬时重试还有没有余额。
func (l *migrationLedger) canRetry() bool { return l.retries < l.maxRetries }

func (l *migrationLedger) bumpLease() { l.roundUsed++; l.attempts++ }
func (l *migrationLedger) bumpRetry() { l.retries++ }

func (l *migrationLedger) bumpCooldown(d time.Duration) {
	l.cooldownWaits++
	l.cooldownSpent += d
}

// resetRound 给「耗尽后重驱一次」重新开一轮名额（attempts 不归零，账不造假）。
func (l *migrationLedger) resetRound() { l.roundUsed = 0 }

// wallExhausted 表示墙钟（而不是次数）已经用完。
func (l *migrationLedger) wallExhausted(now time.Time) bool { return !now.Before(l.deadline) }

// text 是给日志/终稿文案用的账本摘要。
func (l *migrationLedger) text() string {
	return fmt.Sprintf("attempts=%d(round=%d/%d) retries=%d cooldown_waits=%d cooldown=%s wall=%s/%s",
		l.attempts, l.roundUsed, l.maxLeases, l.retries, l.cooldownWaits,
		l.cooldownSpent.Round(time.Millisecond), l.wall().Round(time.Second),
		time.Duration(l.deadline.Sub(l.start)).Round(time.Second))
}

// migrationCooldownLeft 返回该目标在 sched 健康账本里还剩多少冷却时间。
//
// 冷却中的租约「不是已经试过」，只是「还没到点」：选路必须能把它和
// 失败区分开，否则一边烧名额一边假装在尝试（FI-FIX-20261206 根因之一）。
func (r *acpRunner) migrationCooldownLeft(t preflight.Target, now time.Time) time.Duration {
	if r == nil || r.mgr == nil || r.mgr.Colab == nil {
		return 0
	}
	var left time.Duration
	for _, name := range []string{t.Backend.Name, t.Lease.Backend} {
		if name == "" {
			continue
		}
		h := r.mgr.Colab.Health[name]
		if h.CooldownUntil <= now.Unix() {
			continue
		}
		if d := time.Duration(h.CooldownUntil-now.Unix()) * time.Second; d > left {
			left = d
		}
	}
	return left
}

func migrationTargetName(t preflight.Target) string {
	if t.Lease.Backend != "" {
		return t.Lease.Backend
	}
	return t.Backend.Name
}

// exhaustedReason 给 phase=exhausted 一个能看懂的 result：有明确的
// 「无可换租约」原因时带上原因；否则保持旧文案 budget_exhausted。
func exhaustedReason(noAlt string) string {
	if strings.TrimSpace(noAlt) == "" {
		return "budget_exhausted"
	}
	return "no_alternative_lease: " + noAlt
}

// currentBackend 返回当前会话实际所在的后端名（迁移后 targets[i] 会过期）。
func (r *acpRunner) currentBackend(targets []preflight.Target, i int) string {
	r.dispatchMu.Lock()
	b := r.backend
	r.dispatchMu.Unlock()
	if b != "" {
		return b
	}
	if i >= 0 && i < len(targets) {
		return targets[i].Backend.Name
	}
	return ""
}

// migrateEvent 写一条迁移事件（sessionlog + tasklog + stderr）。
//
// 可视性是 spec 的硬要求：出问题时必须能一眼看出「哪条会话、从哪条租约迁到
// 哪条、花了多久、成不成」。
func (r *acpRunner) migrateEvent(phase, from, to string, dur time.Duration, result string, fail bool) {
	// 空字段会让日志读不出来（L5R3：migrate phase=start from=agent to= dur=0s）：
	// 无目标一律写成 -，不要留空。
	if to == "" {
		to = "-"
	}
	if from == "" {
		from = "-"
	}
	detail := fmt.Sprintf("migrate phase=%s from=%s to=%s dur=%s result=%s",
		phase, from, to, dur.Round(time.Millisecond), result)
	r.sessionEvent(sessionlog.KindMigrate, detail, fail)
	if r.appendTask != nil {
		rec := r.rec
		rec.Phase = "migrate"
		rec.Backend = to
		rec.FallbackFrom = from
		rec.Reason = detail
		rec.DurMS = dur.Milliseconds()
		rec.ErrorCode = result
		if fail {
			rec.Error = detail
		} else {
			rec.Error = ""
		}
		r.appendTask(rec)
	}
	fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s MIGRATE phase=%s from=%s to=%s dur=%s result=%s\n",
		r.cfg.trace, phase, from, to, dur.Round(time.Millisecond), result)
}

// migrationTarget 选一条健康租约（排除已用过的），preflight 拒绝时每
// recheck 周期重试，直到预算耗尽。
func (r *acpRunner) migrationTarget(deadline time.Time, tried *migrationTried, recheck time.Duration) (preflight.Target, bool) {
	t, ok, _ := r.migrationTargetWithReason(deadline, tried, recheck)
	return t, ok
}

// migrationTargetWithReason 与 migrationTarget 相同，但额外返回「为什么没
// 换成租约」：预算耗尽前一条都没选到时，迁移必须显式登记原因，而不是
// 静默 phase=exhausted budget_exhausted。
//
// 选路规则（ROOTFIX-L5FIX F2）：
//   - 跳过 tried 里的租约（含所有别名）；
//   - 跳过已死/已过期/已排空/执行端已判死的租约——绝不把会话迁到刚被
//     kill 的那条上；
//   - 明确全死时立即返回；已试候选或空候选按 recheck 观察变化；
//   - 候选全冷却时按最短剩余冷却退避等待（上限 maxMigrationCooldownWait），
//     秒级冷却在预算内必须等解冻重试，不得因 recheck/固定余量判耗尽
//     （MIGRATION-COOLDOWN-0018）。
func (r *acpRunner) migrationTargetWithReason(deadline time.Time, tried *migrationTried, recheck time.Duration) (preflight.Target, bool, string) {
	return r.migrationTargetLedger(deadline, tried, recheck, nil)
}

// migrationTargetLedger 是 migrationTargetWithReason 的账本版（FI-FIX-20261206）：
// 额外的 *migrationLedger 用来把「冷却等待」计入账本，而不是算成一次失败尝试。
// nil 时行为与旧签名完全一致（旧单测不受影响）。
func (r *acpRunner) migrationTargetLedger(deadline time.Time, tried *migrationTried, recheck time.Duration, ledger *migrationLedger) (preflight.Target, bool, string) {
	opts := r.opts
	opts.Want = ""
	lastWhy := ""
	var coolProgress cooldownProgress
	for {
		if r.ctx.Err() != nil || !r.migrationOn() || !r.migrationNow().Before(deadline) {
			return preflight.Target{}, false, lastWhy
		}
		var targets []preflight.Target
		rejected := ""
		if r.admitFn != nil {
			targets = r.admitFn(opts)
		} else {
			targets, rejected = remoteTargets(r.cfg.rt, r.ctx, "", opts, true, r.cfg.trace)
		}
		now := r.migrationNow()
		candidates := make(map[leaseGeneration]int, len(targets))
		health := make(map[leaseGeneration]bool, len(targets))
		dead := make([]string, len(targets))
		for i, target := range targets {
			lease := migrationLeaseGeneration(target)
			dead[i] = r.migrationLeaseDead(target, now)
			// Stage7: a terminal lease death ends that lease's capabilities
			// (no-op when BRIDGE_CRED_LEASE_END is off).
			r.noteDeadLeaseCred(target, dead[i])
			if previous, duplicate := candidates[lease]; duplicate {
				prefer := dead[previous] != "" && dead[i] == "" ||
					dead[previous] == "" && dead[i] == "" && targets[previous].Inflight == "" && target.Inflight != ""
				if !prefer {
					continue
				}
			}
			candidates[lease] = i
			health[lease] = dead[i] == ""
		}
		tried.refresh(health)
		var coolWait time.Duration
		var earliestCool time.Duration
		earliestCoolName := ""
		// coolBlocking 表示「本次选不到是因为候选在冷却」（targets 里未试过的
		// 冷却候选，或线上预检把冷却候选全过滤掉后 targets 为空）。只有
		// 这种情形才适用下方的「冷却等不起就立刻收场」；「候选都已试过、
		// 只是 recheck 等新租约入池」不是冷却阻塞，不得提前终止。
		coolBlocking := len(targets) == 0
		if len(targets) > 0 {
			sel := -1
			shouldRecheck := false
			var skipped []string
			// cooling 是「活着但还在健康冷却」的候选：它们既不是已试过，
			// 也不是死的，只能等；等到点必须重选，而不是当成失败烧名额。
			var cooling []string
			for i, target := range targets {
				lease := migrationLeaseGeneration(target)
				if candidates[lease] != i {
					continue
				}
				if dead[i] != "" {
					shouldRecheck = shouldRecheck || tried.attempts[lease]
					skipped = append(skipped, migrationTargetName(target)+": "+dead[i])
					continue
				}
				shouldRecheck = true
				if tried.contains(lease) {
					skipped = append(skipped, migrationTargetName(target)+": 已试过")
					continue
				}
				if left := r.migrationCooldownLeft(target, now); left > 0 {
					cooling = append(cooling, fmt.Sprintf("%s: cooldown %s left", migrationTargetName(target), left.Round(time.Second)))
					if earliestCool == 0 || left < earliestCool {
						earliestCool = left
						earliestCoolName = migrationTargetName(target)
					}
					continue
				}
				sel = i
				break
			}
			// ROOTFIX-L3FIX2：本次 Choose 最多记一笔预留，只有被选中的落点
			// 能承接它；其余（已被试过的租约、死租约、或直接被拒的排列）
			// 一律交还，不能把预留挂在弃用的目标上靠 TTL 兜底。
			released := make(map[string]bool)
			for _, target := range targets {
				id := target.Inflight
				if id != "" && !released[id] && (sel < 0 || id != targets[sel].Inflight) {
					r.discardInflight(id)
					released[id] = true
				}
			}
			if sel >= 0 {
				return targets[sel], true, ""
			}
			switch {
			case len(cooling) > 0 && len(skipped) == 0:
				lastWhy = "全部候选在冷却: " + strings.Join(cooling, "; ")
			case len(cooling) > 0:
				lastWhy = "全部候选不可用: " + strings.Join(append(skipped, cooling...), "; ")
			default:
				lastWhy = "全部候选不可用: " + strings.Join(skipped, "; ")
			}
			if !shouldRecheck {
				return preflight.Target{}, false, lastWhy
			}
			// 未试过的冷却候选先记下最早解冻点，统一在下方按最短冷却
			// 退避等待（MIGRATION-COOLDOWN-0018），而不是只覆盖这条路径。
			coolWait = earliestCool
			coolBlocking = len(cooling) > 0
		} else {
			if rejected == "" {
				rejected = "预检无可用目标"
			}
			lastWhy = rejected
		}
		// 统一冷却等待（MIGRATION-COOLDOWN-0018）：线上预检会把冷却候选
		// 直接过滤掉（targets 为空），旧代码只等 targets 里未试过的冷却
		// 候选，于是落到 recheck 空转，并在 now+recheck>deadline 时把
		// 「只剩 1s 就解冻」的候选判耗尽（5294/5300）。现在从三处取最短
		// 剩余冷却：targets 里的最早解冻、拒绝文案、刷新后的健康账本；
		// 在预算内按它退避（单次上限 maxMigrationCooldownWait），日志与
		// 终局原因都带候选名与剩余冷却。冷却等不起时才落回 recheck 路径，
		// 真无候选仍由墙钟预算终止。
		{
			// 只有 targets 为空（预检把冷却候选全过滤掉）时才让健康账本
			// 驱动等待。targets 非空但都已试过/已死时，账本里其他后端的冷却
			// 与本次迁移无关，等它只会吃满预算（PI-110 回归）。
			var healthCool []namedCooldown
			if len(targets) == 0 {
				healthCool = r.migrationHealthCooldowns(now, tried.excluded)
			}
			if len(targets) == 0 && len(healthCool) > 0 && !strings.Contains(lastWhy, "cooldown") {
				parts := make([]string, len(healthCool))
				for i, c := range healthCool {
					parts[i] = fmt.Sprintf("%s: cooldown %s left", c.name, c.left.Round(time.Second))
				}
				lastWhy = "全部候选在冷却: " + strings.Join(parts, "; ")
			}
			if coolWait == 0 {
				coolWait = shortestCooldownInText(lastWhy, now)
			}
			if len(healthCool) > 0 && (coolWait == 0 || healthCool[0].left < coolWait) {
				coolWait = healthCool[0].left
			}
			if coolWait > 0 {
				// 冷却来源必须可追踪：同一来源的绝对解冻点只会随时间前移而
				// 不变（Unix 秒取整误差 ≤1s）。若它在等待后反而后移，说明
				// 冷却被其他失败反复刷新，继续睡不会换来尝试窗口
				// （PI-110：pi 1.10 启动失败使冷却滚动，attempts=0 吃满预算）。
				coolSource := ""
				if earliestCoolName != "" && coolWait == earliestCool {
					coolSource = "lease:" + earliestCoolName
				} else if len(healthCool) > 0 && coolWait == healthCool[0].left {
					coolSource = "health:" + healthCool[0].name
				}
				if coolSource != "" {
					expected := now.Add(coolWait)
					if coolProgress.source == coolSource && expected.After(coolProgress.deadline) {
						futile := fmt.Sprintf("冷却没有随等待缩短: %s 已等 %s，解冻点反而后移到剩余 %s；继续等只会吃满预算",
							strings.TrimPrefix(coolSource, "lease:"), coolProgress.waited.Round(time.Second), coolWait.Round(time.Second))
						if strings.TrimSpace(lastWhy) == "" {
							lastWhy = futile
						} else {
							lastWhy += "; " + futile
						}
						return preflight.Target{}, false, lastWhy
					}
					if coolProgress.source != coolSource {
						coolProgress = cooldownProgress{source: coolSource, deadline: expected}
					}
				}
				// MIGRATION-COOLDOWN-0019：先判「等得值不值」。冷却解冻后
				// 若剩不下 cooldownReserve 的尝试窗口，这一次尝试注定被裁成
				// 几秒而失败，继续睡只会把整段预算耗光（线上 efe75720：
				// cooldown 9m50 吃掉 9m50/10m，attempts=0）。这种冷却立即按
				// 明细终止，让上层尽早收场/降级，而不是干等到 deadline。
				reserve := cooldownReserve(coolWait)
				left := deadline.Sub(now)
				if coolBlocking && coolWait+reserve > left {
					grace := left - coolWait
					if grace < 0 {
						grace = 0
					}
					futile := fmt.Sprintf("冷却等不起: 最短解冻后只剩 %s，需 ≥ %s 才算一次有效尝试",
						grace.Round(time.Millisecond), reserve)
					if strings.TrimSpace(lastWhy) == "" {
						lastWhy = futile
					} else {
						lastWhy += "; " + futile
					}
					return preflight.Target{}, false, lastWhy
				}
				wait := coolWait
				if wait > maxMigrationCooldownWait {
					wait = maxMigrationCooldownWait
				}
				if budget := left - reserve; budget < wait {
					wait = budget
				}
				if wait > 0 {
					if r.cfg.rt != nil {
						for _, b := range r.cfg.rt.Config().Backends {
							r.cfg.rt.Invalidate(b.Name)
						}
					}
					r.logf("MIGRATE-COOLDOWN-WAIT trace=%s 等待冷却租约 %s（最早解冻，上限 %s），原因: %s",
						r.cfg.trace, wait.Round(time.Millisecond), maxMigrationCooldownWait, lastWhy)
					if ledger != nil {
						ledger.bumpCooldown(wait)
					}
					if !r.migrationSleep(wait) {
						return preflight.Target{}, false, lastWhy
					}
					coolProgress.waited += wait
					continue
				}
			}
		}
		if r.cfg.rt != nil {
			for _, b := range r.cfg.rt.Config().Backends {
				r.cfg.rt.Invalidate(b.Name)
			}
		}
		if r.migrationNow().Add(recheck).After(deadline) {
			return preflight.Target{}, false, lastWhy
		}
		r.logf("MIGRATE-ADMIT-WAIT trace=%s 无健康租约，%s 后重试: %s", r.cfg.trace, recheck, lastWhy)
		if !r.migrationSleep(recheck) {
			return preflight.Target{}, false, lastWhy
		}
	}
}

// prepareMigrationLease 把新租约准备到「可以建会话」：目录、工作区、认证、
// 环境下发。与 runTargets 的候选准备保持同一套动作，只是不重跑探针。
func (r *acpRunner) prepareMigrationLease(ctx context.Context, target preflight.Target) (*client.Client, []string, string, error) {
	b := target.Backend
	if direct, ok := leaseDirectURL(r.f.cfgPath, target.Lease.Backend); ok && direct != b.URL {
		b.URL = direct
		b.FallbackURL = ""
	}
	c := client.New(b)
	c.StickyTrace = envFileTrace(r.cfg.trace)
	r.activeClient.Store(c)
	if err := ensureRemoteDir(ctx, c, r.cfg.remoteCwd); err != nil {
		return c, nil, "", fmt.Errorf("mkdir remote cwd: %w", err)
	}
	// 迁移租约和首次派发一样要装 MCP 隧道客户端并下发 secret/url：新租约
	// 是全新执行端，没有 wrapper 二进制也没有 /tmp/.bridge-mcp.* 文件，
	// 接管的 session/load 里就算带着 codeg-mcp 配置也起不来——恢复后的
	// 工具清单缺 lane_notify（codeg-mcp 聚合器的工具）、模型落回 bash，
	// done 再也写不进 inbox。失败与首次派发同语义：显式失败（返回
	// error，迁移循环换租约、耗尽后终局收场），绝不再「记日志继续接管」
	// 成无 lane_notify 的降级会话（5268 fail-open 根因之一）。
	if r.f != nil && r.f.mcpTunnel {
		eff, err := ensureMCPTunnel(ctx, c, r.f.mcpURL, r.f.mcpSecret, r.f.mcpWrapper, r.f.verbose)
		if err != nil {
			r.mcpWrapperEffective.Store("")
			r.logf("MIGRATE-MCP-TUNNEL-ERR trace=%s to=%s err=%v", r.cfg.trace, target.Lease.Backend, err)
			return c, nil, "", fmt.Errorf("mcp tunnel prepare: %w", err)
		}
		r.mcpWrapperEffective.Store(eff)
		r.logf("MIGRATE-MCP-TUNNEL-OK trace=%s to=%s eff=%s", r.cfg.trace, target.Lease.Backend, eff)
	}
	if err := r.forcePushWorkspace(ctx, c); err != nil {
		return c, nil, "", fmt.Errorf("workspace push: %w", err)
	}
	if r.cfg.rt != nil && r.cfg.rt.Config().SyncPiAuth && sched.Class(r.cfg.agent) == "pi" {
		piauth.SyncAll(ctx, c, piauth.RemoteAgentDir(target.Health), "", r.logf)
	}
	if r.credRefresh.Enabled {
		runningVer := target.Health.BridgeVersion
		rep, rerr := r.refreshLaneForDispatch(ctx, c, target)
		r.logCredRefresh(target, rep, runningVer, rerr)
		if rerr != nil {
			return c, nil, "", fmt.Errorf("cred refresh: %w", rerr)
		}
		if !applyRefreshedLaneHealth(&target, rep, r.credRefresh.RequiredVersion) {
			return c, nil, "", fmt.Errorf("cred refresh did not verify lane readiness")
		}
	}
	envPairs := r.envPairsForSessionTmp(ctx, c, target.Health)
	// Stage4: a migration is a new lease, so it needs its own capability
	// bound to that lease. Do not replace the active handle until the new env
	// file is uploaded: a failed attempt must leave the serving lease's
	// capability intact while the migration loop retries.
	envPairs, newHandle, cerr := r.issueDispatchCredentialHandle(ctx, target, envPairs)
	if cerr != nil {
		r.discardDispatchHandle(newHandle, "migration-capability-unavailable")
		return c, nil, "", fmt.Errorf("capability-only: %w", cerr)
	}
	argv, envPath, err := buildArgv(ctx, c, r.f.adapter, r.f.adapterArgs, envPairs, r.f.envFile, r.cfg.trace)
	if err != nil {
		r.discardDispatchHandle(newHandle, "migration-env-upload-failed")
		return c, nil, "", fmt.Errorf("env upload: %w", err)
	}
	if newHandle != nil {
		r.credDispatch.replace(newHandle, r.credDispatch.logf, r.cfg.trace)
	}
	return c, argv, envPath, nil
}

// prepareMigrationPlacement prepares a migration destination through the
// strict Git placement path: prove the concrete lease, push the workspace,
// install the MCP tunnel, then mint a capability bound to that lease and gate
// the checkout with it. Unlike prepareMigrationLease it never publishes the
// client or MCP wrapper before the takeover succeeds, and it syncs Pi auth only
// to this verified lease (never SyncAll's rotating pool).
func (r *acpRunner) prepareMigrationPlacement(ctx context.Context, target preflight.Target) (*gitPlacement, []string, error) {
	p, err := r.connectGitPlacement(ctx, &target)
	if err != nil {
		return nil, nil, err
	}
	if err := r.forcePushWorkspace(ctx, p.client); err != nil {
		r.discardGitPlacement(p, "migration-workspace-push-failed")
		return nil, nil, fmt.Errorf("workspace push: %w", err)
	}
	if r.f != nil && r.f.mcpTunnel {
		eff, merr := ensureMCPTunnel(ctx, p.client, r.f.mcpURL, r.f.mcpSecret, r.f.mcpWrapper, r.f.verbose)
		if merr != nil {
			r.discardGitPlacement(p, "migration-mcp-tunnel-failed")
			r.logf("MIGRATE-MCP-TUNNEL-ERR trace=%s to=%s err=%v", r.cfg.trace, target.Lease.Backend, merr)
			return nil, nil, fmt.Errorf("mcp tunnel prepare: %w", merr)
		}
		p.mcpWrapper = eff
		r.logf("MIGRATE-MCP-TUNNEL-OK trace=%s to=%s eff=%s", r.cfg.trace, target.Lease.Backend, eff)
	}
	if err := r.prepareGitPlacement(ctx, target, p); err != nil {
		r.discardGitPlacement(p, "migration-placement-prepare-failed")
		return nil, nil, err
	}
	return p, p.argv(r.f), nil
}

// cleanupMigrationAttempt settles the per-attempt resources: a placement that
// did not take over is discarded (its env and pending capability), while a
// legacy attempt keeps the old env-file deletion.
func (r *acpRunner) cleanupMigrationAttempt(c *client.Client, envPath string, p *gitPlacement) {
	if p != nil {
		r.discardGitPlacement(p, "migration-attempt-settled")
		return
	}
	cleanupEnvFile(c, envPath)
}

// migrateSession 在租约级传输死亡后把会话迁到健康租约继续跑。
//
// 返回 (最终结果, 最终 client, fatal)。fatal 非空表示预算耗尽——此时任务
// 记录已写、调用方直接返回 fatal 文案。
func (r *acpRunner) migrateSession(src *client.Client, res sessionclient.Result, targets []preflight.Target, i int) (sessionclient.Result, *client.Client, *stepResult) {
	var source preflight.Target
	if i >= 0 && i < len(targets) {
		source = targets[i]
	}
	for {
		mres, mc, nextSource, fatal := r.migrateSessionRound(src, res, source, r.currentBackend(targets, i))
		if fatal != nil || mres.Exited || !mres.Migratable || r.ctx.Err() != nil ||
			(mres.ErrorCode != "stdin_offset_gap" && !r.migrationOn()) {
			return mres, mc, fatal
		}
		// A successful takeover ended the previous interruption. Time spent
		// running on the replacement and its later failure starts a new round.
		src, res, source = mc, mres, nextSource
	}
}

func (r *acpRunner) migrateSessionRound(src *client.Client, res sessionclient.Result, source preflight.Target, srcName string) (sessionclient.Result, *client.Client, preflight.Target, *stepResult) {
	cfg := migrationConfigFromEnv()
	start := time.Now()
	deadline := start.Add(cfg.total)
	// rebase 对账：2939 侧把旧实现拆成 migrateSession/migrateSessionRound，
	// tried-set 仍是 map[string]bool（按名字别名）；2951 侧改成按「租约身份+generation」
	// 跟踪。这里保留 2939 的函数切分与 srcName 日志语义，只把 tried-set 换成
	// 2951 的 migrationTried：源租约按 source 的 generation 排除（generation 变了
	// 就不再排除），旧签名里的 targets/i 在本轮已由调用方折算成 source/srcName。
	tried := newMigrationTried(source)
	r.mgr.NoteRemoteFailure(srcName, res.Reason)
	r.logf("MIGRATE-START trace=%s from=%s reason=%s code=%s budget=%s leases=%d",
		r.cfg.trace, srcName, res.Reason, res.ErrorCode, cfg.total, cfg.maxLeases)
	// phase=start 的 to=/dur= 不能在选到租约之前写：L5R3 的验收日志里
	// `to=` 是空的、`dur=0s`，看日志根本分不清「还没选到目标」与「目标叫空」。
	// 这里推迟到第一条租约选定时再写（to=真目标、dur=从开始到选定的耗时）；
	// 一条都没选到时由循环后的兜底写 to=-（显式无目标）与真实耗时。
	startEvent := func(to string) {
		r.migrateEvent("start", srcName, to, time.Since(start), res.ErrorCode, false)
	}

	// 接管的输入只捕一次：initialize 原报文、session/new 的 mcpServers、sid，
	// 以及 stdin 基准偏移。重试必须用完全相同的参数（ROOTFIX-L3FIX4：旧实现
	// 每次尝试都重新捕一遍，而 Rebase 已把旧 stdin 丢掉，第二次捕到 nil，
	// session/load 因此缺 mcpServers 被 adapter 回 -32602）。
	in := r.migrationInputs()
	// 隔离目录保留（MIGRATION-PRESERVE-WORK-2048）：趁源租约的 executor
	// API 还可达，从源端收获 /tmp/lane-* 等隔离目录的未提交工作，稍后
	// 在目标租约恢复到同名路径。源不可达不阻断迁移：发 warn 事件并在
	// 恢复提示里说明（migrate_preserve_source.go）。
	isoHarvest := &isolationHarvest{}
	if res.ErrorCode == "stdin_offset_gap" || r.migrationOn() {
		isoHarvest = r.harvestSourceIsolation(r.ctx, src)
	}
	defer isoHarvest.cleanup()
	if isoHarvest.Unreachable {
		r.migrateEvent("preserve-isolation-warn", srcName, "-", 0, unreachableIsoWarning(r.cfg.trace), true)
	}
	fullLoad := res.ErrorCode == "stdin_offset_gap"
	if fullLoad && src != nil {
		if s := r.currentSyncer(); s != nil {
			ctx, cancel := context.WithDeadline(r.ctx, deadline)
			s.pull(ctx, src, "stdin_offset_gap")
			cancel()
		}
	}
	cur, curName := src, srcName
	last := res
	announced := false
	// lastTo 是实际尝试过的最后一条目标租约（绝不用死掉的源租约填 to=）。
	lastTo := ""
	// noAlt 非空表示「有候选但没有一条能换 / 预检一直没有候选」，用于把
	// exhausted 的原因写清楚（F2：不再静默 budget_exhausted）。
	noAlt := ""
	// 源租约的会话已死，它占的那笔池内在途预留先交还（会话已不在它上面）。
	r.inflight.releaseAll()
	// 账本：尝试次数与墙钟分开记（FI-FIX-20261206，见 migrationLedger）。
	ledger := newMigrationLedger(start, cfg)
	// 读游标只认目标端回执；本轮从 0 起算，任何进度都要靠 confirm() 换来。
	cursor := session.ReadCursor{}
	redrives := 0
	for {
		if !ledger.slotsLeft() {
			// 名额用完 / 无可换租约：先把待处理 prompt 自动重驱一次（FI-2）。
			if redrives < 1 && r.promptInFlight() && time.Until(deadline) >= cfg.loadBudget+cfg.takeoverDelay {
				redrives++
				ledger.resetRound()
				tried = newMigrationTried(source)
				r.logf("MIGRATE-REDRIVE trace=%s reason=exhausted prompt_in_flight sid=%s ledger=%s",
					r.cfg.trace, r.currentSID(), ledger.text())
				r.migrateEvent("redrive", srcName, "-", ledger.wall(), "exhausted: re-drive pending prompt once", false)
				continue
			}
			break
		}
		if ledger.wallExhausted(time.Now()) || r.ctx.Err() != nil {
			break
		}
		if !fullLoad && !r.migrationOn() {
			r.logf("MIGRATE-OFF trace=%s（迁移被开关关闭，按老语义结束）", r.cfg.trace)
			break
		}
		// 上一轮（或迁移前）的预留已随换租约作废：改选前先交还，避免重选时叠加。
		r.inflight.releaseAll()
		target, ok, why := r.migrationTargetLedger(deadline, tried, cfg.recheck, ledger)
		if !ok {
			noAlt = why
			break
		}
		// 接手新租约的预留：绑定成功（OnWelcome）/失败/再改选都会交还。
		r.inflight.holdTarget(target)
		tried.mark(target)
		tgtName := migrationTargetName(target)
		lastTo = tgtName
		if !announced {
			announced = true
			startEvent(tgtName)
		}
		step := time.Now()
		var c *client.Client
		var argv []string
		var envPath string
		var placement *gitPlacement
		var err error
		if r.strictGitPlacement() {
			placement, argv, err = r.prepareMigrationPlacement(r.ctx, target)
			if placement != nil {
				c = placement.client
			}
		} else {
			c, argv, envPath, err = r.prepareMigrationLease(r.ctx, target)
		}
		if err != nil {
			r.logf("MIGRATE-PREPARE-ERR trace=%s to=%s err=%v", r.cfg.trace, tgtName, err)
			r.migrateEvent("prepare", curName, tgtName, time.Since(step), err.Error(), true)
			ledger.bumpLease()
			cur, curName = c, tgtName
			continue
		}
		// 会话文件是迁移的核心：先把它落到新租约的 sessions 根下，
		// 再做 session/load（否则新 adapter 只会回 unknown sessionId）。
		remotePath := ""
		degraded := false
		s := r.currentSyncer()
		if fullLoad && s == nil {
			r.cleanupMigrationAttempt(c, envPath, placement)
			r.logf("MIGRATE-LOAD-FAILED trace=%s to=%s err=stdin offset gap requires a session syncer", r.cfg.trace, tgtName)
			ledger.bumpLease()
			continue
		}
		var proof *deliveryProof
		var repush func() (*deliveryProof, error)
		if s != nil {
			p, rp, deg, perr := r.pushDeliveryProof(r.ctx, s, c, tgtName, in.sid, fullLoad, cursor)
			if perr != nil {
				r.logf("MIGRATE-SESSION-PUSH-ERR trace=%s to=%s err=%v", r.cfg.trace, tgtName, perr)
				r.migrateEvent("push-session", curName, tgtName, time.Since(step), perr.Error(), true)
				r.cleanupMigrationAttempt(c, envPath, placement)
				ledger.bumpLease()
				cur, curName = c, tgtName
				continue
			}
			remotePath = rp
			degraded = deg
			// 空会话（bootstrap）不是已投递证据；只有真实 transcript 推送
			// 才建立待回执的进度点。
			if !degraded {
				proof = p
			}
			r.logf("MIGRATE-SESSION-PUSH trace=%s to=%s path=%s degraded=%v cursor_base=%d",
				r.cfg.trace, tgtName, remotePath, degraded, cursor.Delivered)
			if degraded {
				r.logf("MIGRATE-DEGRADED trace=%s reason=no_session_file action=empty_session+replay sid=%s", r.cfg.trace, r.currentSID())
				r.migrateEvent("degraded", curName, tgtName, time.Since(step), "no_session_file: empty session + replay", false)
			}
			repush = func() (*deliveryProof, error) {
				refreshed, _, deg2, err := r.pushDeliveryProof(r.ctx, s, c, tgtName, in.sid, fullLoad, cursor)
				if err != nil {
					return nil, err
				}
				if deg2 {
					return nil, fmt.Errorf("补投递 gap 时会话退化为 bootstrap，不推进游标")
				}
				return refreshed, nil
			}
		}
		// 尾部是不是停在一个被传输死亡打断的 turn？只在这种情况补 continue；
		// 正常完成的 turn 绝不重放（防止同一 prompt 双执行）。
		resume := r.migrationResumeInfo(degraded)
		if resume.needed {
			r.logf("MIGRATE-RESUME-NEEDED trace=%s reason=%s degraded=%v", r.cfg.trace, resume.reason, degraded)
		} else {
			r.logf("MIGRATE-RESUME-SKIP trace=%s reason=tail_complete", r.cfg.trace)
		}
		// 未提交工作保留：导出补丁+未跟踪清单到新租约并尽量 apply。失败/降级
		// 必须发事件告警（preserve-failed / preserve-warn），不许只记日志后
		// 静默 resumed（5213 迁移丢隔离目录的教训，见 migrate_preserve.go）。
		if pres, perr := r.applyGitSnapshot(r.ctx, c, tgtName); perr != nil {
			r.logf("MIGRATE-PRESERVE-ERR trace=%s to=%s dir=%s err=%v", r.cfg.trace, tgtName, pres.Dir, perr)
			r.migrateEvent("preserve-failed", curName, tgtName, time.Since(step), perr.Error(), true)
		} else if len(pres.Warnings) > 0 {
			warn := strings.Join(pres.Warnings, "; ")
			r.logf("MIGRATE-PRESERVE-WARN trace=%s to=%s dir=%s warnings=%s", r.cfg.trace, tgtName, pres.Dir, warn)
			r.migrateEvent("preserve-warn", curName, tgtName, time.Since(step), warn, true)
		} else {
			r.logf("MIGRATE-PRESERVE trace=%s to=%s dir=%s applied=%v", r.cfg.trace, tgtName, pres.Dir, pres.Applied)
		}
		// 会话隔离目录保留：从源租约收获的 /tmp/lane-* 等目录恢复到目标
		// 同名路径（超限降级 patch 导出）。结论写进 resume.note 进恢复
		// prompt；失败/降级发 preserve-isolation-* 事件，绝不静默（源端
		// 不可达的 warn 已在收获时发过，这里只补恢复结果）。
		if isoRes, isoErr := restoreIsolationWork(r.ctx, c, isoHarvest, r.cfg.trace); isoErr != nil {
			r.logf("MIGRATE-PRESERVE-ISO-ERR trace=%s to=%s err=%v", r.cfg.trace, tgtName, isoErr)
			r.migrateEvent("preserve-isolation-failed", curName, tgtName, time.Since(step), isoErr.Error(), true)
			if isoRes.Note != "" {
				resume.note = isoRes.Note
			}
		} else {
			if len(isoRes.Warnings) > 0 {
				warn := strings.Join(isoRes.Warnings, "; ")
				r.logf("MIGRATE-PRESERVE-ISO-WARN trace=%s to=%s warnings=%s", r.cfg.trace, tgtName, warn)
				r.migrateEvent("preserve-isolation-warn", curName, tgtName, time.Since(step), warn, true)
			}
			if isoRes.Note != "" {
				resume.note = isoRes.Note
			}
		}

		// 同一租约上的加载重试循环（FI-FIX-20261206 缺陷 1）：一次 session/load
		// 的 i/o timeout 只是目标端瞬时卡顿，不直接等于「这条租约作废」。
		// 退避重试 + 等该租约冷却解冻，都不消耗「最多 N 条租约」的名额。
		var att takeoverResult
		var mres sessionclient.Result
		var mc *client.Client
		for sameLease := 0; ; sameLease++ {
			// 同一租约上的下一轮尝试必须重读/重传源端：上一轮如果目标端没
			// 收到新增段，只有补推后的内容才能作为新的进度点。
			if sameLease > 0 && repush != nil {
				refreshed, rerr := repush()
				if rerr != nil {
					att = takeoverResult{err: fmt.Errorf("重推会话文件失败: %w", rerr)}
					break
				}
				proof = refreshed
			}
			attemptCfg := cfg
			attemptCfg.loadBudget = clampTimeout(cfg.loadBudget, deadline)
			prevWrapper, _ := r.mcpWrapperEffective.Load().(string)
			if placement != nil && placement.mcpWrapper != "" {
				r.mcpWrapperEffective.Store(placement.mcpWrapper)
			}
			att, mres, mc = r.takeoverLease(c, argv, envPath, tgtName, in, resume, attemptCfg, fullLoad, proof, repush)
			if !att.ok && placement != nil {
				r.mcpWrapperEffective.Store(prevWrapper)
			}
			// takeoverLease 自己跑过降级（把目标端会话换成空会话）后就没有
			// 可重试的原始会话了，只能换租约。
			degradedTried := att.degraded
			if degraded {
				att.degraded = true
			}
			if att.ok || degradedTried {
				break
			}
			if !loadFailureRetryable(att.err) || sameLease >= cfg.leaseRetries ||
				!ledger.canRetry() || ledger.wallExhausted(time.Now()) {
				break
			}
			wait, why := cfg.takeoverDelay, "backoff"
			if left := r.migrationCooldownLeft(target, time.Now()); left > 0 {
				wait, why = left, "cooldown"
				// 秒级冷却不再要求完整的 loadTimeout 余量（0018）：接管预算
				// 本就会被 deadline 裁短，固定大余量只会把 1s 解冻判死并烧名额。
				if budget := time.Until(deadline) - cooldownReserve(left) - cfg.minLoadTimeout; budget < wait {
					wait = budget
				}
				if wait <= 0 {
					break
				}
				ledger.bumpCooldown(wait)
			} else {
				ledger.bumpRetry()
			}
			r.logf("MIGRATE-LEASE-RETRY trace=%s to=%s n=%d wait=%s why=%s err=%s",
				r.cfg.trace, tgtName, sameLease+1, wait.Round(time.Millisecond), why, shortErr(att.err))
			r.migrateEvent("lease-retry", curName, tgtName, time.Since(step),
				fmt.Sprintf("%s retry %d: %s", why, sameLease+1, shortErr(att.err)), false)
			if !sleepWithin(r.ctx, wait) {
				break
			}
		}
		if att.ok && placement != nil {
			r.activateGitPlacement(placement)
		} else {
			r.cleanupMigrationAttempt(c, envPath, placement)
		}

		if att.ok {
			// session/load 真的成功了：会话已在新租约上重建，这才是 resumed。
			r.mgr.NoteRemoteSuccess(tgtName)
			result := "resumed"
			if att.degraded {
				result = "degraded_replay"
			}
			r.logf("MIGRATE-OK trace=%s from=%s to=%s dur=%s load=%s degraded=%v exited=%v code=%d",
				r.cfg.trace, srcName, tgtName, time.Since(start), att.took, att.degraded, mres.Exited, mres.Code)
			r.migrateEvent("done", curName, tgtName, time.Since(step), result, false)
			r.inflight.releaseAll()
			if !mres.Exited && mres.Migratable {
				r.logf("MIGRATE-DEAD trace=%s to=%s reason=%s code=%s", r.cfg.trace, tgtName, mres.Reason, mres.ErrorCode)
				r.migrateEvent("died", curName, tgtName, time.Since(step), mres.ErrorCode, true)
			}
			return mres, mc, target, nil
		}

		// session/load 没成功（超时/参数错误/adapter 错误）：这条租约上根本没
		// 建起会话，绝不能记 resumed。记失败并换下一条租约（换租约 = 重推
		// 工作区 + 重新 session/load，比在同一租约上空转可靠）。
		loadErr := "session/load failed"
		if att.err != nil {
			loadErr = att.err.Error()
		}
		r.logf("MIGRATE-LOAD-FAILED trace=%s to=%s degraded_tried=%v err=%s",
			r.cfg.trace, tgtName, att.degraded, loadErr)
		r.migrateEvent("load-failed", curName, tgtName, time.Since(step), loadErr, true)
		r.mgr.NoteRemoteFailure(tgtName, loadErr)
		// 该租约确实不可用（瞬时重试已用尽）：这时才占用一条租约名额。
		ledger.bumpLease()
		cur, curName, last = mc, tgtName, mres
	}
	r.logf("MIGRATE-EXHAUSTED trace=%s from=%s dur=%s reason=%s ledger=%s", r.cfg.trace, srcName, ledger.wall(), exhaustedReason(noAlt), ledger.text())
	if !announced {
		// 一条租约都没选到：显式记成 to=-，别留空字段。
		startEvent("-")
	}
	// to= 只写实际尝试过的目标；一条都没试成时写 -，绝不把死掉的源租约
	// 当成迁移目标（F2：to= 不得等于被 kill 的死租约）。
	exhaustedTo := lastTo
	if exhaustedTo == "" {
		exhaustedTo = "-"
	}
	reason := exhaustedReason(noAlt)
	// 可恢复性（FI-FIX-20261206 缺陷 3）：墙钟还有剩余，或还有在途 prompt 时，
	// 这是「可重试类」结束——不能与鉴权/永久失败共用一个可判读标记。
	recoverable := !ledger.wallExhausted(time.Now()) || r.promptInFlight()
	r.migrateEvent("exhausted", srcName, exhaustedTo, time.Since(start), fmt.Sprintf("%s recoverable=%v ledger=%s", reason, recoverable, ledger.text()), true)
	msg := fmt.Sprintf("会话迁移预算耗尽（%s/最多 %d 条租约）：%s (error_code=%s backend=%s trace=%s reason=%s; attempts=%d retries=%d cooldown_waits=%d wall=%s recoverable=%v)",
		cfg.total, cfg.maxLeases, last.Reason, last.ErrorCode, exhaustedTo, r.cfg.trace, reason,
		ledger.attempts, ledger.retries, ledger.cooldownWaits, ledger.wall().Round(time.Second), recoverable)
	code := "migration_exhausted"
	if noAlt != "" {
		code = "no_alternative_lease"
	}
	// 耗尽后必须拆掉半开会话/连接（FI-2）：否则后续 resume 落到废弃的会话泵上
	// 静默 no-op，要人工 acp_cancel+acp_disconnect 才能重新发起迁移。
	r.teardownExhausted(cur, lastTo != "" && lastTo != srcName)
	if recoverable {
		r.rec.ErrorCode = code + "_recoverable"
	}
	r.surfaceFatalRecoverable(code, curName, msg, recoverable)
	r.endTask(1, msg)
	return last, cur, preflight.Target{}, &stepResult{action: stepFatal, code: 1, fatal: msg}
}

// sleepWithin 等待 d，可被 ctx 取消；返回 false 表示上下文已取消。
func sleepWithin(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// migrationNow / migrationSleep 是选路循环的时间源与等待实现。默认就是
// time.Now / sleepWithin；单测注入虚拟时钟后，「10 分钟预算被冷却等待吃
// 掉」这类分钟级场景能在毫秒内确定性复现（MIGRATION-COOLDOWN-0019）。
func (r *acpRunner) migrationNow() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *acpRunner) migrationSleep(d time.Duration) bool {
	if r != nil && r.sleepFn != nil {
		return r.sleepFn(d)
	}
	if r == nil {
		return true
	}
	return sleepWithin(r.ctx, d)
}

// teardownExhausted 在迁移耗尽后拆掉半开的会话/连接（FI-FIX-20261206 缺陷 2）。
//
// 只拆「真正被尝试过的目标租约」：源租约已经死透（Migratable 前提），去动它
// 的会话只會把可能可恢复的现场弄脏。杀掉目标端的同 sid 会话与适配器进程，
// 下次 resume 就不会落到「连接还在、会话泵已死」的僵尸态、静默 no-op。
func (r *acpRunner) teardownExhausted(c *client.Client, attempted bool) {
	r.inflight.releaseAll()
	if c == nil || !attempted {
		return
	}
	sid := r.currentSID()
	if sid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := c.KillSession(ctx, sid)
		cancel()
		if err != nil {
			r.logf("MIGRATE-TEARDOWN trace=%s sid=%s kill_session=err err=%v", r.cfg.trace, sid, err)
		} else {
			r.logf("MIGRATE-TEARDOWN trace=%s sid=%s kill_session=ok", r.cfg.trace, sid)
		}
	}
	if pid := r.remotePID.Load(); pid > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := c.Kill(ctx, int(pid), "KILL")
		cancel()
		if err != nil {
			r.logf("MIGRATE-TEARDOWN trace=%s pid=%d kill_adapter=err err=%v", r.cfg.trace, pid, err)
		} else {
			r.logf("MIGRATE-TEARDOWN trace=%s pid=%d kill_adapter=ok", r.cfg.trace, pid)
		}
		r.remotePID.Store(0)
	}
	if r.flushOut != nil {
		_ = r.flushOut()
	}
	r.migrateEvent("teardown", "", "-", 0, "kill session + adapter: 杜绝耗尽后僵尸连接", true)
}

// forcePushWorkspace 把本地工作区对齐到新租约（迁移专用）。
//
// 新租约通常是空的，必须先看清单：已经一致就跳过（大工作区不必每迁一次
// 重推一遍），不一致/缺失/读不到就推。
func (r *acpRunner) forcePushWorkspace(ctx context.Context, c *client.Client) error {
	if need, _, _, err := workspaceNeedsSync(ctx, c, r.cfg.localCwd, r.cfg.remoteCwd); err == nil && !need {
		r.logf("MIGRATE-WORKSPACE-SKIP trace=%s（目标工作区清单已一致）", r.cfg.trace)
		return nil
	}
	local, err := buildLocalWorkspaceManifest(r.cfg.localCwd)
	if err != nil {
		return err
	}
	var max int64
	if r.f.syncMaxMB > 0 {
		max = r.f.syncMaxMB << 20
		if size, szErr := localDirSize(r.cfg.localCwd); szErr == nil && size > max {
			return fmt.Errorf("本地目录 %dMB 超过 -sync-max-mb=%d", (size+(1<<20)-1)>>20, r.f.syncMaxMB)
		}
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if _, err := c.PushDirStream(sctx, r.cfg.localCwd, r.cfg.remoteCwd, max); err != nil {
		return err
	}
	if err := publishWorkspaceManifest(ctx, c, r.cfg.remoteCwd, local); err != nil {
		return err
	}
	return verifyRemoteWorkspace(ctx, c, r.cfg.remoteCwd, local)
}

// applyGitSnapshot 已移至 migrate_preserve.go（LEASE-MIGRATION-WORK-1808）：
// 导出 work.patch+untracked.txt+manifest.json 到目标租约、HEAD 一致才
// apply，失败/降级返回错误与告警由调用点发事件，不再静默只记日志。

// migrationResume 是「迁移后是否需要补 continue prompt」的判定结果。
type migrationResume struct {
	needed   bool
	reason   string
	degraded bool
	// note 是迁移保留的附加提示（如隔离目录恢复路径/源不可达），非空时
	// 追加进 continue prompt 的 cause，让恢复后的 agent 看见（见
	// migrate_preserve_source.go）。
	note string
}

// migrationResumeInfo 读控制面会话文件的尾部，判断旧 turn 是否被死亡打断。
// degraded（push 时连文件都没有）一律需要继续：空会话里没有任何历史，
// 不补 prompt 的话 codeg 会永远停在 in_progress。
func (r *acpRunner) migrationResumeInfo(degraded bool) migrationResume {
	out := migrationResume{degraded: degraded}
	if !r.promptInFlight() {
		return out
	}
	s := r.currentSyncer()
	if s == nil {
		return out
	}
	s.mu.Lock()
	local := s.localPath
	s.mu.Unlock()
	data, err := os.ReadFile(local)
	if err != nil {
		out.needed = true
		out.reason = "no_local_file"
		return out
	}
	if !sessionfile.HasMessages(data) {
		out.needed = true
		out.reason = "empty_transcript"
		return out
	}
	if interrupted, why := sessionfile.TailInterrupted(data); interrupted {
		out.needed = true
		out.reason = why
	}
	return out
}

func (r *acpRunner) promptInFlight() bool {
	r.dispatchMu.Lock()
	defer r.dispatchMu.Unlock()
	return r.promptForwarded
}

func (r *acpRunner) lastPromptSnapshot() string {
	r.dispatchMu.Lock()
	defer r.dispatchMu.Unlock()
	return r.lastPromptText
}

// migrationInputs 是一次迁移里所有接管尝试共用的输入。
//
// 关键点：这些值必须在任何 Rebase 之前捕一次，然后每次尝试原样复用。
// 旧实现每次尝试都从 stdin 日志重捕，Rebase 之后旧内容已不可读，
// 重试拿到的 mcpServers 是 nil，session/load 少必填字段被 adapter
// 回 -32602 Invalid params（conv 1857 二次 CONNECT）。
type migrationInputs struct {
	initLine   []byte
	mcpServers json.RawMessage
	sid        string
	base       uint64
}

// migrationInputs 捕一次接管所需的全部输入，并推进 stdin 基准偏移。
func (r *acpRunner) migrationInputs() migrationInputs {
	in := migrationInputs{
		initLine:   r.captureInitializeLine(),
		mcpServers: r.captureSessionLoadParams(),
		sid:        r.currentSID(),
	}
	if r.in != nil {
		in.base = r.in.Rebase()
	}
	r.logf("MIGRATE-STDIN-BASE trace=%s base=%d sid=%s mcp=%v",
		r.cfg.trace, in.base, in.sid, len(in.mcpServers) > 0)
	return in
}

// deliveryProof 把「目标租约确实收到了这段转录」绑定到一次具体的推送。
//
// 契约在 internal/session：只读行号、turn_end、文件存在都不是证据；只有
// 目标端的回执（这里就是 session/load 的 JSON-RPC result）加内容指纹才能
// 推进 Delivered。push 之后再读入源端文件做 gap 检查：源端涨了但目标端
// 没收到（回执对应的是旧内容）必须判失败，先重推补 gap 再推进。
type deliveryProof struct {
	cursor    session.ReadCursor
	lease     string
	sid       string
	localPath string
	from      int64
	to        int64
	hash      string
	gap       bool // 本次确认发现源端越过已投递段：调用方必须重推，不能降级
}

// newDeliveryProof 以「实际推送时的源端快照」建立一次待回执的进度点。
func newDeliveryProof(cursor session.ReadCursor, lease, sid, localPath string, data []byte) (*deliveryProof, error) {
	if lease == "" || sid == "" || localPath == "" {
		return nil, fmt.Errorf("投递证据缺少 lease/sid/本地会话路径")
	}
	if sessionfile.HeaderID(data) != sid {
		return nil, fmt.Errorf("%w: pushed transcript does not match session %q", session.ErrDeliveryInvalid, sid)
	}
	lines := sessionfile.LineCount(data)
	from := cursor.Delivered
	if int64(lines) < from {
		return nil, fmt.Errorf("%w: source=%d delivered=%d", session.ErrSourceAhead, lines, from)
	}
	hash, err := session.HashDelivered(data, from, int64(lines))
	if err != nil {
		return nil, err
	}
	return &deliveryProof{
		cursor: cursor, lease: lease, sid: sid, localPath: localPath,
		from: from, to: int64(lines), hash: hash,
	}, nil
}

// confirm 只能在目标端回执到达后调用。源端在 push 之后又涨了（目标端没
// 收到那一段）时不推进；回执本身不合法（租约/sid 串号、内容不符）同样拒绝。
func (p *deliveryProof) confirm(lease, sid string) error {
	if p == nil {
		return fmt.Errorf("%w: 没有投递证据", session.ErrNotDeliveryEvidence)
	}
	if lease != p.lease || sid != p.sid {
		return fmt.Errorf("%w: ack lease=%q sid=%q proof lease=%q sid=%q",
			session.ErrDeliveryInvalid, lease, sid, p.lease, p.sid)
	}
	data, err := os.ReadFile(p.localPath)
	if err != nil {
		return fmt.Errorf("read source transcript: %w", err)
	}
	sourceLines := int64(sessionfile.LineCount(data))
	if sourceLines > p.to {
		p.gap = true
		return fmt.Errorf("%w: source=%d pushed=%d（转录涨了但目标端没收到）",
			session.ErrSourceAhead, sourceLines, p.to)
	}
	p.gap = false
	if sourceLines < p.to {
		return fmt.Errorf("%w: source=%d pushed=%d", session.ErrDeliveryHash, sourceLines, p.to)
	}
	sourceHash, err := session.HashDelivered(data, p.from, p.to)
	if err != nil {
		return err
	}
	if sourceHash != p.hash {
		return fmt.Errorf("%w: source transcript changed after push", session.ErrDeliveryHash)
	}
	ack := session.DeliveryAck{
		Lease: p.lease, SessionID: p.sid, Kind: session.DeliveryKindSessionLoad,
		From: p.from, To: p.to, Hash: p.hash,
	}
	return p.cursor.Advance(ack, p.hash)
}

// delivered 返回本游标已确认投递到的行号（只供日志/判据读取）。
func (p *deliveryProof) delivered() int64 {
	if p == nil {
		return 0
	}
	return p.cursor.Delivered
}

// pushDeliveryProof 推会话文件并返回与本次推送字节绑定的待回执进度点。
// Hash the uploaded snapshot, not a later read of the local transcript.
func (r *acpRunner) pushDeliveryProof(ctx context.Context, s *sessionSyncer, c *client.Client, lease, sid string, requireSaved bool, cursor session.ReadCursor) (*deliveryProof, string, bool, error) {
	remote, data, degraded, err := s.pushSessionPayload(ctx, c, r.cfg.remoteCwd, requireSaved)
	if err != nil || degraded {
		return nil, remote, degraded, err
	}
	s.mu.Lock()
	local := s.localPath
	s.mu.Unlock()
	proof, err := newDeliveryProof(cursor, lease, sid, local, data)
	return proof, remote, degraded, err
}

// takeoverResult 是一次 session/load 接管的结果快照（可安全复制）。
//
// 只看会话泵的 Result 无法判断接管是否成功：接管失败返回的是 outFatal/
// !Migratable，旧代码把它当成了「已恢复」并记下 result=resumed（conv 1857
// 就是这样一边报成功一边把错误招回 codeg 导致 cancelled）。
type takeoverResult struct {
	ok        bool
	degraded  bool
	resumed   bool
	cursorGap bool // 目标端没有收到源端新增段：必须重推补 gap，不能记 resumed
	took      time.Duration
	err       error
}

// takeoverState 是 Takeover 闭包与调用方共享的可变状态（需锁）。
type takeoverState struct {
	mu  sync.Mutex
	res takeoverResult
}

func (a *takeoverState) setCursorGap() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.res.cursorGap = true
}

func (a *takeoverState) setResult(err error, took time.Duration, resumed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.res.err, a.res.took = err, took
	a.res.ok = err == nil
	a.res.resumed = resumed
}

func (a *takeoverState) snapshot() takeoverResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.res
}

// takeoverLease 在一条新租约上重建 ACP 会话：真实 load → 原样重试 → 降级。
//
// 三个阶段都受 cfg.loadBudget 硬约束，超时逐次裁短；降级走控制面已验证的
// 「空会话 + 重放最后一条 user prompt」路径（TurnRetrier），codeg 的
// sessionId 不变，turn 能继续并正常 turn_end。
func (r *acpRunner) takeoverLease(c *client.Client, argv []string, envPath, backend string, in migrationInputs, resume migrationResume, cfg migrationConfig, fullLoad bool, proof *deliveryProof, repush func() (*deliveryProof, error)) (takeoverResult, sessionclient.Result, *client.Client) {
	loadDeadline := time.Now().Add(cfg.loadBudget)
	// 子步骤事件的 dur= 要真实：takeover-retry / degraded 都是「在本次接管里
	// 从什么时候起的」。之前传 0，日志里全是 dur=0s。
	began := time.Now()

	// attempt 在 load 回执到达后做投递证据校验：只有回执对应本次推送的
	// 字节、且源端没有越过它继续增长，才允许把进度点往前推。
	attempt := func(budget time.Duration, p *deliveryProof) (sessionclient.Result, *client.Client, takeoverResult) {
		// 投递回执在 runTakeover 收到 session/load result 的当下确认，
		// 不等整个会话结束；att.cursorGap 由 Takeover 闭包写回。
		mres, mc, att := r.runMigratedSession(r.ctx, c, argv, envPath, backend, in, resume, clampTimeout(budget, loadDeadline), p)
		if att.cursorGap {
			r.migrateEvent("cursor-gap", "", backend, time.Since(began), shortErr(att.err), true)
		}
		return mres, mc, att
	}

	// 1) 首次 session/load（用全部预算，但不能超过 loadTimeout）。
	mres, mc, att := attempt(cfg.loadTimeout, proof)
	if att.ok {
		return att, mres, mc
	}

	// 1b) 转录涨了但目标端没收到：重读/重传补 gap 后重新 load。这里绝不
	// 降级成空会话冒充成功（那会直接跳读未确认段）。
	if att.cursorGap {
		if repush == nil || !cfg.fitsAfter(time.Until(loadDeadline), cfg.loadRetryTimeout) || !r.waitDelay(cfg) {
			return att, mres, mc
		}
		r.logf("MIGRATE-CURSOR-REPUSH trace=%s to=%s reason=%s", r.cfg.trace, backend, shortErr(att.err))
		r.migrateEvent("cursor-repush", "", backend, time.Since(began), "re-push transcript to fill delivery gap", false)
		refreshed, err := repush()
		if err != nil {
			att.err = fmt.Errorf("补投递 gap 失败: %w", err)
			return att, mres, mc
		}
		proof = refreshed
		mres, mc, att = attempt(cfg.loadRetryTimeout, proof)
		if att.ok || att.cursorGap {
			return att, mres, mc
		}
	}

	// 2) 暂时性错误（超时/传输抖动）且预算够：同一租约原样重试一次。
	//    参数与首次完全等价（同一个 initLine/mcpServers/sid），不会再有 -32602。
	//
	//    重要的预算策略：重试必须给降级留够钱（左 = 一次降级尝试 + 两次间隔），
	//    否则预算一紧就只重试不降级——那正是 conv 1857 的结局。
	if loadFailureRetryable(att.err) && cfg.fitsAfter(time.Until(loadDeadline), cfg.loadRetryTimeout) && r.waitDelay(cfg) {
		r.logf("MIGRATE-TAKEOVER-RETRY trace=%s to=%s reason=%s", r.cfg.trace, backend, shortErr(att.err))
		r.migrateEvent("takeover-retry", "", backend, time.Since(began), "retry: "+shortErr(att.err), false)
		mres, mc, att = attempt(cfg.loadRetryTimeout, proof)
		if att.ok || att.cursorGap {
			return att, mres, mc
		}
	}

	// 3) 降级兜底：把目标端的会话文件换成同 sid 的空会话，重建后重放最后
	//    一条 user prompt。只有这里会标 MIGRATE-DEGRADED。
	//    投递 gap 未补好时不能走这里：空会话 + 重放只覆盖最后一条 prompt，
	//    会把前面未确认的段直接跳过。
	if att.cursorGap || fullLoad || !cfg.canAttempt(time.Until(loadDeadline)) || !r.waitDelay(cfg) {
		return att, mres, mc
	}
	r.logf("MIGRATE-DEGRADED trace=%s reason=load_failed action=empty_session+replay sid=%s", r.cfg.trace, in.sid)
	r.migrateEvent("degraded", "", backend, time.Since(began), "load_failed: empty session + replay", false)
	if err := r.forceDegradedSession(r.ctx, c); err != nil {
		r.logf("MIGRATE-DEGRADED-ERR trace=%s to=%s err=%v", r.cfg.trace, backend, err)
		att.err = err
		att.ok = false
		return att, mres, mc
	}
	degradedResume := migrationResume{
		needed:   r.promptInFlight(),
		reason:   "load_failed",
		degraded: true,
	}
	if !degradedResume.needed {
		r.logf("MIGRATE-DEGRADED-SKIP trace=%s reason=no_prompt_in_flight", r.cfg.trace)
	}
	mres, mc, att = r.runMigratedSession(r.ctx, c, argv, envPath, backend, in, degradedResume, clampTimeout(cfg.loadDegradedTimeout, loadDeadline), nil)
	att.degraded = true
	return att, mres, mc
}

// canAttempt 判断剩余预算够不够「等一个重试间隔 + 一次最小可用的尝试」。
//
// 注意这里不按"名义超时"判断：进程启动/握手本身要花几十毫秒，用名义值卡
// 边界会把最后一次救命的降级挡在门外（conv 1857 就是这样丢掉降级的）。
// 真正限制单次尝试时长的是 clampTimeout()。
func (c migrationConfig) canAttempt(left time.Duration) bool {
	return left >= c.takeoverDelay+c.minLoadTimeout
}

// fitsAfter 判断先花掉 considered（名义超时）之后是否还够再来一次尝试。
//
// 重试是有优先级的：重试只能花「预留了降级之后」的钱，否则预算一紧就只
// 重试不降级。
func (c migrationConfig) fitsAfter(left, considered time.Duration) bool {
	spent := c.takeoverDelay + considered
	if spent >= left {
		return false
	}
	return c.canAttempt(left - spent)
}

// waitDelay 等一个重试间隔（上下文取消则放弃）。
func (r *acpRunner) waitDelay(cfg migrationConfig) bool {
	if r.ctx.Err() != nil {
		return false
	}
	t := time.NewTimer(cfg.takeoverDelay)
	defer t.Stop()
	select {
	case <-r.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// clampTimeout 用剩余预算裁短本次尝试的超时；没有剩余则返回 0（不再尝试）。
func clampTimeout(want time.Duration, deadline time.Time) time.Duration {
	left := time.Until(deadline)
	if left <= 0 {
		return 0
	}
	if want > left {
		return left
	}
	return want
}

func shortErr(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// forceDegradedSession 把同 sid 的空会话推到目标租约（不动控制面副本）。
func (r *acpRunner) forceDegradedSession(ctx context.Context, c *client.Client) error {
	s := r.currentSyncer()
	if s == nil {
		return fmt.Errorf("没有会话同步器，无法降级")
	}
	remote, err := s.forceBootstrap(ctx, c, r.cfg.remoteCwd)
	if err != nil {
		return err
	}
	r.logf("MIGRATE-DEGRADED-PUSH trace=%s path=%s", r.cfg.trace, remote)
	return nil
}

// runMigratedSession 在新租约上重建 ACP 会话并继续转发。
//
// 与 runSession 的差别：
//   - Takeover：握手后先 initialize + session/load（新 adapter 是全新进程）；
//   - StdinBase：旧租约上已发出的 stdin 不再重放（Rebase 后的绝对偏移）；
//   - 不清理旧租约的 env 文件（对端已经没了，清理由调用方 best-effort 做）。
func (r *acpRunner) runMigratedSession(ctx context.Context, c *client.Client, argv []string, envPath, backend string, in migrationInputs, resume migrationResume, loadBudget time.Duration, proof *deliveryProof) (sessionclient.Result, *client.Client, takeoverResult) {
	r.dispatchMu.Lock()
	r.backend = backend
	r.dispatchMu.Unlock()
	r.peakRSS.Store(0)
	r.remotePID.Store(0)
	if loadBudget <= 0 {
		// 预算已耗尽：不再拨号，直接报失败（不把 DNS/握手时间也烧掉）。
		return sessionclient.Result{Code: 255, Reason: "takeover failed: 加载预算已耗尽", ErrorCode: "migration_takeover_failed"},
			c, takeoverResult{err: fmt.Errorf("session/load: 加载预算已耗尽")}
	}
	att := &takeoverState{}
	r.logf("MIGRATE-STDIN-BASE trace=%s base=%d sid=%s", r.cfg.trace, in.base, in.sid)

	stopSample := make(chan struct{})
	pidCh := make(chan int, 1)
	go procsample.Sample(ctx, c, pidCh, stopSample, 10*time.Second, r.f.verbose,
		func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s "+format+"\n",
				append([]any{r.cfg.trace}, args...)...)
		}, &r.peakRSS)
	res := sessionclient.Run(ctx, sessionclient.Config{
		Dial: func(dctx context.Context) (*websocket.Conn, error) {
			return c.SessionResumableTraced(dctx, r.cfg.remoteCwd, argv, r.cfg.trace)
		},
		Resume:  true,
		Backend: backend,
		Input:   r.in,
		Stdout:  r.outWriter,
		Stderr:  io.MultiWriter(os.Stderr, r.errTail),
		Logf:    r.logf,
		Event:   r.sessionEvent,
		OnMeta: func(pid int) {
			r.remotePID.Store(int64(pid))
			select {
			case pidCh <- pid:
			default:
			}
		},
		OnResume: func() { r.onResume("migrated") },
		OnWelcome: func(wel proto.Welcome) {
			// ROOTFIX-L3FIX2：迁移后新租约绑定成功，交还本次改选的预留。
			r.inflight.releaseAll()
			r.dispatchMu.Lock()
			r.welcome = &wel
			r.dispatchMu.Unlock()
		},
		StdinBase:            in.base,
		MaxAttempts:          1,
		FirstAttempts:        1,
		AbnormalCloseRetries: atoiOrTolerant(envOr("BRIDGE_ABNORMAL_CLOSE_RETRIES", "3"), 3),
		StartRetryAttempts:   atoiOrTolerant(envOr("BRIDGE_START_RETRY_ATTEMPTS", "10"), 10),
		PingEvery:            25 * time.Second,
		// 迁移后的新连接继续按心跳节拍续期新租约的能力。
		OnHeartbeat: r.onCredHeartbeat,
		Takeover: func(tio sessionclient.TakeoverIO) error {
			t0 := time.Now()
			err := r.runTakeover(tio, in.initLine, in.mcpServers, in.sid, backend, loadBudget, proof)
			if err != nil && proof != nil && proof.gap {
				att.setCursorGap()
			}
			resumed := false
			if err == nil {
				r.activeClient.Store(c)
				if s := r.currentSyncer(); s != nil {
					go s.syncOnce("migrated")
				}
			}
			if err == nil && resume.needed {
				resumed = r.resumeInterruptedTurn(resume)
			}
			att.setResult(err, time.Since(t0), resumed)
			return err
		},
	})
	close(stopSample)
	r.activeClient.Store(c)
	if r.flushOut != nil {
		_ = r.flushOut()
	}
	return res, c, att.snapshot()
}

// rememberMigrationRequest keeps the handshake parameters after stdin is acknowledged.
func (r *acpRunner) rememberMigrationRequest(line []byte) {
	var req struct {
		Method string `json:"method"`
		Params struct {
			McpServers json.RawMessage `json:"mcpServers"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	switch req.Method {
	case "initialize":
		var msg map[string]json.RawMessage
		if json.Unmarshal(line, &msg) != nil {
			return
		}
		msg["id"] = json.RawMessage(`"bridge-migrate-init"`)
		out, err := json.Marshal(msg)
		if err != nil {
			return
		}
		r.dispatchMu.Lock()
		r.migrationInit = out
		r.dispatchMu.Unlock()
	case "session/new", "session/load":
		// 空配置不覆盖：恢复会话的 session/load 常带 mcpServers=[]，若拿它
		// 冲掉 session/new 时捕到的那份，之后迁移接管就发空清单、工具整表
		// 丢失（lane_notify 不在恢复后的工具集里）。真配置才记。
		if !mcpServersHasEntries(req.Params.McpServers) {
			return
		}
		r.dispatchMu.Lock()
		r.migrationMCP = req.Params.McpServers
		r.dispatchMu.Unlock()
	}
}

// captureInitializeLine returns the original initialize request for takeover.
//
// 直接复用 codeg 的原始报文（含 clientCapabilities/mcpServers 等），
// 只把 id 换成迁移专用值，避免与 codeg 的请求 id 混淆。
func (r *acpRunner) captureInitializeLine() []byte {
	r.dispatchMu.Lock()
	saved := r.migrationInit
	r.dispatchMu.Unlock()
	if saved != nil {
		return saved
	}
	if r.in == nil {
		return nil
	}
	stop := make(chan struct{})
	close(stop)
	data, _, err := r.in.Read(0, 4<<20, stop)
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, `"initialize"`) {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if msg["method"] != "initialize" {
			continue
		}
		msg["id"] = "bridge-migrate-init"
		out, err := json.Marshal(msg)
		if err != nil {
			return nil
		}
		return out
	}
	return nil
}

// captureSessionLoadParams 从 stdin 日志里找最近一次 session/new 的 mcpServers，
// session/load 要用同一份 MCP 配置恢复会话（否则工具集对不上）。
func (r *acpRunner) captureSessionLoadParams() json.RawMessage {
	r.dispatchMu.Lock()
	saved := r.migrationMCP
	r.dispatchMu.Unlock()
	if saved != nil {
		return saved
	}
	if r.in == nil {
		return nil
	}
	stop := make(chan struct{})
	close(stop)
	data, _, err := r.in.Read(0, 8<<20, stop)
	if err != nil {
		return nil
	}
	var out json.RawMessage
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, `"session/new"`) {
			continue
		}
		var msg struct {
			Params struct {
				McpServers json.RawMessage `json:"mcpServers"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if mcpServersHasEntries(msg.Params.McpServers) {
			out = msg.Params.McpServers
		}
	}
	return out
}

// currentSID 返回 ACP sessionId（= pi 会话文件 header 里的 id）。
func (r *acpRunner) currentSID() string {
	r.dispatchMu.Lock()
	defer r.dispatchMu.Unlock()
	if r.dispatchExternalID != "" {
		return r.dispatchExternalID
	}
	if r.syncer != nil {
		return r.syncer.sid
	}
	return ""
}

// runTakeover 在新 adapter 上重建 ACP 会话。
//
// 顺序与 codeg 首次建会话一致：initialize -> notifications/initialized ->
// session/load。期间 adapter 回放的历史消息全部丢弃：codeg 的 transcript
// 里已经有这些内容，再推一遍会出现重复消息。
func (r *acpRunner) runTakeover(tio sessionclient.TakeoverIO, initLine, mcpServers []byte, sid, lease string, budget time.Duration, proof *deliveryProof) error {
	if sid == "" {
		return fmt.Errorf("缺少 ACP sessionId，无法 session/load")
	}
	if len(initLine) == 0 {
		initLine = []byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","method":"initialize","params":{"protocolVersion":1}}`)
	}
	deadline := time.Now().Add(budget)
	initTimeout := clampTimeout(30*time.Second, deadline)
	if initTimeout <= 0 {
		return fmt.Errorf("initialize: 加载预算已耗尽")
	}
	rewritten := r.takeoverMCP(mcpServers)
	body, err := buildSessionLoadParams(sid, r.cfg.remoteCwd, rewritten)
	if err != nil {
		return err
	}
	// 先过迁移 MCP 门再写任何报文：目标租约 wrapper 缺失/不可执行，或
	// 捕到的清单里丢了 codeg-mcp（lane_notify 提供方）时，必须在这里显式
	// 失败，不能先 initialize/session/load 出一个工具集残缺的会话。
	if err := r.mcpTakeoverGate(sessionNewLineWithMCPServers(rewritten)); err != nil {
		return fmt.Errorf("MCP takeover not ready: %w", err)
	}
	if err := tio.WriteLine(initLine); err != nil {
		return fmt.Errorf("initialize 写入失败: %w", err)
	}
	if err := awaitACPResult(tio, "bridge-migrate-init", initTimeout); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if err := tio.WriteLine([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); err != nil {
		return fmt.Errorf("notifications/initialized 写入失败: %w", err)
	}
	loadLeft := time.Until(deadline)
	if loadLeft <= 0 {
		return fmt.Errorf("session/load: 加载预算已耗尽")
	}
	if err := tio.WriteLine(body); err != nil {
		return fmt.Errorf("session/load 写入失败: %w", err)
	}
	if err := awaitACPResult(tio, "bridge-migrate-load", loadLeft); err != nil {
		return fmt.Errorf("session/load: %w", err)
	}
	// 进度点只在收到 session/load 回执、校验实际投递字节和源转录后推进。
	if proof != nil {
		if err := proof.confirm(lease, sid); err != nil {
			if proof.gap {
				r.logf("MIGRATE-CURSOR-GAP trace=%s to=%s err=%v delivered=%d（转录涨了但目标端没收到，不推进）",
					r.cfg.trace, lease, err, proof.delivered())
			}
			return err
		}
		r.logf("MIGRATE-DELIVERY-OK trace=%s to=%s sid=%s cursor=%d（已确认投递，非转录增长）",
			r.cfg.trace, lease, sid, proof.delivered())
	}
	r.logf("MIGRATE-TAKEOVER-OK trace=%s sid=%s", r.cfg.trace, sid)
	return nil
}

// takeoverMCP 在接管下发 session/load 前，按目标租约当前的 MCP 生效配置
// 重写捕到的 mcpServers：路径走 path_map，codeg-mcp 命令换成刚在本租约上
// 装好的 wrapper（prepareMigrationLease/runTargets 已更新 eff）。捕到的那份
// 是原租约/排队期的拼写——延迟绑定与冷启动时 eff 甚至还没生效——原样下发
// 远端起不了 lane_notify 的提供方，恢复后工具清单就缺 lane_notify。
// 没有可改写项（无配置/无条目）时原样返回，形态合法性由
// buildSessionLoadParams 兜底。
func (r *acpRunner) takeoverMCP(raw json.RawMessage) json.RawMessage {
	if r == nil {
		return raw
	}
	eff, _ := r.mcpWrapperEffective.Load().(string)
	out := rewriteMCPServerList(raw, r.mcpPathMap, r.mcpCanonical, eff, r.logf)
	if r.logf != nil {
		r.logf("MIGRATE-TAKEOVER-MCP trace=%s servers=%v eff=%q", r.cfg.trace, mcpServerListNames(out), eff)
	}
	return out
}

// buildSessionLoadParams 构 session/load 参数。
//
// 参数形状必须是合法的 ACP LoadSessionRequest：sessionId / cwd / mcpServers。
// mcpServers 是**必填数组**（pi-acp 的 zod schema 不允许缺字段，缺了直接
// -32602 Invalid params）；捕不到就退化为空数组，绝不能省掉。cwd 必须是
// 绝对路径（pi-acp 会校验 cwd 前缀）。
func buildSessionLoadParams(sid, cwd string, mcpServers json.RawMessage) ([]byte, error) {
	servers := json.RawMessage("[]")
	if len(bytes.TrimSpace(mcpServers)) > 0 {
		var list []any
		if err := json.Unmarshal(mcpServers, &list); err == nil {
			servers = append(json.RawMessage(nil), mcpServers...)
		}
	}
	if sid == "" {
		return nil, fmt.Errorf("缺少 ACP sessionId，无法 session/load")
	}
	if !strings.HasPrefix(cwd, "/") {
		return nil, fmt.Errorf("session/load 需要绝对路径 cwd（得到 %q）", cwd)
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "bridge-migrate-load", "method": "session/load",
		"params": map[string]json.RawMessage{
			"sessionId":  mustJSON(sid),
			"cwd":        mustJSON(cwd),
			"mcpServers": servers,
		},
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// resumeInterruptedTurn 在 session/load 成功后补一条 continue prompt。
//
// 为什么必须在这里：pi 的会话文件只是历史，load 不会重新驱动被打断的
// turn；旧 adapter 已经随租约消失，codeg 那条 prompt 永远等不到响应。
// 注入走 TurnRetrier，响应 id 会改回原 prompt id，codeg 看到一次正常
// turn_end，而不是 aborted 后一直 in_progress（conv 1819）。
func (r *acpRunner) resumeInterruptedTurn(info migrationResume) bool {
	cause := "会话迁移：旧租约传输中断"
	if info.note != "" {
		cause += "；" + info.note
	}
	if info.degraded {
		cause = "会话迁移：控制面会话文件无法在新租约上恢复（session/load 失败），已用空会话重建"
	}
	if r.turnRetry == nil || !r.turnRetry.ResumeInterruptedTurn(cause, r.lastPromptSnapshot()) {
		r.logf("MIGRATE-RESUME-SKIP trace=%s reason=no_prompt_id", r.cfg.trace)
		return false
	}
	r.logf("MIGRATE-RESUME-INJECT trace=%s cause=%s degraded=%v", r.cfg.trace, info.reason, info.degraded)
	inj := time.Now()
	r.migrateEvent("resume", "", r.currentBackend(nil, -1), time.Since(inj), "continue prompt injected: "+info.reason, false)
	return true
}

// awaitACPResult 等一条指定 id 的 JSON-RPC 响应；期间的通知/回放全部丢弃。
func awaitACPResult(tio sessionclient.TakeoverIO, id string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if time.Now().After(deadline) {
			return fmt.Errorf("等待响应超时（id=%s）", id)
		}
		line, err := tio.ReadLine(time.Until(deadline))
		if err != nil {
			return err
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			continue // adapter 可能打非 JSON 日志行
		}
		if msg.Method != "" || len(msg.ID) == 0 {
			continue
		}
		var got string
		if err := json.Unmarshal(msg.ID, &got); err != nil || got != id {
			continue
		}
		if msg.Error != nil {
			return fmt.Errorf("adapter 返回错误 %d: %s", msg.Error.Code, msg.Error.Message)
		}
		return nil
	}
}
