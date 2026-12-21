package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

type fsTarEntry struct {
	name string
	body string
}

// tarInOrder 按给定顺序打包：测试需要“前面的条目已写入、后面的条目失败”
// 这种中途失败，map 无法保证顺序。
func tarInOrder(t *testing.T, entries []fsTarEntry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     e.name,
			Mode:     0o644,
			Size:     int64(len(e.body)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return &buf
}

// TestExtractIntoFailureLeavesDestEmpty 是 autopush “半写目录毒化”的回归测试。
//
// 旧实现直接就地解包：中途 EACCES/坏条目会让远端留下部分文件，而 autopush 只在
// `!Exists || Entries==0` 时推送，于是缺文件的树成了永久工作区，属主修好也不会
// 重传。新实现在 dest 为空/不存在时先解到同级临时目录，失败即整体丢弃。
func TestExtractIntoFailureLeavesDestEmpty(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	body := tarInOrder(t, []fsTarEntry{
		{name: "ok.txt", body: "written before the failure"},
		{name: "../escape.txt", body: "must fail"},
	})
	if _, err := extractInto(body, dest); err == nil {
		t.Fatal("expected extraction to fail on traversal entry")
	}
	ents, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("failed push left %d entries in dest (poisons future autopush)", len(ents))
	}
	left, err := filepath.Glob(filepath.Join(root, ".bridge-put-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("temp dir not cleaned: %v", left)
	}
}

func TestExtractIntoSucceedsIntoEmptyDest(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	body := tarInOrder(t, []fsTarEntry{
		{name: "a/one.txt", body: "1"},
		{name: "two.txt", body: "2"},
	})
	n, err := extractInto(body, dest)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("files = %d, want 2", n)
	}
	for _, rel := range []string{"a/one.txt", "two.txt"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Fatalf("%s missing: %v", rel, err)
		}
	}
	left, _ := filepath.Glob(filepath.Join(root, ".bridge-put-*"))
	if len(left) != 0 {
		t.Fatalf("temp dir not cleaned on success: %v", left)
	}
}

// TestExtractIntoKeepsNonEmptyDestInPlace：dest 已有内容时不走“临时目录+搬移”
// 的原子路径——那种目录不是这次推送创建的，不能被整体改写。
func TestExtractIntoKeepsNonEmptyDestInPlace(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := tarInOrder(t, []fsTarEntry{{name: "new.txt", body: "new"}})
	if _, err := extractInto(body, dest); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "keep.txt")); err != nil || string(b) != "keep" {
		t.Fatalf("existing file disturbed: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "new.txt")); err != nil {
		t.Fatalf("new file missing: %v", err)
	}
}

func TestDestEmpty(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "nope")
	if ok, err := destEmpty(missing); err != nil || !ok {
		t.Fatalf("missing path: ok=%v err=%v, want true/nil", ok, err)
	}
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, err := destEmpty(empty); err != nil || !ok {
		t.Fatalf("empty dir: ok=%v err=%v, want true/nil", ok, err)
	}
	if err := os.WriteFile(filepath.Join(empty, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := destEmpty(empty); err != nil || ok {
		t.Fatalf("non-empty dir: ok=%v err=%v, want false/nil", ok, err)
	}
}

// TestClipRejectReason：原因要进 Welcome 帧与日志行，必须单行、按 rune 截断。
func TestClipRejectReason(t *testing.T) {
	if got := clipRejectReason("  a\nb  "); got != "a b" {
		t.Fatalf("clipRejectReason = %q, want %q", got, "a b")
	}
	long := strings.Repeat("歧", maxRejectReasonBytes)
	got := clipRejectReason(long)
	if !utf8.ValidString(got) {
		t.Fatalf("clipped string is not valid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("clipped string should end with ellipsis: %q", got[len(got)-8:])
	}
	if len(got) > maxRejectReasonBytes+len("…") {
		t.Fatalf("clipped string too long: %d bytes", len(got))
	}
}
