package sched

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

func testPolicy() Policy {
	p := DefaultPolicy()
	p.Mode = ModeEnforce
	// 旧行为夹具显式固定保守参数；不依赖 DefaultPolicy 的自设上限。
	p.Local.AgentCostMB = map[string]int64{"claude": 450, "pi": 80, "codex": 120, "default": 300}
	p.Local.AdapterCostMB = map[string]int64{"claude": 120, "pi": 60, "codex": 64, "default": 100}
	p.Remote.EstMB = map[string]int64{"claude": 300, "pi": 200, "qoder": 410, "codex": 120, "default": 300}
	p.Local.MemReserveMB = 300
	p.Local.SafetyMB = 200
	p.Local.MaxLocalCLI = 1
	p.Local.MaxLocalAdapters = 8
	p.Local.PressureFullLimit = 10
	p.Local.ResumeCostMB = 180
	p.Local.ResumeSafetyMB = 32
	p.Remote.MemReserveMB = 512
	p.Remote.Safety = 1.3
	p.Remote.MaxLoadPerCPU = 1.0
	p.Affinity.TTLHours = 168
	p.Affinity.MaxEntries = 2000
	p.Affinity.WaitS = 15
	for _, cp := range []*ColabPolicy{&p.Colab, &p.Kaggle, &p.ModelScope} {
		cp.ReserveSlots = 1
		cp.MaxLoadPerCPU = 1.0
		cp.MaxMemUsedPct = 85
	}
	return p
}

func testUsage(headroom, working, cli, adapters int64) LocalUsage {
	return LocalUsage{
		// Unknown 为空 => 视为"读到了 cgroup"，High = working+headroom 才是有效约束。
		Cgroup:       sysprobe.CgroupStats{WorkingMB: working, HighMB: working + headroom},
		MemAvailMB:   0, // 0 = 不参与，只测 cgroup
		CPU:          2,
		Load1:        0.1,
		CLICount:     int(cli),
		AdapterCount: int(adapters),
	}
}

func testCandidate(name string, memAvail, memHigh, memWorking int64) Candidate {
	return Candidate{
		Name:         name,
		Healthy:      true,
		CanSession:   true,
		CanAgent:     true,
		Priority:     100,
		MemTotalMB:   3700,
		MemAvailMB:   memAvail,
		MemHighMB:    memHigh,
		MemWorkingMB: memWorking,
		// 明确给出数字的用例都视作"执行端读到了 cgroup"；只有
		// CgroupKnown=false 才表示读不到、跳过 cgroup 闸。
		CgroupKnown: true,
		CPU:         2,
		Load1:       0.2,
		Sessions:    1,
		MaxSessions: 6,
	}
}

func newTestManager(t *testing.T, p Policy, u LocalUsage) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "leases.json")
	// 隔离真实状态：测试永远不能读写 $HOME 下的 affinity.json。
	t.Setenv("BRIDGE_AFFINITY", filepath.Join(dir, "affinity.json"))
	// 同理隔离 Colab 租约/排空/冷却状态。
	t.Setenv("BRIDGE_COLAB_LEASE", filepath.Join(dir, "colab-lease.json"))
	t.Setenv("BRIDGE_COLAB_CONTROL", filepath.Join(dir, "colab-control.json"))
	t.Setenv("BRIDGE_COLAB_HEALTH", filepath.Join(dir, "colab-health.json"))
	// 多源租约视图：kaggle/modelscope 的默认路径也要隔离，避免读到宿主状态。
	t.Setenv("BRIDGE_KAGGLE_LEASE", filepath.Join(dir, "kaggle-lease.json"))
	t.Setenv("BRIDGE_MODELSCOPE_LEASE", filepath.Join(dir, "modelscope-lease.json"))
	// 隔离 relay 死亡标记（ROOTFIX-L2）：测试不能读到宿主真实状态。
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(dir, "executor-dead.json"))
	m := NewManager(p, OpenStore(path))
	m.Usage = func() LocalUsage { return u }
	return m, path
}

func readLeases(t *testing.T, path string) leasesFile {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return leasesFile{Leases: map[string]Lease{}}
		}
		t.Fatal(err)
	}
	var lf leasesFile
	if err := json.Unmarshal(raw, &lf); err != nil {
		t.Fatal(err)
	}
	if lf.Leases == nil {
		lf.Leases = map[string]Lease{}
	}
	return lf
}

func TestDecideClaudeLocalFirst(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	d, err := m.Decide(Request{Key: "sid:a", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal || d.Backend != "local" {
		t.Fatalf("mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	lf := readLeases(t, path)
	if len(lf.Leases) != 1 || lf.Leases["sid:a"].Mode != "local" {
		t.Fatalf("leases=%+v", lf.Leases)
	}
}

func TestDecideLocalFullSpillsRemote(t *testing.T) {
	p := testPolicy()
	p.Local.MaxLocalCLI = 1
	m, path := newTestManager(t, p, testUsage(800, 400, 1, 1)) // 已经有一个本地 CLI
	d, err := m.Decide(Request{Key: "sid:b", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" {
		t.Fatalf("mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	lf := readLeases(t, path)
	if lf.Leases["sid:b"].Mode != "remote" || lf.Leases["sid:b"].EstLocalMB != 120 {
		t.Fatalf("lease=%+v", lf.Leases["sid:b"])
	}
}

func TestDecidePiRemoteFirst(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	d, err := m.Decide(Request{Key: "cwd:/work", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" {
		t.Fatalf("mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
}

func TestDecidePinLocalFullQueues(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(200, 1000, 1, 1)) // 本地只剩 200MB
	d, err := m.Decide(Request{Key: "sid:c", Agent: "claude", Pin: "local", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if len(readLeases(t, path).Leases) != 0 {
		t.Fatal("queue 不应写租约")
	}
}

func TestDecideNoExecutorOverflowsLocal(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(200, 1000, 1, 1))
	d, err := m.Decide(Request{Key: "sid:d", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal || d.Reason != "no executor overflow" {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if _, ok := readLeases(t, path).Leases["sid:d"]; !ok {
		t.Fatal("应写租约")
	}
}

func TestDecideObserveDoesNotWrite(t *testing.T) {
	p := testPolicy()
	p.Mode = ModeObserve
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	d, err := m.Decide(Request{Key: "sid:e", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionObserve || d.PredictedMode != DecisionLocal {
		t.Fatalf("mode=%s predicted=%s", d.Mode, d.PredictedMode)
	}
	if len(readLeases(t, path).Leases) != 0 {
		t.Fatal("observe 不应写租约")
	}
}

func TestDecideAffinityReturnsToSameBackend(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	err := m.Store.Update(func(lf *leasesFile) error {
		lf.Leases["sid:f"] = Lease{
			Key: "sid:f", Agent: "pi", Mode: "remote", Backend: "agent",
			PID: os.Getpid(), StartTicks: SelfStartTicks(),
			CreatedAt: time.Now().Unix(),
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.Decide(Request{Key: "sid:f", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" || d.Reason != "affinity:remote" {
		t.Fatalf("mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	if len(readLeases(t, path).Leases) != 1 {
		t.Fatal("affinity 不应新增租约")
	}
}

func TestDecideAffinityBackendDownQueues(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	err := m.Store.Update(func(lf *leasesFile) error {
		lf.Leases["sid:g"] = Lease{
			Key: "sid:g", Agent: "pi", Mode: "remote", Backend: "agent",
			PID: os.Getpid(), StartTicks: SelfStartTicks(),
			CreatedAt: time.Now().Unix(),
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.Decide(Request{Key: "sid:g", Agent: "pi", RemoteCapable: true,
		Candidates: nil})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
}

func TestDecideRemoteCandidateNeedsCgroupHeadroom(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	// 执行端 cgroup 只剩 100MB，不能接一个 300MB 的 claude。
	c := testCandidate("agent", 2600, 1000, 900)
	d, err := m.Decide(Request{Key: "sid:h", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{c}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("应该回落本地，mode=%s reason=%s", d.Mode, d.Reason)
	}
}

func TestDecideAdapterCountDoesNotBlock(t *testing.T) {
	// 2026-11-24 改：adapter 预算只看内存，不再按个数限制。
	// 8 个 adapter、余量充足时不应排队——11-24 事故里 6 个远端会话
	// （每个 acp-remote 实际 RSS 约 3MB）就把上限 4 顶满，堵死了内置会话。
	p := testPolicy()
	p.Local.MaxLocalAdapters = 2
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 8))
	d, err := m.Decide(Request{Key: "sid:i", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("adapter 再多、内存够就应本地跑，mode=%s reason=%s", d.Mode, d.Reason)
	}
	if d.LocalAdapters != 8 {
		t.Fatalf("adapter 数应如实观测到，adapters=%d", d.LocalAdapters)
	}
}

func TestDecideAdapterHeadroomBlocksRemote(t *testing.T) {
	// 余量不够放 adapter 时仍应排队，且原因里要带余量数字。
	p := testPolicy()
	p.Local.MaxLocalAdapters = 2
	m, _ := newTestManager(t, p, testUsage(100, 1200, 0, 8))
	d, err := m.Decide(Request{Key: "sid:i2", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || !strings.Contains(d.Reason, "余量不足") {
		t.Fatalf("余量不足应排队并报余量：mode=%s reason=%s", d.Mode, d.Reason)
	}
	if why := d.Rejected["agent"]; !strings.HasPrefix(why, "local adapter budget") || !strings.Contains(why, "headroom 100MB") {
		t.Fatalf("拒绝原因应为 adapter 预算并带余量数字，实际 %q", why)
	}
}

func TestConcurrentLocalSlotOnlyOneWins(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	cands := []Candidate{testCandidate("agent", 100, 1000, 950)} // 远端也不可用
	var wg sync.WaitGroup
	results := make([]string, 2)
	for i, key := range []string{"sid:x", "sid:y"} {
		wg.Add(1)
		go func(i int, key string) {
			defer wg.Done()
			d, err := m.Decide(Request{Key: key, Agent: "claude", RemoteCapable: true, Candidates: cands})
			if err != nil {
				results[i] = "err:" + err.Error()
				return
			}
			results[i] = d.Mode
		}(i, key)
	}
	wg.Wait()
	local := 0
	for _, r := range results {
		if r == DecisionLocal {
			local++
		}
	}
	if local != 1 {
		t.Fatalf("本地名额应只有一个，results=%v leases=%+v", results, readLeases(t, path).Leases)
	}
}

func TestReapDeadLease(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	err := m.Store.Update(func(lf *leasesFile) error {
		lf.Leases["sid:dead"] = Lease{Key: "sid:dead", Mode: "local", PID: 999999, CreatedAt: 1}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 触发一次决策，reap 应清掉死租约。
	if _, err := m.Decide(Request{Key: "sid:new", Agent: "claude", RemoteCapable: false}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readLeases(t, path).Leases["sid:dead"]; ok {
		t.Fatal("死租约没有被回收")
	}
}

func TestLoadPolicyPartialKeepsDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sched.json")
	if err := os.WriteFile(path, []byte(`{"mode":"enforce","local":{"max_local_cli":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != ModeEnforce || p.Local.MaxLocalCLI != 2 {
		t.Fatalf("policy=%+v", p)
	}
	if p.Local.AgentCostMB["claude"] != 0 || p.Remote.EstMB["claude"] != 0 {
		t.Fatalf("未配置时不应预置成本估算: %+v", p)
	}
	if p.Remote.Safety != 1.0 || p.Remote.QueueWaitS != 30 {
		t.Fatalf("运行默认值丢失: %+v", p)
	}
}

func TestLoadPolicyWithStatus(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name      string
		path      string
		body      string
		wantKnown bool
		wantValue bool
		wantErr   bool
	}{
		{name: "missing", path: filepath.Join(dir, "missing.json")},
		{name: "explicit false", path: filepath.Join(dir, "false.json"), body: `{"floor":{"include_leased_pools":false}}`, wantKnown: true},
		{name: "explicit true", path: filepath.Join(dir, "true.json"), body: `{"floor":{"include_leased_pools":true}}`, wantKnown: true, wantValue: true},
		{name: "corrupt", path: filepath.Join(dir, "corrupt.json"), body: `{`, wantErr: true},
		{name: "unreadable", path: dir, wantErr: true},
		{name: "field omitted", path: filepath.Join(dir, "omitted.json"), body: `{"mode":"observe"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.body != "" {
				if err := os.WriteFile(tt.path, []byte(tt.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p, known, err := LoadPolicyWithStatus(tt.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if known != tt.wantKnown {
				t.Fatalf("known = %v, want %v (policy=%+v)", known, tt.wantKnown, p)
			}
			if p.Floor.IncludesLeasedPools() != tt.wantValue && !tt.wantErr {
				t.Fatalf("include_leased_pools = %v, want %v", p.Floor.IncludesLeasedPools(), tt.wantValue)
			}
		})
	}
}

func TestProcClassify(t *testing.T) {
	cli := []string{"/home/collin/.codeg/npm-global/lib/node_modules/@agentclientprotocol/claude-agent-acp/node_modules/@anthropic-ai/claude-agent-sdk-linux-x64/claude", "--output-format", "stream-json"}
	if isAdapterArgv(cli) {
		t.Fatal("claude CLI 的路径含 claude-agent-acp，不能误判成 adapter")
	}
	if !isAgentCLI(cli[0]) {
		t.Fatal("claude CLI 应被识别")
	}
	if !isAdapterArgv([]string{"node", "/home/collin/.codeg/npm-global/bin/claude-agent-acp"}) {
		t.Fatal("claude-agent-acp 应被识别为 adapter")
	}
	if !isAdapterArgv([]string{"node", "/usr/bin/pi-acp"}) {
		t.Fatal("pi-acp 应被识别为 adapter")
	}
	if !isShimArgv([]string{"/home/collin/.local/bin/bridge", "--mode", "rpc"}) {
		t.Fatal("bridge --mode rpc 应被识别为 shim")
	}
	if !isShimArgv([]string{"/home/collin/.local/bin/bridge", "shim", "--", "x"}) {
		t.Fatal("bridge shim 应被识别为 shim")
	}
	if isShimArgv([]string{"/home/collin/.local/bin/bridge", "dash"}) {
		t.Fatal("dash 不是 shim")
	}
}

func TestSetBackendUpdatesLease(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	d, err := m.Decide(Request{Key: "sid:z", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil || d.Mode != DecisionLocal {
		t.Fatalf("decision=%+v err=%v", d, err)
	}
	if err := m.SetBackend("sid:z", "agent", "remote"); err != nil {
		t.Fatal(err)
	}
	l := readLeases(t, path).Leases["sid:z"]
	if l.Backend != "agent" || l.Mode != "remote" {
		t.Fatalf("lease=%+v", l)
	}
	if err := m.SetLocal("sid:z"); err != nil {
		t.Fatal(err)
	}
	l = readLeases(t, path).Leases["sid:z"]
	if l.Backend != "local" || l.Mode != "local" {
		t.Fatalf("lease=%+v", l)
	}
}

func TestResumeAllowedByMemoryNotCLICap(t *testing.T) {
	p := testPolicy()
	// 已经 3 个本地 CLI（超过 max=1），但余量够一个恢复 CLI 的增量。
	m, _ := newTestManager(t, p, testUsage(231, 800, 3, 4))
	cands := []Candidate{testCandidate("agent", 2600, 1800, 500)}
	d, err := m.Decide(Request{Key: "sid:resume", Agent: "claude", Resume: true,
		RemoteCapable: false, Candidates: cands})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("resume 应本地起，mode=%s reason=%s", d.Mode, d.Reason)
	}
	// 同一份画像下，新会话仍然被本地名额挡住。
	d2, err := m.Decide(Request{Key: "sid:new", Agent: "claude", RemoteCapable: false, Candidates: cands})
	if err != nil {
		t.Fatal(err)
	}
	if d2.Mode == DecisionLocal {
		t.Fatalf("新会话不应绕过本地名额")
	}
}

// TestDecidePiDoesNotConsumeClaudeSlot 锁住"名额按 agent 分开算"。
// 现场事故：两个 pi 会话把 max_local_cli=1 吃满，导致 pin:local 的 claude
// 会话永远排不上，最终以退出码 1 结束，ACP 只看到 "process exited with code 1"。
func TestDecidePiDoesNotConsumeClaudeSlot(t *testing.T) {
	p := testPolicy()
	u := testUsage(800, 400, 2, 2)
	u.CLIByAgent = map[string]int{"pi": 2} // 两个 pi，零个 claude
	m, _ := newTestManager(t, p, u)
	d, err := m.Decide(Request{Key: "sid:pi-slot", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("pi 会话不该占 claude 名额：mode=%s reason=%s cli=%d", d.Mode, d.Reason, d.LocalCLICount)
	}
	if d.LocalCLICount != 0 {
		t.Fatalf("claude 的本地 CLI 计数应为 0，实际 %d", d.LocalCLICount)
	}
}

// TestCLIForFallback 扫描结果没有分类信息时退回总数（宁可严，不放飞名额）。
func TestCLIForFallback(t *testing.T) {
	u := LocalUsage{CLICount: 3}
	if got := u.CLIFor("claude"); got != 3 {
		t.Fatalf("无分类信息应退回总数，实际 %d", got)
	}
	u.CLIByAgent = map[string]int{"pi": 3}
	if got := u.CLIFor("claude"); got != 0 {
		t.Fatalf("有分类信息应按类别，实际 %d", got)
	}
}

// TestDecidePinLocalOverflowsWithinMax pin:local 名额不足但未过硬上限 → 本地放行。
func TestDecidePinLocalOverflowsWithinMax(t *testing.T) {
	p := testPolicy()
	u := testUsage(200, 1000, 1, 1) // 本地只剩 200MB，名额也满了
	u.Cgroup.CurrentMB = 1000
	u.Cgroup.MaxMB = 1600 // 1000 + 450 <= 1600
	m, path := newTestManager(t, p, u)
	d, err := m.Decide(Request{Key: "sid:overflow", Agent: "claude", Pin: "local", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal || d.Backend != "local" {
		t.Fatalf("未过 max 时应本地放行：mode=%s reason=%s", d.Mode, d.Reason)
	}
	if l, ok := readLeases(t, path).Leases["sid:overflow"]; !ok || l.Mode != "local" {
		t.Fatalf("应写本地租约：%+v", l)
	}
}

// TestDecidePinLocalQueuesOverMax 越过硬上限仍然排队：宁可不跑，也不要 OOM。
func TestDecidePinLocalQueuesOverMax(t *testing.T) {
	p := testPolicy()
	u := testUsage(200, 1000, 1, 1)
	u.Cgroup.CurrentMB = 1400
	u.Cgroup.MaxMB = 1600 // 1400 + 450 > 1600
	m, path := newTestManager(t, p, u)
	d, err := m.Decide(Request{Key: "sid:overmax", Agent: "claude", Pin: "local", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("超 max 应排队：mode=%s reason=%s", d.Mode, d.Reason)
	}
	if len(readLeases(t, path).Leases) != 0 {
		t.Fatal("queue 不应写租约")
	}
}

// TestDecidePinLocalOverflowDisabled 关掉开关后回到旧行为。
func TestDecidePinLocalOverflowDisabled(t *testing.T) {
	p := testPolicy()
	p.Local.PinOverflowMax = boolPtr(false)
	u := testUsage(200, 1000, 1, 1)
	u.Cgroup.CurrentMB = 1000
	u.Cgroup.MaxMB = 1600
	m, _ := newTestManager(t, p, u)
	d, err := m.Decide(Request{Key: "sid:off", Agent: "claude", Pin: "local", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("关闭后应排队：mode=%s reason=%s", d.Mode, d.Reason)
	}
}

// TestAgentCLIClass 分类必须能区分 claude 与 pi：否则名额串用。
func TestAgentCLIClass(t *testing.T) {
	cases := map[string]string{
		"claude":                               "claude",
		"/usr/local/bin/claude":                "claude",
		"/opt/bridge/bin/claude-real":          "claude",
		"pi":                                   "pi",
		"/usr/local/bin/pi":                    "pi",
		"node":                                 "",
		"bridge":                               "",
		"/home/x/.codeg/npm-global/bin/pi-acp": "",
		"/home/x/node_modules/@anthropic-ai/claude-agent-sdk-linux-x64/claude": "claude",
	}
	for in, want := range cases {
		if got := agentCLIClass(in); got != want {
			t.Errorf("agentCLIClass(%q)=%q，期望 %q", in, got, want)
		}
	}
}

// TestQueueReasonNamesRealCause 排队原因必须能区分三种处境。
// 实战里 "local full, no spill" 曾经指向"本机内存连 adapter 都放不下"，
// 但读起来像是执行端没了，白白去查 relay。
func TestQueueReasonNamesRealCause(t *testing.T) {
	cands := []Candidate{testCandidate("agent", 2600, 1800, 500)}

	// A) adapter 预算不够：余量 70MB < 需 120MB
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(70, 1200, 0, 0))
	d, err := m.Decide(Request{Key: "cwd:/a", Agent: "claude", RemoteCapable: true, Candidates: cands})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || !strings.Contains(d.Reason, "adapter") {
		t.Fatalf("应指出 adapter 预算：mode=%s reason=%s", d.Mode, d.Reason)
	}
	// 关键：不能把「本机内存不够」错报成「没有执行端」。
	// 2026-11-23 事故后原因串带上了具体数字：光有 "local adapter budget"
	// 看不出是内存、名额还是 PSI 压力，排查会照错方向走。
	why := d.Rejected["agent"]
	if !strings.HasPrefix(why, "local adapter budget") {
		t.Fatalf("拒绝原因应为 adapter 预算，实际 %q", why)
	}
	if !strings.Contains(why, "headroom 70MB") {
		t.Fatalf("拒绝原因应带上内存余量数字，实际 %q", why)
	}
	// 措辞也要跟上：不能写成"执行端 agent 不可用"，否则读起来像 relay/执行端挂了。
	if strings.Contains(d.Reason, "执行端 agent 不可用") {
		t.Fatalf("本机 adapter 预算不足不应说成执行端不可用：%s", d.Reason)
	}
	if !strings.Contains(d.Reason, "远端 agent 同样进不去") {
		t.Fatalf("应说明远端也卡在本机 adapter 预算上：%s", d.Reason)
	}

	// B) 本地名额满、执行端健康 → 直接 spill（不排队）
	m2, _ := newTestManager(t, p, testUsage(800, 400, 1, 1))
	d2, err := m2.Decide(Request{Key: "cwd:/b", Agent: "claude", RemoteCapable: true, Candidates: cands})
	if err != nil {
		t.Fatal(err)
	}
	if d2.Mode != DecisionRemote {
		t.Fatalf("本地满但执行端可用应上远端：mode=%s reason=%s", d2.Mode, d2.Reason)
	}

	// A2) 余量够但 PSI 压力过高：必须点名"压力"，不能报成"余量不足"。
	u := testUsage(800, 400, 0, 0)
	u.Cgroup.PressureFull10 = 42
	mA2, _ := newTestManager(t, p, u)
	dA2, err := mA2.Decide(Request{Key: "cwd:/a2", Agent: "claude", RemoteCapable: true, Candidates: cands})
	if err != nil {
		t.Fatal(err)
	}
	if dA2.Mode != DecisionQueue || !strings.Contains(dA2.Reason, "压力") {
		t.Fatalf("应指出内存压力：mode=%s reason=%s", dA2.Mode, dA2.Reason)
	}

	// C) 本地满 + 执行端不健康 → 原因里要点名后端和理由
	cands2 := []Candidate{testCandidate("agent", 2600, 1800, 500)}
	cands2[0].Healthy = false
	m3, _ := newTestManager(t, p, testUsage(800, 400, 1, 1))
	d3, err := m3.Decide(Request{Key: "cwd:/c", Agent: "claude", RemoteCapable: true, Candidates: cands2})
	if err != nil {
		t.Fatal(err)
	}
	if d3.Mode != DecisionQueue {
		t.Fatalf("执行端不健康应排队：mode=%s reason=%s", d3.Mode, d3.Reason)
	}
	if !strings.Contains(d3.Reason, "agent") || !strings.Contains(d3.Reason, "unhealthy") {
		t.Fatalf("排队原因应点名后端：%s", d3.Reason)
	}

	// D) 本地 CLI 数没满、只是内存不够：必须报余量，不能报成“名额 0/1 已满”。
	// 候选后端用不健康的（默认策略下 claude 会溢出到健康的远端，就走不到排队原因）。
	m4, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	d4, err := m4.Decide(Request{Key: "cwd:/d", Agent: "claude", RemoteCapable: true, Candidates: cands2})
	if err != nil {
		t.Fatal(err)
	}
	if d4.Mode != DecisionQueue || !strings.Contains(d4.Reason, "余量不足") || !strings.Contains(d4.Reason, "需 650MB") {
		t.Fatalf("内存不够应排队并报余量：mode=%s reason=%s", d4.Mode, d4.Reason)
	}
	if strings.Contains(d4.Reason, "名额") {
		t.Fatalf("内存不够不能报成名额已满：%s", d4.Reason)
	}
}

// TestRememberBackendAcceptsCwdKey：claude 新会话启动前没有 sid，
// 只能先按 cwd 记住落点；拒绝 cwd 键等于远端会话永远无法被恢复。
func TestRememberBackendAcceptsCwdKey(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	for _, key := range []string{"cwd:/work/a", "sid:abc"} {
		if err := m.RememberBackend(key, "agent"); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		// 调度侧（AffinityFor）只认 sid:，cwd: 只用于 resume 兜底反查。
		if a, ok := m.RecordedBackend(key); !ok || a.Backend != "agent" {
			t.Fatalf("%s 未写入落点：%+v ok=%v", key, a, ok)
		}
	}
	if _, ok := m.AffinityFor("cwd:/work/a"); ok {
		t.Fatal("调度侧不应把 cwd 键当会话亲和（会按目录钉死新会话）")
	}
	// 本地不作为落点记录：否则回本地一次就永久覆盖远端落点。
	if err := m.RememberBackend("cwd:/work/b", "local"); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.RecordedBackend("cwd:/work/b"); ok {
		t.Fatal("local 不应写入亲和")
	}
}

func TestDecideStateQueuedReason(t *testing.T) {
	// 拆分后 remote-first / local-first 共用的排队结论：余量不足时原因里
	// 必须带 adapter 需量与剩余量，且远端候选的拒绝原因要单独措辞。
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 2))
	s := &decideState{
		m: m, pol: p, cls: "claude",
		cliCount: 1, headroom: 100, adapterCost: 120,
		adapterFits: false, localFits: false,
		req: Request{Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}},
	}
	s.d.Rejected = map[string]string{"agent": "local adapter budget: headroom 100MB < need 184MB"}
	d := s.queued()
	if d.Mode != DecisionQueue {
		t.Fatalf("mode 应为 queue，实际 %s", d.Mode)
	}
	if !strings.Contains(d.Reason, "余量不足") || !strings.Contains(d.Reason, "只剩 100MB") {
		t.Fatalf("排队原因应写明余量不足与数字，实际 %q", d.Reason)
	}
	if !strings.Contains(d.Reason, "远端 agent 同样进不去") {
		t.Fatalf("adapter 预算不足时不应写成“执行端不可用”，实际 %q", d.Reason)
	}
}

// —— waitReason 只读可解释化（B §3.1，Tier 1 1-2，2026-11-27）——
// 约定：Reason 中文串与 Rejected 自由文本与改前逐字一致（基线见当日的
// probe_baseline 探针输出）；只追加 WaitReason/WaitSeconds/RejectedCode。

func testColabCandidate(t *testing.T, now time.Time, leaseLeft time.Duration) Candidate {
	t.Helper()
	c := testCandidate("colab", 9621, 11600, 2673)
	c.Kind = "colab"
	c.RuntimeKind = "colab"
	c.LeaseStatus = "active"
	c.LeaseExpiresAt = now.Add(leaseLeft).Unix()
	c.MaxSessions = 29 // P0-2 已钉死：live 计算值，非配置
	return c
}

// TestWaitReasonLocalHeadroomClaude ①：本机 headroom 不足放 claude →
// resource_pressure_mem；Reason 与改前逐字一致。
func TestWaitReasonLocalHeadroomClaude(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	c := testCandidate("agent", 2600, 1800, 500)
	c.Healthy = false
	d, err := m.Decide(Request{Key: "cwd:/w1", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{c}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if d.WaitReason != WaitReasonResourcePressureMem {
		t.Fatalf("WaitReason=%q，期望 %q", d.WaitReason, WaitReasonResourcePressureMem)
	}
	if d.WaitSeconds != 30 {
		t.Fatalf("WaitSeconds=%d，期望 30", d.WaitSeconds)
	}
	if got := m.WaitFor(d); got != 30*time.Second {
		t.Fatalf("WaitFor=%s，期望 30s", got)
	}
	wantReason := "local full（本机内存余量不足：本地 claude 需 650MB，只剩 500MB）；执行端 agent 不可用：unhealthy"
	if d.Reason != wantReason {
		t.Fatalf("Reason 改前逐字应为 %q，实际 %q", wantReason, d.Reason)
	}
	if d.RejectedCode["agent"] != WaitReasonBackendUnhealthy {
		t.Fatalf("RejectedCode[agent]=%q，期望 %q", d.RejectedCode["agent"], WaitReasonBackendUnhealthy)
	}
	if d.Rejected["agent"] != "unhealthy" {
		t.Fatalf("Rejected 自由文本应逐字保留，实际 %q", d.Rejected["agent"])
	}
}

// TestWaitReasonColabCooldown ②：Colab 冷却中 → cooldown（带剩余秒）。
// 优先级：本地内存码先于冷却码，所以 Decision.WaitReason 仍是
// resource_pressure_mem；冷却码进 RejectedCode["colab"] 与 ColabAdmission.Code。
func TestWaitReasonColabCooldown(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	c := testColabCandidate(t, now, 2*time.Hour)
	m.Colab.Health["colab"] = ColabHealth{ConsecutiveFailures: 2, CooldownUntil: now.Add(120 * time.Second).Unix()}
	d, err := m.Decide(Request{Key: "cwd:/w2", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{c}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if d.RejectedCode["colab"] != WaitReasonCooldown {
		t.Fatalf("RejectedCode[colab]=%q，期望 %q", d.RejectedCode["colab"], WaitReasonCooldown)
	}
	if d.WaitReason != WaitReasonResourcePressureMem {
		t.Fatalf("本地内存码应优先于冷却码，WaitReason=%q", d.WaitReason)
	}
	wantReason := "local full（本机内存余量不足：本地 claude 需 650MB，只剩 500MB）；执行端 colab 不可用：colab cooldown: 2m0s left"
	if d.Reason != wantReason {
		t.Fatalf("Reason 改前逐字应为 %q，实际 %q", wantReason, d.Reason)
	}
	if d.Rejected["colab"] != "colab cooldown: 2m0s left" {
		t.Fatalf("Rejected 自由文本应逐字保留，实际 %q", d.Rejected["colab"])
	}
	adm := m.ColabAdmission(c, now)
	if adm.Admitted || adm.Code != WaitReasonCooldown {
		t.Fatalf("ColabAdmission 应拒且码为 cooldown：%+v", adm)
	}
}

// TestWaitReasonLeaseExpiring ③：租约剩余 600s（<900s）→ lease_expiring。
func TestWaitReasonLeaseExpiring(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	c := testColabCandidate(t, now, 600*time.Second)
	d, err := m.Decide(Request{Key: "cwd:/w3", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{c}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if d.RejectedCode["colab"] != WaitReasonLeaseExpiring {
		t.Fatalf("RejectedCode[colab]=%q，期望 %q", d.RejectedCode["colab"], WaitReasonLeaseExpiring)
	}
	wantReason := "local full（本机内存余量不足：本地 claude 需 650MB，只剩 500MB）；执行端 colab 不可用：colab lease expiring: 10m0s left < 15m0s"
	if d.Reason != wantReason {
		t.Fatalf("Reason 改前逐字应为 %q，实际 %q", wantReason, d.Reason)
	}
	if d.Rejected["colab"] != "colab lease expiring: 10m0s left < 15m0s" {
		t.Fatalf("Rejected 自由文本应逐字保留，实际 %q", d.Rejected["colab"])
	}
	adm := m.ColabAdmission(c, now)
	if adm.Admitted || adm.Code != WaitReasonLeaseExpiring {
		t.Fatalf("ColabAdmission 应拒且码为 lease_expiring：%+v", adm)
	}
}

// TestWaitReasonLocalSlotsFull ④：本地名额满 → execution_slot；Reason 逐字一致。
func TestWaitReasonLocalSlotsFull(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 1, 1))
	c := testCandidate("agent", 2600, 1800, 500)
	c.Healthy = false
	d, err := m.Decide(Request{Key: "cwd:/w4", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{c}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if d.WaitReason != WaitReasonExecutionSlot {
		t.Fatalf("WaitReason=%q，期望 %q", d.WaitReason, WaitReasonExecutionSlot)
	}
	if d.WaitSeconds != 30 {
		t.Fatalf("WaitSeconds=%d，期望 30", d.WaitSeconds)
	}
	wantReason := "local full（本地 claude 名额 1/1 已满，余量 800MB）；执行端 agent 不可用：unhealthy"
	if d.Reason != wantReason {
		t.Fatalf("Reason 改前逐字应为 %q，实际 %q", wantReason, d.Reason)
	}
}

// TestWaitReasonAffinityWait：活跃租约后端离线 → affinity_wait，15s。
func TestWaitReasonAffinityWait(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	if err := m.Store.Update(func(lf *leasesFile) error {
		lf.Leases["sid:gw"] = Lease{
			Key: "sid:gw", Agent: "pi", Mode: "remote", Backend: "agent",
			PID: os.Getpid(), StartTicks: SelfStartTicks(),
			CreatedAt: time.Now().Unix(),
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err := m.Decide(Request{Key: "sid:gw", Agent: "pi", RemoteCapable: true,
		Candidates: nil, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if d.WaitReason != WaitReasonAffinityWait {
		t.Fatalf("WaitReason=%q，期望 %q", d.WaitReason, WaitReasonAffinityWait)
	}
	if d.WaitSeconds != 15 {
		t.Fatalf("WaitSeconds=%d，期望 15", d.WaitSeconds)
	}
	if got := m.WaitFor(d); got != 15*time.Second {
		t.Fatalf("WaitFor=%s，期望 15s", got)
	}
	if d.Reason != "affinity backend unavailable" {
		t.Fatalf("Reason 改前逐字应为 %q，实际 %q", "affinity backend unavailable", d.Reason)
	}
}

// TestRemoteFitsCodes：remoteFits 五种失败拆开，只拆返回值、不改阈值。
func TestRemoteFitsCodes(t *testing.T) {
	p := testPolicy()
	cases := []struct {
		name string
		mut  func(*Candidate)
		want string
	}{
		{"mem_host", func(c *Candidate) { c.MemAvailMB = 100 }, "mem_host"},
		{"mem_cgroup", func(c *Candidate) {
			c.MemAvailMB = 5000
			c.MemHighMB = 1000
			c.MemWorkingMB = 900
		}, "mem_cgroup"},
		{"load", func(c *Candidate) { c.Load1 = 4.0 }, "load"},
		{"slots", func(c *Candidate) { c.Sessions = 6 }, "slots"},
		{"psi", func(c *Candidate) { c.PressureFull10 = 42 }, "psi"},
	}
	for _, tc := range cases {
		c := testCandidate("agent", 2600, 1800, 500)
		tc.mut(&c)
		ok, code := remoteFits(c, 300, p)
		if ok || code != tc.want {
			t.Errorf("%s：remoteFits=(%v,%q)，期望 (false,%q)", tc.name, ok, code, tc.want)
		}
	}
	c := testCandidate("agent", 2600, 1800, 500)
	if ok, code := remoteFits(c, 300, p); !ok || code != "" {
		t.Errorf("通过时应为 (true,\"\")，实际 (%v,%q)", ok, code)
	}
	// 映射表（B §3.3）。
	mapCases := map[string]string{
		"mem_host":   WaitReasonResourcePressureMem,
		"mem_cgroup": WaitReasonResourcePressureMem,
		"load":       WaitReasonResourcePressureCPU,
		"slots":      WaitReasonExecutionSlot,
		"psi":        WaitReasonResourcePressurePsi,
	}
	for in, want := range mapCases {
		if got := remoteFitsCode(in); got != want {
			t.Errorf("remoteFitsCode(%q)=%q，期望 %q", in, got, want)
		}
	}
}

// TestQueueWaitSeconds：等待时长与原因绑定（B §3.1）。
func TestQueueWaitSeconds(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(500, 400, 0, 0))
	c := testColabCandidate(t, now, 2*time.Hour)
	s := &decideState{m: m, pol: p, now: now, req: Request{Candidates: []Candidate{c}}}

	// cooldown 120s → 120s；900s → 封顶 300s。
	m.Colab.Health["colab"] = ColabHealth{ConsecutiveFailures: 2, CooldownUntil: now.Add(120 * time.Second).Unix()}
	if got := s.queueWaitSeconds(WaitReasonCooldown); got != 120 {
		t.Fatalf("冷却剩 120s 应等 120s，实际 %d", got)
	}
	m.Colab.Health["colab"] = ColabHealth{ConsecutiveFailures: 3, CooldownUntil: now.Add(900 * time.Second).Unix()}
	if got := s.queueWaitSeconds(WaitReasonCooldown); got != 300 {
		t.Fatalf("冷却剩 900s 应封顶 300s，实际 %d", got)
	}
	// lease_expiring/draining 且 warm 未就绪 → 60s（warm 无预计就绪时间字段）。
	if got := s.queueWaitSeconds(WaitReasonLeaseExpiring); got != 60 {
		t.Fatalf("临期且 warm 未就绪应等 60s，实际 %d", got)
	}
	if got := s.queueWaitSeconds(WaitReasonLeaseDraining); got != 60 {
		t.Fatalf("排空且 warm 未就绪应等 60s，实际 %d", got)
	}
	// affinity → 15s；其余 → 30s。
	if got := s.queueWaitSeconds(WaitReasonAffinityWait); got != 15 {
		t.Fatalf("affinity 应等 15s，实际 %d", got)
	}
	if got := s.queueWaitSeconds(WaitReasonResourcePressureMem); got != 30 {
		t.Fatalf("普通排队应等 30s，实际 %d", got)
	}
}

// TestWaitForReadsWaitSeconds：WaitFor 优先读 WaitSeconds；没带的旧决策
// 仍按老规则（affinity 15s、其余 30s），调用方现造的 Decision 不被缩短成 0。
func TestWaitForReadsWaitSeconds(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	if got := m.WaitFor(Decision{Mode: DecisionQueue, WaitReason: WaitReasonCooldown, WaitSeconds: 120}); got != 120*time.Second {
		t.Fatalf("带 WaitSeconds=120 应返回 120s，实际 %s", got)
	}
	if got := m.WaitFor(Decision{Mode: DecisionQueue}); got != 30*time.Second {
		t.Fatalf("旧决策应返回 30s，实际 %s", got)
	}
	if got := m.WaitFor(Decision{Mode: DecisionQueue, Reason: "affinity:backend offline"}); got != 15*time.Second {
		t.Fatalf("affinity 旧决策应返回 15s，实际 %s", got)
	}
}

// TestWaitReasonPinLocalFull：pin:local 排队也带码（本地内存）。
func TestWaitReasonPinLocalFull(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(200, 1000, 1, 1))
	d, err := m.Decide(Request{Key: "sid:wp", Agent: "claude", Pin: "local", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if d.WaitReason != WaitReasonResourcePressureMem {
		t.Fatalf("WaitReason=%q，期望 %q", d.WaitReason, WaitReasonResourcePressureMem)
	}
	if d.Reason != "pin:local local full" {
		t.Fatalf("Reason 改前逐字应为 %q，实际 %q", "pin:local local full", d.Reason)
	}
}

// TestColabAdmissionCodes：Colab 准入各拒绝点的码（B §3.1）。
func TestColabAdmissionCodes(t *testing.T) {
	now := time.Now()
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	c := testColabCandidate(t, now, 2*time.Hour)

	adm := m.ColabAdmission(c, now)
	if !adm.Admitted || adm.Code != WaitReasonOK {
		t.Fatalf("准入通过时码应为 ok：%+v", adm)
	}
	m.Colab.Health["colab"] = ColabHealth{ConsecutiveFailures: 2, CooldownUntil: now.Add(120 * time.Second).Unix()}
	adm = m.ColabAdmission(c, now)
	if adm.Admitted || adm.Code != WaitReasonCooldown {
		t.Fatalf("冷却时码应为 cooldown：%+v", adm)
	}
	m.Colab.Health = map[string]ColabHealth{}
	expired := testColabCandidate(t, now, -10*time.Second)
	adm = m.ColabAdmission(expired, now)
	if adm.Admitted || adm.Code != WaitReasonLeaseExpired || !adm.Fatal {
		t.Fatalf("过期时码应为 lease_expired 且 fatal：%+v", adm)
	}
	expiring := testColabCandidate(t, now, 600*time.Second)
	adm = m.ColabAdmission(expiring, now)
	if adm.Admitted || adm.Code != WaitReasonLeaseExpiring {
		t.Fatalf("临期时码应为 lease_expiring：%+v", adm)
	}
	unknown := testColabCandidate(t, now, 2*time.Hour)
	unknown.LeaseStatus = ""
	adm = m.ColabAdmission(unknown, now)
	if adm.Admitted || adm.Code != WaitReasonLeaseUnknown || !adm.Fatal {
		t.Fatalf("租约未知时码应为 lease_unknown 且 fatal：%+v", adm)
	}
}
