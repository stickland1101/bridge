package agents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRegistrar 是内存版注册后端，单测用，绝不碰真实 codeg。
type fakeRegistrar struct {
	saved   map[string]Spec
	deleted []string
	failOn  string
}

func newFakeRegistrar() *fakeRegistrar { return &fakeRegistrar{saved: map[string]Spec{}} }

func (f *fakeRegistrar) SaveCustomAgent(ctx context.Context, spec Spec) error {
	if f.failOn == "save" {
		return errors.New("boom save")
	}
	f.saved[spec.RegistryID] = spec
	return nil
}

func (f *fakeRegistrar) ListCustomAgents(ctx context.Context) ([]CustomAgent, error) {
	out := make([]CustomAgent, 0, len(f.saved))
	for _, s := range f.saved {
		ca := CustomAgent{RegistryID: s.RegistryID, Name: s.Name, Version: s.Version}
		if tgt, ok := s.Spec.Binary["linux-x86_64"]; ok {
			ca.Spec.Binary = map[string]struct {
				Args   []string `json:"args"`
				SHA256 string   `json:"sha256"`
			}{}
			ca.Spec.Binary["linux-x86_64"] = struct {
				Args   []string `json:"args"`
				SHA256 string   `json:"sha256"`
			}{Args: tgt.Args, SHA256: tgt.SHA256}
		}
		out = append(out, ca)
	}
	return out, nil
}

func (f *fakeRegistrar) DeleteCustomAgent(ctx context.Context, registryID string) error {
	if f.failOn == "delete" {
		return errors.New("boom delete")
	}
	f.deleted = append(f.deleted, registryID)
	delete(f.saved, registryID)
	return nil
}

// setupCreateTest 准备临时模板 + 预置已安装 adapter（跳过真实 npm），
// 返回 CreateOptions 与清理函数。
func setupCreateTest(t *testing.T, authKey string) (CreateOptions, *fakeRegistrar) {
	t.Helper()
	dir := t.TempDir()

	// 模板放到临时目录，并覆盖 templatePath。
	tplPath := filepath.Join(dir, "template.json")
	if err := SaveSpec(tplPath, opencodeTemplate()); err != nil {
		t.Fatal(err)
	}
	savedTpl := templatePath
	templatePath = func() string { return tplPath }
	t.Cleanup(func() { templatePath = savedTpl })

	prefix := filepath.Join(dir, "prefix")
	d, _ := Get("codebuddy-remote")
	mkInstalledDir(t, prefix, d)

	reg := newFakeRegistrar()
	opts := CreateOptions{
		Prefix:       prefix,
		SpecPath:     filepath.Join(dir, "spec.json"),
		AuthKey:      authKey,
		Registrar:    reg,
		ManifestPath: filepath.Join(dir, "remote-agents.yaml"),
		Logf:         t.Logf,
		Smoke: func(ctx context.Context, dd Driver, spec Spec) SmokeResult {
			return SmokeResult{OK: true, ToolCalls: 1, TurnEnded: true, StopReason: "end_turn", Assistant: smokeProbeToken}
		},
	}
	return opts, reg
}

func mkInstalledDir(t *testing.T, prefix string, d Driver) {
	t.Helper()
	bin := installedBin(prefix, d)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho fake\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// package.json 必须与 pin 一致，否则 Create 会判定版本不符并真的跑 npm，
	// 单测就依赖 npm registry / 缓存状态（CI 上曾因 npm cache ENOENT 失败）。
	pkgDir := filepath.Join(prefix, "node_modules", filepath.FromSlash(installPkgDir(d.Install.Package)))
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"name": %q, "version": %q}`, d.Install.Package, d.Install.Pin)
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCreateHappyPath(t *testing.T) {
	opts, reg := setupCreateTest(t, "sk-test-key")
	res, err := Create(context.Background(), "codebuddy-remote", opts)
	if err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if !res.Registered {
		t.Error("应已注册")
	}
	if !res.Smoke.OK {
		t.Error("冒烟应通过")
	}
	if _, ok := reg.saved["codebuddy-remote"]; !ok {
		t.Error("registrar 里没有注册记录")
	}
	// spec 应落盘。
	if _, err := os.Stat(res.SpecPath); err != nil {
		t.Errorf("spec 未落盘: %v", err)
	}
	// manifest 应登记且按需。
	mf, err := LoadManifest(opts.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := mf.Get("codebuddy-remote")
	if !ok {
		t.Fatal("manifest 未登记")
	}
	if a.Resident {
		t.Error("默认应按需（resident=false）")
	}
	if a.Pin != codebuddyPin {
		t.Errorf("manifest pin = %q", a.Pin)
	}
}

func TestCreateAuthFailureIsClean(t *testing.T) {
	opts, reg := setupCreateTest(t, "") // AuthKey 空 → 走 resolver
	d, _ := Get("codebuddy-remote")
	opts.AuthResolver = func(dd Driver) (string, string, error) {
		return "", dd.Auth.BaseURL, errors.New("缺少 codebuddy-remote 认证：需要 CODEBUDDY_API_KEY 或交互登录")
	}
	_ = d

	_, err := Create(context.Background(), "codebuddy-remote", opts)
	if err == nil {
		t.Fatal("认证缺失时应失败")
	}
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepAuth {
		t.Fatalf("应在 auth 步失败，得到 %v", err)
	}
	if !strings.Contains(err.Error(), "认证") && !strings.Contains(err.Error(), "CODEBUDDY_API_KEY") {
		t.Errorf("错误应说明需要什么: %v", err)
	}
	// 关键：认证失败不得注册半成品。
	if len(reg.saved) != 0 {
		t.Errorf("认证失败却注册了: %v", reg.saved)
	}
}

func TestCreateSmokeFailureRollsBack(t *testing.T) {
	opts, reg := setupCreateTest(t, "sk-test")
	opts.Smoke = func(ctx context.Context, dd Driver, spec Spec) SmokeResult {
		return SmokeResult{OK: false, Error: "no tool_call"}
	}
	_, err := Create(context.Background(), "codebuddy-remote", opts)
	if err == nil {
		t.Fatal("冒烟失败时 Create 应失败")
	}
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepSmoke {
		t.Fatalf("应在 smoke 步失败，得到 %v", err)
	}
	// 回滚：应已 delete。
	if len(reg.deleted) == 0 || reg.deleted[0] != "codebuddy-remote" {
		t.Errorf("冒烟失败应回滚注销，deleted=%v", reg.deleted)
	}
	if len(reg.saved) != 0 {
		t.Error("回滚后不应还在 registrar 里")
	}
}

func TestCreateSkipRegister(t *testing.T) {
	opts, reg := setupCreateTest(t, "sk-test")
	opts.SkipRegister = true
	res, err := Create(context.Background(), "codebuddy-remote", opts)
	if err != nil {
		t.Fatalf("SkipRegister 不应失败: %v", err)
	}
	if res.Registered {
		t.Error("SkipRegister 时不应注册")
	}
	if len(reg.saved) != 0 {
		t.Error("SkipRegister 时 registrar 应为空")
	}
	if _, err := os.Stat(res.SpecPath); err != nil {
		t.Errorf("SkipRegister 仍应写 spec: %v", err)
	}
}

func TestCreateDryRunWritesNothing(t *testing.T) {
	opts, reg := setupCreateTest(t, "sk-test")
	opts.DryRun = true
	res, err := Create(context.Background(), "codebuddy-remote", opts)
	if err != nil {
		t.Fatalf("DryRun 不应失败: %v", err)
	}
	if res.Registered || len(reg.saved) != 0 {
		t.Error("DryRun 不应注册")
	}
	if _, err := os.Stat(res.SpecPath); err == nil {
		t.Error("DryRun 不应写 spec")
	}
}

func TestVerifyRegisteredDetectsArgsMismatch(t *testing.T) {
	reg := newFakeRegistrar()
	spec := opencodeTemplate()
	spec.RegistryID = "TEST-x"
	ctx := context.Background()
	if err := reg.SaveCustomAgent(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := verifyRegistered(ctx, reg, spec); err != nil {
		t.Fatalf("一致时应通过: %v", err)
	}
	// 构造一个 args 不同的独立 spec（深拷贝 map，避免共享底层 map 污染已存值）。
	bad := opencodeTemplate()
	bad.RegistryID = "TEST-x"
	bt := bad.Spec.Binary["linux-x86_64"]
	bt.Args = append(append([]string{}, bt.Args...), "extra")
	bad.Spec.Binary["linux-x86_64"] = bt
	if err := verifyRegistered(ctx, reg, bad); err == nil {
		t.Error("args 不一致应报错")
	}
}

func TestBuildRows(t *testing.T) {
	mf := &Manifest{Agents: []ManifestAgent{
		{RegistryID: "codebuddy-remote", Resident: false, Pin: "2.187.0"},
		{RegistryID: "pi-remote", Resident: true},
	}}
	st := &AgentStatusFile{Agents: []AgentStatusRec{
		{RegistryID: "codebuddy-remote", Registration: RegLoaded, Smoke: &SmokeResult{OK: true, ToolCalls: 1}},
	}}
	rows := BuildRows(mf, st)
	byID := map[string]AgentRow{}
	for _, r := range rows {
		byID[r.RegistryID] = r
	}
	cb := byID["codebuddy-remote"]
	if !cb.HasDriver || !cb.HasManifest {
		t.Errorf("codebuddy 行缺标志: %+v", cb)
	}
	if cb.Registration != RegLoaded {
		t.Errorf("注册态 = %q", cb.Registration)
	}
	if cb.Smoke == nil || !cb.Smoke.OK {
		t.Error("冒烟结果未带入")
	}
	pi := byID["pi-remote"]
	if !pi.Resident {
		t.Error("pi 应常驻")
	}
	if pi.HasDriver {
		t.Error("pi 本仓库未提供驱动，HasDriver 应为 false")
	}
}
