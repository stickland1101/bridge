package dash

// 事件化推送（阶段 4）：/api/state 只在状态变更时推全量，其余轮次推增量。
//
// 改动前的行为：页面每 5s 拉一次 /api/state，服务端每次都返回一整份快照
// （所有卡片的趋势数组、进程表、租约列表、任务历史……）。后端状态没变时
// 这份全量是纯浪费——真正变的只有内存/负载/会话数这类曲线数字。
//
// 现在的行为：
//
//   - 每次 Refresh 用 stateSignature 给“结构性状态”（后端 ok/note/err、
//     租约、relay 组、任务历史、档位等）算一个指纹，指纹变化才推进
//     Snapshot.Rev；
//   - 页面带着上一轮的 rev 来拉 /api/state，rev 相同 → 返回增量
//     （unchanged:true + 曲线指标 + queue/providers/sched 水位），
//     客户端把增量合进上一份快照再重绘；
//   - rev 不同或客户端没带 rev（首屏）→ 返回全量快照。
//
// “状态无变化”的判定口径写在 stateSignature 里：只把结构性字段算进指纹，
// 曲线数字（latency/active/sessions/sys/procs/history）一律不算——它们走
// 增量，不触发全量。
//
// 计数口径：/api/dash/probe-stats 的 state_pushes 字段给出全量/增量次数与
// 字节数，用于复验“全量推送次数下降”与“延迟不劣化”（增量仍然每 5s 一轮，
// 所以曲线刷新粒度不变）。

import (
	"encoding/json"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/proto"
)

// stateSignatureVersion 是指纹算法版本；改口径时一起改，避免新旧进程
// 混跑时把不同口径的 rev 当成同一个。
const stateSignatureVersion = 3

// backendMetric 是增量推送里的单个后端曲线指标（不含趋势数组）。
//
// 只放“每轮都可能变、但不代表后端状态”的字段：曲线数字、画像年龄、
// 会话数、租约剩余时间。状态字段（ok/online/note/err/state）虽然也带在
// 这里方便客户端对齐，但它们的任何变化都会先让指纹变、走一次全量。
type backendMetric struct {
	Name         string `json:"name"`
	OK           bool   `json:"ok"`
	Online       bool   `json:"online"`
	LatencyMS    int64  `json:"latency_ms"`
	Active       int64  `json:"active"`
	Sessions     int64  `json:"sessions"`
	MaxJobs      int    `json:"max_jobs"`
	MaxSessions  int    `json:"max_sessions"`
	SessionIdleS int    `json:"session_idle_s"`
	Note         string `json:"note"`
	Err          string `json:"err"`
	State        string `json:"state,omitempty"`
	StateText    string `json:"state_text,omitempty"`
	ProbeErr     string `json:"probe_err,omitempty"`
	ProfileAgeS  int64  `json:"profile_age_s,omitempty"`
	ProbeOK      bool   `json:"probe_ok,omitempty"`
	FreeSessions int    `json:"free_sessions,omitempty"`
	Serviceable  bool   `json:"serviceable,omitempty"`
	LastSeenAt   int64  `json:"last_seen_at"`
	Updated      int64  `json:"updated"`
	OfflineForS  int64  `json:"offline_for_s,omitempty"`
	// —— sysinfo 口径（传统卡片）——
	SysOK      bool    `json:"sys_ok"`
	MemUsedP   float64 `json:"mem_used_pct"`
	SwapUsedM  int64   `json:"swap_used_mb"`
	SysLoad1   float64 `json:"sys_load1"`
	SysLoad5   float64 `json:"sys_load5"`
	SysCPU     int     `json:"sys_cpu"`
	DiskUsedP  float64 `json:"disk_used_pct"`
	HomeFreeM  int64   `json:"home_free_mb"`
	SysProcs   int     `json:"sys_procs"`
	ProcsTotal int     `json:"procs_total"`
	// —— 动态卡片直接字段（colab/server 卡不走 sysinfo）——
	Load1      float64 `json:"load1"`
	CPU        int     `json:"cpu"`
	MemTotalMB int64   `json:"mem_total_mb"`
	MemAvailMB int64   `json:"mem_avail_mb"`
	MemPct     float64 `json:"mem_pct"`
	RemainingS int64   `json:"remaining_s"`
	ProbeTS    int64   `json:"probe_ts"`
	// Fresh 表示这一轮真采了样本（趋势数组要追加一个点）。
	Fresh bool `json:"fresh"`
}

// schedLive 是调度视图里每轮都在变的水位数。
type schedLive struct {
	WorkingMB      int64   `json:"working_mb"`
	HeadroomMB     int64   `json:"headroom_mb"`
	MemAvailMB     int64   `json:"mem_avail_mb"`
	PressureFull10 float64 `json:"pressure_full10"`
	LocalCLI       int     `json:"local_cli"`
	LocalAdapters  int     `json:"local_adapters"`
	AdaptersStatus string  `json:"adapters_status,omitempty"`
	AdaptersErr    string  `json:"adapters_err,omitempty"`
}

// relayLive 是 relay 视图里每轮都在变的更新时间/过期标记。
type relayLive struct {
	Updated      int64            `json:"updated"`
	Stale        bool             `json:"stale"`
	GroupUpdated map[string]int64 `json:"group_updated,omitempty"`
}

// stateHeartbeat 是“状态未变更”的增量响应。
type stateHeartbeat struct {
	Rev       int64            `json:"rev"`
	TS        int64            `json:"ts"`
	Unchanged bool             `json:"unchanged"`
	Me        Viewer           `json:"me,omitempty"`
	Backends  []backendMetric  `json:"backends"`
	Queue     *QueueState      `json:"queue,omitempty"`
	Providers []ProviderStatus `json:"providers,omitempty"`
	SchedLive *schedLive       `json:"sched_live,omitempty"`
	RelayLive *relayLive       `json:"relay_live,omitempty"`
	Probe     *ProbeStats      `json:"probe,omitempty"`
	// Overview 是概览聚合（会话/任务槽按池拆分），每轮随曲线指标增量下发，
	// 不进 stateSignature，避免会话数波动触发全量推送。
	Overview           *OverviewSummary       `json:"overview"`
	DataSources        []DataSourceEnvelope   `json:"data_sources"`
	SessionRegistry    *SessionRegistry       `json:"session_registry"`
	SessionTranscripts *SessionTranscripts    `json:"session_transcripts"`
	SessionReconcile   *SessionReconciliation `json:"session_reconcile"`
	CodegConnections   *CodegConnections      `json:"codeg_connections"`
}

// StatePushStats 是事件化推送的计数（合进 /api/dash/probe-stats）。
type StatePushStats struct {
	FullPushes      int64 `json:"full_pushes"`
	Heartbeats      int64 `json:"heartbeats"`
	FullBytes       int64 `json:"full_bytes"`
	HeartbeatBytes  int64 `json:"heartbeat_bytes"`
	LastRev         int64 `json:"last_rev"`
	SignatureSample int64 `json:"signature_sample"`
}

// stateResponse 决定这次 /api/state 返回全量还是增量。
//
// clientRev 是客户端手里那份快照的 rev；为 0（首屏/强制刷新）或与服务端
// 当前 rev 不同 → 全量。force=true（?full=1）用于排障与回测时强制拿全量。
func (c *Collector) stateResponse(clientRev int64, force bool, me Viewer) (any, bool) {
	snap := c.Snapshot()
	if force || clientRev <= 0 || clientRev != snap.Rev {
		snap.Me = me
		return snap, true
	}
	hb := stateHeartbeat{
		Rev:                snap.Rev,
		TS:                 time.Now().Unix(),
		Unchanged:          true,
		Me:                 me,
		Backends:           metricsOf(snap),
		Queue:              &snap.Queue,
		Providers:          snap.Providers,
		Overview:           snap.Overview,
		DataSources:        snap.DataSources,
		SessionRegistry:    snap.SessionRegistry,
		SessionTranscripts: snap.SessionTranscripts,
		SessionReconcile:   snap.SessionReconcile,
		CodegConnections:   snap.CodegConnections,
	}
	if snap.Sched != nil {
		hb.SchedLive = &schedLive{
			WorkingMB:      snap.Sched.WorkingMB,
			HeadroomMB:     snap.Sched.HeadroomMB,
			MemAvailMB:     snap.Sched.MemAvailMB,
			PressureFull10: snap.Sched.PressureFull10,
			LocalCLI:       snap.Sched.LocalCLI,
			LocalAdapters:  snap.Sched.LocalAdapters,
			AdaptersStatus: snap.Sched.AdaptersStatus,
			AdaptersErr:    snap.Sched.AdaptersErr,
		}
	}
	if snap.Relay != nil {
		hb.RelayLive = &relayLive{Updated: snap.Relay.Updated, Stale: snap.Relay.Stale,
			GroupUpdated: make(map[string]int64, len(snap.Relay.Groups))}
		for _, g := range snap.Relay.Groups {
			hb.RelayLive.GroupUpdated[g.ID] = g.Updated
		}
	}
	if st := c.ProbeStats(); st.Enabled {
		hb.Probe = &st
	}
	return hb, false
}

// stateRevParam 读 ?rev=；非法值当 0（要全量）。
func stateRevParam(r *http.Request) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("rev")), 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// metricsOf 抽出增量里的曲线指标。
func metricsOf(s Snapshot) []backendMetric {
	out := make([]backendMetric, 0, len(s.Backends))
	for i := range s.Backends {
		b := &s.Backends[i]
		out = append(out, backendMetric{
			Name:         b.Name,
			OK:           b.OK,
			Online:       b.Online,
			LatencyMS:    b.LatencyMS,
			Active:       b.Active,
			Sessions:     b.Sessions,
			MaxJobs:      b.MaxJobs,
			MaxSessions:  b.MaxSessions,
			SessionIdleS: b.SessionIdleS,
			Note:         b.Note,
			Err:          b.Err,
			State:        b.State,
			StateText:    b.StateText,
			ProbeErr:     b.ProbeErr,
			ProfileAgeS:  b.ProfileAgeS,
			ProbeOK:      b.ProbeOK,
			FreeSessions: b.FreeSessions,
			Serviceable:  b.Serviceable,
			LastSeenAt:   b.LastSeenAt,
			Updated:      b.Updated,
			OfflineForS:  b.OfflineForS,
			SysOK:        b.Sys.OK,
			MemUsedP:     b.Sys.MemUsedP,
			SwapUsedM:    b.Sys.SwapUsedM,
			SysLoad1:     b.Sys.Load1,
			SysLoad5:     b.Sys.Load5,
			SysCPU:       b.Sys.CPU,
			DiskUsedP:    b.Sys.DiskUsedP,
			HomeFreeM:    b.Sys.HomeFree,
			SysProcs:     b.Sys.Procs,
			ProcsTotal:   b.ProcsTotal,
			Load1:        b.Load1,
			CPU:          b.CPU,
			MemTotalMB:   b.MemTotalMB,
			MemAvailMB:   b.MemAvailMB,
			MemPct:       b.MemPct,
			RemainingS:   b.RemainingS,
			ProbeTS:      b.ProbeTS,
			Fresh:        b.Fresh,
		})
	}
	return out
}

// noteStateSignature 给一份快照算指纹，指纹变了才推进 rev。
// 返回是否发生了变化。
func (c *Collector) noteStateSignature(s Snapshot) (int64, bool) {
	sig := stateSignature(s)
	c.eventMu.Lock()
	defer c.eventMu.Unlock()
	if c.sigValid && c.sig == sig {
		return c.rev, false
	}
	c.sig, c.sigValid = sig, true
	c.rev++
	return c.rev, true
}

// stateSignature 只把“结构性状态”算进指纹。
//
// 明确不计入（走增量、不触发全量）：
//   - 后端曲线：LatencyMS/Active/Sessions/Sys/History/Procs/ProcsTotal/
//     ProbeTS/Fresh；
//   - queue 整体（elapsed_s 每秒都在变）、providers 整体、sched 水位、
//     relay 的 Updated/Stale、group Updated、卡片 Updated/LastSeenAt；
//   - Sessions/Failures/EventsErr（页面本来就通过 /api/sessions、
//     /api/failures 单独拉）；
//   - TS/Rev/Me。
func stateSignature(s Snapshot) uint64 {
	cp := s
	cp.TS, cp.Rev = 0, 0
	cp.Me = Viewer{}
	cp.Sessions, cp.Failures, cp.EventsErr = nil, nil, ""
	cp.Overview, cp.SessionRegistry, cp.DataSources = nil, nil, nil
	cp.SessionTranscripts, cp.SessionReconcile, cp.CodegConnections = nil, nil, nil
	cp.Queue = QueueState{}
	cp.Providers = nil
	cp.Backends = append([]Backend(nil), s.Backends...)
	for i := range cp.Backends {
		b := &cp.Backends[i]
		// 曲线指标：走增量，不进指纹。
		b.LatencyMS, b.Active, b.Sessions = 0, 0, 0
		b.MaxSessions, b.SessionIdleS = 0, 0
		b.Sys = proto.SysInfo{}
		b.History, b.Procs = nil, nil
		b.ProcsTotal = 0
		b.ProbeTS, b.Fresh = 0, false
		b.Load1, b.CPU, b.MemTotalMB, b.MemAvailMB, b.MemPct = 0, 0, 0, 0, 0
		b.RemainingS, b.OfflineForS, b.ProfileAgeS = 0, 0, 0
		b.Updated, b.LastSeenAt = 0, 0
		b.FreeSessions, b.Serviceable = 0, false
	}
	if cp.Sched != nil {
		sd := *cp.Sched
		sd.WorkingMB, sd.HeadroomMB, sd.MemAvailMB = 0, 0, 0
		sd.PressureFull10, sd.LocalCLI, sd.LocalAdapters = 0, 0, 0
		sd.Admission = nil
		cp.Sched = &sd
	}
	if cp.Relay != nil {
		rl := *cp.Relay
		rl.Updated, rl.Stale = 0, false
		rl.Groups = append([]RelayGroup(nil), rl.Groups...)
		for i := range rl.Groups {
			rl.Groups[i].Updated = 0
		}
		cp.Relay = &rl
	}
	cp.Queue.Running, cp.Queue.Queued = nil, nil
	if cp.FirstFrame != nil {
		ff := *cp.FirstFrame
		ff.Updated = 0 // 心跳时间不进指纹，与 relay Updated 同口径
		cp.FirstFrame = &ff
	}

	raw, err := json.Marshal(cp)
	if err != nil {
		// 序列化失败时给一个必然变化的值：宁可多推一次全量，也不要
		// 因为指纹恒定而让页面一直收到“没变”。
		return uint64(time.Now().UnixNano()) | stateSignatureVersion
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte{stateSignatureVersion})
	_, _ = h.Write(raw)
	return h.Sum64()
}

// countFullPush / countHeartbeat 记事件化推送计数与字节数。
func (c *Collector) countFullPush(n int) {
	atomic.AddInt64(&c.fullPushes, 1)
	atomic.AddInt64(&c.fullBytes, int64(n))
}

func (c *Collector) countHeartbeat(n int) {
	atomic.AddInt64(&c.heartbeats, 1)
	atomic.AddInt64(&c.heartbeatBytes, int64(n))
}

// StatePushStats 返回推送计数。
func (c *Collector) StatePushStats() StatePushStats {
	c.eventMu.Lock()
	rev := c.rev
	c.eventMu.Unlock()
	return StatePushStats{
		FullPushes:     atomic.LoadInt64(&c.fullPushes),
		Heartbeats:     atomic.LoadInt64(&c.heartbeats),
		FullBytes:      atomic.LoadInt64(&c.fullBytes),
		HeartbeatBytes: atomic.LoadInt64(&c.heartbeatBytes),
		LastRev:        rev,
	}
}
