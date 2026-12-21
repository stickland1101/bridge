package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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

// v3 冲突回归：beta 侧热加载计数（hotReload/SyncBackends）与修复侧永久拒绝
// （backendsReady/ERR）必须同时生效。真相源删掉在线后端后，旧执行端重连
// 得到 ERR deregistered；真相源短暂读不到时仍保持瞬时语义，不发 ERR。
func TestHotReloadRemovalCoexistsWithPermanentRejectAndStats(t *testing.T) {
	token := strings.Repeat("t", 32)
	var mu sync.Mutex
	specs := []BackendSpec{{Name: "agent", Addr: "127.0.0.1:0"}}
	unavailable := false
	src := func() []BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		if unavailable {
			return nil
		}
		out := make([]BackendSpec, 0, len(specs))
		return append(out, specs...)
	}
	rs := New(Config{Token: token, BackendsSource: src, Logf: func(string, ...any) {}})
	defer rs.CloseBackends()
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + RegisterPath

	if added, removed := rs.SyncBackends(); len(added) != 1 || added[0] != "agent" || len(removed) != 0 {
		t.Fatalf("首次同步应新增 agent: +%v -%v", added, removed)
	}
	if ack, err := rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix(), 10)); err != nil || !strings.HasPrefix(ack, "OK agent") {
		t.Fatalf("策略内 agent 应可注册: ack=%q err=%v", ack, err)
	}

	// dash 删卡/offboard：真相源变成非 nil 空表。
	mu.Lock()
	specs = specs[:0]
	mu.Unlock()
	if added, removed := rs.SyncBackends(); len(added) != 0 || len(removed) != 1 || removed[0] != "agent" {
		t.Fatalf("删卡同步应移除 agent: +%v -%v", added, removed)
	}
	ack, err := rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix()+1, 10))
	if err != nil {
		t.Fatalf("读取永久拒绝应答失败: %v", err)
	}
	if ack != "ERR deregistered" {
		t.Fatalf("删卡后注册应答 = %q, want ERR deregistered", ack)
	}
	hr := rs.HotReloadStats()
	if hr.Syncs < 2 || hr.Added != 1 || hr.Removed != 1 || hr.SourceUnavailable != 0 {
		t.Fatalf("热加载计数异常（beta 侧统计不能因冲突丢失）: %+v", hr)
	}

	// 真相源短暂读不到：保持瞬时语义，且 source_unavailable 计数照常增长。
	mu.Lock()
	unavailable = true
	mu.Unlock()
	if added, removed := rs.SyncBackends(); len(added) != 0 || len(removed) != 0 {
		t.Fatalf("真相源不可用不应产生变更: +%v -%v", added, removed)
	}
	hr = rs.HotReloadStats()
	if hr.Syncs < 3 || hr.SourceUnavailable != 1 {
		t.Fatalf("source_unavailable 计数应+1: %+v", hr)
	}
	if ack, err := rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix()+2, 10)); err == nil && strings.HasPrefix(ack, "ERR ") {
		t.Fatalf("真相源不可用时不能发永久拒绝 ERR: ack=%q", ack)
	}
}

// CLI offboard（最后一份策略被删后 relay 组也会被停用）必须仍回
// ERR deregistered，而不是永久 HTTP 503 让执行端无限退避重试。
func TestRegisterDisabledGroupOffboardIsPermanent(t *testing.T) {
	token := strings.Repeat("t", 32)
	var mu sync.Mutex
	specs := []BackendSpec{{Name: "agent", Addr: "127.0.0.1:0"}}
	src := func() []BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		out := make([]BackendSpec, 0, len(specs))
		return append(out, specs...)
	}
	rs := New(Config{Token: token, BackendsSource: src, Logf: func(string, ...any) {}})
	defer rs.CloseBackends()
	if added, _ := rs.SyncBackends(); len(added) != 1 {
		t.Fatalf("initial sync: +%v", added)
	}
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + RegisterPath

	// offboard：删策略 + 停用 relay group。
	mu.Lock()
	specs = []BackendSpec{}
	mu.Unlock()
	rs.SetEnabled(false)
	ack, err := rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix(), 10))
	if err != nil {
		t.Fatalf("read offboard ack: %v", err)
	}
	if ack != "ERR deregistered" {
		t.Fatalf("disabled group after policy removal ack = %q, want ERR deregistered", ack)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, url, "agent", token, tunnel.Options{}); !errors.Is(err, ErrRegisterDeregistered) {
		t.Fatalf("Dial after offboard = %v, want ErrRegisterDeregistered", err)
	}
}

// 运维临时停 group（策略里仍有该设备）不是删卡：不能回永久拒绝 ERR。
func TestRegisterDisabledGroupMaintenanceIsTransient(t *testing.T) {
	token := strings.Repeat("t", 32)
	rs := New(Config{
		Token:    token,
		Backends: []string{"agent"},
		BackendsSource: func() []BackendSpec {
			return []BackendSpec{{Name: "agent", Addr: "127.0.0.1:0"}}
		},
		Logf: func(string, ...any) {},
	})
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + RegisterPath
	rs.SetEnabled(false)
	ack, err := rawRegisterAt(t, url, "agent", token, strconv.FormatInt(time.Now().Unix(), 10))
	if err == nil && strings.HasPrefix(ack, "ERR ") {
		t.Fatalf("maintenance disable must not send permanent ERR, ack=%q", ack)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, url, "agent", token, tunnel.Options{}); err == nil {
		t.Fatal("disabled group should reject registration")
	} else if errors.Is(err, ErrRegisterDeregistered) || errors.Is(err, ErrRegisterUnauthorized) {
		t.Fatalf("maintenance disable must stay transient, got %v", err)
	}
}
