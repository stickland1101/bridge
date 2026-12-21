// Package sysprobe 从 /proc 与 /sys 采集主机画像与进程快照。
//
// 之所以独立成包：执行端 serve、控制面 dash、以及 CLI 的 local 后端都要同一份
// 数字；把解析逻辑放在一处，字段才不会各写一份、各错一处。
//
// 所有 cpu%/网络速率都需要两次采样的差值，因此 Probe 持有上一次的采样状态，
// 由调用方复用一个 Probe 实例（每 5s 调一次即得到 5s 平均速率）。
package sysprobe

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/fsinfo"
	"github.com/stickland1101/bridge/internal/proto"
)

// Probe 采集一台机器（本机）的画像。零值不可用，请用 New。
type Probe struct {
	procRoot string
	sysRoot  string
	clk      int64
	pageKB   int64
	btime    int64

	mu        sync.Mutex
	prevCPU   cpuSample
	prevNet   netSample
	prevProcs map[int]procTick
	users     map[int]string
	now       func() time.Time // 可注入，测试里用假时钟断言速率
}

type cpuSample struct {
	total, idle uint64
	at          time.Time
}

type netSample struct {
	rx, tx uint64
	at     time.Time
}

type procTick struct {
	ticks uint64
	at    time.Time
}

// New 采集本机。首次采样时 cpu%/网络速率为 0，第二次起才有意义。
func New() *Probe { return NewAt("/proc", "/sys") }

// NewAt 允许指定 /proc、/sys 根目录，测试用假树验证解析。
func NewAt(procRoot, sysRoot string) *Probe {
	p := &Probe{
		procRoot:  procRoot,
		sysRoot:   sysRoot,
		clk:       100, // Linux 上 SC_CLK_TCK 恒为 100（x86/arm64 都一样）
		pageKB:    int64(os.Getpagesize() / 1024),
		prevProcs: map[int]procTick{},
		users:     map[int]string{},
		now:       time.Now,
	}
	if raw, err := os.ReadFile(filepath.Join(procRoot, "stat")); err == nil {
		p.btime = parseBtime(string(raw))
	}
	return p
}

// Sys 采集主机画像。diskPath 用于磁盘占用（通常是 /work 所在分区）。
// 单项读取失败只让该字段为 0，不返回错误：监控缺一项也比整页 500 强。
func (p *Probe) Sys(diskPath string) proto.SysInfo {
	if diskPath == "" {
		if runtime.GOOS == "windows" {
			drive := os.Getenv("SystemDrive")
			if drive == "" {
				drive = "C:"
			}
			diskPath = drive + `\`
		} else {
			diskPath = "/"
		}
	}
	si := proto.SysInfo{OK: true, Host: hostname(), DiskPath: diskPath, CPU: runtime.NumCPU()}

	if raw, err := os.ReadFile(p.path("uptime")); err == nil {
		si.UptimeS = int64(parseUptime(string(raw)))
	}
	if raw, err := os.ReadFile(p.path("loadavg")); err == nil {
		si.Load1, si.Load5, si.Load15 = parseLoadavg(string(raw))
	}
	memRead := false
	if raw, err := os.ReadFile(p.path("meminfo")); err == nil {
		memRead = true
		m := parseMeminfo(string(raw))
		si.MemTotalM = m.totalKB / 1024
		si.MemAvailM = m.availKB / 1024
		si.MemUsedM = (m.totalKB - m.availKB) / 1024
		si.MemBuffersM = m.buffersKB / 1024
		si.MemCachedM = m.cachedKB / 1024
		si.SwapTotal = m.swapTotalKB / 1024
		si.SwapUsedM = (m.swapTotalKB - m.swapFreeKB) / 1024
		if m.totalKB > 0 {
			si.MemUsedP = round1(float64(m.totalKB-m.availKB) * 100 / float64(m.totalKB))
		}
	}
	if !memRead {
		// Windows 没有 /proc/meminfo；用 GlobalMemoryStatusEx 补内存画像，
		// 让 dash 的设备卡片/准入至少有真实数字（其余 /proc 指标仍为 0）。
		if total, avail, ok := platformMemMB(); ok {
			si.MemTotalM = total
			si.MemAvailM = avail
			si.MemUsedM = total - avail
			if total > 0 {
				si.MemUsedP = round1(float64(total-avail) * 100 / float64(total))
			}
		}
	}
	if raw, err := os.ReadFile(p.path("stat")); err == nil {
		if total, idle, ok := parseCPULine(string(raw)); ok {
			si.CPUPct = p.cpuPct(total, idle)
		}
	}
	if raw, err := os.ReadFile(p.path("net/dev")); err == nil {
		rx, tx := parseNetDev(string(raw))
		si.NetRxBps, si.NetTxBps = p.netRate(rx, tx)
	}
	if total, used, ok := diskUsage(diskPath); ok {
		si.DiskTotal = total / (1 << 20)
		si.DiskUsed = used / (1 << 20)
		if total > 0 {
			si.DiskUsedP = round1(float64(used) * 100 / float64(total))
		}
	}
	si.ZramTotalM, si.ZramUsedM = p.zram()
	if raw, err := os.ReadFile(p.path("sys/kernel/osrelease")); err == nil {
		si.Kernel = strings.TrimSpace(string(raw))
	}
	if raw, err := os.ReadFile(osReleasePath()); err == nil {
		si.OS = parseOSRelease(string(raw))
	}
	if raw, err := os.ReadFile(p.path("cpuinfo")); err == nil {
		si.CPUModel = parseCPUModel(string(raw))
	}
	si.Procs = p.countProcs()
	return si
}

func (p *Probe) path(rel string) string { return filepath.Join(p.procRoot, rel) }

// osReleasePath 允许控制面容器指向只读挂载进来的宿主 /etc/os-release。
// 不设置环境变量时行为与原来完全一致（读容器/主机的 /etc/os-release）。
func osReleasePath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_OS_RELEASE")); p != "" {
		return p
	}
	return "/etc/os-release"
}

func (p *Probe) cpuPct(total, idle uint64) float64 {
	s := cpuSample{total: total, idle: idle, at: p.now()}
	p.mu.Lock()
	prev := p.prevCPU
	p.prevCPU = s
	p.mu.Unlock()
	if prev.total == 0 || s.total <= prev.total {
		return 0
	}
	dt := float64(s.total - prev.total)
	di := float64(s.idle - prev.idle)
	if dt <= 0 {
		return 0
	}
	v := (dt - di) / dt * 100
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return round1(v)
}

func (p *Probe) netRate(rx, tx uint64) (int64, int64) {
	n := netSample{rx: rx, tx: tx, at: p.now()}
	p.mu.Lock()
	prev := p.prevNet
	p.prevNet = n
	p.mu.Unlock()
	if prev.at.IsZero() || !n.at.After(prev.at) || n.rx < prev.rx || n.tx < prev.tx {
		return 0, 0
	}
	sec := n.at.Sub(prev.at).Seconds()
	if sec <= 0 {
		return 0, 0
	}
	return int64(float64(n.rx-prev.rx) / sec), int64(float64(n.tx-prev.tx) / sec)
}

// zram 读取压缩内存设备的总量/已用量（内核未启用时返回 0,0）。
func (p *Probe) zram() (totalM, usedM int64) {
	dirs, err := filepath.Glob(filepath.Join(p.sysRoot, "block/zram*"))
	if err != nil {
		return 0, 0
	}
	for _, d := range dirs {
		if raw, err := os.ReadFile(filepath.Join(d, "disksize")); err == nil {
			if v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil {
				totalM += v / (1 << 20)
			}
		}
		if raw, err := os.ReadFile(filepath.Join(d, "mem_used")); err == nil {
			if v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil {
				usedM += v / (1 << 20)
			}
		}
	}
	return totalM, usedM
}

func (p *Probe) countProcs() int {
	ents, err := os.ReadDir(p.procRoot)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		name := e.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue
		}
		if _, err := strconv.Atoi(name); err == nil {
			n++
		}
	}
	return n
}

// Procs 返回按 CPU 降序的进程快照。limit<=0 时用 25。
//
// cpu% 用两次扫描的 utime+stime 差值计算；首次扫描全部为 0。
func (p *Probe) Procs(limit int) proto.Procs {
	return p.ProcsFor(0, limit)
}

// ProcsFor 返回某个进程及其全部子孙的快照。root<=0 等价于 Procs。
//
// 用于按 PID 追踪一个长任务：全局 Top-N 按 CPU/RSS 截断后，低 CPU 的
// 任务进程可能刚好掉出列表，采不到 RSS。先按 PID 树过滤再截断。
func (p *Probe) ProcsFor(root, limit int) proto.Procs {
	if limit <= 0 {
		limit = 25
	}
	now := p.now()
	ents, err := os.ReadDir(p.procRoot)
	out := proto.Procs{OK: true, Host: hostname(), TS: now.Unix(), List: []proto.Proc{}}
	if err != nil {
		out.OK = false
		out.ErrText = err.Error()
		return out
	}

	p.mu.Lock()
	prev := p.prevProcs
	nextTick := make(map[int]procTick, len(ents))
	p.mu.Unlock()

	var list []proto.Proc
	for _, e := range ents {
		name := e.Name()
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 {
			continue
		}
		pr, ticks, ok := p.readProc(pid, now)
		if !ok {
			continue // 进程在这几个 syscall 之间退出了，跳过即可
		}
		if pt, seen := prev[pid]; seen && ticks >= pt.ticks {
			dt := now.Sub(pt.at).Seconds()
			if dt > 0.001 {
				dticks := float64(ticks-pt.ticks) / float64(p.clk)
				pr.CPUPct = round1(dticks / dt * 100)
			}
		}
		nextTick[pid] = procTick{ticks: ticks, at: now}
		list = append(list, pr)
	}

	p.mu.Lock()
	p.prevProcs = nextTick
	p.mu.Unlock()

	if root > 0 {
		list = filterProcTree(list, root)
	}
	out.Total = len(list)
	sort.Slice(list, func(i, j int) bool {
		if list[i].CPUPct != list[j].CPUPct {
			return list[i].CPUPct > list[j].CPUPct
		}
		if list[i].RSSM != list[j].RSSM {
			return list[i].RSSM > list[j].RSSM
		}
		return list[i].PID < list[j].PID
	})
	if len(list) > limit {
		list = list[:limit]
	}
	out.List = list
	return out
}

// filterProcTree 只保留 root 及其子孙；输入是无序进程表。
func filterProcTree(list []proto.Proc, root int) []proto.Proc {
	children := make(map[int][]proto.Proc, len(list))
	byPID := make(map[int]proto.Proc, len(list))
	for _, p := range list {
		byPID[p.PID] = p
		children[p.PPID] = append(children[p.PPID], p)
	}
	out := make([]proto.Proc, 0, 8)
	seen := map[int]bool{}
	var walk func(int)
	walk = func(pid int) {
		if seen[pid] {
			return
		}
		seen[pid] = true
		if p, ok := byPID[pid]; ok {
			out = append(out, p)
		}
		for _, ch := range children[pid] {
			walk(ch.PID)
		}
	}
	walk(root)
	return out
}

// readProc 解析单个 /proc/<pid>。ticks 是 utime+stime（用于算 CPU%）。
func (p *Probe) readProc(pid int, now time.Time) (pr proto.Proc, ticks uint64, ok bool) {
	raw, err := os.ReadFile(filepath.Join(p.procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return pr, 0, false
	}
	stat, ok := parseStat(string(raw))
	if !ok {
		return pr, 0, false
	}
	if fi, err := os.Stat(filepath.Join(p.procRoot, strconv.Itoa(pid))); err == nil {
		if uid, ok := fsinfo.UID(fi); ok {
			stat.uid = uid
		}
	}
	// 内核线程没有 cmdline，列出来只会淹没真正吃资源的进程。
	cmdRaw, err := os.ReadFile(filepath.Join(p.procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil || len(cmdRaw) == 0 {
		return pr, 0, false
	}
	argv := strings.Split(strings.TrimRight(string(cmdRaw), "\x00"), "\x00")

	pr = proto.Proc{
		PID:  pid,
		PPID: stat.ppid,
		User: p.userName(stat.uid),
		Cmd:  SanitizeCmd(strings.Join(argv, " ")),
	}
	if rss, err := os.ReadFile(filepath.Join(p.procRoot, strconv.Itoa(pid), "statm")); err == nil {
		if f := strings.Fields(string(rss)); len(f) > 1 {
			if pages, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				pr.RSSM = pages * p.pageKB / 1024
			}
		}
	}
	if p.btime > 0 && p.clk > 0 {
		pr.ETimes = now.Unix() - p.btime - int64(stat.starttime)/p.clk
		if pr.ETimes < 0 {
			pr.ETimes = 0
		}
	}
	pr.Agent = IsAgent(pr.Cmd)
	return pr, stat.ticks, true
}

func (p *Probe) userName(uid int) string {
	p.mu.Lock()
	if n, ok := p.users[uid]; ok {
		p.mu.Unlock()
		return n
	}
	p.mu.Unlock()
	name := userNameByUID(uid)
	p.mu.Lock()
	p.users[uid] = name
	p.mu.Unlock()
	return name
}

// —— 解析函数（全部纯函数，便于用 fixture 测试）——

type memStat struct {
	totalKB, availKB, buffersKB, cachedKB int64
	swapTotalKB, swapFreeKB               int64
}

func parseMeminfo(text string) memStat {
	var m memStat
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "MemTotal":
			m.totalKB = n
		case "MemAvailable":
			m.availKB = n
		case "Buffers":
			m.buffersKB = n
		case "Cached":
			m.cachedKB = n
		case "SwapTotal":
			m.swapTotalKB = n
		case "SwapFree":
			m.swapFreeKB = n
		}
	}
	return m
}

// parseCPULine 解析 /proc/stat 的 cpu 汇总行，返回 (总 tick, 空闲 tick)。
func parseCPULine(text string) (total, idle uint64, ok bool) {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		for i, v := range f[1:] {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				break
			}
			total += n
			// i=3 是 idle，i=4 是 iowait：iowait 期间 CPU 实际没干活，算空闲更贴近体感。
			if i == 3 || i == 4 {
				idle += n
			}
		}
		return total, idle, true
	}
	return 0, 0, false
}

func parseNetDev(text string) (uint64, uint64) {
	var rx, tx uint64
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "lo" || name == "Inter-|" || name == "face" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, err1 := strconv.ParseUint(f[0], 10, 64)
		t, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 == nil && err2 == nil {
			rx += r
			tx += t
		}
	}
	return rx, tx
}

type procStat struct {
	ppid, uid int
	ticks     uint64
	starttime uint64
}

// parseStat 解析 /proc/<pid>/stat。comm 里可能有空格和括号，所以按最后一个 ')' 切。
func parseStat(text string) (procStat, bool) {
	var st procStat
	i := strings.LastIndex(text, ")")
	if i < 0 || i+2 >= len(text) {
		return st, false
	}
	f := strings.Fields(text[i+2:])
	// 剩余字段从 state(3) 开始：ppid=4 -> f[1]，utime=14 -> f[11]，stime=15 -> f[12]，starttime=22 -> f[19]
	if len(f) < 20 {
		return st, false
	}
	ppid, err1 := strconv.Atoi(f[1])
	ut, err2 := strconv.ParseUint(f[11], 10, 64)
	sut, err3 := strconv.ParseUint(f[12], 10, 64)
	start, err4 := strconv.ParseUint(f[19], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return st, false
	}
	st.ppid = ppid
	st.ticks = ut + sut
	st.starttime = start
	return st, true
}

func parseBtime(text string) int64 {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "btime ") {
			if v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(sc.Text(), "btime")), 10, 64); err == nil {
				return v
			}
		}
	}
	return 0
}

func parseUptime(text string) float64 {
	f := strings.Fields(text)
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func parseLoadavg(text string) (float64, float64, float64) {
	f := strings.Fields(text)
	get := func(i int) float64 {
		if i >= len(f) {
			return 0
		}
		v, _ := strconv.ParseFloat(f[i], 64)
		return v
	}
	return get(0), get(1), get(2)
}

func parseOSRelease(text string) string {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(sc.Text(), "PRETTY_NAME="), `"`)
		}
	}
	return ""
}

func parseCPUModel(text string) string {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "model name") || strings.HasPrefix(line, "Model") {
			if _, v, ok := strings.Cut(line, ":"); ok {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func userNameByUID(uid int) string {
	if uid == 0 {
		return "root"
	}
	if raw, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Split(line, ":")
			if len(f) > 2 {
				if n, err := strconv.Atoi(f[2]); err == nil && n == uid {
					return f[0]
				}
			}
		}
	}
	return "uid:" + strconv.Itoa(uid)
}

// DiskUsage 返回 path 所在分区的总容量与已用量（字节）。
// 导出给 server 采集「会话 HOME 分区」，与 diskPath 可能是两个分区（/work 与 /tmp）。
func DiskUsage(path string) (total, used int64, ok bool) { return diskUsage(path) }

func diskUsage(path string) (int64, int64, bool) { return fsinfo.DiskUsage(path) }

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}

func round1(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }

// —— 进程分类与脱敏 ——

// agentRe 识别 AI 编码助手。只匹配可执行名/命令特征，避免把工程目录误判。
var agentRe = regexp.MustCompile(`(?i)(^|/)(pi|pi-acp|opencode|codeg|codeg-server|codeg-mcp|claude|codex|gemini|cursor-agent|windsurf|cline|aider|goose)(\s|$)`)

// IsAgent 判断命令行是否属于 Agent 进程。
func IsAgent(cmd string) bool { return agentRe.MatchString(cmd) }

var (
	// 键值形态的密钥：--token=xxx / API_KEY=xxx
	secretKVRe = regexp.MustCompile(`(?i)((?:--)?[a-z0-9_-]*(?:token|secret|passw|api[_-]?key|bearer|auth)[a-z0-9_-]*=)((?:bearer|basic|token|digest)[ \t]+)?(\S+)`)
	// 空格分隔形态：--password hunter2 / --token abc123
	secretSpaceRe = regexp.MustCompile(`(?i)((?:--)?[a-z0-9_-]*(?:token|secret|passw|api[_-]?key|bearer|auth)[a-z0-9_-]*[ \t]+)((?:bearer|basic|token|digest)[ \t]+)?(\S+)`)
	// 裸密钥：GitHub PAT / OpenAI key 之类
	bareSecretRe = regexp.MustCompile(`(ghp_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}|sk-[A-Za-z0-9]{16,}|xox[baprs]-[A-Za-z0-9-]{10,})`)
)

// SanitizeCmd 把命令行里的凭据换成 ***。面板会把这条命令渲染到浏览器里，
// 也会被 curl 到日志里，因此脱敏必须在产出侧做，而不是靠前端。
func SanitizeCmd(s string) string {
	// 形如 "Authorization=Bearer ghp_xxx" 时，键值正则只吃掉 "Bearer"，
	// 真正的凭据会漏在下一个词里 —— 所以认证方案后面再跟一个词也一并抹掉。
	// 认证方案（Bearer/Basic ...）保留，只抹掉真正的凭据。
	s = secretKVRe.ReplaceAllString(s, "${1}${2}***")
	s = secretSpaceRe.ReplaceAllString(s, "${1}${2}***")
	return bareSecretRe.ReplaceAllString(s, "***")
}
