package sched

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func queuedReapConfig(root string, sig *fakeSignaler, api *fakeCodegAPI) ReapConfig {
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.DisconnectZombies = true
	cfg.ZombieMinAge = 60 * time.Second
	cfg.DisconnectQueued = true
	cfg.QueuedTimeout = 120 * time.Second
	cfg.CodegAPI = api
	return cfg
}

// adapter 还活着、但它拉起的 agent 已经退出、线程已超时：应断开连接。
func TestReapDisconnectsQueuedIdleAdapter(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "11111111-2222-3333-4444-555555555555"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	// adapter：codeg 直系子进程，仍存活。
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "node",
		Argv: []string{"node", "claude-agent-acp"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "connected"}}}
	rep, err := ReapCodegAdapters(queuedReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 1 || rep.Disconnected != 1 {
		t.Fatalf("queued/disconnected = %d/%d, want 1/1; rep=%+v", rep.Queued, rep.Disconnected, rep)
	}
	if len(api.disconnected) != 1 || api.disconnected[0] != uuid {
		t.Fatalf("disconnect = %v, want [%s]", api.disconnected, uuid)
	}
}

// adapter 与 agent 都活着：健康会话，绝不能断开。
func TestReapKeepsQueuedWhenAgentAlive(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "22222222-3333-4444-5555-666666666666"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "node",
		Argv: []string{"node", "claude-agent-acp"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	writeFakeProc(t, root, fakeProc{
		PID: 400, PPID: 300, Comm: "bridge",
		Argv: []string{"bridge", "claude"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "prompting"}}}
	rep, err := ReapCodegAdapters(queuedReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 0 || len(api.disconnected) != 0 {
		t.Fatalf("healthy session disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

// 线程太新（< QueuedTimeout）：给 agent 启动/握手留窗口，不碰。
func TestReapQueuedRespectsTimeout(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "33333333-4444-5555-6666-777777777777"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 30) // < 120s
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "node",
		Argv: []string{"node", "claude-agent-acp"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 30),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "connected"}}}
	rep, err := ReapCodegAdapters(queuedReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 0 || len(api.disconnected) != 0 {
		t.Fatalf("young queued connection disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

// adapter 已死：交给僵尸回收路径，排队兜底不应重复计数。
func TestReapQueuedSkipsZombie(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "44444444-5555-6666-7777-888888888888"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	// 只有继承 Caller 的孤儿后代，没有 adapter。
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 1, Comm: "sleep",
		Argv: []string{"/bin/sleep", "600"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, Status: "connected"}}}
	rep, err := ReapCodegAdapters(queuedReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 0 {
		t.Fatalf("zombie double-counted as queued: %+v", rep)
	}
	if rep.Zombies != 1 || rep.Disconnected != 1 {
		t.Fatalf("zombie not handled: %+v", rep)
	}
}

// 远端连接：adapter 活着、本地没有 agent 进程、线程已超本地 queued 阈值，
// 也不得断开——远端 agent 本来就不在本地（2026-11-23 误杀回归）。
func TestReapRemoteSkipsQueuedWhenAdapterBusy(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "55555555-6666-7777-8888-999999999999"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "acp-remote",
		Argv: []string{"acp-remote", "-backend", "agent"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
		IORead:     1000, IOWrite: 500,
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, AgentType: "custom:claude-remote", Status: "connected"}}}
	rep, err := ReapCodegAdapters(queuedReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 0 || rep.RemoteQueued != 0 || len(api.disconnected) != 0 {
		t.Fatalf("remote session disconnected by local queued rule: %+v calls=%v", rep, api.disconnected)
	}
}

// 远端连接：adapter IO 两次运行之间还在涨 → 远端 agent 活着，绝不能断开。
func TestReapRemoteKeepsWhenAdapterIOAdvances(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "66666666-7777-8888-9999-000000000000"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "acp-remote",
		Argv: []string{"acp-remote", "-backend", "agent"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
		IORead:     1000, IOWrite: 500,
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, AgentType: "custom:claude-remote", Status: "prompting"}}}
	cfg := queuedReapConfig(root, sig, api)
	if _, err := ReapCodegAdapters(cfg); err != nil {
		t.Fatal(err)
	}
	// 第二轮：IO 涨了，时间也过了 remote 阈值——仍不能断。
	if err := os.WriteFile(filepath.Join(root, "300", "io"), []byte("rchar: 2000\nwchar: 900\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.Now = time.Unix(testNow+1900, 0)
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 0 || rep.RemoteQueued != 0 || len(api.disconnected) != 0 {
		t.Fatalf("remote session with advancing IO disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

// 远端连接：adapter IO 满 remote 超时不动 → 断开（远端回收路径本身要工作）。
func TestReapRemoteDisconnectsWhenAdapterSilent(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "77777777-8888-9999-0000-111111111111"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "acp-remote",
		Argv: []string{"acp-remote", "-backend", "agent"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
		IORead:     1000, IOWrite: 500,
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, AgentType: "custom:claude-remote", Status: "connected"}}}
	cfg := queuedReapConfig(root, sig, api)
	if _, err := ReapCodegAdapters(cfg); err != nil {
		t.Fatal(err)
	}
	// 第二轮：IO 没动，时间过了 remote 阈值（默认 1800s）→ 断开。
	cfg.Now = time.Unix(testNow+1900, 0)
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 1 || rep.RemoteQueued != 1 || rep.Disconnected != 1 {
		t.Fatalf("silent remote session not reclaimed: %+v", rep)
	}
	if len(api.disconnected) != 1 || api.disconnected[0] != uuid {
		t.Fatalf("disconnect = %v, want [%s]", api.disconnected, uuid)
	}
}

// agent_type 没写 remote、但 adapter 是 acp-remote：应按远端处理，
// 不能走本地“找不到 agent 进程就断开”的规则（否则未来 agent_type 改名就误杀）。
func TestReapRemoteByAdapterBinaryWhenAgentTypeLacksRemote(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "55555555-6666-7777-8888-999999999999"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	// adapter 是 acp-remote（远端 adapter 的本地代理），但 agent_type 没写 remote。
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "acp-remote",
		Argv: []string{"acp-remote", "-backend", "agent"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
		IORead:     1000, IOWrite: 2000,
	})
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{conns: []CodegConnection{{ID: uuid, AgentType: "custom:claude", Status: "connected"}}}
	rep, err := ReapCodegAdapters(queuedReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Queued != 0 || len(api.disconnected) != 0 {
		t.Fatalf("remote-by-binary session disconnected by local queued rule: %+v calls=%v", rep, api.disconnected)
	}
}
