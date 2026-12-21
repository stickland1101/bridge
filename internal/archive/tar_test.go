package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func makeTar(t *testing.T, entries map[string]string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return &buf
}

func TestExtractRejectsTraversal(t *testing.T) {
	bad := []string{
		"../escape.txt",
		"a/../../escape.txt",
		"/etc/passwd",
	}
	for _, name := range bad {
		dest := t.TempDir()
		buf := makeTar(t, map[string]string{name: "pwned"})
		if _, err := ExtractTarGz(buf, dest); err == nil {
			t.Fatalf("路径 %q 应被拒绝", name)
		}
	}
}

func TestExtractHappyPath(t *testing.T) {
	dest := t.TempDir()
	buf := makeTar(t, map[string]string{
		"a.txt":     "hello",
		"sub/b.txt": "world",
	})
	n, err := ExtractTarGz(buf, dest)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("期望 2 个文件, got %d", n)
	}
	b, err := os.ReadFile(filepath.Join(dest, "sub", "b.txt"))
	if err != nil || string(b) != "world" {
		t.Fatalf("内容不符: %q %v", b, err)
	}
}

func TestRoundTripSkipsHeavyDirs(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "keep.txt"), []byte("keep"), 0o644)
	os.MkdirAll(filepath.Join(src, "node_modules", "x"), 0o755)
	os.WriteFile(filepath.Join(src, "node_modules", "x", "big.js"), []byte("junk"), 0o644)

	var buf bytes.Buffer
	if err := TarGz(&buf, src, Options{}); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	n, err := ExtractTarGz(&buf, dest)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("应只打包 1 个文件, got %d", n)
	}
	if _, err := os.Stat(filepath.Join(dest, "node_modules")); err == nil {
		t.Fatal("node_modules 不应被传输")
	}
}

func TestExtractRejectsSymlinkInDest(t *testing.T) {
	dest := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dest, "link")); err != nil {
		t.Skipf("无法创建软链: %v", err)
	}
	buf := makeTar(t, map[string]string{"link/pwned.txt": "pwned"})
	if _, err := ExtractTarGz(buf, dest); err == nil {
		t.Fatal("经过目标目录内软链的解包应被拒绝")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); err == nil {
		t.Fatal("文件被写到了软链指向的目录")
	}
}

func TestExtractKeepsExecutableBit(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\necho hi\n")
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg, Name: "run.sh", Mode: 0o755, Size: int64(len(body)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()

	dest := t.TempDir()
	if _, err := ExtractTarGz(&buf, dest); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dest, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("可执行位丢失: %v", fi.Mode().Perm())
	}
	if fi.Mode().Perm()&0o600 != 0o600 {
		t.Fatalf("读写位异常: %v", fi.Mode().Perm())
	}
}

func TestExtractDoesNotFollowExistingFileSymlink(t *testing.T) {
	dest := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dest, "file.txt")); err != nil {
		t.Skipf("无法创建软链: %v", err)
	}
	buf := makeTar(t, map[string]string{"file.txt": "pwned"})
	if _, err := ExtractTarGz(buf, dest); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(outside)
	if err != nil || string(b) != "keep" {
		t.Fatalf("软链目标被改写: %q %v", b, err)
	}
	b, err = os.ReadFile(filepath.Join(dest, "file.txt"))
	if err != nil || string(b) != "pwned" {
		t.Fatalf("解包结果异常: %q %v", b, err)
	}
}

// 解包总量必须有上限，否则很多个小文件/高压缩比包可以无限写盘。
func TestExtractRejectsTotalSizeBomb(t *testing.T) {
	old := maxExtractTotalBytes
	maxExtractTotalBytes = 4
	defer func() { maxExtractTotalBytes = old }()

	dest := t.TempDir()
	buf := makeTar(t, map[string]string{"a.txt": "12345"})
	if _, err := ExtractTarGz(buf, dest); err == nil {
		t.Fatal("超过解包总量上限的包应被拒绝")
	}
	if _, err := os.Stat(filepath.Join(dest, "a.txt")); err == nil {
		t.Fatal("超限文件不应落盘")
	}
}

// dest 带尾斜杠时不能把合法条目误判成越界。
func TestExtractAllowsTrailingSlashDest(t *testing.T) {
	dest := t.TempDir()
	buf := makeTar(t, map[string]string{"a/b.txt": "ok"})
	if _, err := ExtractTarGz(buf, dest+string(os.PathSeparator)); err != nil {
		t.Fatalf("尾斜杠 dest 被误拒: %v", err)
	}
}
