// Package execstate 是「执行端死亡信号」的共享契约：relay 写、sched/preflight
// 与外部消费者（colab-lab）读。
//
// 背景（ROOTFIX-L2，2026-12-02）：relay 的 DISCONNECT 过去只写日志，执行端
// 异常断开后 sched 与 colab-lab 只能靠探活/健康轮询慢慢发现——实测约 50 秒后
// codeg 把该执行端全部会话打成 cancelled，而死亡确认为什么要 4 分钟：
// 期间新派发仍会绑到尸体租约上 spawn-fail。本包把死亡信号落成两个文件：
//
//	executor-events.jsonl  append-only 事件流（一行一条 JSON），给外部消费者
//	                       （colab-lab 探活短路）与排障用；默认 1MiB 轮转，
//	                       保留最近 200 行。
//	executor-dead.json     relay 当前判死的执行端集合（relay 写、其它进程读），
//	                       格式与 relay-status.json 同风格：version + map。
//
// 路径约定（实测依据见 deploy/docker/compose.control.yml）：relay 容器把
// ~/.config/bridge 以 ro 挂载、~/.local/state/bridge 以 rw 挂载，且根文件系统
// read_only。所以**权威路径在 state 目录**：
//
//	~/.local/state/bridge/executor-events.jsonl   权威事件流
//	~/.local/state/bridge/executor-dead.json      权威死亡标记
//
// 为了让只挂 config 目录的消费者（历史 colab-lab 容器）也能读到，事件流再
// 尽力而为地镜像一份到 ~/.config/bridge/executor-events.jsonl：写不进去
// （容器 ro）就静默跳过，绝不影响权威路径。两份内容一致；同时读到两份的
// 消费者按 (name, dead_at) 去重即可。
//
// 环境变量覆盖（运维/测试用）：
//
//	BRIDGE_STATE_DIR         state 目录（默认 ~/.local/state/bridge）
//	BRIDGE_EXECUTOR_EVENTS   事件流路径
//	BRIDGE_EXECUTOR_EVENTS_MIRROR 镜像事件流路径（空字符串表示关闭镜像）
//	BRIDGE_EXECUTOR_DEAD     死亡标记文件路径
package execstate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// 事件流与死亡标记的默认文件名。
const (
	EventsName      = "executor-events.jsonl"
	DeadName        = "executor-dead.json"
	DefaultMaxBytes = 1 << 20 // 1MiB 后轮转
	DefaultKeep     = 200     // 轮转后保留最近 200 行
)

// StaleAfter 是死亡标记的兜底有效期：超过它仍未清除的标记按“可能误杀”处理，
// 消费者应忽略标记并重新探活（sched 准入退回按实时健康判定）。
// 见 sched.DeadMarkStaleAfter（同值，独立常量便于各自演进）。
const StaleAfter = 30 * time.Minute

// Event 是事件流里的一行（JSONL）。
//
// 契约字段：name / dead_at / reason / uptime_s。
// dead_at 是 RFC3339（UTC，秒精度）；dead_at_unix 是同一时刻的 epoch 秒，
// 给不想解析时间的消费者用（附加字段，忽略不影响解析）。
type Event struct {
	Name       string `json:"name"`
	DeadAt     string `json:"dead_at"`
	DeadAtUnix int64  `json:"dead_at_unix"`
	Reason     string `json:"reason"`
	UptimeS    int64  `json:"uptime_s"`
}

// Mark 是死亡标记文件里的一条记录。字段与 Event 对齐（去掉 name：它以
// map 的键存）。
type Mark struct {
	DeadAt     string `json:"dead_at"`
	DeadAtUnix int64  `json:"dead_at_unix"`
	Reason     string `json:"reason"`
	UptimeS    int64  `json:"uptime_s"`
}

// Time 返回标记的死亡时刻（解析失败返回零值）。
func (m Mark) Time() time.Time {
	if m.DeadAtUnix > 0 {
		return time.Unix(m.DeadAtUnix, 0)
	}
	if t, err := time.Parse(time.RFC3339, m.DeadAt); err == nil {
		return t
	}
	return time.Time{}
}

// deadFile 是 executor-dead.json 的磁盘格式（与 relayctl 状态文件同风格）。
type deadFile struct {
	Version   int             `json:"version"`
	Updated   int64           `json:"updated,omitempty"`
	Executors map[string]Mark `json:"executors"`
}

// StateDir 返回 bridge 的 state 目录。
func StateDir() string {
	if v := os.Getenv("BRIDGE_STATE_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/var/lib/bridge"
	}
	return filepath.Join(home, ".local", "state", "bridge")
}

// ConfigDir 返回 bridge 的配置目录（relay 容器内只读）。
func ConfigDir() string {
	if v := os.Getenv("BRIDGE_CONFIG_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge"
	}
	return filepath.Join(home, ".config", "bridge")
}

// DefaultEventsPath 返回权威事件流路径。
func DefaultEventsPath() string {
	if v := os.Getenv("BRIDGE_EXECUTOR_EVENTS"); v != "" {
		return v
	}
	return filepath.Join(StateDir(), EventsName)
}

// DefaultMirrorPath 返回事件流的镜像路径（只挂 config 的老消费者用）。
// 显式设置为空字符串表示不镜像。
func DefaultMirrorPath() string {
	if v, ok := os.LookupEnv("BRIDGE_EXECUTOR_EVENTS_MIRROR"); ok {
		return v
	}
	return filepath.Join(ConfigDir(), EventsName)
}

// DefaultDeadPath 返回死亡标记文件路径。
func DefaultDeadPath() string {
	if v := os.Getenv("BRIDGE_EXECUTOR_DEAD"); v != "" {
		return v
	}
	return filepath.Join(StateDir(), DeadName)
}

// DeadView 是死亡标记文件的只读视图，按 (mtime,size) 缓存解析结果：
// 准入是热路径（每次派发、每个会话），不能每次都读盘解析。
type DeadView struct {
	path string

	mu      sync.Mutex
	modTime time.Time
	size    int64
	marks   map[string]Mark
	// loaded 表示至少成功读过一次（文件不存在也算：空集合）。
	loaded bool
}

// LoadDeadView 打开一个死亡标记视图（不读盘，首次查询时才读）。
func LoadDeadView(path string) *DeadView { return &DeadView{path: path} }

var views sync.Map // path -> *DeadView

// DeadViewFor 返回进程内共享的视图（同一路径只解析一份）。
func DeadViewFor(path string) *DeadView {
	if v, ok := views.Load(path); ok {
		return v.(*DeadView)
	}
	v, _ := views.LoadOrStore(path, LoadDeadView(path))
	return v.(*DeadView)
}

// Reload 强制下一次查询重新读盘（测试与“刚写完就想看见”的调用方用）。
func (v *DeadView) Reload() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.loaded = false
	v.modTime = time.Time{}
	v.size = -1
	v.mu.Unlock()
}

// Marks 返回当前全部标记（文件缺失/损坏时为空）。
func (v *DeadView) Marks() map[string]Mark {
	if v == nil || v.path == "" {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.refreshLocked()
	out := make(map[string]Mark, len(v.marks))
	for k, m := range v.marks {
		out[k] = m
	}
	return out
}

// Mark 返回某个执行端的死亡标记；超过 StaleAfter 的标记视为不存在
// （兜底复核：让消费者退回实时探活，而不是被一次误杀永久停绑）。
func (v *DeadView) Mark(name string, now time.Time) (Mark, bool) {
	if v == nil || v.path == "" || name == "" {
		return Mark{}, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.refreshLocked()
	m, ok := v.marks[name]
	if !ok {
		return Mark{}, false
	}
	if t := m.Time(); !t.IsZero() && now.Sub(t) > StaleAfter {
		return m, false
	}
	return m, true
}

// refreshLocked 在 (mtime,size) 变化时重新读盘。调用方须持有 v.mu。
func (v *DeadView) refreshLocked() {
	st, err := os.Stat(v.path)
	if err != nil {
		// 文件不存在/不可读：按空集合处理（调度器不能因为一个只读状态文件
		// 坏掉就让所有会话起不来）。不保留上一次的成功快照：relay 用原子
		// 替换写该文件，瞬时读不到时按“没有死亡标记”判是保守方向
		// （宁可试一次，也不永久停绑）。
		v.marks = nil
		v.loaded = true
		v.modTime = time.Time{}
		v.size = -1
		return
	}
	if v.loaded && st.ModTime().Equal(v.modTime) && st.Size() == v.size {
		return
	}
	var f deadFile
	if err := readJSON(v.path, &f); err != nil {
		// 损坏：同上，按空集合处理。
		v.marks = nil
	} else {
		v.marks = f.Executors
	}
	v.loaded = true
	v.modTime = st.ModTime()
	v.size = st.Size()
}

// SortNames 返回排序后的名字（稳定输出，便于日志与测试断言）。
func SortNames(m map[string]Mark) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ValidatePath 供 CLI/relay 启动时早失败：路径不能是目录。
func ValidatePath(p string) error {
	if p == "" {
		return fmt.Errorf("路径为空")
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return fmt.Errorf("%s 是目录", p)
	}
	return nil
}
