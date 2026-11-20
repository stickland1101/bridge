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
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sessionlog"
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
	Name         string        `json:"name"`
	URL          string        `json:"url"`
	Local        bool          `json:"local"`
	OK           bool          `json:"ok"`
	LatencyMS    int64         `json:"latency_ms"`
	Active       int64         `json:"active"`
	MaxJobs      int           `json:"max_jobs"`
	Sessions     int64         `json:"sessions"`
	MaxSessions  int           `json:"max_sessions"`
	SessionIdleS int           `json:"session_idle_s"`
	Note         string        `json:"note"`
	Err          string        `json:"err"`
	Sys          proto.SysInfo `json:"sys"`
	History      []Sample      `json:"history"`

	Procs      []proto.Proc `json:"procs"`
	ProcsTotal int          `json:"procs_total"`
	ProcsErr   string       `json:"procs_err"`
}

// Viewer 是当前访问者的身份信息，下发到前端做权限控制。
type Viewer struct {
	User       string `json:"user"`
	Role       string `json:"role"`
	IsAdmin    bool   `json:"is_admin"`
	AdminOn    bool   `json:"admin_on"`    // 是否启用了账号文件
	LogsOn     bool   `json:"logs_on"`     // 是否启用了日志源配置
	SessionsOn bool   `json:"sessions_on"` // 是否启用了会话事件视图
}

// Snapshot 是一次完整采集的结果。
type Snapshot struct {
	TS         int64                `json:"ts"`
	Version    string               `json:"version"`
	Backends   []Backend            `json:"backends"`
	Queue      QueueState           `json:"queue"`
	HistoryErr string               `json:"history_err"`
	Sessions   []sessionlog.Session `json:"sessions"`     // 会话生命周期（最近 N 个）
	Failures   []sessionlog.Event   `json:"failures"`     // 失败事件（最近 N 条）
	EventsErr  string               `json:"events_err"`   // 事件文件读取错误
	Me         Viewer               `json:"me,omitempty"` // 当前访问者身份（Handler 注入，不落采集缓存）
}

// Config 是采集器参数。
type Config struct {
	History    int                   // 每个后端保留的样本数（默认 90）
	ProcsLimit int                   // 每张卡片列多少进程（默认 12，0 表示不采集）
	StatePath  string                // 趋势落盘路径，空表示只留内存
	QueuePath  string                // heavy-queue 状态文件，空表示不展示
	LocalSys   func() proto.SysInfo  // local 后端画像（cmd 注入，避免依赖 server 包）
	LocalProcs func(int) proto.Procs // local 后端进程表
	Version    string                // 版本号，显示在页脚

	AdminStore *AdminStore // 管理员/审计（可选，nil 表示不启用写接口鉴权增强）
	LogStore   *LogStore   // 日志源（可选，nil 表示不启用日志页）

	// SessionEventsPath 会话生命周期事件文件（shim 写）。空表示不展示会话视图。
	SessionEventsPath string
	SessionEventsN    int // 读取的事件条数上限，<=0 用默认 500

	// TrustProxy 信任反向代理透传的 X-Forwarded-User（仅当请求来自回环）。
	// 用于「nginx 已做 basic auth、dash 只负责角色映射」的部署：
	// 浏览器 → nginx(basic auth) → dash(回环)，nginx 认证通过后把用户名放进头，
	// dash 据此认定 admin。因 dash 只监听回环，外部无法伪造该头。
	TrustProxy bool
}

// Collector 定时采集并保留环形历史。
type Collector struct {
	rt  *router.Router
	cfg Config

	hist *historyStore

	mu   sync.RWMutex
	snap Snapshot
	ring map[string][]Sample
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
		rt:   rt,
		cfg:  cfg,
		hist: newHistoryStore(cfg.StatePath),
		ring: map[string][]Sample{},
		snap: Snapshot{TS: time.Now().Unix()},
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
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := Snapshot{
		TS:         c.snap.TS,
		Version:    c.snap.Version,
		HistoryErr: c.snap.HistoryErr,
		Queue:      c.snap.Queue,
		EventsErr:  c.snap.EventsErr,
		Sessions:   append([]sessionlog.Session{}, c.snap.Sessions...),
		Failures:   append([]sessionlog.Event{}, c.snap.Failures...),
		Backends:   make([]Backend, len(c.snap.Backends)),
	}
	copy(out.Backends, c.snap.Backends)
	for i := range out.Backends {
		out.Backends[i].History = append([]Sample{}, c.snap.Backends[i].History...)
		out.Backends[i].Procs = append([]proto.Proc{}, c.snap.Backends[i].Procs...)
	}
	out.Queue.Running = append([]QueueItem{}, c.snap.Queue.Running...)
	out.Queue.Queued = append([]QueueItem{}, c.snap.Queue.Queued...)
	return out
}

// Run 后台定时采集，直到 ctx 结束。首轮立即执行，页面不会先空一拍。
func (c *Collector) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	c.Refresh(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Refresh(ctx)
		}
	}
}

// Refresh 采集一轮：容量来自 router 的健康缓存，画像/进程现拉。
func (c *Collector) Refresh(ctx context.Context) Snapshot {
	rows := c.rt.All(ctx)
	byName := make(map[string]router.Row, len(rows))
	for _, r := range rows {
		byName[r.Backend.Name] = r
	}

	// 按优先级排序展示，与 CLI status 的顺序一致。
	backends := c.rt.Config().Backends
	ordered := append([]client.Backend(nil), backends...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Priority > ordered[j].Priority })

	out := Snapshot{TS: time.Now().Unix(), Version: c.cfg.Version, Backends: make([]Backend, 0, len(ordered))}
	for _, b := range ordered {
		row := byName[b.Name]
		e := Backend{
			Name:         b.Name,
			URL:          b.URL,
			Local:        b.Local,
			OK:           row.OK,
			LatencyMS:    row.Health.LatencyM,
			Active:       row.Health.Active,
			MaxJobs:      row.Health.MaxJobs,
			Sessions:     row.Health.Sessions,
			MaxSessions:  row.Health.MaxSessions,
			SessionIdleS: row.Health.SessionIdleS,
			Note:         row.Health.ErrText,
			Sys:          c.sysFor(ctx, row),
		}
		if e.Local {
			e.Note = "本机执行"
		}
		// 两类错误分开展示：note 是"后端连不上"，err 是"后端活着但吐不出画像"
		// （典型是旧版本执行端）。混在一起会让人以为服务挂了。
		e.Err = e.Sys.ErrText

		// 画像都拿不到就别再问进程表了，省一个超时等待。
		if e.Sys.OK && c.cfg.ProcsLimit > 0 {
			pr := c.procsFor(ctx, row)
			e.Procs = pr.List
			e.ProcsTotal = pr.Total
			e.ProcsErr = pr.ErrText
			if e.Procs == nil {
				e.Procs = []proto.Proc{}
			}
		} else {
			e.Procs = []proto.Proc{}
		}
		out.Backends = append(out.Backends, e)
	}

	out.TS = time.Now().Unix()
	out.Queue = readQueue(c.cfg.QueuePath)

	// 会话生命周期事件：从 shim 写的 JSONL 读尾部，聚合成会话与失败列表。
	out.Sessions = []sessionlog.Session{}
	out.Failures = []sessionlog.Event{}
	if c.cfg.SessionEventsPath != "" {
		n := c.cfg.SessionEventsN
		if n <= 0 {
			n = 500
		}
		events := sessionlog.ReadTail(c.cfg.SessionEventsPath, n)
		out.Sessions = sessionlog.BuildSessions(events)
		out.Failures = sessionlog.FailureEvents(events)
		if _, err := os.Stat(c.cfg.SessionEventsPath); err != nil {
			out.EventsErr = "事件文件不可读: " + err.Error()
		}
	}

	c.mu.Lock()
	for i := range out.Backends {
		e := &out.Backends[i]
		if e.Sys.OK {
			s := Sample{TS: out.TS, MemUsed: e.Sys.MemUsedP, SwapUsed: e.Sys.SwapUsedM,
				Load1: e.Sys.Load1, Procs: e.Sys.Procs}
			h := append(c.ring[e.Name], s)
			if len(h) > c.cfg.History {
				h = h[len(h)-c.cfg.History:]
			}
			c.ring[e.Name] = h
			c.hist.append(e.Name, s)
		}
		// 用空切片而非 nil：JSON 里给前端 [] 比 null 好处理。
		e.History = append([]Sample{}, c.ring[e.Name]...)
	}
	if c.hist.shouldCompact() {
		c.hist.compact(c.ring)
	}
	out.HistoryErr = c.hist.errText()
	c.snap = out
	c.mu.Unlock()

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
		case strings.HasSuffix(p, "/api/state"):
			snap := c.Snapshot()
			snap.Me = c.viewerOf(r)
			writeJSON(w, snap)
		case strings.HasSuffix(p, "/api/kill"):
			c.handleKill(w, r)
		case strings.HasSuffix(p, "/api/sessions"):
			c.handleSessions(w, r)
		case strings.HasSuffix(p, "/api/failures"):
			c.handleFailures(w, r)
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
	} else if c.cfg.AdminStore != nil && (c.cfg.AdminStore.Enabled() || user != "") {
		st := c.cfg.AdminStore
		auth = c.authMiddleware(mux, st, user, pass)
	} else if authSpec != "" {
		auth = singleAuth(mux, user, pass)
	}
	return auth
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
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONStatus 以指定状态码输出 JSON（先写状态码再写 body）。
func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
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
