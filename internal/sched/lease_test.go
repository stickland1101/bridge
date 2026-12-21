package sched

import (
	"os"
	"testing"
)

// Alive 只认“进程还在且 starttime 对得上”的租约。
func TestLeaseAlive(t *testing.T) {
	self := os.Getpid()

	// 本进程：startTicks=0 是老租约（无 starttime）的写法，进程在即判活。
	if !(&Lease{PID: self}).Alive() {
		t.Fatal("本进程的租约应判活")
	}
	// 本进程 + 真实 starttime。
	if !(Lease{PID: self, StartTicks: SelfStartTicks()}).Alive() {
		t.Fatal("本进程 + 真实 starttime 应判活")
	}
	// 不存在的 PID。
	if (Lease{PID: 99999999, StartTicks: 1}).Alive() {
		t.Fatal("不存在的 PID 应判死")
	}
	// starttime 对不上（PID 复用）。
	if (Lease{PID: self, StartTicks: SelfStartTicks() + 1}).Alive() {
		t.Fatal("starttime 对不上的 PID 应判死")
	}
	// PID<=0 的租约。
	if (Lease{PID: 0}).Alive() {
		t.Fatal("PID<=0 的租约应判死")
	}
}
