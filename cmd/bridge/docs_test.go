package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/docbundle"
)

func TestCmdDocsBundleWritesManifestAndReadableDocs(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "README.md"), []byte("# lease guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "stage")
	js := captureStdout(t, func() {
		cmdDocs([]string{"bundle", "-dir", src, "-out", out, "-json"})
	})
	var m docbundle.Manifest
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatalf("解析 CLI JSON: %v\n%s", err, js)
	}
	if len(m.Files) != 1 || m.Files[0].LogicalPath != docbundle.DefaultPrefix+"/README.md" {
		t.Fatalf("manifest 文件列表不对: %+v", m.Files)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest 校验: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(m.Files[0].LogicalPath)))
	if err != nil {
		t.Fatalf("读 bundle 文档: %v", err)
	}
	if !strings.Contains(string(body), "lease guide") {
		t.Fatalf("bundle 内容不对: %q", body)
	}
	if _, err := os.Stat(filepath.Join(out, docbundle.ManifestFile)); err != nil {
		t.Fatalf("缺 manifest.json: %v", err)
	}
}
