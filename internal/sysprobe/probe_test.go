package sysprobe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stickland1101/bridge/internal/proto"
)

// fixProc 造一棵假的 /proc 树：解析逻辑全部走这两棵目录，测试不依赖跑测机器。
func fixProc(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const meminfoFixture = `MemTotal:        1849344 kB
MemFree:           84224 kB
MemAvailable:     620416 kB
Buffers:           16384 kB
Cached:           626688 kB
SwapTotal:       3022844 kB
SwapFree:        2674688 kB
`

const statFixture = `cpu  100000 500 5000 80000 2000 0 100 0 0 0
cpu0 50000 250 2500 40000 1000 0 50 0 0 0
intr 12345
ctxt 678
btime 1700000000
processes 99
`

func TestParseMeminfo(t *testing.T) {
	m := parseMeminfo(meminfoFixture)
	if m.totalKB != 1849344 || m.availKB != 620416 {
		t.Fatalf("总量/可用 = %d/%d", m.totalKB, m.availKB)
	}
	if m.buffersKB != 16384 || m.cachedKB != 626688 {
		t.Fatalf("buffers/cached = %d/%d", m.buffersKB, m.cachedKB)
	}
	if m.swapTotalKB != 3022844 || m.swapFreeKB != 2674688 {
		t.Fatalf("swap = %d/%d", m.swapFreeKB, m.swapTotalKB)
	}
	// 缺字段必须退化成 0，而不是整行解析失败
	if empty := parseMeminfo("MemFree: 1 kB\n"); empty.totalKB != 0 {
		t.Fatalf("缺字段解析成 %+v", empty)
	}
}

func TestParseCPULineAndRate(t *testing.T) {
	total, idle, ok := parseCPULine(statFixture)
	if !ok || total == 0 {
		t.Fatal("未解析出 cpu 汇总行")
	}
	// idle + iowait = 80000 + 2000 = 82000
	if idle != 82000 {
		t.Fatalf("idle = %d，应为 82000", idle)
	}

	p := NewAt("/proc", "/sys")
	now := time.Unix(1000, 0)
	p.now = func() time.Time { return now }
	if v := p.cpuPct(1000, 400); v != 0 {
		t.Fatalf("首次采样应为 0，得到 %v", v)
	}
	// 再过 1 秒：总增量 100，空闲增量 50 → 繁忙 50%
	now = now.Add(time.Second)
	if v := p.cpuPct(1100, 450); v != 50 {
		t.Fatalf("cpu%% = %v，应为 50", v)
	}
}

func TestParseNetDevSkipsLoopback(t *testing.T) {
	text := `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 9999999  100 0 0 0 0 0 0 9999999 100 0 0 0 0 0 0
  eth0:    1000   10 0 0 0 0 0 0    2000   20 0 0 0 0 0 0
  eth1:     500    5 0 0 0 0 0 0     700    7 0 0 0 0 0 0
`
	rx, tx := parseNetDev(text)
	if rx != 1500 || tx != 2700 {
		t.Fatalf("rx/tx = %d/%d，应为 1500/2700（不含 lo）", rx, tx)
	}

	p := NewAt("/proc", "/sys")
	now := time.Unix(2000, 0)
	p.now = func() time.Time { return now }
	if r, _ := p.netRate(1500, 2700); r != 0 {
		t.Fatalf("首次采样速率应为 0，得到 %d", r)
	}
	now = now.Add(2 * time.Second)
	rxRate, txRate := p.netRate(3500, 6700) // 增量 2000/4000 字节 / 2s
	if rxRate != 1000 || txRate != 2000 {
		t.Fatalf("速率 = %d/%d，应为 1000/2000", rxRate, txRate)
	}
}

// comm 里带空格和括号时也不能错位：按最后一个 ')' 切是唯一稳妥的做法。
func TestParseStatHandlesWeirdComm(t *testing.T) {
	line := `4242 (pi (rpc) worker) S 1 4242 4242 0 -1 4194560 100 0 0 0 30 20 0 0 20 0 3 0 500 12345 678`
	st, ok := parseStat(line)
	if !ok {
		t.Fatal("解析失败")
	}
	if st.ppid != 1 {
		t.Fatalf("ppid = %d", st.ppid)
	}
	if st.ticks != 50 {
		t.Fatalf("ticks = %d，应为 utime+stime=50", st.ticks)
	}
	if st.starttime != 500 {
		t.Fatalf("starttime = %d", st.starttime)
	}
	if _, ok := parseStat("garbage"); ok {
		t.Fatal("垃圾输入不应解析成功")
	}
}

func TestSanitizeCmd(t *testing.T) {
	cases := []struct{ in, want string }{
		{"pi --mode rpc", "pi --mode rpc"},
		{"curl -H Authorization=Bearer ghp_abcdefghij1234567890 x", "curl -H Authorization=Bearer *** x"},
		{"env API_KEY=sk-abcdefghijklmnop1234 pi", "env API_KEY=*** pi"},
		{"python x.py --token=abc123 --verbose", "python x.py --token=*** --verbose"},
		{"deploy --password hunter2", "deploy --password ***"},
	}
	for _, c := range cases {
		if got := SanitizeCmd(c.in); got != c.want {
			t.Fatalf("SanitizeCmd(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
	// 脱敏后不能残留任何原始密钥片段
	out := SanitizeCmd("github_pat_11ABCDEFG0123456789 x")
	if strings.Contains(out, "11ABCDEFG") {
		t.Fatalf("裸 PAT 未脱敏: %q", out)
	}
}

func TestIsAgent(t *testing.T) {
	yes := []string{"pi --mode rpc", "/usr/local/bin/pi-acp", "codeg-server --port 8080",
		"node /home/collin/.codeg/npm-global/bin/pi-acp", "claude -p hi"}
	no := []string{"nginx: worker process", "/opt/gpt-load/gpt-load", "python3 -u memmon.py",
		"bash -c cd /home/collin/one-agent && ls"}
	for _, c := range yes {
		if !IsAgent(c) {
			t.Fatalf("%q 应识别为 Agent", c)
		}
	}
	for _, c := range no {
		if IsAgent(c) {
			t.Fatalf("%q 不应识别为 Agent", c)
		}
	}
}

// 假树里跑一遍 Sys()，验证字段真的被填上（防止字段名写错静默全零）。
func TestSysReadsFakeProcTree(t *testing.T) {
	root := fixProc(t, map[string]string{
		"meminfo":              meminfoFixture,
		"loadavg":              "0.50 0.40 0.30 2/300 4242\n",
		"uptime":               "12345.67 98765.43\n",
		"stat":                 statFixture,
		"net/dev":              "  eth0: 1000 1 0 0 0 0 0 0 2000 2 0 0 0 0 0 0\n",
		"sys/kernel/osrelease": "6.8.0-test\n",
		"cpuinfo":              "processor\t: 0\nmodel name\t: Fake CPU 9000\n\n",
		"100/stat":             "100 (pi) S 1 100 100 0 -1 0 0 0 0 0 30 20 0 0 20 0 3 0 500 1 1\n",
		"100/cmdline":          "pi\x00--mode\x00rpc\x00",
		"100/statm":            "100000 50000 5 10 0 20 0\n",
		"101/stat":             "101 (bash) S 100 101 101 0 -1 0 0 0 0 0 5 5 0 0 20 0 3 0 900 1 1\n",
		"101/cmdline":          "bash\x00-c\x00sleep 10\x00",
		"101/statm":            "1000 10 5 10 0 20 0\n",
		"102/stat":             "102 (kworker) S 2 0 0 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 1 1\n",
		"102/cmdline":          "",
	})
	p := NewAt(root, filepath.Join(root, "sys"))
	p.now = func() time.Time { return time.Unix(1700001000, 0) }

	si := p.Sys(t.TempDir())
	if !si.OK {
		t.Fatal("OK = false")
	}
	if si.MemTotalM != 1806 || si.MemAvailM != 605 {
		t.Fatalf("内存 = %d/%d MB", si.MemAvailM, si.MemTotalM)
	}
	if si.MemBuffersM != 16 || si.MemCachedM != 612 {
		t.Fatalf("buffers/cached = %d/%d", si.MemBuffersM, si.MemCachedM)
	}
	if si.SwapUsedM != 339 {
		t.Fatalf("swap 已用 = %d MB", si.SwapUsedM)
	}
	if si.Load1 != 0.5 || si.UptimeS != 12345 {
		t.Fatalf("load/uptime = %v/%d", si.Load1, si.UptimeS)
	}
	if si.Kernel != "6.8.0-test" || si.CPUModel != "Fake CPU 9000" {
		t.Fatalf("kernel/cpu = %q / %q", si.Kernel, si.CPUModel)
	}
	if si.Procs != 3 {
		t.Fatalf("进程数 = %d，应为 3", si.Procs)
	}

	// 进程表：内核线程（无 cmdline）要被过滤，Agent 要被标记，RSS 按页数换算。
	prs := p.Procs(10)
	if !prs.OK || prs.Total != 2 {
		t.Fatalf("进程快照 total = %d（应为 2，内核线程被过滤）", prs.Total)
	}
	var pi *struct{ agent bool }
	for _, x := range prs.List {
		if x.PID == 100 {
			if !x.Agent {
				t.Fatal("pi 未被识别为 Agent")
			}
			// 50000 页 = 195MB（页大小按 4K 计）
			if x.RSSM < 150 || x.RSSM > 250 {
				t.Fatalf("pi 的 RSS = %dMB，应在 195MB 附近: %+v", x.RSSM, x)
			}
			if x.User == "" {
				t.Fatal("用户名为空")
			}
			pi = &struct{ agent bool }{x.Agent}
		}
		if x.PID == 102 {
			t.Fatal("无 cmdline 的内核线程不应出现在列表里")
		}
	}
	if pi == nil {
		t.Fatal("进程表里没有 pid 100")
	}
}

func TestSanitizeKeepsUTF8(t *testing.T) {
	cmd := "pi --mode rpc --task=中文任务 --token=secretvalue"
	out := SanitizeCmd(cmd)
	if !utf8.ValidString(out) {
		t.Fatalf("脱敏后出现非法 UTF-8: %q", out)
	}
	if strings.Contains(out, "secretvalue") {
		t.Fatalf("密钥未脱敏: %q", out)
	}
	if !strings.Contains(out, "中文任务") {
		t.Fatalf("中文参数被破坏: %q", out)
	}
}

func TestSysHonorsOSReleaseOverride(t *testing.T) {
	dir := t.TempDir()
	rel := filepath.Join(dir, "host-os-release")
	if err := os.WriteFile(rel, []byte("PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_OS_RELEASE", rel)
	p := NewAt(filepath.Join(dir, "proc"), filepath.Join(dir, "sys"))
	si := p.Sys("/")
	if si.OS != "Debian GNU/Linux 12 (bookworm)" {
		t.Fatalf("OS=%q，应读取 BRIDGE_OS_RELEASE 指定的宿主 os-release", si.OS)
	}
}

func TestFilterProcTreeKeepsOnlyRootAndDescendants(t *testing.T) {
	list := []proto.Proc{
		{PID: 100, PPID: 1, RSSM: 10},
		{PID: 101, PPID: 100, RSSM: 20},
		{PID: 102, PPID: 101, RSSM: 5},
		{PID: 200, PPID: 1, RSSM: 999},
	}
	got := filterProcTree(list, 100)
	if len(got) != 3 {
		t.Fatalf("got=%+v", got)
	}
	for _, p := range got {
		if p.PID == 200 {
			t.Fatalf("不应包含无关进程: %+v", got)
		}
	}
	if got := filterProcTree(list, 404); len(got) != 0 {
		t.Fatalf("未知 pid 应返回空: %+v", got)
	}
	// 环（异常 /proc 竞态）不能导致无限递归。
	cycle := []proto.Proc{{PID: 1, PPID: 2}, {PID: 2, PPID: 1}}
	if got := filterProcTree(cycle, 1); len(got) != 2 {
		t.Fatalf("cycle=%+v", got)
	}
}
