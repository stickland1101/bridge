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
	r := &acpRunner{envPairs: []string{"A=1", "TMPDIR=/tmp"}}
	got := r.envPairsForSessionTmp(context.Background(), nil, client.Health{ChildHome: "/home/c"})
	if !reflect.DeepEqual(got, r.envPairs) {
		t.Fatalf("回退环境 = %#v, want %#v", got, r.envPairs)
	}
}
