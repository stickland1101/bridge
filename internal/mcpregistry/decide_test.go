package mcpregistry

import (
	"encoding/json"
	"errors"
	"testing"
)

func mustTestPolicy(t *testing.T) *Policy {
	t.Helper()
	pol, err := NewPolicy(
		Endpoint{
			Name:            "colab-agent",
			AllowedTools:    []string{"read_file", "deploy_prod", "open_tool"},
			AllowedBackends: []string{"colab"},
		},
		Endpoint{
			Name:          "host-ep",
			AllowedTools:  []string{"deploy_prod"},
			AllowHostOnly: true,
		},
		Endpoint{
			Name:            "strict-ep",
			AllowedTools:    []string{"read_file"},
			AllowedBackends: []string{"agent"},
			AllowedRuntimes: []string{"colab-c"},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return pol
}

func mustTestDecideRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	schema := json.RawMessage(`{"type":"object"}`)
	_, err = r.Sync(
		Batch{ServerID: "fs", Backend: "colab", Runtime: "colab-c", Tools: []Tool{
			{Name: "read_file", InputSchema: schema, Version: "1.0.0"},
			{Name: "deploy_prod", InputSchema: schema, Version: "1.0.0"},
		}},
		Batch{ServerID: "fs", Tools: []Tool{
			{Name: "open_tool", InputSchema: schema, Version: "1.0.0"},
			{Name: "extra_tool", InputSchema: schema, Version: "1.0.0"},
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDecide(t *testing.T) {
	pol := mustTestPolicy(t)
	r := mustTestDecideRegistry(t)

	cases := []struct {
		name     string
		endpoint string
		backend  string
		runtime  string
		serverID string
		tool     string
		wantOK   bool
		wantWhy  DenyReason
	}{
		{"allow", "colab-agent", "colab", "colab-c", "fs", "read_file", true, ""},
		{"unknown tool", "colab-agent", "colab", "colab-c", "fs", "nope", false, ReasonUnknownTool},
		{"unknown server", "colab-agent", "colab", "colab-c", "other", "read_file", false, ReasonUnknownTool},
		{"record backend not allowed", "colab-agent", "agent", "colab-c", "fs", "read_file", false, ReasonBackendNotAllowed},
		{"record runtime not allowed", "colab-agent", "colab", "colab-a", "fs", "read_file", false, ReasonRuntimeNotAllowed},
		{"host-only tool denied", "colab-agent", "colab", "colab-c", "fs", "deploy_prod", false, ReasonHostOnly},
		{"host-only tool allowed on host endpoint", "host-ep", "colab", "colab-c", "fs", "deploy_prod", true, ""},
		{"tool not in endpoint allow-list", "strict-ep", "agent", "colab-c", "fs", "open_tool", false, ReasonNotAllowed},
		{"endpoint runtime not allowed", "strict-ep", "agent", "other-rt", "fs", "open_tool", false, ReasonRuntimeNotAllowed},
		{"unknown endpoint", "no-such-ep", "colab", "colab-c", "fs", "read_file", false, ReasonUnknownEndpoint},
		// 记录放行、端点收紧：端点 backend 范围比记录更严，以端点为准拒绝。
		{"endpoint backend stricter than record", "strict-ep", "colab", "colab-c", "fs", "read_file", false, ReasonBackendNotAllowed},
		// 记录无 allow-list 限制时，只看端点策略。
		{"unrestricted record defers to policy", "colab-agent", "colab", "any-runtime", "fs", "open_tool", true, ""},
		{"unrestricted record still needs endpoint allow-list", "colab-agent", "colab", "any-runtime", "fs", "extra_tool", false, ReasonNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := r.Decide(pol, tc.endpoint, tc.backend, tc.runtime, tc.serverID, tc.tool)
			if ok != tc.wantOK {
				t.Fatalf("Decide = %v, want %v (err=%v)", ok, tc.wantOK, err)
			}
			if tc.wantOK {
				if err != nil {
					t.Fatalf("允许时 err 应为 nil，得到 %v", err)
				}
				return
			}
			var denied *DeniedError
			if !errors.As(err, &denied) {
				t.Fatalf("拒绝时应为 *DeniedError，得到 %T (%v)", err, err)
			}
			if denied.Reason != tc.wantWhy {
				t.Fatalf("Reason = %q, want %q", denied.Reason, tc.wantWhy)
			}
			if denied.ToolName != tc.tool || denied.Endpoint != tc.endpoint {
				t.Fatalf("DeniedError 上下文不对：%+v", denied)
			}
		})
	}
}

func TestDecideNilInputs(t *testing.T) {
	pol := mustTestPolicy(t)
	r := mustTestDecideRegistry(t)
	if _, err := r.Decide(nil, "colab-agent", "colab", "colab-c", "fs", "read_file"); err == nil {
		t.Fatal("nil Policy 应报错")
	}
	var nilReg *Registry
	if _, err := nilReg.Decide(pol, "colab-agent", "colab", "colab-c", "fs", "read_file"); err == nil {
		t.Fatal("nil Registry 应报错")
	}
}

func TestCompareVersionsPrerelease(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0-alpha", "1.0.0", -1},
		{"1.0.0", "1.0.0-alpha", 1},
		{"1.0.0-alpha", "1.0.0-alpha.1", -1},
		{"1.0.0-alpha.1", "1.0.0-alpha.beta", -1},
		{"1.0.0-alpha.beta", "1.0.0-beta", -1},
		{"1.0.0-beta", "1.0.0-beta.2", -1},
		{"1.0.0-beta.2", "1.0.0-beta.11", -1},
		{"1.0.0-beta.11", "1.0.0-rc.1", -1},
		{"1.0.0-rc.1", "1.0.0", -1},
		{"1.0.0-alpha", "1.0.0-alpha", 0},
		{"1.0.0+build", "1.0.0", 0},
		{"1.0.0-alpha+001", "1.0.0-alpha", 0},
		{"1.0.0-alpha+b.1", "1.0.0-alpha", 0},
		{"v1.0.0-alpha", "v1.0.0", -1},
		{"v1.0.0", "1.0.0", 0},
		{"2.0.0-alpha", "1.999.999", 1},
		{"1.0.0-alpha", "1.0.1-alpha", -1},
	}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q,%q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}

	// "1.0.0-x-y-z.-" 的预发布标识符是 ["x-y-z", "-"]，合法 semver，
	// 故预发布 < 正式版。
	if got := CompareVersions("1.0.0-x-y-z.-", "1.0.0"); got != -1 {
		t.Errorf("CompareVersions(%q,%q) = %d, want -1（合法预发布小于正式版）", "1.0.0-x-y-z.-", "1.0.0", got)
	}
	// 非法 semver（如预发布含空标识符）不走预发布语义，退回旧规则且结果确定：
	// "1.0.0-alpha..1" 非法；与 "1.0.0" 比走字典序，前者是后者的超集前缀故更大。
	if got := CompareVersions("1.0.0-alpha..1", "1.0.0"); got != 1 {
		t.Errorf("CompareVersions(%q,%q) = %d, want 1（非法 semver 退回字典序）", "1.0.0-alpha..1", "1.0.0", got)
	}
}

func TestSyncPrereleaseReplacement(t *testing.T) {
	r, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	schema := json.RawMessage(`{"type":"object"}`)
	rep, err := r.Sync(Batch{ServerID: "fs", Tools: []Tool{{Name: "t", InputSchema: schema, Version: "1.0.0-alpha"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Added) != 1 {
		t.Fatalf("Added = %d, want 1", len(rep.Added))
	}
	// 正式版高于预发布：替换。
	rep, err = r.Sync(Batch{ServerID: "fs", Tools: []Tool{{Name: "t", InputSchema: schema, Version: "1.0.0"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Replaced) != 1 || rep.Replaced[0].Old.Version != "1.0.0-alpha" || rep.Replaced[0].New.Version != "1.0.0" {
		t.Fatalf("1.0.0 应替换 1.0.0-alpha：%+v", rep)
	}
	// 反向是过期同步：忽略。
	rep, err = r.Sync(Batch{ServerID: "fs", Tools: []Tool{{Name: "t", InputSchema: schema, Version: "1.0.0-alpha"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Stale) != 1 {
		t.Fatalf("1.0.0-alpha 再同步应为 stale：%+v", rep)
	}
}
