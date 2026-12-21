package execstate

// DASH-IDENTITY-A 验收：executor-dead.json 的对账清理。
// 事故形状：prized / kaggle / modelscope-cn-stickland 早已不在任何来源里，
// 死亡标记却从 12-10 一直留到 12-14，面板/运维把它当成当前事实。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneStaleDropsUnknownAndOverAge(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	path := filepath.Join(dir, DeadName)
	f := &deadFile{Version: 1, Executors: map[string]Mark{
		// 仍在来源里、刚死：保留（给准入用）。
		"live": {DeadAtUnix: now.Add(-time.Minute).Unix(), Reason: "exit"},
		// 已不在任何来源：删。
		"prized": {DeadAtUnix: now.Add(-2 * 24 * time.Hour).Unix(), Reason: "exit"},
		// 名字还在，但标记远超有效期：消费者早已忽略，删。
		"old": {DeadAtUnix: now.Add(-2 * time.Hour).Unix(), Reason: "exit"},
	}}
	if err := writeDeadFile(path, f); err != nil {
		t.Fatal(err)
	}

	keep := func(name string) bool { return name == "live" || name == "old" }
	pruned, err := PruneStale(path, keep, StaleAfter, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pruned) != 2 || pruned[0].Name != "old" || pruned[1].Name != "prized" {
		t.Fatalf("应删除 old（超龄）与 prized（来源外）：%+v", pruned)
	}
	after, err := loadDeadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Executors) != 1 {
		t.Fatalf("应只剩 live：%+v", after.Executors)
	}
	if _, ok := after.Executors["live"]; !ok {
		t.Fatal("有效标记被误删")
	}
}

// relay 拿不到可信来源时只按年龄清理，不按名字删除——否则 relay-status
// 一次没写回来就会把合法的死亡标记全清掉。
func TestPruneStaleWithoutKeepOnlyUsesAge(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), DeadName)
	f := &deadFile{Version: 1, Executors: map[string]Mark{
		"colab-a": {DeadAtUnix: now.Add(-time.Minute).Unix()},
		"old":     {DeadAtUnix: now.Add(-24 * time.Hour).Unix()},
	}}
	if err := writeDeadFile(path, f); err != nil {
		t.Fatal(err)
	}
	pruned, err := PruneStale(path, nil, StaleAfter, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pruned) != 1 || pruned[0].Name != "old" {
		t.Fatalf("keep=nil 时只应删超龄标记：%+v", pruned)
	}
}

func TestPruneStaleNoopDoesNotTouchFile(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), DeadName)
	f := &deadFile{Version: 1, Executors: map[string]Mark{
		"live": {DeadAtUnix: now.Add(-time.Minute).Unix()},
	}}
	if err := writeDeadFile(path, f); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	pruned, err := PruneStale(path, func(name string) bool { return true }, StaleAfter, now)
	if err != nil || len(pruned) != 0 {
		t.Fatalf("无残留时不应删除：%+v %v", pruned, err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() {
		t.Fatalf("无残留时不应改写文件：%d → %d", before.Size(), after.Size())
	}
}
