package main

// relay 侧隧道调参的统一旗标入口。
//
// 两条 relay 启动路径（bridge relay 与 bridge executor relay）共用同一组
// 旗标并写进 relay.Config.Tunnel；零值/默认旗标保持改前的隧道行为。
// 执行端不协商这些参数，因此不会引入新的协议握手字段。

import (
	"flag"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

type tunnelTuningFlags struct {
	window       *int
	pingInterval *time.Duration
	pongTimeout  *time.Duration
	earlyUpdate  *bool
}

// addTunnelTuningFlags 往 fs 注册隧道调参旗标。
func addTunnelTuningFlags(fs *flag.FlagSet) tunnelTuningFlags {
	return tunnelTuningFlags{
		window: fs.Int("tunnel-window", tunnel.DefaultWindow,
			"v2 每条流的接收窗口字节数（默认 256KiB，等于改前行为）"),
		pingInterval: fs.Duration("tunnel-ping-interval", tunnel.DefaultPingInterval,
			"隧道心跳间隔（默认 15s，等于改前行为）"),
		pongTimeout: fs.Duration("tunnel-pong-timeout", 0,
			"v2 等待 PONG 的超时；0 取 3×-tunnel-ping-interval（容忍偶发迟到）"),
		earlyUpdate: fs.Bool("tunnel-early-window-update", true,
			"v2 读到半窗就提前回 WINDOW 授信；默认开，等于改前行为"),
	}
}

// options 把旗标值转成 tunnel.Options；关掉早期授信时用 tunnel 的
// DisableEarlyWindowUpdate（布尔零值仍是"开启"，与兼容语义一致）。
func (f tunnelTuningFlags) options() tunnel.Options {
	return tunnel.Options{
		Window:                   *f.window,
		PingInterval:             *f.pingInterval,
		PongTimeout:              *f.pongTimeout,
		DisableEarlyWindowUpdate: !*f.earlyUpdate,
	}
}
