//go:build !windows

package procutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestChildSysProcAttr(t *testing.T) {
	a := ChildSysProcAttr()
	if a == nil || !a.Setpgid || a.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("unexpected attrs: %+v", a)
	}
}

// TestPdeathsigKillsSpawnedChild 是僵尸 acp-conn 的防回归测试：
// 父进程被 SIGKILL 后，它用 ChildSysProcAttr 拉起的子进程必须一起死，
// 否则子进程会继续持有继承来的 ACP 管道，让 codeg 的读线程永远等不到 EOF。
func TestPdeathsigKillsSpawnedChild(t *testing.T) {
	if os.Getenv("PROCUTIL_HELPER") == "1" {
		child := exec.Command("/bin/sleep", "30")
		child.SysProcAttr = ChildSysProcAttr()
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(os.Getenv("PROCUTIL_PIDFILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o644); err != nil {
			os.Exit(4)
		}
		for {
			time.Sleep(time.Hour)
		}
	}

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	helper := exec.Command(os.Args[0], "-test.run=TestPdeathsigKillsSpawnedChild")
	helper.Env = append(os.Environ(), "PROCUTIL_HELPER=1", "PROCUTIL_PIDFILE="+pidFile)
	helper.Stdout, helper.Stderr = os.Stdout, os.Stderr
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = helper.Process.Kill()
		_, _ = helper.Process.Wait()
	}()

	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			childPID, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			if childPID > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper did not write child pid: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	// Wait 在 Kill 之后返回 signal: killed，属预期。
	_ = helper.Wait()

	deadline = time.Now().Add(5 * time.Second)
	for !processGone(childPID) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(childPID, syscall.SIGKILL)
			t.Fatalf("child %d survived parent SIGKILL", childPID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestChildSysProcAttrFor 守住交互式场景的边界：前台进程绝不能被 Setpgid。
// 否则子进程自成一组、不是终端前台组，第一次 read(2) 读 tty 就会 SIGTTIN 停住
// （2026-11-23 用 pty 实测：状态 T、waitpid 永不返回）。
func TestChildSysProcAttrFor(t *testing.T) {
	fg := ChildSysProcAttrFor(true)
	if fg == nil || fg.Setpgid {
		t.Fatalf("interactive child must not setsid/setpgid: %+v", fg)
	}
	if fg.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("interactive child still needs Pdeathsig: %+v", fg)
	}
	bg := ChildSysProcAttrFor(false)
	if !bg.Setpgid || bg.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("background child should be its own group: %+v", bg)
	}
}

func TestSignalChildRejectsBadPID(t *testing.T) {
	if err := SignalChild(0, false, syscall.SIGTERM); err == nil {
		t.Fatal("pid 0 must be rejected")
	}
	if err := SignalChild(1, false, syscall.SIGTERM); err == nil {
		t.Fatal("pid 1 must be rejected")
	}
	if err := SignalGroup(1, syscall.SIGTERM); err == nil {
		t.Fatal("group 1 must be rejected")
	}
}

func TestIsTerminalOnDevNull(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	// /dev/null 是字符设备，按本函数判据算“终端”——这里只验证不 panic、
	// 且普通文件一定不是终端。
	if IsTerminal(nil) {
		t.Fatal("nil must not be a terminal")
	}
	reg, err := os.CreateTemp(t.TempDir(), "f")
	if err != nil {
		t.Skip(err)
	}
	defer reg.Close()
	if IsTerminal(reg) {
		t.Fatal("regular file must not be a terminal")
	}
}

func processGone(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	// stat 形如 "pid (comm) S ..."；右括号后第一个字段是状态。
	i := strings.LastIndexByte(string(raw), ')')
	if i < 0 || i+2 >= len(raw) {
		return true
	}
	state := strings.TrimSpace(string(raw[i+1:]))
	return state == "" || state[0] == 'Z'
}
