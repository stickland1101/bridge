package main

// LANE-SESSION-SUSPEND-NOALT-DONE (2026-12-18)
//
// 无替代租约时的挂起（suspend）运行时：
//   - 挂起上限：BRIDGE_SESSION_SUSPEND_TTL（默认 2h，0/off=不限；兼容旧
//     BRIDGE_DISPATCH_WAIT 正值映射；BRIDGE_SESSION_MIGRATE_BUDGET 不再影响挂起）；
//   - 关闭开关：BRIDGE_SESSION_NOALT_SUSPEND=0/off/false/no/disable/disabled；
//   - 心跳：每 BRIDGE_SESSION_NOALT_HEARTBEAT（默认 60s）写 tasks phase=noalt-wait、
//     $/progress 帧 kind=bridge/noalt-suspend 与 MIGRATE-NOALT-HB 日志；
//   - 磁盘登记：~/.local/state/bridge/suspend/<pid>-<trace>.json，按 PID+starttime
//     判活；liveSuspendedCount() 超阈值（BRIDGE_SUSPEND_MAX_SESSIONS，默认 0=不限）
//     时新派发进入排队等待而不是继续拉起新远端会话。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

const (
	defaultNoAltSuspendTTL   = 2 * time.Hour
	defaultNoAltHeartbeat    = 60 * time.Second
	defaultSuspendMaxSession = 0
)

func envOff(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "off", "false", "no", "disable", "disabled":
		return true
	}
	return false
}

// noAltSuspendDisabled 报告是否显式关闭“无替代租约挂起”。
func noAltSuspendDisabled() bool {
	return envOff(os.Getenv("BRIDGE_SESSION_NOALT_SUSPEND"))
}

// noAltSuspendTTL 返回无替代租约挂起的窗口上限（0 表示不限，真正关闭挂起
// 走 BRIDGE_SESSION_NOALT_SUSPEND=0/off）。映射优先级：
//
//	BRIDGE_SESSION_SUSPEND_TTL > BRIDGE_DISPATCH_WAIT(仅正值) > 2h
//
// BRIDGE_SESSION_MIGRATE_BUDGET 不再映射为挂起窗口：它只约束单次迁移尝试
// 预算。旧实现把 10m 的 MIGRATE_BUDGET 当成 suspendCap，导致
// suspendDeadline == attemptDeadline，挂起放宽恒假（POOL-COLLAPSE-COLABH H4）。
// BRIDGE_SESSION_SUSPEND_TTL=0/off 表示挂起窗口不限（0=不限），要关闭挂起
// 请显式设置 BRIDGE_SESSION_NOALT_SUSPEND=0/off。
func noAltSuspendTTL() time.Duration {
	if noAltSuspendDisabled() {
		return 0
	}
	if raw, ok := os.LookupEnv("BRIDGE_SESSION_SUSPEND_TTL"); ok {
		v := strings.TrimSpace(raw)
		if v != "" {
			if envOff(v) {
				return 0
			}
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				return d
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_DISPATCH_WAIT")); v != "" && !envOff(v) {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultNoAltSuspendTTL
}

// noAltHeartbeatEvery 返回挂起心跳周期（默认 60s；非法/非正值回默认）。
func noAltHeartbeatEvery() time.Duration {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_NOALT_HEARTBEAT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultNoAltHeartbeat
}

// suspendMaxSessions 返回允许同时挂起的会话数阈值（默认 0=不限，0/off 关闭阈值）。
func suspendMaxSessions() int {
	v := strings.TrimSpace(os.Getenv("BRIDGE_SUSPEND_MAX_SESSIONS"))
	if v == "" {
		return defaultSuspendMaxSession
	}
	if envOff(v) {
		return 0
	}
	n := atoiOrTolerant(v, defaultSuspendMaxSession)
	if n < 0 {
		return 0
	}
	return n
}

// noAltSuspendEntry 是磁盘上的挂起登记项。StartTicks 用于防 PID 复用。
type noAltSuspendEntry struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	Trace      string `json:"trace"`
	Reason     string `json:"reason"`
	SinceMS    int64  `json:"since_ms"`
}

func suspendRegistryDir() string {
	return filepath.Join(dispatch.DefaultStateDir(), "suspend")
}

func safeSuspendName(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

func pruneSuspendedEntries(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	live := 0
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, de.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var e noAltSuspendEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			_ = os.Remove(path)
			continue
		}
		if !taskqueue.PIDAlive(e.PID, e.StartTicks) {
			_ = os.Remove(path)
			continue
		}
		live++
	}
	return live
}

// liveSuspendedCount 统计当前仍存活的挂起会话数（按 PID+starttime 判活）。
func liveSuspendedCount() int {
	return pruneSuspendedEntries(suspendRegistryDir())
}

// suspendCapReached 报告挂起会话数是否达到新派发排队阈值。
func suspendCapReached() bool {
	maxSessions := suspendMaxSessions()
	if maxSessions <= 0 {
		return false
	}
	return liveSuspendedCount() >= maxSessions
}

// registerNoAltSuspend 把本会话登记为挂起；返回幂等的释放函数。
// 写盘失败 fail-open（挂起本身不能被登记目录故障阻断）。
func registerNoAltSuspend(trace, reason string) func() {
	released := false
	var mu sync.Mutex
	release := func() {
		mu.Lock()
		defer mu.Unlock()
		if released {
			return
		}
		released = true
		path := filepath.Join(suspendRegistryDir(), fmt.Sprintf("%d-%s.json", os.Getpid(), safeSuspendName(trace)))
		_ = os.Remove(path)
	}
	dir := suspendRegistryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return release
	}
	pruneSuspendedEntries(dir)
	entry := noAltSuspendEntry{
		PID:        os.Getpid(),
		StartTicks: taskqueue.SelfStartTicks(),
		Trace:      trace,
		Reason:     reason,
		SinceMS:    time.Now().UnixMilli(),
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return release
	}
	path := filepath.Join(dir, fmt.Sprintf("%d-%s.json", entry.PID, safeSuspendName(trace)))
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return release
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
	return release
}

// emitNoAltHeartbeat 发一次挂起期心跳：task noalt-wait、$/progress 帧与 stderr 日志。
func (r *acpRunner) emitNoAltHeartbeat(from string, elapsed time.Duration, reason string, seq int) {
	elapsedRound := elapsed.Round(time.Second)
	result := fmt.Sprintf("elapsed=%s reason=%s suspend=true", elapsedRound, reason)
	r.migrateEvent("noalt-wait", from, "-", elapsed, result, false)
	r.logf("MIGRATE-NOALT-HB trace=%s seq=%d from=%s elapsed=%s reason=%s suspended=%d",
		r.cfg.trace, seq, from, elapsedRound, reason, liveSuspendedCount())
	params := map[string]any{
		"kind":      "bridge/noalt-suspend",
		"seq":       seq,
		"elapsedMs": elapsed.Milliseconds(),
		"reason":    reason,
		"message":   fmt.Sprintf("no_alternative_lease: suspended waiting for lease elapsed=%s reason=%s", elapsedRound, reason),
	}
	frame, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "$/progress",
		"params":  params,
	})
	if err == nil {
		r.writeUpstream(append(frame, '\n'))
	}
	if r.flushOut != nil {
		_ = r.flushOut()
	}
}
