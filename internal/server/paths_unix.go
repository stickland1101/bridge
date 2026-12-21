//go:build !windows

package server

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func defaultChildHome() string { return os.TempDir() }

// platformBaseEnv 是 Linux 子进程的基础环境；PATH 固定为常见系统目录。
func platformBaseEnv(home, piDir string) []string {
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin",
		"HOME=" + home,
		"PI_CODING_AGENT_DIR=" + piDir,
		"PI_CODING_AGENT_SESSION_DIR=" + piSessionDirFor(piDir),
		"LANG=C.UTF-8",
		"TMPDIR=/tmp",
		"PYTHONUNBUFFERED=1",
		"PYTHONDONTWRITEBYTECODE=1",
		"NODE_OPTIONS=--max-old-space-size=4096",
	}
}

func defaultWorkDir() string { return "/work" }

func defaultProbePath() string { return "/" }

// splitAbsPath 把绝对路径拆成根 + 组件，供逐级软链解析使用。
func splitAbsPath(abs string) (string, []string) {
	root := string(filepath.Separator)
	return root, strings.Split(strings.TrimPrefix(abs, root), root)
}

var (
	sigStop = syscall.SIGSTOP
	sigCont = syscall.SIGCONT
)
