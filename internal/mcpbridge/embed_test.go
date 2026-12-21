package mcpbridge

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ClientScript 是内嵌的 executor 侧 Python 客户端；acp-remote 靠它在
// 临时执行端上安装 codeg-mcp 替代品，内容错了远端 MCP 会直接不可用。
func TestClientScriptNonEmpty(t *testing.T) {
	script := ClientScript()
	if len(script) < 1000 {
		t.Fatalf("ClientScript too short: %d bytes", len(script))
	}
	if !bytes.HasPrefix(script, []byte("#!/usr/bin/env python3")) {
		t.Fatalf("script does not start with python3 shebang: %q", script[:40])
	}
}

func TestClientScriptMarkers(t *testing.T) {
	script := string(ClientScript())
	for _, marker := range []string{
		"CODEG_MCP_WS_URL",   // 传输地址（环境变量 / URL 文件）
		"WS_GUID",            // WebSocket 握手 GUID
		"258EAFA5-E914-47DA", // 标准的 WS GUID 前缀
		"DEFAULT_URL",        // 默认中继地址
		"read_url",           // URL 来源：环境变量或 /tmp/.bridge-mcp.url
		"read_secret",        // 0600 secret 文件
		"class WSClient",     // 传输客户端
		"def main",           // 入口
	} {
		if !strings.Contains(script, marker) {
			t.Errorf("ClientScript missing marker %q", marker)
		}
	}
}

// 注释里写明：agent-backend 会话只有 python3 标准库，没有 websocket-client
// 也没有 pip。内嵌脚本一旦引入第三方依赖，在执行端上会直接 ImportError。
func TestClientScriptStdlibOnly(t *testing.T) {
	allowed := map[string]bool{
		"base64": true, "hashlib": true, "json": true, "os": true,
		"socket": true, "ssl": true, "struct": true, "sys": true,
		"threading": true, "time": true, "urllib.parse": true,
	}
	for _, line := range strings.Split(string(ClientScript()), "\n") {
		line = strings.TrimSpace(line)
		var mod string
		switch {
		case strings.HasPrefix(line, "import "):
			mod = strings.Fields(line)[1]
			mod = strings.TrimSuffix(mod, ",")
		case strings.HasPrefix(line, "from "):
			mod = strings.Fields(line)[1]
		default:
			continue
		}
		if !allowed[mod] {
			t.Errorf("non-stdlib or unexpected import %q (line: %q)", mod, line)
		}
	}
	if strings.Contains(string(ClientScript()), "import websocket") {
		t.Error("script imports third-party websocket package")
	}
}

func TestClientScriptStableAcrossCalls(t *testing.T) {
	a := ClientScript()
	b := ClientScript()
	if !bytes.Equal(a, b) {
		t.Fatal("ClientScript returned different bytes on consecutive calls")
	}
}

// 内嵌内容必须与源码文件一致，否则“改了 client.py 却没生效”只会在远端暴露。
func TestClientScriptMatchesSourceFile(t *testing.T) {
	onDisk, err := os.ReadFile("client.py")
	if err != nil {
		t.Fatalf("read client.py: %v", err)
	}
	if !bytes.Equal(onDisk, ClientScript()) {
		t.Fatalf("embedded script differs from client.py on disk (%d vs %d bytes)",
			len(ClientScript()), len(onDisk))
	}
}

// 语法错误在远端才暴露：执行端 python3 一启动就退出，MCP 全断。
// 有 python3 就在本地先编译一次。
func TestClientScriptCompilesWithPython3(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "client.py")
	if err := os.WriteFile(dst, ClientScript(), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(py, "-m", "py_compile", dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("py_compile failed: %v\n%s", err, out)
	}
}
