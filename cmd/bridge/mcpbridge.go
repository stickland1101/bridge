package main

// mcp-bridge 把一条 WebSocket 接到控制面的 codeg-mcp-relay（127.0.0.1:18990）。
//
// 背景：执行端上的 codeg-mcp stdio client 需要把 MCP 流量送回控制面，因为
// codeg-mcp 必须与 codeg 同机（--parent-pid/delegation UDS 只在本机）。常驻
// 执行端用 SSH -R 解决；Colab 不能被控制面 SSH 回连，所以这里提供一个
// 可放到任意 HTTPS/WSS 入口后面的桥：
//
//	Colab codeg-mcp(ws client) ──wss──► mcp-bridge ──tcp──► 127.0.0.1:18990
//	                                                        └─ codeg-mcp-relay
//
// 鉴权：WebSocket 头 X-Bridge-Mcp-Secret 必须与 mcp-relay.secret 一致；
// 桥把同一个 secret 写进 TCP relay 的 JSON 头，参数由客户端首帧传入。
//
// 这是一个独立子命令，便于在不改动现有 relay 的情况下单独部署/回滚。

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

func cmdMCPBridge(args []string) {
	fs := flag.NewFlagSet("mcp-bridge", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:18995", "WebSocket 监听地址")
	target := fs.String("target", "127.0.0.1:18990", "控制面 codeg-mcp-relay TCP 地址")
	secretFile := fs.String("secret-file", defaultMCPRelaySecretPath(), "共享密钥文件（0600）")
	path := fs.String("path", "/v1/mcp", "WebSocket 路径")
	bufSize := fs.Int("buffer", int(envInt64("BRIDGE_MCP_BUFFER_SIZE", int64(defaultMCPBridgeBufferSize))), "WS/TCP 转发缓冲字节（默认 16KiB，env BRIDGE_MCP_BUFFER_SIZE；第二部署内存优化）")
	fs.Parse(args)

	secret, err := loadOrCreateMCPSecret(*secretFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-bridge: 读取密钥 %s: %v\n", *secretFile, err)
		os.Exit(1)
	}
	mux := newMCPBridgeHandlerWithBuffer(*target, secret, *path, *bufSize)
	log.Printf("mcp-bridge listen=%s target=%s secret=%s", *listen, *target, *secretFile)
	if err := http.ListenAndServe(*listen, mux); err != nil {
		log.Fatalf("mcp-bridge: %v", err)
	}
}

type mcpClientMeta struct {
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"`
	Home string   `json:"home"`
}

func defaultMCPRelaySecretPath() string {
	if v := os.Getenv("BRIDGE_MCP_SECRET_FILE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/mcp-relay.secret"
	}
	return filepath.Join(home, ".local", "state", "bridge", "mcp-relay.secret")
}

// loadOrCreateMCPSecret 读取 0600 密钥；不存在时生成新的并落盘。
// 生成只会发生在“第一次部署”，后续两端都用同一份文件。
func loadOrCreateMCPSecret(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		v := strings.TrimSpace(string(raw))
		if len(v) < 16 {
			return nil, fmt.Errorf("密钥太短（至少 16 字符）")
		}
		return []byte(v), nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	secret := []byte(hex.EncodeToString(b[:]))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(append(secret, '\n')); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	log.Printf("mcp-bridge: generated secret %s", path)
	return secret, nil
}

// 第二部署容器内存优化：每会话 MCP 转发缓冲从 32KiB 降到 16KiB。
// 预计每条活跃 MCP 会话省 32KiB（WS 读 + TCP 读缓冲），20 会话约 0.6MiB。
// 风险：大 JSON-RPC 帧拷贝次数增加，吞吐影响 <5%；可用 -buffer 或
// BRIDGE_MCP_BUFFER_SIZE 覆盖，范围 4KiB..1MiB。
const defaultMCPBridgeBufferSize = 16 << 10

// mcpBridgeWriteTimeout bounds one WS/TCP write so a stalled peer cannot keep
// the opposite direction (and its handler goroutine) alive forever.
const mcpBridgeWriteTimeout = 10 * time.Second

func clampMCPBridgeBuffer(n int) int {
	if n <= 0 {
		return defaultMCPBridgeBufferSize
	}
	if n < 4<<10 {
		return 4 << 10
	}
	if n > 1<<20 {
		return 1 << 20
	}
	return n
}

// newMCPBridgeHandler 构造可测试的 HTTP 处理器。secret 由调用方读取/生成。
func newMCPBridgeHandler(target string, secret []byte, path string) *http.ServeMux {
	return newMCPBridgeHandlerWithBuffer(target, secret, path,
		int(envInt64("BRIDGE_MCP_BUFFER_SIZE", int64(defaultMCPBridgeBufferSize))))
}

func newMCPBridgeHandlerWithBuffer(target string, secret []byte, path string, bufferSize int) *http.ServeMux {
	bufferSize = clampMCPBridgeBuffer(bufferSize)
	upgrader := websocket.Upgrader{
		CheckOrigin:     func(*http.Request) bool { return true },
		ReadBufferSize:  bufferSize,
		WriteBufferSize: bufferSize,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		got := []byte(strings.TrimSpace(r.Header.Get("X-Bridge-Mcp-Secret")))
		if len(got) == 0 || subtle.ConstantTimeCompare(got, secret) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()

		ws.SetReadDeadline(time.Now().Add(15 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil || mt != websocket.TextMessage {
			_ = ws.WriteControl(websocket.CloseMessage,
				[]byte("expected meta frame"), time.Now().Add(2*time.Second))
			return
		}
		var meta mcpClientMeta
		if err := json.Unmarshal(data, &meta); err != nil || len(meta.Args) > 64 {
			_ = ws.WriteControl(websocket.CloseMessage,
				[]byte("bad meta"), time.Now().Add(2*time.Second))
			return
		}
		for _, a := range meta.Args {
			if len(a) > 8192 || strings.ContainsAny(a, "\x00\n\r") {
				_ = ws.WriteControl(websocket.CloseMessage,
					[]byte("bad arg"), time.Now().Add(2*time.Second))
				return
			}
		}
		ws.SetReadDeadline(time.Time{})

		tcp, err := net.DialTimeout("tcp", target, 5*time.Second)
		if err != nil {
			_ = ws.WriteControl(websocket.CloseMessage,
				[]byte("relay unavailable"), time.Now().Add(2*time.Second))
			return
		}
		defer tcp.Close()

		hdr := map[string]any{"secret": string(secret), "args": meta.Args}
		if meta.Cwd != "" {
			hdr["cwd"] = meta.Cwd
		}
		if meta.Home != "" {
			hdr["home"] = meta.Home
		}
		raw, _ := json.Marshal(hdr)
		if _, err := tcp.Write(append(raw, '\n')); err != nil {
			return
		}

		var wmu sync.Mutex
		done := make(chan struct{})
		go func() {
			defer close(done)
			// Relay EOF/error must tear down WS too; otherwise the handler stays
			// blocked in ws.ReadMessage and the client never learns the relay is
			// gone (e.g. capacity rejection or idle reclaim).
			defer ws.Close()
			buf := make([]byte, bufferSize)
			for {
				n, err := tcp.Read(buf)
				if n > 0 {
					wmu.Lock()
					_ = ws.SetWriteDeadline(time.Now().Add(mcpBridgeWriteTimeout))
					werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n])
					wmu.Unlock()
					if werr != nil {
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				break
			}
			if len(data) == 0 {
				continue
			}
			_ = tcp.SetWriteDeadline(time.Now().Add(mcpBridgeWriteTimeout))
			if _, err := tcp.Write(data); err != nil {
				break
			}
		}
		// Wake both directions before waiting for the TCP->WS worker: closing
		// WS unblocks a pending write, closing TCP unblocks a pending read.
		_ = tcp.SetWriteDeadline(time.Time{})
		_ = ws.Close()
		_ = tcp.Close()
		<-done
	})
	return mux
}
