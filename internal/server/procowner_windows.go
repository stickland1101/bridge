//go:build windows

package server

import (
	"errors"

	"github.com/stickland1101/bridge/internal/procutil"
)

// verifyProcessOwner：Windows 没有 uid。确认进程存在即可；能否结束由
// 服务账户的 ACL/权限决定，越权时 TerminateProcess 会返回 access denied。
func verifyProcessOwner(pid int) error {
	if !procutil.Alive(pid) {
		return errors.New("进程不存在")
	}
	return nil
}
