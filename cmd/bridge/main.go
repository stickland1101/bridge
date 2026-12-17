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

	"github.com/stickland1101/bridge/internal/memtune"
)

// Version 由构建参数注入。
var Version = "dev"

func main() {
	// 第二部署容器内存优化（可单项回滚）：GOMEMLIMIT/GOGC 默认值，env 显式设置优先。
	// 预计：常驻 ~40MiB 进程省 2-5MiB RSS；风险：突发堆变高时 GC 更频繁，
	// 可在 env 文件设 GOMEMLIMIT/GOGC 覆盖。
	memtune.Apply(memtune.Defaults{MemoryLimit: "96MiB", GCPercent: 75})
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	// 以 claude-bridge/claude-wrapper 命名（或软链）时，整体作为 claude
	// wrapper 运行。必须先于 --version：adapter 会用这个二进制做版本预检。
	if isClaudeWrapperName(os.Args[0]) {
		cmdAgentWrap(os.Args[1:])
		return
	}
	// 版本查询要先于 drop-in 分流：否则 "-v" 会被当成 shim 的选项，
	// 永远打不出版本号。版本握手（version + sha256）与 drift 也在这里入口。
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "-v", "--version", "version":
			cmdVersion(os.Args[2:])
			return
		}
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
	case "artifacts":
		cmdArtifacts(os.Args[2:])
	case "docs":
		cmdDocs(os.Args[2:])
	case "tasks":
		cmdTasks(os.Args[2:])
	case "dispatch":
		cmdDispatch(os.Args[2:])
	case "queue":
		cmdQueue(os.Args[2:])
	case "laneq":
		cmdLaneq(os.Args[2:])
	case "db":
		cmdDB(os.Args[2:])
	case "backtest":
		cmdBacktest(os.Args[2:])
	case "branch":
		cmdBranch(os.Args[2:])
	case "mcp-bridge":
		cmdMCPBridge(os.Args[2:])
	case "ui-proxy":
		cmdUIProxy(os.Args[2:])
	case "status":
		cmdStatus(os.Args[2:])
	case "dash":
		cmdDash(os.Args[2:])
	case "snapshot":
		cmdSnapshot(os.Args[2:])
	case "enroll":
		cmdEnroll(os.Args[2:])
	case "sync":
		cmdSync(os.Args[2:])
	case "session":
		cmdSession(os.Args[2:])
	case "sched":
		cmdSched(os.Args[2:])
	case "agent":
		cmdAgent(os.Args[2:])
	case "executor":
		cmdExecutor(os.Args[2:])
	case "executor-link":
		cmdExecutorLink(os.Args[2:])
	case "agentwrap":
		cmdAgentWrap(os.Args[2:])
	case "claude":
		cmdClaude(os.Args[2:])
	case "config":
		cmdConfig(os.Args[2:])
	case "admin":
		cmdAdmin(os.Args[2:])
	case "cred":
		cmdCred(os.Args[2:])
	case "version", "-v", "--version":
		cmdVersion(os.Args[2:])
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
  bridge exec     -cwd DIR [-timeout 300] [--why] [--fallback] [-wait 5m] -- <cmd> [args...]
  bridge artifacts list|ensure|gc [-backend colab]   # 幂等安装/校验/清理远端工件
  bridge docs     bundle [-dir DIR] [-out DIR] [-json]      # 生成租约可读的 executor 指南清单
  bridge tasks    list|show <trace> [-limit 20] [-json]   # trace 级任务历史
  bridge queue    list [-json]                           # exec -wait 跨进程票据
  bridge laneq    enqueue|list|cancel|serve|inbox-wake ... # lane 持久派发队列 + inbox 唤醒状态
  bridge db       health|migrate|import-laneq|import-relay|import-provider-status|cred-events|cred-denials|prune-cred-events  # 统一 DB（默认关闭；cred-* 只读查询）
  bridge backtest plan -config FILE [-changed a,b] [-requests] # 候选树与 digest（只读规划）
  bridge branch   cleanup -source BRANCH [-merged-into beta] [-json] # 合入后删源分支 + ls-remote 复核
  bridge dispatch show <dispatch_id> [-json]              # 派发幂等：ledger 事件 + 完成收据（只读）
  bridge queue    list [-json]                           # exec/acp-remote 排队票据
  bridge mcp-bridge [-listen :18995] [-target 127.0.0.1:18990]  # Colab ↔ codeg-mcp WebSocket 桥
  bridge ui-proxy  [-listen 127.0.0.1:18771] [-target http://127.0.0.1:3080]  # 本地 codeg UI ACP 视图补丁代理
  bridge version  [--json] | drift [--json] [--manifest FILE] [--reference PATH]  # 版本握手 + 组件漂移（逐份点名，UNKNOWN 不当 PASS）
  bridge status  [-v]
  bridge dash    -listen 127.0.0.1:8765 [-auth-file PATH]  # 凭据 0600 文件；-auth 已废弃
  bridge snapshot [-json] [-transcripts DIR] [-inbox DIR]  # keeper 只读复合快照（磁盘/内存/锁/转录/inbox）
  bridge sync     push|pull <local-dir>
  bridge session  ps|kill <id>|list|status   # 会话生命周期：逐条状态 / 按 id 销毁 / 容量 / 韧性配置
  bridge sched    status|leases|why <key>|reap  # 资源调度：本地水位 / 租约 / 解释放置 / 回收 codeg 残留
  bridge agent    list|load <id>|unload [--drain] [--purge] <id>|status <id>|reconcile # 自定义 agent 热装载/卸载
  bridge agent    create <id> [flags]           # remote agent 驱动：自动创建流水线（探环境→装 adapter→配认证→渲染 spec→注册→冒烟→登记）
  bridge executor ls|show|apply|check|relay # 执行端接入：一份策略 → backends.json/sched.json/relay
  bridge enroll                           # 设备侧：用一次性注册码兑换 token 并启动 serve
  bridge executor-link check|print|run [-config FILE]  # 通用执行端链路：配置驱动 tunnel/path-mirror，空目标空转
  bridge claude   -- <argv...>                # CLAUDE_CODE_EXECUTABLE 单入口：预检短路 + 调度分派
  bridge config   check [-restore] [-json]    # 配置断言：relay 绑回环 / nginx 443 隧道入口
  bridge admin    list|add|passwd|del|audit   # 管理面板管理员账号
  bridge cred     git-helper|lease|doctor|install  # lane 凭据面：单二进制内建 helper/租约/自检/安装

环境变量:
  BRIDGE_CONFIG       后端配置文件 (默认 ~/.config/bridge/backends.json)
  BRIDGE_REMOTE_BIN   远端执行的二进制 (默认 pi)
  BRIDGE_LOCAL_BIN    本地兜底二进制 (默认 /usr/local/bin/pi)
  BRIDGE_LOG          shim 日志路径
  BRIDGE_TASKS        任务生命周期日志 (默认 ~/.local/state/bridge/tasks.jsonl)
  BRIDGE_FALLBACK     1/0 是否允许回退本地 (默认 1)
`, Version)
}
