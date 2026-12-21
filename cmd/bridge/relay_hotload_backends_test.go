package main

// backends.json / 策略目录热加载回归（RELAY-HOTLOAD-BACKENDS-20261218）。
//
// 生产 relay 走策略目录多 group 模式（`executor relay -all -dir <executors>`）。
// device enroll 只新增策略文件并同步 backends.json；运行中的 relay 若把启动时
// “全组共用一份 token_file”的判断固化进后端源过滤条件，新设备即使已有自己的
// token_file 也会被过滤掉，注册收到 REGISTER reject not in backend list，只能
// 重启 relay。本测试在运行中的 group 上追加 device-b，要求不重启直接热加载并
// 用 device-b 自己的 token 注册成功；删除策略后必须立刻摘掉并拒绝。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/relayctl"
)

func hotloadFreePorts(t *testing.T, n int) []int {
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

func writeHotloadPolicy(t *testing.T, dir, name, token string, relayPort, backendPort int) string {
	t.Helper()
	tokenFile := filepath.Join(dir, name+".token")
	writeRelayTestToken(t, tokenFile, token)
	writeRelayTestPolicy(t, dir, name, fmt.Sprintf(
		`{"version":2,"name":%q,"kind":"resident","provider":%q,"token_file":%q,`+
			`"roots":["/work"],"sessions":{"max":2},"listen":{"backend":%d,"relay":%d}}`,
		name, name, tokenFile, backendPort, relayPort))
	return tokenFile
}

func tryHotloadRegister(t *testing.T, regURL, name, token string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m, err := relay.Dial(ctx, regURL, name, token, fastPingOptions())
	if err == nil {
		m.Close()
	}
	return err
}

// TestRelayHotloadNewBackendFromEnroll 是 FAIL_TO_PASS 主验收：运行中新增
// backend（策略 + backends.json）无需重启即可 REGISTER；删除策略后拒绝。
func TestRelayHotloadNewBackendFromEnroll(t *testing.T) {
	dir := t.TempDir()
	ports := hotloadFreePorts(t, 3)
	relayPort, backendA, backendB := ports[0], ports[1], ports[2]

	const tokenA = "hotload-token-a-0123456789"
	const tokenB = "hotload-token-b-0123456789"
	tokenAFile := writeHotloadPolicy(t, dir, "device-a", tokenA, relayPort, backendA)
	pols, err := executor.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	control := relayctl.NewControl()
	g, err := newRelayGroupWithLocks(executor.RelayGroup(pols, relayPort), dir, 0, 0, control, relay.NewAddrLocks())
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	if st := groupBackendStatus(t, g, "device-a"); !st.Listen {
		t.Fatalf("初始后端 device-a 应已监听: %+v", st)
	}

	// 模拟 enroll device-b：写策略/token，并把 A/B 一起写进 backends.json。
	tokenBFile := writeHotloadPolicy(t, dir, "device-b", tokenB, relayPort, backendB)
	backendsPath := filepath.Join(t.TempDir(), "backends.json")
	doc := map[string]any{"backends": []map[string]any{
		{"name": "device-a", "url": fmt.Sprintf("http://127.0.0.1:%d", backendA), "token_file": tokenAFile},
		{"name": "device-b", "url": fmt.Sprintf("http://127.0.0.1:%d", backendB), "token_file": tokenBFile},
	}}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backendsPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	regURL := "ws://" + g.listen + relay.RegisterPath
	added, removed := g.rs.SyncBackends()
	regErr := tryHotloadRegister(t, regURL, "device-b", tokenB)
	if regErr != nil {
		reason := ""
		if r, ok := g.rs.LastReject(); ok {
			reason = r.Reason
		}
		t.Fatalf("运行中新增 backend（已在 backends.json）应热加载并可 REGISTER: added=%v removed=%v registerErr=%v reject=%q",
			added, removed, regErr, reason)
	}
	found := false
	for _, n := range added {
		if n == "device-b" {
			found = true
		}
	}
	if !found {
		t.Fatalf("热加载 added 应包含 device-b，实际 added=%v removed=%v", added, removed)
	}
	if st := groupBackendStatus(t, g, "device-b"); !st.Listen {
		t.Fatalf("新后端 device-b 应已监听: %+v", st)
	}

	// 删除策略文件后下一轮同步必须摘掉后端并拒绝该名字注册。
	if err := os.Remove(filepath.Join(dir, "device-b.json")); err != nil {
		t.Fatal(err)
	}
	_, removedAfterDelete := g.rs.SyncBackends()
	removedB := false
	for _, n := range removedAfterDelete {
		if n == "device-b" {
			removedB = true
		}
	}
	if !removedB {
		t.Fatalf("删除 device-b 策略后 SyncBackends removed 应包含它，实际 removed=%v", removedAfterDelete)
	}
	if err := tryHotloadRegister(t, regURL, "device-b", tokenB); err == nil {
		t.Fatalf("删除 device-b 策略后不应还能 REGISTER")
	}
}
