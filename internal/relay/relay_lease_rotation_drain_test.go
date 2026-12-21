package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// lease 轮换时旧隧道上仍有在途流：新 lease 成功接管后，旧隧道只能摘牌
// drain，等流自然结束再关；直接 Close 会把在途请求变成 tunnel-closed
// STREAM-DROP（租约回收制造的“一次轮换杀 N 条会话”）。
func TestLeaseRotationDrainsActiveOldTunnel(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"agent","id":"L1","status":"active"}]}`)
	f := newFixture(t, Config{GroupKind: "colab", RequireLease: true, LeaseFile: leasePath})

	oldMux, respCh, release := startHeldLeaseRequest(t, f, "L1", "run-old")
	waitAgents(t, f, 1)

	if err := os.WriteFile(leasePath, []byte(`{"version":1,"leases":[`+
		`{"backend":"agent","id":"L2","status":"active"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, "L2",
		Identity{RunID: "run-new"}, fastPingOptions())
	if err != nil {
		t.Fatalf("轮换后新 lease 应接管：%v", err)
	}
	defer fresh.Close()
	waitAgents(t, f, 1)
	waitLogContains(t, f, "REGISTER-LEASE-ROTATE")

	select {
	case <-oldMux.Done():
		t.Fatal("租约轮换直接关闭旧隧道，杀掉在途流")
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case res := <-respCh:
		t.Fatalf("在途请求在流结束前被提前终止：%+v", res)
	default:
	}

	release()
	res := waitResult(t, respCh)
	if res.err != nil || res.status != 200 || res.body != "done" {
		t.Fatalf("轮换 drain 期间在途请求应正常完成：%+v\n%s", res, f.logs.dump())
	}
	waitMuxDone(t, oldMux)
	if got := f.rs.StreamDrops(); got != 0 {
		t.Fatalf("租约轮换 drain 不应产生 StreamDrop，实际 %d\n%s", got, f.logs.dump())
	}
	if f.logs.count("class=tunnel-closed") != 0 {
		t.Fatalf("租约轮换 drain 不应记 tunnel-closed\n%s", f.logs.dump())
	}
}

// 旧 lease 重试被拒时的失效路径同样只能在旧隧道摘牌后 drain；否则旧执行端
// 一次过期重试就会把当前仍合法的旧隧道连同在途流一起杀掉。
func TestStaleLeaseRejectDrainsActiveTunnel(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"agent","id":"L1","status":"active"}]}`)
	f := newFixture(t, Config{GroupKind: "colab", RequireLease: true, LeaseFile: leasePath})

	oldMux, respCh, release := startHeldLeaseRequest(t, f, "L1", "run-same")
	waitAgents(t, f, 1)

	if err := os.WriteFile(leasePath, []byte(`{"version":1,"leases":[`+
		`{"backend":"agent","id":"L2","status":"active"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, "L1",
		Identity{RunID: "run-same"}, fastPingOptions()); err == nil {
		t.Fatal("轮换后旧 lease 重试必须被拒绝")
	}

	select {
	case <-oldMux.Done():
		t.Fatal("旧 lease 重试拒绝直接关闭旧隧道，杀掉在途流")
	default:
	}
	select {
	case res := <-respCh:
		t.Fatalf("在途请求在旧 lease 拒绝时被提前终止：%+v", res)
	default:
	}

	release()
	res := waitResult(t, respCh)
	if res.err != nil || res.status != 200 || res.body != "done" {
		t.Fatalf("旧 lease 拒绝 drain 期间在途请求应正常完成：%+v\n%s", res, f.logs.dump())
	}
	waitMuxDone(t, oldMux)
	waitAgents(t, f, 0)
	if got := f.rs.StreamDrops(); got != 0 {
		t.Fatalf("旧 lease 拒绝 drain 不应产生 StreamDrop，实际 %d\n%s", got, f.logs.dump())
	}
	if f.logs.count("class=tunnel-closed") != 0 {
		t.Fatalf("旧 lease 拒绝 drain 不应记 tunnel-closed\n%s", f.logs.dump())
	}

	// 新 lease 仍可注册接管。
	fresh, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, "L2",
		Identity{RunID: "run-new"}, fastPingOptions())
	if err != nil {
		t.Fatalf("旧隧道 drain 后新 lease 应可注册：%v", err)
	}
	defer fresh.Close()
	waitAgents(t, f, 1)
}

type heldResult struct {
	status int
	body   string
	err    error
}

func startHeldLeaseRequest(t *testing.T, f *fixture, lease, runID string) (*tunnel.Mux, <-chan heldResult, func()) {
	t.Helper()
	started := make(chan struct{})
	released := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(released) }) }
	t.Cleanup(release)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hold" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(200)
		if fh, ok := w.(http.Flusher); ok {
			fh.Flush()
		}
		close(started)
		<-released
		fmt.Fprint(w, "done")
	})
	mux, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, lease,
		Identity{RunID: runID}, fastPingOptions())
	if err != nil {
		t.Fatalf("执行端注册失败：%v", err)
	}
	srv := &http.Server{Handler: handler}
	ln := tunnel.NewListener(mux, "tunnel://agent")
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); mux.Close() })
	waitAgents(t, f, 1)

	respCh := make(chan heldResult, 1)
	go func() {
		resp, err := f.client().Get("http://" + f.backend + "/hold")
		if err != nil {
			respCh <- heldResult{err: err}
			return
		}
		defer resp.Body.Close()
		body, rerr := io.ReadAll(resp.Body)
		respCh <- heldResult{status: resp.StatusCode, body: string(body), err: rerr}
	}()
	select {
	case <-started:
	case res := <-respCh:
		t.Fatalf("请求未进入 handler 就结束：%+v", res)
	case <-time.After(3 * time.Second):
		t.Fatal("等待在途请求建立超时")
	}
	return mux, respCh, release
}

func waitResult(t *testing.T, ch <-chan heldResult) heldResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(3 * time.Second):
		t.Fatal("等待在途请求完成超时")
		return heldResult{}
	}
}

func waitMuxDone(t *testing.T, mux *tunnel.Mux) {
	t.Helper()
	select {
	case <-mux.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("旧隧道在流结束后未被 drain 关闭")
	}
}

func waitLogContains(t *testing.T, f *fixture, sub string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f.logs.count(sub) > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待日志 %q 超时\n%s", sub, f.logs.dump())
}

func waitAgents(t *testing.T, f *fixture, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.rs.Agents()) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待 agents=%d 超时，当前 %d\n%s", want, len(f.rs.Agents()), f.logs.dump())
}
