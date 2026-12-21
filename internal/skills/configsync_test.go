package skills

import (
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/piauth"
)

func TestPendingConfigSync(t *testing.T) {
	reg, mcp := newAllowListFixture(t)

	agentDir := t.TempDir()
	writeFile(t, filepath.Join(agentDir, "auth.json"), `{"token":"t"}`)
	writeFile(t, filepath.Join(agentDir, "models.json"), `{"models":[]}`)
	writeFile(t, filepath.Join(agentDir, "settings.json"), `{}`)

	items, err := PendingConfigSync(reg, ConfigSyncOptions{
		Backend:        "pi",
		MCPConfigPath:  mcp,
		AgentConfigDir: agentDir,
	})
	if err != nil {
		t.Fatalf("PendingConfigSync: %v", err)
	}

	var authCount int
	var sawSkillsAny, sawMCP bool
	for _, it := range items {
		if err := ValidateLogicalPath(it.LogicalPath); err != nil {
			t.Fatalf("待同步清单逻辑路径非法: %v", err)
		}
		switch it.Owner {
		case OwnerPiauth:
			authCount++
			matched := false
			for _, name := range piauth.Files {
				if string(it.Kind) == name && it.LogicalPath == "pi/"+name {
					matched = true
				}
			}
			if !matched {
				t.Fatalf("piauth 条目应来自 piauth.Files：%+v", it)
			}
			if len(it.SHA256) != 64 {
				t.Fatalf("给了 AgentConfigDir 时 piauth 条目应带内容 hash：%+v", it)
			}
		case OwnerSkillsRegistry:
			switch it.Kind {
			case ConfigSyncSkills:
				if it.LogicalPath == "pi/skills/any" {
					sawSkillsAny = true
					if it.SHA256 != findSkill(t, reg, "any").ContentHash {
						t.Fatalf("skill 条目 hash 应等于注册表 contentHash")
					}
				}
				if it.LogicalPath == "pi/skills/claude-only" {
					t.Fatalf("pi 的待同步清单不应含 claude-only")
				}
			case ConfigSyncMCP:
				sawMCP = true
				if it.LogicalPath != MCPConfigLogicalPath {
					t.Fatalf("mcp 逻辑路径 = %q", it.LogicalPath)
				}
				if len(it.SHA256) != 64 {
					t.Fatalf("mcp 条目缺 hash")
				}
			}
		default:
			t.Fatalf("未知 owner: %+v", it)
		}
	}

	if authCount != len(piauth.Files) {
		t.Fatalf("piauth 条目 = %d，想要 %d（auth.json/models.json/settings.json 仍走 piauth）",
			authCount, len(piauth.Files))
	}
	if !sawSkillsAny || !sawMCP {
		t.Fatalf("缺 skills/mcp 条目：sawSkillsAny=%v sawMCP=%v", sawSkillsAny, sawMCP)
	}

	if _, err := PendingConfigSync(reg, ConfigSyncOptions{Backend: "bogus"}); err == nil {
		t.Fatalf("未知后端应报错")
	}
}

func TestPendingConfigSyncSkipProject(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	writeSkill(t, filepath.Join(home, ".pi", "agent", "skills"), "global", "---\nname: global\ndescription: g\n---\n")
	writeSkill(t, filepath.Join(ws, ".pi", "skills"), "local", "---\nname: local\ndescription: l\n---\n")
	reg, err := Scan(DefaultRoots(home, ws))
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	items, err := PendingConfigSync(reg, ConfigSyncOptions{Backend: "pi", SkipProject: true})
	if err != nil {
		t.Fatalf("PendingConfigSync: %v", err)
	}
	for _, it := range items {
		if it.Kind == ConfigSyncSkills && it.LogicalPath == ".pi/skills/local" {
			t.Fatalf("SkipProject 时不应含项目内 skill：%+v", items)
		}
	}
}
