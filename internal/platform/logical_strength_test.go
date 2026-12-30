package platform

import "testing"

func TestParseLogicalPathRejects(t *testing.T) {
	for _, s := range []string{
		"", "workspace", "workspace:", "workspace:/a", "workspace:a/",
		"workspace:a//b", "workspace:./a", "workspace:a/../b", "workspace:..",
		`workspace:a\b`, "workspace:a:b", "/tmp/x", `C:\work`, "etc:a",
		"WORKSPACE:a", "workspace:a\x00b",
	} {
		if _, err := ParseLogicalPath(s); err == nil {
			t.Errorf("ParseLogicalPath(%q) accepted", s)
		}
	}
	for _, root := range []string{"workspace", "tmp", "home", "repo"} {
		p, err := ParseLogicalPath(root + ":a/b.go")
		if err != nil || p.Root != root || p.Rel != "a/b.go" ||
			p.String() != root+":a/b.go" || p.GitRel() != "a/b.go" {
			t.Errorf("root %s: %+v err=%v", root, p, err)
		}
	}
}

func TestRenderLogicalRootsAndStyles(t *testing.T) {
	roots := LogicalRoots{Workspace: "/work/", Temp: "/tmp", Home: "/home/u", Repo: "/work/repo"}
	cases := map[string]string{
		"workspace:a": "/work/a", "tmp:a": "/tmp/a",
		"home:a": "/home/u/a", "repo:a/b": "/work/repo/a/b",
	}
	for in, want := range cases {
		p, _ := ParseLogicalPath(in)
		got, err := p.Render(roots, "posix")
		if err != nil || got != want {
			t.Errorf("%s posix = %q %v want %q", in, got, err, want)
		}
	}
	win := LogicalRoots{Workspace: `C:\work\`}
	p, _ := ParseLogicalPath("workspace:a/b")
	if got, err := p.Render(win, "windows"); err != nil || got != `C:\work\a\b` {
		t.Errorf("windows render = %q %v", got, err)
	}
	for _, rel := range []string{"CON", "con.txt", "a/PRN", "nul", "COM1.log", "lpt9"} {
		p, _ := ParseLogicalPath("workspace:" + rel)
		if _, err := p.Render(win, "windows"); err == nil {
			t.Errorf("reserved %q accepted", rel)
		}
		if _, err := p.Render(roots, "posix"); err != nil {
			t.Errorf("reserved %q rejected on posix: %v", rel, err)
		}
	}
	// 未声明根 / 未知 style 拒绝
	p, _ = ParseLogicalPath("home:a")
	if _, err := p.Render(LogicalRoots{}, "posix"); err == nil {
		t.Error("undeclared root rendered")
	}
	if _, err := p.Render(roots, "plan9"); err == nil {
		t.Error("unknown style rendered")
	}
	// CONSOLE 不是保留名（前缀不算）
	p, _ = ParseLogicalPath("workspace:console/a")
	if _, err := p.Render(win, "windows"); err != nil {
		t.Errorf("console rejected: %v", err)
	}
}
