package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/router"
)

// TestInstallExecRouterLog 覆盖 exec CLI 的 router 告警接线与逃生开关：
// 开启时 router.Logf 必须真的写诊断通道，关闭时必须是 no-op（不能残留
// 上一个调用者的闭包）。
func TestInstallExecRouterLog(t *testing.T) {
	old := router.Logf
	t.Cleanup(func() { router.Logf = old })

	var buf bytes.Buffer
	installExecRouterLog(true, &buf)
	router.Logf("BACKEND-NAME-CONFLICT canonical=%s names=%v", "unicom", []string{"agent", "unicom"})
	got := buf.String()
	if !strings.Contains(got, "router: BACKEND-NAME-CONFLICT") ||
		!strings.Contains(got, "canonical=unicom") {
		t.Fatalf("router log not wired to writer: %q", got)
	}

	buf.Reset()
	installExecRouterLog(false, &buf)
	router.Logf("must-not-be-visible")
	if buf.Len() != 0 {
		t.Fatalf("escape switch left router logging enabled: %q", buf.String())
	}

	// nil writer 也只能降级为 no-op，不能 panic。
	installExecRouterLog(true, nil)
	router.Logf("must-not-panic")
}

// TestExecRouterLogFlagAndEnv 固定默认开启、-router-log 显式关闭与
// BRIDGE_EXEC_ROUTER_LOG 逃生开关的优先级（flag 高于 env）。
func TestExecRouterLogFlagAndEnv(t *testing.T) {
	if f := parseExecFlags(nil); !f.routerLog {
		t.Fatal("router log should default on")
	}
	t.Setenv("BRIDGE_EXEC_ROUTER_LOG", "0")
	if f := parseExecFlags(nil); f.routerLog {
		t.Fatal("BRIDGE_EXEC_ROUTER_LOG=0 should disable router log")
	}
	if f := parseExecFlags([]string{"-router-log=true"}); !f.routerLog {
		t.Fatal("-router-log=true should override env escape")
	}
	if f := parseExecFlags([]string{"-router-log=false"}); f.routerLog {
		t.Fatal("-router-log=false should disable router log")
	}
}
