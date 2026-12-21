package docbundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeDoc(t *testing.T, root, rel, body string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildIncludesOnlyVisibleMarkdown(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, "README.md", "# guides\n")
	writeDoc(t, root, "nested/execution-path-template.md", "# template\n")
	writeDoc(t, root, "notes.txt", "not a guide\n")
	writeDoc(t, root, ".hidden.md", "hidden\n")
	writeDoc(t, root, "nested/image.png", "not a markdown file\n")
	if err := os.Symlink(filepath.Join(root, "README.md"), filepath.Join(root, "linked.md")); err != nil {
		t.Fatal(err)
	}

	m, err := Build(root, Options{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	got := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		got = append(got, f.LogicalPath)
		if !strings.HasPrefix(f.LogicalPath, DefaultPrefix+"/") {
			t.Fatalf("logicalPath 不在默认前缀下: %+v", f)
		}
		if len(f.SHA256) != 64 || f.Size <= 0 {
			t.Fatalf("文件条目不完整: %+v", f)
		}
	}
	want := []string{
		DefaultPrefix + "/README.md",
		DefaultPrefix + "/nested/execution-path-template.md",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("files = %v, want %v", got, want)
	}

	// 同输入重复构建必须得到同一个整体 hash（跨进程/跨主机稳定）。
	m2, err := Build(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Hash != m2.Hash {
		t.Fatalf("重复构建 hash 不一致: %s vs %s", m.Hash, m2.Hash)
	}

	// 内容变化（即使大小相同）必须改变 hash。
	writeDoc(t, root, "README.md", "# GUIDE\n")
	m3, err := Build(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m3.Hash == m.Hash {
		t.Fatalf("内容变化后 hash 应变化")
	}
}

func TestWriteDirCopiesReadableBundleAndManifest(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, "README.md", "# executor guides\n\nread me on the lease\n")
	writeDoc(t, root, "executor-docs-on-lease.md", "# example\n")
	m, err := Build(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "staged")
	if err := WriteDir(root, out, m); err != nil {
		t.Fatalf("WriteDir: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(out, ManifestFile))
	if err != nil {
		t.Fatalf("读回 manifest: %v", err)
	}
	var got Manifest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("解析 manifest: %v", err)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("读回 manifest 校验失败: %v", err)
	}
	if got.Hash != m.Hash {
		t.Fatalf("读回 hash = %s, want %s", got.Hash, m.Hash)
	}
	body, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(DefaultPrefix+"/README.md")))
	if err != nil {
		t.Fatalf("租约侧读文档: %v", err)
	}
	if !strings.Contains(string(body), "read me on the lease") {
		t.Fatalf("读回内容不对: %q", body)
	}
	if strings.Contains(string(raw), root) || strings.Contains(string(raw), out) {
		t.Fatalf("manifest 泄露绝对路径: %s", raw)
	}
}

func TestWriteDirDetectsSourceDrift(t *testing.T) {
	root := t.TempDir()
	writeDoc(t, root, "README.md", "one\n")
	m, err := Build(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	writeDoc(t, root, "README.md", "two\n")
	if err := WriteDir(root, t.TempDir(), m); err == nil {
		t.Fatal("源文件变化后 WriteDir 应失败，而不是发布过期 manifest")
	}
}

func TestBuildRejectsUnsafeOrEmptyInputs(t *testing.T) {
	empty := t.TempDir()
	if _, err := Build(empty, Options{}); err == nil {
		t.Fatal("空目录应报错")
	}
	root := t.TempDir()
	writeDoc(t, root, "README.md", "x\n")
	for _, prefix := range []string{"/etc", "../escape", "docs/../escape", `docs\escape`} {
		if _, err := Build(root, Options{Prefix: prefix}); err == nil {
			t.Fatalf("非法前缀 %q 应被拒绝", prefix)
		}
	}
	if _, err := Build(filepath.Join(root, "missing"), Options{}); err == nil {
		t.Fatal("不存在的目录应报错")
	}
}

// TestRepositoryGuideBundle 是本机制的回归锚点：仓内 docs/executor-guides/
// 必须真的能被打包，且 manifest 里出现 README 与模板的仓库相对路径。
func TestRepositoryGuideBundle(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法定位测试文件")
	}
	repo := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	root := filepath.Join(repo, "docs", "executor-guides")
	m, err := Build(root, Options{})
	if err != nil {
		t.Fatalf("打包仓内 executor guides: %v", err)
	}
	paths := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		paths[f.LogicalPath] = true
	}
	for _, want := range []string{
		DefaultPrefix + "/README.md",
		DefaultPrefix + "/execution-path-template.md",
		DefaultPrefix + "/live-shape-gate-template.md",
		DefaultPrefix + "/wip-checkpoint-template.md",
		DefaultPrefix + "/executor-docs-on-lease.md",
	} {
		if !paths[want] {
			t.Fatalf("manifest 缺 %s: %+v", want, m.Files)
		}
	}
}
