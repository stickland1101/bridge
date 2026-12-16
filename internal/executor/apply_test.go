package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testSecret = "0123456789abcdef0123456789abcdef"

// fixture 在临时目录里铺好 token 与策略，返回策略与 apply 选项。
func fixture(t *testing.T, sched map[string]any) (Policy, Options) {
	t.Helper()
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(tokenPath, []byte(testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "colab-lease.json")
	if err := os.WriteFile(leasePath, []byte(`{"version":1,"leases":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	raw, err := json.Marshal(map[string]any{
		"version":    1,
		"name":       "colab",
		"kind":       "colab",
		"tunnel":     "wss://colab.example/v1/tunnel/register",
		"token_file": tokenPath,
		"lease_file": leasePath,
		"roots":      []string{"/work", "/tmp"},
		"sessions":   map[string]any{"max": 2, "idle": "45m"},
		"path_map":   map[string]string{"/home/x": "/work"},
		"sched":      sched,
	})
	if err != nil {
		t.Fatal(err)
	}
	polPath := filepath.Join(dir, "colab.json")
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

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return doc
}

func backendByName(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	list, _ := doc["backends"].([]any)
	for _, raw := range list {
		if m, ok := raw.(map[string]any); ok && m["name"] == name {
			return m
		}
	}
	return nil
}

// 一份策略就应该能把执行端加进 backends.json + sched.json。
func TestApplyAddsColabExecutor(t *testing.T) {
	p, o := fixture(t, map[string]any{"reserve_slots": -1})
	if _, err := Apply([]Policy{p}, o); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	backends := readJSON(t, o.BackendsPath)
	got := backendByName(t, backends, "colab")
	if got == nil {
		t.Fatal("backends.json 里没有 colab")
	}
	if got["url"] != "http://127.0.0.1:19002" {
		t.Errorf("url = %v", got["url"])
	}
	if got["token_file"] != p.TokenFile {
		t.Errorf("token_file = %v", got["token_file"])
	}
	if got["kind"] != "colab" {
		t.Errorf("kind = %v", got["kind"])
	}
	if got["max_concurrent"] != float64(2) {
		t.Errorf("max_concurrent = %v（应跟随 sessions.max）", got["max_concurrent"])
	}
	if got["priority"] != float64(50) {
		t.Errorf("priority = %v", got["priority"])
	}
	if pm, _ := backends["path_map"].(map[string]any); pm["/home/x"] != "/work" {
		t.Errorf("path_map = %v", backends["path_map"])
	}

	sched := readJSON(t, o.SchedPath)
	if sched["mode"] != "enforce" {
		t.Errorf("mode = %v（缺省应补 enforce）", sched["mode"])
	}
	sec, _ := sched["colab"].(map[string]any)
	if sec["reserve_slots"] != float64(-1) {
		t.Errorf("sched.colab.reserve_slots = %v", sec["reserve_slots"])
	}
	// 策略没写的键不应该被复制进来：默认值归调度器，避免两处默认值漂移。
	if _, ok := sec["min_remaining_s"]; ok {
		t.Errorf("策略未声明的键被写入了: %v", sec)
	}
}

// apply 必须可重复：没变化就一个字节都不动（cron 每分钟跑一次的前提）。
func TestApplyIdempotent(t *testing.T) {
	p, o := fixture(t, map[string]any{"reserve_slots": -1})
	if _, err := Apply([]Policy{p}, o); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(o.BackendsPath)
	beforeSched, _ := os.ReadFile(o.SchedPath)

	results, err := Apply([]Policy{p}, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Changed {
			t.Errorf("第二次 apply 仍报告改动: %v", r.Changes)
		}
	}
	after, _ := os.ReadFile(o.BackendsPath)
	if string(before) != string(after) {
		t.Error("第二次 apply 改写了 backends.json")
	}
	if afterSched, _ := os.ReadFile(o.SchedPath); string(beforeSched) != string(afterSched) {
		t.Error("第二次 apply 改写了 sched.json")
	}
	// 只应留下第一次的备份，不应该每次 apply 都攒备份。
	baks, _ := filepath.Glob(o.BackendsPath + ".bak.*")
	if len(baks) > 1 {
		t.Errorf("备份个数 %d，apply 不是幂等的", len(baks))
	}
}

// 其它后端、未知字段必须原样保留：apply 只改自己那一条。
func TestApplyPreservesOtherBackends(t *testing.T) {
	p, o := fixture(t, nil)
	existing := `{
	  "backends": [
	    {"name": "agent", "url": "http://127.0.0.1:19001", "priority": 100, "session": true, "exec": true},
	    {"name": "colab", "url": "http://127.0.0.1:19002", "custom_note": "keep me"}
	  ],
	  "path_map": {},
	  "auto_push": true,
	  "future_key": {"nested": 1}
	}`
	if err := os.WriteFile(o.BackendsPath, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply([]Policy{p}, o); err != nil {
		t.Fatal(err)
	}
	doc := readJSON(t, o.BackendsPath)
	if agent := backendByName(t, doc, "agent"); agent == nil || agent["priority"] != float64(100) {
		t.Errorf("agent 后端被破坏: %v", agent)
	}
	if colab := backendByName(t, doc, "colab"); colab["custom_note"] != "keep me" {
		t.Errorf("未知字段丢失: %v", colab)
	}
	if doc["auto_push"] != true {
		t.Errorf("auto_push 丢失: %v", doc["auto_push"])
	}
	if fk, _ := doc["future_key"].(map[string]any); fk["nested"] != float64(1) {
		t.Errorf("未知顶层字段丢失: %v", doc["future_key"])
	}
}

// 全局 path_map 已被别的值占用时只报告，不覆盖（否则会悄悄改掉别人的映射）。
func TestApplyPathMapConflictNotOverwritten(t *testing.T) {
	p, o := fixture(t, nil)
	if err := os.WriteFile(o.BackendsPath, []byte(`{"backends":[],"path_map":{"/home/x":"/srv/x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	results, err := Apply([]Policy{p}, o)
	if err != nil {
		t.Fatal(err)
	}
	var detail string
	for _, r := range results {
		for _, c := range r.Changes {
			if c.Target == "path_map" {
				detail = c.Detail
			}
		}
	}
	if !strings.Contains(detail, "已被其它后端占用") {
		t.Errorf("应报告 path_map 冲突，实际: %q", detail)
	}
	doc := readJSON(t, o.BackendsPath)
	if pm, _ := doc["path_map"].(map[string]any); pm["/home/x"] != "/srv/x" {
		t.Errorf("path_map 被覆盖: %v", doc["path_map"])
	}
}

// 没有密钥的执行端不能接：宁可失败，也不要接入一个永远验签不过的后端。
func TestLoadRejectsMissingSecret(t *testing.T) {
	p, _ := fixture(t, nil)
	dir := t.TempDir()
	raw, _ := json.Marshal(map[string]any{
		"version":    1,
		"name":       "ghost",
		"kind":       "colab",
		"token_file": filepath.Join(dir, "nope.token"),
		"lease_file": filepath.Join(dir, "lease.json"),
	})
	path := filepath.Join(dir, "ghost.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "token_file") {
		t.Fatalf("应拒绝缺密钥的执行端，实际: %v", err)
	}
	_ = p
}

// 端口撞车必须整体失败：半套配置比没有配置更难查。
func TestApplyRejectsPortConflict(t *testing.T) {
	p1, o := fixture(t, nil)
	p2 := p1
	p2.Name = "colab-b"
	if _, err := Apply([]Policy{p1, p2}, o); err == nil || !strings.Contains(err.Error(), "端口") {
		t.Fatalf("应拒绝端口冲突，实际: %v", err)
	}
	if _, err := os.Stat(o.BackendsPath); !os.IsNotExist(err) {
		t.Error("冲突时不应写入任何配置")
	}
}

// 配置被人改动后，check 必须能指出来（cron 用它发现漂移）。
func TestCheckDetectsDrift(t *testing.T) {
	p, o := fixture(t, map[string]any{"reserve_slots": -1})
	if _, err := Apply([]Policy{p}, o); err != nil {
		t.Fatal(err)
	}
	if drift, err := Check([]Policy{p}, o); err != nil || len(drift) != 0 {
		t.Fatalf("刚 apply 完就报漂移: %v %v", drift, err)
	}
	// 模拟人工把 url 改回旧的 relay 端口。
	doc := readJSON(t, o.BackendsPath)
	backendByName(t, doc, "colab")["url"] = "http://127.0.0.1:19999"
	raw, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(o.BackendsPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	drift, err := Check([]Policy{p}, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(drift) == 0 || !strings.Contains(strings.Join(drift, "\n"), "url") {
		t.Fatalf("应报 url 漂移，实际: %v", drift)
	}
}

// sched 覆盖只对 colab 生效，写到普通执行端上应被拒绝（不写进没人读的地方）。
func TestValidateRejectsSchedOnPlainExecutor(t *testing.T) {
	p := Policy{Name: "agent2", TokenFile: "", Sched: map[string]any{"enabled": true}}
	if err := p.Validate(); err == nil {
		t.Fatal("空 token_file 应报错")
	}
	p.TokenFile = filepath.Join(t.TempDir(), "x.token")
	if err := os.WriteFile(p.TokenFile, []byte(testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	p.Kind = KindPlain
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "sched") {
		t.Fatalf("普通执行端写 sched 应报错，实际: %v", err)
	}
}

// relay 参数必须用 -token-file：这是"跟住轮换"的前提。
func TestRelayArgsUseTokenFile(t *testing.T) {
	p, _ := fixture(t, nil)
	argv := strings.Join(p.RelayArgs(), " ")
	if !strings.Contains(argv, "-token-file "+p.TokenFile) {
		t.Errorf("relay 参数未使用 token-file: %s", argv)
	}
	if strings.Contains(argv, "-token-env") {
		t.Errorf("relay 参数不应再用 -token-env: %s", argv)
	}
	if !strings.Contains(argv, "-listen 127.0.0.1:18881") {
		t.Errorf("relay 监听不对: %s", argv)
	}
	if !strings.Contains(argv, "-backend colab=127.0.0.1:19002") {
		t.Errorf("backend 参数不对: %s", argv)
	}
}

// 多账号：每个号一个执行端、共用同一条隧道入口（同一 relay 端口），
// 这不是端口冲突 —— 它就是把第二个号接进来的方式。
func TestMultiAccountSharesRelayPort(t *testing.T) {
	p1, o := fixture(t, map[string]any{"reserve_slots": -1})
	p2 := p1
	p2.Name = "colab-b"
	p2.Listen.Backend = 19003 // 第二个号自己的转发口
	// relay 端口保持 18881：同一条隧道

	if _, err := Apply([]Policy{p1, p2}, o); err != nil {
		t.Fatalf("两个账号共用 relay 端口应被允许: %v", err)
	}
	doc := readJSON(t, o.BackendsPath)
	for _, name := range []string{"colab", "colab-b"} {
		if backendByName(t, doc, name) == nil {
			t.Errorf("%s 没写进 backends.json", name)
		}
	}
	if u := backendByName(t, doc, "colab-b")["url"]; u != "http://127.0.0.1:19003" {
		t.Errorf("colab-b 的转发口不对: %v", u)
	}

	// 一条 relay 必须同时挂两个 backend，否则第二个号注册会被拒。
	group := RelayGroup([]Policy{p1, p2}, 18881)
	if len(group) != 2 {
		t.Fatalf("relay 组大小 = %d", len(group))
	}
	argv, err := RelayArgsFor(group)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(argv, " ")
	// 策略来自文件（SourceDir 已知）：relay 用 -policy-dir 热加载，
	// 后端名与端口不在命令行里固化——加第三个号不用重启 relay。
	for _, want := range []string{
		"-listen 127.0.0.1:18881",
		"-policy-dir " + p1.SourceDir,
		"-policy-relay-port 18881",
		"-token-file " + p1.TokenFile,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("relay 参数缺少 %q: %s", want, line)
		}
	}
	if strings.Contains(line, "-backend ") {
		t.Errorf("有 -policy-dir 时不应再拼静态 -backend: %s", line)
	}
	if n := strings.Count(line, "-listen"); n != 1 {
		t.Errorf("relay 只应有一个 -listen，实际 %d: %s", n, line)
	}
}

// 后端转发口仍然必须唯一：两个号抢同一个端口是没法工作的。
func TestMultiAccountRejectsSharedBackendPort(t *testing.T) {
	p1, o := fixture(t, nil)
	p2 := p1
	p2.Name = "colab-b"
	if _, err := Apply([]Policy{p1, p2}, o); err == nil || !strings.Contains(err.Error(), "后端端口") {
		t.Fatalf("两个执行端共用后端端口应报错，实际: %v", err)
	}
}

// 共用 relay 端口但密钥文件不同：策略目录模式允许每台设备一把钥匙
// （relay 按注册名取 token）；没有 -policy-dir 的静态 -backend 列表仍拒。
func TestMultiAccountSharedRelayWithDifferentSecret(t *testing.T) {
	p1, o := fixture(t, nil)
	dir := t.TempDir()
	other := filepath.Join(dir, "other.token")
	if err := os.WriteFile(other, []byte(testSecret+"x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p2 := p1
	p2.Name = "colab-b"
	p2.Listen.Backend = 19003
	p2.TokenFile = other
	if _, err := Apply([]Policy{p1, p2}, o); err != nil {
		t.Fatalf("策略目录模式应允许多设备各自 token，实际: %v", err)
	}

	// 没有策略目录可查时 relay 只能共用一套密钥，必须拦住。
	p1.SourceDir, p2.SourceDir = "", ""
	if _, err := Apply([]Policy{p1, p2}, o); err == nil || !strings.Contains(err.Error(), "token_file") {
		t.Fatalf("静态 -backend 模式共用 relay 端口但密钥不同应报错，实际: %v", err)
	}
}
