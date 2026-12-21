package archive

// unreadablePerm / UnreadableFileError 是 HIB-WAKE-FIX 保留的严格失败辅助：
// 仍可供需要“带路径立即失败”的调用方使用。2026-12-03 起 push/manifest 的
// 默认 walk 已改为逐条跳过 + SkipStats 计数，不再用它在单文件 EACCES 上 abort。

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnreadablePermissionIsTyped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受 0000 权限限制")
	}
	dir := t.TempDir()
	bad := filepath.Join(dir, "locked.bin")
	if err := os.WriteFile(bad, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == bad {
			f, err := os.Open(p)
			if err != nil {
				if ue := unreadablePerm(p, err); ue != nil {
					return ue
				}
			} else {
				f.Close()
			}
		}
		return nil
	})
	if err == nil || !IsUnreadableFile(err) {
		t.Fatalf("权限错误应升级为 UnreadableFileError，实际 %v", err)
	}
	var ue *UnreadableFileError
	if !errors.As(err, &ue) || ue.Path != bad {
		t.Fatalf("错误里必须带路径: %+v", err)
	}
}

func TestUnreadableNonPermissionStaysFailOpen(t *testing.T) {
	if ue := unreadablePerm("/x", os.ErrNotExist); ue != nil {
		t.Fatalf("ENOENT 不应变成硬失败: %+v", ue)
	}
}
