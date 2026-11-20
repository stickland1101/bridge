// Package router 负责在后端之间做选择。
//
// 策略是「优先级 + 容量 + 能力」三段过滤，而不是简单轮询。
// 本仓库只保留一种挂载方式：执行端通过 relay 反向隧道挂载，
// 挂载即在线、掉线即空载，不做任何云主机启停/唤醒。
package router

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// Logf 由调用方注入（shim 写自己的日志文件），默认丢弃，避免污染协议流。
var Logf = func(format string, a ...any) {}

// Config 是路由配置。
type Config struct {
	Backends      []client.Backend  `json:"backends"`
	HealthTTLS    int               `json:"health_ttl_s"`
	FallbackLocal bool              `json:"fallback_local"`
	LocalBin      string            `json:"local_bin"`    // 本地兜底时执行的二进制
	PathMap       map[string]string `json:"path_map"`     // 本地前缀 -> 远端前缀
	AutoPush      bool              `json:"auto_push"`    // 远端缺目录时自动推送
	SyncPiAuth    bool              `json:"sync_pi_auth"` // 会话前同步 pi 认证到远端
}

type cached struct {
	h  client.Health
	at time.Time
}

// Router 持有后端列表与健康缓存。
type Router struct {
	cfg   Config
	mu    sync.Mutex
	cache map[string]cached
}

// Load 从文件加载配置；支持 token_env 间接引用，避免密钥落盘。
func Load(path string) (*Router, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	for i := range cfg.Backends {
		b := &cfg.Backends[i]
		if b.Token == "" && b.TokenEnv != "" {
			b.Token = os.Getenv(b.TokenEnv)
		}
		if b.Token == "" && b.TokenFile != "" {
			if raw, err := os.ReadFile(b.TokenFile); err == nil {
				b.Token = strings.TrimSpace(string(raw))
			}
		}
		if b.Priority == 0 {
			b.Priority = 10
		}
		if b.MaxConcurrent <= 0 {
			b.MaxConcurrent = 4
		}
	}
	if cfg.HealthTTLS <= 0 {
		cfg.HealthTTLS = 30
	}
	if cfg.LocalBin == "" {
		cfg.LocalBin = "/usr/local/bin/pi"
	}
	return &Router{cfg: cfg, cache: map[string]cached{}}, nil
}

// Config 返回只读配置副本。
func (r *Router) Config() Config { return r.cfg }

// ordered 返回按优先级降序排列的后端。
func (r *Router) ordered() []client.Backend {
	bs := append([]client.Backend(nil), r.cfg.Backends...)
	sort.SliceStable(bs, func(i, j int) bool { return bs[i].Priority > bs[j].Priority })
	return bs
}

// healthy 返回后端可用性，带 TTL 缓存，避免每个会话都打一次健康检查。
func (r *Router) healthy(ctx context.Context, b client.Backend) (client.Health, bool) {
	if b.Local {
		return client.Health{OK: true, Name: b.Name, Session: true, MaxJobs: b.MaxConcurrent}, true
	}
	r.mu.Lock()
	if c, ok := r.cache[b.Name]; ok && time.Since(c.at) < time.Duration(r.cfg.HealthTTLS)*time.Second {
		r.mu.Unlock()
		return c.h, c.h.OK
	}
	r.mu.Unlock()

	hctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	h := client.New(b).Health(hctx)
	r.mu.Lock()
	// 断联即时感知：失败不缓存，下一次探测必定重来。
	// 这样执行端掉线后，最多一个探测周期就会被判空载并回落本地，
	// 不会因缓存了失败/成功状态而把会话继续压给已断联的挂载。
	if h.OK {
		r.cache[b.Name] = cached{h: h, at: time.Now()}
	} else {
		delete(r.cache, b.Name)
	}
	r.mu.Unlock()
	return h, h.OK
}

// capacity 返回用于容量判断的（已用, 上限）。
//
// 会话看 sessions/max_sessions：执行端把长驻会话与一次性任务分开计槽后，
// 4 个空闲 pi 会话不会再被判成「4/4 饱和」而把新会话赶回本机。
// 旧版本执行端不报这两项，退回 jobs 口径，行为不变。
func capacity(h client.Health, needSession bool) (int64, int) {
	if needSession && h.MaxSessions > 0 {
		return h.Sessions, h.MaxSessions
	}
	return h.Active, h.MaxJobs
}

func saturated(h client.Health, needSession bool) bool {
	active, limit := capacity(h, needSession)
	return limit > 0 && active >= int64(limit)
}

// Pick 选出第一个可用后端。
//
// needSession=true 时只考虑声明支持会话的后端；
// 容量判断用执行端自报的 active/max_jobs，避免把请求压给已饱和的实例。
func (r *Router) Pick(ctx context.Context, needSession bool) (client.Backend, client.Health, error) {
	var lastErr error
	for _, b := range r.ordered() {
		if needSession && !b.Session {
			continue
		}
		if !needSession && !b.Exec {
			continue
		}
		h, ok := r.healthy(ctx, b)
		// 缓存里的 active 会过期：显示饱和时重探一次，避免误判把请求推给空闲实例。
		if !ok || saturated(h, needSession) {
			r.Invalidate(b.Name)
			h, ok = r.healthy(ctx, b)
		}
		if !ok {
			lastErr = fmt.Errorf("%s: unhealthy (%s)", b.Name, h.ErrText)
			continue
		}
		if saturated(h, needSession) {
			active, limit := capacity(h, needSession)
			lastErr = fmt.Errorf("%s: saturated (%d/%d)", b.Name, active, limit)
			continue
		}
		return b, h, nil
	}
	if r.cfg.FallbackLocal {
		for _, b := range r.ordered() {
			if b.Local {
				return b, client.Health{OK: true, Name: b.Name}, nil
			}
		}
	}
	if lastErr == nil {
		lastErr = client.ErrNoBackend
	}
	return client.Backend{}, client.Health{}, lastErr
}

// Candidates 返回按优先级排序的可用后端列表，供 shim 逐个尝试。
func (r *Router) Candidates(ctx context.Context, needSession bool) []client.Backend {
	var out []client.Backend
	for _, b := range r.ordered() {
		if needSession && !b.Session {
			continue
		}
		if !needSession && !b.Exec {
			continue
		}
		h, ok := r.healthy(ctx, b)
		if !ok || saturated(h, needSession) {
			r.Invalidate(b.Name)
			h, ok = r.healthy(ctx, b)
		}
		if !ok {
			continue
		}
		if saturated(h, needSession) {
			continue
		}
		out = append(out, b)
	}
	return out
}

// Row 是状态表的一行（后端 + 最新健康快照）。
type Row struct {
	Backend client.Backend
	Health  client.Health
	OK      bool
}

// All 返回全部后端（含不可用），用于状态展示。
func (r *Router) All(ctx context.Context) []Row {
	out := make([]Row, 0, len(r.cfg.Backends))
	for _, b := range r.ordered() {
		h, ok := r.healthy(ctx, b)
		out = append(out, Row{Backend: b, Health: h, OK: ok})
	}
	return out
}

// Invalidate 清掉某个后端的健康缓存，用于失败后立刻重探。
func (r *Router) Invalidate(name string) {
	r.mu.Lock()
	delete(r.cache, name)
	r.mu.Unlock()
}
