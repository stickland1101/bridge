//go:build linux

package server

import "syscall"

// PR_SET_DUMPABLE 让本进程的 /proc/<pid>/environ、mem 等只允许 root 读取。
// serve 的 token 在环境变量里，同 uid 的子进程默认可以读 /proc/<ppid>/environ
// 把 token 拿走；关掉 dumpable 后这条侧门被内核拒绝（子进程自己的环境里本来
// 就没有 token，见 buildEnvHome）。
const prSetDumpable = 4

// HardenNoDump 关闭本进程的 core dump/ptrace 可读性；返回内核错误便于启动日志告警。
func HardenNoDump() error {
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetDumpable, 0, 0, 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
