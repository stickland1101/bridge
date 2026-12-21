package skills

import (
	"fmt"
	"path/filepath"
	"sort"

	"github.com/stickland1101/bridge/internal/piauth"
)

// ConfigSyncKind 是“待同步配置”的条目类型。
//
// 认证三件（auth.json / models.json / settings.json）仍走 internal/piauth：
// 本包只把它们列进清单用于观测与规划，不复制、不搬运、不改 piauth.Files。
// skills/ 与 mcp.json 是本次扩围的部分，归本包产出的重装 manifest。
type ConfigSyncKind string

const (
	// ConfigSyncAuthJSON / ConfigSyncModelsJSON / ConfigSyncSettingsJSON
	// 与 piauth.Files 一一对应，Owner 恒为 piauth。
	ConfigSyncAuthJSON     ConfigSyncKind = "auth.json"
	ConfigSyncModelsJSON   ConfigSyncKind = "models.json"
	ConfigSyncSettingsJSON ConfigSyncKind = "settings.json"
	// ConfigSyncSkills 是一个 skill 目录（SKILL.md + 附属文件）。
	ConfigSyncSkills ConfigSyncKind = "skills"
	// ConfigSyncMCP 是 mcp.json。
	ConfigSyncMCP ConfigSyncKind = "mcp.json"
)

// SyncOwner 标明谁真正执行同步。
type SyncOwner string

const (
	// OwnerPiauth：internal/piauth 在建会话前同步认证三件。
	OwnerPiauth SyncOwner = "piauth"
	// OwnerSkillsRegistry：本包生成清单，由预同步/重装流程消费。
	OwnerSkillsRegistry SyncOwner = "skills-registry"
)

// ConfigSyncItem 是待同步配置清单的一项。LogicalPath 永不绝对。
//
// SHA256 对 piauth 三件可能为空：piauth 读控制面 ~/.pi/agent 下的文件，
// 本包不承担读取职责；调用方给了 AgentConfigDir 时才补算。
type ConfigSyncItem struct {
	Kind        ConfigSyncKind `json:"kind"`
	LogicalPath string         `json:"logicalPath"`
	SHA256      string         `json:"sha256,omitempty"`
	Owner       SyncOwner      `json:"owner"`
	Note        string         `json:"note,omitempty"`
}

// ConfigSyncOptions 控制待同步清单生成。
type ConfigSyncOptions struct {
	// Backend 是目标后端短名。
	Backend string
	// MCPConfigPath 是本地 mcp.json 绝对路径；空表示未配置。
	MCPConfigPath string
	// AgentConfigDir 是控制面 Pi 配置目录（通常是 ~/.pi/agent）。设置后
	// 为 piauth 三件补算内容 hash；空则 SHA256 留空。
	AgentConfigDir string
	// SkipProject 同 ReinstallOptions.SkipProject。
	SkipProject bool
}

// PendingConfigSync 生成某后端“待同步配置”清单：认证三件（piauth 负责）
// + skills（本包负责）+ mcp.json（本包负责）。
//
// 认证三件的条目只做登记与说明，实际同步仍在 internal/piauth.Sync；
// 这里绝不读写 piauth 的同步逻辑，也不改其 Files 变量。
func PendingConfigSync(reg *Registry, opt ConfigSyncOptions) ([]ConfigSyncItem, error) {
	if reg == nil {
		return nil, fmt.Errorf("skills: nil registry")
	}
	sel, err := reg.FilterBackend(opt.Backend)
	if err != nil {
		return nil, err
	}

	const authNote = "由 internal/piauth 同步（piauth.Files），注册表只登记不搬运"
	items := make([]ConfigSyncItem, 0, len(piauth.Files)+len(sel)+1)
	for _, name := range piauth.Files {
		item := ConfigSyncItem{
			Kind:        ConfigSyncKind(name),
			LogicalPath: "pi/" + name,
			Owner:       OwnerPiauth,
			Note:        authNote,
		}
		if opt.AgentConfigDir != "" {
			if sum, _, err := hashLocalFile(filepath.Join(opt.AgentConfigDir, name)); err == nil {
				item.SHA256 = sum
			}
		}
		items = append(items, item)
	}

	for _, s := range sel {
		if opt.SkipProject && s.Source.IsProject() {
			continue
		}
		items = append(items, ConfigSyncItem{
			Kind:        ConfigSyncSkills,
			LogicalPath: s.Source.InstallPrefix() + "/" + s.DirName,
			SHA256:      s.ContentHash,
			Owner:       OwnerSkillsRegistry,
			Note:        "skill 目录内容 hash（SKILL.md + 附属文件）",
		})
	}

	if opt.MCPConfigPath != "" {
		sum, _, err := hashLocalFile(opt.MCPConfigPath)
		if err != nil {
			return nil, err
		}
		items = append(items, ConfigSyncItem{
			Kind:        ConfigSyncMCP,
			LogicalPath: MCPConfigLogicalPath,
			SHA256:      sum,
			Owner:       OwnerSkillsRegistry,
		})
	}

	for i, it := range items {
		if err := ValidateLogicalPath(it.LogicalPath); err != nil {
			return nil, fmt.Errorf("skills: 待同步清单第 %d 项: %w", i, err)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Owner != items[j].Owner {
			return items[i].Owner < items[j].Owner
		}
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		return items[i].LogicalPath < items[j].LogicalPath
	})
	return items, nil
}
