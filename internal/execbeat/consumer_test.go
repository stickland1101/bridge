package execbeat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/execmodel"
	"github.com/stickland1101/bridge/internal/server"
)

func openTestDB(t *testing.T) *bridgedb.Store {
	t.Helper()
	s, err := bridgedb.Open(context.Background(), bridgedb.Options{
		Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func waitState(t *testing.T, s *bridgedb.Store, name string, want execmodel.State) bridgedb.ExecutorHeartbeatRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last bridgedb.ExecutorHeartbeatRecord
	for time.Now().Before(deadline) {
		rec, err := s.GetExecutorHeartbeat(context.Background(), name)
		if err == nil {
			last = rec
			if rec.State == want {
				return rec
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("executor %s never reached %s; last=%+v", name, want, last)
	return last
}

// TestConsumerEndToEndWithRealServer 走真实的 server websocket 端点（含 HMAC 校验、
// 真实 sysprobe 采集），消费者把帧写进真实 bridge.db。
func TestConsumerEndToEndWithRealServer(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	srv := server.New(server.Config{Name: "exec-a", Token: token, BridgeVersion: "vtest", MaxJobs: 2})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	db := openTestDB(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- New(Options{
			URL: ts.URL, Token: token, Name: "exec-a",
			Config: execmodel.Config{IntervalMS: execmodel.MinInterval},
		}).Run(ctx, db)
	}()

	rec := waitState(t, db, "exec-a", execmodel.StateHealthy)
	if rec.Descriptor.Source != execmodel.SourceResident || rec.Descriptor.Version != "vtest" {
		t.Fatalf("descriptor = %+v", rec.Descriptor)
	}
	if rec.Descriptor.Sessions == nil || rec.Descriptor.CPUCores == nil || rec.LastSeq == 0 {
		t.Fatalf("missing resource fields / seq: %+v", rec)
	}
	cancel()
	select {
	case err := <-errCh:
		if err != nil && !strings.Contains(err.Error(), "context canceled") {
			t.Fatalf("consumer err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("consumer did not stop")
	}
}

// TestConsumerStaleSuspectAndTunnelDown 用可控时钟与最小 WS 服务端真实推进
// 状态机：HEALTHY →（丢帧）SUSPECT →（>3x）UNKNOWN →（隧道关闭）DEAD。
func TestConsumerStaleSuspectAndTunnelDown(t *testing.T) {
	up := websocket.Upgrader{}
	send := make(chan execmodel.Frame, 4)
	stop := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		var cfg execmodel.Config
		_ = conn.ReadJSON(&cfg)
		for {
			select {
			case f := <-send:
				if err := conn.WriteJSON(f); err != nil {
					return
				}
			case <-stop:
				return
			}
		}
	}))
	defer ts.Close()
	db := openTestDB(t)

	var nowMS atomic.Int64
	t0 := int64(1_000_000)
	nowMS.Store(t0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = New(Options{
			URL: ts.URL, Name: "exec-a",
			Config: execmodel.Config{IntervalMS: execmodel.MinInterval},
			Now:    func() time.Time { return time.UnixMilli(nowMS.Load()) },
		}).Run(ctx, db)
	}()
	// 等首帧建立遥测史（首帧 = SUSPECT/recovering）。
	send <- execmodel.Frame{V: 1, Seq: 1, SentAtMS: t0, Executor: execmodel.Descriptor{Name: "exec-a", Source: execmodel.SourceResident}}
	waitState(t, db, "exec-a", execmodel.StateSuspect)
	// 2s 后第二帧：跨度 >= recoverAfter(2s) → HEALTHY。
	nowMS.Store(t0 + 2000)
	send <- execmodel.Frame{V: 1, Seq: 2, SentAtMS: t0 + 2000, Executor: execmodel.Descriptor{Name: "exec-a", Source: execmodel.SourceResident}}
	waitState(t, db, "exec-a", execmodel.StateHealthy)
	// 丢帧 3s：> suspect(2s) → SUSPECT。
	nowMS.Store(t0 + 5000)
	waitState(t, db, "exec-a", execmodel.StateSuspect)
	// 再推进到 > stale(3s) → UNKNOWN。
	nowMS.Store(t0 + 7000)
	waitState(t, db, "exec-a", execmodel.StateUnknown)
	// 隧道确定性关闭 → DEAD，且之后不会被时间洗回 UNKNOWN。
	close(stop)
	waitState(t, db, "exec-a", execmodel.StateDead)
	nowMS.Store(t0 + 60_000)
	time.Sleep(600 * time.Millisecond)
	if rec, err := db.GetExecutorHeartbeat(context.Background(), "exec-a"); err != nil || rec.State != execmodel.StateDead {
		t.Fatalf("DEAD not held: %+v err=%v", rec, err)
	}
}

func TestTelemetryURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:19000":     "ws://127.0.0.1:19000/v1/executor/telemetry",
		"https://exec.example/base/": "wss://exec.example/base/v1/executor/telemetry",
		"ws://h:1":                   "ws://h:1/v1/executor/telemetry",
	} {
		got, err := TelemetryURL(in)
		if err != nil || got != want {
			t.Fatalf("TelemetryURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := TelemetryURL("ftp://x"); err == nil {
		t.Fatal("ftp accepted")
	}
	if _, err := TelemetryURL(""); err == nil {
		t.Fatal("empty accepted")
	}
}

// TestConsumerAcceptsProducerSeqRestart 回归“生产者重连后 seq 从 1 重新计数”：
// 第二个消费者从 DB 恢复了 LastSeq=3，但新流的第一帧 seq=1 必须被接受，
// 不能被当成迟到帧丢掉（否则重连后的执行端永远停在旧画像）。
func TestConsumerAcceptsProducerSeqRestart(t *testing.T) {
	up := websocket.Upgrader{}
	conns := make(chan chan execmodel.Frame, 2)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		var cfg execmodel.Config
		_ = conn.ReadJSON(&cfg)
		ch := make(chan execmodel.Frame)
		conns <- ch
		for f := range ch {
			if err := conn.WriteJSON(f); err != nil {
				return
			}
		}
	}))
	defer ts.Close()
	db := openTestDB(t)

	waitVersion := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if rec, err := db.GetExecutorHeartbeat(context.Background(), "exec-a"); err == nil &&
				rec.Descriptor.Version == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		rec, _ := db.GetExecutorHeartbeat(context.Background(), "exec-a")
		t.Fatalf("descriptor version never became %q: %+v", want, rec)
	}

	runOnce := func(f execmodel.Frame) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = New(Options{
				URL: ts.URL, Name: "exec-a",
				Config: execmodel.Config{IntervalMS: execmodel.MinInterval},
			}).Run(ctx, db)
		}()
		ch := <-conns
		ch <- f
		waitVersion(f.Executor.Version)
		cancel()
		<-done
	}

	runOnce(execmodel.Frame{V: 1, Seq: 3, SentAtMS: 1, Executor: execmodel.Descriptor{Name: "exec-a", Version: "v1", Source: execmodel.SourceResident}})
	if rec, err := db.GetExecutorHeartbeat(context.Background(), "exec-a"); err != nil || rec.LastSeq != 3 {
		t.Fatalf("first run last_seq=%+v err=%v", rec, err)
	}
	// 新连接 seq 重新从 1 开始。
	runOnce(execmodel.Frame{V: 1, Seq: 1, SentAtMS: 2, Executor: execmodel.Descriptor{Name: "exec-a", Version: "v2", Source: execmodel.SourceResident}})
}
