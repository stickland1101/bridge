// Command bridge 是控制面/执行面共用的单二进制。
//
//	relay   在控制面跑：反向隧道中继，接收执行端主动注册并转发流量
//	serve   在执行端跑：仅反向模式，主动外连 relay，把本地执行服务挂到隧道上
//	shim    在控制面跑：替代原 bash 版 pi-bridge-shim，透传 stdio 到远端
//	exec    提交一次性任务并流式输出
//	status  查看各后端健康
//	dash    控制面只读面板（聚合各后端容量 + 主机画像 + 趋势）
//	sync    tar 方式推/拉工作目录
//
// 只有一种挂载方式：执行端通过反向隧道主动挂载到 relay。空载即不生效，
// 会话回落本地 agent。单二进制交付：只有"一个文件 + 一个 token"，
// 没有 shell 脚本解释器依赖，也没有版本漂移。
package main

import (
	"fmt"
	"os"
)

// Version 由构建参数注入。
var Version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	// 兼容 drop-in 用法：PI_ACP_PI_COMMAND 只能填一个可执行文件路径，
	// 无法带子命令，因此当第一个参数是选项时（如 "--mode rpc"），
	// 直接把整个参数表交给 shim 处理。
	if len(os.Args[1]) > 0 && os.Args[1][0] == '-' && os.Args[1] != "-h" && os.Args[1] != "--help" {
		cmdShim(os.Args[1:])
		return
	}

	switch os.Args[1] {
	case "serve":
		cmdServe(os.Args[2:])
	case "relay":
		cmdRelay(os.Args[2:])
	case "shim":
		cmdShim(os.Args[2:])
	case "exec":
		cmdExec(os.Args[2:])
	case "status":
		cmdStatus(os.Args[2:])
	case "dash":
		cmdDash(os.Args[2:])
	case "sync":
		cmdSync(os.Args[2:])
	case "session":
		cmdSession(os.Args[2:])
	case "admin":
		cmdAdmin(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("bridge %s\n", Version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `bridge %s — 通用执行端 / 分流代理

用法:
  bridge relay    -listen :8780 -backend agent=:19001 -token-env RELAY_TOKEN       # 控制面：反向中继
  bridge serve    -connect ws://relay:8780/v1/tunnel/register -name agent ...      # 执行端：主动挂载（唯一模式）
  bridge shim     [--] <argv...>        # 供 PI_ACP_PI_COMMAND 调用
  bridge exec     -cwd DIR [-timeout 300] -- <cmd> [args...]
  bridge status  [-v]
  bridge dash    -listen 127.0.0.1:8765 [-auth user:pass]
  bridge sync     push|pull <local-dir>
  bridge session  list|status           # 会话容量与韧性配置可观测
  bridge admin    list|add|passwd|del|audit   # 管理面板管理员账号

环境变量:
  BRIDGE_CONFIG       后端配置文件 (默认 ~/.config/bridge/backends.json)
  BRIDGE_REMOTE_BIN   远端执行的二进制 (默认 pi)
  BRIDGE_LOCAL_BIN    本地兜底二进制 (默认 /usr/local/bin/pi)
  BRIDGE_LOG          shim 日志路径
  BRIDGE_FALLBACK     1/0 是否允许回退本地 (默认 1)
`, Version)
}
