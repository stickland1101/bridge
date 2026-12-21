package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// kindFixture 铺一份指定 kind 的最小策略（token + 租约文件 + 可选 sched 覆盖）。
func kindFixture(t *testing.T, kind, name string, sched map[string]any) (Policy, Options) {
	t.Helper()
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte(testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, kind+"-lease.json")
	if err := os.WriteFile(leasePath, []byte(`{"version":1,"leases":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"version":    1,
		"name":       name,
		"kind":       kind,
		"token_file": tokenPath,
		"lease_file": leasePath,
		"sched":      sched,
	})
	if err != nil {
		t.Fatal(err)
	}
	polPath := filepath.Join(dir, name+".json")
	if err := os.WriteFile(polPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(polPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	o := Options{
		BackendsPath: filepath.Join(dir, "backends.json"),
		SchedPath:    filepath.Join(dir, "sched.json"),
		StatePath:    filepath.Join(dir, "executors.json"),
		Now:          time.Unix(1795000000, 0),
	}
	return p, o
}

func TestLeasedKindValidateAndDefaults(t *testing.T) {
	cases := []struct {
		kind    string
		backend int
		relay   int
		name    string
	}{
		{KindKaggle, DefaultKaggleBackendPort, DefaultLeasedRelayPort, "kaggle"},
		{KindModelScope, DefaultModelScopeBackendPort, DefaultLeasedRelayPort, "modelscope"},
	}
	for _, tc := range cases {
		p, _ := kindFixture(t, tc.kind, tc.name, nil)
		if p.Listen.Backend != tc.backend {
			t.Errorf("%s backend port=%d want %d", tc.kind, p.Listen.Backend, tc.backend)
		}
		if p.Listen.Relay != tc.relay {
			t.Errorf("%s relay port=%d want %d", tc.kind, p.Listen.Relay, tc.relay)
		}
		if p.Priority != 50 {
			t.Errorf("%s priority=%d want 50（leased-runtime 默认溢出层）", tc.kind, p.Priority)
		}
		if p.MaxConcurrent != 0 {
			t.Errorf("%s max_concurrent=%d want 0（不限）", tc.kind, p.MaxConcurrent)
		}
		if !p.IsLeasedRuntime() || p.IsColab() {
			t.Errorf("%s 应属于 leased-runtime 但不是 colab", tc.kind)
		}
	}

	if err := (Policy{Name: "vertex", Kind: "vertex"}).Validate(); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("未知 kind 必须拒绝: %v", err)
	}
}

func TestLeasedKindRequiresLeaseFile(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte(testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	p := Policy{Version: 1, Name: "kaggle", Kind: KindKaggle, TokenFile: tokenPath}
	p.normalize()
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "lease_file") {
		t.Fatalf("kaggle 缺 lease_file 必须报错: %v", err)
	}
}

// apply 把 kind 写进 backends.json，并把 sched 覆盖写进同类别的段。
func TestApplyWritesLeasedKindAndSection(t *testing.T) {
	p, o := kindFixture(t, KindKaggle, "kaggle", map[string]any{"reserve_slots": 0})
	if _, err := Apply([]Policy{p}, o); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	backends := readJSON(t, o.BackendsPath)
	got := backendByName(t, backends, "kaggle")
	if got == nil {
		t.Fatal("backends.json 里没有 kaggle")
	}
	if got["kind"] != KindKaggle {
		t.Errorf("kind = %v", got["kind"])
	}
	if got["url"] != "http://127.0.0.1:19006" {
		t.Errorf("url = %v", got["url"])
	}
	schedDoc := readJSON(t, o.SchedPath)
	sec, _ := schedDoc[KindKaggle].(map[string]any)
	if sec["reserve_slots"] != float64(0) {
		t.Errorf("sched.kaggle.reserve_slots = %v", sec["reserve_slots"])
	}
	if _, ok := schedDoc[KindColab]; ok {
		t.Errorf("kaggle 覆盖不应写进 colab 段: %v", schedDoc)
	}
}

// relay 组 B（18882）与组 A（18881）并存：端口枚举、分组、参数都按策略生成。
func TestRelayGroupBFromPolicies(t *testing.T) {
	colab, _ := kindFixture(t, KindColab, "colab", nil)
	k1, _ := kindFixture(t, KindKaggle, "kaggle-a", nil)
	k2, _ := kindFixture(t, KindKaggle, "kaggle-b", nil)
	k2.Listen.Backend = 19008
	// 一条 relay 只有一套验签密钥：组 B 两个执行端共用 token。
	k2.TokenFile = k1.TokenFile

	pols := []Policy{colab, k1, k2}
	ports := RelayPorts(pols)
	if len(ports) != 2 || ports[0] != DefaultColabRelayPort || ports[1] != DefaultLeasedRelayPort {
		t.Fatalf("relay 端口应为 [18881 18882]: %v", ports)
	}
	group := RelayGroup(pols, DefaultLeasedRelayPort)
	if len(group) != 2 || group[0].Name != "kaggle-a" || group[1].Name != "kaggle-b" {
		t.Fatalf("组 B 应只含 kaggle-a/b: %+v", group)
	}
	args, err := RelayArgsFor(group)
	if err != nil {
		t.Fatalf("RelayArgsFor: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-listen 127.0.0.1:18882") {
		t.Fatalf("组 B 应监听 18882: %v", args)
	}
	// 策略来自文件：优先 -policy-dir 热加载，不把后端名固化进命令行。
	if !strings.Contains(joined, "-policy-relay-port 18882") {
		t.Fatalf("组 B 应带 -policy-relay-port 18882: %v", args)
	}
	// 静态路径（SourceDir 未知）才枚举 -backend，用来验证两个 kaggle 后端都挂上。
	static := make([]Policy, len(group))
	copy(static, group)
	for i := range static {
		static[i].SourceDir = ""
	}
	sargs, err := RelayArgsFor(static)
	if err != nil {
		t.Fatalf("RelayArgsFor(static): %v", err)
	}
	sjoined := strings.Join(sargs, " ")
	if !strings.Contains(sjoined, "kaggle-a=127.0.0.1:19006") ||
		!strings.Contains(sjoined, "kaggle-b=127.0.0.1:19008") {
		t.Fatalf("组 B 应挂两个 kaggle 后端: %v", sargs)
	}
	if _, err := RelayArgsFor(RelayGroup(pols, DefaultColabRelayPort)); err != nil {
		t.Fatalf("组 A 应与组 B 并存: %v", err)
	}
}
