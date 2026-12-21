package archive

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func parseGitignore(t *testing.T, content string) *Gitignore {
	t.Helper()
	g, err := ParseGitignore(strings.NewReader(content))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	return g
}

func TestGitignoreMatch(t *testing.T) {
	cases := []struct {
		pattern string
		rel     string
		isDir   bool
		want    bool
	}{
		// 通配符：不含 `/` 的模式匹配任意层级。
		{"*.log", "a.log", false, true},
		{"*.log", "sub/a.log", false, true},
		{"*.log", "sub/deep/a.log", false, true},
		{"*.log", "a.txt", false, false},
		// 目录模式：末尾 `/` 只匹配目录，但命中目录即忽略其下所有内容。
		{".wrangler/", ".wrangler", true, true},
		{".wrangler/", ".wrangler", false, false},
		{".wrangler/", ".wrangler/state/x", false, true},
		{".wrangler/", "sub/.wrangler/state", false, true},
		// 锚定：前导 `/` 或含 `/` 的模式相对根目录。
		{"/root.txt", "root.txt", false, true},
		{"/root.txt", "sub/root.txt", false, false},
		{"doc/*.txt", "doc/a.txt", false, true},
		{"doc/*.txt", "doc/sub/a.txt", false, false},
		{"doc/*.txt", "x/doc/a.txt", false, false},
		// `**` 跨目录。
		{"doc/**/*.md", "doc/a.md", false, true},
		{"doc/**/*.md", "doc/sub/a.md", false, true},
		{"doc/**/*.md", "doc/sub/deep/a.md", false, true},
		{"**/temp", "temp", true, true},
		{"**/temp", "a/temp", true, true},
		{"**/temp", "a/b/temp/c.txt", false, true},
		{"a/**", "a", true, true},
		{"a/**", "a/b/c.txt", false, true},
		{"**", "anything/at/all.txt", false, true},
		// `?` 与字符组。
		{"a?c.txt", "abc.txt", false, true},
		{"a?c.txt", "ac.txt", false, false},
		{"a?c.txt", "abbc.txt", false, false},
		{"[ab].txt", "a.txt", false, true},
		{"[ab].txt", "b.txt", false, true},
		{"[ab].txt", "c.txt", false, false},
		{"[!x].dat", "y.dat", false, true},
		{"[!x].dat", "x.dat", false, false},
		// 不含 `/` 且非目录限定的模式同时匹配文件与目录。
		{"build", "build", true, true},
		{"build", "build", false, true},
		{"build", "build/out.o", false, true},
		{"build", "a/build", true, true},
		// 转义空格与字面 `#`。
		{`foo\ bar.txt`, "foo bar.txt", false, true},
		{`\#hash.txt`, "#hash.txt", false, true},
		// 未闭合的 `[` 按字面处理，不导致整条规则失效。
		{"a[.txt", "a[.txt", false, true},
		{"a[.txt", "ab.txt", false, false},
	}
	for _, tc := range cases {
		g := parseGitignore(t, tc.pattern+"\n")
		if got := g.Match(tc.rel, tc.isDir); got != tc.want {
			t.Errorf("模式 %q 对 %q (isDir=%v): 期望 %v, got %v", tc.pattern, tc.rel, tc.isDir, tc.want, got)
		}
	}
}

func TestGitignoreNegationAndOrder(t *testing.T) {
	// 取反：后出现的规则覆盖前面的。
	g := parseGitignore(t, "*.log\n!important.log\n")
	if g.Match("important.log", false) {
		t.Error("important.log 应被取反保留")
	}
	if !g.Match("other.log", false) {
		t.Error("other.log 应被忽略")
	}
	if g.Match("sub/important.log", false) {
		t.Error("sub/important.log 应被取反保留")
	}

	// 顺序反过来：后面的 `*.log` 覆盖前面的取反。
	g2 := parseGitignore(t, "!keep.log\n*.log\n")
	if !g2.Match("keep.log", false) {
		t.Error("后面的 *.log 应覆盖前面的取反，keep.log 应被忽略")
	}
}

func TestGitignoreCommentsAndBlanks(t *testing.T) {
	g := parseGitignore(t, "# 注释\n\n   \n*.log\n# 另一行注释\n")
	if !g.Match("a.log", false) {
		t.Error("注释与空行不应影响 *.log 生效")
	}
	if g.Match("# 注释", false) {
		t.Error("注释行本身不应成为规则")
	}
	// .gitignore 自身默认不同步排除（它是源码的一部分）。
	if g.Match(".gitignore", false) {
		t.Error(".gitignore 不应被默认排除")
	}
}

func TestGitignoreTrailingSpace(t *testing.T) {
	// 行尾未转义空格忽略。
	g := parseGitignore(t, "foo   \n")
	if !g.Match("foo", false) {
		t.Error("行尾空格应被忽略，foo 应被忽略")
	}
	// 行尾转义空格是文件名的一部分。
	g2 := parseGitignore(t, `foo\ `+"\n")
	if !g2.Match("foo ", false) {
		t.Error(`foo\ 应匹配带尾空格的文件名`)
	}
}

func listFiles(t *testing.T, dir string) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		got[filepath.ToSlash(rel)] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTarGzRespectsGitignore(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".gitignore"), "*.log\n.wrangler/\n!important.log\n")
	writeFile(t, filepath.Join(src, "keep.txt"), "keep")
	writeFile(t, filepath.Join(src, "a.log"), "junk")
	writeFile(t, filepath.Join(src, "important.log"), "keep")
	writeFile(t, filepath.Join(src, "sub", "b.log"), "junk")
	writeFile(t, filepath.Join(src, ".wrangler", "state", "x"), "junk")
	writeFile(t, filepath.Join(src, "src", "a.txt"), "keep")

	var buf bytes.Buffer
	if err := TarGz(&buf, src, Options{}); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if _, err := ExtractTarGz(&buf, dest); err != nil {
		t.Fatal(err)
	}
	got := listFiles(t, dest)
	want := map[string]bool{
		".gitignore":    true, // .gitignore 本身应被同步
		"keep.txt":      true,
		"important.log": true, // 取反保留
		"src/a.txt":     true,
	}
	for name := range want {
		if !got[name] {
			t.Errorf("应保留 %q，解包后缺失", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("应排除 %q，解包后仍存在", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, ".wrangler")); err == nil {
		t.Error(".wrangler 目录不应被传输")
	}
}

// 无 .gitignore 时硬编码 SkipDirs 兜底仍生效（调查 A1 三名）。
func TestTarGzSkipsHardcodedFallbackWithoutGitignore(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".wrangler", "state", "x"), "junk")
	writeFile(t, filepath.Join(src, ".dev.vars"), "SECRET=1")
	writeFile(t, filepath.Join(src, ".secrets", "k"), "junk")
	writeFile(t, filepath.Join(src, "keep.txt"), "keep")

	var buf bytes.Buffer
	if err := TarGz(&buf, src, Options{}); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if _, err := ExtractTarGz(&buf, dest); err != nil {
		t.Fatal(err)
	}
	got := listFiles(t, dest)
	if len(got) != 1 || !got["keep.txt"] {
		t.Fatalf("无 .gitignore 时应只剩 keep.txt, got %v", got)
	}
}
