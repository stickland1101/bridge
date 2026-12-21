//go:build windows

package dash

import "github.com/stickland1101/bridge/internal/procutil"

// sameUID：Windows 没有 uid，进程存在即交给 ACL 判定。
func sameUID(pid int) error {
	if !procutil.Alive(pid) {
		return errStr("进程不存在")
	}
	return nil
}
