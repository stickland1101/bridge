package main

// relay 是反向连接模式下的“汇聚点/中继”：
//
//   执行端 serve -connect ws://relay:PORT   主动外连并注册
//   控制面 shim 仍按原方式 HTTP/WSS 访问某个“虚拟后端地址”
//
// relay 为每个已注册后端在本机开一个监听端口（通过 -backend name=:port 指定），
// shim 的 backends.json 里把该后端的 url 指向这个本地端口。relay 把进来的每条
// TCP 连接映射成反向隧道上的一条逻辑流，转发给执行端；执行端把流接到自己的
// serve.Handler。字节原样透传，HMAC 签名首尾一致——relay 不解析业务字节。
//
// 空载语义：没有任何执行端挂载时，本后端“不存在”——后端端口上的请求立即
// 收到 503（空响应），shim 的健康探测因此判其不可用，会话回落到 local agent。
// 不做任何唤醒/启停。这是“空载即不生效”的核心。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// backendSpec: name=listenAddr，可重复指定。
type backendSpec struct {
	Name string
	Addr string
}

type backendList []backendSpec

func (b *backendList) String() string {
	parts := make([]string, 0, len(*b))
	for _, s := range *b {
		parts = append(parts, s.Name+"="+s.Addr)
	}
	return strings.Join(parts, ",")
}

func (b *backendList) Set(v string) error {
	name, addr, ok := strings.Cut(v, "=")
	if !ok || name == "" || addr == "" {
		return fmt.Errorf("格式应为 name=:port，收到 %q", v)
	}
	*b = append(*b, backendSpec{Name: name, Addr: addr})
	return nil
}

// relayAgent 是一条已注册的执行端反向隧道。
type relayAgent struct {
	name     string
	mux      *tunnel.Mux
	remote   string
	since    time.Time
	closedCh chan struct{}
	once     sync.Once
}

func (a *relayAgent) closed() <-chan struct{} { return a.closedCh }

func (a *relayAgent) markClosed() {
	a.once.Do(func() { close(a.closedCh) })
}

type relayServer struct {
	mu     sync.RWMutex
	agents map[string]*relayAgent
	token  string
	specs  []backendSpec
	replay *auth.ReplayCache // REGISTER 握手 nonce 去重，拒绝重放
}

func cmdRelay(args []string) {
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	listen := fs.String("listen", ":8780", "注册端点监听地址（WS，执行端主动连这里）")
	tokenEnv := fs.String("token-env", "RELAY_TOKEN", "共享密钥环境变量名（与执行端 BRIDGE_TOKEN 一致）")
	var specs backendList
	fs.Var(&specs, "backend", "后端 name=:port，可重复；shim 把对应 url 指向该端口")
	fs.Parse(normalizeBoolFlags(args))

	token := os.Getenv(*tokenEnv)
	if token == "" && len(specs) > 0 {
		log.Fatalf("环境变量 %s 为空：拒绝在无密钥状态下启动", *tokenEnv)
	}
	if token != "" && len(token) < 24 {
		log.Fatalf("密钥长度 %d 过短，至少 24 字符", len(token))
	}
	if len(specs) == 0 {
		log.Fatalf("至少需要一个 -backend name=:port（否则无后端可挂载）")
	}

	rs := &relayServer{
		agents: make(map[string]*relayAgent),
		token:  token,
		specs:  specs,
		replay: auth.NewReplayCache(),
	}

	// 允许的名字集合（来自 -backend），避免任意执行端注册占位。
	allowed := make(map[string]bool, len(specs))
	for _, s := range specs {
		allowed[s.Name] = true
	}

	upgrader := websocket.Upgrader{
		ReadBufferSize:  32 << 10,
		WriteBufferSize: 32 << 10,
		CheckOrigin:     func(*http.Request) bool { return true }, // 非浏览器客户端
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/tunnel/register", func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("REGISTER upgrade: %v", err)
			return
		}
		// 第一帧必须是注册 JSON，10 秒内完成。
		_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil || mt != websocket.TextMessage {
			log.Printf("REGISTER read: mt=%d err=%v", mt, err)
			ws.Close()
			return
		}
		var msg struct {
			Name  string `json:"name"`
			TS    string `json:"ts"`
			Nonce string `json:"nonce"`
			Sig   string `json:"sig"`
		}
		if json.Unmarshal(data, &msg) != nil {
			log.Printf("REGISTER json: %s", data)
			ws.Close()
			return
		}
		if !allowed[msg.Name] {
			log.Printf("REGISTER reject name=%q not in -backend list", msg.Name)
			ws.Close()
			return
		}
		if err := auth.Verify(rs.token, msg.TS, msg.Nonce, "REGISTER", msg.Name, "", "", msg.Sig, time.Now()); err != nil {
			log.Printf("REGISTER auth name=%s: %v", msg.Name, err)
			ws.Close()
			return
		}
		if !rs.replay.Accept(msg.Nonce, time.Now()) {
			log.Printf("REGISTER replay nonce=%s name=%s", msg.Nonce, msg.Name)
			ws.Close()
			return
		}
		_ = ws.SetReadDeadline(time.Time{}) // 清掉一次性读超时，交由 Mux 的 pingLoop 保活
		log.Printf("REGISTER OK name=%s remote=%s", msg.Name, ws.RemoteAddr())

		// 告诉执行端注册已被接受。
		if err := ws.WriteMessage(websocket.TextMessage, []byte("OK "+msg.Name)); err != nil {
			log.Printf("REGISTER ack write: %v", err)
			ws.Close()
			return
		}

		tm := tunnel.New(ws, false) // relay 侧主动 Open 流
		ag := &relayAgent{
			name: msg.Name, mux: tm, remote: ws.RemoteAddr().String(),
			since: time.Now(), closedCh: make(chan struct{}),
		}
		rs.mu.Lock()
		if old := rs.agents[msg.Name]; old != nil {
			// 同名重连：先摘掉旧隧道并标记断联，让挂起在旧 agent 上的请求立即失败。
			old.markClosed()
			old.mux.Close()
		}
		rs.agents[msg.Name] = ag
		rs.mu.Unlock()

		<-tm.Done()
		ag.markClosed()
		rs.mu.Lock()
		if rs.agents[msg.Name] == ag {
			delete(rs.agents, msg.Name)
		}
		rs.mu.Unlock()
		log.Printf("DISCONNECT name=%s remote=%s (空载，后端暂停挂载)", msg.Name, ag.remote)
	})
	mux.HandleFunc("/v1/agents", func(w http.ResponseWriter, r *http.Request) {
		rs.mu.RLock()
		defer rs.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		out := make([]agentView, 0, len(rs.agents))
		for _, a := range rs.agents {
			out = append(out, agentView{
				Name: a.name, Remote: a.remote,
				Since:   a.since.Format(time.RFC3339),
				UptimeS: int64(time.Since(a.since).Seconds()),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"agents": out, "count": len(out)})
	})
	mux.HandleFunc("/v1/health", func(w http.ResponseWriter, r *http.Request) {
		rs.mu.RLock()
		n := len(rs.agents)
		rs.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "role": "relay", "agents": n})
	})

	// 注册端点（WS）
	regSrv := &http.Server{
		Addr:              *listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("relay register listening on %s", *listen)
		if err := regSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("register listen: %v", err)
		}
	}()

	// 为每个后端开一个 TCP 端口，字节透传进反向隧道。
	var tcpListeners []net.Listener
	for _, s := range specs {
		ln, err := net.Listen("tcp", s.Addr)
		if err != nil {
			log.Fatalf("backend %s listen %s: %v", s.Name, s.Addr, err)
		}
		tcpListeners = append(tcpListeners, ln)
		spec := s
		log.Printf("relay backend %s -> %s", spec.Name, ln.Addr())
		go rs.serveBackend(ln, spec.Name)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	log.Printf("relay shutting down...")
	// 断联：通知所有挂起请求，关闭所有隧道。
	rs.mu.Lock()
	for _, a := range rs.agents {
		a.markClosed()
		a.mux.Close()
	}
	rs.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = regSrv.Shutdown(ctx)
	for _, ln := range tcpListeners {
		ln.Close()
	}
}

type agentView struct {
	Name    string `json:"name"`
	Remote  string `json:"remote"`
	Since   string `json:"since"`
	UptimeS int64  `json:"uptime_s"`
}

func (rs *relayServer) serveBackend(ln net.Listener, name string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go rs.handleConn(conn, name)
	}
}

// handleConn 把一条来自 shim 的连接映射到执行端的逻辑流。
// 空载（无 agent）：立即回一个 503，让 shim 的健康探测/请求快速失败回落。
func (rs *relayServer) handleConn(conn net.Conn, name string) {
	defer conn.Close()
	rs.mu.RLock()
	ag := rs.agents[name]
	rs.mu.RUnlock()
	if ag == nil {
		log.Printf("BACKEND %s 空载（无执行端挂载），拒绝连接 %s", name, conn.RemoteAddr())
		// 写最小 HTTP 503；若是 WSS 握手之类也被视为失败，shim 会换后端/回落。
		_, _ = io.WriteString(conn,
			"HTTP/1.1 503 Service Unavailable\r\n"+
				"Content-Type: text/plain; charset=utf-8\r\n"+
				"Cache-Control: no-store\r\n"+
				"Content-Length: 0\r\n\r\n")
		return
	}

	st, err := ag.mux.Open()
	if err != nil {
		log.Printf("BACKEND %s open stream: %v（断联）", name, err)
		return
	}
	defer st.RST()

	// 断联竞态：如果 agent 在转发途中掉线，abort 会唤醒阻塞的 io.Copy。
	done := make(chan struct{})
	go func() {
		select {
		case <-ag.closed():
			// 让两端的 io.Copy 立刻感知流关闭。
			st.RST()
			if c, ok := conn.(*net.TCPConn); ok {
				_ = c.CloseRead()
				_ = c.CloseWrite()
			}
		case <-done:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(st, conn) // shim -> 执行端
		st.CloseEOF()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, st) // 执行端 -> shim
		if c, ok := conn.(*net.TCPConn); ok {
			_ = c.CloseWrite()
		}
	}()
	wg.Wait()
	close(done)
}
