package relay

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeLeaseDoc 把一段 colab-lease.json 写进临时文件，返回路径。
func writeLeaseDoc(t *testing.T, doc string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "colab-lease.json")
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// leaseFixture 起一个只用于注册握手的 relay（不需要后端监听），返回 Server、
// 注册 URL 和日志缓冲。backend 会被放进允许注册的后端名。
func leaseFixture(t *testing.T, cfg Config, backend string) (*Server, string, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	cfg.Token = testToken
	if cfg.Backends == nil {
		cfg.Backends = []string{backend}
	}
	cfg.Logf = lb.logf
	if cfg.Tunnel.PingInterval == 0 {
		cfg.Tunnel.PingInterval = 50 * time.Millisecond
	}
	if cfg.Tunnel.PongTimeout == 0 {
		cfg.Tunnel.PongTimeout = 2 * time.Second
	}
	rs := New(cfg)
	reg := httptest.NewServer(rs.Handler())
	t.Cleanup(func() { rs.Close(); reg.Close() })
	return rs, "ws" + strings.TrimPrefix(reg.URL, "http") + RegisterPath, lb
}

func dialLease(t *testing.T, regURL, lease string) error {
	t.Helper()
	m, err := DialWithLease(context.Background(), regURL, "colab-a", testToken, lease,
		fastPingOptions())
	if err == nil {
		m.Close()
	}
	return err
}

// 合法租约注册通过。
func TestRegisterLeaseAcceptsActiveLease(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active"}]}`)
	_, regURL, _ := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")
	if err := dialLease(t, regURL, "L1"); err != nil {
		t.Fatalf("合法租约应注册通过：%v", err)
	}
}

// leaseActive 状态矩阵：starting 是控制器签发、未过期的可注册活跃态；
// 归一化沿用 TrimSpace+ToLower；draining/lost/stopped 与过期仍不活跃。
func TestLeaseActiveStatusMatrix(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	for _, tc := range []struct {
		status  string
		expires int64
		want    bool
	}{
		{"", future, true},
		{"active", future, true},
		{"running", future, true},
		{"starting", future, true},
		{"  STARTING ", future, true},
		{"starting", 1, false},
		{"draining", future, false},
		{"lost", future, false},
		{"stopped", future, false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			l := leaseFileEntry{ID: "L1", Status: tc.status, ExpiresAt: tc.expires}
			if got := l.leaseActive(time.Now().Unix()); got != tc.want {
				t.Fatalf("status=%q expires=%d: leaseActive()=%v, want %v", tc.status, tc.expires, got, tc.want)
			}
		})
	}
}

// 无租约标识：拒绝并记日志。
func TestRegisterLeaseRejectsMissingLease(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active"}]}`)
	_, regURL, lb := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")
	if err := dialLease(t, regURL, ""); err == nil {
		t.Fatal("缺少 lease 标识应被拒绝")
	}
	if lb.find("缺少 lease 标识") == "" {
		t.Fatalf("应在日志记录拒绝原因，实际日志：\n%s", lb.dump())
	}
}

// 标识不符：拒绝并记日志。
func TestRegisterLeaseRejectsMismatch(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active"}]}`)
	_, regURL, lb := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")
	if err := dialLease(t, regURL, "WRONG"); err == nil {
		t.Fatal("lease 标识不符应被拒绝")
	}
	if lb.find("lease 标识与活跃租约不符") == "" {
		t.Fatalf("应在日志记录不符原因，实际日志：\n%s", lb.dump())
	}
}

// 无活跃租约（文件里没有该后端的条目）：拒绝并记日志。
func TestRegisterLeaseRejectsNoActiveLease(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"other","id":"L9","status":"active"}]}`)
	_, regURL, lb := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")
	if err := dialLease(t, regURL, "L1"); err == nil {
		t.Fatal("无活跃租约应被拒绝")
	}
	if lb.find("无活跃租约") == "" {
		t.Fatalf("应在日志记录无活跃租约，实际日志：\n%s", lb.dump())
	}
}

// 已过期租约不算活跃。
func TestRegisterLeaseRejectsExpired(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active","expires_at":1}]}`)
	_, regURL, lb := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")
	if err := dialLease(t, regURL, "L1"); err == nil {
		t.Fatal("过期租约不应算活跃")
	}
	if lb.find("lease 标识与活跃租约不符") == "" {
		t.Fatalf("过期租约应判不符，实际日志：\n%s", lb.dump())
	}
}

// 过渡期（LeaseGrace）：缺省 lease 放行但告警；而 lease 不符仍拒绝。
func TestRegisterLeaseGrace(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active"}]}`)
	_, regURL, lb := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath, LeaseGrace: true,
	}, "colab-a")
	if err := dialLease(t, regURL, ""); err != nil {
		t.Fatalf("过渡期缺省 lease 应放行：%v", err)
	}
	if lb.find("lease grace") == "" {
		t.Fatalf("过渡期放行应打告警，实际日志：\n%s", lb.dump())
	}
	if err := dialLease(t, regURL, "WRONG"); err == nil {
		t.Fatal("过渡期 lease 不符仍应拒绝")
	}
}

// 组 B 同时挂 kaggle 与 modelscope：两者租约文件不同，注册按各自文件校验。
func TestRegisterLeaseAcceptsAcrossMultipleFiles(t *testing.T) {
	kg := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"kaggle-a","id":"K1","status":"active"}]}`)
	ms := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"modelscope-a","id":"M1","status":"active"}]}`)
	_, regURL, _ := leaseFixture(t, Config{
		GroupKind: "kaggle", RequireLease: true,
		LeaseFile: kg, LeaseFiles: []string{kg, ms},
		Backends: []string{"kaggle-a", "modelscope-a"},
	}, "kaggle-a")
	for _, tc := range []struct{ name, lease string }{
		{"kaggle-a", "K1"},
		{"modelscope-a", "M1"},
	} {
		m, err := DialWithLease(context.Background(), regURL, tc.name, testToken, tc.lease,
			fastPingOptions())
		if err != nil {
			t.Fatalf("%s 的租约应在其所属文件里匹配通过：%v", tc.name, err)
		}
		m.Close()
	}
}

// agent 组：不校验 lease（只 token），注册成功打告警日志。
func TestRegisterAgentGroupWarns(t *testing.T) {
	_, regURL, lb := leaseFixture(t, Config{GroupKind: "agent"}, "agent")
	m, err := DialWithLease(context.Background(), regURL, "agent", testToken, "",
		fastPingOptions())
	if err != nil {
		t.Fatalf("agent 组只验 token，应注册通过：%v", err)
	}
	// 告警在 ack 之后写，客户端读完 ack 即返回，故轮询等日志落盘。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && lb.find("WARN REGISTER agent 组注册成功") == "" {
		time.Sleep(5 * time.Millisecond)
	}
	m.Close()
	if lb.find("WARN REGISTER agent 组注册成功") == "" {
		t.Fatalf("agent 组注册成功应打告警，实际日志：\n%s", lb.dump())
	}
}
