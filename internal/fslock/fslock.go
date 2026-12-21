// Package fslock 提供跨平台的文件级排他/共享锁。
//
// Linux/macOS 用 flock(2)；Windows 用 LockFileEx。锁的语义只覆盖「同一文件的
// 不同句柄互斥」——调用方仍要自己保证锁文件路径稳定（bridge 的惯例是
// data 文件旁边的 .lock，避免 rotate 后锁错 inode）。
package fslock

import (
	"os"
	"time"
)

// Lock 取锁（阻塞）。exclusive=false 为共享锁。
func Lock(f *os.File, exclusive bool) error {
	return LockTimeout(f, exclusive, 0)
}

// TryLock 尝试取锁，不阻塞。ok=false 表示锁被其他句柄持有。
func TryLock(f *os.File, exclusive bool) (ok bool, err error) {
	return tryLock(f, exclusive)
}

// LockTimeout 在 timeout 内重试取锁；timeout<=0 表示一直阻塞。
func LockTimeout(f *os.File, exclusive bool, timeout time.Duration) error {
	deadline := time.Time{}
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		ok, err := tryLock(f, exclusive)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return os.ErrDeadlineExceeded
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Unlock 释放 f 上的锁。未持锁时调用返回底层错误，调用方可忽略。
func Unlock(f *os.File) error { return unlock(f) }
