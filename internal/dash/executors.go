package dash

// 本文件把"动态执行端"展开成卡片：
//
//   - Colab 租约（colab-lease.json）：一条 live 租约一张卡，backend 名
//     （colab-a/b/c/d）做 key；负载/会话/内存画像直接探该租约的 relay 端口
//     （19002…19005）。探不到时按租约状态给人话（启动中/未挂载（补位中）/
//     排空/回收…），并保留上次成功画像、标注数据年龄；只有从未成功过才
//     显示“画像不可用”。
//   - 服务器执行端（executors/ 策略 + backends.json + relay-status.json）：一台一张卡，
//     与 relay 上报的 groups/members 合并，只收非 colab 的成员。
//
// 为什么不在 Refresh 的 backends.json 循环里做：backends.json 是"派发用的
// 后端表"，热轮转后 colab 只有一个代理入口（:19000），按它一张卡既看不出
// 哪个账号在线，也看不到每条租约的剩余时间。租约/执行端元数据在别的文件
// 里，只有把它们展开才能回答"现在到底有哪几台在接活"。
//
// 降级原则：任何文件缺失都只是"这类卡片少一点/元数据少一点"，绝不阻塞
// 面板、也不让 Refresh 报错。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/backendname"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/sched"
)

// leaseProbeTimeout 是单条租约/执行端健康探测的上限。采集间隔是 5s，
// 探测并发执行，最慢一轮也只多等这么久；黑洞端口不会把 Refresh 拖长。
const leaseProbeTimeout = 2 * time.Second

// ProxyInfo 是 colab_proxy 状态文件里与某个后端相关的一小块。
type ProxyInfo struct {
	Mode        string  `json:"mode,omitempty"`
	Target      string  `json:"target,omitempty"`
	Connections int     `json:"connections"`
	Weight      float64 `json:"weight"`
	Generation  int64   `json:"generation,omitempty"`
	Updated     int64   `json:"updated,omitempty"`
	Stale       bool    `json:"stale,omitempty"`
}

// ProxyStatusFile 是 ~/.local/state/colab-lab/colab-proxy-status.json 的
// 只读视图（colab_proxy.py 写）。字段与 python 侧的 status 文档一致。
type ProxyStatusFile struct {
	Version     int                `json:"version"`
	Mode        string             `json:"mode"`
	Target      string             `json:"target"`
	Targets     []string           `json:"targets"`
	Weights     map[string]float64 `json:"weights"`
	Generation  int64              `json:"generation"`
	AppliedAt   float64            `json:"applied_at"`
	Connections map[string]int     `json:"connections"`
	Updated     float64            `json:"updated"`
}

// ColabPoolSummary 是 Sched 卡片上的池子汇总。
type ColabPoolSummary struct {
	Total       int     `json:"total"`
	Online      int     `json:"online"`
	Draining    int     `json:"draining,omitempty"`
	Expired     int     `json:"expired,omitempty"`
	Load1       float64 `json:"load1"`
	Sessions    int64   `json:"sessions"`
	Active      int64   `json:"active"`
	MaxSessions int     `json:"max_sessions,omitempty"`
	MaxJobs     int     `json:"max_jobs,omitempty"`
	// IdleBackend 是当前最闲的一台（在线租约里 Load1 最小，平局按名字）。
	IdleBackend  string  `json:"idle_backend,omitempty"`
	IdleLoad1    float64 `json:"idle_load1,omitempty"`
	IdleSessions int64   `json:"idle_sessions,omitempty"`
	// Provider 是池内卡片的 provider 名（首张卡为准）；前端汇总文案据此
	// 显示，空时前端回落通用词，不写死任何 provider。
	Provider string `json:"provider,omitempty"`
}

// loadProxyStatusReadOnly 读取 colab_proxy 状态文件；缺失/损坏返回 nil。
func loadProxyStatusReadOnly(path string) *ProxyStatusFile {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var f ProxyStatusFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil
	}
	return &f
}

// infoFor 取某个 relay 后端在代理状态里的连接数/权重/模式。
// 名字先按租约 backend，再按 lease.relay（两者都可能是 colab-a…d）。
func (p *ProxyStatusFile) infoFor(names []string, now time.Time) *ProxyInfo {
	if p == nil {
		return nil
	}
	name := ""
	for _, n := range names {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		if _, ok := p.Connections[n]; ok {
			name = n
			break
		}
		if _, ok := p.Weights[n]; ok && name == "" {
			name = n
		}
	}
	if name == "" {
		for _, n := range names {
			if n = strings.TrimSpace(n); n != "" {
				name = n
				break
			}
		}
	}
	weight := 1.0
	if w, ok := p.Weights[name]; ok {
		weight = w
	}
	updated := int64(p.Updated)
	stale := updated == 0 || now.Sub(time.Unix(updated, 0)) > relayStaleAfter
	return &ProxyInfo{
		Mode:        p.Mode,
		Target:      p.Target,
		Connections: p.Connections[name],
		Weight:      weight,
		Generation:  p.Generation,
		Updated:     updated,
		Stale:       stale,
	}
}

// leaseProbeURL 解析一条租约的直连健康探测地址。
//
// 优先用调用方注入的解析器（测试/特殊部署）；否则先按租约账号查固定
// 后端表（primary→colab-a:19002 … cozzy1149→colab-d:19005），因为主租约
// 的 backend 只是 "colab"、relay 字段也不一定是后端名。账号匹配不到再
// 退回按后端名/relay 名匹配。endpoint 只有是 http(s) 地址时才兜底使用，
// 避免把机器 id 或 wss 注册地址当健康地址；不会回落到代理入口地址。
// 最后才用 relay 上报的 backend_states：新账号不在编译期静态表里、租约也
// 没带 endpoint 时，relay 实际监听的 addr 是唯一可信的端口来源。
func (c *Collector) leaseProbeURL(l sched.ColabLease, relayStates map[string]RelayBackendState) string {
	if c.cfg.LeaseURL != nil {
		if u := strings.TrimSpace(c.cfg.LeaseURL(l)); u != "" {
			return u
		}
	}
	if account := strings.TrimSpace(l.Account); account != "" {
		for _, b := range executor.ColabRelayBackends {
			if strings.EqualFold(account, b.Account) {
				return fmt.Sprintf("http://127.0.0.1:%d", b.Port)
			}
		}
	}
	names := []string{l.Backend, l.Relay}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		for _, b := range executor.ColabRelayBackends {
			if strings.EqualFold(n, b.Name) {
				return fmt.Sprintf("http://127.0.0.1:%d", b.Port)
			}
		}
	}
	if ep := strings.TrimSpace(l.Endpoint); strings.HasPrefix(ep, "http://") || strings.HasPrefix(ep, "https://") {
		return ep
	}
	return relayProbeURL(relayStates, names...)
}

// relayProbeURL 从 relay 的 backend_states 里取同后端名、且确实在监听的
// addr 做探测地址。listen=false（绑端口失败）的 backend 不能探测，地址
// 不是合法 host:port 时也直接放弃，让卡片安全回退到 no_port。
func relayProbeURL(relayStates map[string]RelayBackendState, names ...string) string {
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		bs, ok := relayStates[name]
		if !ok || !bs.Listen {
			continue
		}
		addr := strings.TrimSpace(bs.Addr)
		host, port, err := net.SplitHostPort(addr)
		if err != nil || strings.TrimSpace(host) == "" {
			continue
		}
		p, err := strconv.Atoi(port)
		if err != nil || p <= 0 || p > 65535 {
			continue
		}
		return "http://" + addr
	}
	return ""
}

// colabLeaseNames 返回租约文件里出现过的全部 backend 名（含终态租约）。
// 这些名字对应的 backends.json 旧卡片必须让位给租约卡，避免同一账号两张卡。
func colabLeaseNames(st *SchedState) map[string]bool {
	out := map[string]bool{}
	if st == nil || st.Colab == nil {
		return out
	}
	for _, l := range st.Colab.Leases {
		if n := strings.TrimSpace(l.Backend); n != "" {
			out[n] = true
		}
	}
	return out
}

// leaseRecency 用于同一 backend 出现多条租约时保留最新的一条。
func leaseRecency(l sched.ColabLease) int64 {
	switch {
	case l.Updated > 0:
		return l.Updated
	case l.Started > 0:
		return l.Started
	default:
		return l.ExpiresAt
	}
}

// liveColabLeases 过滤终态租约并按 backend 去重（保留最新）。
//
// expired 仍保留：租约过期是运维要知道的状态，卡片上用"已过期"标记，
// 而不是让它凭空消失。stopped/lost/terminated 才是真正结束的租约。
func liveColabLeases(leases []sched.ColabLease) []sched.ColabLease {
	best := map[string]sched.ColabLease{}
	for _, l := range leases {
		name := strings.TrimSpace(l.Backend)
		if name == "" {
			name = strings.TrimSpace(l.Relay)
		}
		if name == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(l.Status)) {
		case "stopped", "lost", "terminated":
			continue
		}
		if prev, ok := best[name]; !ok || leaseRecency(l) > leaseRecency(prev) {
			best[name] = l
		}
	}
	names := make([]string, 0, len(best))
	for n := range best {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]sched.ColabLease, 0, len(names))
	for _, n := range names {
		out = append(out, best[n])
	}
	return out
}

// colabRoleBadge 给出卡片上的角色徽章：排空优先显示 draining，
// 其余按 lease.role（active/warm/pool）；旧文件没有 role 时退回 status。
func colabRoleBadge(l sched.ColabLease, draining bool) string {
	if draining {
		return "draining"
	}
	if r := strings.ToLower(strings.TrimSpace(l.Role)); r != "" {
		return r
	}
	if s := strings.ToLower(strings.TrimSpace(l.Status)); s != "" {
		return s
	}
	return "unknown"
}

// healthTarget 是一次有界健康探测的目标。
type healthTarget struct {
	name string
	url  string
}

// probeHealthTargets 并发探测一批目标，每个目标独立超时。
// 探测本身复用 client 的 /v1/health（router 的健康判定走的也是这条路径，
// 这里不经过 Router 的失败冷却/去抖缓存，避免面板采集反过来影响派发状态）。
func probeHealthTargets(ctx context.Context, targets []healthTarget, timeout time.Duration) map[string]client.Health {
	out := make(map[string]client.Health, len(targets))
	if len(targets) == 0 {
		return out
	}
	if timeout <= 0 {
		timeout = leaseProbeTimeout
	}
	// 同一轮里同名同 URL 只探一次：relay members 里偶尔会
	// 把同一后端登记两遍（大小写/空白差异），逐条探就是重复探活
	//（问题清单 #48 里 kaggle-2 约为其它 kaggle 后端两倍的现象之一）。
	// 结果按 name 归并，重复条目只会浪费请求，不减信息。
	seen := make(map[healthTarget]bool, len(targets))
	dedup := targets[:0]
	for _, t := range targets {
		if seen[t] {
			continue
		}
		seen[t] = true
		dedup = append(dedup, t)
	}
	targets = dedup
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, t := range targets {
		t := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			h := client.New(client.Backend{Name: t.name, URL: t.url}).Health(pctx)
			mu.Lock()
			out[t.name] = h
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// profileSample 是一次成功健康探测的画像值与时间，用于探活失败时保鲜。
// 只放内存：这是"当前卡片还能不能显示上次数字"的即时状态，不是趋势历史
// （趋势由 Collector.ring/historyStore 负责，两者的数据源和用途都不同）。
//
// Generation/Sequence 是 lease_probe 源自己的版本：旧序号迟到直接丢，
// 不覆盖新画像。InvalidatedAt 是一次 503/超时留下的失效凭据，只有严格
// 晚于它的成功探活落地才清掉。
type profileSample struct {
	h                client.Health
	at               time.Time
	generation       uint64
	sequence         uint64
	seen             bool
	invalidatedAt    time.Time
	invalidationCode string
}

// rememberProfile 记下某个执行端最近一次成功的画像（不带版本，兼容旧调用）。
func (c *Collector) rememberProfile(name string, h client.Health, at time.Time) {
	if c == nil || name == "" {
		return
	}
	c.profMu.Lock()
	if c.profiles == nil {
		c.profiles = make(map[string]profileSample)
	}
	c.profiles[name] = profileSample{h: h, at: at}
	c.profMu.Unlock()
}

// rememberProfileVersioned 按 (generation, sequence) 写入探活结果。
// 返回 false 表示旧序号迟到被丢弃；返回 true 时给出当前可用的成功画像
// （失败时返回上次成功的画像 + false 的 fresh 标记由调用方看）。
func (c *Collector) rememberProfileVersioned(name string, h client.Health, at time.Time, gen, seq uint64) (applied bool, prof client.Health, profAt time.Time, fresh bool) {
	if c == nil || name == "" {
		return false, client.Health{}, time.Time{}, false
	}
	if at.IsZero() {
		at = time.Now()
	}
	c.profMu.Lock()
	defer c.profMu.Unlock()
	if c.profiles == nil {
		c.profiles = make(map[string]profileSample)
	}
	p := c.profiles[name]
	// 调用方没给序号（租约文件没有 Updated）时由台账自己推进，
	// 否则连续的两次探活都是 seq=0，第二次会被误判成旧序号丢掉。
	if seq == 0 {
		if p.seen {
			seq = p.sequence + 1
		} else {
			seq = 1
		}
	}
	if p.seen {
		if gen < p.generation {
			return false, p.h, p.at, false
		}
		if gen > p.generation {
			p.sequence = 0
		} else if seq <= p.sequence {
			return false, p.h, p.at, false // 旧探活迟到：不覆盖新值
		}
	}
	p.generation, p.sequence, p.seen = gen, seq, true
	if !h.OK {
		// 失效凭据：保留上次成功画像，但标失效；不把一次 503 写成故障画像。
		p.invalidatedAt, p.invalidationCode = at, probeInvalidationCode(h)
		c.profiles[name] = p
		return true, p.h, p.at, false
	}
	if p.invalidatedAt.IsZero() || at.After(p.invalidatedAt) {
		p.invalidatedAt, p.invalidationCode = time.Time{}, ""
		p.h, p.at = h, at
		c.profiles[name] = p
		return true, h, at, true
	}
	c.profiles[name] = p
	return true, p.h, p.at, false
}

// probeInvalidationCode 给失效凭据一个短码。
func probeInvalidationCode(h client.Health) string {
	if h.StatusCode > 0 {
		return "http " + strconv.Itoa(h.StatusCode)
	}
	if h.Failure != "" {
		return h.Failure
	}
	return "unknown"
}

// cachedProfile 取某个执行端最近一次成功的画像与时间。
func (c *Collector) cachedProfile(name string) (client.Health, time.Time, bool) {
	if c == nil || name == "" {
		return client.Health{}, time.Time{}, false
	}
	c.profMu.Lock()
	defer c.profMu.Unlock()
	p, ok := c.profiles[name]
	if ok && p.at.IsZero() {
		return client.Health{}, time.Time{}, false // 只有失效凭据、从未成功过：没有历史画像可保鲜
	}
	return p.h, p.at, ok
}

// probeInvalidated 报告某执行端是否仍带着失效凭据。
func (c *Collector) probeInvalidated(name string) (time.Time, string) {
	if c == nil || name == "" {
		return time.Time{}, ""
	}
	c.profMu.Lock()
	defer c.profMu.Unlock()
	p := c.profiles[name]
	return p.invalidatedAt, p.invalidationCode
}

// leaseLifecycleState 把租约本身的生命周期状态翻成人话。
// 它优先于网络错误："租约已回收"比"连接被拒"更接近用户要知道的事实。
func leaseLifecycleState(card *Backend) (state, text string, ok bool) {
	status := strings.ToLower(strings.TrimSpace(card.Status))
	role := strings.ToLower(strings.TrimSpace(card.RoleBadge))
	switch status {
	case "expired", "reclaiming", "reclaimed", "released":
		return "recycled", "租约已回收（等待补位）", true
	case "starting":
		return "starting", "执行端启动中（等待 executor 挂载 relay）", true
	}
	if role == "starting" {
		return "starting", "执行端启动中（等待 executor 挂载 relay）", true
	}
	if card.Expired {
		return "recycled", "租约已回收（等待补位）", true
	}
	if card.Draining || role == "draining" {
		return "draining", "执行端排空中（不再接新会话）", true
	}
	if card.Degraded || status == "degraded" {
		return "degraded", "执行端降级（画像暂时不可用）", true
	}
	return "", "", false
}

// probeFailureState 按租约状态与失败分类给出一句可读文案。
// 503（relay 后端空载）与超时/连接拒绝是三种完全不同的语义，不能都写成
// "http 503: empty body" 甩给用户。
func probeFailureState(card *Backend, h client.Health) (state, text string) {
	if state, text, ok := leaseLifecycleState(card); ok {
		return state, text
	}
	switch h.Failure {
	case client.FailTimeout:
		return "timeout", "探活超时（执行端无响应）"
	case client.FailRefused:
		return "refused", "连接被拒（端口未监听）"
	case client.FailDecode:
		return "decode", "执行端响应异常（画像无法解析）"
	case client.FailHTTP:
		if h.StatusCode == http.StatusServiceUnavailable {
			// relay 在后端空载时按设计回最小 503：语义是"没有执行端挂载"，
			// 不是前端/控制面故障。租约卡说"补位中"，服务器卡说"后端空载"。
			if card.Kind == "colab" {
				return "unmounted", "执行端未挂载（补位中）"
			}
			return "unmounted", "执行端未挂载（relay 后端空载）"
		}
		return "http", fmt.Sprintf("执行端返回 HTTP %d（画像不可用）", h.StatusCode)
	}
	return "unreachable", "执行端不可达（网络异常）"
}

// applyHealth 把一次健康探测的结果写进卡片。
//
// 失败时不再直接把 client 的原始错误当卡片主文案：
//   - StateText 按租约状态/失败分类说话（启动中、未挂载（补位中）、超时…）；
//   - 有历史成功画像就保留数值并标注数据年龄（ProfileStale/ProfileAgeS），
//     只有从未成功过时才真的"画像不可用"。
func (c *Collector) applyHealth(card *Backend, h client.Health) {
	now := time.Now()
	c.rememberProfile(card.Name, h, now)
	c.paintHealth(card, h, h.OK, now)
}

// applyHealthVersioned 是租约探活的版本化入口：旧序号迟到时整次结果丢弃，
// 不覆盖卡片画像；503/超时只留失效凭据，卡片显示补位/待确认而不是故障。
func (c *Collector) applyHealthVersioned(card *Backend, h client.Health, gen, seq uint64) {
	now := time.Now()
	applied, _, _, fresh := c.rememberProfileVersioned(card.Name, h, now, gen, seq)
	if !applied {
		return // 旧探活迟到：连卡片状态都不碰
	}
	c.paintHealth(card, h, fresh, now)
}

// paintHealth 把探活结果与当前画像画到卡片上。fresh=false 表示本次是失效
// 观察（503/超时或旧序号），只改状态文案/待确认标记，数值沿用上次成功画像。
func (c *Collector) paintHealth(card *Backend, h client.Health, fresh bool, now time.Time) {
	card.OK = h.OK && fresh
	card.LatencyMS = h.LatencyM
	card.ProbeErr = h.ErrText
	if fresh {
		card.Active = h.Active
		card.MaxJobs = h.MaxJobs
		card.Sessions = h.Sessions
		card.SessionsObserved = h.SessionsObserved || h.Sessions > 0
		card.MaxSessions = h.MaxSessions
		card.SessionIdleS = h.SessionIdleS
		card.Load1 = h.Load1
		card.CPU = h.CPU
		card.MemTotalMB = h.MemTotalMB
		card.MemAvailMB = h.MemAvailMB
		card.HostHex = shortHostHex(h.Host)
		card.Err = ""
		card.State = "online"
		card.StateText = ""
		card.ProfileAgeS = 0
		card.ProfileStale = false
		card.ProbeOK = true
		card.FreeSessions = h.FreeSessions
		card.HealthPending = false
		card.NeedsConfirm = false
		card.Serviceable = !card.Expired
		if v := telemetryViewOf(card.Name, h.Telemetry, now); v != nil {
			card.Telemetry = v
			if c != nil && h.OK && h.Telemetry != nil {
				// 统一 DB 只是镜像；JSON/health 仍是权威，写失败不影响探活。
				c.recordExecutorTelemetry(card.Name, *h.Telemetry, now)
			}
		} else {
			card.Telemetry = nil
		}
		if c != nil {
			// 台账序号用纳秒时钟，保证每次成功探活序号单调前进；
			// generation=0 表示这一卡没有租约代次（与租约探活版本独立）。
			c.health.Observe(card.IdentityKeyOrName(), HealthLeaseProbe, 0, uint64(now.UnixNano()), true, now, "")
		}
	} else {
		card.State, card.StateText = probeFailureState(card, h)
		// 原始错误留在详情/日志字段：卡片主文案只认 StateText。
		card.Err = orDefault(h.ErrText, "画像不可用（探活失败）")
		card.HealthPending = true
		if c != nil && !h.OK {
			// 失败的是 lease_probe 这一路源：凭据记在同一源上，后续该源
			// 的成功探活才能清。写成 relay_view 会让卡片永久卡在待确认。
			c.health.Observe(card.IdentityKeyOrName(), HealthLeaseProbe, 0,
				uint64(now.UnixNano()), false, now, probeInvalidationCode(h))
		}
		if prof, profAt, ok := c.cachedProfile(card.Name); ok {
			card.FreeSessions = prof.FreeSessions
			card.Active = prof.Active
			card.MaxJobs = prof.MaxJobs
			card.Sessions = prof.Sessions
			card.SessionsObserved = prof.SessionsObserved || prof.Sessions > 0
			card.MaxSessions = prof.MaxSessions
			card.SessionIdleS = prof.SessionIdleS
			card.Load1 = prof.Load1
			card.CPU = prof.CPU
			card.MemTotalMB = prof.MemTotalMB
			card.MemAvailMB = prof.MemAvailMB
			card.Telemetry = telemetryViewOf(card.Name, prof.Telemetry, now)
			age := now.Sub(profAt)
			if age < 0 {
				age = 0
			}
			card.ProfileAgeS = int64(age / time.Second)
			card.ProfileStale = true
		}
	}
	if d := c.deriveCardHealth(card, now); d.Evidence > 0 || d.Pending {
		card.Online = d.Online
		card.OnlineSource = string(d.Source)
		card.HealthPending = d.Pending || card.HealthPending
		if !d.LastSeen.IsZero() {
			card.LastSeenAt = d.LastSeen.Unix()
			card.OfflineForS = int64(d.Offline / time.Second)
		}
	}
}

// IdentityKeyOrName 让没有租约身份的旧卡片也能进健康台账。
func (b *Backend) IdentityKeyOrName() string {
	if b == nil {
		return ""
	}
	if b.IdentityKey != "" {
		return b.IdentityKey
	}
	return b.Name
}

// deriveCardHealth 调健康台账现算在线态，不写回可长期为真的 online 布尔。
func (c *Collector) deriveCardHealth(card *Backend, now time.Time) HealthDerivation {
	if c == nil {
		return HealthDerivation{}
	}
	return c.health.Derive(card.IdentityKeyOrName(), now, healthFreshWindow)
}

// relayBackendStates 汇总各 group 上报的后端端口状态（同名取第一个）。
func relayBackendStates(relay *RelayState) map[string]RelayBackendState {
	out := map[string]RelayBackendState{}
	if relay == nil {
		return out
	}
	for _, g := range relay.Groups {
		for _, bs := range g.BackendStates {
			name := strings.TrimSpace(bs.Name)
			if name == "" {
				continue
			}
			if _, ok := out[name]; !ok {
				out[name] = bs
			}
		}
	}
	return out
}

// applyRelayState 把 relay 的端口级状态贴到卡片上：绑端口失败升级成
// "端口被占用，relay 无法监听"的明确文案，REGISTER 被拒原因也带出来。
func applyRelayState(card *Backend, bs RelayBackendState) {
	if bs.Reject != "" {
		card.RelayReject = bs.Reject
		card.RelayRejectAt = bs.RejectAt
	}
	if !bs.Listen && strings.TrimSpace(bs.Error) != "" {
		text := "端口被占用，relay 无法监听"
		if addr := strings.TrimSpace(bs.Addr); addr != "" {
			text += "（" + addr
			if bs.FailedAt > 0 {
				text += "，" + time.Unix(bs.FailedAt, 0).Format("15:04:05") + " 起"
			}
			text += "：" + bs.Error + "）"
		} else {
			text += "：" + bs.Error
		}
		// 身份不匹配是更重的事实：端口应答的是另一台设备，别被端口占用文案盖掉。
		if !card.IdentityMismatch {
			card.State = "bind_failed"
			card.StateText = text
		}
	}
	if card.RelayReject != "" && !card.OK {
		card.StateText = strings.TrimRight(card.StateText, "。") + "；最近 REGISTER 被拒：" + card.RelayReject
	}
}

// collectColabCards 把 Sched.Colab.Leases 展开成一条租约一张卡。
// 同时返回租约文件里出现过的 backend 名，供 Refresh 抑制重复的旧卡片。
func (c *Collector) collectColabCards(ctx context.Context, st *SchedState, proxy *ProxyStatusFile, relay *RelayState, extraStatuses ...[]ProviderStatus) ([]Backend, map[string]bool) {
	names := colabLeaseNames(st)
	if st == nil || st.Colab == nil {
		return nil, names
	}
	relayStates := relayBackendStates(relay)
	relayTargets := newRelayTargetSet(relay)
	relayFacts := relaySessionFacts(relay, time.Now())
	relayBacked := map[string]bool{}
	now := time.Now()
	nowUnix := now.Unix()
	leases := liveColabLeases(st.Colab.Leases)
	lByName := make(map[string]*sched.ColabLease, len(leases))
	for i := range leases {
		name := strings.TrimSpace(leases[i].Backend)
		if name == "" {
			name = strings.TrimSpace(leases[i].Relay)
		}
		if name != "" {
			lByName[name] = &leases[i]
		}
	}
	cards := make([]Backend, 0, len(leases))
	targets := make([]healthTarget, 0, len(leases))
	for _, l := range leases {
		name := strings.TrimSpace(l.Backend)
		if name == "" {
			name = strings.TrimSpace(l.Relay)
		}
		if name == "" {
			continue
		}
		ctl, ok := st.Colab.Control[name]
		if !ok {
			// 旧文件可能只按 backend="colab" 记控制项。
			ctl = st.Colab.Control["colab"]
		}
		hl, ok := st.Colab.Health[name]
		if !ok {
			hl = st.Colab.Health["colab"]
		}
		draining := l.Draining || ctl.DrainUntil > nowUnix
		expires := l.ExpiresAt
		// region 在 lease 文件里没有专用字段；用空值保持主键稳定。
		// 三池页有 site 字段时由 detailFor 填 region。
		id := MakeLeaseIdentity(l.LeaseKind(), "", l.Account, name, l.ID, "")
		card := Backend{
			Name:                 name,
			Kind:                 "colab",
			Provider:             l.LeaseKind(),
			Account:              id.AccountAlias,
			AccountAlias:         id.AccountAlias,
			AccountAliasFallback: id.AliasFallback,
			IdentityKey:          id.Key(),
			LeaseIDShort:         id.LeaseIDShort,
			Role:                 l.Role,
			RoleBadge:            colabRoleBadge(l, draining),
			Status:               l.Status,
			ExpiresAt:            expires,
			RemainingS:           expires - nowUnix,
			Expired:              expires > 0 && expires <= nowUnix,
			Draining:             draining,
			DrainUntil:           ctl.DrainUntil,
			CooldownUntil:        hl.CooldownUntil,
			Degraded:             l.Degraded,
			Proxy:                proxy.infoFor([]string{l.Backend, l.Relay}, now),
		}
		if expires == 0 {
			card.RemainingS = 0
		}
		if url := c.leaseProbeURL(l, relayStates); url != "" {
			card.URL = url
			if relayTargets.matches(url) {
				// relay 后端端口：不发任何 TCP/HTTP 探活，在线态只读会话表。
				relayBacked[name] = true
				c.probeAudit.note(name, probeClassRelayBackend, 0, true)
			} else {
				targets = append(targets, healthTarget{name: name, url: url})
			}
		} else if f, ok := relayFacts[name]; ok {
			relayBacked[name] = true
			applyRelaySessionFact(&card, f, now)
		} else {
			card.State = "no_port"
			card.StateText = "找不到租约 relay 端口（画像不可用）"
			card.Err = card.StateText
		}
		cards = append(cards, card)
	}
	// 首帧：先把上次可信快照铺进卡片并标待确认；后台探活落地后自然覆盖。
	if c.cfg.FirstFramePath != "" {
		if snap, err := LoadFirstFrameSnapshot(c.cfg.FirstFramePath, now, c.cfg.FirstFrameConfirmAfter); err == nil {
			mergeFirstFrame(cards, snap, now, c.cfg.FirstFrameConfirmAfter)
		}
	}
	// 探活分级（probe_tier.go）：只探本轮到点的卡片；未到点的用上一轮
	// 已经落地的探活结果重画（不发请求，数字最多旧一个档位间隔）。
	if len(targets) > 0 {
		dueTargets := make([]healthTarget, 0, len(targets))
		for _, t := range targets {
			if c.cardDue(t.name, "colab", 0, now) {
				dueTargets = append(dueTargets, t)
			}
		}
		health := probeHealthTargets(ctx, dueTargets, leaseProbeTimeout)
		for name, h := range health {
			c.cardObserved(name, "colab", 0, h, now)
		}
		for i := range cards {
			if h, ok := health[cards[i].Name]; ok {
				var gen uint64
				// 探活序号必须与台账的 UnixNano 时钟同源、每次探活都前进。
				// 旧代码用租约 Updated（秒级，租约文件不变时恒定）当 seq：
				// 一次 503 落地后，Updated 不变的成功探活会被 rememberProfileVersioned
				// 当旧序号整次丢弃，paintHealth 不执行，台账凭据永远清不掉。
				// seq=0 让 rememberProfileVersioned 按探活次数自增（代次仍用 Generation）。
				if l := lByName[cards[i].Name]; l != nil && l.Generation > 0 {
					gen = uint64(l.Generation)
				}
				c.applyHealthVersioned(&cards[i], h, gen, 0)
				cards[i].Fresh = true
			} else {
				// 未到点：把上一轮的探活字段搬回来，不发请求。
				c.carryPrevCard(&cards[i])
			}
		}
	}
	for i := range cards {
		if !cards[i].Fresh {
			c.carryPrevCard(&cards[i])
		}
	}
	for i := range cards {
		if bs, ok := relayStates[cards[i].Name]; ok {
			applyRelayState(&cards[i], bs)
			// relay_view 源：只记这台后端自己-port 的监听结果，
			// 一台后端的 503 不会写到别的后端键上（不全红）。
			// seq/观察时间都用本次采集的时钟：FailedAt/RejectAt 是
			// 上一次绑端口事故的秒级时间戳，拿来当序号会在同一秒的
			// REGISTER-REPLACED/STREAM-DROP 抖动里停滞，成功观察进不来。
			seq := uint64(now.UnixNano())
			c.health.Observe(cards[i].IdentityKeyOrName(), HealthRelayView, 0, seq, bs.Listen, now, "")
		}
		// 在线态从三源台账现算；relay_view 只在 relay 真有上报时记一条。
		if d := c.health.Derive(cards[i].IdentityKeyOrName(), now, healthFreshWindow); d.Evidence > 0 || d.Pending {
			cards[i].Online = d.Online
			cards[i].OnlineSource = string(d.Source)
			cards[i].HealthPending = d.Pending || cards[i].HealthPending
			if !d.LastSeen.IsZero() {
				cards[i].LastSeenAt = d.LastSeen.Unix()
				cards[i].OfflineForS = int64(d.Offline / time.Second)
			}
		}
	}
	// Colab lane 的 provider status 作为本地探活失败时的兜底事实源：
	// 同一批租约里在线机器/会话数不再被误报成 0，且与 discovery 卡片同源。
	var providerStatuses []ProviderStatus
	if len(extraStatuses) > 0 {
		providerStatuses = extraStatuses[0]
	} else if c != nil {
		providerStatuses = c.providerStatusesOf()
	}
	// relay 后端端口零探活：用会话表事实覆盖 ledger/旧画像的在线态，避免
	// “端口在听”被画成在线。逐台归属缺失时明确 UNKNOWN。此处先于
	// provider 状态合并：provider 发布的是另一条有新鲜度的事实源，可继续兜底。
	for i := range cards {
		if !relayBacked[cards[i].Name] {
			continue
		}
		if f, ok := relayFacts[cards[i].Name]; ok {
			applyRelaySessionFact(&cards[i], f, now)
		} else {
			cards[i].OK, cards[i].Online, cards[i].ProbeOK, cards[i].Fresh = false, false, false, false
			cards[i].State = "unknown"
			cards[i].StateText = "relay 后端端口不做探活；relay-status 无该后端事实：在线态 UNKNOWN"
			cards[i].HealthPending = true
		}
	}
	overlayColabProviderStatus(cards, providerStatuses, now)
	// agents=0 是明确的“未注册”事实：即使 provider 状态文件滞后说健康，
	// 也不得显示在线（隔离态假 200 的主要来源）。
	for i := range cards {
		if !relayBacked[cards[i].Name] {
			continue
		}
		if f, ok := relayFacts[cards[i].Name]; ok && f.Fresh && f.Agents == 0 {
			applyRelaySessionFact(&cards[i], f, now)
		}
	}
	// 只写第一帧字段，派生值不存。
	if c.cfg.FirstFramePath != "" {
		ff := make([]FirstFrameCard, 0, len(cards))
		for _, card := range cards {
			ff = append(ff, FirstFrameCard{Name: card.Name, Online: card.Online, Version: card.Version, LastSeenAt: card.LastSeenAt})
		}
		sortFirstFrameCards(ff)
		_, _, _ = WriteFirstFrameSnapshot(c.cfg.FirstFramePath, ff)
	}
	c.storeCards(cards)
	return cards, names
}

// summarizeColabPool 计算 Sched 卡片要展示的池子汇总。
// 只统计在线租约的负载；最闲的一台也在在线租约里挑。
func summarizeColabPool(cards []Backend) *ColabPoolSummary {
	if len(cards) == 0 {
		return nil
	}
	s := &ColabPoolSummary{Total: len(cards)}
	for _, b := range cards {
		if b.Provider != "" {
			s.Provider = b.Provider
			break
		}
	}
	best := -1
	for i, b := range cards {
		if b.Expired {
			s.Expired++
		}
		if b.Draining {
			s.Draining++
		}
		if !b.OK {
			continue
		}
		s.Online++
		s.Load1 += b.Load1
		s.Sessions += registryCardSessions(&b)
		s.Active += b.Active
		s.MaxSessions += b.MaxSessions
		s.MaxJobs += b.MaxJobs
		if best < 0 || b.Load1 < cards[best].Load1 ||
			(b.Load1 == cards[best].Load1 && b.Name < cards[best].Name) {
			best = i
		}
	}
	if best >= 0 {
		s.IdleBackend = cards[best].Name
		s.IdleLoad1 = cards[best].Load1
		s.IdleSessions = registryCardSessions(&cards[best])
	}
	return s
}

// serverSources 合成本轮的服务器执行端视图（三种来源各一份事实）。
//
// 成员集合 = executors/ 策略名 ∪ relay 成员/后端名。刻意不把
// backends.json 里「只有后端名」的条目拉进来：那是传统卡片的范围，否则
// local/legacy1 之类会凭空变成服务器卡，行为改动过大且没有信息量。
func (c *Collector) serverSources(relay *RelayState, colabNames map[string]bool) map[string]*serverSource {
	srcs := map[string]*serverSource{}
	get := func(name string) *serverSource {
		if s, ok := srcs[name]; ok {
			return s
		}
		s := &serverSource{name: name}
		srcs[name] = s
		return s
	}
	policies, policyAt := loadPolicyCards(c.policyDir())
	for name, pc := range policies {
		s := get(name)
		s.policy = pc
		s.kind = pc.Kind
		s.roots = append([]string{}, pc.Roots...)
		s.maxSession = pc.MaxSessions
		s.priority = pc.Priority
		if pc.ModUnix > s.updated {
			s.updated = pc.ModUnix
		}
	}

	// Colab 池成员（colab-a…d）只由租约卡负责：它们可能只在 relay 的
	// 18881 组里出现，策略目录与租约文件里都没有记录；若按普通成员合成，
	// 就会得到一张没有 backend_url 的幽灵服务器卡。
	colabPoolNames := make(map[string]bool, len(executor.ColabRelayBackends))
	for _, b := range executor.ColabRelayBackends {
		colabPoolNames[strings.ToLower(b.Name)] = true
	}
	skip := func(name string) bool {
		if strings.EqualFold(name, "colab") || colabNames[name] || colabPoolNames[strings.ToLower(name)] {
			return true
		}
		if pc := policies[name]; pc != nil && pc.Kind == executor.KindColab {
			return true
		}
		return false
	}

	for name, pc := range policies {
		if skip(name) {
			delete(srcs, name)
			_ = pc
		}
	}
	if relay != nil {
		for _, g := range relay.Groups {
			for _, list := range [][]string{g.Members, g.Backends} {
				for _, m := range list {
					m = strings.TrimSpace(m)
					if m == "" || skip(m) {
						continue
					}
					s := get(m)
					s.inRelay = true
					if g.Updated > s.updated {
						s.updated = g.Updated
					}
				}
			}
		}
	}
	if c.rt != nil {
		relayAddr := relayBackendStates(relay)
		for _, b := range c.rt.Config().Backends {
			s, ok := srcs[b.Name]
			if !ok {
				continue // 只有后端名的条目归传统卡片，不合成服务器卡
			}
			s.inBackends = true
			if s.kind == "" {
				s.kind = strings.ToLower(strings.TrimSpace(b.Kind))
			}
			if s.priority == 0 {
				s.priority = b.Priority
			}
			// URL 优先级：relay 回报的监听地址（实际在听的）→ backends.json
			// （派发事实）→ 策略推导（proxy/backend 端口）。
			switch {
			case strings.TrimSpace(relayAddr[b.Name].Addr) != "":
				s.url = "http://" + strings.TrimSpace(relayAddr[b.Name].Addr)
			case strings.TrimSpace(b.URL) != "":
				s.url = strings.TrimSpace(b.URL)
			default:
				s.url = s.policy.policyURL()
			}
		}
	}
	for name, s := range srcs {
		if s.url == "" {
			s.url = s.policy.policyURL()
		}
		if st, err := os.Stat(c.policyDir() + "/" + name + ".json"); err == nil {
			if mt := st.ModTime().Unix(); mt > s.updated {
				s.updated = mt
			}
		}
		if s.updated == 0 && policyAt > 0 {
			s.updated = policyAt
		}
	}
	return srcs
}

// serverDeletable 报告这台设备能不能走面板删除流程：必须有 resident 策略
// （resident 或 legacy 空 kind），租约/colab 策略不算。
func serverDeletable(src *serverSource) bool {
	if src == nil || src.policy == nil {
		return false
	}
	switch src.policy.Kind {
	case executor.KindPlain, executor.KindResident:
		return true
	}
	return false
}

// collectServerCards 把三个来源合成「一台服务器一张卡」：
//
//	executors/ 策略目录   配置事实（kind/provider/roots/sessions/端口）
//	backends.json         派发事实（后端名 + URL）
//	relay-status.json     运行事实（group 成员、后端监听地址、心跳新鲜度）
//
// 不再读 executors.json（apply 摘要没有定时写入端，必然过期，见
// server_identity.go 顶部注释）。同一 backend_url 只出一张卡，名字取执行端
// 自报的 health.name；relay 状态缺失时不合成（调用方回落到 backends.json
// 的旧卡片），状态过期仍保留，只打 stale 标记。
func (c *Collector) collectServerCards(ctx context.Context, relay *RelayState, colabNames map[string]bool, legacyProbed map[string]client.Health) ([]Backend, map[string]bool) {
	names := map[string]bool{}
	if relay == nil || !relay.Reported {
		return nil, names
	}
	srcs := c.serverSources(relay, colabNames)
	relayTargets := newRelayTargetSet(relay)
	nowSrv := time.Now()
	relayFacts := relaySessionFacts(relay, nowSrv)
	relayByURL := map[string]bool{}

	// 按 backend_url 分组：同一 URL 上的多个注册名（kaggle 与
	// kaggle-balsercamps-2 都指向 19020、kaggle-probe 与 kaggle-balsercamps
	// 都指向 19018）只出一张卡，其余名字进 aliases。
	type urlGroup struct {
		url   string
		names []string
	}
	groups := map[string]*urlGroup{}
	for name, s := range srcs {
		key := serverGroupKey(name, s.url)
		g, ok := groups[key]
		if !ok {
			g = &urlGroup{url: s.url}
			groups[key] = g
		}
		g.names = append(g.names, name)
		names[name] = true // 卡片已代表这个名字，旧卡片一律让位
	}
	type cardGroup struct {
		url  string
		pref string
		all  []string
	}
	gs := make([]*cardGroup, 0, len(groups))
	for _, g := range groups {
		sort.Strings(g.names)
		gs = append(gs, &cardGroup{url: g.url, pref: canonicalName(srcs, g.names), all: g.names})
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].pref < gs[j].pref })

	// 旧卡（backends.json）与这张卡指向同一个 URL 时，本轮已经真探过的
	// 直接复用结果：面板只展示这张卡（旧卡被 suppressed），再打一次
	// /v1/health 纯属重复探活，是 STREAM-DROP 噪音的主要来源（问题清单
	// #48：kaggle 每后端约 23 次/分，正是两处探活叠加）。
	urlProbed := map[string]client.Health{}
	if c.rt != nil {
		for _, b := range c.rt.Config().Backends {
			u := strings.TrimSpace(b.URL)
			if u == "" {
				continue
			}
			if h, ok := legacyProbed[b.Name]; ok {
				if _, seen := urlProbed[u]; !seen {
					urlProbed[u] = h
				}
			}
		}
	}
	targets := make([]healthTarget, 0, len(gs))
	health := map[string]client.Health{}
	for _, g := range gs {
		if g.url == "" {
			continue
		}
		if relayTargets.matches(g.url) {
			relayByURL[g.url] = true
			c.probeAudit.note(g.pref, probeClassRelayBackend, 0, true)
			continue
		}
		if h, ok := urlProbed[g.url]; ok {
			health[g.pref] = h
			continue
		}
		if !c.cardDue(g.pref, "server", srcs[g.pref].priority, nowSrv) {
			continue
		}
		targets = append(targets, healthTarget{name: g.pref, url: g.url})
	}
	if len(targets) > 0 {
		for name, h := range probeHealthTargets(ctx, targets, leaseProbeTimeout) {
			health[name] = h
		}
	}

	cards := make([]Backend, 0, len(gs))
	for _, g := range gs {
		h, probed := health[g.pref]
		canonical := g.pref
		if probed && h.OK {
			if member, ok := foldMember(g.all, h.Name); ok {
				canonical = member
			}
		}
		src := srcs[canonical]
		if src == nil {
			src = srcs[g.pref]
		}
		card := Backend{
			Name:        canonical,
			Kind:        "server",
			URL:         g.url,
			Roots:       append([]string{}, src.roots...),
			MaxSessions: src.maxSession,
			Stale:       relay.Stale,
			Deletable:   serverDeletable(src),
			Priority:    src.priority,
			Provider:    src.policy.providerOr(""),
		}
		if src.updated > card.Updated {
			card.Updated = src.updated
		}
		if relay.Updated > card.Updated {
			card.Updated = relay.Updated
		}
		if g.url == "" {
			card.Err = "缺少 backend_url（策略目录、backends.json、relay-status 都没有）"
		}
		if probed {
			declaredMax := card.MaxSessions
			c.applyHealth(&card, h)
			// 动态容量模式下 /v1/health.max_sessions 是按当前内存余量现算的
			// 有效上限（会随 BRIDGE_SESSION_MEM_MB/水位浮动），必须优先于策略里
			// 固定的 -max-sessions/声明值；只有固定容量或执行端未上报时才回退
			// 到策略声明，保持旧部署兼容。
			if strings.EqualFold(strings.TrimSpace(h.CapacityMode), "dynamic") && card.MaxSessions > 0 {
				// 使用执行端实测的有效上限。
			} else if declaredMax > 0 {
				card.MaxSessions = declaredMax
			}
			card.Fresh = true
			card.ProbeTS = nowSrv.Unix()
			if card.Updated < card.ProbeTS {
				card.Updated = card.ProbeTS
			}
			c.cardObserved(canonical, "server", card.Priority, h, nowSrv)
		} else if relayByURL[g.url] {
			// relay 后端端口零探活：在线态只读会话表事实。
			if f, ok := relayFacts[canonical]; ok {
				applyRelaySessionFact(&card, f, nowSrv)
			} else {
				card.OK, card.Online, card.ProbeOK, card.Fresh = false, false, false, false
				card.State = "unknown"
				card.StateText = "relay 后端端口不做探活；relay-status 无该后端事实：在线态 UNKNOWN"
				card.HealthPending = true
				card.Stale = true
			}
		} else {
			// 未到点：用上一轮探活结果重画，不发请求。
			c.carryPrevCard(&card)
		}
		applyServerMeta(&card, src, h)
		// 身份校验（D）：端口上应答的自报名与卡片名不一致 → 不得显示在线。
		healthName, mismatch := identityVerdict(canonical, h, probed)
		if mismatch {
			applyIdentityMismatch(&card, healthName)
		} else if healthName != "" {
			card.HealthName = healthName
		}
		if len(g.all) > 1 {
			for _, n := range g.all {
				if n != canonical {
					card.Aliases = append(card.Aliases, n)
				}
			}
		}
		if bs, ok := relayBackendStates(relay)[canonical]; ok {
			applyRelayState(&card, bs)
		}
		cards = append(cards, card)
	}
	sort.SliceStable(cards, func(i, j int) bool { return cards[i].Name < cards[j].Name })
	c.storeCards(cards)
	return cards, names
}

// foldMember 在别名集合里按大小写不敏感匹配执行端自报名，返回组内原名。
func foldMember(names []string, want string) (string, bool) {
	want = strings.TrimSpace(want)
	if want == "" {
		return "", false
	}
	for _, n := range names {
		if backendname.Equal(n, want) {
			return n, true
		}
	}
	return "", false
}
