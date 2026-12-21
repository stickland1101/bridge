//go:build !windows

package client

// HIB-STREAM-PUSH-FIX 回归网（D1）：进程在推送进行中被信号终止（SIGTERM = 租约
// 回收常规停止信号；SIGKILL = 租约进程不可捕获的强杀）时，暂存目录不得留下
// bridge-push-*.tar.gz。修复方案是 CreateTemp 后立即 unlink 名字、只保留打开的
// fd，因此进程任何退出方式都不留名字残留。本测试用父子进程探针实证这一点：
//
//   - 父：go test 进程。起一个子进程（os.Args[0]，用环境变量标记进入探针模式）
//     跑 PushDirStream 推一个较大的不可压缩目录到一个「读一点就停住不读」的对端，
//     使推送长时间卡在传输中；轮询 spool 目录，确认暂存文件**从未以名字形式出现**
//     （修复后 unlink 生效，目录始终为空），随后对子进程发 SIGTERM 或 SIGKILL，
//     Wait 后断言 spool 目录零残留。
//   - 子：测试二进制自身（-test.run=TestZZPushStreamSignalChild），按
//     BRIDGE_SIGNAL_CHILD 环境变量进入「推送到慢速对端」逻辑，成功后挂住等信号。
//
// 该测试只在 Linux 上跑（依赖 syscall.Kill / SIGKILL）。修复前（仅 defer 清理）
// 此测试应 FAIL（残留 1 个文件）；修复后 PASS。

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	sigChildEnv  = "BRIDGE_STREAM_SIGNAL_CHILD"
	sigSpoolEnv  = "BRIDGE_STREAM_SIGNAL_SPOOL"
	sigTargetEnv = "BRIDGE_STREAM_SIGNAL_TARGET"
)

// slowSink 是一个只收一点就「挂住」的裸 TCP 对端：接受连接、读走少量字节后
// 保持连接打开但不再读。这样客户端的 body 会很快写满内核缓冲而阻塞在
// HTTP 写入上，PushDirStream 停留在「正在上传、暂存文件已存在」的窗口里，
// 便于父进程在该窗口内发信号。
func startSlowSink(t *testing.T) (addr string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// 读掉一小段（HTTP 头 + 一点 body），之后不再读。
		buf := make([]byte, 4096)
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = conn.Read(buf)
		_ = conn.SetReadDeadline(time.Time{})
		<-done // 挂住直到 stop()
	}()
	return ln.Addr().String(), func() {
		close(done)
		ln.Close()
	}
}

// TestZZPushStreamSignalChild 是探针子进程入口；不是常规用例。
func TestZZPushStreamSignalChild(t *testing.T) {
	if os.Getenv(sigChildEnv) != "1" {
		t.Skip("父进程探针入口；单独运行无意义")
	}
	src := os.Getenv(sigTargetEnv)
	target := os.Getenv(sigSpoolEnv)
	if src == "" || target == "" {
		t.Fatalf("子进程缺少环境变量：src=%q 对端=%q", src, target)
	}
	c := New(Backend{Name: "probe", URL: "http://" + target})
	_, err := c.PushDirStream(t.Context(), src, "/work/probe", 0)
	if err != nil {
		// 父进程发信号前对端不会正常回 200，这里主要是防御：若推送意外完成，
		// 说明父进程没能在窗口内发出信号（测试会由「推送已完成」超时暴露）。
		fmt.Fprintf(os.Stderr, "CHILD push returned err: %v\n", err)
		os.Exit(7)
	}
	// 若真推送成功（对端回 200），挂住等父进程发信号；这仍能验证残留语义。
	select {}
}

func TestPushStreamSignalLeavesNoSpool(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过进程信号探针")
	}

	signals := []struct {
		name string
		sig  syscall.Signal
	}{
		{"SIGTERM", syscall.SIGTERM},
		{"SIGKILL", syscall.SIGKILL},
	}

	for _, tc := range signals {
		t.Run(tc.name, func(t *testing.T) {
			// 大且不可压缩，保证 tar.gz ≈ 原始体积，推送在慢速对端上必然阻塞。
			src := t.TempDir()
			blob := make([]byte, 4<<20)
			if _, err := rand.Read(blob); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("r%d.bin", i)), blob, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			spool := t.TempDir()
			addr, stopSink := startSlowSink(t)
			defer stopSink()

			cmd := exec.Command(os.Args[0], "-test.run=TestZZPushStreamSignalChild", "-test.v")
			cmd.Env = append(os.Environ(),
				sigChildEnv+"=1",
				sigSpoolEnv+"="+addr,
				sigTargetEnv+"="+src,
				"BRIDGE_SYNC_SPOOL_DIR="+spool,
			)
			cmd.Stdout = os.Stderr
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatalf("启动子进程: %v", err)
			}
			childPID := cmd.Process.Pid
			exited := make(chan struct{})
			var waitErr error
			go func() {
				waitErr = cmd.Wait()
				close(exited)
			}()

			// 轮询：子进程应进入「推送中」窗口。修复后暂存名字从不出现，
			// 但推送会阻塞在对端上；父进程给 2s 建立连接、开始传输。
			// 用「子进程仍存活」作为已进入推送窗口的判据（推送阻塞 => 不退出）。
			deadline := time.Now().Add(5 * time.Second)
			select {
			case <-exited:
				t.Fatalf("子进程在发信号前就退出了（waitErr=%v）；慢速对端未生效", waitErr)
			case <-time.After(1500 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				t.Fatalf("超时未进入推送窗口")
			}

			// 修复后名字应从未出现（unlink 生效）。这里不断言「必须为空」的前置，
			// 因为修复前那一刻会有名字；我们只记录观察值，最终判定看 Wait 之后的残留。
			if names, _ := listSpool(spool); len(names) > 0 {
				t.Logf("发信号前 spool 目录观察到: %v（修复前会在此出现，修复后应为空）", names)
			}

			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatalf("向子进程发 %s: %v", tc.name, err)
			}

			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatalf("子进程未在 %s 后退出（pid=%d）", 10*time.Second, childPID)
			}

			names, err := listSpool(spool)
			if err != nil {
				t.Fatalf("列 spool 目录失败: %v", err)
			}
			if len(names) != 0 {
				t.Fatalf("子进程被 %s 终止后 spool 目录残留 %d 个文件: %v（D1 未修复）",
					tc.name, len(names), names)
			}
			t.Logf("%s：子进程退出后 spool 目录零残留", tc.name)
		})
	}
}

// listSpool 返回 spool 目录里所有 bridge-push-*.tar.gz 名字。
func listSpool(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "bridge-push-") && strings.HasSuffix(e.Name(), ".tar.gz") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// TestPushDirStreamRedirectReplay：修复改用 fd + GetBody(io.NewSectionReader) 后，
// 307 重定向重放仍要能完整重发 body。这里同时锁住一个细节：body 必须包成
// io.NopCloser，否则 transport 首发送完就关闭 fd，重放读到「file already closed」。
func TestPushDirStreamRedirectReplay(t *testing.T) {
	src := writeTree(t, map[string]string{
		"a.txt":     strings.Repeat("redirect replay payload\n", 20000),
		"sub/b.bin": strings.Repeat("\x00\x01\x02\x03", 4096),
	})
	spool := t.TempDir()
	t.Setenv("BRIDGE_SYNC_SPOOL_DIR", spool)

	var replayLen int64
	var replayCalls int
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/fs/put", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // 首发送：收完丢掉
		w.Header().Set("Location", "/replay")
		w.WriteHeader(http.StatusTemporaryRedirect) // 307：保方法保 body，触发 GetBody
	})
	mux.HandleFunc("/replay", func(w http.ResponseWriter, r *http.Request) {
		replayCalls++
		if r.Method != http.MethodPost {
			t.Errorf("307 重放应是 POST，实际 %s", r.Method)
		}
		replayLen, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(Backend{Name: "t", URL: srv.URL})
	size, err := c.PushDirStream(context.Background(), src, "/work/redir", 0)
	if err != nil {
		t.Fatalf("307 重定向推送应成功: %v", err)
	}
	if replayCalls != 1 {
		t.Fatalf("应恰好重放 1 次，实际 %d", replayCalls)
	}
	if replayLen != size {
		t.Fatalf("重放 body 长度不等：首发 %d，重放 %d", size, replayLen)
	}
	if names, _ := listSpool(spool); len(names) != 0 {
		t.Fatalf("重定向重放后 spool 应无残留，实际 %v", names)
	}
}
