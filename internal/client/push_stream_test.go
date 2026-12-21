package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stickland1101/bridge/internal/archive"
)

// 本文件是 HIB-STREAM-PUSH 的回归网：PushDirStream 把 tar.gz 从"整包进内存"
// 改成"边压边写暂存文件"，三条底线都要钉住——
//  1. 线上字节与旧实现逐字节一致（对端解包结果不变）；
//  2. 请求仍带准确 Content-Length（relay 对 chunked 支持不完整）；
//  3. 堆分配不再随压缩后体积线性增长，且任何失败路径都不留半成品。

// putCapture 记录一次 /v1/fs/put 看到的请求体与协议特征。
type putCapture struct {
	mu       sync.Mutex
	body     []byte
	sum      string
	size     int64
	contentL int64
	chunked  bool
	calls    int
}

func (p *putCapture) handler(t *testing.T, keep bool) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.calls++
		p.contentL = r.ContentLength
		p.chunked = len(r.TransferEncoding) > 0
		p.mu.Unlock()
		h := sha256.New()
		var sink io.Writer = h
		var buf bytes.Buffer
		if keep {
			sink = io.MultiWriter(h, &buf)
		}
		n, err := io.Copy(sink, r.Body)
		if err != nil {
			t.Logf("读取请求体失败（可能是有意的中断）: %v", err)
		}
		p.mu.Lock()
		p.size = n
		p.sum = hex.EncodeToString(h.Sum(nil))
		if keep {
			p.body = buf.Bytes()
		}
		p.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}
}

func (p *putCapture) snapshot() (sum string, size, contentL int64, chunked bool, calls int, body []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sum, p.size, p.contentL, p.chunked, p.calls, p.body
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// pushDirBufferedLegacy 是流式化之前的 PushDirBuffered 原样实现。
// 留着做"新旧字节一致性"对照——不是被测代码，是基准。
func pushDirBufferedLegacy(c *Client, ctx context.Context, localDir, remoteDir string, maxBytes int64) (int64, error) {
	var buf bytes.Buffer
	if err := archive.TarGz(&buf, localDir, archive.Options{MaxFileSize: 256 << 20}); err != nil {
		return 0, fmt.Errorf("archive %s: %w", localDir, err)
	}
	size := int64(buf.Len())
	if maxBytes > 0 && size > maxBytes {
		return size, fmt.Errorf("目录压缩后 %d bytes 超过上限 %d bytes", size, maxBytes)
	}
	return size, c.PutTar(ctx, remoteDir, bytes.NewReader(buf.Bytes()))
}

// TestPushDirStreamMatchesLegacyBytes：同一目录，新实现上传的 tar.gz 与旧实现
// 逐字节相同（sha256 相等），且请求仍是带 Content-Length 的非 chunked POST。
func TestPushDirStreamMatchesLegacyBytes(t *testing.T) {
	src := writeTree(t, map[string]string{
		"a.txt":           "hello",
		"sub/b.txt":       strings.Repeat("bridge stream push\n", 500),
		"sub/deep/c.json": `{"ok":true}`,
		"empty.txt":       "",
	})
	spool := t.TempDir()
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", spool)

	capNew := &putCapture{}
	srvNew := httptest.NewServer(capNew.handler(t, true))
	defer srvNew.Close()
	cNew := New(Backend{Name: "t", URL: srvNew.URL})
	sizeNew, err := cNew.PushDirStream(context.Background(), src, "/work/x", 0)
	if err != nil {
		t.Fatalf("PushDirStream: %v", err)
	}

	capOld := &putCapture{}
	srvOld := httptest.NewServer(capOld.handler(t, true))
	defer srvOld.Close()
	cOld := New(Backend{Name: "t", URL: srvOld.URL})
	sizeOld, err := pushDirBufferedLegacy(cOld, context.Background(), src, "/work/x", 0)
	if err != nil {
		t.Fatalf("legacy push: %v", err)
	}

	sumNew, n1, clNew, chunkNew, callsNew, bodyNew := capNew.snapshot()
	sumOld, n2, _, _, _, bodyOld := capOld.snapshot()

	if callsNew != 1 {
		t.Fatalf("PushDirStream 应该只发一次 put，实际 %d", callsNew)
	}
	if sizeNew != n1 || sizeNew != clNew {
		t.Fatalf("Content-Length 必须等于实际 body 长度：size=%d got=%d content-length=%d", sizeNew, n1, clNew)
	}
	if chunkNew {
		t.Fatalf("预同步推送不允许走 chunked（relay 会丢 body）：%v", chunkNew)
	}
	if !bytes.Equal(bodyNew, bodyOld) {
		t.Fatalf("新实现上传的字节与旧实现不同：new sha=%s(%d) old sha=%s(%d)", sumNew, n1, sumOld, n2)
	}
	if sizeNew != sizeOld {
		t.Fatalf("返回体积不一致：new=%d old=%d", sizeNew, sizeOld)
	}

	// 再落一层：解包后的内容必须一致（sha 相同已经蕴含，这里锁住"能解包"）。
	dst := t.TempDir()
	if _, err := archive.ExtractTarGz(bytes.NewReader(bodyNew), dst); err != nil {
		t.Fatalf("新实现产物解包失败: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "sub", "b.txt")); err != nil || string(b) != strings.Repeat("bridge stream push\n", 500) {
		t.Fatalf("解包内容错误: err=%v len=%d", err, len(b))
	}

	// 成功路径也不许留暂存文件。
	entries, err := os.ReadDir(spool)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("推送成功后暂存目录应为空，实际 %d 个", len(entries))
	}
}

// TestPushDirStreamAllocBounded 是"平台期根治"的核心断言：整包不进内存。
//
// 用不可压缩数据（crypto/rand）让压缩后体积≈原始体积，新旧差异最直观：
// 旧实现的 bytes.Buffer 会翻倍扩容到 ≈2×压缩体积，新实现只应留下 flate 窗口
// 量级的分配（P1 报告口径：63MiB → ~1MiB）。
func TestPushDirStreamAllocBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过分配基准")
	}
	const fileSize = 4 << 20
	src := t.TempDir()
	blob := make([]byte, fileSize)
	for i := 0; i < 3; i++ {
		if _, err := rand.Read(blob); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("rand-%d.bin", i)), blob, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	spool := t.TempDir()
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", spool)

	measure := func(push func(*Client) (int64, error)) (int64, uint64) {
		cap := &putCapture{}
		srv := httptest.NewServer(cap.handler(t, false))
		defer srv.Close()
		c := New(Backend{Name: "t", URL: srv.URL})
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		size, err := push(c)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("push 失败: %v", err)
		}
		return size, after.TotalAlloc - before.TotalAlloc
	}

	sizeNew, allocNew := measure(func(c *Client) (int64, error) {
		return c.PushDirStream(context.Background(), src, "/work/x", 0)
	})
	sizeOld, allocOld := measure(func(c *Client) (int64, error) {
		return pushDirBufferedLegacy(c, context.Background(), src, "/work/x", 0)
	})
	if sizeNew != sizeOld {
		t.Fatalf("新旧体积不一致: %d vs %d", sizeNew, sizeOld)
	}

	t.Logf("tar.gz 体积 %.1f MiB；旧实现分配 %.1f MiB，新实现分配 %.1f MiB",
		float64(sizeNew)/(1<<20), float64(allocOld)/(1<<20), float64(allocNew)/(1<<20))

	// 旧实现至少要长出 2× 压缩体积（最终缓冲 + 扩容历史）。
	if allocOld < uint64(2*sizeOld) {
		t.Fatalf("旧实现分配量口径异常（%.1f MiB < 2×%.1f MiB），基准不可信",
			float64(allocOld)/(1<<20), float64(sizeOld)/(1<<20))
	}
	// 新实现：与压缩体积无关，只有 flate 窗口 + 拷贝缓冲。4MiB 上限对 12MiB 包
	// 有 3 倍余量，同时远低于旧实现（数量级断言，不是逐字节断言）。
	const newLimit = 4 << 20
	if allocNew > newLimit {
		t.Fatalf("流式实现分配 %.1f MiB 超过上限 %.1f MiB",
			float64(allocNew)/(1<<20), float64(newLimit)/(1<<20))
	}
	if allocNew*4 > allocOld {
		t.Fatalf("新旧分配量差距不足 4 倍：new=%.1f MiB old=%.1f MiB",
			float64(allocNew)/(1<<20), float64(allocOld)/(1<<20))
	}
}

// TestPushDirStreamOverLimitFailsFast：超限在压缩过程中就失败——不占内存到
// 整包压完，也不把半个包推上去，且暂存文件被清理。
func TestPushDirStreamOverLimitFailsFast(t *testing.T) {
	src := writeTree(t, map[string]string{
		"big.txt": strings.Repeat("compressible payload\n", 20000),
	})
	spool := t.TempDir()
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", spool)

	cap := &putCapture{}
	srv := httptest.NewServer(cap.handler(t, false))
	defer srv.Close()
	c := New(Backend{Name: "t", URL: srv.URL})

	size, err := c.PushDirStream(context.Background(), src, "/work/x", 1<<10)
	if err == nil {
		t.Fatal("超过 maxBytes 必须显式报错")
	}
	if !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("错误文案应说明超限，得到 %v", err)
	}
	if _, _, _, _, calls, _ := cap.snapshot(); calls != 0 {
		t.Fatalf("超限应该在本地失败，不该发出 put 请求（实际 %d 次）", calls)
	}
	if size > 4<<10 {
		t.Fatalf("超限中止后不应继续写下去，size=%d", size)
	}
	entries, err := os.ReadDir(spool)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("超限失败后暂存目录应为空，实际 %d 个", len(entries))
	}
}

// TestPushDirStreamMidUploadFailureCleans：上传中途对端消失必须显式报错，
// 且暂存文件不留在盘上（半成品清理）。
func TestPushDirStreamMidUploadFailureCleans(t *testing.T) {
	src := t.TempDir()
	blob := make([]byte, 2<<20) // 不可压缩，保证对端 close 时客户端还在写
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("r%d.bin", i)), blob, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	spool := t.TempDir()
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", spool)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 收一点就断链：模拟 relay/对端中途掉线。
		_, _ = io.ReadFull(r.Body, make([]byte, 4096))
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				conn.Close()
				return
			}
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	c := New(Backend{Name: "t", URL: srv.URL})
	_, err := c.PushDirStream(context.Background(), src, "/work/y", 0)
	if err == nil {
		t.Fatal("中途断链必须显式报错，不能吞掉")
	}
	if !strings.Contains(err.Error(), "/work/y") {
		t.Fatalf("错误信息应带上目标路径便于定位，得到 %v", err)
	}
	entries, rerr := os.ReadDir(spool)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(entries) != 0 {
		t.Fatalf("上传失败后暂存目录应为空，实际 %d 个", len(entries))
	}
}

// TestPushDirBufferedAliasStillStreams：旧名字保留给已有调用方，行为等同流式。
func TestPushDirBufferedAliasStillStreams(t *testing.T) {
	src := writeTree(t, map[string]string{"a.txt": "hello"})
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", t.TempDir())
	cap := &putCapture{}
	srv := httptest.NewServer(cap.handler(t, true))
	defer srv.Close()
	c := New(Backend{Name: "t", URL: srv.URL})
	size, err := c.PushDirBuffered(context.Background(), src, "/work/z", 0)
	if err != nil {
		t.Fatalf("PushDirBuffered: %v", err)
	}
	sum, n, cl, chunked, calls, body := cap.snapshot()
	if calls != 1 || sum == "" || n != size || cl != size || chunked {
		t.Fatalf("别名路径协议特征异常：calls=%d size=%d n=%d cl=%d chunked=%v", calls, size, n, cl, chunked)
	}
	if !bytes.HasPrefix(body, []byte{0x1f, 0x8b}) {
		t.Fatalf("body 应是 gzip 流，前两字节 %x", body[:2])
	}
}

// TestPushDirStreamSpoolDirUnwritable：拿不到暂存文件时必须显式报错（不静默
// 退回内存缓冲），并给出可操作的提示。
func TestPushDirStreamSpoolDirUnwritable(t *testing.T) {
	src := writeTree(t, map[string]string{"a.txt": "hello"})
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", missing)
	c := New(Backend{Name: "t", URL: "http://127.0.0.1:1"})
	_, err := c.PushDirStream(context.Background(), src, "/work/x", 0)
	if err == nil {
		t.Fatal("暂存目录不可用时应报错")
	}
	if !strings.Contains(err.Error(), "BRIDGE_SYNC_SPOOL_DIR") {
		t.Fatalf("错误应提示可用 BRIDGE_SYNC_SPOOL_DIR 换目录，得到 %v", err)
	}
}
