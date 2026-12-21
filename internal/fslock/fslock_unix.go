//go:build !windows

package fslock

import (
	"os"
	"syscall"
)

func lockHow(exclusive bool) int {
	if exclusive {
		return syscall.LOCK_EX
	}
	return syscall.LOCK_SH
}

func tryLock(f *os.File, exclusive bool) (bool, error) {
	err := syscall.Flock(int(f.Fd()), lockHow(exclusive)|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
		return false, nil
	}
	return false, err
}

func unlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
