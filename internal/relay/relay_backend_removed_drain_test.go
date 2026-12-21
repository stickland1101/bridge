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

// 回归：策略热加载删除一个后端（账号轮换/策略重写）时，不能再直接把仍在
// 服务请求的旧隧道 closeDetached("backend-removed")。旧隧道必须先从 agents
// 表摘牌（拒绝新注册/新连接），在途请求自然跑完；Streams 归零后才回收。
// 关闭监听与断开旧隧道的控制面连接是两件事：前者立即生效，后者必须 drain。
func TestBackendRemovedDrainsActiveTunnel(t *testing.T) {
	setFastRetire(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var relOnce sync.Once
	releaseNow := func() { relOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseNow)

	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	var mu sync.Mutex
	specs := []BackendSpec{{Name: "agent", Addr: addr}}
	src := func() []BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		out := make([]BackendSpec, len(specs))
		copy(out, specs)
		return out
	}
	lb := &logBuf{}
	rs := New(Config{
		Token:          testToken,
		BackendsSource: src,
		Tunnel:         fastPingOptions(),
		Logf:           lb.logf,
	})
	reg := httptest.NewServer(rs.Handler())
	t.Cleanup(func() { reg.Close(); rs.Close(); rs.CloseBackends() })
	if added, removed := rs.SyncBackends(); len(added) != 1 || added[0] != "agent" || len(removed) != 0 {
		t.Fatalf("首次同步应只新增 agent：+%v -%v", added, removed)
	}

	regURL := "ws" + strings.TrimPrefix(reg.URL, "http") + RegisterPath
	oldMux, err := Dial(context.Background(), regURL, "agent", testToken, fastPingOptions())
	if err != nil {
		t.Fatalf("执行端注册失败：%v", err)
	}
	srv := &http.Server{Handler: delayedStreamHandler(started, release)}
	go srv.Serve(tunnel.NewListener(oldMux, "tunnel://agent"))
	t.Cleanup(func() { srv.Close(); oldMux.Close() })
	deadline := time.Now().Add(3 * time.Second)
	for len(rs.Agents()) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("等待执行端注册超时，agents=%v", rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}

	conn := startDelayedStream(t, addr)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("执行端未发出 part1（流未在飞）")
	}

	// 模拟策略文件重写/账号轮换：后端从 BackendsSource 消失。
	mu.Lock()
	specs = []BackendSpec{}
	mu.Unlock()
	if added, removed := rs.SyncBackends(); len(added) != 0 || len(removed) != 1 || removed[0] != "agent" {
		t.Fatalf("删除后端同步结果应为 -agent：+%v -%v", added, removed)
	}
	// 摘牌与关监听必须已生效，但旧隧道上的在途流不能被提前切断。
	select {
	case <-oldMux.Done():
		t.Fatalf("后端移除直接关闭了活动隧道，杀掉在途流\n%s", lb.dump())
	default:
	}
	if _, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
		t.Fatal("后端移除后监听端口应已关闭（不再接新连接）")
	}

	releaseNow()
	rest := readAllRest(t, conn)
	if n := strings.Count(rest, backtestPart2); n != 1 {
		t.Fatalf("part2 应恰出现 1 次（%d），剩余 %q\n%s", n, rest, lb.dump())
	}
	if n := strings.Count(rest, backtestPart1); n != 0 {
		t.Fatalf("part1 不应重复，剩余 %q", rest)
	}

	// 流归零后旧隧道应被自动回收。
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-oldMux.Done():
			goto drained
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	t.Fatalf("在途流结束后旧隧道未回收\n%s", lb.dump())

drained:
	if got := rs.StreamDrops(); got != 0 {
		t.Fatalf("后端移除 drain 不应计 STREAM-DROP，实际 %d\n%s", got, lb.dump())
	}
	if st := rs.StreamDropStats(); st.Total != 0 || len(st.ByClass) != 0 {
		t.Fatalf("StreamDropStats 应全零，实际 %+v\n%s", st, lb.dump())
	}
	if lb.count("RELAY-STREAM-DROP") != 0 || lb.count("class=tunnel-closed") != 0 {
		t.Fatalf("后端移除 drain 不应记 STREAM-DROP/tunnel-closed\n%s", lb.dump())
	}

	// 同名后端稍后回来（策略写回）：应能正常注册并提供新连接。
	mu.Lock()
	specs = []BackendSpec{{Name: "agent", Addr: addr}}
	mu.Unlock()
	if added, removed := rs.SyncBackends(); len(added) != 1 || added[0] != "agent" || len(removed) != 0 {
		t.Fatalf("后端恢复同步结果应为 +agent：+%v -%v", added, removed)
	}
	fresh, err := Dial(context.Background(), regURL, "agent", testToken, fastPingOptions())
	if err != nil {
		t.Fatalf("后端恢复后新执行端注册失败：%v", err)
	}
	defer fresh.Close()
	freshSrv := &http.Server{Handler: delayedStreamHandler(make(chan struct{}, 1), make(chan struct{}))}
	go freshSrv.Serve(tunnel.NewListener(fresh, "tunnel://agent"))
	t.Cleanup(func() { freshSrv.Close() })
	deadline = time.Now().Add(3 * time.Second)
	for len(rs.Agents()) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("等待新执行端注册超时，agents=%v", rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + addr + "/ping")
	if err != nil {
		t.Fatalf("后端恢复后 GET /ping：%v\n%s", err, lb.dump())
	}
	resp.Body.Close()
}
