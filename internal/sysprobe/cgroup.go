// Package sysprobe 的 cgroup v2 读取。
//
// 控制面与执行端都以 service/容器形式运行，agent 子进程继承父进程的
// cgroup。**只读 /proc/meminfo 不够**：MemoryHigh 节流、MemoryMax 触顶、
// PSI 压力都只体现在 cgroup 文件里。调度器的本地/远端准入必须以这里为准。
//
// 只读、无副作用。区分三件事，调用方不得混为一谈：
//   - 读到了、值非零：正常；
//   - 读到了、值是 0：真实的 0（例如 high/max 为 "max" 表示未设置）；
//   - 读不到（路径不存在/权限不足/文件缺失）：Unknown 非空，所有数字字段都
//     不可信，显示要写 "-"/"unknown"，准入要退回宿主内存，绝不能当成"0"。
//
// 2026-11-26 修复：此前路径不存在时静默返回全 0，`bridge sched status`
// 把不存在的 system.slice/codeg.service 显示成 current=0MB working=0MB，
// 看起来像"codeg 一点内存都没用"，本地准入也因此完全绕过了 cgroup。
package sysprobe

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// CgroupStats 是一个 cgroup v2 的内存快照。
type CgroupStats struct {
	// Path 是相对 cgroup 根的路径（如 system.slice/codeg.service）；根 cgroup
	// 为空串。Unknown 非空时这个值只用于排障展示"本来想读哪个"。
	Path string
	// Note 是非致命的解析说明，例如"配置的 cgroup 不存在，已按进程自动解析"。
	// 与 Unknown 不同：Note 非空时数据仍然有效。
	Note           string
	Unknown        string  // 非空表示读不到，值是原因；此时所有数字字段都无意义
	CurrentMB      int64   // memory.current
	WorkingMB      int64   // anon + kernel：真实工作集，不含可回收 page cache
	HighMB         int64   // memory.high；0 表示未设置（infinity）
	MaxMB          int64   // memory.max；0 表示未设置（infinity）
	HighEvents     uint64  // memory.events high：累计被节流次数
	MaxEvents      uint64  // memory.events max：累计触顶次数
	OOMKills       uint64  // memory.events oom_kill
	PressureFull10 float64 // memory.pressure full avg10（百分比）
	PressureSome10 float64 // memory.pressure some avg10
	// PressureOK 区分“PSI 真的是 0”与“没有 memory.pressure 文件”。
	PressureOK bool
}

// Readable 报告这次采样是否真的读到了 cgroup。
func (c CgroupStats) Readable() bool { return c.Unknown == "" }

var (
	cgRootOnce sync.Once
	cgRoot     = "/sys/fs/cgroup"
)

// CgroupRoot 返回 cgroup v2 挂载点。
func CgroupRoot() string {
	cgRootOnce.Do(func() {
		if v := os.Getenv("BRIDGE_CGROUP_ROOT"); v != "" {
			cgRoot = v
			return
		}
		if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err == nil {
			cgRoot = "/sys/fs/cgroup"
			return
		}
		// cgroup v1 或非 Linux：保留默认路径，读取失败会显式返回 Unknown。
	})
	return cgRoot
}

// SelfCgroupPath 读取当前进程所属的 cgroup v2 路径（相对 cgroup 根）。
// 例如 0::/system.slice/codeg.service -> system.slice/codeg.service。
// 根 cgroup（0::/）返回空串；读不到也返回空串——调用方要区分"根"和
// "读不到"时必须看 ReadCgroup 的 Unknown。
func SelfCgroupPath() string {
	return selfCgroupPath("/proc/self/cgroup")
}

func selfCgroupPath(procFile string) string {
	raw, err := os.ReadFile(procFile)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		// cgroup v2 统一层级固定是 0::<path>。
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		p := strings.TrimSpace(strings.TrimPrefix(line, "0::"))
		return strings.TrimPrefix(p, "/")
	}
	return ""
}

// ReadCgroup 读取指定 cgroup。path 为空时自动解析当前进程所属的 cgroup。
//
// 解析顺序见 resolveCgroupDir：显式路径存在就用它，否则按
// /proc/self/cgroup + /proc/self/mountinfo 动态定位——不把随容器重启就变的
// scope id 写死进配置。读不到时返回 Unknown 非空的快照，不假装是 0。
func ReadCgroup(path string) CgroupStats {
	return ReadCgroupAt(CgroupRoot(), path)
}

// ReadCgroupAt 是 ReadCgroup 的可注入版本（测试用假 cgroup 树）。
// 进程 cgroup 与 mountinfo 仍取真实 /proc；测试需要假 /proc 时用
// readCgroupAt。
func ReadCgroupAt(root, want string) CgroupStats {
	return readCgroupAt(root, want, "/proc/self/cgroup", "/proc/self/mountinfo")
}

// readCgroupAt 把 /proc 的两份输入也参数化，纯函数式便于测试。
func readCgroupAt(root, want, procCgroupFile, mountinfoFile string) CgroupStats {
	dir, rel, note, err := resolveCgroupDirAt(root, want, procCgroupFile, mountinfoFile)
	if err != nil {
		return CgroupStats{Path: rel, Note: note, Unknown: err.Error()}
	}
	return readCgroupDir(dir, rel, note)
}

// readCgroupDir 读一个已经解析好的 cgroup 目录。Colab 的已知挂载点
// （/var/colab/cgroup/jupyter-children）可以直接走这里，不必再经过
// /proc/self/cgroup 的路径映射；解析与读取因此可以分别测试。
func readCgroupDir(dir, rel, note string) CgroupStats {
	st := CgroupStats{Path: rel, Note: note}
	current, ok := readMemMBOK(filepath.Join(dir, "memory.current"))
	if !ok {
		st.Unknown = fmt.Sprintf("memory.current 读不到（%s）", filepath.Join(dir, "memory.current"))
		return st
	}
	st.CurrentMB = current
	st.HighMB = readMemMB(filepath.Join(dir, "memory.high"))
	st.MaxMB = readMemMB(filepath.Join(dir, "memory.max"))
	if working, ok := readWorkingMB(filepath.Join(dir, "memory.stat")); ok {
		st.WorkingMB = working
	} else {
		// working 是准入的关键数字，读不到就整体标记为未知，别让调用方
		// 把"没读到 stat"当成"工作集 0"。
		st.Unknown = fmt.Sprintf("memory.stat 读不到（%s）", filepath.Join(dir, "memory.stat"))
		return st
	}
	high, max, oom := readMemEvents(filepath.Join(dir, "memory.events"))
	st.HighEvents, st.MaxEvents, st.OOMKills = high, max, oom
	if _, err := os.Stat(filepath.Join(dir, "memory.pressure")); err == nil {
		st.PressureSome10, st.PressureFull10 = readPressure(filepath.Join(dir, "memory.pressure"))
		st.PressureOK = true
	}
	return st
}

// resolveCgroupDirAt 把"想读的 cgroup"翻译成本机可读的目录。
//
// 三层，任何一层成功即返回（dir 供读取，rel 是相对根、用于展示/进程过滤）：
//  1. 配置显式给了 want 且目录存在 → 用它。host 上的 systemd 部署走这条。
//  2. 否则读 /proc/<self>/cgroup 得到本进程路径 p，再在 /proc/self/mountinfo
//     里找 cgroup2 挂载，把 p 映射到挂载点下。容器里 p 常是 0::/（命名空间
//     根），Colab 里是 0::/../../jupyter-children（挂载在
//     /var/colab/cgroup/jupyter-children）。docker/systemd 的 scope id 随重启
//     变化，只有这条路径能跟着变。
//  3. 最后退回 root+p，处理没有 mountinfo 的极简环境。
//
// 都失败才返回错误——调用方据此标记 Unknown，而不是拿全 0 当真。
// 第 1 层失败但第 2/3 层成功时，通过 note 告诉调用方"配置的路径不存在，
// 已自动解析"，避免运维以为配置还在生效。
func resolveCgroupDirAt(root, want, procCgroupFile, mountinfoFile string) (dir, rel, note string, err error) {
	var wantErr error
	if strings.TrimSpace(want) != "" {
		clean := strings.TrimPrefix(path.Clean("/"+want), "/")
		d := filepath.Join(root, clean)
		if isDir(d) {
			return d, clean, "", nil
		}
		wantErr = fmt.Errorf("配置的 cgroup %q 不存在（%s）", want, d)
	}

	raw, rerr := os.ReadFile(procCgroupFile)
	if rerr != nil {
		if wantErr != nil {
			return "", "", "", fmt.Errorf("%v；且 %s 读取失败: %w", wantErr, procCgroupFile, rerr)
		}
		return "", "", "", fmt.Errorf("读取 %s 失败: %w", procCgroupFile, rerr)
	}
	p := cgroupPathFromProc(string(raw))
	if p == "" {
		p = "/"
	}

	if d, r := cgroupDirFromMountinfo(p, mountinfoFile, root); d != "" && isDir(d) {
		if wantErr != nil {
			note = wantErr.Error() + "；已按 /proc/self/cgroup 自动解析"
		}
		return d, normalizeRel(r), note, nil
	}

	fallback := strings.TrimPrefix(p, "/")
	d := filepath.Join(root, fallback)
	if isDir(d) {
		if wantErr != nil {
			note = wantErr.Error() + "；已按 /proc/self/cgroup 自动解析"
		}
		return d, normalizeRel(fallback), note, nil
	}
	if wantErr != nil {
		return "", normalizeRel(fallback), "", fmt.Errorf("%v；按 /proc/self/cgroup 解析到 %q 也不存在（%s）", wantErr, p, d)
	}
	return "", normalizeRel(fallback), "", fmt.Errorf("cgroup %q 在本机不存在（%s）", p, d)
}

// normalizeRel 把相对 cgroup 路径统一成展示口径：根 cgroup 用 "/"，
// 其余做 Clean 后去掉前导斜杠。空串不再表示任何行——根和"读不到"必须能
// 区分开，且 /proc 里带 .. 的相对路径（Colab 的 ../../jupyter-children）
// 与 mountinfo 解出的路径要能对上。
func normalizeRel(rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "/"
	}
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if clean == "" {
		return "/"
	}
	return clean
}

// NormalizeCgroupPath 把任意 /proc/<pid>/cgroup 路径或配置值规整成可比较的
// 相对路径（根统一为 "/"）。scanProcs 与 reap 用它对齐两侧口径。
func NormalizeCgroupPath(p string) string {
	return normalizeRel(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "/")))
}

// cgroupPathFromProc 解析 /proc/<pid>/cgroup 的 v2 行，返回 path.Clean 后的
// 绝对路径（如 "/"、"/jupyter-children"）。读不到返回空串。
func cgroupPathFromProc(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		p := strings.TrimSpace(strings.TrimPrefix(line, "0::"))
		if p == "" {
			return "/"
		}
		// Colab 的 0::/../../jupyter-children 必须先用 Clean 归一，
		// 否则 filepath.Join 会把它拼到根上，路径永远对不上。
		return path.Clean(p)
	}
	return ""
}

// cgroupDirFromMountinfo 在 mountinfo 里找覆盖进程 cgroup 路径 p 的 cgroup2
// 挂载，返回 (目录, 相对根的路径)。选挂载根最长的那个（最具体的挂载）。
func cgroupDirFromMountinfo(p, mountinfoFile, root string) (dir, rel string) {
	raw, err := os.ReadFile(mountinfoFile)
	if err != nil {
		return "", ""
	}
	bestLen := -1
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		sep := -1
		for i, f := range fields {
			if f == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+1 >= len(fields) || fields[sep+1] != "cgroup2" {
			continue
		}
		mountRoot := path.Clean(fields[3])
		mountPoint := fields[4]

		var sub string
		switch {
		case mountRoot == "/":
			if p == "/" {
				sub = ""
			} else {
				sub = strings.TrimPrefix(p, "/")
			}
		case p == mountRoot:
			sub = ""
		case strings.HasPrefix(p, mountRoot+"/"):
			sub = strings.TrimPrefix(p, mountRoot)
		default:
			continue
		}
		if len(mountRoot) < bestLen {
			continue
		}
		bestLen = len(mountRoot)
		dir = filepath.Join(mountPoint, strings.TrimPrefix(sub, "/"))
		rel = strings.TrimPrefix(p, "/")
	}
	return dir, rel
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// HeadroomMB 返回距离 memory.high（未设置则 memory.max）还有多少 MB。
// 两者都没设置、或整个 cgroup 读不到时返回 -1，表示"没有可用的 cgroup 约束"。
//
// 注意：-1 在准入里是"退回宿主内存"，不是"无约束放行"——调用方（
// LocalUsage.HeadroomMB）会把 -1 换成 MemAvailable-reserve 的保守判断。
func (c CgroupStats) HeadroomMB() int64 {
	if c.Unknown != "" {
		return -1
	}
	limit := c.HighMB
	if limit <= 0 {
		limit = c.MaxMB
	}
	if limit <= 0 {
		return -1
	}
	h := limit - c.WorkingMB
	if h < 0 {
		return 0
	}
	return h
}

// readMemMB 读一个 memory.* 文件并换算成 MB。读失败或值为 "max" 时返回 0；
// 需要区分这两者的调用方用 readMemMBOK。
func readMemMB(p string) int64 {
	v, _ := readMemMBOK(p)
	return v
}

// readMemMBOK 返回 (MB, 是否读到了文件)。"max"/空 → (0, true)：
// 文件在、只是表示未设上限，这是有效的"0"。
func readMemMBOK(p string) (int64, bool) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return 0, false
	}
	s := strings.TrimSpace(string(raw))
	if s == "max" || s == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, true
	}
	return n / (1 << 20), true
}

// readWorkingMB 用 anon + kernel 作为工作集。
//
// memory.current 含 page cache：控制面刚从 git/大文件读到的东西会让它虚高，
// 但那些页是可回收的，不该阻止一个新的 agent 会话。anon + kernel 才是
// 真正需要驻留、会触发 MemoryHigh 的部分。
func readWorkingMB(p string) (int64, bool) {
	f, err := os.Open(p)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var anon, kernel int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "anon":
			anon = n
		case "kernel":
			kernel = n
		}
	}
	if err := sc.Err(); err != nil {
		return 0, false
	}
	return (anon + kernel) / (1 << 20), true
}

func readMemEvents(p string) (high, max, oom uint64) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return 0, 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "high":
			high = v
		case "max":
			max = v
		case "oom_kill":
			oom = v
		}
	}
	return high, max, oom
}

// readPressure 解析 PSI 的 some/full avg10。
func readPressure(p string) (some, full float64) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		var v float64
		for _, f := range fields[1:] {
			if s, ok := strings.CutPrefix(f, "avg10="); ok {
				v, _ = strconv.ParseFloat(s, 64)
			}
		}
		switch fields[0] {
		case "some":
			some = v
		case "full":
			full = v
		}
	}
	return some, full
}

// MemAvailableMB 读 /proc/meminfo 的 MemAvailable。
func MemAvailableMB() int64 {
	if v := memAvailableMB("/proc/meminfo"); v > 0 {
		return v
	}
	if _, avail, ok := platformMemMB(); ok {
		return avail
	}
	return 0
}

// MemTotalMB 读 /proc/meminfo 的 MemTotal。
func MemTotalMB() int64 {
	if v := memInfoMB("/proc/meminfo", "MemTotal:"); v > 0 {
		return v
	}
	if total, _, ok := platformMemMB(); ok {
		return total
	}
	return 0
}

func memAvailableMB(path string) int64 {
	return memInfoMB(path, "MemAvailable:")
}

func memInfoMB(path, key string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, key) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb / 1024
	}
	return 0
}

// Load1 读 /proc/loadavg 的 1 分钟负载。
func Load1() float64 {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}
