//go:build !windows

package server

import (
	"errors"
	"os"
	"strconv"

	"github.com/stickland1101/bridge/internal/fsinfo"
)

// verifyProcessOwner 确认 /proc/<pid> 存在且属于当前用户（root 例外）。
func verifyProcessOwner(pid int) error {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return errors.New("进程不存在")
	}
	uid, ok := fsinfo.UID(fi)
	if !ok {
		return errors.New("无法读取进程属主")
	}
	if uid != os.Getuid() && os.Getuid() != 0 {
		return errNotOwner
	}
	return nil
}
