package sched

// id 绑定预留 + health 基线的单元回归：
//   - 按 id 精确释放（幂等），不误放别人的预留；
//   - health 已反映的会话不重复扣减，没反映时照常占位；
//   - 旧格式文件（无 id/base）可读、按 TTL 过期、不崩。

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestInflightForIDReleaseAndNoDoubleDeduction(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	if err := m.Colab.ReserveInflightFor("colab-a", "d-a", InflightTTL, now, 300, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.Colab.ReserveInflightFor("colab-a", "d-b", InflightTTL, now, 400, 0); err != nil {
		t.Fatal(err)
	}
	// health 没反映：两条都占位（不超派）。
	if got := m.Colab.InflightCountsAt("colab-a", now, 0); got != 2 {
		t.Fatalf("health 未反映时应占位 2，实际 %d", got)
	}
	// health 反映了 1 条：只折算被反映的那条（不双扣）。
	if got := m.Colab.InflightCountsAt("colab-a", now, 1); got != 1 {
		t.Fatalf("health 反映 1 条后应占位 1，实际 %d", got)
	}
	// health 反映得比预留还多：封顶到 0，不出现负数。
	if got := m.Colab.InflightCountsAt("colab-a", now, 9); got != 0 {
		t.Fatalf("health 饱和时应占位 0，实际 %d", got)
	}
	// 旧 MB 计数口径不受影响。
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 2 {
		t.Fatalf("InflightCounts 应为 2，实际 %d", got)
	}
	// 按 id 释放 d-a：d-b 仍在。
	ok, err := m.Colab.ReleaseInflightFor("colab-a", "d-a", now)
	if err != nil || !ok {
		t.Fatalf("释放 d-a：ok=%v err=%v", ok, err)
	}
	ids := m.Colab.InflightIDs(now)["colab-a"]
	if len(ids) != 1 || ids[0] != "d-b" {
		t.Fatalf("剩余 id 应为 [d-b]，实际 %v", ids)
	}
	// 幂等：重复释放不报错、不再减。
	if ok, err := m.Colab.ReleaseInflightFor("colab-a", "d-a", now); ok || err != nil {
		t.Fatalf("重复释放应幂等：ok=%v err=%v", ok, err)
	}
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 1 {
		t.Fatalf("重复释放后计数应为 1，实际 %d", got)
	}
	// TTL 之后全部失效。
	later := now.Add(InflightTTL + time.Second)
	if ids := m.Colab.InflightIDs(later)["colab-a"]; len(ids) != 0 {
		t.Fatalf("TTL 后不应再有 id，实际 %v", ids)
	}
	if got := m.Colab.InflightCountsAt("colab-a", later, 0); got != 0 {
		t.Fatalf("TTL 后计数应为 0，实际 %d", got)
	}
	if ok, err := m.Colab.ReleaseInflightFor("colab-a", "d-b", later); ok || err != nil {
		t.Fatalf("TTL 后释放应返回 false,nil：ok=%v err=%v", ok, err)
	}
}

// 预留时 health 已经有 1 条活跃：基线=1，health 仍是 1 时不折算。
func TestInflightForBaseSessions(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	if err := m.Colab.ReserveInflightFor("colab-a", "d-a", InflightTTL, now, 0, 1); err != nil {
		t.Fatal(err)
	}
	if got := m.Colab.InflightCountsAt("colab-a", now, 1); got != 1 {
		t.Fatalf("基线 1、health 1 时应仍占位 1，实际 %d", got)
	}
	if got := m.Colab.InflightCountsAt("colab-a", now, 2); got != 0 {
		t.Fatalf("health 涨到 2 后应折算为 0，实际 %d", got)
	}
}

// 旧 v2 文件（reservations 里没有 id/base_sessions）可读、保守计数、
// 可按 FIFO 释放，不崩。
func TestInflightForOldV2FileCompat(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	exp := strconv.FormatInt(now.Add(30*time.Second).Unix(), 10)
	old := `{"version":2,"reservations":{"colab-a":{"expires":[` + exp + `],"reservations":[{"expires":` + exp + `,"est_mb":300}]}}}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(m.Colab.LeasePath), "colab-inflight.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 1 {
		t.Fatalf("旧文件计数应为 1，实际 %d", got)
	}
	// 没有基线：无法判断 health 是否已反映，保守全计。
	if got := m.Colab.InflightCountsAt("colab-a", now, 5); got != 1 {
		t.Fatalf("旧条目应保守计 1，实际 %d", got)
	}
	if ids := m.Colab.InflightIDs(now)["colab-a"]; len(ids) != 0 {
		t.Fatalf("旧条目没有 id，应为空，实际 %v", ids)
	}
	ok, err := m.Colab.ReleaseInflightFor("colab-a", "", now)
	if err != nil || !ok {
		t.Fatalf("按 FIFO 释放旧条目：ok=%v err=%v", ok, err)
	}
	if got := m.Colab.InflightCounts(now)["colab-a"]; got != 0 {
		t.Fatalf("释放后计数应为 0，实际 %d", got)
	}
}

// v1 文件（只有 expires 数组）同样可读，不崩。
func TestInflightForV1FileCompat(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	now := time.Now()
	dir := filepath.Dir(m.Colab.LeasePath)
	v1 := `{"version":1,"reservations":{"colab-a":{"expires":[` +
		strconv.FormatInt(now.Add(30*time.Second).Unix(), 10) + `]}}}`
	if err := os.WriteFile(filepath.Join(dir, "colab-inflight.json"), []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.Colab.InflightCountsAt("colab-a", now, 0); got != 1 {
		t.Fatalf("v1 条目应保守计 1，实际 %d", got)
	}
	if ids := m.Colab.InflightIDs(now)["colab-a"]; len(ids) != 0 {
		t.Fatalf("v1 条目没有 id，应为空，实际 %v", ids)
	}
	ok, err := m.Colab.ReleaseInflightFor("colab-a", "", now)
	if err != nil || !ok {
		t.Fatalf("释放 v1 条目：ok=%v err=%v", ok, err)
	}
}
