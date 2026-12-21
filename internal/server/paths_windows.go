//go:build windows

package server

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// defaultChildHome 放在默认 roots（C:\work）下面，保证 /v1/fs 与 exec 的
// AllowedRoots 能覆盖 pi 的配置/会话目录；安装器也会显式传同一个路径。
func defaultChildHome() string { return filepath.Join(defaultWorkDir(), ".home") }

// defaultWorkDir 是 Windows 云桌面的默认 roots：C:\work（没有则用系统盘根）。
func defaultWorkDir() string {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return filepath.Join(drive+string(filepath.Separator), "work")
}

// defaultProbePath 用工作盘根（C:\work 所在分区）统计磁盘；目录还不存在时
// 退回系统盘根，避免首次 serve 时健康接口拿不到磁盘数字。
func defaultProbePath() string {
	p := defaultWorkDir()
	if _, err := os.Stat(p); err == nil {
		return p
	}
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return drive + string(filepath.Separator)
}

// splitAbsPath 把绝对路径拆成卷根（C:\ 或 \\server\share\）+ 组件。
// 不能像 Unix 那样固定用 "\" 当根：Windows 的卷名（C:）必须保留，否则
// C:\work\x 会被拆成 ["C:","work","x"] 并以 "\" 为起点，软链校验直接错位。
func splitAbsPath(abs string) (string, []string) {
	vol := filepath.VolumeName(abs)
	root := vol
	if root == "" {
		root = string(filepath.Separator)
	}
	if !strings.HasSuffix(root, string(filepath.Separator)) {
		root += string(filepath.Separator)
	}
	return root, strings.Split(strings.TrimPrefix(abs, root), string(filepath.Separator))
}

// Windows 没有 SIGSTOP/SIGCONT 的等价语义；面板/API 对这两个信号显式拒绝。
var (
	sigStop syscall.Signal = -1
	sigCont syscall.Signal = -1
)

// platformBaseEnv 在 Windows 上必须继承 PATH/PATHEXT/SystemRoot/COMSPEC 等；
// 固定成 Unix 列表会让子进程找不到 node/pi，CreateProcess 也可能因缺少
// SystemRoot 而行为异常。HOME/USERPROFILE 指到 -child-home（Node 的
// os.homedir 在 Windows 读 USERPROFILE）。
func platformBaseEnv(home, piDir string) []string {
	keep := map[string]bool{
		"PATH": true, "PATHEXT": true, "SYSTEMROOT": true, "SYSTEMDRIVE": true,
		"WINDIR": true, "COMSPEC": true, "PROGRAMFILES": true, "PROGRAMFILES(X86)": true,
		"PROGRAMW6432": true, "PROGRAMDATA": true, "ALLUSERSPROFILE": true,
		"APPDATA": true, "LOCALAPPDATA": true, "TEMP": true, "TMP": true,
		"NUMBER_OF_PROCESSORS": true, "PROCESSOR_ARCHITECTURE": true,
		"PROCESSOR_IDENTIFIER": true, "OS": true, "COMPUTERNAME": true,
		"USERNAME": true, "USERDOMAIN": true, "USERPROFILE": true, "HOME": true,
		"PI_CODING_AGENT_DIR": true, "PI_CODING_AGENT_SESSION_DIR": true,
		"TMPDIR": true, "LANG": true, "NODE_OPTIONS": true,
		"PYTHONUNBUFFERED": true, "PYTHONDONTWRITEBYTECODE": true,
	}
	out := make([]string, 0, len(keep)+4)
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "" || strings.HasPrefix(k, "=") || !keep[strings.ToUpper(k)] {
			continue
		}
		out = append(out, kv)
	}
	tmp := os.TempDir()
	out = append(out,
		"HOME="+home,
		"USERPROFILE="+home,
		"PI_CODING_AGENT_DIR="+piDir,
		"PI_CODING_AGENT_SESSION_DIR="+piSessionDirFor(piDir),
		"TMPDIR="+tmp,
		"TMP="+tmp,
		"TEMP="+tmp,
		"LANG=C.UTF-8",
		"PYTHONUNBUFFERED=1",
		"PYTHONDONTWRITEBYTECODE=1",
	)
	return out
}
