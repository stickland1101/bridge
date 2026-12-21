package skills

import (
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// BackendConfig 抄 CrewAI Agent 的三字段形状：skills / mcps / a2a。
// 这是每个后端的“能力引用”配置，不是注册表本身——注册表是扫描结果，
// 这里是人工/生成的期望态（Path|Skill|str 三态 + MCP server#tool 过滤 +
// 远端 A2A 端点）。
//
// 作用边界：本包只提供类型与解析，不实现 reconcile；谁读这份配置、
// 如何与注册表对账由调用方决定。
type BackendConfig struct {
	Skills []SkillRef `yaml:"skills" json:"skills"`
	MCPs   []MCPRef   `yaml:"mcps" json:"mcps"`
	A2A    A2AConfig  `yaml:"a2a" json:"a2a"`
}

// SkillRefKind 是 CrewAI `skills: list[Path|Skill|str]` 的三态。
type SkillRefKind string

const (
	// RefPath 是文件系统路径（项目内或全局目录）。
	RefPath SkillRefKind = "path"
	// RefSkill 是注册表引用（@org/name）。
	RefSkill SkillRefKind = "skill"
	// RefName 是裸名字，按名字在注册表里查。
	RefName SkillRefKind = "name"
)

// SkillRef 是一个 skill 引用。YAML/JSON 里是字符串，按前缀解析：
//
//	path:./skills/foo      → RefPath
//	skill:@acme/pdf        → RefSkill
//	@acme/pdf              → RefSkill（CrewAI 风格直接写 @org/name）
//	colab-heavy-task       → RefName
type SkillRef struct {
	Kind  SkillRefKind `yaml:"kind" json:"kind"`
	Value string       `yaml:"value" json:"value"`
}

// ParseSkillRef 解析字符串形式的 skill 引用。
func ParseSkillRef(s string) SkillRef {
	v := strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(v, "path:"):
		return SkillRef{Kind: RefPath, Value: strings.TrimSpace(strings.TrimPrefix(v, "path:"))}
	case strings.HasPrefix(v, "skill:"):
		return SkillRef{Kind: RefSkill, Value: strings.TrimSpace(strings.TrimPrefix(v, "skill:"))}
	case strings.HasPrefix(v, "@"):
		return SkillRef{Kind: RefSkill, Value: v}
	default:
		return SkillRef{Kind: RefName, Value: v}
	}
}

// String 还原成配置里的字符串形式。
func (s SkillRef) String() string {
	switch s.Kind {
	case RefPath:
		return "path:" + s.Value
	case RefSkill:
		if strings.HasPrefix(s.Value, "@") {
			return s.Value
		}
		return "skill:" + s.Value
	default:
		return s.Value
	}
}

// Validate 校验三态取值非空。
func (s SkillRef) Validate() error {
	if strings.TrimSpace(s.Value) == "" {
		return fmt.Errorf("skills: 空 skill 引用")
	}
	switch s.Kind {
	case RefPath, RefSkill, RefName:
		return nil
	default:
		return fmt.Errorf("skills: 未知 skill 引用类型 %q", s.Kind)
	}
}

// UnmarshalJSON 接受字符串（不接受对象，保持与 CrewAI 配置文本一致）。
func (s *SkillRef) UnmarshalJSON(b []byte) error {
	var str string
	if err := json.Unmarshal(b, &str); err != nil {
		return fmt.Errorf("skills: skill 引用必须是字符串: %w", err)
	}
	*s = ParseSkillRef(str)
	return nil
}

// MarshalJSON 输出字符串形式。
func (s SkillRef) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }

// UnmarshalYAML 接受标量字符串。
func (s *SkillRef) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind != yaml.ScalarNode {
		return fmt.Errorf("skills: skill 引用必须是标量字符串（第 %d 行）", v.Line)
	}
	var str string
	if err := v.Decode(&str); err != nil {
		return err
	}
	*s = ParseSkillRef(str)
	return nil
}

// MarshalYAML 输出字符串形式。
func (s SkillRef) MarshalYAML() (any, error) { return s.String(), nil }

// MCPRef 对应 CrewAI mcps 的 "server#tool" 过滤：Server 必填，Tool 为空
// 表示该 server 的全部工具。
type MCPRef struct {
	Server string `yaml:"server" json:"server"`
	Tool   string `yaml:"tool,omitempty" json:"tool,omitempty"`
}

// ParseMCPRef 解析 "server" 或 "server#tool"。
func ParseMCPRef(s string) MCPRef {
	v := strings.TrimSpace(s)
	if i := strings.IndexByte(v, '#'); i >= 0 {
		return MCPRef{Server: strings.TrimSpace(v[:i]), Tool: strings.TrimSpace(v[i+1:])}
	}
	return MCPRef{Server: v}
}

// String 还原成 "server#tool" 形式。
func (m MCPRef) String() string {
	if m.Tool == "" {
		return m.Server
	}
	return m.Server + "#" + m.Tool
}

// UnmarshalJSON 接受 "server#tool" 字符串。
func (m *MCPRef) UnmarshalJSON(b []byte) error {
	var str string
	if err := json.Unmarshal(b, &str); err != nil {
		return fmt.Errorf("skills: mcp 引用必须是字符串: %w", err)
	}
	*m = ParseMCPRef(str)
	return nil
}

// MarshalJSON 输出字符串形式。
func (m MCPRef) MarshalJSON() ([]byte, error) { return json.Marshal(m.String()) }

// UnmarshalYAML 接受标量字符串。
func (m *MCPRef) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind != yaml.ScalarNode {
		return fmt.Errorf("skills: mcp 引用必须是标量字符串（第 %d 行）", v.Line)
	}
	var str string
	if err := v.Decode(&str); err != nil {
		return err
	}
	*m = ParseMCPRef(str)
	return nil
}

// MarshalYAML 输出字符串形式。
func (m MCPRef) MarshalYAML() (any, error) { return m.String(), nil }

// A2AConfig 是对远端 A2A 端点的引用。TokenEnv 是放认证 token 的环境
// 变量名——密钥值本身绝不写进配置（抄 bridge 现有 spec 的做法）。
type A2AConfig struct {
	Endpoint string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	TokenEnv string `yaml:"tokenEnv,omitempty" json:"tokenEnv,omitempty"`
}

// Validate 校验 skill/mcp 引用。a2a 全部为空视为未配置，合法。
func (c BackendConfig) Validate() error {
	for i, s := range c.Skills {
		if err := s.Validate(); err != nil {
			return fmt.Errorf("skills: 第 %d 个 skill 引用: %w", i, err)
		}
	}
	for i, m := range c.MCPs {
		if strings.TrimSpace(m.Server) == "" {
			return fmt.Errorf("skills: 第 %d 个 mcp 引用为空 server", i)
		}
	}
	return nil
}
