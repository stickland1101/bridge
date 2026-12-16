package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// 永久拒绝必须带机器可读 ERR 码：新执行端据此停止重连并清理本地注册态。
// 老 relay 的“直接关闭”仍是瞬时故障，不能把设备误卸载。
func TestRegisterPermanentRejectAck(t *testing.T) {
	goodToken := strings.Repeat("t", 32)
	cases := []struct {
		name     string
		backends []string
		token    string
		want     string
	}{
		{name: "device removed", backends: nil, token: goodToken, want: "ERR deregistered"},
		{name: "token revoked", backends: []string{"agent"}, token: strings.Repeat("x", 32), want: "ERR unauthorized"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := New(Config{Token: goodToken, Backends: tc.backends, Logf: func(string, ...any) {}})
			srv := httptest.NewServer(rs.Handler())
			defer srv.Close()
			ack := rawRegisterAck(t, "ws"+strings.TrimPrefix(srv.URL, "http")+RegisterPath, "agent", tc.token)
			if ack != tc.want {
				t.Fatalf("ack = %q, want %q", ack, tc.want)
			}
		})
	}
}

func TestDialClassifiesPermanentReject(t *testing.T) {
	goodToken := strings.Repeat("t", 32)
	cases := []struct {
		name     string
		backends []string
		token    string
		want     error
	}{
		{name: "deregistered", backends: nil, token: goodToken, want: ErrRegisterDeregistered},
		{name: "unauthorized", backends: []string{"agent"}, token: strings.Repeat("x", 32), want: ErrRegisterUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := New(Config{Token: goodToken, Backends: tc.backends, Logf: func(string, ...any) {}})
			srv := httptest.NewServer(rs.Handler())
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+RegisterPath, "agent", tc.token, tunnel.Options{})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Dial error = %v, want errors.Is(%v)", err, tc.want)
			}
		})
	}
}

// 网关/代理返回的 HTTP 401/410 不是协议内永久拒绝：只有 relay 的 WS
// ERR 帧才触发自卸载，避免代理鉴权配置抖动把整批设备误卸载。
func TestDialHTTPStatusIsNotPermanent(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusGone, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "proxy", code)
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+RegisterPath, "agent", strings.Repeat("t", 32), tunnel.Options{})
		cancel()
		srv.Close()
		if err == nil {
			t.Fatalf("HTTP %d should fail dial", code)
		}
		if errors.Is(err, ErrRegisterUnauthorized) || errors.Is(err, ErrRegisterDeregistered) {
			t.Fatalf("HTTP %d must not classify as permanent rejection: %v", code, err)
		}
	}
}

// 时钟偏差/重放不是 token 被吊销：relay 只能普通断开，不能回 ERR unauthorized，
// 否则执行端会把“本机时间错了”当成设备删除而自卸载。
func TestRegisterClockSkewIsNotPermanent(t *testing.T) {
	token := strings.Repeat("t", 32)
	rs := New(Config{Token: token, Backends: []string{"agent"}, Logf: func(string, ...any) {}})
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	old := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	ack, err := rawRegisterAt(t, "ws"+strings.TrimPrefix(srv.URL, "http")+RegisterPath, "agent", token, old)
	if err == nil && strings.HasPrefix(ack, "ERR ") {
		t.Fatalf("clock skew must not produce a permanent rejection, ack=%q", ack)
	}
}

// BackendsSource 从未成功读出时，白名单缺失只是瞬时故障；读成功后才允许
// 把“名字不在表里”解释为设备已被删除。
func TestRegisterAllowlistRejectWaitsForBackendsSource(t *testing.T) {
	token := strings.Repeat("t", 32)
	var loaded atomic.Bool
	rs := New(Config{
		Token: token,
		BackendsSource: func() []BackendSpec {
			if !loaded.Load() {
				return nil // 真相源暂时读不到
			}
			return []BackendSpec{} // 读到了，但表为空：设备确实已被删除
		},
		Logf: func(string, ...any) {},
	})
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + RegisterPath

	ack, err := rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix(), 10))
	if err == nil && strings.HasPrefix(ack, "ERR ") {
		t.Fatalf("unloaded backends source must stay transient, ack=%q", ack)
	}
	loaded.Store(true)
	ack, err = rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix(), 10))
	if err != nil {
		t.Fatalf("read ack: %v", err)
	}
	if ack != "ERR deregistered" {
		t.Fatalf("loaded empty backends table should be permanent, ack=%q", ack)
	}

	// 已经成功读过之后，真相源又短暂读不到：必须退回瞬时故障，不能误发 ERR。
	loaded.Store(false)
	ack, err = rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix()+1, 10))
	if err == nil && strings.HasPrefix(ack, "ERR ") {
		t.Fatalf("transient source read error must not produce ERR, ack=%q", ack)
	}
}

// rawRegisterAck 发一帧合法 REGISTER 并读回 relay 的文本应答（可能是 OK 或 ERR）。
// 它绕过 Dial，因为测试要断言 ERR 帧本身，而不是 Dial 的错误分类。
func rawRegisterAck(t *testing.T, url, name, token string) string {
	t.Helper()
	ack, err := rawRegisterAt(t, url, name, token, strconv.FormatInt(time.Now().Unix(), 10))
	if err != nil {
		t.Fatalf("read ack: %v", err)
	}
	return ack
}

func rawRegisterAt(t *testing.T, url, name, token, ts string) (string, error) {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		return "", err
	}
	defer ws.Close()
	nonce, err := auth.NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := json.Marshal(registerMsg{
		Name: name, TS: ts, Nonce: nonce,
		Sig: auth.Sign(token, ts, nonce, "REGISTER", name, "", ""),
		Mux: 2,
	})
	if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatalf("write register: %v", err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := ws.ReadMessage()
	return string(data), err
}
