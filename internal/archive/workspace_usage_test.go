package archive

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceSyncExclusionsKeepSource(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/main.go":                strings.Repeat("m", 50),
		"src/core.go":                "package core\n",
		"core/keep.go":               "package keep\n",
		"core.go":                    "package root\n",
		".gitignore":                 "ignored.log\n",
		"ignored.log":                strings.Repeat("i", 200),
		".git/objects/pack/big.pack": strings.Repeat("g", 500),
		"build/app.bin":              strings.Repeat("b", 500),
		".cache/blob":                strings.Repeat("c", 500),
		"__pycache__/x.pyc":          strings.Repeat("p", 500),
		"node_modules/pkg/index.js":  strings.Repeat("n", 500),
		"sub/core":                   strings.Repeat("d", 500),
		"core.1234":                  strings.Repeat("d", 500),
		"crash.core":                 strings.Repeat("d", 500),
		"foo.o":                      strings.Repeat("o", 500),
	})
	kept := []string{
		".gitignore",
		"core.go",
		"core/keep.go",
		"src/core.go",
		"src/main.go",
	}
	bad := []string{
		"ignored.log", ".git/objects/pack/big.pack", "build/app.bin", ".cache/blob",
		"__pycache__/x.pyc", "node_modules/pkg/index.js", "sub/core", "core.1234", "crash.core", "foo.o",
	}

	usage, err := MeasureWorkspace(root, Options{MaxFileSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	wantTotal := int64(0)
	for _, rel := range kept {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		wantTotal += int64(len(raw))
	}
	if usage.TotalBytes != wantTotal {
		t.Fatalf("MeasureWorkspace total = %d, want %d", usage.TotalBytes, wantTotal)
	}
	if usage.LargestPath != "src/main.go" {
		t.Fatalf("最大项 = %s, want src/main.go", usage.LargestPath)
	}

	m, err := BuildWorkspaceManifest(root, Options{MaxFileSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	got := manifestByPath(m)
	for _, rel := range kept {
		if _, ok := got[rel]; !ok {
			t.Errorf("源码/清单条目被误排除: %s", rel)
		}
	}
	for _, rel := range bad {
		if _, ok := got[rel]; ok {
			t.Errorf("可再生/忽略条目不应进清单: %s", rel)
		}
	}

	var buf bytes.Buffer
	if err := TarGz(&buf, root, Options{MaxFileSize: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	names := tarEntryNames(t, buf.Bytes())
	for _, rel := range kept {
		if !names[rel] {
			t.Errorf("源码文件未进 tar: %s", rel)
		}
	}
	for _, rel := range bad {
		if names[rel] {
			t.Errorf("可再生/忽略条目进了 tar: %s", rel)
		}
	}
}
