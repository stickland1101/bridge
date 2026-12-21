package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// REGISTER 拒绝的生产形态：同一原因按重试频率反复出现时，文本日志必须限频，
// 但拒绝次数不能被限频吞掉；/v1/stats 要能直接读出 total/suppressed/by_reason。
func statsDoc(t *testing.T, baseURL string) map[string]any {
	t.Helper()
	resp, err := http.Get(baseURL + "/v1/stats")
	if err != nil {
		t.Fatalf("GET /v1/stats: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/stats status=%d", resp.StatusCode)
	}
	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatalf("解析 /v1/stats: %v", err)
	}
	return doc
}

func statsU64(t *testing.T, doc map[string]any, path ...string) uint64 {
	t.Helper()
	var cur any = doc
	for i, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("stats 路径 %v 在 %q 处不是对象：%#v", path, strings.Join(path[:i], "."), cur)
		}
		cur, ok = m[key]
		if !ok {
			t.Fatalf("stats 缺少路径 %v（在 %q）：%#v", path, strings.Join(path[:i+1], "."), m)
		}
	}
	f, ok := cur.(float64)
	if !ok {
		t.Fatalf("stats 路径 %v 不是数字：%#v", path, cur)
	}
	return uint64(f)
}

func statsReasons(t *testing.T, doc map[string]any, path ...string) map[string]any {
	t.Helper()
	var cur any = doc
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("stats 路径 %v 不是对象：%#v", path, cur)
		}
		cur = m[key]
	}
	m, ok := cur.(map[string]any)
	if !ok {
		t.Fatalf("stats 路径 %v 的 by_reason 不是对象：%#v", path, cur)
	}
	return m
}

// 同一 backend+旧 lease 的 20 次重试：只留 1 条文本日志，但 20 次拒绝全部计数。
func TestLeaseRejectRetriesAreSuppressedAndCounted(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active"}]}`)
	_, regURL, lb := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")

	for i := 0; i < 20; i++ {
		if err := dialLease(t, regURL, "OLD-LEASE"); err == nil {
			t.Fatal("旧 lease 标识必须被拒绝")
		}
	}
	if n := lb.count("REGISTER lease reject"); n != 1 {
		t.Fatalf("同一原因窗口内应只记 1 条，实际 %d\n%s", n, lb.dump())
	}

	base := "http://" + strings.TrimSuffix(strings.TrimPrefix(regURL, "ws://"), RegisterPath)
	doc := statsDoc(t, base)
	if got := statsU64(t, doc, "register_rejects", "lease", "total"); got != 20 {
		t.Fatalf("lease.total=%d want 20（限频不能吞计数）", got)
	}
	if got := statsU64(t, doc, "register_rejects", "lease", "logged"); got != 1 {
		t.Fatalf("lease.logged=%d want 1", got)
	}
	if got := statsU64(t, doc, "register_rejects", "lease", "log_suppressed"); got != 19 {
		t.Fatalf("lease.log_suppressed=%d want 19", got)
	}
	if got := statsU64(t, doc, "register_rejects", "lease", "last_at"); got == 0 {
		t.Fatal("lease.last_at 不应为 0")
	}
	reasons := statsReasons(t, doc, "register_rejects", "lease", "by_reason")
	if n, _ := reasons["lease 标识与活跃租约不符"].(float64); uint64(n) != 20 {
		t.Fatalf("by_reason=%v want 20 次租约标识不符", reasons)
	}

	// 正常租约注册不受限频/计数影响。
	if err := dialLease(t, regURL, "L1"); err != nil {
		t.Fatalf("合法租约应仍可注册：%v", err)
	}
}

// 不同 runID 抢健康同名隧道：20 次重试必须仍全部拒绝，但只留 1 条文本日志；
// 原隧道与 fence 不动。这是“真拒绝”，不是误拒。
func TestIdentityRejectRetriesAreSuppressedAndCounted(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	_ = f.executorIdentity(Identity{RunID: "run-A", IDKey: "key-a"})
	gen1, tok1, _ := f.rs.Fence("agent")

	for i := 0; i < 20; i++ {
		_, err := DialWithIdentity(context.Background(), f.regURL, "agent", testToken, "",
			Identity{RunID: "run-B", IDKey: fmt.Sprintf("key-b-%d", i)}, tunnel.Options{})
		if err == nil {
			t.Fatalf("第 %d 次：不同实例同名应被拒绝", i+1)
		}
	}
	if n := f.logs.count("REGISTER-ID-REJECT"); n != 1 {
		t.Fatalf("同一身份不符原因应只记 1 条，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.logs.count("registration rejected: instance identity mismatch"); n != 1 {
		t.Fatalf("生命周期拒绝日志也应只记 1 条，实际 %d\n%s", n, f.logs.dump())
	}

	doc := statsDoc(t, f.httpURL)
	if got := statsU64(t, doc, "register_rejects", "identity", "total"); got != 20 {
		t.Fatalf("identity.total=%d want 20", got)
	}
	if got := statsU64(t, doc, "register_rejects", "identity", "logged"); got != 1 {
		t.Fatalf("identity.logged=%d want 1", got)
	}
	if got := statsU64(t, doc, "register_rejects", "identity", "log_suppressed"); got != 19 {
		t.Fatalf("identity.log_suppressed=%d want 19", got)
	}

	if g, tk, _ := f.rs.Fence("agent"); g != gen1 || tk != tok1 {
		t.Fatalf("拒绝重试不应改 fence：(%d,%s) want (%d,%s)", g, tk, gen1, tok1)
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("被拒后原隧道仍应服务：%d %q", code, body)
	}
}

// lease 标识是 opaque 字符串，首尾空白不携带身份语义（环境变量/JSON 文件都可能
// 带换行或缩进残留）。同一 ID 加空白必须按误拒处理；真正的不同 ID 仍然拒绝。
func TestLeaseIDWhitespaceIsNotAnIdentityMismatch(t *testing.T) {
	leasePath := writeLeaseDoc(t, `{"version":1,"leases":[`+
		`{"backend":"colab-a","id":"L1","status":"active"}]}`)
	_, regURL, _ := leaseFixture(t, Config{
		GroupKind: "colab", RequireLease: true, LeaseFile: leasePath,
	}, "colab-a")

	for _, presented := range []string{" L1", "L1 ", "\tL1\n", "  L1  "} {
		if err := dialLease(t, regURL, presented); err != nil {
			t.Fatalf("lease 首尾空白不应导致身份不符（presented=%q）：%v", presented, err)
		}
	}
	if err := dialLease(t, regURL, "L2"); err == nil {
		t.Fatal("真正不同的 lease ID 仍必须拒绝")
	}
}
