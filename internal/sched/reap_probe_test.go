package sched

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func probeReapConfig(root string, sig *fakeSignaler, api *fakeCodegAPI) ReapConfig {
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.DisconnectZombies = false
	cfg.DisconnectQueued = false
	cfg.DisconnectProbes = true
	cfg.ProbeMinAge = 300 * time.Second
	cfg.CodegAPI = api
	return cfg
}

func probeSnapshot(conv *int64, used int64) *CodegSessionSnapshot {
	s := &CodegSessionSnapshot{ConversationID: conv}
	s.Usage.Used = used
	return s
}

// addPiProbeTree 搭一条与 2026-11-27 事故相同的本地 Pi 探针树：
// adapter（pi-acp）+ shim（bridge --mode rpc）+ pi，agent 全活着。
func addPiProbeTree(t *testing.T, root, uuid string) {
	t.Helper()
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "node",
		Argv: []string{"node", "pi-acp"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	writeFakeProc(t, root, fakeProc{
		PID: 301, PPID: 300, Comm: "bridge",
		Argv: []string{"bridge", "--mode", "rpc", "--no-themes"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	writeFakeProc(t, root, fakeProc{
		PID: 302, PPID: 301, Comm: "pi",
		Argv: []string{"pi", "--mode", "rpc"}, Caller: uuid,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
}

// 无会话、零消耗的本地 Pi 探针残留：应断开，放掉本地名额。
func TestReapDisconnectsProbeLeftover(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "7b24d94d-3b62-4431-b662-ae2ccfc5482f"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	addPiProbeTree(t, root, uuid)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:     []CodegConnection{{ID: uuid, AgentType: "pi", Status: "connected"}},
		snapshots: map[string]*CodegSessionSnapshot{uuid: probeSnapshot(nil, 0)},
	}
	rep, err := ReapCodegAdapters(probeReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Probes != 1 || rep.Disconnected != 1 {
		t.Fatalf("probes/disconnected = %d/%d, want 1/1; rep=%+v", rep.Probes, rep.Disconnected, rep)
	}
	if len(api.disconnected) != 1 || api.disconnected[0] != uuid {
		t.Fatalf("disconnect = %v, want [%s]", api.disconnected, uuid)
	}
	if rep.Killed != 0 {
		t.Fatalf("probe disconnect must not SIGTERM the tree itself: killed=%d", rep.Killed)
	}
}

// 挂过会话的连接不是探针残留：绝不能断开。
func TestReapKeepsProbeWithConversation(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "11111111-2222-3333-4444-555555555555"
	conv := int64(415)
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	addPiProbeTree(t, root, uuid)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:     []CodegConnection{{ID: uuid, AgentType: "pi", Status: "connected"}},
		snapshots: map[string]*CodegSessionSnapshot{uuid: probeSnapshot(&conv, 0)},
	}
	rep, err := ReapCodegAdapters(probeReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Probes != 0 || len(api.disconnected) != 0 {
		t.Fatalf("session with conversation disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

// 消耗过 token 的连接不是探针残留：绝不能断开。
func TestReapKeepsProbeWithUsage(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "22222222-3333-4444-5555-666666666666"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	addPiProbeTree(t, root, uuid)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:     []CodegConnection{{ID: uuid, AgentType: "pi", Status: "connected"}},
		snapshots: map[string]*CodegSessionSnapshot{uuid: probeSnapshot(nil, 128)},
	}
	rep, err := ReapCodegAdapters(probeReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Probes != 0 || len(api.disconnected) != 0 {
		t.Fatalf("session with usage disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

// 远端连接不占本地名额：探针规则不碰。
func TestReapKeepsProbeRemote(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "33333333-4444-5555-6666-777777777777"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	addPiProbeTree(t, root, uuid)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:     []CodegConnection{{ID: uuid, AgentType: "custom:pi-remote", Status: "connected"}},
		snapshots: map[string]*CodegSessionSnapshot{uuid: probeSnapshot(nil, 0)},
	}
	rep, err := ReapCodegAdapters(probeReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Probes != 0 || len(api.disconnected) != 0 {
		t.Fatalf("remote probe disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

// 线程太新（< ProbeMinAge）：给探针落地/挂会话留窗口，不碰。
func TestReapProbeRespectsTimeout(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "44444444-5555-6666-7777-888888888888"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 30)
	addPiProbeTree(t, root, uuid)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:     []CodegConnection{{ID: uuid, AgentType: "pi", Status: "connected"}},
		snapshots: map[string]*CodegSessionSnapshot{uuid: probeSnapshot(nil, 0)},
	}
	rep, err := ReapCodegAdapters(probeReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Probes != 0 || len(api.disconnected) != 0 {
		t.Fatalf("young probe disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

// 快照读失败：fail-closed，不碰。
func TestReapProbeSnapshotErrorKeeps(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	uuid := "55555555-6666-7777-8888-999999999999"
	addCodeg(t, root, nil)
	addZombieThread(t, root, 100, 150, uuid[:6], 900)
	addPiProbeTree(t, root, uuid)
	sig := newFakeSignaler(root)
	api := &fakeCodegAPI{
		conns:       []CodegConnection{{ID: uuid, AgentType: "pi", Status: "connected"}},
		snapshotErr: errProbeSnapshot,
	}
	rep, err := ReapCodegAdapters(probeReapConfig(root, sig, api))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Probes != 0 || len(api.disconnected) != 0 {
		t.Fatalf("probe with failed snapshot disconnected: %+v calls=%v", rep, api.disconnected)
	}
}

var errProbeSnapshot = errors.New("snapshot unavailable")

// addDockerCodeg 把 codeg-server 放进 Docker 风格的 cgroup（配置的
// system.slice/codeg.service 里没有它），模拟 Docker 部署。
func addDockerCodeg(t *testing.T, root, cgroup string, threads []string) {
	t.Helper()
	if threads == nil {
		threads = []string{}
	}
	writeFakeProc(t, root, fakeProc{
		PID: 100, PPID: 1, Comm: "codeg-server",
		Argv:    []string{"/usr/local/bin/codeg-server"},
		Cgroup:  cgroup,
		Threads: threads,
	})
}

// Docker 部署：配置的 cgroup 里没有 codeg-server，扫描必须靠
// comm/argv 全盘定位，再以容器 cgroup 为范围重收。
func TestReapFindsCodegInDockerCgroup(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	dockerCG := "docker/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	addDockerCodeg(t, root, dockerCG, []string{"acp-conn-aaaaaa"})
	writeFakeProc(t, root, fakeProc{
		PID: 300, PPID: 100, Comm: "node",
		Argv: []string{"node", "claude-agent-acp"}, Caller: "aaaaaaaa-1111-2222-3333-444444444444",
		Cgroup:     dockerCG,
		StartTicks: ageTicks(testNow, testBtime, 900),
	})
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.CgroupPath = DefaultReapCgroup // 配置仍是 systemd 单元
	cfg.DisconnectZombies = false
	cfg.DisconnectQueued = false
	cfg.DisconnectProbes = false
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.CodegPID != 100 {
		t.Fatalf("codeg_pid = %d, want 100; rep=%+v", rep.CodegPID, rep)
	}
	if rep.Cgroup != dockerCG {
		t.Fatalf("cgroup = %q, want %q", rep.Cgroup, dockerCG)
	}
	if rep.Scanned < 2 {
		t.Fatalf("scanned = %d, want >= 2; rep=%+v", rep.Scanned, rep)
	}
	for _, w := range rep.Warnings {
		if w == "codeg-server not found in cgroup; nothing to do" {
			t.Fatalf("still blind in docker cgroup: %+v", rep)
		}
	}
}

// Docker 部署下杀进程的身份校验必须用实际发现的 cgroup，
// 否则每一次 kill 都会被 reapIdentityOK 以 cgroup 不符拒绝。
func TestReapKillsInDiscoveredDockerCgroup(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	dockerCG := "docker/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	addDockerCodeg(t, root, dockerCG, nil)
	for _, g := range []struct {
		adapter int
		cli     int
		uuid    string
	}{
		{300, 301, "aaaaaaaa-1111-2222-3333-444444444444"},
		{400, 401, "bbbbbbbb-2222-3333-4444-555555555555"},
	} {
		writeFakeProc(t, root, fakeProc{
			PID: g.adapter, PPID: 100, Comm: "node",
			Argv: []string{"node", "claude-agent-acp"}, Caller: g.uuid,
			Cgroup:     dockerCG,
			StartTicks: ageTicks(testNow, testBtime, 900),
		})
		writeFakeProc(t, root, fakeProc{
			PID: g.cli, PPID: g.adapter, Comm: "claude",
			Argv: []string{"claude"}, Caller: g.uuid,
			Cgroup:     dockerCG,
			StartTicks: ageTicks(testNow, testBtime, 900),
		})
	}
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.CgroupPath = DefaultReapCgroup
	cfg.KeepNewest = 0
	cfg.BootstrapOrphans = true
	cfg.DisconnectZombies = false
	cfg.DisconnectQueued = false
	cfg.DisconnectProbes = false
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.CodegPID != 100 || rep.Cgroup != dockerCG {
		t.Fatalf("discovery failed: %+v", rep)
	}
	if rep.Killed != 4 {
		t.Fatalf("killed = %d, want 4 (adapter + CLI per stale group); rep=%+v sig=%v", rep.Killed, rep, sig.killed)
	}
}

// --supervise 下 supervisor 与 server 同名，supervisor 没有 acp-conn
// 线程：回收器必须锚到持有连接线程的 server 上，否则所有连接都被判
// 不活跃。模拟 2026-11-27 真机 dry-run：supervisor 3072309 无线程，
// server 3072401 有 acp-conn 线程。
func TestReapPicksCodegWithConnThreads(t *testing.T) {
	root := newFakeProcRoot(t, testNow, testBtime)
	dockerCG := "docker/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	// supervisor：更老、无线程。
	writeFakeProc(t, root, fakeProc{
		PID: 100, PPID: 1, Comm: "codeg-server",
		Argv:       []string{"codeg-server", "--supervise"},
		Cgroup:     dockerCG,
		StartTicks: ageTicks(testNow, testBtime, 3600),
	})
	// 真正的 server：supervisor 的子进程，持有连接线程。
	writeFakeProc(t, root, fakeProc{
		PID: 101, PPID: 100, Comm: "codeg-server",
		Argv:       []string{"/usr/local/bin/codeg-server"},
		Cgroup:     dockerCG,
		Threads:    []string{"acp-conn-aaaaaa"},
		StartTicks: ageTicks(testNow, testBtime, 3500),
	})
	sig := newFakeSignaler(root)
	cfg := baseReapConfig(root, filepath.Join(root, "state.json"), sig)
	cfg.CgroupPath = DefaultReapCgroup
	cfg.DisconnectZombies = false
	cfg.DisconnectQueued = false
	cfg.DisconnectProbes = false
	rep, err := ReapCodegAdapters(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.CodegPID != 101 {
		t.Fatalf("codeg_pid = %d, want 101 (server with conn threads); rep=%+v", rep.CodegPID, rep)
	}
}
