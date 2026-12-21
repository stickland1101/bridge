package sysprobe

import (
	"path/filepath"
	"strings"
	"testing"
)

// memFrameFixture 造一棵假 /proc + cgroup 树，模拟 2026-12-21 Colab 实测：
// meminfo used=3085MB，而 jupyter-children cgroup working=6370MB、max=12452MB。
func memFrameFixture(t *testing.T) MemoryFrameInputs {
	t.Helper()
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	cg := filepath.Join(root, "sys/fs/cgroup")
	colab := filepath.Join(root, "var/colab/cgroup/jupyter-children")

	writeFile(t, filepath.Join(proc, "meminfo"),
		"MemTotal: 11292672 kB\nMemAvailable: 8133632 kB\n")
	writeFile(t, filepath.Join(proc, "loadavg"), "4.00 3.00 2.00 1/100 123\n")
	writeFile(t, filepath.Join(proc, "pressure/cpu"),
		"some avg10=1.50 avg60=1.00 avg300=0.50 total=1\nfull avg10=0.50 avg60=0.25 avg300=0.10 total=1\n")
	writeFile(t, filepath.Join(proc, "sys/kernel/random/boot_id"), "boot-abc\n")
	writeFile(t, filepath.Join(proc, "self/cgroup"), "0::/../../jupyter-children\n")
	writeFile(t, filepath.Join(proc, "self/mountinfo"),
		"945 940 0:27 /../../jupyter-children "+colab+" ro - cgroup2 cgroup2 rw\n")

	writeFile(t, filepath.Join(colab, "memory.current"), "6678211461\n")
	writeFile(t, filepath.Join(colab, "memory.max"), "13056868352\n") // 12452 MiB
	writeFile(t, filepath.Join(colab, "memory.high"), "max\n")
	writeFile(t, filepath.Join(colab, "memory.stat"), "anon 6291456000\nkernel 387973120\nfile 12345\n")
	writeFile(t, filepath.Join(colab, "memory.events"), "high 0\nmax 0\noom_kill 0\n")
	writeFile(t, filepath.Join(colab, "memory.pressure"),
		"some avg10=3.50 avg60=1.00 avg300=0.50 total=1\nfull avg10=1.50 avg60=0.50 avg300=0.10 total=1\n")

	return MemoryFrameInputs{
		ProcRoot:       proc,
		CgroupRoot:     cg,
		ColabCgroupDir: colab,
		RuntimeKind:    "colab",
		CPU:            4,
	}
}

// 核心复现：Colab 上 meminfo 少算约 3GB，帧必须采用 jupyter-children cgroup
// 的实测硬限与工作集，而不是 /proc/meminfo。
func TestMemoryFrameColabCgroupBeatsMeminfo(t *testing.T) {
	f := ReadMemoryFrame(memFrameFixture(t))
	if f.Source != MemSourceCgroup {
		t.Fatalf("source=%q，应为 %q（note=%q）", f.Source, MemSourceCgroup, f.Note)
	}
	if f.TotalMB != 12452 {
		t.Fatalf("total=%d，应取 cgroup memory.max=12452 而不是 meminfo 11028", f.TotalMB)
	}
	if f.UsedMB != 6370 {
		t.Fatalf("used=%d，应取 cgroup working=6370 而不是 meminfo 3085", f.UsedMB)
	}
	if f.AvailMB != 6082 {
		t.Fatalf("avail=%d，应为 12452-6370=6082", f.AvailMB)
	}
	if f.CgroupPath == "" {
		t.Fatal("cgroup path 不能为空")
	}
	if !strings.HasPrefix(f.SourceDetail, "cgroup:jupyter-children") {
		t.Fatalf("source detail=%q，应命中显式 Colab 探测而不是 mountinfo 回退", f.SourceDetail)
	}
	if f.PressureMemSome10 != 3.5 || f.PressureMemFull10 != 1.5 {
		t.Fatalf("memory PSI some=%v full=%v", f.PressureMemSome10, f.PressureMemFull10)
	}
	if f.PressureCPUSome10 != 1.5 || f.PressureCPUFull10 != 0.5 {
		t.Fatalf("cpu PSI some=%v full=%v", f.PressureCPUSome10, f.PressureCPUFull10)
	}
	if f.Load1 != 4.0 || f.CPU != 4 || f.LoadPerCPU != 1.0 {
		t.Fatalf("load1=%v cpu=%d per_cpu=%v，应为 4/4=1", f.Load1, f.CPU, f.LoadPerCPU)
	}
	if f.BootID != "boot-abc" {
		t.Fatalf("boot_id=%q", f.BootID)
	}
}

// cgroup 读不到时退化 meminfo，并必须在帧里标注来源与原因（不能假装是 cgroup）。
func TestMemoryFrameMeminfoFallbackAnnotated(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	writeFile(t, filepath.Join(proc, "meminfo"),
		"MemTotal: 8192000 kB\nMemAvailable: 5120000 kB\n")
	in := MemoryFrameInputs{
		ProcRoot:       proc,
		CgroupRoot:     filepath.Join(root, "no-cgroup"),
		ColabCgroupDir: filepath.Join(root, "no-colab-cgroup"),
		RuntimeKind:    "colab",
		CPU:            2,
	}
	f := ReadMemoryFrame(in)
	if f.Source != MemSourceMeminfo {
		t.Fatalf("source=%q，应退化 %q", f.Source, MemSourceMeminfo)
	}
	if f.TotalMB != 8000 || f.AvailMB != 5000 || f.UsedMB != 3000 {
		t.Fatalf("meminfo 值 total=%d avail=%d used=%d", f.TotalMB, f.AvailMB, f.UsedMB)
	}
	if f.Note == "" {
		t.Fatal("退化时必须带原因标注")
	}
	if f.CgroupKnown {
		t.Fatal("读不到 cgroup 时 CgroupKnown 必须为 false")
	}
}

// Kaggle 的 cgroup 可信（32.21GB）：不能因为 meminfo 更小而改用 meminfo。
func TestMemoryFrameKaggleCgroupTrusted(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	cg := filepath.Join(root, "sys/fs/cgroup")
	writeFile(t, filepath.Join(proc, "meminfo"),
		"MemTotal: 16777216 kB\nMemAvailable: 14336000 kB\n")
	writeFile(t, filepath.Join(proc, "self/cgroup"), "0::/\n")
	writeFile(t, filepath.Join(proc, "self/mountinfo"),
		"945 940 0:27 / "+cg+" ro - cgroup2 cgroup2 rw\n")
	cgFixture(t, cg, ".", 8000000000, 0, 34585182208) // max = 32983 MiB
	in := MemoryFrameInputs{ProcRoot: proc, CgroupRoot: cg, RuntimeKind: "kaggle", CPU: 4}
	f := ReadMemoryFrame(in)
	if f.Source != MemSourceCgroup {
		t.Fatalf("source=%q，Kaggle cgroup 应可信", f.Source)
	}
	if f.TotalMB != 32983 {
		t.Fatalf("total=%d，应取 Kaggle cgroup max=32983 而不是 meminfo 16384", f.TotalMB)
	}
}
