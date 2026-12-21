package relay

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// RELAY-LEASE-REGISTER-REJECT 验收：
// 旧 lease 标识的注册重试必须按 backend+旧标识 60s 抑制，窗口内只留首条，
// 且拒绝日志带期望/实际摘要；不同租约的合法注册不能被影响。
func TestRegisterLeaseRejectRetrySuppressedWithExpectedActualSummary(t *testing.T) {
	if got := leaseRejectLogWindow(); got != 60*time.Second {
		t.Fatalf("lease reject 默认抑制窗口 = %v，期望 60s", got)
	}
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active"}]}`)
	rs, regURL, lb := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")

	for i := 0; i < 20; i++ {
		if err := dialLease(t, regURL, "OLD-LEASE"); err == nil {
			t.Fatal("旧 lease 标识必须被拒绝")
		}
	}

	if n := lb.count("REGISTER lease reject"); n != 1 {
		t.Fatalf("同一 backend+旧 lease 窗口内应只记 1 条拒绝日志，实际 %d\n%s", n, lb.dump())
	}
	if n := lb.count("registration rejected: lease check failed"); n != 1 {
		t.Fatalf("同一 backend+旧 lease 窗口内生命周期拒绝日志也应只记 1 条，实际 %d\n%s", n, lb.dump())
	}
	line := lb.find("REGISTER lease reject")
	if !strings.Contains(line, "expected=") || !strings.Contains(line, "actual=") {
		t.Fatalf("拒绝日志应带期望/实际摘要，实际：%s", line)
	}
	if !strings.Contains(line, "L1") || !strings.Contains(line, "OLD-LEASE") {
		t.Fatalf("拒绝日志摘要应同时包含期望 L1 与实际 OLD-LEASE，实际：%s", line)
	}

	// 推进到 60s 窗口之后：下一次放行必须带出此前被抑制的次数。
	v, ok := rs.leaseRejectLog.Load("colab-a\x00OLD-LEASE")
	if !ok {
		t.Fatal("leaseRejectLog 未记录 backend+旧 lease 的限频状态")
	}
	v.(*rateLog).last.Store(time.Now().Unix() - 61)
	if err := dialLease(t, regURL, "OLD-LEASE"); err == nil {
		t.Fatal("窗口后旧 lease 仍应被拒绝")
	}
	if n := lb.count("REGISTER lease reject"); n != 2 {
		t.Fatalf("窗口过期后应再记 1 条拒绝日志，实际 %d\n%s", n, lb.dump())
	}
	if got := lb.find("此前 19 次未记录"); got == "" || !strings.Contains(got, "OLD-LEASE") {
		t.Fatalf("窗口后日志应带出 19 次抑制计数，实际：\n%s", lb.dump())
	}

	// 另一个旧标识使用独立抑制键，仍有自己的首条拒绝日志。
	if err := dialLease(t, regURL, "OLD-LEASE-2"); err == nil {
		t.Fatal("另一旧 lease 标识也必须被拒绝")
	}
	if n := lb.count("REGISTER lease reject"); n != 3 {
		t.Fatalf("不同旧 lease 标识应独立计数并立即记首条，实际 %d\n%s", n, lb.dump())
	}

	// 新租约注册不受抑制逻辑影响。
	if err := dialLease(t, regURL, "L1"); err != nil {
		t.Fatalf("合法新租约应仍可注册：%v", err)
	}
}

func waitAgentCount(t *testing.T, rs *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if got := len(rs.Agents()); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 agents=%d 超时：%v", want, rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// 轮换后：新 lease 注册必须能接管（不同 runID / 同 runID 都不能被旧注册的
// 身份校验或 noop 挡住），旧 lease 的注册立即失效并断开。
func TestLeaseRotationInvalidatesOldRegistrationAndAcceptsNewLease(t *testing.T) {
	cases := []struct {
		name     string
		oldRunID string
		newRunID string
	}{
		{"different runID", "run-old", "run-new"},
		{"same runID", "run-same", "run-same"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
				`{"backend":"colab-a","id":"L1","status":"active"}]}`)
			rs, regURL, _ := leaseFixture(t, Config{
				GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
			}, "colab-a")
			old, err := DialWithIdentity(context.Background(), regURL, "colab-a", testToken, "L1",
				Identity{RunID: tc.oldRunID}, fastPingOptions())
			if err != nil {
				t.Fatalf("旧租约初始注册应成功：%v", err)
			}
			defer old.Close()
			waitAgentCount(t, rs, 1)

			if err := os.WriteFile(leasePath, []byte(`{"version":1,"leases":[`+
				`{"backend":"colab-a","id":"L2","status":"active"}]}`), 0o600); err != nil {
				t.Fatal(err)
			}

			// 旧 lease 重试被拒绝，且旧注册随之失效。
			if err := dialLease(t, regURL, "L1"); err == nil {
				t.Fatal("轮换后旧 lease 重试应被拒绝")
			}
			select {
			case <-old.Done():
			case <-time.After(2 * time.Second):
				t.Fatalf("轮换后旧注册未失效断开：%v", rs.Agents())
			}
			waitAgentCount(t, rs, 0)

			// 新 lease 注册必须成功，不受旧注册 runID 身份/noop 影响。
			fresh, err := DialWithIdentity(context.Background(), regURL, "colab-a", testToken, "L2",
				Identity{RunID: tc.newRunID}, fastPingOptions())
			if err != nil {
				t.Fatalf("轮换后新租约注册应成功：%v", err)
			}
			defer fresh.Close()
			waitAgentCount(t, rs, 1)
			select {
			case <-fresh.Done():
				t.Fatalf("新租约隧道不应立即断开")
			default:
			}
		})
	}
}
