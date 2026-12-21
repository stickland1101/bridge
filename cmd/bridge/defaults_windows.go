//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
)

// defaultRootsFlag 是 Windows 云桌面的默认可执行根：C:\work 加系统临时目录
// （agent 的 npm/pip 包装器与 shim 同步文件都落在 %TEMP%）。
func defaultRootsFlag() string {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	work := filepath.Join(drive+string(filepath.Separator), "work")
	return strings.Join([]string{work, os.TempDir()}, ",")
}

// defaultChildHomeFlag 必须落在默认 roots 里，否则 /v1/fs 与 exec 访问 pi
// 配置/会话目录会被 403 拒绝。与 Linux 的 /work/.home 对齐：C:\work\.home。
func defaultChildHomeFlag() string {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return filepath.Join(drive+string(filepath.Separator), "work", ".home")
}

// defaultAgentWorkDir 是远端 agent 产物的默认根（清单里的 adapter 路径）。
// 与默认 roots 的第一个根一致；child-home 在它下面的 .home。
func defaultAgentWorkDir() string {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return filepath.Join(drive+string(filepath.Separator), "work")
}
