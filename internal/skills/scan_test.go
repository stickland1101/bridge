package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/archive"
)

// writeFile 建目录并写文件。
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// writeSkill 在 root/<dir>/SKILL.md 写一个 skill。
func writeSkill(t *testing.T, root, dir, content string) string {
	t.Helper()
	p := filepath.Join(root, dir, "SKILL.md")
	writeFile(t, p, content)
	return filepath.Join(root, dir)
}

func findSkill(t *testing.T, reg *Registry, id string) Skill {
	t.Helper()
	for _, s := range reg.Skills {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("注册表里没有 id=%q（现有：%v）", id, skillIDs(reg))
	return Skill{}
}

func skillIDs(reg *Registry) []string {
	ids := make([]string, 0, len(reg.Skills))
	for _, s := range reg.Skills {
		ids = append(ids, string(s.Source)+"/"+s.ID)
	}
	return ids
}

func TestScanFromDirectories(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	piGlobal := filepath.Join(home, ".pi", "agent", "skills")
	claudeGlobal := filepath.Join(home, ".claude", "skills")
	piProject := filepath.Join(ws, ".pi", "skills")
	claudeProject := filepath.Join(ws, ".claude", "skills")

	writeSkill(t, piGlobal, "pdf-tools", `---
name: PDF Tools
description: Extract text and tables from PDF files.
tags: [pdf, extract]
examples: ["extract the invoice totals", "summarize this paper"]
version: "1.2.0"
backends: [pi, claude]
---
# PDF Tools

Body.
`)
	writeFile(t, filepath.Join(piGlobal, "pdf-tools", "scripts", "run.sh"), "#!/bin/sh\necho hi\n")

	writeSkill(t, claudeGlobal, "review", `# Code Review

Review a diff and report only blocking issues.
`)

	writeSkill(t, piProject, "colab-task", `---
name: colab-task
description: Run heavy jobs on Colab.
---
`)
	writeSkill(t, claudeProject, "colab-task", `---
name: colab-task
description: Run heavy jobs on Colab.
---
`)

	roots := DefaultRoots(home, ws)
	roots = append(roots, Root{Dir: filepath.Join(home, ".pi", "agent", "no-such-skills"), Source: SourceGlobalPi})

	reg, err := Scan(roots)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(reg.Skills) != 4 {
		t.Fatalf("skill 数 = %d，想要 4：%v", len(reg.Skills), skillIDs(reg))
	}
	if len(reg.MissingRoots) != 1 {
		t.Fatalf("MissingRoots = %v，想要 1 个", reg.MissingRoots)
	}
	if len(reg.ScannedRoots) != 4 {
		t.Fatalf("ScannedRoots = %v，想要 4 个", reg.ScannedRoots)
	}

	pdf := findSkill(t, reg, "pdf-tools")
	if pdf.Name != "PDF Tools" || pdf.Description != "Extract text and tables from PDF files." {
		t.Fatalf("pdf frontmatter 未解析：name=%q desc=%q", pdf.Name, pdf.Description)
	}
	if got := strings.Join(pdf.Tags, ","); got != "pdf,extract" {
		t.Fatalf("tags = %q", got)
	}
	if len(pdf.Examples) != 2 || pdf.Examples[1] != "summarize this paper" {
		t.Fatalf("examples = %v", pdf.Examples)
	}
	if pdf.Version != "1.2.0" {
		t.Fatalf("version = %q", pdf.Version)
	}
	if len(pdf.BackendAllowList) != 2 || pdf.BackendAllowList[0] != "pi" {
		t.Fatalf("allowList = %v", pdf.BackendAllowList)
	}
	if len(pdf.ContentHash) != 64 {
		t.Fatalf("contentHash 不是 64 位 hex: %q", pdf.ContentHash)
	}
	if len(pdf.Files) != 2 {
		t.Fatalf("pdf files = %d，想要 SKILL.md + scripts/run.sh：%v", len(pdf.Files), pdf.Files)
	}
	for _, f := range pdf.Files {
		if !strings.HasPrefix(f.LogicalPath, "pi/skills/pdf-tools/") {
			t.Fatalf("全局 pi skill 的逻辑路径前缀不对: %s", f.LogicalPath)
		}
		if filepath.IsAbs(f.LogicalPath) {
			t.Fatalf("逻辑路径不能是绝对路径: %s", f.LogicalPath)
		}
	}

	review := findSkill(t, reg, "review")
	if review.Name != "Code Review" {
		t.Fatalf("无 frontmatter 时 name 应取首个 # 标题，得到 %q", review.Name)
	}
	if review.Description != "Review a diff and report only blocking issues." {
		t.Fatalf("无 frontmatter 时 description 应取首段，得到 %q", review.Description)
	}
	if review.Version != review.ContentHash[:12] {
		t.Fatalf("无 version 时应回退为 hash 前 12 位：version=%q hash=%q", review.Version, review.ContentHash)
	}
	if review.Source != SourceGlobalClaude {
		t.Fatalf("source = %q", review.Source)
	}

	var projectSkills []Skill
	for _, s := range reg.Skills {
		if s.Source.IsProject() {
			projectSkills = append(projectSkills, s)
		}
	}
	if len(projectSkills) != 2 {
		t.Fatalf("项目内 skill = %d，想要 2：%v", len(projectSkills), skillIDs(reg))
	}
	if projectSkills[0].ID == projectSkills[1].ID {
		t.Fatalf("同名跨来源 skill 的 id 应去重：%q", projectSkills[0].ID)
	}
}

func TestProjectSkillLogicalPathIsWorkspaceRelative(t *testing.T) {
	ws := t.TempDir()
	root := filepath.Join(ws, ".pi", "skills")
	writeSkill(t, root, "colab-heavy-task", "---\nname: colab-heavy-task\ndescription: d\n---\n")

	reg, err := Scan([]Root{{Dir: root, Source: SourceProjectPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(reg.Skills) != 1 {
		t.Fatalf("skills = %d", len(reg.Skills))
	}
	s := reg.Skills[0]
	for _, f := range s.Files {
		rel, err := filepath.Rel(ws, f.LocalPath)
		if err != nil {
			t.Fatalf("rel: %v", err)
		}
		if want := filepath.ToSlash(rel); f.LogicalPath != want {
			t.Fatalf("项目内 skill 逻辑路径 %q 应等于工作区相对路径 %q", f.LogicalPath, want)
		}
	}
	if !strings.HasSuffix(s.Files[0].LogicalPath, ".pi/skills/colab-heavy-task/SKILL.md") {
		t.Fatalf("逻辑路径 = %q", s.Files[0].LogicalPath)
	}

	// .pi / .claude 必须在打包排除表之外，项目内 skill 才能随工作区 tar 走。
	for _, skip := range []string{".pi", ".claude"} {
		if _, bad := archive.SkipDirs[skip]; bad {
			t.Fatalf("archive.SkipDirs 不能排除 %q，否则项目内 skill 不随 tar 走", skip)
		}
	}
}

// 真实 SKILL.md 常带未加引号的 "Examples: ..."（冒号+空格），严格 YAML 会
// 报 mapping values are not allowed；扫描必须退回逐行解析而不是整份失败。
func TestFrontmatterLenientFallback(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".pi", "agent", "skills")
	writeSkill(t, root, "colab-heavy-task", `---
name: colab-heavy-task
description: Use when a task needs more than about 100 MB of memory. Examples: go test/build, npm installs.
tags: [colab, heavy]
backends: pi, claude
---
`)
	reg, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("宽松解析失败: %v", err)
	}
	if len(reg.Skills) != 1 {
		t.Fatalf("skills = %d", len(reg.Skills))
	}
	s := reg.Skills[0]
	if s.Name != "colab-heavy-task" {
		t.Fatalf("name = %q", s.Name)
	}
	if !strings.Contains(s.Description, "Examples: go test/build") {
		t.Fatalf("description 丢了冒号后的文本：%q", s.Description)
	}
	if len(s.Tags) != 2 || len(s.BackendAllowList) != 2 || s.BackendAllowList[1] != "claude" {
		t.Fatalf("tags=%v allow=%v", s.Tags, s.BackendAllowList)
	}
}

func TestContentHashChangeDetected(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".pi", "agent", "skills")
	dir := writeSkill(t, root, "alpha", "---\nname: alpha\ndescription: d\n---\n")
	writeFile(t, filepath.Join(dir, "scripts", "run.sh"), "echo one\n")

	reg1, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if diff := reg1.Diff(reg1); len(diff) != 0 {
		t.Fatalf("自比较不应有变化：%v", diff)
	}

	writeFile(t, filepath.Join(dir, "scripts", "run.sh"), "echo two\n")
	reg2, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	before := reg1.Skills[0]
	after := reg2.Skills[0]
	if before.ContentHash == after.ContentHash {
		t.Fatalf("改一个附属文件内容后 contentHash 应该变化：%q", before.ContentHash)
	}

	diff := reg2.Diff(reg1)
	if len(diff) != 1 || diff[0].Kind != ChangeChanged || diff[0].ID != "alpha" {
		t.Fatalf("diff = %+v", diff)
	}
	if diff[0].Before.ContentHash == diff[0].After.ContentHash {
		t.Fatalf("diff 前后 hash 相同")
	}

	writeSkill(t, root, "beta", "---\nname: beta\ndescription: d\n---\n")
	reg3, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	diff = reg3.Diff(reg2)
	if len(diff) != 1 || diff[0].Kind != ChangeAdded || diff[0].ID != "beta" {
		t.Fatalf("新增 skill 的 diff = %+v", diff)
	}

	if err := os.RemoveAll(filepath.Join(root, "beta")); err != nil {
		t.Fatal(err)
	}
	reg4, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	diff = reg4.Diff(reg3)
	if len(diff) != 1 || diff[0].Kind != ChangeRemoved || diff[0].ID != "beta" {
		t.Fatalf("删除 skill 的 diff = %+v", diff)
	}
}

// TestScanFollowsSymlinkedSkillDirs：codeg 把 skill 存在 ~/.codeg/skills，
// 再软链进 Pi/Claude 全局目录。Scan 必须跟随链接，否则链接 skill 在注册表、
// 重装 manifest 里全部隐身（2026-11-28 实测：4 个链接 skill 被漏扫）。
func TestScanFollowsSymlinkedSkillDirs(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".codeg", "skills")
	piGlobal := filepath.Join(home, ".pi", "agent", "skills")

	writeSkill(t, piGlobal, "real-one", "# Real One\n\nBody.\n")
	writeSkill(t, store, "linked-one", "# Linked One\n\nBody.\n")
	writeFile(t, filepath.Join(store, "linked-one", "extra.md"), "extra\n")
	if err := os.Symlink(filepath.Join(store, "linked-one"), filepath.Join(piGlobal, "linked-one")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	// 坏链接（指向不存在的目录）：静默跳过，不让 Scan 报错。
	if err := os.Symlink(filepath.Join(store, "no-such"), filepath.Join(piGlobal, "broken-link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	reg, err := Scan([]Root{{Dir: piGlobal, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(reg.Skills) != 2 {
		t.Fatalf("skill 数 = %d，想要 2：%v", len(reg.Skills), skillIDs(reg))
	}
	linked := findSkill(t, reg, "linked-one")
	if len(linked.Files) != 2 {
		t.Fatalf("linked-one 文件数 = %d，想要 2（SKILL.md + extra.md）：%v", len(linked.Files), linked.Files)
	}
	if linked.Dir != filepath.Join(piGlobal, "linked-one") {
		t.Fatalf("linked-one Dir = %q，想要链接路径本身（安装落点是链接位置）", linked.Dir)
	}

	// 链接 skill 的 hash 必须与同内容真实目录一致（不是空内容 hash）。
	piGlobal2 := filepath.Join(home, ".pi2", "skills")
	writeSkill(t, piGlobal2, "linked-one", "# Linked One\n\nBody.\n")
	writeFile(t, filepath.Join(piGlobal2, "linked-one", "extra.md"), "extra\n")
	reg2, err := Scan([]Root{{Dir: piGlobal2, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan2: %v", err)
	}
	if got := findSkill(t, reg2, "linked-one").ContentHash; got != linked.ContentHash {
		t.Fatalf("链接 skill hash %q 与同内容真实目录 %q 不一致", linked.ContentHash, got)
	}
}
