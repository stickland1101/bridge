package main

// main() 全部逻辑都在 main 函数里、且错误路径调 os.Exit(1)，
// 因此成功路径在进程内直接调 main() 测，错误路径用子进程重跑测试二进制测。
// 若将来把 main() 拆成可测试的 run()，这些黑盒测试可直接改调 run()。

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/proto"
)

// fakeRelay：假装是 relay 的 /v1/session。收到 Meta 请求后发 Meta 帧，
// 等客户端发 stdin EOF，再回 stdout + exit 0。
func fakeRelay(t *testing.T) (*httptest.Server, *string) {
	t.Helper()
	var mu sync.Mutex
	gotPath := ""
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		mu.Unlock()
		if r.URL.Path != "/v1/session" {
			http.NotFound(w, r)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		if err := c.WriteMessage(websocket.BinaryMessage, proto.MetaFrame(proto.Meta{
			PID: 123, Backend: "fake", Cwd: "/tmp", Argv: []string{"/bin/cat"},
		})); err != nil {
			return
		}
		// 等客户端的 stdin + Ctrl EOF。
		for {
			_, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			f, err := proto.Parse(msg)
			if err != nil || f.Type != proto.TypeCtrl {
				continue
			}
			var ctrl proto.Ctrl
			if json.Unmarshal(f.Data, &ctrl) == nil && ctrl.EOF {
				break
			}
		}
		_ = c.WriteMessage(websocket.BinaryMessage, proto.New(proto.TypeStdout, []byte("ECHO_VIA_WS_TUNNEL\n")))
		_ = c.WriteMessage(websocket.BinaryMessage, proto.ExitFrame(0))
		time.Sleep(200 * time.Millisecond)
	}))
	return srv, &gotPath
}

// runMain 用给定参数在进程内跑 main()，返回它写到 stdout 的内容。
// 只用于成功路径：main() 成功时正常返回；错误路径会 os.Exit，中断测试进程。
func runMain(args []string) string {
	oldArgs, oldStdout := os.Args, os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	os.Args = args
	main()
	_ = w.Close()
	os.Stdout, os.Args = oldStdout, oldArgs
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestMainSuccessWithFakeRelay(t *testing.T) {
	srv, gotPath := fakeRelay(t)
	defer srv.Close()
	out := runMain([]string{"wscheck", srv.URL, "test-token", "/tmp"})
	if !strings.Contains(*gotPath, "/v1/session?") {
		t.Fatalf("relay saw request %q, want /v1/session with query", *gotPath)
	}
	if !strings.Contains(*gotPath, "cwd=") || !strings.Contains(*gotPath, "arg=") {
		t.Fatalf("relay request missing cwd/arg query: %q", *gotPath)
	}
	if !strings.Contains(out, "META type=6") {
		t.Fatalf("output missing META frame: %q", out)
	}
	if !strings.Contains(out, "EXIT code=0") {
		t.Fatalf("output missing EXIT code=0: %q", out)
	}
	if !strings.Contains(out, "ECHO_VIA_WS_TUNNEL") {
		t.Fatalf("output missing echoed stdout: %q", out)
	}
	if !strings.Contains(out, "WS_TUNNEL_OK") {
		t.Fatalf("output missing WS_TUNNEL_OK: %q", out)
	}
}

// TestHelperMainChild 只在子进程里跑（见 runChild）：
// main() 的错误路径调 os.Exit，会直接结束进程，无法在测试进程内断言。
func TestHelperMainChild(t *testing.T) {
	if os.Getenv("WSCHECK_CHILD") != "1" {
		t.Skip("not a child invocation")
	}
	if os.Getenv("WSCHECK_URL") == "MISSING_ARGS" {
		os.Args = []string{"wscheck"}
	} else {
		os.Args = []string{"wscheck", os.Getenv("WSCHECK_URL"), "test-token", "/tmp"}
	}
	main()
	os.Exit(0) // main() 意外返回：成功路径不应出现在这里
}

// runChild 把测试二进制本身作为子进程重跑，只执行 TestHelperMainChild。
// GOCOVERDIR 是尽力而为：让 os.Exit 的子进程也能留下覆盖率数据（若运行时支持）。
func runChild(t *testing.T, url string) (string, int) {
	t.Helper()
	coverDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run", "^TestHelperMainChild$", "-test.v")
	cmd.Env = append(os.Environ(),
		"WSCHECK_CHILD=1",
		"WSCHECK_URL="+url,
		"GOCOVERDIR="+coverDir,
	)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run child: %v", err)
		}
		code = ee.ExitCode()
	}
	return buf.String(), code
}

func TestMainUnreachableRelay(t *testing.T) {
	out, code := runChild(t, "http://127.0.0.1:1")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; output:\n%s", code, out)
	}
	if !strings.Contains(out, "SESSION-ERR") {
		t.Fatalf("output missing SESSION-ERR:\n%s", out)
	}
}

func TestMainMissingArgs(t *testing.T) {
	// 无参数时给出用法并 exit 2，绝不 panic。
	out, code := runChild(t, "MISSING_ARGS")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; output:\n%s", code, out)
	}
	if !strings.Contains(out, "用法: wscheck") {
		t.Fatalf("output missing usage text:\n%s", out)
	}
	if strings.Contains(out, "panic") || strings.Contains(out, "index out of range") {
		t.Fatalf("missing args must not panic:\n%s", out)
	}
}
