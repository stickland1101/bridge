package skills

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// newAllowListFixture 建三个全局 skill：pi-only、claude-only、any（显式
// 两个后端），外加一个 mcp.json。全部放在 pi 全局根下，用来验证显式
// allow-list 能覆盖来源原生后端。
func newAllowListFixture(t *testing.T) (*Registry, string) {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(home, ".pi", "agent", "skills")
	writeSkill(t, root, "pi-only", "---\nname: pi-only\ndescription: p\nbackends: [pi]\n---\n")
	writeSkill(t, root, "claude-only", "---\nname: claude-only\ndescription: c\nbackends: [claude]\n---\n")
	writeSkill(t, root, "any", "---\nname: any\ndescription: a\nbackends: [pi, claude]\n---\n")
	writeFile(t, filepath.Join(root, "any", "extra.txt"), "extra\n")

	mcp := filepath.Join(home, ".pi", "agent", "mcp.json")
	writeFile(t, mcp, `{"mcpServers":{"filesystem":{}}}`)

	reg, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return reg, mcp
}

func manifestLogicalPaths(m *ReinstallManifest) []string {
	paths := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		paths = append(paths, f.LogicalPath)
	}
	return paths
}

func hasPath(paths []string, want string) bool {
	for _, p := range paths {
		if p == want {
			return true
		}
	}
	return false
}

func TestReinstallManifestOnlyIncludesAllowedSkills(t *testing.T) {
	reg, mcp := newAllowListFixture(t)

	m, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "pi", MCPConfigPath: mcp})
	if err != nil {
		t.Fatalf("BuildReinstallManifest: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest 自校验失败: %v", err)
	}
	paths := manifestLogicalPaths(m)
	if !hasPath(paths, "pi/skills/pi-only/SKILL.md") {
		t.Fatalf("pi 清单应含 pi-only：%v", paths)
	}
	if !hasPath(paths, "pi/skills/any/SKILL.md") || !hasPath(paths, "pi/skills/any/extra.txt") {
		t.Fatalf("pi 清单应含不限制后端的 any：%v", paths)
	}
	if hasPath(paths, "pi/skills/claude-only/SKILL.md") {
		t.Fatalf("pi 清单不应含 claude-only：%v", paths)
	}
	if !hasPath(paths, MCPConfigLogicalPath) {
		t.Fatalf("清单应含 mcp.json %s：%v", MCPConfigLogicalPath, paths)
	}
	for _, f := range m.Files {
		if f.Kind == KindMCPConfig && f.LogicalPath != MCPConfigLogicalPath {
			t.Fatalf("mcp 条目逻辑路径 = %q", f.LogicalPath)
		}
		if len(f.SHA256) != 64 {
			t.Fatalf("条目缺少 sha256: %+v", f)
		}
	}

	// 同输入重复生成 → 同 hash（确定性）。
	m2, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "pi", MCPConfigPath: mcp})
	if err != nil {
		t.Fatalf("BuildReinstallManifest(2): %v", err)
	}
	if m.Hash != m2.Hash {
		t.Fatalf("同一输入两次生成的 manifest hash 不同：%s vs %s", m.Hash, m2.Hash)
	}

	// 改 mcp.json 内容 → 清单 hash 变化。
	writeFile(t, mcp, `{"mcpServers":{"git":{}}}`)
	m3, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "pi", MCPConfigPath: mcp})
	if err != nil {
		t.Fatalf("BuildReinstallManifest(3): %v", err)
	}
	if m3.Hash == m.Hash {
		t.Fatalf("mcp.json 内容变化后 manifest hash 应变化")
	}

	// claude 后端只拿 claude-only + any。
	mc, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "claude"})
	if err != nil {
		t.Fatalf("BuildReinstallManifest(claude): %v", err)
	}
	cpaths := manifestLogicalPaths(mc)
	if !hasPath(cpaths, "pi/skills/claude-only/SKILL.md") || hasPath(cpaths, "pi/skills/pi-only/SKILL.md") {
		t.Fatalf("claude 清单过滤不对：%v", cpaths)
	}
}

func TestReinstallManifestRejectsUnknownBackend(t *testing.T) {
	reg, _ := newAllowListFixture(t)
	if _, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "bogus"}); err == nil {
		t.Fatalf("未知后端应报错")
	}

	root := filepath.Join(t.TempDir(), ".pi", "agent", "skills")
	writeSkill(t, root, "bad-allow", "---\nname: bad-allow\ndescription: d\nbackends: [bogus]\n---\n")
	badReg, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if _, err := BuildReinstallManifest(badReg, ReinstallOptions{Backend: "pi"}); err == nil {
		t.Fatalf("allow-list 含未知后端应报错，而不是静默跳过")
	}
	if _, err := badReg.FilterBackend("pi"); err == nil {
		t.Fatalf("FilterBackend 也应拒绝未知后端 token")
	}
}

func TestReinstallManifestSkipProject(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	writeSkill(t, filepath.Join(home, ".pi", "agent", "skills"), "global", "---\nname: global\ndescription: g\n---\n")
	writeSkill(t, filepath.Join(ws, ".pi", "skills"), "local", "---\nname: local\ndescription: l\n---\n")
	reg, err := Scan(DefaultRoots(home, ws))
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	with, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "pi"})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	pw := manifestLogicalPaths(with)
	if !hasPath(pw, ".pi/skills/local/SKILL.md") {
		t.Fatalf("默认应含项目内 skill：%v", pw)
	}

	without, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "pi", SkipProject: true})
	if err != nil {
		t.Fatalf("build skip: %v", err)
	}
	pwo := manifestLogicalPaths(without)
	if hasPath(pwo, ".pi/skills/local/SKILL.md") {
		t.Fatalf("SkipProject 时不应含项目内 skill：%v", pwo)
	}
	if !hasPath(pwo, "pi/skills/global/SKILL.md") {
		t.Fatalf("SkipProject 不应影响全局 skill：%v", pwo)
	}
}

func TestNativeSourceRestrictsBackend(t *testing.T) {
	home := t.TempDir()
	piRoot := filepath.Join(home, ".pi", "agent", "skills")
	claudeRoot := filepath.Join(home, ".claude", "skills")
	writeSkill(t, piRoot, "native-pi", "---\nname: native-pi\ndescription: p\n---\n")
	writeSkill(t, claudeRoot, "native-claude", "---\nname: native-claude\ndescription: c\n---\n")
	// 显式 allow-list 覆盖来源原生后端：pi 目录里的 skill 指定给 claude。
	writeSkill(t, piRoot, "forced", "---\nname: forced\ndescription: f\nbackends: [claude]\n---\n")

	reg, err := Scan([]Root{
		{Dir: piRoot, Source: SourceGlobalPi},
		{Dir: claudeRoot, Source: SourceGlobalClaude},
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	piM, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "pi"})
	if err != nil {
		t.Fatalf("build pi: %v", err)
	}
	paths := manifestLogicalPaths(piM)
	if !hasPath(paths, "pi/skills/native-pi/SKILL.md") {
		t.Fatalf("pi 清单应含 pi 原生 skill：%v", paths)
	}
	if hasPath(paths, "claude/skills/native-claude/SKILL.md") || hasPath(paths, "pi/skills/forced/SKILL.md") {
		t.Fatalf("pi 清单不应含 claude 原生或显式给 claude 的 skill：%v", paths)
	}

	claudeM, err := BuildReinstallManifest(reg, ReinstallOptions{Backend: "claude"})
	if err != nil {
		t.Fatalf("build claude: %v", err)
	}
	cpaths := manifestLogicalPaths(claudeM)
	if !hasPath(cpaths, "claude/skills/native-claude/SKILL.md") || !hasPath(cpaths, "pi/skills/forced/SKILL.md") {
		t.Fatalf("claude 清单应含 claude 原生 + 显式允许的 forced：%v", cpaths)
	}
	if hasPath(cpaths, "pi/skills/native-pi/SKILL.md") {
		t.Fatalf("claude 清单不应含 pi 原生 skill：%v", cpaths)
	}
}

func TestManifestRejectsUnsafeLogicalPath(t *testing.T) {
	src := filepath.Join(t.TempDir(), "f.txt")
	writeFile(t, src, "x")

	m := &ReinstallManifest{Backend: "pi"}
	bad := []string{
		"/etc/passwd",
		"../escape",
		"pi/../../x",
		"pi/../x",
		`pi\windows.txt`,
		"",
	}
	for _, p := range bad {
		if err := m.AddFile(KindSkillFile, p, src, ""); err == nil {
			t.Fatalf("逻辑路径 %q 应被拒绝", p)
		}
	}
	if len(m.Files) != 0 {
		t.Fatalf("被拒绝的条目不应进清单：%+v", m.Files)
	}

	if err := m.AddFile(KindSkillFile, "pi/skills/x/SKILL.md", src, "x"); err != nil {
		t.Fatalf("合法逻辑路径被拒绝: %v", err)
	}
	if err := m.AddFile("bogus-kind", "pi/skills/x/SKILL.md", src, "x"); err == nil {
		t.Fatalf("未知条目类型应被拒绝")
	}

	if err := m.Finalize(); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `":"/`) {
		t.Fatalf("序列化清单里出现了绝对路径：%s", raw)
	}
	if strings.Contains(string(raw), t.TempDir()) {
		t.Fatalf("序列化清单泄露了本地绝对路径：%s", raw)
	}
}
