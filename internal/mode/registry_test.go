package mode

import "testing"

func TestLookupCanonicalAndAliases(t *testing.T) {
	cases := []struct {
		agent    string
		wantID   string
		wantSet  SetMethod
		wantNeed bool
	}{
		{"claude", "bypassPermissions", SetACP, true},
		{"custom:claude-remote", "bypassPermissions", SetACP, true},
		{"command_code", "bypass", SetACP, true},
		{"command-code-remote", "bypass", SetACP, true},
		{"pi", "", SetNone, false},
		{"custom:pi-remote", "", SetNone, false},
		{"qoder-cn-remote", "yolo", SetACP, true},
		{"qoder", "yolo", SetACP, true},
		{"CodeBuddy", "bypassPermissions", SetCLIFlag, false},
		{"antigravity", "yolo", SetACP, true},
	}
	for _, c := range cases {
		s, ok := Lookup(c.agent)
		if !ok {
			t.Fatalf("Lookup(%q) 未命中", c.agent)
		}
		if s.ModeID != c.wantID || s.SetMethod != c.wantSet || s.NeedsSetMode != c.wantNeed {
			t.Fatalf("Lookup(%q) = {mode=%q set=%q need=%v}，期望 {mode=%q set=%q need=%v}",
				c.agent, s.ModeID, s.SetMethod, s.NeedsSetMode, c.wantID, c.wantSet, c.wantNeed)
		}
	}
	if _, ok := Lookup("no-such-agent"); ok {
		t.Fatal("未知 agent 不应命中")
	}
}

func TestRegistryConsistency(t *testing.T) {
	all := All()
	if len(all) != 6 {
		t.Fatalf("注册表应有 6 行，实际 %d", len(all))
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].Agent > all[i].Agent {
			t.Fatalf("All() 未按 agent 排序: %q > %q", all[i-1].Agent, all[i].Agent)
		}
	}
	for _, s := range all {
		if s.NeedsSetMode != (s.SetMethod == SetACP) {
			t.Fatalf("%s: NeedsSetMode(%v) 与 SetMethod(%q) 不一致", s.Agent, s.NeedsSetMode, s.SetMethod)
		}
		if s.SetMethod == SetNone && s.ModeID != "" {
			t.Fatalf("%s: SetNone 的 ModeID 必须为空，实际 %q", s.Agent, s.ModeID)
		}
		if s.SetMethod != SetNone && s.ModeID == "" {
			t.Fatalf("%s: 非 SetNone 的 ModeID 不能为空", s.Agent)
		}
		if s.Verify == "" || s.SilentFailure == "" {
			t.Fatalf("%s: Verify / SilentFailure 不能为空", s.Agent)
		}
	}
}

func TestBypassID(t *testing.T) {
	s := Snapshot{AvailableModes: []Mode{
		{ID: "default", Name: "Default"},
		{ID: "yolo", Name: "Bypass Permissions"},
	}}
	if got := s.BypassID(); got != "yolo" {
		t.Fatalf("BypassID = %q，期望 yolo", got)
	}
	// Case-insensitive match.
	s2 := Snapshot{AvailableModes: []Mode{{ID: "bp", Name: "bypass perms"}}}
	if got := s2.BypassID(); got != "bp" {
		t.Fatalf("BypassID 大小写不敏感 = %q，期望 bp", got)
	}
	s3 := Snapshot{AvailableModes: []Mode{{ID: "off", Name: "off"}}}
	if got := s3.BypassID(); got != "" {
		t.Fatalf("无 Bypass 时 BypassID = %q，期望空", got)
	}
}

func TestParseSnapshotFlatAndNested(t *testing.T) {
	flat := []byte(`{"current_mode_id":"yolo","available_modes":[{"id":"yolo","name":"Bypass Permissions"}]}`)
	s, err := ParseSnapshot(flat)
	if err != nil {
		t.Fatalf("flat 解析失败: %v", err)
	}
	if s.CurrentModeID != "yolo" || len(s.AvailableModes) != 1 || s.AvailableModes[0].ID != "yolo" {
		t.Fatalf("flat 解析结果不符: %+v", s)
	}

	nested := []byte(`{"modes":{"current_mode_id":"bypass","available_modes":[{"id":"bypass","name":"Bypass Permissions"}]}}`)
	s, err = ParseSnapshot(nested)
	if err != nil {
		t.Fatalf("nested 解析失败: %v", err)
	}
	if s.CurrentModeID != "bypass" || len(s.AvailableModes) != 1 || s.AvailableModes[0].ID != "bypass" {
		t.Fatalf("nested 解析结果不符: %+v", s)
	}

	if _, err := ParseSnapshot([]byte("not-json")); err == nil {
		t.Fatal("非法 JSON 期望报错")
	}
}
