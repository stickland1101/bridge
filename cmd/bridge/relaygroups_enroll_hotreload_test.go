package main

// 设备 enroll 的运行期热加载回归。
//
// 生产 relay 走 `executor relay -all -dir <executors>`：启动时按策略目录里
// 已有的 listen.relay 端口建 group。新设备 enroll 只会新增策略文件；如果
// 它带来的 relay 端口启动时不存在（典型：18880 组在 agent.json 删除后没
// 有任何策略），旧实现根本没有监听口，执行端连不上，dash 卡片只能等
// relay 重启后重新扫目录才上线。这里在代码级复刻该路径：先起旧 group，
// 再“enroll”写新策略，reconcile 后新端口必须可用且真能完成 REGISTER。

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/relayctl"
)

const (
	enrollHotTokenA = "enroll-hot-token-a-0123456789"
	enrollHotTokenB = "enroll-hot-token-b-0123456789"
)

// freeEnrollPorts 一次占住 n 个临时端口再统一释放，避免顺序申请时
// 内核把刚释放的端口又分给下一个，造成测试内端口撞车。
func freeEnrollPorts(t *testing.T, n int) []int {
	t.Helper()
	lns := make([]net.Listener, n)
	ports := make([]int, n)
	for i := range lns {
		lns[i] = freeRelayTestListener(t)
		ports[i] = lns[i].Addr().(*net.TCPAddr).Port
	}
	for _, ln := range lns {
		_ = ln.Close()
	}
	return ports
}

func writeEnrollPolicy(t *testing.T, dir, name, token string, relayPort, backendPort int) {
	t.Helper()
	tokenFile := filepath.Join(dir, name+".token")
	writeRelayTestToken(t, tokenFile, token)
	writeRelayTestPolicy(t, dir, name, fmt.Sprintf(
		`{"version":2,"name":%q,"kind":"resident","provider":%q,"token_file":%q,`+
			`"roots":["/work"],"sessions":{"max":2},"listen":{"backend":%d,"relay":%d}}`,
		name, name, tokenFile, backendPort, relayPort))
}

func registerEnrollDevice(t *testing.T, g *relayGroup, name, token string) {
	t.Helper()
	reg := httptest.NewServer(g.rs.Handler())
	defer reg.Close()
	url := "ws" + filepath.ToSlash(reg.URL)[4:] + relay.RegisterPath
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, err := relay.Dial(ctx, url, name, token, fastPingOptions())
	if err != nil {
		t.Fatalf("%s 应能免重启注册到新 group，实际失败: %v", name, err)
	}
	m.Close()
}

// TestRelayGroupSetReconcileAddsEnrolledDevice 是主验收：enroll 带来的新
// relay 端口在 reconcile 后自动出现，后端起监听，设备真能 REGISTER。
func TestRelayGroupSetReconcileAddsEnrolledDevice(t *testing.T) {
	dir := t.TempDir()
	ports := freeEnrollPorts(t, 4)
	relayA, backendA, relayB, backendB := ports[0], ports[1], ports[2], ports[3]

	writeEnrollPolicy(t, dir, "device-a", enrollHotTokenA, relayA, backendA)
	pols, err := executor.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	control := relayctl.NewControl()
	set, err := newRelayGroupSet(pols, relayGroupOptions{PolicyDir: dir}, control, relay.NewAddrLocks(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer set.closeAll()
	if len(set.groups) != 1 || set.byPort[relayA] == nil {
		t.Fatalf("初始应只有 relay=%d 一个 group: %+v", relayA, set.byPort)
	}
	first := set.byPort[relayA]

	// 幂等：同一份目录再 reconcile 不得重复建 group。
	set.reconcile(control)
	if len(set.groups) != 1 || set.byPort[relayA] != first {
		t.Fatalf("重复 reconcile 不应新建/替换 group: groups=%d", len(set.groups))
	}

	// 模拟 enroll：只写新策略（带一个启动时不存在的 relay 端口）。
	writeEnrollPolicy(t, dir, "device-b", enrollHotTokenB, relayB, backendB)
	set.reconcile(control)

	gB := set.byPort[relayB]
	if gB == nil {
		t.Fatalf("reconcile 后应出现 relay=%d 的 group（实际 %+v）", relayB, set.byPort)
	}
	if len(set.groups) != 2 {
		t.Fatalf("应有 2 个 group，实际 %d", len(set.groups))
	}
	if st := groupBackendStatus(t, gB, "device-b"); !st.Listen {
		t.Fatalf("新 group 的后端应已监听: %+v", st)
	}
	registerEnrollDevice(t, gB, "device-b", enrollHotTokenB)
}

// TestRelayGroupNewDeviceJoinsExistingGroupWithOwnToken 覆盖同一 relay 端口
// 的后续 enroll：group 启动时只有 A（全组共用 A 的 token 文件），B 后加进来
// 且有自己的 token。旧实现把“共用 token”固化在启动时，B 既被后端表过滤，
// 验签也只会用 A 的密钥。
func TestRelayGroupNewDeviceJoinsExistingGroupWithOwnToken(t *testing.T) {
	dir := t.TempDir()
	ports := freeEnrollPorts(t, 3)
	relayPort, backendA, backendB := ports[0], ports[1], ports[2]

	writeEnrollPolicy(t, dir, "device-a", enrollHotTokenA, relayPort, backendA)
	pols, err := executor.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	set, err := newRelayGroupSet(pols, relayGroupOptions{PolicyDir: dir}, relayctl.NewControl(), relay.NewAddrLocks(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer set.closeAll()
	g := set.byPort[relayPort]
	if g == nil {
		t.Fatalf("缺少 relay=%d group", relayPort)
	}

	writeEnrollPolicy(t, dir, "device-b", enrollHotTokenB, relayPort, backendB)
	added, _ := g.rs.SyncBackends()
	found := false
	for _, n := range added {
		if n == "device-b" {
			found = true
		}
	}
	if !found {
		t.Fatalf("同 group 新设备应被热加载进来，added=%v", added)
	}
	registerEnrollDevice(t, g, "device-b", enrollHotTokenB)
}

// TestRelayGroupSetReconcileKeepsGroupsOnBadPolicy：策略目录半写/坏文件时
// 只保持现状；修好后下一轮继续补建。对应 backends.json 源“坏表保旧表”的
// 同一条纪律，但对象是 group 集合。
func TestRelayGroupSetReconcileKeepsGroupsOnBadPolicy(t *testing.T) {
	dir := t.TempDir()
	ports := freeEnrollPorts(t, 4)
	relayA, backendA, relayB, backendB := ports[0], ports[1], ports[2], ports[3]

	writeEnrollPolicy(t, dir, "device-a", enrollHotTokenA, relayA, backendA)
	pols, err := executor.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	control := relayctl.NewControl()
	set, err := newRelayGroupSet(pols, relayGroupOptions{PolicyDir: dir}, control, relay.NewAddrLocks(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer set.closeAll()

	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	set.reconcile(control)
	if len(set.groups) != 1 || set.byPort[relayA] == nil {
		t.Fatalf("坏策略不应关掉/替换现有 group: %+v", set.byPort)
	}
	if set.byPort[relayB] != nil {
		t.Fatalf("坏策略时不应补建新 group")
	}

	if err := os.Remove(filepath.Join(dir, "broken.json")); err != nil {
		t.Fatal(err)
	}
	writeEnrollPolicy(t, dir, "device-b", enrollHotTokenB, relayB, backendB)
	set.reconcile(control)
	if set.byPort[relayB] == nil || len(set.groups) != 2 {
		t.Fatalf("策略修好后应恢复补建: groups=%d", len(set.groups))
	}
}
