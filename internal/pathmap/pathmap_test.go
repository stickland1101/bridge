package pathmap

import "testing"

var testRules = map[string]string{
	"/home/collin":        "/work",
	"/home/collin/newapi": "/work/newapi",
	"/data":               "/work/data/",
}

func TestMap(t *testing.T) {
	cases := []struct {
		name  string
		rules map[string]string
		in    string
		want  string
	}{
		{"nil rules unchanged", nil, "/home/collin/newapi/x.go", "/home/collin/newapi/x.go"},
		{"empty rules unchanged", map[string]string{}, "/a/b", "/a/b"},
		{"exact match", testRules, "/home/collin/newapi", "/work/newapi"},
		{"exact match short rule", testRules, "/home/collin", "/work"},
		{"prefix match", testRules, "/home/collin/newapi/foo/bar.go", "/work/newapi/foo/bar.go"},
		{"longest prefix wins", testRules, "/home/collin/newapi/x", "/work/newapi/x"},
		{"shorter rule applies outside longer", testRules, "/home/collin/other/y", "/work/other/y"},
		{"no match unchanged", testRules, "/etc/passwd", "/etc/passwd"},
		{"no slash boundary no match", testRules, "/home/collin2/x", "/home/collin2/x"},
		{"no slash boundary data", testRules, "/database/x", "/database/x"},
		{"trailing slash in target trimmed on prefix", testRules, "/data/a.txt", "/work/data/a.txt"},
		{"trailing slash in target kept on exact", testRules, "/data", "/work/data/"},
		{"empty path", testRules, "", ""},
		{"root path no match", testRules, "/", "/"},
		{"rule for root exact only", map[string]string{"/": "/work"}, "/", "/work"},
		{"rule for root does not rewrite children", map[string]string{"/": "/work"}, "/etc/x", "/etc/x"},
		{"unicode path", testRules, "/home/collin/newapi/报告.md", "/work/newapi/报告.md"},
		{"path with spaces", testRules, "/home/collin/my file.txt", "/work/my file.txt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Map(tc.in, tc.rules); got != tc.want {
				t.Fatalf("Map(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// 空键规则会匹配所有以 "/" 开头的路径：记录现有语义，而非认定其正确。
func TestMapEmptyKeyMatchesSlashedPaths(t *testing.T) {
	if got := Map("/x/y", map[string]string{"": "/work"}); got != "/work/x/y" {
		t.Fatalf("Map with empty key = %q, want %q", got, "/work/x/y")
	}
}

func TestReverse(t *testing.T) {
	cases := []struct {
		name  string
		rules map[string]string
		in    string
		want  string
	}{
		{"nil rules unchanged", nil, "/work/newapi/x.go", "/work/newapi/x.go"},
		{"empty rules unchanged", map[string]string{}, "/work/a", "/work/a"},
		{"exact match", testRules, "/work/newapi", "/home/collin/newapi"},
		{"prefix match", testRules, "/work/newapi/foo/bar.go", "/home/collin/newapi/foo/bar.go"},
		{"longest target wins", testRules, "/work/newapi/x", "/home/collin/newapi/x"},
		{"shorter target applies outside longer", testRules, "/work/other/y", "/home/collin/other/y"},
		{"no match unchanged", testRules, "/etc/passwd", "/etc/passwd"},
		{"no slash boundary no match", testRules, "/work2/x", "/work2/x"},
		{"no slash boundary falls to shorter rule", testRules, "/work/newapi2/x", "/home/collin/newapi2/x"},
		{"trailing slash target prefix-matches after trim", testRules, "/work/data/a.txt", "/data/a.txt"},
		{"trailing slash in source kept on exact", testRules, "/work/data/", "/data"},
		{"empty path", testRules, "", ""},
		{"unicode path", testRules, "/work/newapi/报告.md", "/home/collin/newapi/报告.md"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Reverse(tc.in, tc.rules); got != tc.want {
				t.Fatalf("Reverse(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMapReverseRoundTrip(t *testing.T) {
	locals := []string{
		"/home/collin/newapi",
		"/home/collin/newapi/cmd/main.go",
		"/home/collin/README.md",
		"/data/a.txt", // 目标带尾部 "/" 的规则：往返须回到自身
		"/etc/passwd", // 无规则：往返仍是自身
	}
	for _, p := range locals {
		if got := Reverse(Map(p, testRules), testRules); got != p {
			t.Fatalf("Reverse(Map(%q)) = %q", p, got)
		}
	}
	remotes := []string{
		"/work/newapi",
		"/work/newapi/cmd/main.go",
		"/work/README.md",
		"/work/data/a.txt",
		"/etc/passwd",
	}
	for _, p := range remotes {
		if got := Map(Reverse(p, testRules), testRules); got != p {
			t.Fatalf("Map(Reverse(%q)) = %q", p, got)
		}
	}
}

// 已修复：目标带尾部 "/" 的规则在 Reverse 里先 TrimSuffix 再做前缀匹配，
// 与 Map 正向对称。Map("/data/a.txt") = "/work/data/a.txt"，
// Reverse 回来是 "/data/a.txt"，往返一致。
func TestReverseTrailingSlashTargetLimitation(t *testing.T) {
	if got := Map("/data/a.txt", testRules); got != "/work/data/a.txt" {
		t.Fatalf("Map = %q", got)
	}
	if got := Reverse("/work/data/a.txt", testRules); got != "/data/a.txt" {
		t.Fatalf("Reverse = %q", got)
	}
}

// 规则迭代顺序是随机的（Go map），但最长前缀优先保证结果确定。
func TestMapDeterministicAcrossRuns(t *testing.T) {
	rules := map[string]string{
		"/a":     "/x",
		"/a/b":   "/x/b",
		"/a/b/c": "/x/b/c",
		"/a/d":   "/x/d",
	}
	for i := 0; i < 200; i++ {
		if got := Map("/a/b/c/f.go", rules); got != "/x/b/c/f.go" {
			t.Fatalf("run %d: Map = %q", i, got)
		}
		if got := Reverse("/x/b/c/f.go", rules); got != "/a/b/c/f.go" {
			t.Fatalf("run %d: Reverse = %q", i, got)
		}
	}
}

func TestMapToWindowsTarget(t *testing.T) {
	rules := map[string]string{"/work": `C:\work`, "/data": `D:\data`}
	cases := map[string]string{
		"/work":           `C:\work`,
		"/work/proj/a.go": `C:\work\proj\a.go`,
		"/data/x/y":       `D:\data\x\y`,
		"/work2/no":       "/work2/no",
	}
	for in, want := range cases {
		if got := Map(in, rules); got != want {
			t.Fatalf("Map(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReverseFromWindowsTarget(t *testing.T) {
	rules := map[string]string{"/work": `C:\work`}
	cases := map[string]string{
		`C:\work\proj\a.go`: "/work/proj/a.go",
		`C:\work2\no`:       `C:\work2\no`,
	}
	for in, want := range cases {
		if got := Reverse(in, rules); got != want {
			t.Fatalf("Reverse(%q) = %q, want %q", in, got, want)
		}
	}
}
