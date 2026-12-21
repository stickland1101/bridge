package client

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"strconv"
	"strings"
	"testing"
)

// 本文件复刻 HIBERNATE-P1 的样本口径（148MiB / 2527 文件），用于
// 旧实现（整包内存）与流式实现（PushDirStream）的分配量/峰值 RSS 对照。
// 只在 -bench 或显式 env 打开时运行，普通 go test 不会碰它。

const (
	benchWorkspaceBytes = 148 << 20
	benchWorkspaceFiles = 2527
)

// benchWorkspace 生成（并按 env 复用一个）P1 口径的工作区。
// BRIDGE_BENCH_SRC 指向已生成完的目录时直接复用，避免每轮重复造 148MiB
// （新旧实现必须跑在同一份样本上才有可比性）。
func benchWorkspace(tb testing.TB) string {
	tb.Helper()
	dir := os.Getenv("BRIDGE_BENCH_SRC")
	if dir == "" {
		dir = tb.TempDir()
	}
	if _, err := os.Stat(filepath.Join(dir, ".ready")); err == nil {
		return dir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		tb.Fatal(err)
	}
	fillWorkspace(tb, dir)
	if err := os.WriteFile(filepath.Join(dir, ".ready"), []byte("1"), 0o644); err != nil {
		tb.Fatal(err)
	}
	return dir
}

func fillWorkspace(tb testing.TB, root string) {
	tb.Helper()
	per := benchWorkspaceBytes / benchWorkspaceFiles
	rng := rand.New(rand.NewSource(20261202))
	buf := make([]byte, 64<<10)
	for i := 0; i < benchWorkspaceFiles; i++ {
		// 目录层次做浅、文件名有变化，贴近真实工作区（不是 2527 个同层文件）。
		dir := filepath.Join(root, fmt.Sprintf("pkg%02d", i%24), fmt.Sprintf("m%02d", i%7))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			tb.Fatal(err)
		}
		size := per + rng.Intn(per/2)
		name := filepath.Join(dir, fmt.Sprintf("f%04d.txt", i))
		if err := writePseudoSource(name, size, rng, buf); err != nil {
			tb.Fatal(err)
		}
	}
}

// writePseudoSource 写 size 字节“源码样”内容：标识符密集、行结构重复，
// 压缩比接近真实代码（P1 实测 148MiB→31.4MiB ≈ 4.7:1）。
func writePseudoSource(name string, size int, rng *rand.Rand, buf []byte) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	defer f.Close()
	words := []string{"if", "for", "return", "func", "err", "ctx", "value", "index", "count", "name",
		"string", "bytes", "buffer", "writer", "reader", "path", "file", "dir", "node", "entry"}
	idents := make([]string, 512)
	for i := range idents {
		idents[i] = fmt.Sprintf("ident_%03d ", i)
	}
	nums := make([]string, 256)
	for i := range nums {
		nums[i] = fmt.Sprintf("%03d ", i)
	}
	written, n := 0, 0
	// 模版行：真实源码里大量行是“改几个 token 的拷贝”，这些长重复是 gzip
	// 压缩比的主要来源（P1 真实工作区 148MiB→31.4MiB ≈ 4.7:1）。
	tmpl := make([][]byte, 96)
	for i := range tmpl {
		line := make([]byte, 0, 96)
		for w := 0; w < rng.Intn(4)+1; w++ {
			line = append(line, words[rng.Intn(len(words))]...)
			line = append(line, ' ')
			line = append(line, idents[rng.Intn(len(idents))]...)
		}
		line = append(line, '\n')
		tmpl[i] = line
	}
	for written < size {
		b := buf[:0]
		for len(b) < len(buf)-128 {
			for i := 0; i < n%5; i++ {
				b = append(b, '\t')
			}
			if rng.Intn(10) < 6 {
				b = append(b, tmpl[rng.Intn(len(tmpl))]...)
				n++
				continue
			}
			for w := 0; w < rng.Intn(4)+1; w++ {
				switch rng.Intn(3) {
				case 0:
					b = append(b, words[rng.Intn(len(words))]...)
					b = append(b, ' ')
				case 1:
					b = append(b, idents[rng.Intn(len(idents))]...)
				default:
					b = append(b, nums[rng.Intn(len(nums))]...)
				}
			}
			b = append(b, '\n')
			n++
		}
		if written+len(b) > size {
			b = b[:size-written]
		}
		if _, err := f.Write(b); err != nil {
			return err
		}
		written += len(b)
	}
	return nil
}

// benchPushServer 丢弃请求体，只把上传链路本身计入基准。
func benchPushServer(tb testing.TB) *httptest.Server {
	tb.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			tb.Logf("读 body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	tb.Cleanup(srv.Close)
	return srv
}

// BenchmarkPushDirBuffered_Legacy 是流式化之前的实现（整包进 bytes.Buffer）。
func BenchmarkPushDirBuffered_Legacy(b *testing.B) {
	src := benchWorkspace(b)
	srv := benchPushServer(b)
	c := New(Backend{Name: "b", URL: srv.URL})
	b.SetBytes(int64(benchWorkspaceBytes))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := pushDirBufferedLegacy(c, context.Background(), src, "/work/bench", 0); err != nil {
			b.Fatalf("push: %v", err)
		}
	}
}

// BenchmarkPushDirStream 是流式实现（边压边写暂存文件）。
func BenchmarkPushDirStream(b *testing.B) {
	src := benchWorkspace(b)
	srv := benchPushServer(b)
	c := New(Backend{Name: "b", URL: srv.URL})
	b.SetBytes(int64(benchWorkspaceBytes))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.PushDirStream(context.Background(), src, "/work/bench", 0); err != nil {
			b.Fatalf("push: %v", err)
		}
	}
}

// TestPushDirPeakRSS 单跑一次推送并打印 VmHWM（整进程峰值 RSS，含 Go 堆外的
// 一切）。用两个独立进程才能把新旧实现的峰值分开——VmHWM 只增不减。
//
//	BRIDGE_BENCH_RSS=legacy|stream go test ./internal/client -run PeakRSS -v
func TestPushDirPeakRSS(t *testing.T) {
	mode := os.Getenv("BRIDGE_BENCH_RSS")
	if mode == "" {
		t.Skip("需要 BRIDGE_BENCH_RSS=legacy|stream（整进程峰值 RSS 口径）")
	}
	src := benchWorkspace(t)
	srv := benchPushServer(t)
	c := New(Backend{Name: "b", URL: srv.URL})

	var size int64
	var err error
	switch mode {
	case "legacy":
		size, err = pushDirBufferedLegacy(c, context.Background(), src, "/work/bench", 0)
	case "stream":
		size, err = c.PushDirStream(context.Background(), src, "/work/bench", 0)
	default:
		t.Fatalf("未知模式 %q", mode)
	}
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	hwm, rss := readRSSKB(t)
	t.Logf("mode=%s tar.gz=%.1f MiB VmHWM=%.1f MiB VmRSS=%.1f MiB",
		mode, float64(size)/(1<<20), float64(hwm)/1024, float64(rss)/1024)
}

// readRSSKB 从 /proc/self/status 读 VmHWM（峰值）与 VmRSS（当前）。
func readRSSKB(tb testing.TB) (hwm, rss int64) {
	tb.Helper()
	return readStatusKB(tb, "VmHWM"), readStatusKB(tb, "VmRSS")
}

func readStatusKB(tb testing.TB, key string) int64 {
	tb.Helper()
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		tb.Skipf("读不到 /proc/self/status: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, key+":") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			break
		}
		v, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			break
		}
		return v
	}
	return 0
}
