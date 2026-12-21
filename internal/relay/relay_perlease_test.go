package relay

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// perLeaseDoc 两槽位 Kaggle 租约文件：槽位名即注册名，ID 各绑其槽。
func perLeaseDoc() string {
	future := time.Now().Add(time.Hour).Unix()
	return fmt.Sprintf(`{"version":1,"leases":[`+
		`{"backend":"kaggle-balsercamps","id":"K1","status":"active","expires_at":%d},`+
		`{"backend":"kaggle-balsercamps-2","id":"K2","status":"active","expires_at":%d}]}`,
		future, future)
}

func perLeaseFixture(t *testing.T, backends []string, byName map[string][]string, leasePath string) (*Server, string, *logBuf) {
	t.Helper()
	return leaseFixture(t, Config{
		GroupKind: "kaggle", RequireLease: true,
		LeaseFilesByName: byName, LeaseFiles: []string{leasePath},
		Backends: backends,
	}, backends[0])
}

func dialPerLease(t *testing.T, regURL, name, lease string) error {
	t.Helper()
	m, err := DialWithLease(context.Background(), regURL, name, testToken, lease,
		fastPingOptions())
	if err == nil {
		m.Close()
	}
	return err
}

// waitAgentNames 轮询等 Agents 出现期望集合（注册 ack 后服务端异步落账）。
func waitAgentNames(t *testing.T, rs *Server, want ...string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := map[string]bool{}
		for _, a := range rs.Agents() {
			got[a.Name] = true
		}
		ok := len(got) == len(want)
		for _, w := range want {
			ok = ok && got[w]
		}
		if ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("Agents 未收敛到 %v，实际 %+v", want, rs.Agents())
}

// 两台不同槽位租约以各自唯一名并发注册：互不替换，无 REGISTER-REPLACED。
func TestPerLeaseSlotNamesCoexistNoReplace(t *testing.T) {
	leasePath := writeLeaseDoc(t, perLeaseDoc())
	rs, regURL, lb := perLeaseFixture(t,
		[]string{"kaggle-balsercamps", "kaggle-balsercamps-2"},
		map[string][]string{
			"kaggle-balsercamps":   {leasePath},
			"kaggle-balsercamps-2": {leasePath},
		}, leasePath)

	m1, err := DialWithLease(context.Background(), regURL, "kaggle-balsercamps", testToken, "K1",
		fastPingOptions())
	if err != nil {
		t.Fatalf("槽位 1 注册应通过: %v", err)
	}
	defer m1.Close()
	m2, err := DialWithLease(context.Background(), regURL, "kaggle-balsercamps-2", testToken, "K2",
		fastPingOptions())
	if err != nil {
		t.Fatalf("槽位 2 注册应通过: %v", err)
	}
	defer m2.Close()

	waitAgentNames(t, rs, "kaggle-balsercamps", "kaggle-balsercamps-2")
	if lb.find("REGISTER-REPLACED") != "" {
		t.Fatalf("异名注册不应顶替，日志却有 REGISTER-REPLACED:\n%s", lb.dump())
	}

	// 对照：同名同租约重注册仍是合法顶替（重启同名路径），行为不被误伤。
	m1b, err := DialWithLease(context.Background(), regURL, "kaggle-balsercamps", testToken, "K1",
		fastPingOptions())
	if err != nil {
		t.Fatalf("同名重注册应通过: %v", err)
	}
	defer m1b.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && lb.find("REGISTER-REPLACED name=kaggle-balsercamps") == "" {
		time.Sleep(5 * time.Millisecond)
	}
	if lb.find("REGISTER-REPLACED name=kaggle-balsercamps") == "" {
		t.Fatalf("同名重注册对照组应出现 REGISTER-REPLACED，日志:\n%s", lb.dump())
	}
	waitAgentNames(t, rs, "kaggle-balsercamps", "kaggle-balsercamps-2")
}

// 逐租约绑定：槽位名与 lease ID 跨槽组合必须拒绝，正确配对放行。
func TestPerLeaseBindingRejectsCrossSlot(t *testing.T) {
	leasePath := writeLeaseDoc(t, perLeaseDoc())
	rs, regURL, _ := perLeaseFixture(t,
		[]string{"kaggle-balsercamps", "kaggle-balsercamps-2"},
		map[string][]string{
			"kaggle-balsercamps":   {leasePath},
			"kaggle-balsercamps-2": {leasePath},
		}, leasePath)

	for _, tc := range []struct{ name, lease string }{
		{"kaggle-balsercamps-2", "K1"}, // K1 属槽位 1
		{"kaggle-balsercamps", "K2"},   // K2 属槽位 2
	} {
		if err := dialPerLease(t, regURL, tc.name, tc.lease); err == nil {
			t.Fatalf("%s + %s 跨槽组合应拒绝，实际放行", tc.name, tc.lease)
		}
		r, ok := rs.LastReject()
		if !ok || r.Name != tc.name || r.Reason != "lease 标识与活跃租约不符" {
			t.Fatalf("跨槽拒绝原因应为绑定不符，实际 %+v ok=%v", r, ok)
		}
	}
	// 正确配对仍放行（逐租约）。
	if err := dialPerLease(t, regURL, "kaggle-balsercamps", "K1"); err != nil {
		t.Fatalf("槽位 1 正确配对应放行: %v", err)
	}
	if err := dialPerLease(t, regURL, "kaggle-balsercamps-2", "K2"); err != nil {
		t.Fatalf("槽位 2 正确配对应放行: %v", err)
	}
	// 重启同名：关掉再以同名同 ID 注册仍通过。
	if err := dialPerLease(t, regURL, "kaggle-balsercamps", "K1"); err != nil {
		t.Fatalf("同名同 ID 重启重注册应通过: %v", err)
	}
}

// 动态每租约名：策略只枚举槽位 1 时，槽位 2 名凭活跃租约条目放行注册；
// 无条目的名字仍被白名单拒绝。
func TestDynamicLeaseBackedSlotNameAccepted(t *testing.T) {
	leasePath := writeLeaseDoc(t, perLeaseDoc())
	rs, regURL, _ := perLeaseFixture(t,
		[]string{"kaggle-balsercamps"},
		map[string][]string{"kaggle-balsercamps": {leasePath}}, leasePath)

	if !rs.allowedName("kaggle-balsercamps-2") {
		t.Fatal("有活跃租约条目的槽位名应动态放行")
	}
	if rs.allowedName("kaggle-balsercamps-9") {
		t.Fatal("无租约条目的槽位名不应放行")
	}
	if err := dialPerLease(t, regURL, "kaggle-balsercamps-2", "K2"); err != nil {
		t.Fatalf("动态槽位名正确绑定应注册通过: %v", err)
	}
	if err := dialPerLease(t, regURL, "kaggle-balsercamps-2", "K1"); err == nil {
		t.Fatal("动态槽位名跨槽 ID 应拒绝")
	}
	if err := dialPerLease(t, regURL, "kaggle-balsercamps-9", "K9"); err == nil {
		t.Fatal("无租约条目的名字应被白名单拒绝")
	}
}

// 遗留共享名兼容保留：kaggle / kaggle-probe 仍可绑任意槽位活跃租约（4:1），
// 待旧 kernel 退役后由部署车道摘策略时同步收紧（见报告迁移语义）。
func TestLegacySharedNamesStillAccepted(t *testing.T) {
	leasePath := writeLeaseDoc(t, perLeaseDoc())
	_, regURL, _ := perLeaseFixture(t,
		[]string{"kaggle", "kaggle-probe"},
		map[string][]string{
			"kaggle":       {leasePath},
			"kaggle-probe": {leasePath},
		}, leasePath)
	if err := dialPerLease(t, regURL, "kaggle-probe", "K1"); err != nil {
		t.Fatalf("kaggle-probe 遗留兼容应放行 K1: %v", err)
	}
	if err := dialPerLease(t, regURL, "kaggle", "K2"); err != nil {
		t.Fatalf("kaggle 遗留兼容应放行 K2: %v", err)
	}
	if err := dialPerLease(t, regURL, "kaggle-probe", "WRONG"); err == nil {
		t.Fatal("遗留共享名下 ID 不符仍应拒绝")
	}
}
