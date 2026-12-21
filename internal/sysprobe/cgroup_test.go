package sysprobe

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// cgFixture 在 root 下造一个 cgroup 目录并填满 memory.* 文件。
func cgFixture(t *testing.T, root, rel string, current, high, max int64) string {
	t.Helper()
	dir := filepath.Join(root, rel)
	writeFile(t, filepath.Join(dir, "memory.current"), itoa(current))
	writeFile(t, filepath.Join(dir, "memory.high"), itoaOrMax(high))
	writeFile(t, filepath.Join(dir, "memory.max"), itoaOrMax(max))
	writeFile(t, filepath.Join(dir, "memory.stat"), "anon 726601728\nkernel 105484288\nfile 344965120\n")
	writeFile(t, filepath.Join(dir, "memory.events"), "low 0\nhigh 126373\nmax 12\noom 0\noom_kill 3\n")
	writeFile(t, filepath.Join(dir, "memory.pressure"), "some avg10=0.25 avg60=0.81 avg300=0.52 total=1\nfull avg10=0.24 avg60=0.79 avg300=0.49 total=1\n")
	return dir
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func itoaOrMax(n int64) string {
	if n <= 0 {
		return "max\n"
	}
	return itoa(n)
}

func TestReadCgroupAt(t *testing.T) {
	root := t.TempDir()
	cgFixture(t, root, "system.slice/codeg.service", 1200000000, 1205862400, 1395864371)

	got := readCgroupAt(root, "system.slice/codeg.service", "/nonexistent/cgroup", "/nonexistent/mountinfo")
	if got.Path != "system.slice/codeg.service" {
		t.Fatalf("path=%q", got.Path)
	}
	if !got.Readable() {
		t.Fatalf("应读到，Unknown=%q", got.Unknown)
	}
	if got.CurrentMB != 1144 { // 1200000000 / 1MiB = 1144.4
		t.Fatalf("current=%d", got.CurrentMB)
	}
	if got.HighMB != 1150 || got.MaxMB != 1331 {
		t.Fatalf("high=%d max=%d", got.HighMB, got.MaxMB)
	}
	if got.WorkingMB != 793 { // (726601728+105484288)/1MiB = 793.5
		t.Fatalf("working=%d", got.WorkingMB)
	}
	if got.HighEvents != 126373 || got.MaxEvents != 12 || got.OOMKills != 3 {
		t.Fatalf("events high=%d max=%d oom=%d", got.HighEvents, got.MaxEvents, got.OOMKills)
	}
	if got.PressureSome10 != 0.25 || got.PressureFull10 != 0.24 {
		t.Fatalf("pressure some=%v full=%v", got.PressureSome10, got.PressureFull10)
	}
	if h := got.HeadroomMB(); h != 1150-793 {
		t.Fatalf("headroom=%d", h)
	}
}

// 路径不存在时必须返回 Unknown，不能静默全 0——这正是 2026-11-26 的假象来源。
func TestReadCgroupMissingPathIsUnknownNotZero(t *testing.T) {
	root := t.TempDir()
	// 造一棵树，但只存在于别的路径下；/proc 与 mountinfo 都缺失，无法回退。
	got := readCgroupAt(root, "system.slice/codeg.service", "/nonexistent/cgroup", "/nonexistent/mountinfo")
	if got.Readable() {
		t.Fatalf("应该报读不到，实际 Readable=true stats=%+v", got)
	}
	if got.Unknown == "" {
		t.Fatal("Unknown 不能为空")
	}
	if got.HeadroomMB() != -1 {
		t.Fatalf("读不到时 headroom 必须是 -1（未知），得到 %d", got.HeadroomMB())
	}
	if !strings.Contains(got.Unknown, "codeg.service") {
		t.Fatalf("错误信息应带上想读的路径，得到 %q", got.Unknown)
	}
}

// 配置写死的路径不存在时，应按 /proc/self/cgroup 自动解析，并给出 note。
func TestReadCgroupFallsBackToSelfWhenConfiguredMissing(t *testing.T) {
	root := t.TempDir()
	cgFixture(t, root, "docker-abc.scope", 500000000, 0, 0)

	procCgroup := filepath.Join(t.TempDir(), "cgroup")
	writeFile(t, procCgroup, "0::/docker-abc.scope\n")
	mountinfo := filepath.Join(t.TempDir(), "mountinfo")
	writeFile(t, mountinfo, "936 935 0:27 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n")

	got := readCgroupAt(root, "system.slice/codeg.service", procCgroup, mountinfo)
	if !got.Readable() {
		t.Fatalf("应回退成功，Unknown=%q", got.Unknown)
	}
	if got.Path != "docker-abc.scope" {
		t.Fatalf("path=%q，应为自动解析出的 docker-abc.scope", got.Path)
	}
	if got.Note == "" {
		t.Fatal("回退应给出 note，提示配置路径不存在")
	}
	if got.WorkingMB != 793 {
		t.Fatalf("working=%d", got.WorkingMB)
	}
}

// 容器内 cgroup 命名空间根是 0::/：必须读挂载点本身，不能报"不存在"。
func TestReadCgroupNamespaceRoot(t *testing.T) {
	root := t.TempDir()
	cgRootDir := filepath.Join(root, "sys/fs/cgroup")
	cgFixture(t, cgRootDir, ".", 700000000, 0, 0) // 挂载点根直接放 memory.*

	procCgroup := filepath.Join(t.TempDir(), "cgroup")
	writeFile(t, procCgroup, "0::/\n")
	mountinfo := filepath.Join(t.TempDir(), "mountinfo")
	writeFile(t, mountinfo, "989 988 0:27 / "+cgRootDir+" ro - cgroup2 cgroup rw\n")

	got := readCgroupAt(cgRootDir, "", procCgroup, mountinfo)
	if !got.Readable() {
		t.Fatalf("根 cgroup 应可读，Unknown=%q", got.Unknown)
	}
	if got.Path != "/" {
		t.Fatalf("path=%q，根 cgroup 应为 /", got.Path)
	}
	if got.CurrentMB != 667 {
		t.Fatalf("current=%d", got.CurrentMB)
	}
}

// Colab 的 /proc/self/cgroup 是 0::/../../jupyter-children，挂在非根挂载点上。
// 必须先 Clean 再按 mountinfo 映射，否则会拼成 /sys/fs/cgroup/jupyter-children
// 而读不到（working=0 的根因）。
func TestReadCgroupColabStyleMount(t *testing.T) {
	root := t.TempDir()
	// 挂载点映射到 root/var/colab/cgroup/jupyter-children，目录里放 memory.*。
	mountDir := filepath.Join(root, "var/colab/cgroup/jupyter-children")
	cgFixture(t, mountDir, ".", 3080617984, 0, 0)

	procCgroup := filepath.Join(t.TempDir(), "cgroup")
	writeFile(t, procCgroup, "0::/../../jupyter-children\n")
	mountinfo := filepath.Join(t.TempDir(), "mountinfo")
	writeFile(t, mountinfo,
		"936 935 0:27 / "+filepath.Join(root, "sys/fs/cgroup")+" ro - cgroup2 cgroup rw\n"+
			"945 940 0:27 /../../jupyter-children "+mountDir+" ro - cgroup2 cgroup2 rw\n")

	got := readCgroupAt(root, "", procCgroup, mountinfo)
	if !got.Readable() {
		t.Fatalf("应解析到 jupyter-children，Unknown=%q", got.Unknown)
	}
	if got.Path != "jupyter-children" {
		t.Fatalf("path=%q，应 Clean 成 jupyter-children", got.Path)
	}
	if got.CurrentMB != 2937 {
		t.Fatalf("current=%d，应读到真实值而不是 0", got.CurrentMB)
	}
}

// memory.stat 缺失会让 working 不可信，整体必须标 Unknown，不能返回 0。
func TestReadCgroupMissingStatIsUnknown(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "x.scope")
	writeFile(t, filepath.Join(dir, "memory.current"), "100000000\n")
	// 故意不写 memory.stat

	got := readCgroupAt(root, "x.scope", "/nonexistent/cgroup", "/nonexistent/mountinfo")
	if got.Readable() {
		t.Fatalf("缺 memory.stat 应报 Unknown，得到 %+v", got)
	}
	if got.HeadroomMB() != -1 {
		t.Fatalf("headroom 应为 -1，得到 %d", got.HeadroomMB())
	}
}

// memory.high/max 为 "max" 是有效的"未设置"，不能被当成读不到。
func TestReadCgroupMaxKeywordIsValidZero(t *testing.T) {
	root := t.TempDir()
	cgFixture(t, root, "x.scope", 100000000, 0, 0)
	got := readCgroupAt(root, "x.scope", "/nonexistent/cgroup", "/nonexistent/mountinfo")
	if !got.Readable() {
		t.Fatalf("max 关键字应可读，Unknown=%q", got.Unknown)
	}
	if got.HighMB != 0 || got.MaxMB != 0 {
		t.Fatalf("high=%d max=%d，应为 0（未设置）", got.HighMB, got.MaxMB)
	}
	if h := got.HeadroomMB(); h != -1 {
		t.Fatalf("无上限时 headroom 应为 -1，得到 %d", h)
	}
}

func TestCgroupHeadroomFallsBackToMax(t *testing.T) {
	c := CgroupStats{WorkingMB: 100, HighMB: 0, MaxMB: 400}
	if h := c.HeadroomMB(); h != 300 {
		t.Fatalf("headroom=%d", h)
	}
	c = CgroupStats{WorkingMB: 100}
	if h := c.HeadroomMB(); h != -1 {
		t.Fatalf("unbounded headroom=%d", h)
	}
	c = CgroupStats{WorkingMB: 500, HighMB: 400}
	if h := c.HeadroomMB(); h != 0 {
		t.Fatalf("clamped headroom=%d", h)
	}
	// 读不到时即便数字看起来有值也必须返回 -1。
	c = CgroupStats{WorkingMB: 100, HighMB: 400, Unknown: "boom"}
	if h := c.HeadroomMB(); h != -1 {
		t.Fatalf("unknown cgroup headroom 应为 -1，得到 %d", h)
	}
}

func TestSelfCgroupPath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cgroup")
	writeFile(t, p, "0::/system.slice/codeg.service\n")
	if got := selfCgroupPath(p); got != "system.slice/codeg.service" {
		t.Fatalf("got=%q", got)
	}
	writeFile(t, p, "1:name=systemd:/x\n")
	if got := selfCgroupPath(p); got != "" {
		t.Fatalf("v1 should be empty, got=%q", got)
	}
}

func TestNormalizeCgroupPath(t *testing.T) {
	cases := map[string]string{
		"":                            "/",
		"/":                           "/",
		"system.slice/codeg.service":  "system.slice/codeg.service",
		"/system.slice/codeg.service": "system.slice/codeg.service",
		"/../../jupyter-children":     "jupyter-children",
		"//a//b/":                     "a/b",
	}
	for in, want := range cases {
		if got := NormalizeCgroupPath(in); got != want {
			t.Fatalf("NormalizeCgroupPath(%q)=%q，应为 %q", in, got, want)
		}
	}
}

func TestMemAvailable(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "meminfo")
	writeFile(t, p, "MemTotal:        1806000 kB\nMemAvailable:     717000 kB\n")
	if got := memAvailableMB(p); got != 700 { // 717000/1024 = 700.2
		t.Fatalf("got=%d", got)
	}
}
