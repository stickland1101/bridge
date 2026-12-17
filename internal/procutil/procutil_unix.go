//go:build !windows

package procutil

import (
	"os/exec"
	"syscall"
)

func childSysProcAttr(interactive bool) *syscall.SysProcAttr {
	if interactive {
		return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	}
	return &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
}

func applyChildSysProcAttr(cmd *exec.Cmd, interactive bool) {
	cmd.SysProcAttr = childSysProcAttr(interactive)
}

func signalGroup(pid int, sig syscall.Signal) error { return syscall.Kill(-pid, sig) }

func signalPID(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func suspendGroup(pid int) error { return syscall.Kill(-pid, syscall.SIGSTOP) }

func resumeGroup(pid int) error { return syscall.Kill(-pid, syscall.SIGCONT) }

func attachJob(*exec.Cmd) {}
