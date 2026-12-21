package sched

import (
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/execstate"
)

// DeadMarkStaleAfter 是死亡标记的兜底复核时限（与 execstate.StaleAfter 同值）。
//
// relay 只有两种方式清标记：执行端重新注册（正常重连），或人工删文件。
// 如果 relay 在标死后永久失联（比如 relay 自己也在同一次故障里挂了），
// 标记就永远不会被清——执行端明明恢复了却再也接不到派发。所以 sched 侧
// 对超过该时长的标记按“可能误杀”处理：忽略标记，准入退回按实时探活判定
// （候选健康本来就是每次派发时现探的）。这不是清文件，只是本地不再相信。
const DeadMarkStaleAfter = execstate.StaleAfter

// DeadPath 是 relay 死亡标记文件的路径。空表示用默认路径
// （$BRIDGE_EXECUTOR_DEAD，否则 $HOME/.local/state/bridge/executor-dead.json）。
//
// 为什么是 state 目录而不是 config 目录：relay 容器里 ~/.config/bridge 是
// ro 挂载、根文件系统 read_only，只有 ~/.local/state/bridge 可写（见
// deploy/docker/compose.control.yml 与 ROOTFIX-L2 报告）。sched 与 relay
// 同宿主、共享 HOME，所以两边看到同一个文件。
func (s *ColabRuntimeState) deadPath() string {
	if s != nil && s.DeadPath != "" {
		return s.DeadPath
	}
	return execstate.DefaultDeadPath()
}

// ExecutorDead 报告某个执行端（relay 侧后端名，如 colab-b）是否被 relay
// 判死且尚未重新注册。超过 DeadMarkStaleAfter 的标记视为不存在。
func (s *ColabRuntimeState) ExecutorDead(name string, now time.Time) (execstate.Mark, bool) {
	if s == nil || name == "" {
		return execstate.Mark{}, false
	}
	path := s.deadPath()
	if path == "" {
		return execstate.Mark{}, false
	}
	return execstate.DeadViewFor(path).Mark(name, now)
}

// ExecutorDead 是 Manager 上的便捷入口（Colab 状态可能为 nil）。
func (m *Manager) ExecutorDead(name string, now time.Time) (execstate.Mark, bool) {
	if m == nil || m.Colab == nil {
		return execstate.Mark{}, false
	}
	return m.Colab.ExecutorDead(name, now)
}

func deadNames(names ...string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		dup := false
		for _, seen := range out {
			if seen == n {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, n)
		}
	}
	return out
}

// DeadReason 是死亡标记的准入/日志文案。
func DeadReason(m execstate.Mark) string {
	r := strings.TrimSpace(m.Reason)
	if r == "" {
		r = "relay disconnect（无原因记录）"
	}
	age := ""
	if t := m.Time(); !t.IsZero() {
		age = fmt.Sprintf(", %.0fs ago", time.Since(t).Seconds())
	}
	return "executor dead by relay (" + r + age + ")"
}
