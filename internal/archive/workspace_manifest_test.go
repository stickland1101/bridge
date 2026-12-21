package archive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func manifestByPath(m *WorkspaceManifest) map[string]WorkspaceManifestEntry {
	out := make(map[string]WorkspaceManifestEntry, len(m.Manifest))
	for _, e := range m.Manifest {
		out[e.LogicalPath] = e
	}
	return out
}

func TestBuildWorkspaceManifestSkipsAndHashes(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":                          "module x\n",
		"src/a.go":                        "package a\n",
		"node_modules/x.js":               "skip me\n",
		".bridge-workspace-manifest.json": `{"manifest":[]}`,
	})
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	m, err := BuildWorkspaceManifest(root, Options{MaxFileSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	got := manifestByPath(m)
	if _, ok := got["node_modules/x.js"]; ok {
		t.Error("SkipDirs 未被应用")
	}
	if _, ok := got[WorkspaceManifestFile]; ok {
		t.Error("manifest 不应包含自身")
	}
	if _, ok := got["link"]; ok {
		t.Error("软链不应进清单")
	}
	if e := got["src/a.go"]; e.Size != int64(len("package a\n")) || len(e.SHA256) != 64 {
		t.Errorf("src/a.go 条目不对: %+v", e)
	}
	if m.Hash == "" || len(m.Hash) != 64 {
		t.Fatalf("整体 hash 缺失: %q", m.Hash)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("自产 manifest 校验失败: %v", err)
	}
	// entries 必须按逻辑路径排序，保证跨机器 hash 稳定。
	for i := 1; i < len(m.Manifest); i++ {
		if m.Manifest[i-1].LogicalPath >= m.Manifest[i].LogicalPath {
			t.Fatalf("entries 未排序: %v", m.Manifest)
		}
	}
}

func TestWorkspaceManifestHashDetectsContentDrift(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "one", "b/c.txt": "two"})
	first, err := BuildWorkspaceManifest(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// 大小不变、内容变化也必须变哈希。
	writeTree(t, root, map[string]string{"a.txt": "ONE"})
	second, err := BuildWorkspaceManifest(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Hash == second.Hash {
		t.Fatal("内容变化后整体 hash 应不同")
	}
	// 只改 mtime 不应影响 hash。
	mt := time.Unix(1700000000, 0)
	if err := os.Chtimes(filepath.Join(root, "b/c.txt"), mt, mt); err != nil {
		t.Skipf("chtimes: %v", err)
	}
	third, err := BuildWorkspaceManifest(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Hash != third.Hash {
		t.Fatal("mtime 变化不应影响 manifest hash")
	}
}

func TestParseWorkspaceManifestRejectsBadInput(t *testing.T) {
	good := WorkspaceManifest{Manifest: []WorkspaceManifestEntry{
		{LogicalPath: "a.txt", SHA256: strings.Repeat("a", 64), Size: 1},
	}}
	h, err := good.ComputeHash()
	if err != nil {
		t.Fatal(err)
	}
	good.Hash = h
	raw, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseWorkspaceManifest(raw); err != nil {
		t.Fatalf("合法 manifest 被拒: %v", err)
	}
	cases := map[string]string{
		"绝对路径":     `{"manifest":[{"logicalPath":"/etc/passwd","sha256":"` + strings.Repeat("a", 64) + `","size":1}],"hash":""}`,
		"上跳路径":     `{"manifest":[{"logicalPath":"../x","sha256":"` + strings.Repeat("a", 64) + `","size":1}],"hash":""}`,
		"重复路径":     `{"manifest":[{"logicalPath":"a","sha256":"` + strings.Repeat("a", 64) + `","size":1},{"logicalPath":"a","sha256":"` + strings.Repeat("b", 64) + `","size":2}],"hash":""}`,
		"hash 不匹配": `{"manifest":[{"logicalPath":"a","sha256":"` + strings.Repeat("a", 64) + `","size":1}],"hash":"` + strings.Repeat("f", 64) + `"}`,
	}
	for name, body := range cases {
		if _, err := ParseWorkspaceManifest([]byte(body)); err == nil {
			t.Errorf("%s: 应拒绝", name)
		}
	}
}
