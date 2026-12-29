// Package gitexec 收口 bridge 内散落的 exec.CommandContext(ctx, "git", ...)
// 调用 (decouple-3-httpx-git)。Run 语义按 internal/trunk ExecGit.Run
// characterization 冻结：CombinedOutput、成功返回 TrimSpace 后输出、
// 失败返回原始输出与 "git <args>: <err>: <trimmed out>" 错误。
package gitexec

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Cmd builds a git command bound to ctx, with Dir set when dir != "".
// Callers needing custom stdin/stdout/env wiring use Cmd directly;
// simple callers use Run.
func Cmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	return cmd
}

// Run executes git in dir with extra env (appended to os.Environ) and
// optional stdin, returning trimmed combined output on success.
func Run(ctx context.Context, dir string, env []string, stdin string, args ...string) (string, error) {
	cmd := Cmd(ctx, dir, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
