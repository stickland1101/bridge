//go:build windows

package sysprobe

import (
	"os"

	"github.com/stickland1101/bridge/internal/procutil"
)

// GroupRSSMB 返回一组进程（每个 pid 连同后代）的常驻内存之和（MiB）。
//
// Windows 没有 /proc，也没有 POSIX 进程组；serve 给每条会话建了 Job Object，
// 但这里只拿得到 leader pid。按 parent 链遍历进程树，用
// GetProcessMemoryInfo 的 WorkingSetSize 累加，覆盖 node/pi 等子进程。
// 一个都读不到返回 -1，与 Unix 实现保持“测不到”和“0MB”的区分。
func GroupRSSMB(pgids []int) int64 {
	if len(pgids) == 0 {
		return 0
	}
	var total int64
	seen := 0
	for _, pid := range pgids {
		if pid <= 0 {
			continue
		}
		if mb := procutil.TreeRSSMB(pid); mb >= 0 {
			total += mb
			seen++
		}
	}
	if seen == 0 {
		return -1
	}
	return total
}

// SelfRSSMB 返回当前进程的常驻内存（MiB）；读不到返回 -1。
func SelfRSSMB() int64 {
	return procutil.ProcessRSSMB(os.Getpid())
}
