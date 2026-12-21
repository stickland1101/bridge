//go:build windows

package server

import (
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// newProcCommand 解析 Windows 的 npm 包装器：pi/claude 这类 CLI 常以
// pi.cmd / claude.cmd 发行，CreateProcess 不能直接执行 .cmd，必须经 cmd.exe。
// 解析不到（例如已经是 .exe 或系统命令）时保持原样。
func newProcCommand(argv []string) *exec.Cmd {
	if len(argv) == 0 {
		return exec.Command("")
	}
	name := argv[0]
	if !strings.ContainsAny(name, `/\`) {
		if p, err := exec.LookPath(name); err == nil {
			name = p
		}
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".cmd", ".bat":
		// Keep the quoted command string intact: cmd.exe /s strips the outer
		// quotes, so a path like C:\Program Files\nodejs\pi.cmd needs its own
		// wrapping pair. Go's argv escaping uses backslash-escaped quotes which
		// cmd.exe cannot parse, so supply the raw command line directly.
		command := cmdExeCommandString(name, argv[1:])
		cmd := exec.Command("cmd.exe", "/d", "/s", "/c", command)
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: "cmd.exe /d /s /c " + command}
		return cmd
	}
	return exec.Command(name, argv[1:]...)
}
