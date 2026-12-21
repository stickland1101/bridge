package skills

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestCardSkillDeclarations(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".pi", "agent", "skills")
	writeSkill(t, root, "annotate", `---
name: Annotate
description: Add inline review comments.
tags: [review, comments]
examples: ["review this diff"]
backends: [pi]
---
`)
	writeSkill(t, root, "claude-only", "---\nname: claude-only\ndescription: c\nbackends: [claude]\n---\n")
	writeSkill(t, root, "any", "---\nname: any\ndescription: a\n---\n")

	reg, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	card, err := CardSkillDeclarations(reg, "pi")
	if err != nil {
		t.Fatalf("CardSkillDeclarations: %v", err)
	}
	if len(card.Skills) != 2 {
		t.Fatalf("pi 卡应含 2 个 skill（annotate/any），得到 %d", len(card.Skills))
	}

	// skills[] 只放五键广告字段，绝不出现内容/版本/hash 字段。
	for _, s := range card.Skills {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"contentHash", "version", "source", "files", "backendAllowList"} {
			if _, bad := keys[banned]; bad {
				t.Fatalf("卡 skill 字段不应含 %q：%s", banned, raw)
			}
		}
	}

	annotate := findSkill(t, reg, "annotate")
	if card.Metadata["skills.annotate.contentHash"] != annotate.ContentHash {
		t.Fatalf("metadata 缺 contentHash：%v", card.Metadata)
	}
	if card.Metadata["skills.annotate.version"] != annotate.Version {
		t.Fatalf("metadata 缺 version：%v", card.Metadata)
	}
	if card.Metadata["skills.annotate.source"] != string(SourceGlobalPi) {
		t.Fatalf("metadata 缺 source：%v", card.Metadata)
	}
	if len(card.Version) != 16 {
		t.Fatalf("卡版本 = %q，想要 16 位", card.Version)
	}
	if card.Metadata["skills.version"] != card.Version {
		t.Fatalf("metadata skills.version 应与 Version 一致")
	}

	if _, err := CardSkillDeclarations(reg, "bogus"); err == nil {
		t.Fatalf("未知后端应报错")
	}

	// 内容变化 → 卡版本变化，客户端可据版本判断需重新拉 skill 内容。
	writeFile(t, filepath.Join(root, "annotate", "SKILL.md"), `---
name: Annotate
description: Add inline review comments (v2).
backends: [pi]
---
`)
	reg2, err := Scan([]Root{{Dir: root, Source: SourceGlobalPi}})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	card2, err := CardSkillDeclarations(reg2, "pi")
	if err != nil {
		t.Fatalf("CardSkillDeclarations: %v", err)
	}
	if card2.Version == card.Version {
		t.Fatalf("skill 内容变化后卡版本应变化（%s）", card.Version)
	}
}
