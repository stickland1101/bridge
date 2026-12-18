package relay

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// 热加载删掉一个后端时，已经在该后端隧道上跑着的流必须像同名顶替/租约轮换
// 一样 drain 到自然结束，不能因为 detachBackend 直接 Close 隧道而被复位成
// tunnel-closed。本用例让一条 /stream 真正在飞，然后从真相源删掉后端并同步，
// 最后放行并核对尾部字节完整送达。
func TestDetachBackendDrainsInFlightStream(t *testing.T) {
	setFastRetire(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var relOnce sync.Once
	releaseNow := func() { relOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseNow)

	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	lb := &logBuf{}
	var mu sync.Mutex
	specs := []BackendSpec{{Name: "agent", Addr: addr}}
	src := func() []BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		out := make([]BackendSpec, len(specs))
		copy(out, specs)
		return out
	}
	rs := New(Config{
		Token:          testToken,
		BackendsSource: src,
		Tunnel:         fastPingOptions(),
		Logf:           lb.logf,
	})
	reg := httptest.NewServer(rs.Handler())
	t.Cleanup(func() { reg.Close(); rs.Close(); rs.CloseBackends() })
	if added, removed := rs.SyncBackends(); len(added) != 1 || added[0] != "agent" || len(removed) != 0 {
		t.Fatalf("首次同步应新增 agent：+%v -%v", added, removed)
	}

	regURL := "ws" + strings.TrimPrefix(reg.URL, "http") + RegisterPath
	mux, err := Dial(context.Background(), regURL, "agent", testToken, fastPingOptions())
	if err != nil {
		t.Fatalf("执行端注册失败：%v", err)
	}
	srv := &http.Server{Handler: delayedStreamHandler(started, release)}
	go srv.Serve(tunnel.NewListener(mux, "tunnel://agent"))
	t.Cleanup(func() { srv.Close(); mux.Close() })
	deadline := time.Now().Add(3 * time.Second)
	for len(rs.Agents()) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("等待执行端提交注册超时，agents=%v", rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}

	conn := startDelayedStream(t, addr)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("执行端未发出 part1（流未在飞）")
	}

	// 在飞期间删掉后端：端口关闭、注册白名单撤销，但在途流应继续。
	mu.Lock()
	specs = nil
	mu.Unlock()
	if added, removed := rs.SyncBackends(); len(added) != 0 || len(removed) != 1 || removed[0] != "agent" {
		t.Fatalf("删后端同步应只记 -agent：+%v -%v", added, removed)
	}
	if len(rs.Agents()) != 0 {
		t.Fatalf("删后端后不应再有可接新流的 agent，agents=%v", rs.Agents())
	}

	// 若 detachBackend 直接杀隧道，这里会读到 tunnel-closed/RST 而非 part2。
	releaseNow()
	rest := readAllRest(t, conn)
	if !strings.Contains(rest, backtestPart2) {
		t.Fatalf("在飞流应 drain 到自然结束并收到 %q，实际剩余 %q\n%s", backtestPart2, rest, lb.dump())
	}
	if n := strings.Count(rest, backtestPart1); n != 0 {
		t.Fatalf("part1 不应在续读中重复出现（%d 次），剩余 %q", n, rest)
	}
	if n := rs.StreamDrops(); n != 0 {
		t.Fatalf("删后端 drain 不应产生 STREAM-DROP 计数，实际 %d\n%s", n, lb.dump())
	}
	if n := lb.count("RELAY-STREAM-DROP"); n != 0 {
		t.Fatalf("删后端 drain 不应记 STREAM-DROP 日志，实际 %d\n%s", n, lb.dump())
	}
}
