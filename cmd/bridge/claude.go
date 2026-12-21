// bridge claude：codeg 的 CLAUDE_CODE_EXECUTABLE 单入口。
//
// 它接管了 deploy/claude-sched 的全部职责——启动预检短路、本地 claude 定位、
// resume/新会话分派——但把分派收进 Go：一份实现、可单测、日志统一。
// shell 入口因此退化成一行 `exec bridge claude -- "$@"`。
//
// 为什么不再用 shell 分派：
//   - 预检（--version / auth status）与真实会话的环境准备原本写在 sh 里，
//     和 agentwrap 的 Go 逻辑各写一遍，改一处忘一处；
//   - sh 无法区分"远端不可用"与"参数不认识"，失败只能静默退回；
//   - 分派规则需要回归测试（claude-sched 的分支只能靠人工试）。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// claudeStateDir 是 bridge 的状态目录；与 shim/sched 使用同一处。
func claudeStateDir() string {
	if d := os.Getenv("BRIDGE_STATE_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "/tmp"
	}
	return filepath.Join(home, ".local", "state", "bridge")
}

// setDefaultEnv 只在该变量未设置时赋值：显式配置永远优先于内置默认。
func setDefaultEnv(key, val string) {
	if os.Getenv(key) == "" {
		_ = os.Setenv(key, val)
	}
}

// isClaudeAuthStatus 判断是否是 codeg 的能力预检 `claude auth status`。
func isClaudeAuthStatus(args []string) bool {
	return len(args) >= 2 && args[0] == "auth" && args[1] == "status"
}

// claudeShortCircuit 判断这条 argv 是否完全不需要调度：
// 版本/认证探针不是会话，占名额会把真实会话挤到执行端，尤其在启动瞬间。
func claudeShortCircuit(args []string) bool {
	return isClaudePreflight(args) || isClaudeAuthStatus(args)
}

func cmdClaude(args []string) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}

	// agentwrap 与它派生的一切（shim、执行端子进程）共用这套默认值。
	setDefaultEnv("BRIDGE_AGENT", "claude")
	setDefaultEnv("BRIDGE_LOG", filepath.Join(claudeStateDir(), "claude-sched.log"))
	setDefaultEnv("BRIDGE_CLAUDE_REMOTE", "/opt/bridge/bin/claude")
	setDefaultEnv("BRIDGE_CLAUDE_MCP_RELAY", "/opt/bridge/bin/codeg-mcp-relay")
	if os.Getenv("BRIDGE_LOCAL_BIN") == "" {
		_ = os.Setenv("BRIDGE_LOCAL_BIN", claudeLocalBin())
	}

	// 预检直接 exec 本地 claude：不建 logger、不问调度器、退出码原样透传。
	if claudeShortCircuit(args) {
		bin := os.Getenv("BRIDGE_LOCAL_BIN")
		argv := append([]string{bin}, args...)
		if err := syscall.Exec(bin, argv, os.Environ()); err != nil {
			fmt.Fprintf(os.Stderr, "bridge claude: 启动 %s 失败: %v\n", bin, err)
			os.Exit(127)
		}
		return
	}

	// 其余（新会话 / --resume / -c）统一交给调度器；resume 的 transcript
	// 检查、affinity 钉、远端透明模式都在那里，不再有第二条 sh 分支。
	cmdAgentWrap(args)
}
