package main

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/relayctl"
)

// -all 下的 19021 类回归：两份策略（不同 listen.relay / token_file）声明了
// 同一个 listen.backend。修复前两个 group 各自 net.Listen，后一个报
// "bind: address already in use"；修复后共享 AddrLocks，后一个只跳过。
// 全部端口用临时端口，不碰生产端口。
func TestRelayGroupsCrossGroupBackendPortNotRebound(t *testing.T) {
	// 三个临时 listener 同时持有，保证端口互不相同；拿到端口号后立刻释放。
	lnBackend := freeRelayTestListener(t)
	lnFirst := freeRelayTestListener(t)
	lnSecond := freeRelayTestListener(t)
	backendPort := lnBackend.Addr().(*net.TCPAddr).Port
	firstPort := lnFirst.Addr().(*net.TCPAddr).Port
	secondPort := lnSecond.Addr().(*net.TCPAddr).Port
	_ = lnBackend.Close()
	_ = lnFirst.Close()
	_ = lnSecond.Close()

	dir := t.TempDir()
	firstToken := filepath.Join(dir, "prized.token")
	secondToken := filepath.Join(dir, "agent.token")
	writeRelayTestToken(t, firstToken, "prized-token-0123456789abcdef")
	writeRelayTestToken(t, secondToken, "agent-token-0123456789abcdef")
	writeRelayTestPolicy(t, dir, "prized", fmt.Sprintf(`{"version":2,"name":"prized","kind":"resident","provider":"prized","token_file":%q,"roots":["/work"],"sessions":{"max":2},"listen":{"backend":%d,"relay":%d}}`, firstToken, backendPort, firstPort))
	writeRelayTestPolicy(t, dir, "agent", fmt.Sprintf(`{"version":2,"name":"agent","kind":"resident","token_file":%q,"roots":["/work"],"sessions":{"max":2},"listen":{"backend":%d,"relay":%d}}`, secondToken, backendPort, secondPort))

	pols, err := executor.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	locks := relay.NewAddrLocks()
	control := relayctl.NewControl()

	var logs bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldOut)

	g1, err := newRelayGroupWithLocks(executor.RelayGroup(pols, firstPort), dir, 0, 0, control, locks)
	if err != nil {
		t.Fatalf("first group: %v", err)
	}
	defer g1.close()
	g2, err := newRelayGroupWithLocks(executor.RelayGroup(pols, secondPort), dir, 0, 0, control, locks)
	if err != nil {
		t.Fatalf("second group: %v", err)
	}
	defer g2.close()

	if st := groupBackendStatus(t, g1, "prized"); !st.Listen {
		t.Fatalf("先启动的 group 应持有后端端口：%+v", st)
	}
	if st := groupBackendStatus(t, g2, "agent"); st.Listen {
		t.Fatalf("后启动的 group 不应二次绑定同端口：%+v", st)
	}

	// SIGHUP / 2s 轮询都会再走 SyncBackends；连续多轮不得二次 bind，
	// 冲突日志也只在状态变化时记一次。
	for i := 0; i < 3; i++ {
		if added, removed := g2.rs.SyncBackends(); len(added) != 0 || len(removed) != 0 {
			t.Fatalf("第 %d 轮热加载不应有变更: +%v -%v", i+1, added, removed)
		}
	}
	out := logs.String()
	if strings.Contains(out, "address already in use") {
		t.Fatalf("同进程跨 group 不应出现二次 bind 日志：\n%s", out)
	}
	if n := strings.Count(out, "跨 group 重复声明"); n != 1 {
		t.Fatalf("冲突应只记一次，实际 %d 次：\n%s", n, out)
	}
	if st := groupBackendStatus(t, g2, "agent"); st.Listen || !strings.Contains(st.Error, "跨 group 重复声明") {
		t.Fatalf("状态文件应能区分同进程重复声明：%+v", st)
	}

	// 持有者停用后释放端口，后一个 group 下一轮热加载直接接管。
	g1.close()
	if added, removed := g2.rs.SyncBackends(); len(added) != 1 || added[0] != "agent" || len(removed) != 0 {
		t.Fatalf("冲突释放后应接管: +%v -%v", added, removed)
	}
	if st := groupBackendStatus(t, g2, "agent"); !st.Listen {
		t.Fatalf("接管后应正常监听：%+v", st)
	}

	// 状态文件的可观测面：热加载计数与最近变更必须随 group.status() 落盘，
	// 回测脚本才能不依赖日志行确认“新 backend 免重启被认出”。
	st := g2.status()
	if st.StreamDrops == nil || st.HotReload == nil {
		t.Fatalf("status 缺少 stream_drops/hot_reload：%+v", st)
	}
	if st.HotReload.Syncs == 0 || st.HotReload.Added != 1 ||
		len(st.HotReload.LastAdded) != 1 || st.HotReload.LastAdded[0] != "agent" {
		t.Fatalf("热加载状态未落盘：%+v", st.HotReload)
	}
}

func groupBackendStatus(t *testing.T, g *relayGroup, name string) relay.BackendStatus {
	t.Helper()
	for _, st := range g.rs.BackendStatuses() {
		if st.Name == name {
			return st
		}
	}
	t.Fatalf("group %s 找不到后端 %s", g.id, name)
	return relay.BackendStatus{}
}

func freeRelayTestListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func writeRelayTestToken(t *testing.T, path, token string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRelayTestPolicy(t *testing.T, dir, name, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}
