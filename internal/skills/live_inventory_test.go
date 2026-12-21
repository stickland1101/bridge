package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// liveInventory 是 testdata/live-inventory.json 的形态：以实测为准的全局
// skill 清单（C5）。dir_names 是磁盘目录名；数量是硬指标（Pi 19 / Claude 7）。
type liveInventory struct {
	GlobalPi     liveInventoryRoot `json:"global-pi"`
	GlobalClaude liveInventoryRoot `json:"global-claude"`
}

type liveInventoryRoot struct {
	Count    int      `json:"count"`
	DirNames []string `json:"dir_names"`
}

func loadLiveInventory(t *testing.T) liveInventory {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "live-inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inv liveInventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatal(err)
	}
	return inv
}

func sortedDirNames(skills []Skill) []string {
	out := make([]string, 0, len(skills))
	for _, s := range skills {
		out = append(out, s.DirName)
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestLiveGlobalSkillsInventory 以实测清单核对控制面全局 skill 目录。
// 无全局目录的环境（CI/离线）直接 skip；在控制面跑时，任何一项 skill 的
// 增减、改名都会让测试失败并打出差异——轮转丢 skill 时第一时间发现。
func TestLiveGlobalSkillsInventory(t *testing.T) {
	inv := loadLiveInventory(t)
	if len(inv.GlobalPi.DirNames) != inv.GlobalPi.Count || len(inv.GlobalClaude.DirNames) != inv.GlobalClaude.Count {
		t.Fatalf("golden 自身不一致：pi %d/%d，claude %d/%d",
			len(inv.GlobalPi.DirNames), inv.GlobalPi.Count,
			len(inv.GlobalClaude.DirNames), inv.GlobalClaude.Count)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("无 HOME：%v", err)
	}
	piRoot := filepath.Join(home, ".pi", "agent", "skills")
	claudeRoot := filepath.Join(home, ".claude", "skills")
	if _, err := os.Stat(piRoot); err != nil {
		t.Skipf("无 Pi 全局 skill 目录 %s（非控制面环境）", piRoot)
	}
	if _, err := os.Stat(claudeRoot); err != nil {
		t.Skipf("无 Claude 全局 skill 目录 %s（非控制面环境）", claudeRoot)
	}

	reg, err := Scan([]Root{
		{Dir: piRoot, Source: SourceGlobalPi},
		{Dir: claudeRoot, Source: SourceGlobalClaude},
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	bySource := map[SourceType][]Skill{}
	for _, s := range reg.Skills {
		bySource[s.Source] = append(bySource[s.Source], s)
	}

	for _, tc := range []struct {
		source SourceType
		want   liveInventoryRoot
	}{
		{SourceGlobalPi, inv.GlobalPi},
		{SourceGlobalClaude, inv.GlobalClaude},
	} {
		got := sortedDirNames(bySource[tc.source])
		want := append([]string(nil), tc.want.DirNames...)
		sort.Strings(want)
		if len(got) != tc.want.Count {
			t.Errorf("%s skill 数 = %d，想要 %d：%v", tc.source, len(got), tc.want.Count, got)
		}
		if !equalStrings(got, want) {
			t.Errorf("%s 清单不一致：\n  实测：%v\n  清单：%v", tc.source, got, want)
		}
	}

	// 别名钉死：test-driven-development-copy 目录的卡 id 就是目录名
	// （Scan 用 DirName 做 id，frontmatter name 只用于展示），
	// 而 Name 是 frontmatter 里的 test-driven-development。
	// 若有人改了其中任一，卡 id/展示名会变，这里第一时间发现。
	for _, s := range bySource[SourceGlobalPi] {
		if s.DirName == "test-driven-development-copy" {
			if s.ID != "test-driven-development-copy" {
				t.Errorf("test-driven-development-copy 的 id = %q，想要 %q（目录名）", s.ID, "test-driven-development-copy")
			}
			if s.Name != "test-driven-development" {
				t.Errorf("test-driven-development-copy 的 name = %q，想要 %q（frontmatter）", s.Name, "test-driven-development")
			}
		}
	}
}
