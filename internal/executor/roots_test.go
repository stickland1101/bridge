package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeRootsCleanAndDedup(t *testing.T) {
	got, err := NormalizeRoots([]string{"/work/", "/work", "/tmp//sub", "/data/./x"})
	if err != nil {
		t.Fatalf("NormalizeRoots: %v", err)
	}
	if strings.Join(got, ",") != "/work,/tmp/sub,/data/x" {
		t.Fatalf("清洗/去重不对: %v", got)
	}
	got, err = NormalizeRoots([]string{`C:\work\`, `c:/work`, `D:\work`, `\\nas\share\`})
	if err != nil {
		t.Fatalf("NormalizeRoots windows: %v", err)
	}
	if strings.Join(got, ",") != `C:\work,D:\work,\\nas\share` {
		t.Fatalf("windows 清洗/去重不对: %v", got)
	}
	// Windows 默认根 C:\Windows\Temp 必须放行（只拒精确的系统目录）。
	if _, err := NormalizeRoots([]string{`C:\Windows\Temp`}); err != nil {
		t.Fatalf("C:\\Windows\\Temp 应放行: %v", err)
	}
}

func TestNormalizeRootsRejectsBadAndDangerous(t *testing.T) {
	bad := [][]string{
		{""},
		{"relative"},
		{"~/work"},
		{"../etc"},
		{"/work/../etc"},
		{"/work\n/etc"},
		{"/"},
		{"/etc"},
		{"/etc/passwd"},
		{"/proc/cpuinfo"},
		{"/sys/kernel"},
		{"/dev/null"},
		{"/root/.ssh"},
		{"/boot/vmlinuz"},
		{"/run"},
		{`C:\`},
		{`C:\Windows`},
		{`C:\Windows\System32`},
		{`C:work`},
		{`\\nas`},
	}
	for _, roots := range bad {
		if _, err := NormalizeRoots(roots); err == nil {
			t.Fatalf("应拒绝: %q", roots)
		}
	}
	tooMany := make([]string, maxRoots+1)
	for i := range tooMany {
		tooMany[i] = "/work" // 超上限先于去重拒绝
	}
	if _, err := NormalizeRoots(tooMany); err == nil {
		t.Fatal("超过根数量上限应拒绝")
	}
}

func rootsTestPolicy(t *testing.T, roots []string) Policy {
	t.Helper()
	tok := filepath.Join(t.TempDir(), "x.token")
	if err := os.WriteFile(tok, []byte(strings.Repeat("a", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Policy{
		Name: "x", Kind: KindResident, Provider: "vps1",
		Listen:    Listen{Backend: 19030, Relay: 18890},
		TokenFile: tok, MaxConcurrent: 2, Agents: []string{"pi"}, Roots: roots,
	}
}

func TestPolicyValidateRootsStrict(t *testing.T) {
	p := rootsTestPolicy(t, []string{"/work", "/tmp"})
	if err := p.Validate(); err != nil {
		t.Fatalf("合法策略应通过: %v", err)
	}
	for _, roots := range [][]string{
		{"/work", "/work/"}, // 清洗后重复
		{"/etc"},
		{"relative"},
		{"/work/../etc"},
	} {
		p.Roots = roots
		if err := p.Validate(); err == nil {
			t.Fatalf("应拒绝 roots=%q", roots)
		}
	}
}

func TestWritePolicyFileBackupAndReject(t *testing.T) {
	dir := t.TempDir()

	v1 := rootsTestPolicy(t, []string{"/work"})
	if err := WritePolicyFile(dir, v1); err != nil {
		t.Fatalf("首写: %v", err)
	}
	path := filepath.Join(dir, "x.json")
	raw1, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	v2 := v1
	v2.Roots = []string{"/data/", "/data", "/mnt/big"} // 清洗去重后写入
	if err := WritePolicyFile(dir, v2); err != nil {
		t.Fatalf("覆盖写: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("回读: %v", err)
	}
	if strings.Join(loaded.Roots, ",") != "/data,/mnt/big" {
		t.Fatalf("落盘 roots 不对: %v", loaded.Roots)
	}
	// 覆盖前备份存在且内容是上一版。
	baks, _ := filepath.Glob(path + ".bak.*")
	if len(baks) != 1 {
		t.Fatalf("备份应有 1 份，得到 %v", baks)
	}
	bakRaw, err := os.ReadFile(baks[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(bakRaw) != string(raw1) {
		t.Fatalf("备份内容应为上一版:\n%s\n---\n%s", bakRaw, raw1)
	}
	if mode, _ := os.Stat(baks[0]); mode.Mode().Perm() != 0o600 {
		t.Fatalf("备份权限=%o", mode.Mode().Perm())
	}
	// LoadDir 跳过 .bak，不会把备份当成策略。
	pols, err := LoadDir(dir)
	if err != nil || len(pols) != 1 {
		t.Fatalf("LoadDir 应只见 1 份策略: %v %v", pols, err)
	}

	// 非法 roots 拒绝且不触盘（文件仍为 v2）。
	before, _ := os.ReadFile(path)
	v3 := v1
	v3.Roots = []string{"/etc"}
	if err := WritePolicyFile(dir, v3); err == nil {
		t.Fatal("危险根应拒绝写入")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("校验失败不得改动策略文件")
	}
}
