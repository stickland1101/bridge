//go:build windows

package procutil

import (
	"os/exec"
	"syscall"
	"testing"
)

func TestApplyChildSysProcAttrPreservesCmdLine(t *testing.T) {
	const raw = `cmd.exe /d /s /c ""C:\Program Files\nodejs\pi.cmd" --x"`
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: raw}

	ApplyChildSysProcAttr(cmd, false)
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil")
	}
	if cmd.SysProcAttr.CmdLine != raw {
		t.Fatalf("CmdLine = %q, want preserved %q", cmd.SysProcAttr.CmdLine, raw)
	}
	if cmd.SysProcAttr.CreationFlags != syscall.CREATE_NEW_PROCESS_GROUP {
		t.Fatalf("CreationFlags = %#x, want CREATE_NEW_PROCESS_GROUP", cmd.SysProcAttr.CreationFlags)
	}

	cmd2 := exec.Command("cmd.exe")
	cmd2.SysProcAttr = &syscall.SysProcAttr{CmdLine: raw}
	ApplyChildSysProcAttr(cmd2, true)
	if cmd2.SysProcAttr.CmdLine != raw || cmd2.SysProcAttr.CreationFlags != 0 {
		t.Fatalf("interactive attrs = %#v", cmd2.SysProcAttr)
	}
}
