package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func healthServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"name":"fallback","sessions":0,"max_sessions":2}`))
	}))
}

func healthCtx(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// 代理端口连不上时，健康探测应改拨直连并成功，且标记回退已用。
func TestDialFallbackToDirect(t *testing.T) {
	fb := healthServer(t)
	defer fb.Close()
	c := New(Backend{Name: "colab", URL: "http://127.0.0.1:1", FallbackURL: fb.URL})
	ctx, cancel := healthCtx(t)
	defer cancel()
	h := c.Health(ctx)
	if !h.OK {
		t.Fatalf("回退后健康探测应成功: %+v", h)
	}
	if !c.UsedFallback() {
		t.Fatal("应标记回退已用")
	}
}

// 主用正常时不回退。
func TestDialPrimaryUsedWhenHealthy(t *testing.T) {
	primary := healthServer(t)
	defer primary.Close()
	c := New(Backend{Name: "colab", URL: primary.URL, FallbackURL: "http://127.0.0.1:1"})
	ctx, cancel := healthCtx(t)
	defer cancel()
	h := c.Health(ctx)
	if !h.OK {
		t.Fatalf("主用健康探测应成功: %+v", h)
	}
	if c.UsedFallback() {
		t.Fatal("主用正常时不应回退")
	}
}

// 没有回退时主用连不上就是失败（明确报错，不静默换地方）。
func TestDialNoFallbackFails(t *testing.T) {
	c := New(Backend{Name: "colab", URL: "http://127.0.0.1:1"})
	ctx, cancel := healthCtx(t)
	defer cancel()
	h := c.Health(ctx)
	if h.OK || h.ErrText == "" {
		t.Fatalf("无回退时应明确失败: %+v", h)
	}
	if c.UsedFallback() {
		t.Fatal("无回退配置时不应标记回退")
	}
}
