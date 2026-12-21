package server

import (
	"testing"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

// Kaggle 的磁盘是宿主机 8TB 幻象：必须标 UNKNOWN、数字清零、保留路径，
// 且硬门放行。其它运行时保持 statfs 实测。
func TestKaggleDiskMarkedUnknown(t *testing.T) {
	si := SysInfo{
		OK: true, DiskPath: "/work", DiskTotal: 8_000_000, DiskUsed: 1_000_000, DiskUsedP: 12.5,
		HomePath: "/kaggle/working", HomeTotal: 1_000_000, HomeUsed: 500_000, HomeFree: 500_000, HomeUsedP: 50,
	}
	applyDiskTruth(&si, "kaggle")
	if si.DiskSource != sysprobe.DiskSourceUnknown {
		t.Fatalf("disk source=%q，应为 unknown", si.DiskSource)
	}
	if si.DiskTotal != 0 || si.DiskUsed != 0 || si.HomeTotal != 0 || si.HomeFree != 0 {
		t.Fatalf("UNKNOWN 时数字必须清零: %+v", si)
	}
	if si.DiskPath != "/work" || si.HomePath != "/kaggle/working" {
		t.Fatalf("路径应保留用于排障: %+v", si)
	}
	if allow, why := sysprobe.DiskGate(si.HomeTotal, si.HomeFree, si.DiskSource, 32); !allow || why != "unknown" {
		t.Fatalf("UNKNOWN 不得进硬过滤: allow=%v why=%q", allow, why)
	}
}

func TestStatfsDiskKeepsMeasuredSource(t *testing.T) {
	si := SysInfo{OK: true, DiskTotal: 1000, HomeTotal: 1000, HomeFree: 500}
	applyDiskTruth(&si, "colab")
	if si.DiskSource != sysprobe.DiskSourceStatfs {
		t.Fatalf("disk source=%q，应为 statfs", si.DiskSource)
	}
	if si.HomeTotal != 1000 || si.HomeFree != 500 {
		t.Fatalf("实测数字不应被改动: %+v", si)
	}
}
