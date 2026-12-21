// Package sessiontmp 把一个会话的临时目录钉在会话自己的 sessions 目录下，
// 避免同租约的多个 lane 共用 /tmp 时互相踩日志和临时文件。
//
// 执行端 buildEnvHome 默认写平台临时目录（Linux /tmp，Windows %TEMP%）。
// 控制面在 argv wrapper / acp envPairs 里覆盖；Windows 原生 serve 没有 POSIX
// wrapper，由 internal/server 在启动会话时把 TMP/TEMP/TMPDIR 直接注入子进程
// 环境（见 Env/DirFor），两边都保持同一形状。
package sessiontmp

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/remotepath"
)

const subDir = "tmp"

// Root 返回执行端上报的 pi sessions 根目录。
// 与 cmd/bridge 原先的 remoteSessionsDir 同规则：显式环境 > health > child_home。
func Root(h client.Health) string {
	// 与 piauth.RemoteAgentDir 同规则。这里不 import piauth：server 依赖
	// 本包，而 piauth 的测试又 import server，直接复用会形成测试 import 环。
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REMOTE_SESSION_DIR")); v != "" {
		return remotepath.Clean(v)
	}
	if v := strings.TrimSpace(h.PiSessionDir); v != "" && remotepath.IsAbs(v) {
		return remotepath.Clean(v)
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REMOTE_AGENT_DIR")); v != "" {
		return remotepath.Join(remotepath.Clean(v), "sessions")
	}
	if v := strings.TrimSpace(h.PiAgentDir); v != "" && remotepath.IsAbs(v) {
		return remotepath.Join(remotepath.Clean(v), "sessions")
	}
	if v := strings.TrimSpace(h.ChildHome); v != "" && remotepath.IsAbs(v) {
		return remotepath.Join(remotepath.Clean(v), ".pi", "agent", "sessions")
	}
	return "/tmp/.pi/agent/sessions"
}

// Dir 返回 sessions 根下的会话专属临时目录。根为空时不注入，
// 防止在拿不到 sessions 目录时把 TMPDIR 指到一个不存在的相对路径。
func Dir(sessionsRoot string) string {
	sessionsRoot = strings.TrimSpace(sessionsRoot)
	if sessionsRoot == "" {
		return ""
	}
	return remotepath.Join(remotepath.Clean(sessionsRoot), subDir)
}

// DirFor 在 Dir 的基础上再加一层会话 id，避免同一执行端上的多条会话
// 共用一个临时目录。id 会被限制成单个安全路径分量（拒绝分隔符与 ..），
// 这样远端传来的 id 不能把 TMPDIR 指到 sessions 根之外。
func DirFor(sessionsRoot, sessionID string) string {
	base := Dir(sessionsRoot)
	if base == "" {
		return ""
	}
	key := sanitizeID(sessionID)
	if key == "" {
		return base
	}
	return remotepath.Join(base, key)
}

// sanitizeID 只保留路径分量安全的字符；含 ".." 的 id 整体丢弃。
func sanitizeID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(id))
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" || strings.Contains(out, "..") {
		return ""
	}
	if len(out) > 96 {
		out = out[:96]
	}
	return out
}

// Env 返回把临时目录指向 dir 的环境变量。Windows 的 Node/CMD 认 TMP/TEMP
// 而不是 TMPDIR，所以 Windows 路径同时设三个；BRIDGE_SESSION_TMP 让执行端
// 下游（acp-remote）知道这是服务端已经建好的会话专属目录，不要再覆盖回
// 共享的 sessions/tmp。
func Env(dir string) map[string]string {
	if dir == "" {
		return nil
	}
	env := map[string]string{"TMPDIR": dir, "BRIDGE_SESSION_TMP": dir}
	if remotepath.IsWindowsAbs(dir) {
		env["TMP"] = dir
		env["TEMP"] = dir
	}
	return env
}

// Ensure 在执行端创建临时目录。创建失败只记日志并返回 false，
// 由调用方决定是否回退到执行端默认临时目录；绝不阻塞建会话。
func Ensure(ctx context.Context, c *client.Client, dir string, logf func(format string, args ...any)) bool {
	if dir == "" {
		return false
	}
	if c == nil {
		if logf != nil {
			logf("SESSION-TMP-MKDIR-FAIL dir=%s err=no client（TMPDIR 保持执行端默认，继续建会话）", dir)
		}
		return false
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req := client.ExecReq{
		Argv:     []string{"/bin/sh", "-c", `mkdir -p "$1"`, "sh", dir},
		Cwd:      "/tmp",
		TimeoutS: 10,
	}
	if remotepath.IsWindowsAbs(dir) {
		// 没有 sh：把 cwd 指到目标目录，服务端 handleExec 会 MkdirAll(cwd)；
		// 命令本身只做一次无副作用的 exit。不要用 PowerShell，SYSTEM 下执行
		// 策略可能拦脚本。
		req.Argv = []string{"cmd.exe", "/d", "/c", "exit", "0"}
		req.Cwd = dir
	}
	code, err := c.Exec(tctx, req, nil)
	if err != nil || code != 0 {
		if logf != nil {
			logf("SESSION-TMP-MKDIR-FAIL dir=%s code=%d err=%v（TMPDIR 保持执行端默认，继续建会话）", dir, code, err)
		}
		return false
	}
	return true
}

// MergeEnv 返回 envPairs 的副本，把临时目录设为 dir（覆盖已有同名项）。
// Windows 的 Node/CMD 认 TMP/TEMP 而不是 TMPDIR，所以 Windows 路径同时设三个；
// 不修改传入切片，避免多次换后端时把上一条租约的临时目录带过去。
func MergeEnv(envPairs []string, dir string) []string {
	env := Env(dir)
	if len(env) == 0 {
		return envPairs
	}
	keys := make(map[string]bool, len(env))
	for k := range env {
		keys[strings.ToUpper(k)] = true
	}
	out := make([]string, 0, len(envPairs)+len(env))
	for _, kv := range envPairs {
		if k, _, _ := strings.Cut(kv, "="); keys[strings.ToUpper(k)] {
			continue
		}
		out = append(out, kv)
	}
	// 固定顺序，测试与日志才可复现。
	for _, k := range []string{"TMPDIR", "TMP", "TEMP", "BRIDGE_SESSION_TMP"} {
		if v, ok := env[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}
