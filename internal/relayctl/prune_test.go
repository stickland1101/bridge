package relayctl

// DASH-IDENTITY-A 验收：relay-control.json 的对账清理。
// 事故形状：12-09 为 prized 建的 18883 group 控制项留到 12-14，
// relay-status 里早已没有该 group。

import (
	"testing"
	"time"
)

func TestPruneStaleGroups(t *testing.T) {
	now := time.Now()
	path := t.TempDir() + "/relay-control.json"
	ctl := NewControl()
	ctl.Set("18880", true, "live group", now.Add(-48*time.Hour))
	ctl.Set("18883", false, "prized executor installed 2026-12-09", now.Add(-5*24*time.Hour))
	// 刚写完、relay 还没回报：不能删（否则面板刚关掉的组会被悄悄打开）。
	ctl.Set("18886", false, "just created", now.Add(-time.Minute))
	// 手写/旧版本没有 updated：不猜，留给人工。
	ctl.Set("18887", false, "legacy no timestamp", now)
	if err := writeJSONAtomic(path, ctl); err != nil {
		t.Fatal(err)
	}
	raw, err := LoadControl(path)
	if err != nil {
		t.Fatal(err)
	}
	g := raw.Groups["18887"]
	g.Updated = 0
	raw.Groups["18887"] = g
	if err := writeJSONAtomic(path, raw); err != nil {
		t.Fatal(err)
	}

	live := func(id string) bool { return id == "18880" }
	pruned, err := PruneStale(path, live, 10*time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pruned) != 1 || pruned[0].ID != "18883" {
		t.Fatalf("只应删除 18883（域已消失且超龄），得到 %+v", pruned)
	}
	after, err := LoadControl(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"18880", "18886", "18887"} {
		if _, ok := after.Groups[id]; !ok {
			t.Fatalf("%s 不应被删除：%+v", id, after.Groups)
		}
	}
	if _, ok := after.Groups["18883"]; ok {
		t.Fatal("18883 残留控制项未被删除")
	}
}

func TestPruneStaleKeepsEverythingWhenRelayUnreported(t *testing.T) {
	now := time.Now()
	path := t.TempDir() + "/relay-control.json"
	ctl := NewControl()
	ctl.Set("18883", false, "old", now.Add(-5*24*time.Hour))
	if err := writeJSONAtomic(path, ctl); err != nil {
		t.Fatal(err)
	}
	// live=nil：调用方拿不到 relay-status，只按年龄清（10m 超龄但 group
	// 存在性未知时不允许删，否则会误删有效控制项）。
	pruned, err := PruneStale(path, nil, 10*time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pruned) != 0 {
		t.Fatalf("没有 relay 视界时不应按 group 存在性删除：%+v", pruned)
	}
}
