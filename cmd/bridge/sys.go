package main

import (
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/server"
)

// localSysInfo 为 local 后端产出与远端同样形状的主机画像。
//
// 直接调 server.CollectSysInfo 而不是走 HTTP：本机兜底执行没有 serve 进程，
// 但 status -v 必须能把三行放在一起比较，否则「本地还是远端更空」无从判断。
func localSysInfo(name string) client.SysInfo {
	return server.CollectSysInfo(name, "/")
}
