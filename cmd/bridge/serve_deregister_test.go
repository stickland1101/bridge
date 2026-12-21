package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/relay"
)

// 控制面永久拒绝（设备删除/token 吊销）时：停止重连、调用一次本地清理、返回 0。
func TestRunReversePermanentRejectCleansUp(t *testing.T) {
	goodToken := strings.Repeat("t", 32)
	cases := []struct {
		name     string
		backends []string
		token    string
	}{
		{name: "device removed", backends: nil, token: goodToken},
		{name: "token revoked", backends: []string{"agent"}, token: strings.Repeat("x", 32)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := relay.New(relay.Config{Token: goodToken, Backends: tc.backends, Logf: func(string, ...any) {}})
			srv := httptest.NewServer(rs.Handler())
			defer srv.Close()
			url := "ws" + strings.TrimPrefix(srv.URL, "http") + relay.RegisterPath

			sig := make(chan os.Signal, 1)
			cleanupCalls := 0
			done := make(chan int, 1)
			go func() {
				done <- runReverseWithCleanup(url, "agent", tc.token, "", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
					time.Second, 0, sig, nil, func() error {
						cleanupCalls++
						return nil
					})
			}()
			select {
			case code := <-done:
				if code != 0 {
					t.Fatalf("permanent rejection should exit 0, got %d", code)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("permanent rejection should stop the reconnect loop promptly")
			}
			if cleanupCalls != 1 {
				t.Fatalf("cleanup calls = %d, want 1", cleanupCalls)
			}
		})
	}
}

// 本地清理失败（权限/目录问题）只记录错误，仍以 0 退出且不重连；
// 否则计划任务可能被反复拉起，继续用已吊销 token 打 relay。
func TestRunReversePermanentRejectCleanupErrorStillStops(t *testing.T) {
	rs := relay.New(relay.Config{Token: strings.Repeat("t", 32), Backends: nil, Logf: func(string, ...any) {}})
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + relay.RegisterPath
	var cleanupCalls atomic.Int32
	done := make(chan int, 1)
	go func() {
		done <- runReverseWithCleanup(url, "agent", strings.Repeat("t", 32), "", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
			time.Second, 0, make(chan os.Signal, 1), nil, func() error {
				cleanupCalls.Add(1)
				return errors.New("disk permission denied")
			})
	}()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("cleanup error must not turn permanent rejection into restart, code=%d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("permanent rejection with cleanup error did not stop")
	}
	if got := cleanupCalls.Load(); got != 1 {
		t.Fatalf("cleanup calls = %d, want 1", got)
	}
}

// 临时故障（HTTP 503 / 网络错误）必须继续退避重连，绝不能触发本地清理。
func TestRunReverseTransientKeepsBackoff(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "temporary", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + relay.RegisterPath
	sig := make(chan os.Signal, 1)
	var cleanupCalls atomic.Int32
	done := make(chan int, 1)
	go func() {
		done <- runReverseWithCleanup(url, "agent", strings.Repeat("t", 32), "", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
			time.Second, 0, sig, nil, func() error {
				cleanupCalls.Add(1)
				return nil
			})
	}()

	deadline := time.Now().Add(5 * time.Second)
	for attempts.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	sig <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("signal should exit 0, got %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconnect loop did not stop after signal")
	}
	if got := attempts.Load(); got < 2 {
		t.Fatalf("503 should be retried at least twice, attempts=%d", got)
	}
	if got := cleanupCalls.Load(); got != 0 {
		t.Fatalf("transient failure must not trigger cleanup, calls=%d", got)
	}
}

// 在线后被删卡/offboard：relay 移除后端并断开旧隧道，执行端重连收到
// ERR deregistered 后调用 cleanup 一次并退出 0，不再无限退避。
func TestRunReverseOnlineThenOffboardCleansUp(t *testing.T) {
	goodToken := strings.Repeat("t", 32)
	var mu sync.Mutex
	specs := []relay.BackendSpec{{Name: "agent", Addr: "127.0.0.1:0"}}
	src := func() []relay.BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		out := make([]relay.BackendSpec, 0, len(specs))
		return append(out, specs...)
	}
	rs := relay.New(relay.Config{Token: goodToken, BackendsSource: src, Logf: func(string, ...any) {}})
	defer rs.CloseBackends()
	if added, removed := rs.SyncBackends(); len(added) != 1 || added[0] != "agent" || len(removed) != 0 {
		t.Fatalf("初始同步应新增 agent: +%v -%v", added, removed)
	}
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + relay.RegisterPath

	sig := make(chan os.Signal, 1)
	var cleanupCalls atomic.Int32
	done := make(chan int, 1)
	go func() {
		done <- runReverseWithCleanup(url, "agent", goodToken, "", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
			time.Second, 0, sig, nil, func() error {
				cleanupCalls.Add(1)
				return nil
			})
	}()

	// 先确认在线。
	online := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(rs.Agents()) == 1 {
			online = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !online {
		t.Fatal("执行端未能先注册在线")
	}

	// 删卡：真相源移除 agent，relay 断开在线隧道。
	mu.Lock()
	specs = specs[:0]
	mu.Unlock()
	added, removed := rs.SyncBackends()
	if len(added) != 0 || len(removed) != 1 || removed[0] != "agent" {
		t.Fatalf("删卡同步应移除 agent: +%v -%v", added, removed)
	}

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("删卡后应退出 0，got %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("删卡后执行端未在重连时停止并退出")
	}
	if got := cleanupCalls.Load(); got != 1 {
		t.Fatalf("cleanup calls = %d, want 1", got)
	}
}

// CLI offboard 最后一份策略被删后会同时停用 relay 组；执行端必须仍收到
// 永久拒绝并自卸载，而不是对 HTTP 503 无限退避重试。
func TestRunReverseOnlineThenOffboardDisabledGroupCleansUp(t *testing.T) {
	goodToken := strings.Repeat("t", 32)
	var mu sync.Mutex
	specs := []relay.BackendSpec{{Name: "agent", Addr: "127.0.0.1:0"}}
	src := func() []relay.BackendSpec {
		mu.Lock()
		defer mu.Unlock()
		out := make([]relay.BackendSpec, 0, len(specs))
		return append(out, specs...)
	}
	rs := relay.New(relay.Config{Token: goodToken, BackendsSource: src, Logf: func(string, ...any) {}})
	defer rs.CloseBackends()
	if added, removed := rs.SyncBackends(); len(added) != 1 || len(removed) != 0 {
		t.Fatalf("初始同步应新增 agent: +%v -%v", added, removed)
	}
	srv := httptest.NewServer(rs.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + relay.RegisterPath

	sig := make(chan os.Signal, 1)
	var cleanupCalls atomic.Int32
	done := make(chan int, 1)
	go func() {
		done <- runReverseWithCleanup(url, "agent", goodToken, "", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
			time.Second, 0, sig, nil, func() error {
				cleanupCalls.Add(1)
				return nil
			})
	}()

	deadline := time.Now().Add(5 * time.Second)
	for len(rs.Agents()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(rs.Agents()) == 0 {
		t.Fatal("执行端未能先注册在线")
	}

	// offboard：真相源空表 + relay group 停用（模拟 relay-control 立即生效）。
	mu.Lock()
	specs = []relay.BackendSpec{}
	mu.Unlock()
	rs.SetEnabled(false)

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("offboard 后应退出 0，got %d", code)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("offboard 停用 relay group 后执行端仍在退避重试，未停止并清理")
	}
	if got := cleanupCalls.Load(); got != 1 {
		t.Fatalf("cleanup calls = %d, want 1", got)
	}
}
