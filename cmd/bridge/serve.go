package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// cmdServe 只做一件事：以反向模式主动外连 relay，把本地 handler 跑在反向隧道上。
//
// 设计取舍（彻底单一反向）：
//   - 执行端不监听任何入站端口、不需要证书、不需要公网 IP；
//   - 只有一条到 relay 的出站 WSS，适合 NAT / 防火墙 / 沙箱；
//   - -connect 必填，缺失即 fail-fast，避免悄悄起了一个没人能连的进程。
func cmdServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	name := fs.String("name", "agent", "后端名（需与 relay -backend 的名字一致）")
	tokenEnv := fs.String("token-env", "BRIDGE_TOKEN", "存放共享密钥的环境变量名")
	roots := fs.String("roots", "/work,/tmp", "允许的 cwd 前缀，逗号分隔；空表示不限制")
	maxJobs := fs.Int("max-jobs", 4, "并发任务上限")
	maxSessions := fs.Int("max-sessions", 0, "并发会话上限；0 表示与 -max-jobs 相同")
	sessionIdle := fs.Duration("session-idle", 0, "会话空闲回收时长（如 40m）；0 表示不回收（env BRIDGE_SESSION_IDLE）")
	sessionGrace := fs.Duration("session-detach-grace", 0, "client 断线后会话保活宽限期（如 90s）；0 表示关闭可恢复会话（env BRIDGE_SESSION_DETACH_GRACE）")
	replayCap := fs.Int("session-replay-cap", 512, "可恢复会话的重放缓冲容量（帧数）")
	queueWait := fs.Duration("session-queue-wait", 0, "会话槽位满时排队等待最长时间（如 2m）；0 表示不排队（env BRIDGE_SESSION_QUEUE_WAIT）")
	timeout := fs.Duration("timeout", 15*time.Minute, "单任务默认超时")
	maxOut := fs.Int64("max-output", 8<<20, "单任务输出上限（字节）")
	execLinger := fs.Duration("exec-linger", 0, "任务 exit 帧后继续持有连接多久（如 250ms），给慢链路留出最后一帧的送达时间")
	session := fs.Bool("session", true, "允许长驻会话")
	readOnly := fs.Bool("read-only", false, "只读模式，拒绝执行与写入")
	connect := fs.String("connect", "", "必填：relay 注册端点，如 wss://relay:8780/v1/tunnel/register")
	reconnectDelay := fs.Duration("reconnect-delay", 1*time.Second, "断线重连基础间隔（指数退避，封顶 30s）")
	fs.Parse(normalizeBoolFlags(args))

	// 环境变量优先于默认值、但不覆盖显式旗标：只想加回收时不用改 systemd unit。
	if *sessionIdle == 0 {
		if s := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_IDLE")); s != "" {
			if d, err := time.ParseDuration(s); err == nil && d > 0 {
				*sessionIdle = d
			}
		}
	}
	if *sessionGrace == 0 {
		if s := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_DETACH_GRACE")); s != "" {
			if d, err := time.ParseDuration(s); err == nil && d > 0 {
				*sessionGrace = d
			}
		}
	}
	if *queueWait == 0 {
		if s := strings.TrimSpace(os.Getenv("BRIDGE_SESSION_QUEUE_WAIT")); s != "" {
			if d, err := time.ParseDuration(s); err == nil && d > 0 {
				*queueWait = d
			}
		}
	}

	registerURL := strings.TrimSpace(*connect)
	if registerURL == "" {
		log.Fatalf("-connect 必填：反向模式下执行端必须指定 relay 注册端点")
	}
	u, err := url.Parse(registerURL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") {
		log.Fatalf("-connect 必须是 ws:// 或 wss:// 地址，收到 %q", registerURL)
	}

	token := os.Getenv(*tokenEnv)
	if token == "" {
		log.Fatalf("环境变量 %s 为空：拒绝在无密钥状态下启动（fail-closed）", *tokenEnv)
	}
	if len(token) < 24 {
		log.Fatalf("密钥长度 %d 过短，至少 24 字符", len(token))
	}

	var rootList []string
	for _, r := range strings.Split(*roots, ",") {
		if r = strings.TrimSpace(r); r != "" {
			rootList = append(rootList, r)
		}
	}

	cfg := server.Config{
		Name:               *name,
		Token:              token,
		AllowedRoots:       rootList,
		MaxJobs:            *maxJobs,
		MaxSessions:        *maxSessions,
		SessionIdle:        *sessionIdle,
		JobTimeout:         *timeout,
		MaxOutput:          *maxOut,
		ExecLinger:         *execLinger,
		AllowSession:       *session,
		ReadOnly:           *readOnly,
		SessionDetachGrace: *sessionGrace,
		SessionReplayCap:   *replayCap,
		SessionQueueWait:   *queueWait,
	}
	handler := server.New(cfg).Handler()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	log.Printf("bridge serve [reverse] name=%s relay=%s roots=%v session=%v read_only=%v max_jobs=%d session_idle=%s",
		cfg.Name, registerURL, rootList, cfg.AllowSession, cfg.ReadOnly, cfg.MaxJobs, cfg.SessionIdle)
	runReverse(registerURL, *name, token, handler, *reconnectDelay, sig)
}

// reconnect 参数：指数退避，封顶 30s，基础间隔由 -reconnect-delay 指定。
const (
	reconnectMaxDelay = 30 * time.Second
)

// runReverse 执行端主动连接 relay 并注册，随后把本地 handler 跑在反向隧道上。
// 断线后按指数退避自动重连；relay 重启后自愈。收到退出信号才停止。
func runReverse(registerURL, name, token string, handler http.Handler, baseDelay time.Duration, sig <-chan os.Signal) {
	if baseDelay <= 0 {
		baseDelay = time.Second
	}
	delay := baseDelay
	consecFail := 0

	for {
		select {
		case <-sig:
			log.Printf("shutting down reverse agent...")
			return
		default:
		}

		if consecFail > 0 {
			log.Printf("reverse: reconnecting in %s (failures=%d)...", delay, consecFail)
			select {
			case <-sig:
				return
			case <-time.After(delay):
			}
			// 指数退避：1s,2s,4s...封顶 30s。
			delay *= 2
			if delay > reconnectMaxDelay {
				delay = reconnectMaxDelay
			}
		}

		tm, err := dialAndRegister(registerURL, name, token)
		if err != nil {
			log.Printf("reverse: register failed: %v", err)
			consecFail++
			continue
		}
		// 注册成功即清零退避：偶发断线不应让下次重连越等越久。
		consecFail = 0
		delay = baseDelay
		log.Printf("reverse: connected name=%s relay=%s", name, registerURL)

		// 把隧道包装成 net.Listener 直接喂给 http.Server，
		// /v1/exec、/v1/session（WS upgrade）、/v1/fs/* 全部复用原逻辑。
		ln := tunnel.NewListener(tm, "tunnel://"+name)
		srv := &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return context.Background() },
		}
		serveErr := make(chan error, 1)
		go func() { serveErr <- srv.Serve(ln) }()

		select {
		case <-tm.Done():
			log.Printf("reverse: tunnel closed by relay (断联)")
		case err := <-serveErr:
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				log.Printf("reverse: serve error: %v", err)
			}
		case <-sig:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = srv.Shutdown(ctx)
			cancel()
			tm.Close()
			return
		}
		ln.Close()
		tm.Close()
		_ = srv.Close()
		consecFail++
	}
}

// dialAndRegister 连上 relay 并完成首帧注册（name + HMAC 签名）。
func dialAndRegister(registerURL, name, token string) (*tunnel.Mux, error) {
	d := websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		ReadBufferSize:   32 << 10,
		WriteBufferSize:  32 << 10,
	}
	ws, resp, err := d.Dial(registerURL, nil)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("dial %s: %w (http %d)", registerURL, err, resp.StatusCode)
		}
		return nil, err
	}

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, err := auth.NewNonce()
	if err != nil {
		ws.Close()
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	sig := auth.Sign(token, ts, nonce, "REGISTER", name, "", "")
	msg, _ := json.Marshal(map[string]string{"name": name, "ts": ts, "nonce": nonce, "sig": sig})
	if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
		ws.Close()
		return nil, fmt.Errorf("send register: %w", err)
	}

	// 读注册应答：relay 回一行文本 "OK" 表示成功（若失败会直接断开）。
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	mt, data, err := ws.ReadMessage()
	_ = ws.SetReadDeadline(time.Time{})
	if err != nil {
		ws.Close()
		return nil, fmt.Errorf("wait register ack: %w", err)
	}
	if mt != websocket.TextMessage || !strings.HasPrefix(string(data), "OK") {
		ws.Close()
		return nil, fmt.Errorf("register rejected: %s", truncate(string(data), 200))
	}

	return tunnel.New(ws, true), nil // 执行端侧 Accept 流
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// 避免 io 未使用（后续扩展流式处理会用到）。
var _ = io.EOF
