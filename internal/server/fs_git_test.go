package server

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/client"
)

// MIGRATION-WORKTREE-PRESERVE（20261218）：真实 Handler + 真实 client 验证
// include_git=1 只影响显式请求，默认 /v1/fs/get 仍跳过 .git。
func TestGetTarWithGitAgainstRealServer(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowedRoots: []string{root}})
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})

	src := filepath.Join(root, "okx")
	mustWrite(t, filepath.Join(src, ".git", "HEAD"), "ref: refs/heads/main\n", 0o644)
	mustWrite(t, filepath.Join(src, ".git", "config"), "[core]\n", 0o644)
	mustWrite(t, filepath.Join(src, "code.txt"), "work\n", 0o644)
	rc, err := c.GetTarWithGit(context.Background(), src)
	if err != nil {
		t.Fatalf("GetTarWithGit: %v", err)
	}
	dest := t.TempDir()
	if _, err := archive.ExtractTarGz(rc, dest); err != nil {
		rc.Close()
		t.Fatalf("extract git tar: %v", err)
	}
	rc.Close()
	if len(mustGlob(t, filepath.Join(dest, ".git", "HEAD"))) == 0 {
		t.Fatalf("GetTarWithGit did not include .git")
	}

	rc2, err := c.GetTar(context.Background(), src)
	if err != nil {
		t.Fatalf("GetTar: %v", err)
	}
	dest2 := t.TempDir()
	if _, err := archive.ExtractTarGz(rc2, dest2); err != nil {
		rc2.Close()
		t.Fatalf("extract default tar: %v", err)
	}
	rc2.Close()
	if len(mustGlob(t, filepath.Join(dest2, ".git", "HEAD"))) != 0 {
		t.Fatalf("default GetTar must still skip .git")
	}
	if len(mustGlob(t, filepath.Join(dest2, "code.txt"))) != 1 {
		t.Fatalf("default GetTar missing worktree file")
	}
}

func mustGlob(t *testing.T, pattern string) []string {
	t.Helper()
	m, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
