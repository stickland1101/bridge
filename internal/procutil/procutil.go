// Package procutil 提供 bridge 拉起子进程时的统一安全属性。
//
// 背景：codeg 的 ACP adapter 由 codeg-server 直接 spawn，adapter 再 spawn CLI/
// shim/tool。如果 adapter 被 kill，而后代仍持有继承来的 ACP stdout 管道，
// codeg 的读线程就永远等不到 EOF，留下僵尸 acp-conn 线程。
//
// 平台差异集中在 *_unix.go / *_windows.go：
//   - Linux: Pdeathsig + Setpgid，按进程组发信号；
//   - Windows: CREATE_NEW_PROCESS_GROUP + Job Object（KILL_ON_JOB_CLOSE），
//     进程树终止走 TerminateJobObject / taskkill /T。
package procutil

import (
	"os"
	"os/exec"
	"syscall"
)

// ChildSysProcAttr 返回 bridge 拉起本地会话子进程时应使用的属性。
func ChildSysProcAttr() *syscall.SysProcAttr { return childSysProcAttr(false) }

// ChildSysProcAttrFor 在 ChildSysProcAttr 的基础上处理“前台交互”这一种情况。
//
// interactive 表示子进程会直接使用调用方的控制终端（用户在前台跑
// `bridge claude`，stdin 就是 tty）。这种场景**绝不能 Setpgid**：新进程组不是
// 终端的前台进程组，子进程第一次 read(2) 读终端会收到 SIGTTIN 并被停住，
// 表现是整个会话“卡死”。Windows 上交互式子进程也沿用调用方的控制台。
func ChildSysProcAttrFor(interactive bool) *syscall.SysProcAttr {
	return childSysProcAttr(interactive)
}

// ApplyChildSysProcAttr 设置平台子进程属性，并保留调用方在 cmd.SysProcAttr
// 里预置的平台字段（例如 Windows .cmd 包装所需的原始 CmdLine）。
func ApplyChildSysProcAttr(cmd *exec.Cmd, interactive bool) {
	applyChildSysProcAttr(cmd, interactive)
}

// IsTerminal 报告 f 是否是控制终端（字符设备即认定）。
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}

// SignalGroup 向 pid 所在的整个进程组/进程树发信号。
func SignalGroup(pid int, sig syscall.Signal) error {
	if pid <= 1 {
		return syscall.EINVAL
	}
	return signalGroup(pid, sig)
}

// SignalChild 按 spawn 时的实际选择转发信号。
//
// ownGroup 必须与 SysProcAttr 的进程组选择一致：自成组时发给整组（连孙进程
// 一起带走），否则只发给子进程本身。
func SignalChild(pid int, ownGroup bool, sig syscall.Signal) error {
	if ownGroup {
		return SignalGroup(pid, sig)
	}
	if pid <= 1 {
		return syscall.EINVAL
	}
	return signalPID(pid, sig)
}

// SignalPID 只向单个进程发信号（不碰进程组）。用于 sched/dash 这类
// 只有 PID、没有进程组所有权的调用点。
func SignalPID(pid int, sig syscall.Signal) error {
	if pid <= 1 {
		return syscall.EINVAL
	}
	return signalPID(pid, sig)
}

// Alive 报告 pid 是否仍存活（不判断是否僵尸）。
func Alive(pid int) bool {
	if pid <= 1 {
		return false
	}
	return alive(pid)
}

// SuspendGroup 冻结整个进程组/进程树（Linux SIGSTOP，Windows NtSuspendProcess）。
func SuspendGroup(pid int) error {
	if pid <= 1 {
		return syscall.EINVAL
	}
	return suspendGroup(pid)
}

// ResumeGroup 解冻整个进程组/进程树。
func ResumeGroup(pid int) error {
	if pid <= 1 {
		return syscall.EINVAL
	}
	return resumeGroup(pid)
}

// AttachJob 在 cmd.Start() 成功后调用。Windows 上把子进程放进
// kill-on-close 的 Job Object，父进程异常退出时由内核收掉整棵树；
// 其它平台是 no-op。失败不返回错误：清理还有 terminateGroup 兜底，
// 不应因为 Job 不可用（嵌套 Job 限制等）让会话起不来。
func AttachJob(cmd *exec.Cmd) { attachJob(cmd) }
