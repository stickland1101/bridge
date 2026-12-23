package relay

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// 逃生开关回归：显式设置 BRIDGE_RELAY_DETACH_DRAIN=0 时恢复旧行为，
// 后端移除立即关闭旧隧道，在途流被切断并按 tunnel-closed 记 STREAM-DROP；
// 日志必须明确标 action=close escape=true，和默认 drain 路径可区分。
func TestDetachBackendEscapeHatchClosesInflight(t *testing.T) {
	setFastRetire(t)
	t.Setenv("BRIDGE_RELAY_DETACH_DRAIN", "0")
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

	conn := startDelayedStream(t, addr)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("执行端未发出 part1（流未在飞）")
	}

	mu.Lock()
	specs = nil
	mu.Unlock()
	if added, removed := rs.SyncBackends(); len(added) != 0 || len(removed) != 1 || removed[0] != "agent" {
		t.Fatalf("删后端同步应只记 -agent：+%v -%v", added, removed)
	}

	// 逃生开关打开：不等 release，旧隧道必须立即关闭。
	select {
	case <-mux.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("BRIDGE_RELAY_DETACH_DRAIN=0 应立即关闭旧隧道，实际仍在 drain\n%s", lb.dump())
	}
	if _, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
		t.Fatal("后端移除后监听端口应已关闭（不再接新连接）")
	}

	// 在途连接应被立即切断，不能收到 release 之后的 part2。
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	rest, _ := io.ReadAll(conn)
	if strings.Contains(string(rest), backtestPart2) {
		t.Fatalf("逃生关闭不应继续收到 %q，实际剩余 %q", backtestPart2, rest)
	}
	releaseNow()

	deadline = time.Now().Add(2 * time.Second)
	var st StreamDropStats
	for time.Now().Before(deadline) {
		st = rs.StreamDropStats()
		if st.Total > 0 && st.ByClass["tunnel-closed"] > 0 && lb.count("RELAY-STREAM-DROP") > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st.Total == 0 || st.ByClass["tunnel-closed"] == 0 {
		t.Fatalf("逃生关闭应把在途流分类为 tunnel-closed STREAM-DROP，实际 %+v\n%s", st, lb.dump())
	}
	if n := lb.count("RELAY-STREAM-DROP"); n == 0 {
		t.Fatalf("逃生关闭应记 RELAY-STREAM-DROP，实际 %d\n%s", n, lb.dump())
	}
	line := lb.find("BACKEND-REMOVED name=agent")
	if !strings.Contains(line, "action=close") || !strings.Contains(line, "escape=true") {
		t.Fatalf("逃生关闭日志应明确标 action=close escape=true，实际 %q\n%s", line, lb.dump())
	}
}

func TestDetachDrainConfigResolution(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name string
		env  string
		cfg  *bool
		want bool
	}{
		{"default-drain", "", nil, true},
		{"env-zero-escape", "0", nil, false},
		{"env-false-escape", "false", nil, false},
		{"env-one-drain", "1", nil, true},
		{"invalid-env-defaults-drain", "not-a-bool", nil, true},
		{"config-true-overrides-env", "0", &on, true},
		{"config-false-overrides-env", "1", &off, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BRIDGE_RELAY_DETACH_DRAIN", tc.env)
			rs := New(Config{DetachDrain: tc.cfg, Logf: func(string, ...any) {}})
			defer rs.Close()
			if rs.detachDrain != tc.want {
				t.Fatalf("detachDrain=%v want %v (env=%q cfg=%v)", rs.detachDrain, tc.want, tc.env, tc.cfg)
			}
		})
	}
}
