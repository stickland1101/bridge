package server

import (
	"errors"
	"os/exec"
	"syscall"
)

// exitCode 把 exec 的错误转换成 shell 约定的退出码。
//
// 关键点：被信号杀死时 ExitCode() 返回 -1，直接透出去会变成 255，
// 上层无法区分"程序返回 255"和"被 SIGKILL"。
// 按 POSIX 惯例映射为 128+信号：SIGKILL(9) -> 137，SIGTERM(15) -> 143。
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		if c := ee.ExitCode(); c >= 0 {
			return c
		}
	}
	return -1
}
