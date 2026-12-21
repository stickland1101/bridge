package main

import (
	"context"
	"reflect"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// ACP 路径不走 shim；目录创建失败时必须保留原 envPairs，会话继续。
func TestEnvPairsForSessionTmpFallback(t *testing.T) {
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	// 进程环境可能带 BRIDGE_SESSION_TMP（serve 注入），那会走“目录已建好”
	// 分支而不是本测试要覆盖的 mkdir 失败回退；先清空保证用例可复现。
	t.Setenv("BRIDGE_SESSION_TMP", "")
	r := &acpRunner{envPairs: []string{"A=1", "TMPDIR=/tmp"}}
	got := r.envPairsForSessionTmp(context.Background(), nil, client.Health{ChildHome: "/home/c"})
	if !reflect.DeepEqual(got, r.envPairs) {
		t.Fatalf("回退环境 = %#v, want %#v", got, r.envPairs)
	}
}
