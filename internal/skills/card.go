package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
)

// AgentSkill 是 A2A AgentCard 上 skills[] 的一项（设计 §3.4 / 研究 §4b：
// 卡是广告，不是代码）。这里刻意不含 contentHash / version / source——
// 它们进 AgentCardSkills.Metadata，卡字段保持五键。
type AgentSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
	Examples    []string `json:"examples,omitempty"`
}

// Metadata 里版本/内容 hash 的键前缀。形状：
//
//	skills.<id>.contentHash  该 skill 内容（SKILL.md + 附属文件）的 sha256
//	skills.<id>.version      该 skill 的版本（frontmatter 或 hash 前 12 位）
//	skills.<id>.source       global-pi / global-claude / project-pi / project-claude
type AgentCardSkills struct {
	// Version 是本次声明集合的整体版本：按 id 排序的 {id, contentHash}
	// 合成摘要的前 16 位。任一 skill 内容变化，卡版本即变化，客户端可据
	// 此判断是否需要重新拉取 skill 内容。
	Version  string            `json:"version"`
	Skills   []AgentSkill      `json:"skills"`
	Metadata map[string]string `json:"metadata"`
}

const agentCardSkillsDomain = "bridge-agentcard-skills-v1\n"

// CardSkillDeclarations 生成某后端的卡用 skill 声明。
// skill 内容绝不进入卡字段：卡上只有 id/name/description/tags/examples，
// 内容 hash 与版本在 metadata 中。
func CardSkillDeclarations(reg *Registry, backend string) (*AgentCardSkills, error) {
	if reg == nil {
		return nil, fmt.Errorf("skills: nil registry")
	}
	sel, err := reg.FilterBackend(backend)
	if err != nil {
		return nil, err
	}
	sort.Slice(sel, func(i, j int) bool { return sel[i].ID < sel[j].ID })

	decl := &AgentCardSkills{
		Skills:   make([]AgentSkill, 0, len(sel)),
		Metadata: make(map[string]string, len(sel)*3+1),
	}
	for _, s := range sel {
		decl.Skills = append(decl.Skills, AgentSkill{
			ID:          s.ID,
			Name:        s.Name,
			Description: s.Description,
			Tags:        s.Tags,
			Examples:    s.Examples,
		})
		decl.Metadata["skills."+s.ID+".contentHash"] = s.ContentHash
		decl.Metadata["skills."+s.ID+".version"] = s.Version
		decl.Metadata["skills."+s.ID+".source"] = string(s.Source)
	}

	h := sha256.New()
	_, _ = io.WriteString(h, agentCardSkillsDomain)
	for _, s := range sel {
		_, _ = io.WriteString(h, s.ID)
		_, _ = h.Write([]byte{0})
		_, _ = io.WriteString(h, s.ContentHash)
		_, _ = h.Write([]byte{'\n'})
	}
	decl.Version = hex.EncodeToString(h.Sum(nil))[:16]
	decl.Metadata["skills.version"] = decl.Version
	return decl, nil
}
