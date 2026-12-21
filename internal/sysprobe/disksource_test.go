package sysprobe

import "testing"

// Kaggle 的磁盘数字是宿主机 8TB 幻象：标 UNKNOWN 后必须放行，不能把未知
// 当成 0 余量去做硬过滤。
func TestDiskGateUnknownIsNotHardFilter(t *testing.T) {
	if ok, why := DiskGate(0, 0, DiskSourceUnknown, 32); !ok || why != "unknown" {
		t.Fatalf("UNKNOWN 应放行，得到 ok=%v why=%q", ok, why)
	}
	if ok, _ := DiskGate(1000, 1, DiskSourceStatfs, 32); ok {
		t.Fatal("真实读数 1MB < 32MB 应拒绝")
	}
	if ok, _ := DiskGate(1000, 100, DiskSourceStatfs, 32); !ok {
		t.Fatal("真实读数 100MB 应放行")
	}
	if ok, _ := DiskGate(0, 0, "", 32); !ok {
		t.Fatal("没有磁盘画像时放行（旧行为）")
	}
}
