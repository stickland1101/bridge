package main

import (
	"flag"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// 旗标默认值必须与 tunnel 的兼容默认值一致：不改旗标就是改前行为。
func TestTunnelTuningFlagDefaults(t *testing.T) {
	fs := flag.NewFlagSet("tunnel-defaults", flag.ContinueOnError)
	f := addTunnelTuningFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	o := f.options()
	if o.Window != tunnel.DefaultWindow || o.PingInterval != tunnel.DefaultPingInterval {
		t.Fatalf("旗标默认与 tunnel 默认不一致：%+v", o)
	}
	if o.PongTimeout != 0 {
		t.Fatalf("pong 超时旗标默认应交给 tunnel 解析成 ping 间隔，得到 %s", o.PongTimeout)
	}
	if o.DisableEarlyWindowUpdate {
		t.Fatal("早期 WindowUpdate 默认必须开启")
	}
}

// 显式旗标必须能覆盖窗口、心跳、pong 超时与早期授信开关。
func TestTunnelTuningFlagOverrides(t *testing.T) {
	fs := flag.NewFlagSet("tunnel-overrides", flag.ContinueOnError)
	f := addTunnelTuningFlags(fs)
	args := []string{
		"-tunnel-window=1048576",
		"-tunnel-ping-interval=30s",
		"-tunnel-pong-timeout=45s",
		"-tunnel-early-window-update=false",
	}
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	o := f.options()
	if o.Window != 1<<20 || o.PingInterval != 30*time.Second ||
		o.PongTimeout != 45*time.Second || !o.DisableEarlyWindowUpdate {
		t.Fatalf("显式旗标未生效：%+v", o)
	}
}

// 执行端重连退避的边界：下限 1s、上限 5m。
func TestReconnectBackoffBounds(t *testing.T) {
	if reconnectMinDelay != time.Second {
		t.Fatalf("重连退避下限 %s，want 1s", reconnectMinDelay)
	}
	if reconnectMaxDelay != 5*time.Minute {
		t.Fatalf("重连退避上限 %s，want 5m", reconnectMaxDelay)
	}
}
