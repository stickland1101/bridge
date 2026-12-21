package skills

import (
	"encoding/json"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBackendConfigCrewAIShape(t *testing.T) {
	const doc = `
skills:
  - path:./skills/foo
  - skill:@acme/pdf
  - "@acme/doc"
  - colab-heavy-task
mcps:
  - filesystem
  - github#create_issue
a2a:
  endpoint: https://bridge.example/a2a
  tokenEnv: BRIDGE_A2A_TOKEN
`
	var cfg BackendConfig
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatalf("yaml: %v", err)
	}
	if len(cfg.Skills) != 4 {
		t.Fatalf("skills = %d", len(cfg.Skills))
	}
	wantRefs := []SkillRef{
		{Kind: RefPath, Value: "./skills/foo"},
		{Kind: RefSkill, Value: "@acme/pdf"},
		{Kind: RefSkill, Value: "@acme/doc"},
		{Kind: RefName, Value: "colab-heavy-task"},
	}
	if !reflect.DeepEqual(cfg.Skills, wantRefs) {
		t.Fatalf("skills 解析 = %+v，想要 %+v", cfg.Skills, wantRefs)
	}
	if len(cfg.MCPs) != 2 || cfg.MCPs[0] != (MCPRef{Server: "filesystem"}) ||
		cfg.MCPs[1] != (MCPRef{Server: "github", Tool: "create_issue"}) {
		t.Fatalf("mcps 解析 = %+v", cfg.MCPs)
	}
	if cfg.A2A.Endpoint != "https://bridge.example/a2a" || cfg.A2A.TokenEnv != "BRIDGE_A2A_TOKEN" {
		t.Fatalf("a2a 解析 = %+v", cfg.A2A)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	// JSON 往返保持三态与 server#tool。
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var back BackendConfig
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !reflect.DeepEqual(back, cfg) {
		t.Fatalf("JSON 往返不一致：%+v vs %+v", back, cfg)
	}

	// YAML 里仍是字符串，不是对象。
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Skills []any `yaml:"skills"`
		MCPs   []any `yaml:"mcps"`
		A2A    any   `yaml:"a2a"`
	}
	if err := yaml.Unmarshal(out, &probe); err != nil {
		t.Fatalf("yaml round-trip: %v\n%s", err, out)
	}
	for _, v := range append(probe.Skills, probe.MCPs...) {
		if _, ok := v.(string); !ok {
			t.Fatalf("skills/mcps 应序列化为字符串：%#v\n%s", v, out)
		}
	}
}

func TestSkillRefAndMCPRefEdgeCases(t *testing.T) {
	if r := ParseSkillRef(""); r.Validate() == nil {
		t.Fatalf("空引用应校验失败")
	}
	if r := ParseSkillRef("path:"); r.Validate() == nil {
		t.Fatalf("空 path 引用应校验失败")
	}
	if (SkillRef{Kind: "weird", Value: "x"}).Validate() == nil {
		t.Fatalf("未知类型应校验失败")
	}
	if r := ParseSkillRef("path:./a"); r.String() != "path:./a" {
		t.Fatalf("String = %q", r.String())
	}
	if r := ParseSkillRef("@acme/x"); r.String() != "@acme/x" || r.Kind != RefSkill {
		t.Fatalf("@ 前缀应视为 skill 引用：%+v / %q", r, r.String())
	}

	if m := ParseMCPRef("github#create_issue"); m.Server != "github" || m.Tool != "create_issue" {
		t.Fatalf("MCPRef = %+v", m)
	}
	if m := (MCPRef{Server: "github"}); m.String() != "github" {
		t.Fatalf("MCPRef.String = %q", m.String())
	}
	if err := (BackendConfig{MCPs: []MCPRef{{Server: ""}}}).Validate(); err == nil {
		t.Fatalf("空 server 应校验失败")
	}
}
