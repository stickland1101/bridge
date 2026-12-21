package sched

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	testNow   = int64(1_000_000)
	testBtime = int64(990_000)
)

type fakeProc struct {
	PID        int
	PPID       int
	Comm       string
	Argv       []string
	Caller     string
	StartTicks uint64
	Cgroup     string
	UID        uint32
	Threads    []string // 仅 codeg-server 用
	IORead     uint64   // /proc/<pid>/io rchar，远端 adapter 观测用
	IOWrite    uint64   // /proc/<pid>/io wchar，远端 adapter 观测用
}

func fakeStatLine(pid int, comm string, ppid int, startTicks uint64) string {
	fields := make([]string, 20)
	fields[0] = "S"
	fields[1] = strconv.Itoa(ppid)
	for i := 2; i < 19; i++ {
		fields[i] = "0"
	}
	fields[19] = strconv.FormatUint(startTicks, 10)
	return fmt.Sprintf("%d (%s) %s\n", pid, comm, strings.Join(fields, " "))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFakeProc(t *testing.T, root string, p fakeProc) {
	t.Helper()
	if p.UID == 0 {
		// 必须与运行测试的用户一致：回收器只处理自己 uid 的进程。
		// 旧测试硬编码 1000，在 CI/容器（如 uid 10001）里会全部被判“非本人”而失败。
		p.UID = uint32(os.Geteuid())
	}
	if p.Cgroup == "" {
		p.Cgroup = DefaultReapCgroup
	}
	dir := filepath.Join(root, strconv.Itoa(p.PID))
	writeFile(t, filepath.Join(dir, "comm"), p.Comm+"\n")
	argv := append([]string(nil), p.Argv...)
	writeFile(t, filepath.Join(dir, "cmdline"), strings.Join(argv, "\x00")+"\x00")
	env := ""
	if p.Caller != "" {
		env = reapCallerEnv + "=" + p.Caller + "\x00"
	}
	writeFile(t, filepath.Join(dir, "environ"), env)
	writeFile(t, filepath.Join(dir, "cgroup"), "0::/"+p.Cgroup+"\n")
	writeFile(t, filepath.Join(dir, "status"), fmt.Sprintf("Name:\t%s\nUid:\t%d\t%d\t%d\t%d\n", p.Comm, p.UID, p.UID, p.UID, p.UID))
	writeFile(t, filepath.Join(dir, "stat"), fakeStatLine(p.PID, p.Comm, p.PPID, p.StartTicks))
	writeFile(t, filepath.Join(dir, "io"), fmt.Sprintf("rchar: %d\nwchar: %d\n", p.IORead, p.IOWrite))
	if p.Threads != nil {
		taskDir := filepath.Join(dir, "task")
		if err := os.MkdirAll(taskDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i, name := range p.Threads {
			writeFile(t, filepath.Join(taskDir, strconv.Itoa(i+1), "comm"), name+"\n")
		}
	}
}

func newFakeProcRoot(t *testing.T, nowUnix int64, btime int64) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "stat"), fmt.Sprintf("cpu 0 0 0 0\nbtime %d\n", btime))
	return root
}

func ageTicks(nowUnix, btime int64, ageSec int64) uint64 {
	return uint64((nowUnix - btime - ageSec) * reapClockTicks)
}

func addCodeg(t *testing.T, root string, threads []string) fakeProc {
	t.Helper()
	if threads == nil {
		threads = []string{}
	}
	p := fakeProc{
		PID:     100,
		PPID:    1,
		Comm:    "codeg-server",
		Argv:    []string{"/usr/local/bin/codeg-server"},
		Threads: threads,
	}
	writeFakeProc(t, root, p)
	return p
}

func addAdapter(t *testing.T, root string, pid int, caller string, ageSec int64, threads []string) fakeProc {
	t.Helper()
	p := fakeProc{
		PID:        pid,
		PPID:       100,
		Comm:       "MainThread",
		Argv:       []string{"node", "/home/collin/.codeg/bin/claude-agent-acp"},
		Caller:     caller,
		StartTicks: ageTicks(testNow, testBtime, ageSec),
	}
	writeFakeProc(t, root, p)
	return p
}

func addCLI(t *testing.T, root string, pid, ppid int, caller string, ageSec int64) fakeProc {
	t.Helper()
	p := fakeProc{
		PID:        pid,
		PPID:       ppid,
		Comm:       "claude",
		Argv:       []string{"/home/collin/.codeg/bin/claude"},
		Caller:     caller,
		StartTicks: ageTicks(testNow, testBtime, ageSec),
	}
	writeFakeProc(t, root, p)
	return p
}

type fakeSignaler struct {
	root   string
	killed map[int][]syscall.Signal
	onTerm bool
}

func newFakeSignaler(root string) *fakeSignaler {
	return &fakeSignaler{root: root, killed: map[int][]syscall.Signal{}, onTerm: true}
}

func (f *fakeSignaler) Kill(pid int, sig syscall.Signal) error {
	f.killed[pid] = append(f.killed[pid], sig)
	if sig == syscall.SIGTERM && f.onTerm {
		_ = os.RemoveAll(filepath.Join(f.root, strconv.Itoa(pid)))
	}
	return nil
}

func baseReapConfig(root, state string, sig *fakeSignaler) ReapConfig {
	return ReapConfig{
		CgroupPath: DefaultReapCgroup,
		ProcRoot:   root,
		MinAge:     300 * time.Second,
		KeepNewest: 1,
		Scope:      ReapScopeWrapper,
		Grace:      0,
		Sigkill:    false,
		MaxKills:   20,
		StatePath:  state,
		Now:        time.Unix(testNow, 0),
		Signaler:   sig,
		SelfPID:    999,
	}
}

func TestReapKeepsActiveConnection(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "f614cc55-ab86-4c03-9393-ee931a16746f"
	addCodeg(t, root, []string{"acp-conn-f614cc"})
	addAdapter(t, root, 200, uuid, 900, nil)
	addCLI(t, root, 201, 200, uuid, 900)
	sig := newFakeSignaler(root)
	rep, err := ReapCodegAdapters(baseReapConfig(root, filepath.Join(root, "state.json"), sig))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Active != 1 || rep.Groups != 1 {
		t.Fatalf("active/groups = %d/%d, want 1/1; rep=%+v", rep.Active, rep.Groups, rep)
	}
	if len(sig.killed) != 0 {
		t.Fatalf("active session was killed: %v", sig.killed)
	}
}

func TestReapKillsAfterSeenActive(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	statePath := filepath.Join(root, "state.json")
	uuid := "f614cc55-ab86-4c03-9393-ee931a16746f"
	addCodeg(t, root, []string{"acp-conn-f614cc"})
	addAdapter(t, root, 200, uuid, 900, nil)
	addCLI(t, root, 201, 200, uuid, 900)
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, statePath, sig)

	// 第一轮：观察到活跃，写入状态。
	if _, err := ReapCodegAdapters(cfg); err != nil {
		t.Fatal(err)
	}
	if len(sig.killed) != 0 {
		t.Fatalf("active session killed on first run: %v", sig.killed)
	}

	// 第二轮：codeg 已断连（线程消失），进程仍在且够老。
	// 关掉 keep-newest，避免唯一 adapter 被“永远保留最新 1 个”规则保护。
	cfg.KeepNewest = 0
	writeFile(t, filepath.Join(root, "100", "task", "1", "comm"), "tokio-runtime-w\n")
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 2 {
		t.Fatalf("killed=%d, want 2; rep=%+v", rep.Killed, rep)
	}
	if got := sig.killed[200]; len(got) != 1 || got[0] != syscall.SIGTERM {
		t.Fatalf("adapter signals = %v, want [TERM]", got)
	}
	if got := sig.killed[201]; len(got) != 1 || got[0] != syscall.SIGTERM {
		t.Fatalf("cli signals = %v, want [TERM]", got)
	}
}

func TestReapNeverKillsNeverSeenActiveWithoutBootstrap(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 900, nil)
	addCLI(t, root, 201, 200, uuid, 900)
	sig := newFakeSignaler(root)
	rep, err := ReapCodegAdapters(baseReapConfig(root, filepath.Join(root, "state.json"), sig))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 0 || len(sig.killed) != 0 {
		t.Fatalf("never-seen connection was killed: %+v", rep)
	}
}

func TestReapBootstrapOrphans(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 900, nil)
	addCLI(t, root, 201, 200, uuid, 900)
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	cfg.KeepNewest = 0
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 2 {
		t.Fatalf("killed=%d, want 2; rep=%+v", rep.Killed, rep)
	}
}

func TestReapKeepsNewestAdapter(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	oldUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	newUUID := "bbbbbbbb-cccc-dddd-eeee-ffffffffffff"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, oldUUID, 1200, nil) // 较老
	addAdapter(t, root, 300, newUUID, 900, nil)  // 较新
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sig.killed[300]) != 0 {
		t.Fatalf("newest adapter was killed: %v", sig.killed)
	}
	if got := sig.killed[200]; len(got) != 1 {
		t.Fatalf("old adapter signals = %v, want [TERM]; rep=%+v", got, rep)
	}
}

func TestReapSkipsYoung(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 100, nil)
	addCLI(t, root, 201, 200, uuid, 100)
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 0 || len(sig.killed) != 0 {
		t.Fatalf("young process was killed: %+v", rep)
	}
}

func TestReapSkipsWithoutCaller(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	addCodeg(t, root, nil)
	writeFakeProc(t, root, fakeProc{
		PID:        200,
		PPID:       100,
		Comm:       "MainThread",
		Argv:       []string{"node", "/home/collin/.codeg/bin/claude-agent-acp"},
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 0 || len(sig.killed) != 0 {
		t.Fatalf("process without caller was killed: %+v", rep)
	}
}

func TestReapProtectsConfiguredPID(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 900, nil)
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	cfg.ProtectPIDs = []int{200}
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sig.killed) != 0 {
		t.Fatalf("protected pid was killed: %v; rep=%+v", sig.killed, rep)
	}
}

func TestReapDryRunDoesNotSignal(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 900, nil)
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	cfg.KeepNewest = 0
	cfg.DryRun = true
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 0 || rep.Eligible != 1 {
		t.Fatalf("dry-run killed/eligible = %d/%d, want 0/1; rep=%+v", rep.Killed, rep.Eligible, rep)
	}
	if len(sig.killed) != 0 {
		t.Fatalf("dry-run signaled: %v", sig.killed)
	}
}

func TestReapSigkillFallback(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 900, nil)
	sig := newFakeSignaler(root)
	sig.onTerm = false // SIGTERM 不退出，验证 SIGKILL 兜底
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	cfg.KeepNewest = 0
	cfg.Sigkill = true
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 1 || rep.Sigkilled != 1 {
		t.Fatalf("killed/sigkilled = %d/%d, want 1/1; rep=%+v", rep.Killed, rep.Sigkilled, rep)
	}
	got := sig.killed[200]
	if len(got) != 2 || got[0] != syscall.SIGTERM || got[1] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want [TERM KILL]", got)
	}
}

func TestReapTreeScopeKillsDescendantsWithClearedEnv(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 900, nil)
	// 子进程环境被清空，只能按父链继承 caller。
	writeFakeProc(t, root, fakeProc{
		PID:        300,
		PPID:       200,
		Comm:       "bash",
		Argv:       []string{"/bin/bash", "-lc", "make"},
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.BootstrapOrphans = true
	cfg.KeepNewest = 0
	cfg.Scope = ReapScopeWrapper
	cfg.DryRun = true // 只观察，别把 adapter 杀掉，后面还要测 tree scope
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sig.killed[300]) != 0 {
		t.Fatalf("wrapper scope killed descendant: %v; rep=%+v", sig.killed, rep)
	}

	sig2 := newFakeSignaler(root)
	cfg2 := baseReapConfig(root, filepath.Join(root, "state2.json"), sig2)
	cfg2.BootstrapOrphans = true
	cfg2.KeepNewest = 0
	cfg2.Scope = ReapScopeTree
	rep2, err := ReapCodegAdapters(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if got := sig2.killed[300]; len(got) != 1 {
		t.Fatalf("tree scope descendant signals = %v, want [TERM]; rep=%+v", got, rep2)
	}
}

func TestReapStateEpochReset(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	statePath := filepath.Join(root, "state.json")
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	addCodeg(t, root, nil)
	addAdapter(t, root, 200, uuid, 900, nil)
	// 旧 codeg 纪元的状态不能让新 codeg 的进程被误判为“曾经活跃”。
	writeFile(t, statePath, `{"version":1,"codeg_pid":1,"codeg_start_ticks":1,"connections":{"`+uuid+`":{"last_active":1000000}}}`)
	sig := newFakeSignaler(root)
	rep, err := ReapCodegAdapters(baseReapConfig(root, statePath, sig))
	if err != nil {
		t.Fatal(err)
	}
	if len(sig.killed) != 0 {
		t.Fatalf("epoch reset did not protect never-seen connection: %v; rep=%+v", sig.killed, rep)
	}
}

func TestReapPolicyDefaultsAndFloor(t *testing.T) {
	p := DefaultPolicy()
	if p.Reap.MinAgeS != 300 || p.Reap.KeepNewest == nil || *p.Reap.KeepNewest != 1 {
		t.Fatalf("unexpected reap defaults: %+v", p.Reap)
	}
	path := filepath.Join(t.TempDir(), "sched.json")
	writeFile(t, path, `{"reap":{"min_age_s":1,"scope":"bogus","keep_newest":-1,"grace_s":0,"max_kills":0}}`)
	got, err := LoadPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reap.MinAgeS != 300 {
		t.Fatalf("min_age floor = %d, want 300", got.Reap.MinAgeS)
	}
	if got.Reap.Scope != ReapScopeWrapper {
		t.Fatalf("scope = %q, want wrapper", got.Reap.Scope)
	}
	if got.Reap.KeepNewest == nil || *got.Reap.KeepNewest != 0 {
		t.Fatalf("keep_newest = %v, want 0", got.Reap.KeepNewest)
	}
	if got.Reap.GraceS != 5 || got.Reap.MaxKills != 0 {
		t.Fatalf("grace/max = %d/%d, want 5/0 (0=unlimited)", got.Reap.GraceS, got.Reap.MaxKills)
	}
}

func TestIsAdapterArgvRemote(t *testing.T) {
	if !isAdapterArgv([]string{"/work/.bridge/bin/acp-remote", "-backend", "agent"}) {
		t.Fatal("isAdapterArgv should match acp-remote")
	}
	if !isAdapterArgv([]string{"acp-remote"}) {
		t.Fatal("isAdapterArgv should match bare acp-remote")
	}
	if isAdapterArgv([]string{"/usr/local/bin/codeg-server"}) {
		t.Fatal("isAdapterArgv should not match codeg-server")
	}
}

func TestIsReapWrapperArgvRemote(t *testing.T) {
	if !isReapWrapperArgv([]string{"/work/.bridge/bin/acp-remote", "-backend", "agent"}) {
		t.Fatal("isReapWrapperArgv should match acp-remote")
	}
}

func addRemoteAdapter(t *testing.T, root string, pid int, caller string, ageSec int64) fakeProc {
	t.Helper()
	p := fakeProc{
		PID:        pid,
		PPID:       100,
		Comm:       "acp-remote",
		Argv:       []string{"/work/.bridge/bin/acp-remote", "-backend", "agent", "-adapter", "/work/acp-bun/claude-agent-acp"},
		Caller:     caller,
		StartTicks: ageTicks(testNow, testBtime, ageSec),
	}
	writeFakeProc(t, root, p)
	return p
}

func TestReapKillsRemoteAdapterAfterSeenActive(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	statePath := filepath.Join(root, "state.json")
	uuid := "a1b2c3d4-1111-2222-3333-444455556666"
	addCodeg(t, root, []string{"acp-conn-a1b2c3"})
	addRemoteAdapter(t, root, 200, uuid, 900)
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, statePath, sig)

	// 第一轮：观察到活跃，写入状态；远端 adapter 应被计数、进分组。
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Adapters != 1 {
		t.Fatalf("adapters=%d, want 1; rep=%+v", rep.Adapters, rep)
	}
	if rep.Groups != 1 || rep.Active != 1 {
		t.Fatalf("groups/active = %d/%d, want 1/1; rep=%+v", rep.Groups, rep.Active, rep)
	}
	if len(sig.killed) != 0 {
		t.Fatalf("active remote session killed on first run: %v", sig.killed)
	}

	// 第二轮：codeg 已断连（线程消失），adapter 仍在且够老，应被回收。
	cfg.KeepNewest = 0
	writeFile(t, filepath.Join(root, "100", "task", "1", "comm"), "tokio-runtime-w\n")
	rep, err = ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Killed != 1 {
		t.Fatalf("killed=%d, want 1; rep=%+v", rep.Killed, rep)
	}
	if got := sig.killed[200]; len(got) != 1 || got[0] != syscall.SIGTERM {
		t.Fatalf("remote adapter signals = %v, want [TERM]", got)
	}
}
