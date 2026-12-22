package main

// 定点 canary 入口 pi-unicom-probe 的消费者测试：模板不是摆设，必须能被
// acp-remote 的真实 flag 解析器接受，且保持“Windows 原生路径 + 无 fallback”。
// 模板只放在 deploy/canary/，生产 routing/backends 不引用它。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type canaryEntry struct {
	ID         string `json:"id"`
	Production bool   `json:"production"`
	CodegAgent struct {
		RegistryID string `json:"registryId"`
		Spec       struct {
			Binary map[string]struct {
				Args []string `json:"args"`
			} `json:"binary"`
		} `json:"spec"`
	} `json:"codegAgent"`
	BackendAlias struct {
		Backends []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"backends"`
		AllowedRoots map[string][]string `json:"allowed_roots"`
	} `json:"backendAlias"`
}

func loadCanaryEntry(t *testing.T) canaryEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "canary", "pi-unicom-probe.json"))
	if err != nil {
		t.Fatalf("读 canary 模板: %v", err)
	}
	var e canaryEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("解析 canary 模板: %v", err)
	}
	return e
}

func TestUnicomProbeCanaryEntry(t *testing.T) {
	e := loadCanaryEntry(t)
	if e.ID != "pi-unicom-probe" || e.CodegAgent.RegistryID != "pi-unicom-probe" {
		t.Fatalf("id/registryId = %q/%q", e.ID, e.CodegAgent.RegistryID)
	}
	if e.Production {
		t.Fatal("canary 模板不能标 production=true")
	}
	args := e.CodegAgent.Spec.Binary["linux-x86_64"].Args
	if len(args) == 0 {
		t.Fatal("linux-x86_64.args 为空")
	}
	joined := strings.Join(args, " ")
	for _, bad := range []string{"-fallback", "wsl", "/mnt/c"} {
		if strings.Contains(strings.ToLower(joined), bad) {
			t.Fatalf("canary args 不应包含 %q: %s", bad, joined)
		}
	}

	// 真消费者：acp-remote 的 flag 解析器。
	f, err := parseAcpFlags(args)
	if err != nil {
		t.Fatalf("parseAcpFlags(%v): %v", args, err)
	}
	if f.backend != "unicom-win" {
		t.Fatalf("backend = %q, want unicom-win", f.backend)
	}
	if f.cwd != `C:\work` {
		t.Fatalf("cwd = %q, want C:\\work", f.cwd)
	}
	if f.adapter != `C:\work\pi-acp-pkg.cjs` {
		t.Fatalf("adapter = %q, want C:\\work\\pi-acp-pkg.cjs", f.adapter)
	}
	if f.fallback {
		t.Fatal("canary 入口必须无 -fallback（钉死 unicom-win）")
	}

	if len(e.BackendAlias.Backends) != 1 {
		t.Fatalf("backendAlias.backends 数量 = %d，want 1", len(e.BackendAlias.Backends))
	}
	alias := e.BackendAlias.Backends[0]
	if alias.Name != f.backend {
		t.Fatalf("backendAlias.backends[0].name = %q 与 -backend %q 不一致", alias.Name, f.backend)
	}
	if !strings.Contains(alias.URL, ":19024") {
		t.Fatalf("backendAlias.backends[0].url = %q，应指向控制面 19024", alias.URL)
	}
	roots := e.BackendAlias.AllowedRoots[alias.Name]
	if len(roots) == 0 || !strings.HasPrefix(roots[0], `C:\`) {
		t.Fatalf("allowed_roots[%s] = %v，必须是原生 Windows 根（顶层 map，不能嵌在 entry 里）", alias.Name, roots)
	}
}
