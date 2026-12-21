package metrics

import (
	"math"
	"runtime"
	rmetrics "runtime/metrics"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

// MemoryStats 是 /metrics 里的进程内存视图。
//
// 数值口径：
//   - rss_mb 是当前进程 /proc/self/statm 的常驻内存（MiB）；读不到为 -1；
//   - heap_* / sys_* / stack_* 是 Go runtime 的字节数；
//   - gomemlimit_bytes 为 0 表示未设置 GOMEMLIMIT（runtime 的“off”是 MaxInt64，
//     这里归一成 0，避免把哨兵值直接吐给监控）；
//   - gogc_percent 为 -1 表示 GOGC=off；
//   - cgroup_* 是当前进程所属 cgroup v2 的只读水位；cgroup_readable=false
//     时这些数字无意义（不要当成 0 使用）。不输出 cgroup 路径，避免把
//     主机/容器布局带进免签端点。
type MemoryStats struct {
	RSSMB            int64   `json:"rss_mb"`
	HeapAllocBytes   uint64  `json:"heap_alloc_bytes"`
	HeapSysBytes     uint64  `json:"heap_sys_bytes"`
	HeapInuseBytes   uint64  `json:"heap_inuse_bytes"`
	StackInuseBytes  uint64  `json:"stack_inuse_bytes"`
	SysBytes         uint64  `json:"sys_bytes"`
	NextGCBytes      uint64  `json:"next_gc_bytes"`
	NumGC            uint32  `json:"num_gc"`
	GOMEMLIMITBytes  int64   `json:"gomemlimit_bytes"`
	GOGCPercent      int64   `json:"gogc_percent"`
	CgroupReadable   bool    `json:"cgroup_readable"`
	CgroupCurrentMB  int64   `json:"cgroup_current_mb"`
	CgroupWorkingMB  int64   `json:"cgroup_working_mb"`
	CgroupHighMB     int64   `json:"cgroup_high_mb"`
	CgroupMaxMB      int64   `json:"cgroup_max_mb"`
	CgroupHighEvents uint64  `json:"cgroup_high_events"`
	CgroupMaxEvents  uint64  `json:"cgroup_max_events"`
	CgroupOOMKills   uint64  `json:"cgroup_oom_kills"`
	PressureSome10   float64 `json:"pressure_some10"`
	PressureFull10   float64 `json:"pressure_full10"`
}

// 可注入点：单测用假 cgroup/RSS 验证字段映射，不影响生产路径。
var (
	readCgroup  = func() sysprobe.CgroupStats { return sysprobe.ReadCgroup("") }
	readSelfRSS = sysprobe.SelfRSSMB
)

// MemorySnapshot 采样当前进程的 Go runtime 与 cgroup 内存指标。
// 每次调用都实时读取，适合 /metrics 这种低频抓取；不参与业务热路径。
func MemorySnapshot() MemoryStats {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	limit, gogc := runtimeGCSettings()
	snap := MemoryStats{
		RSSMB:           readSelfRSS(),
		HeapAllocBytes:  ms.HeapAlloc,
		HeapSysBytes:    ms.HeapSys,
		HeapInuseBytes:  ms.HeapInuse,
		StackInuseBytes: ms.StackInuse,
		SysBytes:        ms.Sys,
		NextGCBytes:     ms.NextGC,
		NumGC:           ms.NumGC,
		GOMEMLIMITBytes: limit,
		GOGCPercent:     gogc,
	}
	cg := readCgroup()
	if cg.Readable() {
		snap.CgroupReadable = true
		snap.CgroupCurrentMB = cg.CurrentMB
		snap.CgroupWorkingMB = cg.WorkingMB
		snap.CgroupHighMB = cg.HighMB
		snap.CgroupMaxMB = cg.MaxMB
		snap.CgroupHighEvents = cg.HighEvents
		snap.CgroupMaxEvents = cg.MaxEvents
		snap.CgroupOOMKills = cg.OOMKills
		snap.PressureSome10 = cg.PressureSome10
		snap.PressureFull10 = cg.PressureFull10
	}
	return snap
}

// runtimeGCSettings 读取 runtime 当前的 GOMEMLIMIT/GOGC。
// 用 runtime/metrics 而不是解析环境变量：memtune.Apply 可能改写运行期设置，
// 这里要反映进程实际生效值。
func runtimeGCSettings() (limit int64, gogc int64) {
	samples := []rmetrics.Sample{
		{Name: "/gc/gomemlimit:bytes"},
		{Name: "/gc/gogc:percent"},
	}
	rmetrics.Read(samples)
	if samples[0].Value.Kind() == rmetrics.KindUint64 {
		v := samples[0].Value.Uint64()
		if v != math.MaxInt64 {
			if v > math.MaxInt64 {
				limit = math.MaxInt64
			} else {
				limit = int64(v)
			}
		}
	}
	gogc = 100
	if samples[1].Value.Kind() == rmetrics.KindUint64 {
		v := samples[1].Value.Uint64()
		if v > math.MaxInt64 {
			gogc = -1 // GOGC=off
		} else {
			gogc = int64(v)
		}
	}
	return limit, gogc
}
