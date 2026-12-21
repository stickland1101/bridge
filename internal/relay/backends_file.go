package relay

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// backends.json 热加载（RELAY-HOTRELOAD-20261215）。
//
// 背景：relay.Server 早就有 SyncBackends + BackendsSource 的热加载骨架，
// 但真相源只有策略目录（-policy-dir）：单 relay 的静态 -backend 模式没有
// 任何文件源，device enroll 写好 backends.json 后 relay 仍按启动时的
// 白名单拒绝 REGISTER，只能重启。本文件把 backends.json 本身变成真相源：
// 文件变更（新增/删除后端）经防抖后喂给 SyncBackends，免重启生效。
//
// 语义与既有 BackendsSource 契约对齐：
//   - 从未成功加载过（文件缺失/首版就坏）→ Specs 返回 nil，SyncBackends
//     保持现状（静态后端不动）；
//   - 已有成功表后文件变坏（非法 JSON、坏 URL、读不到）→ 返回旧表副本，
//     只对这份坏内容记一次日志（"保留旧表"），不踢在线执行端；
//   - 合法但为空的 backends → 返回非 nil 空切片，表示“删光所有动态后端”；
//   - local / 无 url 的条目不是 relay 后端，直接跳过（shim 本机后端）。
//
// 变化检测用内容 SHA-256（不用 mtime+size）：写入方常在同一秒内重写，
// 且编辑器保存可能只改内容不改大小；哈希比较最稳，文件只有 KB 级，
// 每轮轮询读一遍成本可忽略。防抖：新内容必须在 Debounce 窗口内保持
// 不变才会被解析采纳，挡住“写一半”的撕裂读与连续保存抖动。

// DefaultBackendsFileDebounce 是 backends.json 变更的默认防抖窗。
const DefaultBackendsFileDebounce = 300 * time.Millisecond

// BackendsFileOptions 是 BackendsFileSource 的可调项（零值走默认）。
type BackendsFileOptions struct {
	// Debounce 是新内容的有效防抖窗；0 取 DefaultBackendsFileDebounce，
	// 负数表示不防抖（测试/启动预热用）。
	Debounce time.Duration
	// Logf 默认写标准 log.Printf 形式（与 relay.Config.Logf 同签名）。
	Logf func(format string, args ...any)
	// Now 供单测注入时钟；nil 取 time.Now。
	Now func() time.Time
}

// BackendsFileStats 是 backends.json 热加载源的累计计数快照。
// 它是 /v1/stats 的 backends_file 段，回测时用来确认“文件变更被看见”、
// “坏配置被拒绝但旧表还在”，而不是只能翻日志。
type BackendsFileStats struct {
	Path         string `json:"path"`
	DebounceMS   int64  `json:"debounce_ms"`
	Cached       bool   `json:"cached"`
	Backends     int    `json:"backends"`
	Updates      uint64 `json:"updates"`
	Rejected     uint64 `json:"rejected"`
	ReadErrors   uint64 `json:"read_errors"`
	Pending      bool   `json:"pending,omitempty"`
	PendingSince int64  `json:"pending_since,omitempty"`
	LastUpdateAt int64  `json:"last_update_at,omitempty"`
	LastErrorAt  int64  `json:"last_error_at,omitempty"`
	LastError    string `json:"last_error,omitempty"`
}

// BackendsFileSource 把一份 backends.json 变成并发安全的动态后端源。
// Specs 的签名与 Config.BackendsSource 一致，可直接赋值。
type BackendsFileSource struct {
	path     string
	debounce time.Duration
	logf     func(format string, args ...any)
	now      func() time.Time

	mu           sync.Mutex
	cached       []BackendSpec // 最后一次成功加载的表；hasCached 前为 nil
	hasCached    bool
	goodHash     [sha256.Size]byte
	pendingHash  [sha256.Size]byte
	pendingSince time.Time
	hasPending   bool
	badHash      [sha256.Size]byte // 已拒绝并记过日志的坏内容哈希
	hasBad       bool
	lastErr      error
	lastReadErr  string // 上次读文件失败的错误串（同错不重复刷日志）

	// 可观测计数：Updates 是采纳的不同合法内容版本数；Rejected 是不同坏内容
	// 版本数；ReadErrors 是读文件失败次数；LastErrorAt 在成功前保留最后一次
	// 失败时间，便于回测区分“曾经坏过又恢复”和“从未坏过”。
	updates      uint64
	rejected     uint64
	readErrors   uint64
	lastUpdateAt int64
	lastErrorAt  int64
}

// NewBackendsFileSource 构造一份 backends.json 源。path 为空时 Specs 恒
// 返回 nil（等于没配文件源），不报错——调用方按“未配置”处理即可。
func NewBackendsFileSource(path string, opts BackendsFileOptions) *BackendsFileSource {
	debounce := opts.Debounce
	if debounce == 0 {
		debounce = DefaultBackendsFileDebounce
	}
	logf := opts.Logf
	if logf == nil {
		logf = func(format string, args ...any) {}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &BackendsFileSource{path: path, debounce: debounce, logf: logf, now: now}
}

// Path 返回源文件路径。
func (s *BackendsFileSource) Path() string { return s.path }

// LastError 返回最近一次被拒绝/读不到的原因（成功加载后清空）。
func (s *BackendsFileSource) LastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// Stats 返回热加载计数快照（并发安全）。
func (s *BackendsFileSource) Stats() BackendsFileStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := BackendsFileStats{
		Path:         s.path,
		DebounceMS:   s.debounce.Milliseconds(),
		Cached:       s.hasCached,
		Backends:     len(s.cached),
		Updates:      s.updates,
		Rejected:     s.rejected,
		ReadErrors:   s.readErrors,
		Pending:      s.hasPending,
		LastUpdateAt: s.lastUpdateAt,
		LastErrorAt:  s.lastErrorAt,
	}
	if s.hasPending {
		out.PendingSince = s.pendingSince.Unix()
	}
	if s.lastErr != nil {
		out.LastError = s.lastErr.Error()
	}
	return out
}

// Specs 返回当前应生效的后端表（副本，调用方改动不影响内部缓存）。
// 语义见文件头：无成功表时 nil；有表时坏文件也返回旧表。
func (s *BackendsFileSource) Specs() []BackendSpec { return s.load(false) }

// Prime 跳过防抖窗立即尝试加载一次，供进程启动预热（先同步一次再对外
// 服务，避免启动瞬间的新后端要等一个防抖+轮询周期）。返回值同 Specs。
func (s *BackendsFileSource) Prime() []BackendSpec { return s.load(true) }

func (s *BackendsFileSource) load(force bool) []BackendSpec {
	if s.path == "" {
		return nil
	}
	raw, err := os.ReadFile(s.path)
	s.mu.Lock()
	defer s.mu.Unlock()

	if err != nil {
		s.hasPending = false
		s.lastErr = err
		s.readErrors++
		s.lastErrorAt = s.now().Unix()
		if s.lastReadErr != err.Error() {
			s.lastReadErr = err.Error()
			s.logf("backends.json 热加载不可用（保留旧表）path=%s err=%v", s.path, err)
		}
		return s.copyLocked()
	}
	s.lastReadErr = ""

	sum := sha256.Sum256(raw)
	if s.hasCached && sum == s.goodHash {
		s.lastErr = nil
		return s.copyLocked()
	}
	if s.hasBad && sum == s.badHash {
		return s.copyLocked()
	}

	now := s.now()
	if !force && s.debounce > 0 {
		if !s.hasPending || sum != s.pendingHash {
			s.pendingHash = sum
			s.pendingSince = now
			s.hasPending = true
			return s.copyLocked() // 先记下内容，等它稳定（防抖）
		}
		if now.Sub(s.pendingSince) < s.debounce {
			return s.copyLocked()
		}
	}
	s.hasPending = false

	specs, perr := parseBackendsFile(raw)
	if perr != nil {
		s.badHash = sum
		s.hasBad = true
		s.lastErr = perr
		s.rejected++
		s.lastErrorAt = now.Unix()
		s.logf("backends.json 热加载拒绝坏配置（保留旧表）path=%s err=%v", s.path, perr)
		return s.copyLocked()
	}
	s.cached = specs
	s.hasCached = true
	s.goodHash = sum
	s.hasBad = false
	s.lastErr = nil
	s.updates++
	s.lastUpdateAt = now.Unix()
	names := make([]string, 0, len(specs))
	for _, sp := range specs {
		names = append(names, sp.Name)
	}
	s.logf("backends.json 热加载已更新 path=%s backends=%v", s.path, names)
	return s.copyLocked()
}

func (s *BackendsFileSource) copyLocked() []BackendSpec {
	if !s.hasCached {
		return nil
	}
	out := make([]BackendSpec, len(s.cached))
	copy(out, s.cached)
	return out
}

// backendsFileEntry 是 backends.json 里一条后端声明的最小视图。
// 文件里其余字段（token/token_file/priority/agents…）relay 不关心，
// 全部容忍未知字段——apply 写出的文件字段会随版本增长。
type backendsFileEntry struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Local bool   `json:"local"`
}

type backendsFileDoc struct {
	Backends []backendsFileEntry `json:"backends"`
}

// parseBackendsFile 把文件字节解析成 relay 后端表。
//
// 校验口径：一条远端条目（非 local、url 非空）若名字为空、URL 解析不了
// 或缺端口，整份文件判坏（保留旧表）——半张新表会把本来写对的后端误删，
// 不如整份拒绝等写入方修好。local 条目与无 url 条目直接跳过（本机后端
// 不归 relay）。重名保留首条（apply 正常不会写重名；重复声明同一
// listen.backend 的跨文件情形由 SyncBackends 的端口锁处理）。
// 返回的切片恒非 nil：合法空表 = 显式删除全部动态后端。
func parseBackendsFile(raw []byte) ([]BackendSpec, error) {
	var doc backendsFileDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("backends.json 不是合法 JSON: %w", err)
	}
	out := make([]BackendSpec, 0, len(doc.Backends))
	seen := make(map[string]bool, len(doc.Backends))
	for i, e := range doc.Backends {
		name := strings.TrimSpace(e.Name)
		rawURL := strings.TrimSpace(e.URL)
		if e.Local || rawURL == "" {
			continue
		}
		if name == "" {
			return nil, fmt.Errorf("backends[%d] 远端条目缺 name（url=%q）", i, rawURL)
		}
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, fmt.Errorf("backends[%d] %s 的 url 解析失败: %w", i, name, err)
		}
		host, portStr, err := net.SplitHostPort(u.Host)
		if err != nil {
			return nil, fmt.Errorf("backends[%d] %s 的 url %q 缺合法 host:port: %v", i, name, rawURL, err)
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("backends[%d] %s 的 url %q 端口 %q 超出 1-65535", i, name, rawURL, portStr)
		}
		_ = host
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, BackendSpec{Name: name, Addr: u.Host})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
