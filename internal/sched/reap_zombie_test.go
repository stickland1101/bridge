package sched

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakeCodegAPI struct {
	conns         []CodegConnection
	listErr       error
	disconnectErr error
	disconnected  []string
	snapshots     map[string]*CodegSessionSnapshot
	snapshotErr   error
}

func (f *fakeCodegAPI) ListConnections(context.Context) ([]CodegConnection, error) {
	return f.conns, f.listErr
}

func (f *fakeCodegAPI) GetSessionSnapshot(_ context.Context, id string) (*CodegSessionSnapshot, error) {
	if f.snapshotErr != nil {
		return nil, f.snapshotErr
	}
	if s, ok := f.snapshots[id]; ok {
		return s, nil
	}
	return &CodegSessionSnapshot{}, nil
}

func (f *fakeCodegAPI) DisconnectConnection(_ context.Context, id string) error {
	if f.disconnectErr != nil {
		return f.disconnectErr
	}
	f.disconnected = append(f.disconnected, id)
	return nil
}

// addZombieThread 在 codeg 的 task 目录里写一个带 starttime 的 acp-conn 线程。
func addZombieThread(t *testing.T, root string, codegPID, tid int, prefix string, ageSec int64) {
	t.Helper()
	taskDir := filepath.Join(root, strconv.Itoa(codegPID), "task", strconv.Itoa(tid))
	writeFile(t, filepath.Join(taskDir, "comm"), "acp-conn-"+prefix+"\n")
	writeFile(t, filepath.Join(taskDir, "stat"), fakeStatLine(tid, "acp-conn-"+prefix, 0, ageTicks(testNow, testBtime, ageSec)))
}

func zombieReapConfig(root string, sig *fakeSignaler, api *fakeCodegAPI) ReapConfig {
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.DisconnectZombies = true
	cfg.ZombieMinAge = 60 * time.Second
	cfg.CodegAPI = api
	return cfg
}

func TestReapDisconnectsZombieACPCONN(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "a9cfa916-17e0-4146-b993-9365e6b0b233"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	// adapter 已死，但它的后代继承了 CODEG_CLI_CALLER；不能把它当成 adapter。
	writeFakeProc(t, root, fakeProc{
		PID:        300,
		PPID:       1,
		Comm:       "sleep",
		Argv:       []string{"/bin/sleep", "600"},
		Caller:     uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, AgentType: "claude_code", Status: "connected"}}}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Zombies != 1 || rep.Disconnected != 1 {
		t.Fatalf("zombies/disconnected = %d/%d, want 1/1; rep=%+v", rep.Zombies, rep.Disconnected, rep)
	}
	if len(api.disconnected) != 1 || api.disconnected[0] != uuid {
		t.Fatalf("disconnect calls = %v, want [%s]", api.disconnected, uuid)
	}
}

func TestReapZombieAllowsCustomAdapterDirectChildOfCodeg(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "bbbbbbbb-cccc-dddd-eeee-ffffffffffff"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	// 自定义 agent 的 argv 不在白名单里，但 codeg 直系子进程就是 adapter。
	writeFakeProc(t, root, fakeProc{
		PID:        300,
		PPID:       100,
		Comm:       "adapter",
		Argv:       []string{"/home/collin/.local/share/codeg/acp-binaries/x/0.1.0/linux-x86_64/acp-remote"},
		Caller:     uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, AgentType: "custom:x", Status: "connected"}}}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Zombies != 0 || rep.Disconnected != 0 || len(api.disconnected) != 0 {
		t.Fatalf("live adapter was treated as zombie: %+v calls=%v", rep, api.disconnected)
	}
}

func TestReapZombieRespectsMinAge(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "cccccccc-dddd-eeee-ffff-000000000000"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 30) // < 60s
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "prompting"}}}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Zombies != 0 || len(api.disconnected) != 0 {
		t.Fatalf("young zombie was disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

func TestReapZombieDryRunDoesNotDisconnect(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "dddddddd-eeee-ffff-0000-111111111111"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	sig := newFakeSignaler(root)
	cfg := zombieReapConfig(root, sig, &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "connected"}}})
	cfg.DryRun = true
	api := cfg.CodegAPI.(*fakeCodegAPI)
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Zombies != 1 || rep.Disconnected != 0 || len(api.disconnected) != 0 {
		t.Fatalf("dry-run disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

func TestReapZombieSkippedOnAPIFailure(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "eeeeeeee-ffff-0000-1111-222222222222"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{listErr: errors.New("codeg down")}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Disconnected != 0 || len(api.disconnected) != 0 {
		t.Fatalf("disconnect attempted without API: %+v", rep)
	}
	found := false
	for _, w := range rep.Warnings {
		if strings.Contains(w, "zombie") && strings.Contains(w, "codeg down") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing API failure warning: %+v", rep.Warnings)
	}
}

func TestReapZombieSkipsPrefixCollision(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuidA := "aaaaaaaa-1111-2222-3333-444444444444"
	uuidB := "aaaaaaab-1111-2222-3333-444444444444"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuidA[:6], 900)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{
		{ID: uuidA, Status: "connected"},
		{ID: uuidB, Status: "connected"},
	}}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Disconnected != 0 || len(api.disconnected) != 0 {
		t.Fatalf("prefix collision disconnected a connection: %+v calls=%v", rep, api.disconnected)
	}
}

func TestReapZombieDisconnectErrorIsWarning(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "ffffffff-0000-1111-2222-333333333333"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:         []CodegConnection{{ID: uuid, Status: "connected"}},
		disconnectErr: errors.New("boom"),
	}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Zombies != 1 || rep.Disconnected != 0 {
		t.Fatalf("zombies/disconnected = %d/%d, want 1/0; rep=%+v", rep.Zombies, rep.Disconnected, rep)
	}
	if len(rep.Warnings) == 0 || !strings.Contains(rep.Warnings[0], "boom") {
		t.Fatalf("missing disconnect warning: %+v", rep.Warnings)
	}
}

func TestDiscoverCodegAPIFromProcEnv(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	addCodeg(t, root, nil)
	env := "CODEG_TOKEN=test-token\x00CODEG_PORT=3999\x00CODEG_HOST=0.0.0.0\x00"
	writeFile(t, filepath.Join(root, "100", "environ"), env)
	api, err := DiscoverCodegAPI(root, 100)
	if err != nil {
		t.Fatal(err)
	}
	if api.BaseURL != "http://127.0.0.1:3999" {
		t.Fatalf("base url = %q", api.BaseURL)
	}
	if api.Token != "test-token" {
		t.Fatalf("token = %q", api.Token)
	}
}

func TestDiscoverCodegAPIMissingTokenFailsClosed(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	addCodeg(t, root, nil)
	writeFile(t, filepath.Join(root, "100", "environ"), "CODEG_PORT=3999\x00")
	if _, err := DiscoverCodegAPI(root, 100); err == nil {
		t.Fatal("missing token must fail")
	}
}

func TestReapThreadStatParsing(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "stat")
	if err := os.WriteFile(p, []byte(fakeStatLine(7, "acp-conn-abcdef", 0, 12345)), 0o644); err != nil {
		t.Fatal(err)
	}
	ticks, err := reapThreadStartTicks(p)
	if err != nil {
		t.Fatal(err)
	}
	if ticks != 12345 {
		t.Fatalf("ticks = %d, want 12345", ticks)
	}
}

// 防止以后误删僵尸阈值下限。
func TestZombieMinAgeFloor(t *testing.T) {
	cfg := normalizeReapConfig(ReapConfig{ZombieMinAge: time.Second})
	if cfg.ZombieMinAge < reapMinZombieMinAge {
		t.Fatalf("zombie min age = %s, want >= %s", cfg.ZombieMinAge, reapMinZombieMinAge)
	}
	if got := fmt.Sprint(defaultReapZombieMinAge); got != "2m0s" {
		t.Fatalf("default zombie min age = %s", got)
	}
}

// TestReapZombieDoesNotPinGroupActive 是缺陷 B 的回归测试。
//
// 僵尸 acp-conn 线程本身会让分组被判为 Active，而 Active 分组永远不会进入
// eligible —— 于是“adapter 已死、只剩残留 CLI”的会话会一直占着内存，回收器
// 每小时都报 eligible=0。修法是在分组判定之前先断开僵尸连接并摘掉线程。
func TestReapZombieDoesNotPinGroupActive(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "1234abcd-0000-1111-2222-333333333333"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	// adapter 已死，残留 CLI 还活着并继承着 CODEG_CLI_CALLER。
	addCLI(t, root, 201, 1, uuid, 900)
	// CLI 的祖先不是 adapter 了，但它仍然是 wrapper 进程，属于回收范围。

	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "connected"}}}
	cfg := zombieReapConfig(root, sig, api)
	cfg.BootstrapOrphans = true
	cfg.KeepNewest = 0

	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Active != 0 {
		t.Fatalf("zombie thread still counted as active: %+v", rep)
	}
	if rep.Zombies != 1 || rep.Disconnected != 1 {
		t.Fatalf("zombies/disconnected = %d/%d, want 1/1; rep=%+v", rep.Zombies, rep.Disconnected, rep)
	}
	if rep.Killed != 1 {
		t.Fatalf("killed = %d, want 1 (leftover CLI); rep=%+v", rep.Killed, rep)
	}
	if got := sig.killed[201]; len(got) != 1 || got[0] != syscall.SIGTERM {
		t.Fatalf("cli signals = %v, want [TERM]", got)
	}
}

// TestReapZombieSkipsUnattributedAdapterChild：codeg 直系子进程若是 adapter 的样子
// 但读不到 CODEG_CLI_CALLER，归属不可知，必须按“活着”处理——宁可漏回收，
// 也不能把一条真实会话断掉。
func TestReapZombieSkipsUnattributedAdapterChild(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "9a9a9a9a-0000-1111-2222-333333333333"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	// codeg 直系、看起来是 adapter，但 environ 里没有 CODEG_CLI_CALLER。
	writeFakeProc(t, root, fakeProc{
		PID:        300,
		PPID:       100,
		Comm:       "node",
		Argv:       []string{"node", "/usr/local/lib/custom-adapter.js"},
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "prompting"}}}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Zombies != 0 || rep.Disconnected != 0 || len(api.disconnected) != 0 {
		t.Fatalf("unattributed adapter child was treated as zombie: %+v calls=%v", rep, api.disconnected)
	}
}

// TestReapZombieIgnoresUnrelatedCodegChild：codeg 也会直接 spawn `bash -l -i`
// 这类与 ACP 无关的子进程（同样没有 Caller）。它们不能阻塞僵尸回收，
// 否则带着终端的机器上回收器会永久失效。
func TestReapZombieIgnoresUnrelatedCodegChild(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "7b7b7b7b-0000-1111-2222-333333333333"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	writeFakeProc(t, root, fakeProc{
		PID:        301,
		PPID:       100,
		Comm:       "bash",
		Argv:       []string{"/bin/bash", "-l", "-i"},
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "prompting"}}}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Zombies != 1 || rep.Disconnected != 1 {
		t.Fatalf("unrelated codeg child blocked reclaim: %+v calls=%v", rep, api.disconnected)
	}
}

// TestReapZombieReclaimsNonPromptingStatus：状态白名单只用来避开 spawn 抢跑。
// 僵尸连接的状态可能是 idle/error/stopped 等，不能因为它不在白名单里就跳过——
// 那样线程继续把分组钉在 Active 上，缺陷 B 的死锁会原样复发。
func TestReapZombieReclaimsNonPromptingStatus(t *testing.T) {
	for _, status := range []string{"idle", "error", "stopped", "disconnected"} {
		t.Run(status, func(t *testing.T) {
			root := newFakeProcRoot(t, testNow, testBtime)
			uuid := "6c6c6c6c-0000-1111-2222-333333333333"
			addCodeg(t, root, nil)
			addZombieThread(t, root, 100, 150, uuid[:6], 900)
			sig := newFakeSignaler(root)
			api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: status}}}
			rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
			if err != nil {
				t.Fatal(err)
			}
			if rep.Disconnected != 1 || len(api.disconnected) != 1 {
				t.Fatalf("status %q not reclaimed: %+v calls=%v", status, rep, api.disconnected)
			}
		})
	}
}

// TestReapZombieSkipsConnectingStatus：spawn 过程中线程存在是正常的，不能抢跑。
func TestReapZombieSkipsConnectingStatus(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "5d5d5d5d-0000-1111-2222-333333333333"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "connecting"}}}
	rep, err := ReapCodegAdapters(zombieReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Disconnected != 0 || len(api.disconnected) != 0 {
		t.Fatalf("connecting connection was disconnected: %+v", rep)
	}
}

// TestReapZombieDisconnectFailureKeepsGroupActive 保证断连失败时不会谎报不活跃：
// 线程还在，分组必须继续被判为 Active，宁可少杀不能错杀。
func TestReapZombieDisconnectFailureKeepsGroupActive(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "5678abcd-0000-1111-2222-333333333333"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	addCLI(t, root, 201, 1, uuid, 900)

	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:         []CodegConnection{{ID: uuid, Status: "connected"}},
		disconnectErr: errors.New("codeg api down"),
	}
	cfg := zombieReapConfig(root, sig, api)
	cfg.BootstrapOrphans = true
	cfg.KeepNewest = 0

	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Disconnected != 0 || rep.Killed != 0 || len(sig.killed) != 0 {
		t.Fatalf("killed despite failed disconnect: %+v", rep)
	}
	if rep.Active != 1 {
		t.Fatalf("active = %d, want 1 (thread still alive); rep=%+v", rep.Active, rep)
	}
}
