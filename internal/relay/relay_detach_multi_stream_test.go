package relay

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// lane 自写回归（RELAY-DETACH-INTEGRATE）：多条在途流同时挂在一个后端上时，
// 热加载删除该后端必须等所有流自然结束再回收旧隧道；任何一条都不应被
// tunnel-closed 提前切断，也不应产生重复 STREAM-DROP。
func TestDetachBackendDrainsAllInFlightStreams(t *testing.T) {
	const n = 3
	setFastRetire(t)
	started := make(chan struct{}, n)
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
	rs := New(Config{Token: testToken, BackendsSource: src, Tunnel: fastPingOptions(), Logf: lb.logf})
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
			t.Fatalf("等待执行端注册超时，agents=%v", rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}

	conns := make([]net.Conn, 0, n)
	for i := 0; i < n; i++ {
		conns = append(conns, startDelayedStream(t, addr))
	}
	for i := 0; i < n; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("第 %d 条流未发出 part1（未在飞）", i+1)
		}
	}

	mu.Lock()
	specs = nil
	mu.Unlock()
	if added, removed := rs.SyncBackends(); len(added) != 0 || len(removed) != 1 || removed[0] != "agent" {
		t.Fatalf("删后端同步应只记 -agent：+%v -%v", added, removed)
	}
	select {
	case <-mux.Done():
		t.Fatalf("删后端直接关闭了仍有 %d 条在途流的隧道\n%s", n, lb.dump())
	default:
	}

	releaseNow()
	for i, c := range conns {
		rest := readAllRest(t, c)
		if !strings.Contains(rest, backtestPart2) {
			t.Fatalf("第 %d 条在途流应 drain 到自然结束并收到 %q，实际剩余 %q\n%s", i+1, backtestPart2, rest, lb.dump())
		}
		if strings.Contains(rest, backtestPart1) {
			t.Fatalf("第 %d 条流 part1 重复，剩余 %q", i+1, rest)
		}
	}
	if got := rs.StreamDrops(); got != 0 {
		t.Fatalf("%d 条流全部自然结束后不应计 STREAM-DROP，实际 %d\n%s", n, got, lb.dump())
	}
	if got := lb.count("RELAY-STREAM-DROP"); got != 0 {
		t.Fatalf("不应记 STREAM-DROP 日志，实际 %d\n%s", got, lb.dump())
	}
	// 所有流归零后旧隧道应被 retire 回收。
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-mux.Done():
			return
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	t.Fatalf("在途流全部结束后旧隧道未回收\n%s", lb.dump())
}
