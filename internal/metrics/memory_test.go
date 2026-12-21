package metrics

import (
	"encoding/json"
	"testing"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

func TestMemorySnapshotMapping(t *testing.T) {
	oldCgroup, oldRSS := readCgroup, readSelfRSS
	t.Cleanup(func() {
		readCgroup, readSelfRSS = oldCgroup, oldRSS
	})
	readSelfRSS = func() int64 { return 77 }
	readCgroup = func() sysprobe.CgroupStats {
		return sysprobe.CgroupStats{
			CurrentMB:      150,
			WorkingMB:      90,
			HighMB:         200,
			MaxMB:          256,
			HighEvents:     3,
			MaxEvents:      1,
			OOMKills:       0,
			PressureSome10: 1.25,
			PressureFull10: 0.5,
		}
	}
	s := MemorySnapshot()
	if s.RSSMB != 77 {
		t.Errorf("rss_mb=%d, want 77", s.RSSMB)
	}
	if s.HeapSysBytes == 0 || s.HeapAllocBytes == 0 {
		t.Errorf("runtime heap 指标不应为 0: %+v", s)
	}
	if !s.CgroupReadable {
		t.Error("cgroup_readable=false, want true")
	}
	if s.CgroupCurrentMB != 150 || s.CgroupWorkingMB != 90 ||
		s.CgroupHighMB != 200 || s.CgroupMaxMB != 256 ||
		s.CgroupHighEvents != 3 || s.CgroupMaxEvents != 1 ||
		s.CgroupOOMKills != 0 || s.PressureSome10 != 1.25 || s.PressureFull10 != 0.5 {
		t.Errorf("cgroup 字段映射不对: %+v", s)
	}
}

func TestMemorySnapshotUnreadableCgroup(t *testing.T) {
	oldCgroup, oldRSS := readCgroup, readSelfRSS
	t.Cleanup(func() {
		readCgroup, readSelfRSS = oldCgroup, oldRSS
	})
	readSelfRSS = func() int64 { return -1 }
	readCgroup = func() sysprobe.CgroupStats {
		return sysprobe.CgroupStats{Unknown: "memory.current 读不到", CurrentMB: 999, MaxMB: 999}
	}
	s := MemorySnapshot()
	if s.RSSMB != -1 {
		t.Errorf("rss_mb=%d, want -1", s.RSSMB)
	}
	if s.CgroupReadable {
		t.Error("cgroup_readable=true, want false")
	}
	if s.CgroupCurrentMB != 0 || s.CgroupWorkingMB != 0 || s.CgroupHighMB != 0 ||
		s.CgroupMaxMB != 0 || s.CgroupHighEvents != 0 || s.CgroupMaxEvents != 0 ||
		s.CgroupOOMKills != 0 || s.PressureSome10 != 0 || s.PressureFull10 != 0 {
		t.Errorf("不可读 cgroup 的数字必须清零: %+v", s)
	}
}

func TestMemorySnapshotJSONKeys(t *testing.T) {
	oldCgroup, oldRSS := readCgroup, readSelfRSS
	t.Cleanup(func() {
		readCgroup, readSelfRSS = oldCgroup, oldRSS
	})
	readSelfRSS = func() int64 { return 5 }
	readCgroup = func() sysprobe.CgroupStats { return sysprobe.CgroupStats{Unknown: "no cgroup"} }
	b, err := json.Marshal(MemorySnapshot())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{
		"rss_mb", "heap_alloc_bytes", "heap_sys_bytes", "heap_inuse_bytes",
		"stack_inuse_bytes", "sys_bytes", "next_gc_bytes", "num_gc",
		"gomemlimit_bytes", "gogc_percent", "cgroup_readable",
		"cgroup_current_mb", "cgroup_working_mb", "cgroup_high_mb",
		"cgroup_max_mb", "cgroup_high_events", "cgroup_max_events",
		"cgroup_oom_kills", "pressure_some10", "pressure_full10",
	} {
		if _, ok := m[k]; !ok {
			t.Errorf("memory JSON 缺字段 %q: %s", k, b)
		}
	}
	if _, ok := m["cgroup_path"]; ok {
		t.Errorf("memory JSON 不应输出 cgroup_path（免签端点不带主机布局）: %s", b)
	}
}
