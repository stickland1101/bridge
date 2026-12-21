//go:build !windows

package server

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// 真实 /proc 必须能采集出可用的数字：内存总量、磁盘总量、进程数都要 > 0。
// 这条用例的价值是防止字段名写错（如 MemAvailable 拼成 MemAvail）时静默返回全零。
func TestCollectSysInfoReadsProc(t *testing.T) {
	si := CollectSysInfo("t", "/")
	if !si.OK {
		t.Fatal("OK = false")
	}
	if si.Name != "t" || si.Host == "" {
		t.Fatalf("基本字段缺失: %+v", si)
	}
	if si.MemTotalM <= 0 || si.MemAvailM <= 0 {
		t.Fatalf("内存字段全零，可能字段名写错: %+v", si)
	}
	if si.MemAvailM > si.MemTotalM {
		t.Fatalf("可用内存大于总量: %+v", si)
	}
	// /proc/meminfo 的 total/avail 与 used 来自不同行、不同读取时刻，
	// 实时波动可达数 MB（容器里尤其明显），用容差比较避免假失败。
	usedDelta := si.MemTotalM - si.MemAvailM - si.MemUsedM
	if usedDelta < -4 || usedDelta > 4 {
		t.Fatalf("已用内存与总量/可用不自洽 (delta=%d): %+v", usedDelta, si)
	}
	if si.DiskTotal <= 0 {
		t.Fatalf("磁盘总量为零: %+v", si)
	}
	if si.Procs < 1 || si.CPU < 1 {
		t.Fatalf("进程数/核数异常: %+v", si)
	}
	if si.MemUsedP < 0 || si.MemUsedP > 100 {
		t.Fatalf("内存占用率越界: %v", si.MemUsedP)
	}
	if si.Kernel == "" {
		t.Fatalf("内核版本为空: %+v", si)
	}
	if si.CPUPct < 0 || si.CPUPct > 100 {
		t.Fatalf("CPU%% 越界: %v", si.CPUPct)
	}
}

// 连续两次采集才可能算出 cpu%/网速。
//
// 注意 localProbe 是包级单例，测试间共享采样状态：本用例在整个包里的
// "第几次调用"不确定，因此不强求首次 CPUPct==0（那是跨测试顺序的脆弱假设）。
// 核心意图是：两次采样后 CPUPct/网速都在合法范围内、且不会 NaN/负值。
func TestCollectSysInfoDeltaNeedsTwoSamples(t *testing.T) {
	first := CollectSysInfo("t", "/")
	if first.CPUPct < 0 || first.CPUPct > 100 {
		t.Fatalf("首次采样 CPU%% 越界: %v", first.CPUPct)
	}
	time.Sleep(120 * time.Millisecond)
	second := CollectSysInfo("t", "/")
	if second.CPUPct < 0 || second.CPUPct > 100 {
		t.Fatalf("第二次 CPU%% 越界: %v", second.CPUPct)
	}
	if second.NetRxBps < 0 || second.NetTxBps < 0 {
		t.Fatalf("网速为负: %+v", second)
	}
}

func TestSysInfoEndpointRequiresSignature(t *testing.T) {
	srv := newTestServer(t, Config{})

	for _, path := range []string{"/v1/sysinfo", "/v1/procs"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("未签名 %s 返回 %d，应为 401", path, resp.StatusCode)
		}
	}

	// 签名后用 client 走完整链路：签名、解码、字段齐全。
	si := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken}).SysInfo(context.Background())
	if si.ErrText != "" {
		t.Fatalf("签名请求失败: %s", si.ErrText)
	}
	if si.Name != "t" || si.MemTotalM <= 0 || si.DiskTotal <= 0 {
		t.Fatalf("画像字段不完整: %+v", si)
	}

	// 只读端点：POST 必须拒绝。
	resp, err := http.Post(srv.URL+"/v1/sysinfo", "text/plain", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("POST /v1/sysinfo 不应成功")
	}
}

// 磁盘水位必须按 -child-home 上报；继续盯 /tmp 会在持久盘部署上看错分区。
func TestSysInfoReportsConfiguredChildHome(t *testing.T) {
	home := t.TempDir()
	srv := newTestServer(t, Config{ChildHome: home})
	si := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken}).SysInfo(context.Background())
	if si.ErrText != "" {
		t.Fatalf("sysinfo 失败: %s", si.ErrText)
	}
	if si.HomePath != home {
		t.Fatalf("home_path=%q want %q", si.HomePath, home)
	}
	if si.HomeTotal <= 0 || si.HomeFree <= 0 {
		t.Fatalf("child-home 磁盘字段不完整: %+v", si)
	}
}

// 进程快照要能通过签名链路拉到，且字段可用（本机至少有当前测试进程）。
func TestProcsEndpoint(t *testing.T) {
	srv := newTestServer(t, Config{})
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})

	pr := c.Procs(context.Background(), 50)
	if pr.ErrText != "" {
		t.Fatalf("拉取失败: %s", pr.ErrText)
	}
	if !pr.OK || pr.Name != "t" || pr.Total < 1 || len(pr.List) < 1 {
		t.Fatalf("进程快照不完整: ok=%v name=%s total=%d len=%d", pr.OK, pr.Name, pr.Total, len(pr.List))
	}
	// 全局列表是 Top-N（按 CPU/RSS），繁忙宿主机上测试进程可能掉出前 50；
	// 用 pid 过滤明确取自身，既稳定又顺带覆盖 ProcsFor 的 PID 树路径。
	self := c.ProcsFor(context.Background(), os.Getpid(), 1)
	if self.ErrText != "" || len(self.List) != 1 || self.List[0].PID != os.Getpid() {
		t.Fatalf("进程表里没有测试进程自身（pid=%d）: %+v", os.Getpid(), self)
	}
	if self.List[0].Cmd == "" {
		t.Fatalf("命令行为空: %+v", self.List[0])
	}
	if self.List[0].User == "" {
		t.Fatalf("用户名为空: %+v", self.List[0])
	}

	// limit 生效且不超过上限。
	if got := len(c.Procs(context.Background(), 1).List); got != 1 {
		t.Fatalf("limit=1 返回了 %d 条", got)
	}
	if len(c.Procs(context.Background(), 9999).List) > 200 {
		t.Fatal("limit 上限 200 未生效")
	}
}

// 首页免签，只能放端点说明，不能渲染主机画像。
func TestIndexDoesNotLeakHostMetrics(t *testing.T) {
	srv := newTestServer(t, Config{})
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 8192)
	n, _ := resp.Body.Read(buf)
	body := string(buf[:n])
	for _, want := range []string{"/v1/sysinfo", "/v1/procs", "/v1/health"} {
		if !strings.Contains(body, want) {
			t.Fatalf("首页缺少端点说明 %q:\n%s", want, body)
		}
	}
	// 首页是免签的，不能泄露主机规格/负载。
	for _, leak := range []string{"内存", "Swap", "负载", "磁盘", "进程</td>"} {
		if strings.Contains(body, leak) {
			t.Fatalf("免签首页泄露主机画像 %q:\n%s", leak, body)
		}
	}
}

// —— kill 的三条硬边界 ——

func TestKillGuards(t *testing.T) {
	s := New(Config{Name: "t", Token: testToken})

	if err := s.verifyKillable(1); err != errBadPID {
		t.Fatalf("pid=1 应被拒绝，得到 %v", err)
	}
	if err := s.verifyKillable(0); err != errBadPID {
		t.Fatalf("pid=0 应被拒绝，得到 %v", err)
	}
	if err := s.verifyKillable(os.Getpid()); err != errSelfKill {
		t.Fatalf("杀自身应被拒绝，得到 %v", err)
	}
	// 999999 基本不可能存在；即便存在也不属于当前 uid（root 除外）。
	if err := s.verifyKillable(999999); err == nil {
		t.Fatal("不存在的 pid 不应通过")
	}
	// 当前进程一定是可杀的（uid 相同），说明判断没误伤正常目标。
	if err := s.verifyKillable(os.Getppid()); err != nil && os.Getuid() != 0 {
		t.Fatalf("父进程应可杀: %v", err)
	}
}

func TestKillEndpointRejectsUnsigned(t *testing.T) {
	srv := newTestServer(t, Config{})
	resp, err := http.Post(srv.URL+"/v1/kill", "application/json", strings.NewReader(`{"pid":1}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未签名 kill 返回 %d，应为 401", resp.StatusCode)
	}
}

// 端到端：拉一个真实存在的子进程，通过签名端点把它 TERM 掉。
func TestKillEndpointTerminatesProcess(t *testing.T) {
	srv := newTestServer(t, Config{})
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})

	child := spawnSleeper(t)
	pid := child.Pid

	if err := c.Kill(context.Background(), pid, "TERM"); err != nil {
		child.kill()
		t.Fatalf("kill 失败: %v", err)
	}
	if !child.waitGone(2 * time.Second) {
		child.kill()
		t.Fatalf("pid %d 未被终止", pid)
	}
	// 同一条命令再发一次应当报"进程不存在"，而不是返回 ok。
	if err := c.Kill(context.Background(), pid, "TERM"); err == nil {
		t.Fatal("重复 kill 不应成功")
	}
}

// 非法信号必须被服务端拒绝，避免把 SEGV/ABRT 这类"看起来像崩溃"的信号当开关用。
func TestKillRejectsBadSignal(t *testing.T) {
	srv := newTestServer(t, Config{})
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})

	child := spawnSleeper(t)
	defer child.kill()
	err := c.Kill(context.Background(), child.Pid, "SEGV")
	if err == nil || !strings.Contains(err.Error(), "unsupported signal") {
		t.Fatalf("非法信号应被拒绝，得到 %v", err)
	}
	if child.waitGone(300 * time.Millisecond) {
		t.Fatal("非法信号后进程不该退出")
	}
}

// sleeper 是一个被 Wait 拉起的真实子进程。
// 必须有人 Wait，否则 TERM 之后会留僵尸，Kill(0) 仍然成功、测试假失败。
type sleeper struct {
	Pid  int
	pid  int
	done chan struct{}
}

func spawnSleeper(t *testing.T) *sleeper {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("起子进程失败: %v", err)
	}
	s := &sleeper{Pid: cmd.Process.Pid, pid: cmd.Process.Pid, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(s.done) }()
	return s
}

func (s *sleeper) kill() { _ = syscall.Kill(s.pid, syscall.SIGKILL) }

func (s *sleeper) waitGone(d time.Duration) bool {
	select {
	case <-s.done:
		return true
	case <-time.After(d):
		return false
	}
}

// 执行端自报的 runtime 租约必须能从环境变量读出来；调度器靠它识别 Colab。
func TestRuntimeLeaseFromEnv(t *testing.T) {
	t.Setenv("BRIDGE_RUNTIME_KIND", "colab")
	t.Setenv("BRIDGE_RUNTIME_ID", "lease-abc")
	t.Setenv("BRIDGE_LEASE_STATUS", "active")
	t.Setenv("BRIDGE_LEASE_EXPIRES_AT", "1795299999")
	t.Setenv("BRIDGE_ACCELERATOR", "CPU")
	rt := runtimeLeaseFromEnv()
	if rt.Kind != "colab" || rt.ID != "lease-abc" || rt.Status != "active" ||
		rt.ExpiresAt != 1795299999 || rt.Accelerator != "CPU" {
		t.Fatalf("runtimeLeaseFromEnv = %+v", rt)
	}
}
