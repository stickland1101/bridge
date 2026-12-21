package dash

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/relayctl"
)

// countingHealthServer 模拟 relay 后端端口后面的执行端：所有路径都回 200，
// 并统计收到的 HTTP 请求数（每个请求都是一条打到 relay 后端端口的 TCP 连接）。
func countingHealthServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/health":
			fmt.Fprint(w, `{"ok":true,"active":1,"max_jobs":4,"sessions":1,"max_sessions":4,"load1":0.5}`)
		case "/v1/sysinfo":
			fmt.Fprint(w, `{"ok":true,"name":"fake","procs":1}`)
		case "/v1/procs":
			fmt.Fprint(w, `{"list":[],"total":0}`)
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// relayFixture 写一份最小的 relay-control/relay-status 与执行端策略。
func relayFixture(t *testing.T, srvAddr string, agents int, updated int64, backend string) Config {
	t.Helper()
	dir := t.TempDir()
	control := filepath.Join(dir, "relay-control.json")
	writeFile(t, control, `{"version":1,"groups":{"18880":{"enabled":true}}}`)
	status := filepath.Join(dir, "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		PID: 42, Updated: updated,
		Groups: []relayctl.GroupStatus{{
			ID: "18880", Listen: "127.0.0.1:18880", Enabled: true,
			Agents: agents, Members: []string{backend}, Backends: []string{backend},
			Updated: updated,
			BackendStates: []relayctl.BackendStatus{{
				Name: backend, Addr: srvAddr, Listen: true,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	polDir := filepath.Join(dir, "executors")
	writePolicy(t, polDir, backend, fmt.Sprintf(`{"name":%q,"kind":"resident","roots":["/work"]}`, backend))
	cfg := Config{
		History:           5,
		RelayControlPath:  control,
		RelayStatusPath:   status,
		ExecutorPolicyDir: polDir,
	}
	isolateColabStatePaths(t, &cfg)
	return cfg
}

// TestRelaySessionFixturesNoTCPProbe 是这次修复的验收先失败用例：
//   - 正常：relay 有 1 个 agent、1 个 backend → 只能凭 relay 事实判在线；
//   - 隔离：端口仍回 200，但 relay agents=0 → 不得假在线；
//   - 过期：relay 心跳过期 → UNKNOWN/陈旧，不得报 0 或假在线。
//
// 三态共同要求：dash 对 relay 后端端口发起的 TCP 探活 = 0。
func TestRelaySessionFixturesNoTCPProbe(t *testing.T) {
	now := time.Now().Unix()
	cases := []struct {
		name      string
		agents    int
		updated   int64
		wantOK    bool
		wantState string
		wantText  string
	}{
		{name: "normal", agents: 1, updated: now, wantOK: true, wantState: "online"},
		{name: "isolated", agents: 0, updated: now, wantOK: false, wantState: "unregistered", wantText: "agents=0"},
		{name: "stale", agents: 1, updated: now - 120, wantOK: false, wantState: "unknown", wantText: "UNKNOWN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := countingHealthServer(t)
			cfg := relayFixture(t, strings.TrimPrefix(srv.URL, "http://"), tc.agents, tc.updated, "unicom")
			c := New(loadRouter(t, fmt.Sprintf(`{"name":"unicom","url":%q,"local":false}`, srv.URL)), cfg)
			snap := c.Refresh(context.Background())
			card, ok := cardsByName(snap)["unicom"]
			if !ok {
				t.Fatalf("缺 unicom 卡：%+v", snap.Backends)
			}
			if got := hits.Load(); got != 0 {
				t.Fatalf("dash 对 relay 后端端口发了 %d 次 TCP/HTTP 请求，期望 0（card=%+v）", got, card)
			}
			if card.OK != tc.wantOK {
				t.Fatalf("card.OK=%v，期望 %v：%+v", card.OK, tc.wantOK, card)
			}
			if card.State != tc.wantState {
				t.Fatalf("card.State=%q，期望 %q：%+v", card.State, tc.wantState, card)
			}
			if tc.wantText != "" && !strings.Contains(card.StateText, tc.wantText) {
				t.Fatalf("card.StateText=%q，应包含 %q", card.StateText, tc.wantText)
			}
			ps := c.ProbeStats()
			if ps.RelayBackendRequests != 0 {
				t.Fatalf("RelayBackendRequests=%d，期望 0", ps.RelayBackendRequests)
			}
			if st := ps.Targets["unicom"]; st.Class != probeClassRelayBackend || st.Suppressed == 0 {
				t.Fatalf("逐目标对账缺失：%+v", ps.Targets)
			}
			if tc.name == "stale" {
				if card.LastSeenAt != tc.updated {
					t.Fatalf("stale 时 LastSeenAt=%d，应保留最后上报时间 %d（不能报 0）", card.LastSeenAt, tc.updated)
				}
				if card.OfflineForS <= 0 {
					t.Fatalf("stale 时应给出陈旧秒数，得到 %d", card.OfflineForS)
				}
			}
		})
	}
}

// TestRelayBackend19024NotProbed 用生产里的 19024 端口复现：端口背后回 200
// 不代表 lane 可运行。绑定不到固定端口时跳过（CI 可能已有服务占用）。
func TestRelayBackend19024NotProbed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:19024")
	if err != nil {
		t.Skipf("127.0.0.1:19024 已被占用，跳过固定端口复现：%v", err)
	}
	var hits atomic.Int64
	srv := &httptest.Server{
		Listener: ln,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"ok":true,"active":1,"max_jobs":4,"sessions":1,"max_sessions":4}`)
		})},
	}
	srv.Start()
	t.Cleanup(srv.Close)

	now := time.Now().Unix()
	cfg := relayFixture(t, "127.0.0.1:19024", 0, now, "unicom")
	c := New(loadRouter(t, `{"name":"unicom","url":"http://127.0.0.1:19024","local":false}`), cfg)
	snap := c.Refresh(context.Background())
	card := cardsByName(snap)["unicom"]
	if got := hits.Load(); got != 0 {
		t.Fatalf("127.0.0.1:19024 收到 %d 次请求，期望 0（relay 后端端口不得 TCP 探活；card=%+v）", got, card)
	}
	if card.OK || card.Online {
		t.Fatalf("relay agents=0 时 19024 端口回 200 也不得显示在线：%+v", card)
	}
}

// TestColabIsolatedPort200NotOnline：租约卡即使本地 relay 端口回 200、
// provider 状态文件还说 health_ok，只要 relay 会话表 agents=0，就不得在线。
func TestColabIsolatedPort200NotOnline(t *testing.T) {
	now := time.Now().Unix()
	srv, hits := countingHealthServer(t)
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d}]}`, now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`,
		map[string]string{"colab-a": srv.URL})
	status := filepath.Join(filepath.Dir(fx.leaseAt), "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		Updated: now,
		Groups: []relayctl.GroupStatus{{
			ID: "18881", Listen: "127.0.0.1:18881", Enabled: true,
			Agents: 0, Members: []string{"colab-a"}, Backends: []string{"colab-a"}, Updated: now,
			BackendStates: []relayctl.BackendStatus{{
				Name: "colab-a", Addr: strings.TrimPrefix(srv.URL, "http://"), Listen: true,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	fx.cfg.RelayStatusPath = status
	writeProviderStatus(t, fx.cfg.ProviderStatusDir, "colab.json", fmt.Sprintf(
		`{"provider":"colab","kind":"leased","updated_at":%d,"backends":[`+
			`{"name":"colab-a","state":"active","health_ok":true,"sessions":{"active":2,"max":4}}],"events":[]}`, now))

	c := New(loadRouter(t, ""), fx.cfg)
	card := cardsByName(c.Refresh(context.Background()))["colab-a"]
	if got := hits.Load(); got != 0 {
		t.Fatalf("relay 后端端口收到 %d 次请求，期望 0", got)
	}
	if card.OK || card.Online || card.State == "online" {
		t.Fatalf("relay agents=0 时端口 200/provider 旧状态都不得显示在线：%+v", card)
	}
	if !strings.Contains(card.StateText, "agents=0") {
		t.Fatalf("应明确说明 agents=0，得到 %q", card.StateText)
	}
}
