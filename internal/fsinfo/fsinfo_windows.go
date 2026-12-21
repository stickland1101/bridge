//go:build windows

package fsinfo

import (
	"os"

	"golang.org/x/sys/windows"
)

func fileUID(os.FileInfo) (int, bool) { return 0, false }

func fileInode(os.FileInfo) uint64 { return 0 }

func diskUsage(path string) (int64, int64, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	var freeToCaller, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeToCaller, &total, &free); err != nil {
		return 0, 0, false
	}
	return int64(total), int64(total - free), true
}
