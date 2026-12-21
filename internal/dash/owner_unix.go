//go:build !windows

package dash

import (
	"os"
	"strconv"

	"github.com/stickland1101/bridge/internal/fsinfo"
)

// sameUID 确认 /proc/<pid> 属于当前用户。
func sameUID(pid int) error {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return errStr("进程不存在")
	}
	uid, ok := fsinfo.UID(fi)
	if !ok {
		return errStr("无法读取进程属主")
	}
	if uid != os.Getuid() && os.Getuid() != 0 {
		return errStr("进程不属于当前用户")
	}
	return nil
}
