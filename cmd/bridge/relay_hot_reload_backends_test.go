package main

// backends.json 热加载生产接线回归（RELAY-HOT-RELOAD-DONE）。
//
// 生产 relay 走 `executor relay -all -dir <executors>`；enroll 新设备会写
// 策略文件并执行 apply 更新 backends.json。旧实现把“启动时全组共用一份
// token”的结论固化进后端源过滤条件：启动时只有设备 A（共享 token）时，
// 后续 enroll 的设备 B（自己的 token_file）虽然已经在 backends.json/策略
// 目录里，却会被过滤掉，REGISTER 报 "not in backend list"，必须重启 relay。
//
// 本测试在运行中的 relay group 上追加新设备（同时写 backends.json），
// 要求热加载直接挂上新后端并按设备名取密钥完成 REGISTER，全程不重启。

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

func hotReloadFreePorts(t *testing.T, n int) []int {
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

func writeHotReloadPolicy(t *testing.T, dir, name, token string, relayPort, backendPort int) string {
	t.Helper()
	tokenFile := filepath.Join(dir, name+".token")
	writeRelayTestToken(t, tokenFile, token)
	writeRelayTestPolicy(t, dir, name, fmt.Sprintf(
		`{"version":2,"name":%q,"kind":"resident","provider":%q,"token_file":%q,`+
			`"roots":["/work"],"sessions":{"max":2},"listen":{"backend":%d,"relay":%d}}`,
		name, name, tokenFile, backendPort, relayPort))
	return tokenFile
}

func tryHotReloadRegister(t *testing.T, regURL, name, token string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m, err := relay.Dial(ctx, regURL, name, token, fastPingOptions())
	if err == nil {
		m.Close()
	}
	return err
}

func TestRelayHotReloadNewBackendFromEnroll(t *testing.T) {
	dir := t.TempDir()
	ports := hotReloadFreePorts(t, 3)
	relayPort, backendA, backendB := ports[0], ports[1], ports[2]

	const tokenA = "hotreload-token-a-0123456789"
	const tokenB = "hotreload-token-b-0123456789"
	writeHotReloadPolicy(t, dir, "device-a", tokenA, relayPort, backendA)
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

	// enroll 新设备 B：写策略 + token，并把 A/B 一起写进 backends.json。
	writeHotReloadPolicy(t, dir, "device-b", tokenB, relayPort, backendB)
	backendsPath := filepath.Join(t.TempDir(), "backends.json")
	doc := map[string]any{"backends": []map[string]any{
		{"name": "device-a", "url": fmt.Sprintf("http://127.0.0.1:%d", backendA), "token_file": filepath.Join(dir, "device-a.token")},
		{"name": "device-b", "url": fmt.Sprintf("http://127.0.0.1:%d", backendB), "token_file": filepath.Join(dir, "device-b.token")},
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
	regErr := tryHotReloadRegister(t, regURL, "device-b", tokenB)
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

	// 删除策略文件后下一轮同步必须摘掉该后端（删除语义明确，不残留白名单）。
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
	if err := tryHotReloadRegister(t, regURL, "device-b", tokenB); err == nil {
		t.Fatalf("删除 device-b 策略后不应还能 REGISTER")
	}
}
