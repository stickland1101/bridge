package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// TestPushDirStreamAgainstRealServer 是本路的端到端兼容性回归：真实
// Handler（含 HMAC 校验、/v1/fs/put 解包）+ 真实 client.PushDirStream。
//
// 钉住三件事：
//   - 流式推送的请求能被现有执行端原样接受（认证/query/Content-Type 不变）；
//   - Content-Length 存在（是新实现的核心约束，relay 不吃 chunked）；
//   - 落盘内容与源目录一致，包括可执行位；destination 为空时走
//     “先解到同级临时目录再搬”的路径（与 autopush 场景一致）。
func TestPushDirStreamAgainstRealServer(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowedRoots: []string{root}})

	src := t.TempDir()
	mustWrite(t, filepath.Join(src, "a.txt"), "hello", 0o644)
	mustWrite(t, filepath.Join(src, "sub", "run.sh"), "#!/bin/sh\necho hi\n", 0o755)
	mustWrite(t, filepath.Join(src, "sub", "deep", "empty.dat"), "", 0o600)

	dest := filepath.Join(root, "ws")
	spool := t.TempDir()
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", spool)

	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})
	size, err := c.PushDirStream(context.Background(), src, dest, 0)
	if err != nil {
		t.Fatalf("PushDirStream: %v", err)
	}
	if size <= 0 {
		t.Fatalf("返回体积异常: %d", size)
	}

	for _, rel := range []string{"a.txt", "sub/run.sh", "sub/deep/empty.dat"} {
		want, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("%s 未落盘: %v", rel, err)
		}
		if string(got) != string(want) {
			t.Fatalf("%s 内容不一致: %q vs %q", rel, got, want)
		}
	}
	st, err := os.Stat(filepath.Join(dest, "sub", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("可执行位丢失: %v", st.Mode())
	}

	// 暂存文件不许留在控制面。
	entries, err := os.ReadDir(spool)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("推送后暂存目录应为空，实际 %d 个", len(entries))
	}

	// 再推一次到非空 dest（覆盖式合并路径），确认幂等且不会因为暂存文件残留失败。
	if _, err := c.PushDirStream(context.Background(), src, dest, 0); err != nil {
		t.Fatalf("重复推送失败: %v", err)
	}
}

// TestPushDirStreamBadGzipFails：坏包必须显式失败，不能被静默当成空工作区接住。
// （执行端按 Content-Length 读满就交给解包，“读到 EOF 即完成”这条旧语义
// 要求解包本身把关，不能靠长度兜底。）
func TestPushDirStreamBadGzipFails(t *testing.T) {
	root := t.TempDir()
	srv := newTestServer(t, Config{MaxJobs: 2, AllowedRoots: []string{root}})
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})
	// 直接把非 tar.gz 的字节当 body 推上去：解包必须显式失败。
	err := c.PutTar(context.Background(), filepath.Join(root, "ws"), strings.NewReader("not a gzip stream"))
	if err == nil {
		t.Fatal("坏包应被拒绝")
	}
	if !strings.Contains(err.Error(), "400") && !strings.Contains(err.Error(), "extract") {
		t.Fatalf("错误应体现解包失败，得到 %v", err)
	}
}

func mustWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
