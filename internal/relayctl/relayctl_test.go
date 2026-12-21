package relayctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMissingControlDefaultsEnabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-control.json")
	c, err := LoadControl(path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enabled("18881") {
		t.Fatal("缺失控制文件时所有 group 应默认启用")
	}
}

func TestUpdateControlPreservesOtherGroups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-control.json")
	now := time.Unix(1700000000, 0)
	if err := UpdateControl(path, func(c *ControlFile) error {
		c.Set("18880", false, "maintenance", now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := UpdateControl(path, func(c *ControlFile) error {
		c.Set("18881", true, "back", now.Add(time.Minute))
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	c, err := LoadControl(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled("18880") {
		t.Fatal("18880 应保持停用")
	}
	if !c.Enabled("18881") {
		t.Fatal("18881 应已启用")
	}
	if got := c.Group("18880").Reason; got != "maintenance" {
		t.Fatalf("reason 丢失：%q", got)
	}
	if !c.Enabled("19999") {
		t.Fatal("未知 group 应默认启用")
	}
}

func TestCorruptControlNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-control.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadControl(path); err == nil {
		t.Fatal("损坏文件应返回错误")
	}
	if err := UpdateControl(path, func(c *ControlFile) error { return nil }); err == nil {
		t.Fatal("损坏文件不应被悄悄覆盖")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "not json") {
		t.Fatalf("原内容应保持不变，得到 %q", raw)
	}
}

func TestStatusRoundTripAndSort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-status.json")
	st := &StatusFile{
		PID: 42,
		Groups: []GroupStatus{
			{ID: "18881", Listen: "127.0.0.1:18881", Enabled: false, Agents: 0, Members: []string{"colab"}},
			{
				ID: "18880", Listen: "127.0.0.1:18880", Enabled: true, Agents: 1, Members: []string{"agent"},
				StreamDrops: &StreamDropStats{
					Total: 3, ByClass: map[string]uint64{"remote-rst": 2, "tunnel-closed": 1},
					LogSuppressed: 7, LastAt: 1700000001,
				},
				HotReload: &HotReloadStatus{
					Syncs: 9, Added: 1, Removed: 0, LastSyncAt: 1700000002, LastChangeAt: 1700000001,
					LastAdded: []string{"windows-dev"},
				},
			},
		},
	}
	if err := WriteStatus(path, st); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o644 {
		t.Fatalf("状态文件应 0644（dash 与宿主工具须能读），得到 %o", fi.Mode().Perm())
	}
	got, err := LoadStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 2 || got.Groups[0].ID != "18880" || got.Groups[1].ID != "18881" {
		t.Fatalf("状态应按 id 排序：%+v", got.Groups)
	}
	if got.PID != 42 || !got.Groups[0].Enabled || got.Groups[1].Enabled {
		t.Fatalf("状态往返不一致：%+v", got)
	}
	drops := got.Groups[0].StreamDrops
	if drops == nil || drops.Total != 3 || drops.ByClass["remote-rst"] != 2 || drops.LogSuppressed != 7 {
		t.Fatalf("stream_drops 往返不一致：%+v", drops)
	}
	hot := got.Groups[0].HotReload
	if hot == nil || hot.Syncs != 9 || hot.Added != 1 || len(hot.LastAdded) != 1 || hot.LastAdded[0] != "windows-dev" {
		t.Fatalf("hot_reload 往返不一致：%+v", hot)
	}
}
