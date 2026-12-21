package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// MIGRATION-WORKTREE-PRESERVE（20261218）：普通同步保持跳过 .git，
// 隔离目录迁移整包必须能把 clone/worktree 的 .git 一起带走。
func TestTarGzIncludeGitKeepsGitMetadata(t *testing.T) {
	src := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".git/config", "[core]\n\trepositoryformatversion = 0\n")
	write(".git/HEAD", "ref: refs/heads/fix/okx\n")
	write("README.md", "hello\n")

	names := func(opt Options) map[string]bool {
		t.Helper()
		var buf bytes.Buffer
		if err := TarGz(&buf, src, opt); err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(bytes.NewReader(buf.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		tr := tar.NewReader(zr)
		out := map[string]bool{}
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			out[h.Name] = true
		}
		return out
	}

	def := names(Options{})
	if def[".git/config"] || def[".git/HEAD"] {
		t.Fatalf("default tar must skip .git: %v", def)
	}
	if !def["README.md"] {
		t.Fatalf("default tar missing worktree file: %v", def)
	}
	withGit := names(Options{IncludeGit: true})
	if !withGit[".git/config"] || !withGit[".git/HEAD"] || !withGit["README.md"] {
		t.Fatalf("IncludeGit tar missing entries: %v", withGit)
	}

	// linked worktree 形态：.git 是普通文件（gitdir: ...），也必须保留。
	wt := t.TempDir()
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /work/main/.git/worktrees/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := TarGz(&buf, wt, Options{IncludeGit: true}); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if _, err := ExtractTarGz(&buf, dest); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, ".git")); err != nil || string(b) == "" {
		t.Fatalf("worktree .git file lost: %q %v", b, err)
	}
}
