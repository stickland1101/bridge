package main

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestMCPBridgeWebSocketToTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	headerCh := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		hdr, _ := br.ReadString('\n')
		headerCh <- hdr
		buf := make([]byte, 4096)
		for {
			n, err := br.Read(buf)
			if n > 0 {
				_, _ = c.Write([]byte("PONG"))
			}
			if err != nil {
				return
			}
		}
	}()

	secret := []byte("0123456789abcdef0123456789abcdef")
	srv := httptest.NewServer(newMCPBridgeHandler(ln.Addr().String(), secret, "/v1/mcp"))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/mcp"
	h := map[string][]string{"X-Bridge-Mcp-Secret": {string(secret)}}
	ws, resp, err := websocket.DefaultDialer.Dial(wsURL, h)
	if err != nil {
		if resp != nil {
			t.Fatalf("dial: %v (http %d)", err, resp.StatusCode)
		}
		t.Fatal(err)
	}
	defer ws.Close()
	if err := ws.WriteMessage(websocket.TextMessage,
		[]byte(`{"args":["--parent-pid","1"],"cwd":"/work","home":"/tmp"}`)); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("PING")); err != nil {
		t.Fatal(err)
	}
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, data, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "PONG" {
		t.Fatalf("data=%q", data)
	}

	select {
	case hdr := <-headerCh:
		var m map[string]any
		if err := json.Unmarshal([]byte(hdr), &m); err != nil {
			t.Fatalf("header=%q err=%v", hdr, err)
		}
		if m["secret"] != string(secret) || m["cwd"] != "/work" || m["home"] != "/tmp" {
			t.Fatalf("header=%v", m)
		}
		args, _ := m["args"].([]any)
		if len(args) != 2 || args[0] != "--parent-pid" {
			t.Fatalf("args=%v", m["args"])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TCP relay 未收到头")
	}
}

func TestMCPBridgeClosesWebSocketWhenRelayEOF(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		br := bufio.NewReader(c)
		_, _ = br.ReadString('\n')
		_ = c.Close() // 模拟 relay 容量拒绝/空闲回收后立即 EOF
	}()

	secret := []byte("0123456789abcdef0123456789abcdef")
	srv := httptest.NewServer(newMCPBridgeHandler(ln.Addr().String(), secret, "/v1/mcp"))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/mcp"
	ws, _, err := websocket.DefaultDialer.Dial(wsURL,
		map[string][]string{"X-Bridge-Mcp-Secret": {string(secret)}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err := ws.WriteMessage(websocket.TextMessage,
		[]byte(`{"args":["--parent-pid","1"]}`)); err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = ws.ReadMessage()
	if err == nil {
		t.Fatal("relay EOF 后 WS 必须关闭")
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("relay EOF 后 WS 仍阻塞到读超时: %v", err)
	}
}

func TestMCPBridgeClientCloseClosesRelay(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	headerRead := make(chan struct{})
	relayEOF := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			relayEOF <- err
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		if _, err := br.ReadString('\n'); err != nil {
			relayEOF <- err
			return
		}
		close(headerRead)
		buf := make([]byte, 64)
		_, err = br.Read(buf)
		relayEOF <- err
	}()

	secret := []byte("0123456789abcdef0123456789abcdef")
	srv := httptest.NewServer(newMCPBridgeHandler(ln.Addr().String(), secret, "/v1/mcp"))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/mcp"
	ws, _, err := websocket.DefaultDialer.Dial(wsURL,
		map[string][]string{"X-Bridge-Mcp-Secret": {string(secret)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteMessage(websocket.TextMessage,
		[]byte(`{"args":["--parent-pid","1"]}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-headerRead:
	case <-time.After(3 * time.Second):
		t.Fatal("relay 未收到头")
	}
	_ = ws.Close()
	select {
	case err := <-relayEOF:
		if err == nil {
			t.Fatal("client 关闭后 relay 应读到 EOF")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client 关闭后 relay 未及时断开")
	}
}

func TestMCPBridgeRejectsWrongSecret(t *testing.T) {
	srv := httptest.NewServer(newMCPBridgeHandler("127.0.0.1:1",
		[]byte("0123456789abcdef0123456789abcdef"), "/v1/mcp"))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/mcp"
	h := map[string][]string{"X-Bridge-Mcp-Secret": {"wrong-secret"}}
	_, resp, err := websocket.DefaultDialer.Dial(wsURL, h)
	if err == nil {
		t.Fatal("错误密钥应被拒绝")
	}
	if resp == nil || resp.StatusCode != 401 {
		t.Fatalf("期望 401，得到 %+v (err=%v)", resp, err)
	}
}
