// Package sysprobe 的内存“帧”口径：cgroup 优先、meminfo 退化并标注来源。
//
// 背景（2026-12-21 Colab 实测）：/proc/meminfo 报 used 3085MB / limit 11028MB，
// 而 jupyter-children cgroup 是 working 6.22GB / max 12.16GB。meminfo 少算
// 约 3GB，85% 线实际可能已经 95%，准入会把会话放进一个快要 OOM 的运行时。
//
// 规则：
//   - cgroup 读到了且设了 memory.high/max：total=硬限、used=working
//     （anon+kernel）、avail=硬限-working。这是实测硬限，不是估算。
//   - cgroup 读到了但没设上限：没有硬限可用，总量/可用退回 meminfo，
//     并在 Note 里标注（不把“无上限”当成“无限安全”）。
//   - cgroup 读不到：退化 /proc/meminfo（Windows 用平台 API），Source 明确
//     标成 meminfo/windows，绝不冒充 cgroup；数字缺失时保持 UNKNOWN，调用
//     方必须保守放行而不是当成 0 / 拒绝。
package sysprobe

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// 内存帧来源码。读侧用它区分“实测 cgroup”“退化 meminfo”“平台 API”和未知。
const (
	MemSourceCgroup  = "cgroup"
	MemSourceMeminfo = "meminfo"
	MemSourceWindows = "windows"
	MemSourceUnknown = "unknown"
)

// 磁盘帧来源码。Kaggle 的 /work 是宿主机 8TB 幻象，必须标 UNKNOWN 而不是
// 当成真实余量参与硬过滤。
const (
	DiskSourceStatfs  = "statfs"
	DiskSourceUnknown = "unknown"
)

// MemoryFrameInputs 让解析逻辑可注入（测试用假 /proc 与假 cgroup 树）。
// 生产调用留空即可。
type MemoryFrameInputs struct {
	ProcRoot       string
	CgroupRoot     string
	ColabCgroupDir string
	RuntimeKind    string
	CPU            int
}

// MemoryFrame 是一次内存采样。数字字段只在 Source 可信时有意义；
// CgroupKnown=false 时 CgroupPath 只用于排障展示。
type MemoryFrame struct {
	TotalMB int64
	AvailMB int64
	UsedMB  int64
	// Source 是 MemSource* 之一；SourceDetail 是更细的来源串
	// （如 cgroup:jupyter-children、meminfo:/proc/meminfo）。
	Source       string
	SourceDetail string
	CgroupPath   string
	CgroupKnown  bool
	// Note 是非致命的说明：配置路径不存在、cgroup 无上限、退化了等。
	Note string

	Load1      float64
	CPU        int
	LoadPerCPU float64

	PressureMemSome10 float64
	PressureMemFull10 float64
	PressureMemOK     bool
	PressureCPUSome10 float64
	PressureCPUFull10 float64
	PressureCPUOK     bool

	BootID string
}

// defaultColabCgroupDir 是 Colab 上 jupyter-children 的 cgroup 挂载点。
// 只作为探测顺序的第一站；不存在就继续走 /proc/self/cgroup + mountinfo。
const defaultColabCgroupDir = "/var/colab/cgroup/jupyter-children"

// ReadMemoryFrame 采集内存帧。路径探测顺序：
//  1. 显式 Colab 挂载点（仅 Colab 运行时，存在才用）；
//  2. /proc/self/cgroup + /proc/self/mountinfo 动态解析（容器/Colab 通用）；
//  3. cgroup 根 + 进程路径（极简环境）；
//  4. 都失败 → 退化 meminfo（带 Note）或 UNKNOWN。
func ReadMemoryFrame(in MemoryFrameInputs) MemoryFrame {
	proc := in.ProcRoot
	if proc == "" {
		proc = "/proc"
	}
	cgRoot := in.CgroupRoot
	if cgRoot == "" {
		cgRoot = CgroupRoot()
	}
	colabDir := in.ColabCgroupDir
	if colabDir == "" {
		colabDir = defaultColabCgroupDir
	}
	f := MemoryFrame{Source: MemSourceUnknown, CPU: in.CPU}
	if f.CPU <= 0 {
		f.CPU = runtime.NumCPU()
	}

	if raw, err := os.ReadFile(filepath.Join(proc, "loadavg")); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 {
			if v, err := strconv.ParseFloat(fields[0], 64); err == nil && v >= 0 {
				f.Load1 = v
			}
		}
	}
	if f.CPU > 0 {
		f.LoadPerCPU = f.Load1 / float64(f.CPU)
	}
	f.BootID = readBootID(proc)
	f.PressureCPUSome10, f.PressureCPUFull10, f.PressureCPUOK = readPressureFile(filepath.Join(proc, "pressure", "cpu"))

	cg, detail := probeFrameCgroup(proc, cgRoot, colabDir, in.RuntimeKind)
	f.CgroupKnown = cg.Readable()
	f.CgroupPath = cg.Path
	if cg.Readable() {
		f.PressureMemSome10, f.PressureMemFull10, f.PressureMemOK = cg.PressureSome10, cg.PressureFull10, cg.PressureOK
	} else {
		f.PressureMemSome10, f.PressureMemFull10, f.PressureMemOK = readPressureFile(filepath.Join(proc, "pressure", "memory"))
	}
	if cg.Note != "" {
		f.Note = cg.Note
	}

	memTotal := memInfoMB(filepath.Join(proc, "meminfo"), "MemTotal:")
	memAvail := memInfoMB(filepath.Join(proc, "meminfo"), "MemAvailable:")
	switch {
	case cg.Readable():
		limit := cg.HighMB
		if limit <= 0 {
			limit = cg.MaxMB
		}
		switch {
		case limit > 0:
			f.TotalMB = limit
			f.UsedMB = cg.WorkingMB
			f.AvailMB = limit - cg.WorkingMB
			if f.AvailMB < 0 {
				f.AvailMB = 0
			}
			f.Source = MemSourceCgroup
			f.SourceDetail = detail
		case memTotal > 0:
			// cgroup 可读但没有 hard limit：没有实测硬限可用，退回 meminfo
			// 总量/可用，并明确标注（cgroup 仍提供 PSI/OOM/working）。
			f.TotalMB, f.AvailMB = memTotal, memAvail
			f.UsedMB = memTotal - memAvail
			f.Source = MemSourceMeminfo
			f.SourceDetail = "meminfo:" + filepath.Join(proc, "meminfo")
			f.Note = joinNote(f.Note, "cgroup 可读但未设置 memory.high/max；总量/可用退回 /proc/meminfo")
		default:
			f.Note = joinNote(f.Note, "cgroup 无硬限且 meminfo 不可读；内存量 UNKNOWN")
		}
	default:
		if memTotal > 0 {
			f.TotalMB, f.AvailMB = memTotal, memAvail
			f.UsedMB = memTotal - memAvail
			f.Source = MemSourceMeminfo
			f.SourceDetail = "meminfo:" + filepath.Join(proc, "meminfo")
			f.Note = joinNote(f.Note, "cgroup 不可读（"+cg.Unknown+"）；已退化 /proc/meminfo")
			break
		}
		if total, avail, ok := platformMemMB(); ok {
			f.TotalMB, f.AvailMB = total, avail
			f.UsedMB = total - avail
			f.Source = MemSourceWindows
			f.SourceDetail = "platform"
			f.Note = joinNote(f.Note, "cgroup 不可读；使用平台内存 API")
			break
		}
		f.Note = joinNote(f.Note, "cgroup 与 meminfo 都不可读；内存量 UNKNOWN（不是 0）")
	}
	return f
}

// probeFrameCgroup 按顺序探测 cgroup，返回第一个可读的采样。
func probeFrameCgroup(proc, cgRoot, colabDir, runtimeKind string) (CgroupStats, string) {
	if strings.EqualFold(strings.TrimSpace(runtimeKind), "colab") &&
		colabDir != "" && isDir(colabDir) {
		st := readCgroupDir(colabDir, "jupyter-children", "")
		if st.Readable() {
			return st, "cgroup:jupyter-children"
		}
	}
	st := readCgroupAt(cgRoot, "", filepath.Join(proc, "self/cgroup"), filepath.Join(proc, "self/mountinfo"))
	if st.Readable() {
		return st, "cgroup:self:" + st.Path
	}
	return st, ""
}

func readPressureFile(p string) (some, full float64, ok bool) {
	if _, err := os.Stat(p); err != nil {
		return 0, 0, false
	}
	some, full = readPressure(p)
	return some, full, true
}

func readBootID(proc string) string {
	raw, err := os.ReadFile(filepath.Join(proc, "sys/kernel/random/boot_id"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func joinNote(a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "；" + b
	}
}

// DiskGate 是会话 HOME 磁盘硬门的唯一判定：只有明确读到容量且真的低于
// 硬阈值才拒绝。UNKNOWN（Kaggle 宿主机幻象、探测失败）保守放行，绝不把
// 未知当成 0 或拒绝。
func DiskGate(homeTotalMB, homeFreeMB int64, source string, hardMB int64) (allow bool, reason string) {
	switch {
	case source == DiskSourceUnknown:
		return true, "unknown"
	case homeTotalMB <= 0:
		return true, "no-profile"
	case hardMB > 0 && homeFreeMB < hardMB:
		return false, "low"
	default:
		return true, "ok"
	}
}
