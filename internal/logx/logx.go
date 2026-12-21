// Package logx 提供 bridge 的结构化日志（log/slog，JSON 输出）。
//
// 现状：全仓库约 60 处 log.Printf，无级别、无统一字段，journal 里只能靠
// 文本 grep。迁移策略是“新代码走 slog、旧调用点逐步迁”，本包只提供安装
// 与构造入口，不一次性改写全部调用点（迁移清单见
// docs/observability-and-security-tradeoffs.md）。
//
// 级别由 BRIDGE_LOG_LEVEL 控制（debug|info|warn|error，默认 info，
// 非法值回落 info 并在安装时写一条告警到 stderr）；输出为 JSON，
// 每行含 time/level/msg，便于 journalctl -o json / Loki 直接解析。
package logx

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
)

var (
	installOnce sync.Once
	installed   *slog.Logger
)

// LevelFromEnv 解析 BRIDGE_LOG_LEVEL，非法值回落 slog.LevelInfo。
// 调用方用它在测试里注入不同的 lookup；生产路径用 LevelFromOSEnv。
func LevelFromEnv(v string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	case "info", "":
		return slog.LevelInfo
	default:
		return slog.LevelInfo
	}
}

// LevelValid 报告级别字符串是否合法（安装时用来决定是否告警）。
func LevelValid(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "debug", "info", "warn", "warning", "error", "":
		return true
	default:
		return false
	}
}

// New 构造一个写往 w 的 JSON slog.Logger（测试用；生产用 Install）。
func New(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}))
}

// Install 安装全局默认 slog.Logger（只安装一次，重复调用返回同一实例），
// 并把它设为 slog 的默认 logger。输出到 stderr，不改动标准 log 包的
// 输出——旧 log.Printf 调用点在迁移完成前保持原样。
func Install() *slog.Logger {
	installOnce.Do(func() {
		raw := os.Getenv("BRIDGE_LOG_LEVEL")
		level := LevelFromEnv(raw)
		installed = New(os.Stderr, level)
		slog.SetDefault(installed)
		if !LevelValid(raw) {
			installed.Warn("invalid BRIDGE_LOG_LEVEL, falling back to info", "value", raw)
		}
	})
	return installed
}

// Default 返回已安装的默认 logger，未安装时先安装。
func Default() *slog.Logger {
	return Install()
}
