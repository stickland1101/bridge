//go:build windows

package fslock

import (
	"os"

	"golang.org/x/sys/windows"
)

// 锁整个文件：长度取 0xffffffff 的低/高位，避免文件增长后锁范围不够。
const lockRangeLow = 0xffffffff
const lockRangeHigh = 0xffffffff

func tryLock(f *os.File, exclusive bool) (bool, error) {
	flags := uint32(0)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	var ol windows.Overlapped
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, lockRangeLow, lockRangeHigh, &ol)
	if err == nil {
		return true, nil
	}
	if err == windows.ERROR_LOCK_VIOLATION || err == windows.ERROR_IO_PENDING {
		return false, nil
	}
	return false, err
}

func unlock(f *os.File) error {
	var ol windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, lockRangeLow, lockRangeHigh, &ol)
}
