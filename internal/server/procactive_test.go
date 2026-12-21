//go:build !windows

package server

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// groupIsActive 必须能区分"只有根进程"和"根进程 + 活跃子进程"。
// 这是避免静默长命令被误杀的核心判据。
func TestGroupIsActive(t *testing.T) {
	// 起一个自带进程组的长命令（sh 是根，sleep 是子进程）。
	//
	// 注意不能写 "sh -c 'sleep 30'"：dash/bash 对"最后一条命令"会直接 exec
	// 替换掉自己，PID 变成 sleep，组里根本没有子进程，判据测不出来。
	// 加 & wait 强制 sh 留在组里当根进程。
	cmd := exec.Command("sh", "-c", "sleep 30 & wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pgid := cmd.Process.Pid
	defer func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	deadline := time.Now().Add(3 * time.Second)
	for !groupIsActive(pgid) {
		if time.Now().After(deadline) {
			t.Fatalf("未探测到活跃子进程 (pgid=%d)", pgid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !groupAlive(pgid) {
		t.Fatal("groupAlive 应为 true")
	}
}

// 只有根进程、没有子进程时不应判定为"任务仍在执行"。
// 用当前测试进程所在的组（含 go test 自身，排除根后可能仍有其它进程），
// 这里用一个明确单进程的新进程组更可靠。
func TestGroupIsActiveSingleProcess(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pgid := cmd.Process.Pid
	defer func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()
	time.Sleep(50 * time.Millisecond)
	if groupIsActive(pgid) {
		t.Fatal("单进程组不应判定为有活跃子进程")
	}
	if !groupAlive(pgid) {
		t.Fatal("单进程组 groupAlive 应为 true")
	}
}

// 进程退出后两者都应为 false。
func TestGroupDead(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pgid := cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	_ = cmd.Wait()
	// 给 /proc 清理留一点时间。
	time.Sleep(100 * time.Millisecond)
	if groupAlive(pgid) {
		t.Fatal("进程退出后 groupAlive 应为 false")
	}
}
