package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/sched"
)

// —— 测试夹具 ——

// newHealthServer 返回一个总能通过 /v1/health 的最小执行端。
func newHealthServer(t *testing.T, load float64, sessions int64, maxSessions int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"active":1,"max_jobs":4,"sessions":%d,"max_sessions":%d,`+
			`"load1":%g,"cpu":2,"mem_total_mb":1024,"mem_avail_mb":700}`, sessions, maxSessions, load)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newDownServer 返回一个探活必失败的执行端（503）。
func newDownServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// isolateColabStatePaths 把 Collector 里没显式配置的 colab 状态文件指到
// 临时目录下的不存在文件。collectColab 在路径为空时会回落到
// ~/.config/bridge/colab-lease.json 等生产默认路径——单测必须隔离，
// 否则控制面线上的一条 live 租约会让 Refresh 凭空多出卡片。
func isolateColabStatePaths(t *testing.T, cfg *Config) {
	t.Helper()
	dir := t.TempDir()
	if cfg.ColabLeasePath == "" {
		cfg.ColabLeasePath = filepath.Join(dir, "colab-lease.json")
	}
	if cfg.ColabControlPath == "" {
		cfg.ColabControlPath = filepath.Join(dir, "colab-control.json")
	}
	if cfg.ColabHealthPath == "" {
		cfg.ColabHealthPath = filepath.Join(dir, "colab-health.json")
	}
	if cfg.ProviderStatusDir == "" {
		cfg.ProviderStatusDir = filepath.Join(dir, "provider-status")
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeSchedBase 写最小的 sched.json / leases.json，让 collectSched 生效。
func writeSchedBase(t *testing.T, dir string) (policy, leases string) {
	t.Helper()
	policy = filepath.Join(dir, "sched.json")
	leases = filepath.Join(dir, "leases.json")
	writeFile(t, policy, `{"mode":"observe"}`)
	writeFile(t, leases, `{"version":1,"leases":{}}`)
	return policy, leases
}

// colabFixture 是一次 colab 租约采集的输入。
type colabFixture struct {
	cfg     Config
	proxy   string
	leaseAt string
}

func newColabFixture(t *testing.T, leaseJSON, controlJSON, healthJSON string, urls map[string]string) colabFixture {
	t.Helper()
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	leasePath := filepath.Join(dir, "colab-lease.json")
	controlPath := filepath.Join(dir, "colab-control.json")
	healthPath := filepath.Join(dir, "colab-health.json")
	writeFile(t, leasePath, leaseJSON)
	writeFile(t, controlPath, controlJSON)
	writeFile(t, healthPath, healthJSON)
	proxy := filepath.Join(dir, "colab-proxy-status.json")
	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ColabLeasePath:    leasePath,
		ColabControlPath:  controlPath,
		ColabHealthPath:   healthPath,
		ProxyStatusPath:   proxy,
		ProviderStatusDir: filepath.Join(dir, "provider-status"),
		LeaseURL:          func(l sched.ColabLease) string { return urls[l.Backend] },
	}
	return colabFixture{cfg: cfg, proxy: proxy, leaseAt: leasePath}
}

func cardsByName(snap Snapshot) map[string]Backend {
	out := map[string]Backend{}
	for _, b := range snap.Backends {
		out[b.Name] = b
	}
	return out
}

// TestLeaseProbeURLByAccount 覆盖主租约（backend="colab"）按账号定位
// relay 端口，以及账号不匹配时退回按名匹配、都没有时返回空串。
func TestLeaseProbeURLByAccount(t *testing.T) {
	c := &Collector{cfg: Config{}}
	cases := []struct {
		name  string
		lease sched.ColabLease
		want  string
	}{
		{
			name:  "primary account with generic backend",
			lease: sched.ColabLease{Backend: "colab", Account: "primary", Relay: "colab-lab", Endpoint: "colab-lab-machine-id"},
			want:  "http://127.0.0.1:19002",
		},
		{
			name:  "cozzy1141 account",
			lease: sched.ColabLease{Backend: "colab-b", Account: "cozzy1141"},
			want:  "http://127.0.0.1:19003",
		},
		{
			name:  "account wins over backend name",
			lease: sched.ColabLease{Backend: "colab-b", Account: "cozzy1147"},
			want:  "http://127.0.0.1:19004",
		},
		{
			name:  "unknown account falls back to name",
			lease: sched.ColabLease{Backend: "colab-d", Account: "retired"},
			want:  "http://127.0.0.1:19005",
		},
		{
			name:  "no account and unknown backend",
			lease: sched.ColabLease{Backend: "colab", Endpoint: "machine-id"},
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.leaseProbeURL(tc.lease, nil); got != tc.want {
				t.Fatalf("leaseProbeURL(%+v) = %q，期望 %q", tc.lease, got, tc.want)
			}
		})
	}
}

// TestLeaseProbeURLRelayFallback 覆盖 relay backend_states 的兜底顺序：
// 静态表/Endpoint 都没有时才用 listen addr；bind 失败与非法 addr 不探测。
func TestLeaseProbeURLRelayFallback(t *testing.T) {
	c := &Collector{cfg: Config{}}
	states := map[string]RelayBackendState{
		"colab-h": {Name: "colab-h", Addr: "127.0.0.1:19014", Listen: true},
		"colab-g": {Name: "colab-g", Addr: "127.0.0.1:19015", Listen: false, Error: "bind: address already in use"},
		"colab-f": {Name: "colab-f", Addr: "not-a-host-port", Listen: true},
		"colab-a": {Name: "colab-a", Addr: "127.0.0.1:19999", Listen: true},
	}
	cases := []struct {
		name  string
		lease sched.ColabLease
		want  string
	}{
		{
			name:  "new account unknown to static table uses relay listen addr",
			lease: sched.ColabLease{Backend: "colab-h", Account: "cozzy1178"},
			want:  "http://127.0.0.1:19014",
		},
		{
			name:  "relay bind failed is not probed",
			lease: sched.ColabLease{Backend: "colab-g", Account: "cozzy1174"},
			want:  "",
		},
		{
			name:  "malformed relay addr falls back to empty",
			lease: sched.ColabLease{Backend: "colab-f", Account: "cozzy1163"},
			want:  "",
		},
		{
			name:  "static table keeps priority over relay addr",
			lease: sched.ColabLease{Backend: "colab-a", Account: "primary"},
			want:  "http://127.0.0.1:19002",
		},
		{
			name:  "endpoint keeps priority over relay addr",
			lease: sched.ColabLease{Backend: "colab-h", Account: "cozzy1178", Endpoint: "http://10.0.0.9:19014"},
			want:  "http://10.0.0.9:19014",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.leaseProbeURL(tc.lease, states); got != tc.want {
				t.Fatalf("leaseProbeURL(%+v) = %q，期望 %q", tc.lease, got, tc.want)
			}
		})
	}
}

// TestColabCardUsesRelayAddrWithoutProbe：新账号不在静态表、租约也无
// endpoint 时，卡片仍用 relay 上报的 listen addr 展示 URL，但 relay 后端
// 端口一律不做 TCP 探活；agents 未上报时在线态是 UNKNOWN/未注册，不是 200。
func TestColabCardUsesRelayAddrWithoutProbe(t *testing.T) {
	now := time.Now().Unix()
	healthy := newHealthServer(t, 1.2, 2, 8)
	addr := strings.TrimPrefix(healthy.URL, "http://")
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-h","account":"cozzy1178","id":"l-h","status":"active","role":"active","expires_at":%d}]}`,
		now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`, map[string]string{})
	status := filepath.Join(filepath.Dir(fx.leaseAt), "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		Updated: now,
		Groups: []relayctl.GroupStatus{{
			ID: "18881", Listen: "127.0.0.1:18881", Enabled: true,
			Members: []string{"colab-h"}, Backends: []string{"colab-h"}, Updated: now,
			BackendStates: []relayctl.BackendStatus{{
				Name: "colab-h", Addr: addr, Listen: true,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	fx.cfg.RelayStatusPath = status
	c := New(loadRouter(t, ""), fx.cfg)
	b := cardsByName(c.Refresh(context.Background()))["colab-h"]
	if b.URL != healthy.URL {
		t.Fatalf("URL = %q，期望 relay addr 展示为 %q", b.URL, healthy.URL)
	}
	if b.OK || b.Online || b.State != "unregistered" {
		t.Fatalf("relay agents=0 时不得探活/显示在线：%+v", b)
	}
	if b.Sessions != 0 {
		t.Fatalf("零探活不应有画像，Sessions = %d", b.Sessions)
	}
}

// TestColabCardRelayFallbackSkipsBindFailed：relay 报 listen=false 时不拿
// 该 addr 探测，卡片保持 no_port，并由 applyRelayState 升级成 bind_failed。
func TestColabCardRelayFallbackSkipsBindFailed(t *testing.T) {
	now := time.Now().Unix()
	healthy := newHealthServer(t, 0.3, 1, 8)
	addr := strings.TrimPrefix(healthy.URL, "http://")
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-g","account":"cozzy1174","id":"l-g","status":"active","role":"active","expires_at":%d}]}`,
		now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`, map[string]string{})
	status := filepath.Join(filepath.Dir(fx.leaseAt), "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		Updated: now,
		Groups: []relayctl.GroupStatus{{
			ID: "18881", Listen: "127.0.0.1:18881", Enabled: true,
			Members: []string{"colab-g"}, Backends: []string{"colab-g"}, Updated: now,
			BackendStates: []relayctl.BackendStatus{{
				Name: "colab-g", Addr: addr, Listen: false,
				Error: "listen tcp " + addr + ": bind: address already in use", FailedAt: now,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	fx.cfg.RelayStatusPath = status
	c := New(loadRouter(t, ""), fx.cfg)
	b := cardsByName(c.Refresh(context.Background()))["colab-g"]
	if b.URL != "" {
		t.Fatalf("listen=false 不应产生探测地址，URL = %q", b.URL)
	}
	if b.State != "bind_failed" {
		t.Fatalf("State = %q，期望 bind_failed（%+v）", b.State, b)
	}
	if b.OK || b.Sessions != 0 {
		t.Fatalf("bind_failed 卡片不应被探活：%+v", b)
	}
}

// TestColabLeaseCardsExpand 覆盖"租约 → 卡片"的映射：
// 一条 live 租约一张卡、角色徽章、账号/剩余时间、探不到画像仍保留卡片。
func TestColabLeaseCardsExpand(t *testing.T) {
	now := time.Now().Unix()
	healthy := newHealthServer(t, 2.5, 3, 8)
	idle := newHealthServer(t, 0.4, 1, 8)
	down := newDownServer(t)

	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d,"relay":"colab-a"},
		{"backend":"colab-b","account":"cozzy1141","id":"l-b","status":"active","role":"warm","expires_at":%d,"relay":"colab-b"},
		{"backend":"colab-c","account":"cozzy1147","id":"l-c","status":"active","role":"pool","expires_at":%d,"relay":"colab-c"},
		{"backend":"colab-d","account":"cozzy1149","id":"l-d","status":"active","role":"active","draining":true,"draining_since":%d,"expires_at":%d,"relay":"colab-d"},
		{"backend":"colab-e","account":"retired","id":"l-e","status":"stopped","expires_at":%d}
	]}`, now+3600, now+1800, now+600, now-10, now-5, now-600)
	controlJSON := fmt.Sprintf(`{"version":1,"backends":{"colab-d":{"drain_until":%d,"reason":"maintenance"}}}`, now+600)
	healthJSON := fmt.Sprintf(`{"version":1,"backends":{"colab-b":{"consecutive_failures":2,"cooldown_until":%d,"last_error":"http 503"}}}`, now+300)

	fx := newColabFixture(t, leaseJSON, controlJSON, healthJSON, map[string]string{
		"colab-a": healthy.URL,
		"colab-b": down.URL,
		"colab-c": idle.URL,
		// colab-d 故意给一个不可达地址：卡片必须保留，画像区标不可用。
		"colab-d": "http://127.0.0.1:1",
	})
	writeFile(t, fx.proxy, fmt.Sprintf(`{"version":1,"mode":"balance","targets":["colab-a","colab-b"],`+
		`"weights":{"colab-a":2,"colab-b":1},"generation":8,"connections":{"colab-a":3,"colab-b":0},`+
		`"updated":%d}`, now))

	c := New(loadRouter(t, ""), fx.cfg)
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)

	if len(by) != 4 {
		t.Fatalf("应展开 4 条 live 租约卡（stopped 的 colab-e 不算），得到 %d: %+v", len(by), by)
	}
	for _, name := range []string{"colab-a", "colab-b", "colab-c", "colab-d"} {
		if b, ok := by[name]; !ok || b.Kind != "colab" {
			t.Fatalf("%s 应有 kind=colab 卡片，得到 %+v", name, b)
		}
	}
	if _, ok := by["colab-e"]; ok {
		t.Fatal("stopped 租约不应出卡片")
	}
	if by["colab-d"].Status != "active" || !by["colab-d"].Expired {
		t.Fatalf("过期租约应保留并标记不可服务：%+v", by["colab-d"])
	}

	a := by["colab-a"]
	if a.Account != "primary" || a.RoleBadge != "active" || a.Status != "active" {
		t.Fatalf("colab-a 元数据不对：%+v", a)
	}
	if !a.OK || a.Sessions != 3 || a.MaxSessions != 8 || a.Load1 != 2.5 || a.CPU != 2 {
		t.Fatalf("colab-a 画像未从租约 relay 探活填充：%+v", a)
	}
	if a.RemainingS <= 3500 || a.RemainingS > 3600 || a.Expired {
		t.Fatalf("colab-a 剩余时间不对：%d", a.RemainingS)
	}
	if a.Proxy == nil || a.Proxy.Mode != "balance" || a.Proxy.Connections != 3 || a.Proxy.Weight != 2 {
		t.Fatalf("colab-a 代理信息不对：%+v", a.Proxy)
	}

	b := by["colab-b"]
	if b.RoleBadge != "warm" {
		t.Fatalf("colab-b 角色徽章应为 warm，得到 %q", b.RoleBadge)
	}
	if b.OK {
		t.Fatal("colab-b 探活应失败")
	}
	if b.Err == "" {
		t.Fatal("colab-b 画像不可用时应保留错误说明")
	}
	if b.CooldownUntil == 0 {
		t.Fatalf("colab-b 冷却标记丢失：%+v", b)
	}

	cc := by["colab-c"]
	if cc.RoleBadge != "pool" {
		t.Fatalf("colab-c 角色徽章应为 pool，得到 %q", cc.RoleBadge)
	}
	if !cc.OK || cc.Load1 != 0.4 {
		t.Fatalf("colab-c 画像不对：%+v", cc)
	}

	d := by["colab-d"]
	if !d.Draining || d.RoleBadge != "draining" {
		t.Fatalf("colab-d 应为排空卡：%+v", d)
	}
	if d.DrainUntil == 0 {
		t.Fatalf("colab-d 排空截止时间丢失：%+v", d)
	}
	if !d.Expired || d.RemainingS >= 0 {
		t.Fatalf("colab-d 应标记已过期：expired=%v remain=%d", d.Expired, d.RemainingS)
	}
	if d.OK || d.Err == "" {
		t.Fatalf("colab-d 探不到时应保留卡片并标画像不可用：%+v", d)
	}

	// 池子汇总：4 台里 2 台在线（a、c），总负载 2.9，最闲 colab-c。
	pool := snap.Sched.ColabPool
	if pool == nil {
		t.Fatal("Sched 应带 colab 池子汇总")
	}
	if pool.Total != 4 || pool.Online != 2 {
		t.Fatalf("池子在线数不对：%+v", pool)
	}
	if pool.Load1 < 2.89 || pool.Load1 > 2.91 {
		t.Fatalf("池子总负载 = %v，期望 2.9", pool.Load1)
	}
	if pool.IdleBackend != "colab-c" || pool.IdleLoad1 != 0.4 {
		t.Fatalf("最闲的一台不对：%+v", pool)
	}
	if pool.Draining != 1 || pool.Expired != 1 {
		t.Fatalf("排空/过期计数不对：%+v", pool)
	}
}

// writePolicy 在 executors/ 目录写一份最小策略（面板只读解析展示字段，
// 不做 Validate，所以不需要 token 文件）。
func writePolicy(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, name+".json"), body)
}

// TestServerExecutorCardsMergeRelayAndPolicies 覆盖服务器执行端一卡一台：
// executors/ 策略元数据 + backends.json 的 URL + relay-status 成员合并，
// colab 成员交给租约卡。
func TestServerExecutorCardsMergeRelayAndPolicies(t *testing.T) {
	now := time.Now().Unix()
	agentSrv := newHealthServer(t, 0.8, 2, 6)
	ecsSrv := newHealthServer(t, 1.2, 0, 4)
	colabSrv := newHealthServer(t, 0.3, 1, 2)
	legacySrv := newHealthServer(t, 0.1, 0, 1)

	dir := t.TempDir()
	polDir := filepath.Join(dir, "executors")
	writePolicy(t, polDir, "agent", `{"name":"agent","kind":"","roots":["/work","/tmp"],"sessions":{"max":8,"idle":"30m"}}`)
	writePolicy(t, polDir, "ecs2", `{"name":"ecs2","kind":"resident","roots":["/data"],"sessions":{"max":4}}`)
	// 调度摘要：面板不再读它取 URL/roots，但会对账清理；这里放一条与策略
	// 一致的条目（应保留）+ 一条残留（应被删除）。
	exPath := filepath.Join(dir, "executors.json")
	writeFile(t, exPath, fmt.Sprintf(`{"version":1,"updated":%d,"executors":{
		"agent":{"backend_url":%q,"applied_at":%d},
		"ghost":{"backend_url":"http://127.0.0.1:19999","policy_path":"/nonexistent/ghost.json","applied_at":%d}
	}}`, now, agentSrv.URL, now, now))

	control := filepath.Join(dir, "relay-control.json")
	writeFile(t, control, `{"version":1,"groups":{"18880":{"enabled":true},"18881":{"enabled":true}}}`)
	status := filepath.Join(dir, "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		PID: 42, Updated: now, Groups: []relayctl.GroupStatus{
			{ID: "18880", Listen: "127.0.0.1:18880", Enabled: true, Agents: 1,
				Members: []string{"agent", "ecs2"}, Backends: []string{"agent"}, Updated: now},
			{ID: "18881", Listen: "127.0.0.1:18881", Enabled: true,
				Members: []string{"colab-a"}, Backends: []string{"colab-a"}, Updated: now},
		},
	}); err != nil {
		t.Fatal(err)
	}

	policy, leases := writeSchedBase(t, dir)
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d}]}`, now+3600))

	cfg := Config{
		History:           5,
		LegacyStateWriter: true, // This fixture also checks persisted pruning.
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ColabLeasePath:    leasePath,
		ExecutorsPath:     exPath,
		ExecutorPolicyDir: polDir,
		RelayControlPath:  control,
		RelayStatusPath:   status,
		LeaseURL:          func(l sched.ColabLease) string { return colabSrv.URL },
	}
	isolateColabStatePaths(t, &cfg)
	// backends.json 里保留 agent（旧卡）、ecs2 与一个无关后端 legacy1：
	// agent/ecs2 应让位给 server 卡，legacy1 仍是传统卡片。
	rt := loadRouter(t, fmt.Sprintf(`{"name":"agent","url":%q,"local":false},`+
		`{"name":"ecs2","url":%q,"local":false},`+
		`{"name":"legacy1","url":%q,"local":false}`, agentSrv.URL, ecsSrv.URL, legacySrv.URL))
	c := New(rt, cfg)
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)

	agent := by["agent"]
	if agent.Kind != "server" {
		t.Fatalf("agent 应为 server 卡，得到 %q", agent.Kind)
	}
	if agent.URL != agentSrv.URL {
		t.Fatalf("agent URL 应取 backends.json：%q", agent.URL)
	}
	if strings.Join(agent.Roots, ",") != "/work,/tmp" {
		t.Fatalf("agent roots = %+v", agent.Roots)
	}
	if agent.MaxSessions != 8 || agent.Sessions != 2 || !agent.OK || agent.Load1 != 0.8 {
		t.Fatalf("agent 实测健康/上限不对：%+v", agent)
	}
	if agent.RuntimeKind != executor.KindResident {
		t.Fatalf("空 kind 策略应回填 resident，得到 %q", agent.RuntimeKind)
	}
	if !agent.Deletable {
		t.Fatal("有 resident 策略的设备应可删除")
	}
	ecs := by["ecs2"]
	if ecs.Kind != "server" || ecs.URL != ecsSrv.URL || !ecs.OK || ecs.MaxSessions != 4 {
		t.Fatalf("ecs2 卡片不对：%+v", ecs)
	}
	if c, ok := by["colab-a"]; !ok || c.Kind != "colab" {
		t.Fatalf("colab-a 应由租约卡表示，得到 %+v", c)
	}
	if _, ok := by["colab"]; ok {
		t.Fatal("colab 成员不应再生成 server 卡")
	}
	legacy := by["legacy1"]
	if legacy.Kind != "" {
		t.Fatalf("无关后端应保持传统卡片：%+v", legacy)
	}
	for _, b := range snap.Backends {
		if b.Name == "agent" && b.Kind == "" {
			t.Fatal("同一个 agent 出现了两张卡")
		}
	}
	if snap.Relay == nil || !snap.Relay.Reported {
		t.Fatalf("relay 上报标记丢失：%+v", snap.Relay)
	}
	// 对账：ghost 条目没有策略、也不在 backends.json → 从摘要里删掉。
	if snap.Registry == nil || len(snap.Registry.Pruned) == 0 {
		t.Fatalf("注册表对账应记录删除动作：%+v", snap.Registry)
	}
	raw, err := os.ReadFile(exPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "ghost") {
		t.Fatalf("残留条目应被删除：%s", raw)
	}
	if !strings.Contains(string(raw), "agent") {
		t.Fatalf("有效条目不应被删：%s", raw)
	}
}

// TestServerCardsSkipColabPoolMembers 覆盖幽灵卡：relay 18881 组上报了
// Colab 池成员，但策略目录与租约文件都没有 colab-a 的记录，这些成员不能
// 合成服务器卡；普通 agent/ecs2 卡不受影响。
func TestServerCardsSkipColabPoolMembers(t *testing.T) {
	now := time.Now().Unix()
	agentSrv := newHealthServer(t, 0.8, 2, 6)
	ecsSrv := newHealthServer(t, 1.2, 0, 4)

	dir := t.TempDir()
	polDir := filepath.Join(dir, "executors")
	writePolicy(t, polDir, "agent", `{"name":"agent","roots":["/work"],"sessions":{"max":8}}`)
	writePolicy(t, polDir, "ecs2", `{"name":"ecs2","kind":"resident","roots":["/data"],"sessions":{"max":4}}`)

	control := filepath.Join(dir, "relay-control.json")
	writeFile(t, control, `{"version":1,"groups":{"18880":{"enabled":true},"18881":{"enabled":true}}}`)
	status := filepath.Join(dir, "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		PID: 42, Updated: now, Groups: []relayctl.GroupStatus{
			{ID: "18880", Listen: "127.0.0.1:18880", Enabled: true, Agents: 1,
				Members: []string{"agent", "ecs2"}, Backends: []string{"agent"}, Updated: now},
			{ID: "18881", Listen: "127.0.0.1:18881", Enabled: true,
				Members:  []string{"colab-a", "colab-b", "colab-c", "colab-d"},
				Backends: []string{"colab-a"}, Updated: now},
		},
	}); err != nil {
		t.Fatal(err)
	}

	policy, leases := writeSchedBase(t, dir)
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, `{"version":1,"leases":[]}`)

	cfg := Config{
		History:           5,
		SchedPolicyPath:   policy,
		LeasesPath:        leases,
		ColabLeasePath:    leasePath,
		ExecutorPolicyDir: polDir,
		RelayControlPath:  control,
		RelayStatusPath:   status,
	}
	isolateColabStatePaths(t, &cfg)
	// backends.json 里没有池中任何一台：若冒出 colab-* 卡只能是 relay 成员误合成。
	c := New(loadRouter(t, fmt.Sprintf(`{"name":"agent","url":%q,"local":false},`+
		`{"name":"ecs2","url":%q,"local":false}`, agentSrv.URL, ecsSrv.URL)), cfg)
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)

	for _, name := range []string{"colab-a", "colab-b", "colab-c", "colab-d"} {
		if b, ok := by[name]; ok {
			t.Fatalf("%s 是 Colab 池成员，不应出现服务器卡：%+v", name, b)
		}
	}
	if len(snap.Backends) != 2 {
		t.Fatalf("应恰好 2 张卡（agent、ecs2），得到 %d: %+v", len(snap.Backends), snap.Backends)
	}
	agent := by["agent"]
	if agent.Kind != "server" || agent.URL != agentSrv.URL || strings.Join(agent.Roots, ",") != "/work" {
		t.Fatalf("agent 卡应保持不变：%+v", agent)
	}
	if !agent.OK || agent.MaxSessions != 8 || agent.Sessions != 2 || agent.Load1 != 0.8 {
		t.Fatalf("agent 探活/上限不对：%+v", agent)
	}
	ecs := by["ecs2"]
	if ecs.Kind != "server" || ecs.URL != ecsSrv.URL || !ecs.OK || ecs.MaxSessions != 4 {
		t.Fatalf("ecs2 卡应保持不变：%+v", ecs)
	}
}

// TestServerCardsStaleRelayStillShown：心跳过期只打标记，不隐藏。
func TestServerCardsStaleRelayStillShown(t *testing.T) {
	old := time.Now().Add(-2 * time.Minute).Unix()
	agentSrv := newHealthServer(t, 0.5, 1, 4)

	dir := t.TempDir()
	exPath := filepath.Join(dir, "executors.json")
	writeFile(t, exPath, fmt.Sprintf(`{"version":1,"executors":{"agent":{"backend_url":%q,"applied_at":%d}}}`,
		agentSrv.URL, old))
	control := filepath.Join(dir, "relay-control.json")
	writeFile(t, control, `{"version":1,"groups":{"18880":{"enabled":true}}}`)
	status := filepath.Join(dir, "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		Updated: old,
		Groups: []relayctl.GroupStatus{{ID: "18880", Enabled: true,
			Members: []string{"agent"}, Updated: old}},
	}); err != nil {
		t.Fatal(err)
	}

	c := New(loadRouter(t, ""), Config{
		History: 5, ExecutorsPath: exPath,
		RelayControlPath: control, RelayStatusPath: status,
	})
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)
	agent, ok := by["agent"]
	if !ok || agent.Kind != "server" {
		t.Fatalf("relay 状态过期仍应展示 server 卡：%+v", by)
	}
	if !agent.Stale {
		t.Fatalf("relay 心跳过期应打 stale 标记：%+v", agent)
	}
	if snap.Relay == nil || !snap.Relay.Stale {
		t.Fatalf("RelayState.Stale 应为 true：%+v", snap.Relay)
	}
}

// TestServerCardsFallbackWithoutRelayStatus：relay 状态缺失时回到
// backends.json 的旧行为，不合成 server 卡。
func TestServerCardsFallbackWithoutRelayStatus(t *testing.T) {
	agentSrv := newHealthServer(t, 0.5, 1, 4)
	dir := t.TempDir()
	exPath := filepath.Join(dir, "executors.json")
	writeFile(t, exPath, fmt.Sprintf(`{"version":1,"executors":{"agent":{"backend_url":%q},"ecs2":{"backend_url":%q}}}`,
		agentSrv.URL, agentSrv.URL))

	c := New(loadRouter(t, fmt.Sprintf(`{"name":"agent","url":%q,"local":false}`, agentSrv.URL)), Config{
		History:       5,
		ExecutorsPath: exPath,
		// relay 状态文件不存在：LoadStatus 返回空 groups。
		RelayStatusPath: filepath.Join(dir, "missing-relay-status.json"),
	})
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)
	agent, ok := by["agent"]
	if !ok {
		t.Fatal("回落到 backends.json 后 agent 旧卡应存在")
	}
	if agent.Kind != "" {
		t.Fatalf("relay 状态缺失时不应合成 server 卡：%+v", agent)
	}
	if _, ok := by["ecs2"]; ok {
		t.Fatal("relay 状态缺失时不应凭空出现 executors-only 卡片")
	}
}

// TestColabCardsProxyMissingDegrades：proxy 状态缺失只是不显示代理信息。
func TestColabCardsProxyMissingDegrades(t *testing.T) {
	now := time.Now().Unix()
	srv := newHealthServer(t, 1, 1, 4)
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d}]}`, now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`,
		map[string]string{"colab-a": srv.URL})
	// 不写 fx.proxy：文件缺失。
	c := New(loadRouter(t, ""), fx.cfg)
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)
	a, ok := by["colab-a"]
	if !ok || !a.OK {
		t.Fatalf("proxy 缺失不应影响租约卡：%+v", by)
	}
	if a.Proxy != nil {
		t.Fatalf("proxy 状态缺失时不应有代理信息：%+v", a.Proxy)
	}
	if snap.Sched == nil || snap.Sched.ColabPool == nil || snap.Sched.ColabPool.Online != 1 {
		t.Fatalf("池子汇总应仍可用：%+v", snap.Sched)
	}
}

// TestColabFallbackKeepsLegacyCardWhenLeasesMissing：租约文件缺失/为空时
// 不能把 backends.json 里的 colab 卡整块抑制掉，应保持今天的单卡展示。
func TestColabFallbackKeepsLegacyCardWhenLeasesMissing(t *testing.T) {
	srv := newHealthServer(t, 0.9, 1, 4)
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	cfg := Config{
		History:         5,
		SchedPolicyPath: policy,
		LeasesPath:      leases,
		// 租约文件不存在：没有可展开的租约卡。
		ColabLeasePath: filepath.Join(dir, "missing-colab-lease.json"),
	}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, fmt.Sprintf(`{"name":"colab","url":%q,"kind":"colab","local":false}`, srv.URL)), cfg)
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)
	colab, ok := by["colab"]
	if !ok {
		t.Fatalf("租约缺失时应回落到 backends.json 的 colab 卡：%+v", by)
	}
	if colab.Kind != "" {
		t.Fatalf("回落卡应是传统卡片，得到 %+v", colab)
	}
	if snap.Sched != nil && snap.Sched.ColabPool != nil {
		t.Fatalf("没有租约时不应有池子汇总：%+v", snap.Sched.ColabPool)
	}
}

// TestLiveColabLeaseAddsCardWithoutTouchingLocal 用临时租约文件放一条
// live 的 colab-d 租约，确认 Refresh 确实多出一张 colab 卡，而 local 卡
// 的字段仍来自 backends.json/sched，不被租约卡影响。
func TestLiveColabLeaseAddsCardWithoutTouchingLocal(t *testing.T) {
	health := newHealthServer(t, 1.5, 2, 6)
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	// local 的上限来自策略（3），与 colab 租约卡的 max_sessions 无关。
	writeFile(t, policy, `{"mode":"observe","local":{"max_local_cli":3}}`)
	leasePath := filepath.Join(dir, "colab-lease.json")
	writeFile(t, leasePath, fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-d","account":"cozzy1149","id":"l-d","status":"active","role":"active","expires_at":%d}]}`,
		time.Now().Unix()+3600))

	cfg := Config{
		History:         10,
		SchedPolicyPath: policy,
		LeasesPath:      leases,
		ColabLeasePath:  leasePath,
		LocalSys: func() proto.SysInfo {
			return proto.SysInfo{OK: true, Name: "local", MemTotalM: 1806, MemAvailM: 546, MemUsedP: 69.7, Procs: 150}
		},
		LeaseURL: func(l sched.ColabLease) string {
			if l.Backend == "colab-d" {
				return health.URL
			}
			return ""
		},
	}
	isolateColabStatePaths(t, &cfg) // 只补 control/health；租约文件用上面这条
	c := New(loadRouter(t, `{"name":"local","local":true,"priority":0}`), cfg)
	snap := c.Refresh(context.Background())
	if len(snap.Backends) != 2 {
		t.Fatalf("应恰好 2 张卡（local + colab-d），得到 %d: %+v", len(snap.Backends), snap.Backends)
	}
	by := cardsByName(snap)
	local, ok := by["local"]
	if !ok || local.Kind != "" {
		t.Fatalf("local 卡应保持传统卡片：%+v", local)
	}
	if !local.OK || local.Sessions != 0 || local.MaxSessions != 3 {
		t.Fatalf("local 卡字段被租约卡带偏：%+v", local)
	}
	cd, ok := by["colab-d"]
	if !ok || cd.Kind != "colab" || cd.Account != "cozzy1149" {
		t.Fatalf("colab-d 卡未按租约生成：%+v", cd)
	}
	if !cd.OK || cd.Sessions != 2 || cd.MaxSessions != 6 || cd.Load1 != 1.5 {
		t.Fatalf("colab-d 画像不对：%+v", cd)
	}
	if snap.Sched == nil || snap.Sched.ColabPool == nil || snap.Sched.ColabPool.Online != 1 {
		t.Fatalf("池子汇总应包含这张在线租约：%+v", snap.Sched)
	}
}

// TestSnapshotDeepCopiesDynamicCards 确认动态卡片的切片/指针被深拷贝，
// 调用方改快照不会污染采集缓存。
func TestSnapshotDeepCopiesDynamicCards(t *testing.T) {
	now := time.Now().Unix()
	srv := newHealthServer(t, 1, 1, 4)
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d}]}`, now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`,
		map[string]string{"colab-a": srv.URL})
	writeFile(t, fx.proxy, fmt.Sprintf(`{"version":1,"mode":"balance","weights":{"colab-a":2},"connections":{"colab-a":1},"updated":%d}`, now))
	c := New(loadRouter(t, ""), fx.cfg)
	c.Refresh(context.Background())

	s1 := c.Snapshot()
	for i := range s1.Backends {
		if s1.Backends[i].Name != "colab-a" {
			continue
		}
		if s1.Backends[i].Proxy != nil {
			s1.Backends[i].Proxy.Connections = 99
		}
	}
	s2 := c.Snapshot()
	for _, b := range s2.Backends {
		if b.Name == "colab-a" && b.Proxy != nil && b.Proxy.Connections == 99 {
			t.Fatal("Snapshot 未深拷贝 Proxy")
		}
	}
	if s2.Sched != nil && s2.Sched.ColabPool != nil {
		s2.Sched.ColabPool.Online = 99
		if s3 := c.Snapshot(); s3.Sched.ColabPool.Online == 99 {
			t.Fatal("Snapshot 未深拷贝 ColabPool")
		}
	}
	if _, err := json.Marshal(s2); err != nil {
		t.Fatal(err)
	}
}

// newEmpty503Server 模拟 relay 后端空载：最小 503、无 body。
func newEmpty503Server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newSwitchableHealthServer 返回一个可切换“健康 / 空载 503”的执行端，
// 用于验证探活失败后画像保鲜。
func newSwitchableHealthServer(t *testing.T, load float64, sessions int64, maxSessions int) (*httptest.Server, *atomic.Bool) {
	t.Helper()
	var up atomic.Bool
	up.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"active":1,"max_jobs":4,"sessions":%d,"max_sessions":%d,`+
			`"load1":%g,"cpu":2,"mem_total_mb":1024,"mem_avail_mb":700}`, sessions, maxSessions, load)
	}))
	t.Cleanup(srv.Close)
	return srv, &up
}

// TestColabProbeFailureStates 覆盖三类状态文案：starting → 启动中；
// active 但 503 → 未挂载（补位中）；draining/degraded → 对应说明。
// 卡片不能再把裸 503 当主文案。
func TestColabProbeFailureStates(t *testing.T) {
	now := time.Now().Unix()
	down := newEmpty503Server(t)
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d},
		{"backend":"colab-b","account":"cozzy1141","id":"l-b","status":"starting","role":"warm","expires_at":%d},
		{"backend":"colab-c","account":"cozzy1147","id":"l-c","status":"active","role":"active","draining":true,"expires_at":%d},
		{"backend":"colab-d","account":"cozzy1149","id":"l-d","status":"degraded","role":"active","degraded":true,"expires_at":%d}]}`,
		now+600, now+600, now+600, now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`,
		map[string]string{"colab-a": down.URL, "colab-b": down.URL, "colab-c": down.URL, "colab-d": down.URL})
	c := New(loadRouter(t, ""), fx.cfg)
	snap := c.Refresh(context.Background())
	by := cardsByName(snap)

	cases := []struct {
		name     string
		state    string
		wantText string
	}{
		{"colab-a", "unmounted", "执行端未挂载（补位中）"},
		{"colab-b", "starting", "执行端启动中"},
		{"colab-c", "draining", "排空中"},
		{"colab-d", "degraded", "降级"},
	}
	for _, tc := range cases {
		b, ok := by[tc.name]
		if !ok {
			t.Fatalf("%s 卡片缺失", tc.name)
		}
		if b.OK {
			t.Fatalf("%s 探活应失败：%+v", tc.name, b)
		}
		if b.State != tc.state {
			t.Fatalf("%s State = %q，期望 %q（%+v）", tc.name, b.State, tc.state, b)
		}
		if !strings.Contains(b.StateText, tc.wantText) {
			t.Fatalf("%s StateText = %q，期望包含 %q", tc.name, b.StateText, tc.wantText)
		}
		if strings.Contains(b.StateText, "http 503") || strings.Contains(b.StateText, "empty body") {
			t.Fatalf("%s 主文案不应暴露裸 503：%q", tc.name, b.StateText)
		}
		if b.ProfileStale || b.ProfileAgeS != 0 {
			t.Fatalf("%s 没有历史成功画像时不应标保鲜：%+v", tc.name, b)
		}
	}
	// 原始错误仍保留在详情字段（可读文案来自 client 的映射）。
	a := by["colab-a"]
	if !strings.Contains(a.Err, "relay 503") && !strings.Contains(a.Err, "503") {
		t.Fatalf("详情字段应保留状态码信息：%q", a.Err)
	}
	if a.ProbeErr == "" {
		t.Fatalf("ProbeErr 应保留原始探活错误：%+v", a)
	}
}

// TestColabProfileFreshnessKeepsLastProfile：探活失败时保留上次成功画像
// 并标注数据年龄，而不是整卡只剩错误。
func TestColabProfileFreshnessKeepsLastProfile(t *testing.T) {
	now := time.Now().Unix()
	srv, up := newSwitchableHealthServer(t, 2.5, 3, 8)
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`,
		map[string]string{"colab-a": srv.URL})
	c := New(loadRouter(t, ""), fx.cfg)

	first := cardsByName(c.Refresh(context.Background()))["colab-a"]
	if !first.OK || first.Sessions != 3 || first.Load1 != 2.5 || first.MaxSessions != 8 {
		t.Fatalf("首轮健康画像不对：%+v", first)
	}

	// 后端变空载：第二轮探活失败，但画像应沿用首轮数值。
	up.Store(false)
	b := cardsByName(c.Refresh(context.Background()))["colab-a"]
	if b.OK {
		t.Fatalf("第二轮探活应失败：%+v", b)
	}
	if b.State != "unmounted" {
		t.Fatalf("State = %q，期望 unmounted（%+v）", b.State, b)
	}
	if !b.ProfileStale {
		t.Fatalf("应标记画像来自缓存：%+v", b)
	}
	if b.ProfileAgeS < 0 || b.ProfileAgeS > 60 {
		t.Fatalf("画像年龄不合理：%d", b.ProfileAgeS)
	}
	if b.Sessions != 3 || b.Load1 != 2.5 || b.MaxSessions != 8 ||
		b.MemTotalMB != 1024 || b.MemAvailMB != 700 || b.Active != 1 {
		t.Fatalf("探活失败后应保留上次成功画像：%+v", b)
	}
	if !strings.Contains(b.StateText, "未挂载") {
		t.Fatalf("失败文案应说明未挂载：%q", b.StateText)
	}
}

// TestProbeFailureWordingTimeoutRefused：超时与连接拒绝要和 503 区分措辞。
func TestProbeFailureWordingTimeoutRefused(t *testing.T) {
	c := New(loadRouter(t, ""), Config{History: 5})
	cases := []struct {
		name      string
		h         client.Health
		wantState string
		wantText  string
	}{
		{"timeout", client.Health{Failure: client.FailTimeout, ErrText: "context deadline exceeded"}, "timeout", "探活超时"},
		{"refused", client.Health{Failure: client.FailRefused, ErrText: "connect: connection refused"}, "refused", "连接被拒"},
		{"http503", client.Health{Failure: client.FailHTTP, StatusCode: http.StatusServiceUnavailable, ErrText: "relay 503（后端空载）"}, "unmounted", "未挂载"},
		{"http502", client.Health{Failure: client.FailHTTP, StatusCode: http.StatusBadGateway, ErrText: "http 502: bad gateway"}, "http", "HTTP 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			card := Backend{Name: "x", Kind: "colab", Status: "active", RoleBadge: "active"}
			c.applyHealth(&card, tc.h)
			if card.State != tc.wantState {
				t.Fatalf("State = %q，期望 %q", card.State, tc.wantState)
			}
			if !strings.Contains(card.StateText, tc.wantText) {
				t.Fatalf("StateText = %q，期望包含 %q", card.StateText, tc.wantText)
			}
		})
	}
}

// TestColabCardRelayBindError：relay 状态里的绑端口失败要变成明确文案，
// REGISTER 被拒原因也要透出到卡片。
func TestColabCardRelayBindError(t *testing.T) {
	now := time.Now().Unix()
	down := newEmpty503Server(t)
	leaseJSON := fmt.Sprintf(`{"version":1,"leases":[
		{"backend":"colab-a","account":"primary","id":"l-a","status":"active","role":"active","expires_at":%d}]}`,
		now+600)
	fx := newColabFixture(t, leaseJSON, `{"version":1,"backends":{}}`, `{"version":1,"backends":{}}`,
		map[string]string{"colab-a": down.URL})
	status := filepath.Join(filepath.Dir(fx.leaseAt), "relay-status.json")
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		Updated: now,
		Groups: []relayctl.GroupStatus{{
			ID: "18881", Listen: "127.0.0.1:18881", Enabled: true,
			Members: []string{"colab-a"}, Updated: now,
			BackendStates: []relayctl.BackendStatus{{
				Name: "colab-a", Addr: "127.0.0.1:19010", Listen: false,
				Error:    "listen tcp 127.0.0.1:19010: bind: address already in use",
				FailedAt: now,
				Reject:   "验签失败: bad signature", RejectAt: now,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	fx.cfg.RelayStatusPath = status
	c := New(loadRouter(t, ""), fx.cfg)
	b := cardsByName(c.Refresh(context.Background()))["colab-a"]
	if b.State != "bind_failed" {
		t.Fatalf("State = %q，期望 bind_failed（%+v）", b.State, b)
	}
	if !strings.Contains(b.StateText, "端口被占用，relay 无法监听") {
		t.Fatalf("绑定失败文案不对：%q", b.StateText)
	}
	if !strings.Contains(b.StateText, "19010") {
		t.Fatalf("文案应带端口：%q", b.StateText)
	}
	if b.RelayReject == "" || !strings.Contains(b.StateText, "REGISTER 被拒") {
		t.Fatalf("REGISTER 被拒原因应透出：%+v", b)
	}
}
