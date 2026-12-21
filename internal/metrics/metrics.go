// Package metrics 提供 bridge 的进程内计数器（零外部依赖，不引入 prometheus）。
//
// 刻意不用 prometheus 客户端：执行端是单二进制、反向隧道部署，多一个
// 依赖就多一次供应链与版本漂移；/metrics 输出 JSON，控制面/dash 直接
// 消费，与 /v1/health 的 JSON 风格一致。以后若要接 Prometheus，
// 在 internal/server 的 handleMetrics 里把 Snapshot 转成 exposition
// 格式即可，计数点不用动。
//
// 线程安全：全部计数器是 atomic.Int64，埋点处只做一次原子加减，
// 不拿锁、不分配、不改业务逻辑。计数只增不减（除 sessions_current
// 随会话启停增减）；进程重启即清零，趋势由外部采集方维护。
package metrics

import "sync/atomic"

// 原因分桶：回收动作按 reaper 的判定原因计数，与 internal/sched/reap.go
// 的 reason 字符串对应（queued / zombie / remote-idle）。
const (
	ReasonQueued     = "queued"      // 本地：adapter 活着、agent 进程没了
	ReasonZombie     = "zombie"      // adapter 已死、codeg 线程残留
	ReasonRemoteIdle = "remote-idle" // 远端：adapter IO 静默满阈值
)

// Snapshot 是 /metrics 的 JSON 输出体。
type Snapshot struct {
	SessionsCurrent   int64 `json:"sessions_current"`
	SessionsTotal     int64 `json:"sessions_total"`
	ReapsQueued       int64 `json:"reaps_queued"`
	ReapsZombie       int64 `json:"reaps_zombie"`
	ReapsRemoteIdle   int64 `json:"reaps_remote_idle"`
	RelayHealthChecks int64 `json:"relay_health_checks"`
	OrphansScanned    int64 `json:"orphans_scanned"`
	OrphansKilled     int64 `json:"orphans_killed"`
	OrphansSkipped    int64 `json:"orphans_skipped"`
	DestroysTotal     int64 `json:"destroys_total"`
	DestroysKilled    int64 `json:"destroys_killed"`
	DestroysSkipped   int64 `json:"destroys_skipped"`
}

// Registry 是一组原子计数器。New 供测试隔离；生产用包级 Default。
type Registry struct {
	sessionsCurrent   atomic.Int64
	sessionsTotal     atomic.Int64
	reapsQueued       atomic.Int64
	reapsZombie       atomic.Int64
	reapsRemoteIdle   atomic.Int64
	relayHealthChecks atomic.Int64
	orphansScanned    atomic.Int64
	orphansKilled     atomic.Int64
	orphansSkipped    atomic.Int64
	destroysTotal     atomic.Int64
	destroysKilled    atomic.Int64
	destroysSkipped   atomic.Int64
}

// New 返回空计数器组。
func New() *Registry { return &Registry{} }

// Default 是进程内唯一的计数器组，埋点函数都写它。
var Default = New()

// SessionStarted 会话成功建好时记一次（累计 +1，当前 +1）。
func (r *Registry) SessionStarted() {
	r.sessionsCurrent.Add(1)
	r.sessionsTotal.Add(1)
}

// SessionEnded 会话从管理器摘除时记一次（当前 -1）。只在
// session.run() 的终点调用一次，与 SessionStarted 严格配对。
func (r *Registry) SessionEnded() { r.sessionsCurrent.Add(-1) }

// Reap 按原因记一次真实断开（dry-run 不记；断开失败不记）。
func (r *Registry) Reap(reason string) {
	switch reason {
	case ReasonQueued:
		r.reapsQueued.Add(1)
	case ReasonZombie:
		r.reapsZombie.Add(1)
	case ReasonRemoteIdle:
		r.reapsRemoteIdle.Add(1)
	}
}

// RelayHealthCheck 记一次 /v1/health 访问——relay 的健康探活就是调它，
// 所以这个数同时是“relay 探活次数”。
func (r *Registry) RelayHealthCheck() { r.relayHealthChecks.Add(1) }

// OrphanScanned 记一次孤儿扫描 tick 里检查到的候选残留进程数。
func (r *Registry) OrphanScanned(n int) { r.orphansScanned.Add(int64(n)) }

// OrphanKilled 记一次孤儿扫描 tick 里实际发信号杀掉的进程数
// （发信号即记，不等异步 SIGKILL 落地；dry-run 不记）。
func (r *Registry) OrphanKilled(n int) { r.orphansKilled.Add(int64(n)) }

// OrphanSkipped 记一次孤儿扫描 tick 里被 allowlist 或 dry-run 跳过的进程数。
func (r *Registry) OrphanSkipped(n int) { r.orphansSkipped.Add(int64(n)) }

// DestroyTotal 记一次 destroy() 走完 A 级同步销毁（dry-run 也记；
// 8787 预检中止也记——中止本身就是一次需要被看见的销毁事件）。
func (r *Registry) DestroyTotal() { r.destroysTotal.Add(1) }

// DestroyKilled 记 destroy 内同步补杀实际发信号的逃逸进程数
// （发信号即记，不等异步 SIGKILL 落地；dry-run 不记）。
func (r *Registry) DestroyKilled(n int) { r.destroysKilled.Add(int64(n)) }

// DestroySkipped 记 destroy 内被 allowlist / 8787 / dry-run / 上限跳过的逃逸进程数。
func (r *Registry) DestroySkipped(n int) { r.destroysSkipped.Add(int64(n)) }

// Snapshot 快照全部计数器。
func (r *Registry) Snapshot() Snapshot {
	return Snapshot{
		SessionsCurrent:   r.sessionsCurrent.Load(),
		SessionsTotal:     r.sessionsTotal.Load(),
		ReapsQueued:       r.reapsQueued.Load(),
		ReapsZombie:       r.reapsZombie.Load(),
		ReapsRemoteIdle:   r.reapsRemoteIdle.Load(),
		RelayHealthChecks: r.relayHealthChecks.Load(),
		OrphansScanned:    r.orphansScanned.Load(),
		OrphansKilled:     r.orphansKilled.Load(),
		OrphansSkipped:    r.orphansSkipped.Load(),
		DestroysTotal:     r.destroysTotal.Load(),
		DestroysKilled:    r.destroysKilled.Load(),
		DestroysSkipped:   r.destroysSkipped.Load(),
	}
}

// 包级便捷函数（写 Default，埋点处调用）。

func SessionStarted()      { Default.SessionStarted() }
func SessionEnded()        { Default.SessionEnded() }
func Reap(reason string)   { Default.Reap(reason) }
func ReapQueued()          { Default.Reap(ReasonQueued) }
func ReapZombie()          { Default.Reap(ReasonZombie) }
func ReapRemoteIdle()      { Default.Reap(ReasonRemoteIdle) }
func RelayHealthCheck()    { Default.RelayHealthCheck() }
func OrphanScanned(n int)  { Default.OrphanScanned(n) }
func OrphanKilled(n int)   { Default.OrphanKilled(n) }
func OrphanSkipped(n int)  { Default.OrphanSkipped(n) }
func DestroyTotal()        { Default.DestroyTotal() }
func DestroyKilled(n int)  { Default.DestroyKilled(n) }
func DestroySkipped(n int) { Default.DestroySkipped(n) }
