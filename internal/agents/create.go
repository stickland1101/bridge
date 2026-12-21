package agents

// create 流水线骨架（§四）：探环境 → 装 adapter → 配认证/模型 → 渲染 spec →
// 注册 → 冒烟 → 登记 manifest。任何一步失败就回滚，不留半注册的 agent。
//
// 分工（重要）：
//   - 本文件实现 1–4 步（探环境/装 adapter/配认证/渲染 spec）与第 7 步（登记）。
//   - 第 5 步「注册」与第 6 步「冒烟」通过 CreateOptions 注入的执行器完成。
//     这样本包不与通用层的 load/unload 实现耦合，也便于单测注入假注册后端。
//     生产环境下 cmd/bridge 会把 CodegRegistrar 与 RunSmoke 接进来。
//   - 认证不通时（第 3 步失败）干净失败：返回错误、非零退出，不注册半成品。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CreateOptions 控制 create 流水线。
type CreateOptions struct {
	// Prefix 是隔离安装前缀（默认 AgentPrefix(id)）。
	Prefix string
	// SpecPath 是渲染后 spec 的落盘路径（默认 SpecStatePath(id)）。
	SpecPath string
	// AuthKey 若非空，直接用作网关 key（跳过 GatewayKey 查找；CLI -api-key 也可用）。
	AuthKey string
	// AuthResolver 覆盖认证解析（测试用）；nil 表示用 GatewayKey(d)。
	// 生产环境下不设置，走真实的 env 变量 / 0600 env 文件。
	AuthResolver func(d Driver) (key, baseURL string, err error)
	// Registrar 是注册后端（默认 DiscoverCodeg 的真实 codeg）。为 nil 且
	// SkipRegister=false 时，会在注册步报错。
	Registrar Registrar
	// SkipRegister=true 只跑到「渲染 spec」为止（用于认证调查/离线验证）。
	SkipRegister bool
	// Smoke 是注册后的冒烟执行器；nil 表示用 RunSmoke 跑本地 ACP 冒烟。
	Smoke func(ctx context.Context, d Driver, spec Spec) SmokeResult
	// Install 是安装可调项。
	Install InstallOptions
	// ManifestPath 是登记 manifest 的路径（空=默认）。
	ManifestPath string
	// RemoteEnsure 在本地安装/认证之后、注册之前确保远端工件与配置。
	// 生产由 cmd/bridge 注入；nil 表示不做远端检查（仅离线/dry-run）。
	RemoteEnsure func(ctx context.Context, d Driver) error
	// RemoteProbe 在冒烟前对远端做功能探针；nil 表示不探。
	RemoteProbe func(ctx context.Context, d Driver) error
	// Resident 指定登记为常驻（默认 false=按需）。
	Resident bool
	// DryRun=true 只探测与打印计划，不安装/不注册/不写盘。
	DryRun bool
	// Logf 接收进度输出。
	Logf func(format string, args ...any)
}

func (o CreateOptions) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

// CreateResult 是 create 流水线的结果。
type CreateResult struct {
	RegistryID string      `json:"registry_id"`
	Installed  string      `json:"installed,omitempty"` // adapter 可执行文件路径
	NodeVer    string      `json:"node_version,omitempty"`
	SpecPath   string      `json:"spec_path,omitempty"`
	Spec       Spec        `json:"-"`
	Registered bool        `json:"registered"`
	Smoke      SmokeResult `json:"smoke"`
	Manifest   string      `json:"manifest,omitempty"`
}

// 流水线步骤名，便于错误定位。
const (
	StepProbe    = "probe"
	StepInstall  = "install"
	StepAuth     = "auth"
	StepConfig   = "config"
	StepRender   = "render"
	StepRegister = "register"
	StepSmoke    = "smoke"
	StepRecord   = "record"
)

// StepError 带步骤名的错误。
type StepError struct {
	Step string
	Err  error
}

func (e *StepError) Error() string { return fmt.Sprintf("[%s] %v", e.Step, e.Err) }
func (e *StepError) Unwrap() error { return e.Err }

func stepErr(step string, err error) error {
	if err == nil {
		return nil
	}
	return &StepError{Step: step, Err: err}
}

// Create 执行自动创建流水线。
func Create(ctx context.Context, id string, opts CreateOptions) (CreateResult, error) {
	d, err := MustGet(id)
	if err != nil {
		return CreateResult{}, err
	}
	res := CreateResult{RegistryID: d.RegistryID}

	prefix := opts.Prefix
	if prefix == "" {
		prefix = AgentPrefix(d.RegistryID)
	}

	// 1. 探环境：Node 版本。
	opts.logf("① 探环境：检查 Node %s", orNone(d.NeedsNode))
	nodeVer, err := CheckNode(ctx, d)
	if err != nil {
		return res, stepErr(StepProbe, err)
	}
	res.NodeVer = nodeVer

	// 2. 装 adapter（幂等：已装同 pin 直接复用）。
	bin := installedBin(prefix, d)
	if Installed(prefix, d) {
		got := InstalledVersion(prefix, d)
		if d.Install.Pin == "" || got == d.Install.Pin {
			opts.logf("② adapter 已安装（%s），复用 %s", orNone(got), bin)
		} else {
			opts.logf("② 已装版本 %s 与 pin %s 不一致，重装", got, d.Install.Pin)
			if bin, err = Install(ctx, prefix, d, opts.Install); err != nil {
				return res, stepErr(StepInstall, err)
			}
		}
	} else {
		if opts.DryRun {
			opts.logf("② 待安装 %s@%s 到 %s", d.Install.Package, d.Install.Pin, prefix)
		} else if bin, err = Install(ctx, prefix, d, opts.Install); err != nil {
			return res, stepErr(StepInstall, err)
		}
	}
	res.Installed = installedBin(prefix, d)
	if bin != "" {
		res.Installed = bin
	}

	// 2.5 远端工件：本地装好之后、认证/注册之前 ensure 远端 adapter，
	// 失败即返回，不注册“控制面成功、远端不可用”的半成品。
	if opts.RemoteEnsure != nil {
		if opts.DryRun {
			opts.logf("②.5 远端工件：dry-run 跳过安装")
		} else if err := opts.RemoteEnsure(ctx, d); err != nil {
			return res, stepErr(StepInstall, fmt.Errorf("远端工件: %w", err))
		} else {
			opts.logf("②.5 远端工件已 ensure（%s）", d.AdapterPath)
		}
	}

	// 3. 配认证：gateway-key 必须拿到 key，否则干净失败（绝不伪造通过）。
	authKey := opts.AuthKey
	var baseURL string
	if authKey != "" {
		baseURL = d.Auth.BaseURL
	} else {
		resolver := opts.AuthResolver
		if resolver == nil {
			resolver = GatewayKey
		}
		var aerr error
		authKey, baseURL, aerr = resolver(d)
		if aerr != nil {
			return res, stepErr(StepAuth, aerr)
		}
	}
	opts.logf("③ 认证：%s（base=%s）", d.Auth.Kind, baseURL)

	// 3.5 渲染/校验配置：写控制面 agent-configs 目录（0600 + manifest），
	// 并把 -config-dir/-config-manifest 注入 spec，供 acp-remote 会话前推送。
	dRender := d
	cfgDir := AgentConfigDir(d.RegistryID)
	var rendered map[string][]byte
	if len(d.Configs) > 0 {
		auth := AuthMaterial{Key: authKey, BaseURL: baseURL}
		dRender.ExtraArgs = append(append([]string{}, d.ExtraArgs...),
			"-config-dir", cfgDir, "-config-manifest", AgentConfigManifest)
		if opts.DryRun {
			var cerr error
			rendered, cerr = RenderConfigs(d, auth)
			if cerr != nil {
				return res, stepErr(StepConfig, cerr)
			}
			opts.logf("③.5 配置校验通过（dry-run 不落盘）：%s", cfgDir)
		} else {
			var cerr error
			rendered, cerr = WriteAgentConfigs(d, auth, cfgDir)
			if cerr != nil {
				return res, stepErr(StepConfig, cerr)
			}
			opts.logf("③.5 配置已写：%s（%d 个文件）", cfgDir, len(rendered))
		}
	}

	// 4. 渲染 spec。
	tplPath := templatePath()
	tpl, err := LoadSpec(tplPath)
	if err != nil {
		return res, stepErr(StepRender, fmt.Errorf("读模板 %s: %w", tplPath, err))
	}
	spec, err := RenderSpec(tpl, dRender, authKey)
	if err != nil {
		return res, stepErr(StepRender, err)
	}
	// spec 渲染后再校验一遍配置内容，防止渲染过程改坏。
	if err := ValidateConfigs(d, rendered); err != nil {
		return res, stepErr(StepConfig, err)
	}
	res.Spec = spec
	res.SpecPath = opts.SpecPath
	if res.SpecPath == "" {
		res.SpecPath = SpecStatePath(d.RegistryID)
	}
	if opts.DryRun {
		opts.logf("④ 渲染 spec（dry-run 不落盘）：%s", res.SpecPath)
		return res, nil
	}
	if err := SaveSpec(res.SpecPath, spec); err != nil {
		return res, stepErr(StepRender, fmt.Errorf("写 spec %s: %w", res.SpecPath, err))
	}
	opts.logf("④ spec 已写：%s", res.SpecPath)

	if opts.SkipRegister {
		opts.logf("⑤ 跳过注册（SkipRegister）")
		return res, nil
	}

	// 5. 注册。
	reg := opts.Registrar
	if reg == nil {
		return res, stepErr(StepRegister, fmt.Errorf("未提供 Registrar（无法注册；可用 -skip-register 只渲染 spec）"))
	}
	if err := reg.SaveCustomAgent(ctx, spec); err != nil {
		return res, stepErr(StepRegister, err)
	}
	// 核对：list 里必须能看到且 args 一致。
	if err := verifyRegistered(ctx, reg, spec); err != nil {
		// 回滚：删掉刚注册的，避免半成品。
		_ = reg.DeleteCustomAgent(ctx, d.RegistryID)
		return res, stepErr(StepRegister, err)
	}
	res.Registered = true
	opts.logf("⑤ 已注册并在 list 中核对通过")

	// 5.5 远端功能探针（冒烟前）：失败即注销，不留下远端不可用的注册项。
	if opts.RemoteProbe != nil {
		if err := opts.RemoteProbe(ctx, d); err != nil {
			_ = reg.DeleteCustomAgent(ctx, d.RegistryID)
			return res, stepErr(StepSmoke, fmt.Errorf("远端探针: %w", err))
		}
		opts.logf("⑤.5 远端探针通过")
	}

	// 6. 冒烟。
	smoke := opts.Smoke
	if smoke == nil {
		smoke = func(ctx context.Context, d Driver, spec Spec) SmokeResult {
			return defaultSmoke(ctx, d, spec, prefix)
		}
	}
	sm := smoke(ctx, d, spec)
	res.Smoke = sm
	if !sm.OK {
		// 回滚：注销刚注册的 + 归档 spec。
		_ = reg.DeleteCustomAgent(ctx, d.RegistryID)
		return res, stepErr(StepSmoke, fmt.Errorf("冒烟失败：%s", sm.Error))
	}
	opts.logf("⑥ 冒烟通过（tool_calls=%d, stop=%s）", sm.ToolCalls, sm.StopReason)

	// 7. 登记 manifest（默认按需）。
	mfPath := opts.ManifestPath
	if mfPath == "" {
		mfPath = DefaultManifestPath()
	}
	mf, err := LoadManifest(mfPath)
	if err != nil {
		return res, stepErr(StepRecord, err)
	}
	mf.Upsert(ManifestAgent{
		RegistryID: d.RegistryID,
		Resident:   opts.Resident,
		Adapter:    d.AdapterPath,
		Pin:        d.Install.Pin,
	})
	if err := SaveManifest(mfPath, mf); err != nil {
		return res, stepErr(StepRecord, err)
	}
	res.Manifest = mfPath
	opts.logf("⑦ 已登记 manifest：%s（resident=%v）", mfPath, opts.Resident)
	return res, nil
}

// verifyRegistered 确认刚保存的 spec 在 list 里且 args 与 spec 一致。
func verifyRegistered(ctx context.Context, reg Registrar, spec Spec) error {
	list, err := reg.ListCustomAgents(ctx)
	if err != nil {
		return fmt.Errorf("注册后 list 失败: %w", err)
	}
	var got *CustomAgent
	for i := range list {
		if list[i].RegistryID == spec.RegistryID {
			got = &list[i]
			break
		}
	}
	if got == nil {
		return fmt.Errorf("注册后 list 里找不到 %s", spec.RegistryID)
	}
	want, ok := spec.Spec.Binary["linux-x86_64"]
	if !ok {
		return nil
	}
	have, ok := got.Spec.Binary["linux-x86_64"]
	if !ok {
		return fmt.Errorf("list 里 %s 缺少 linux-x86_64 分发", spec.RegistryID)
	}
	if !sameStrings(want.Args, have.Args) {
		return fmt.Errorf("注册后 args 不一致：want %v got %v", want.Args, have.Args)
	}
	if want.SHA256 != "" && have.SHA256 != "" && want.SHA256 != have.SHA256 {
		return fmt.Errorf("注册后 sha256 不一致：want %s got %s", want.SHA256, have.SHA256)
	}
	return nil
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// defaultSmoke 用本地已安装的 adapter 跑 ACP 冒烟。
//
// 关键：spec 的 env 块是给「远端 acp-remote 外壳」用的，包含 NODE_OPTIONS
// （--max-old-space-size=128 之类）、BRIDGE_* 等外壳调优变量。这些套到本地
// 直接跑 adapter 上会把 CodeBuddy 的 Node 堆压到 OOM 崩掉（实测 core dump，
// stdout 提前关闭）。因此本地冒烟只带「驱动自己的」认证/模型 env，
// 不继承模板外壳变量；远端路径类目录 env 重定向到临时目录。
func defaultSmoke(ctx context.Context, d Driver, spec Spec, prefix string) SmokeResult {
	env := driverSmokeEnv(d, spec)
	// 驱动的冒烟专用 env 最后覆盖（如把 CODEX_HOME 指到控制面可用目录）。
	for k, v := range d.SmokeEnv {
		env[k] = expandHome(v)
	}
	return RunSmoke(ctx, SmokeOptions{
		Bin:          installedBin(prefix, d),
		Args:         d.ACPArgs,
		Env:          env,
		Authenticate: d.SmokeAuth,
		Prompt:       d.SmokeTest,
	})
}

// driverSmokeEnv 只挑出本地冒烟需要的最小 env：
//   - 认证（gateway-key 的 key/baseURL）；
//   - 模型（ModelEnv 的 key）；
//   - 驱动自身的 Env（如 CODEBUDDY_CONFIG_DIR），但 /work 路径改写为临时目录。
//
// 绝不带 NODE_OPTIONS / BRIDGE_* / UV_THREADPOOL_SIZE 等 acp-remote 外壳变量。
func driverSmokeEnv(d Driver, spec Spec) map[string]string {
	src := map[string]string{}
	if tgt, ok := spec.Spec.Binary["linux-x86_64"]; ok {
		src = tgt.Env
	}
	env := map[string]string{}
	take := func(k string) {
		if k == "" {
			return
		}
		if v, ok := src[k]; ok && v != "" {
			env[k] = v
		}
	}
	if d.Auth.Kind == AuthGatewayKey {
		take(d.Auth.EnvKey)
		for _, k := range d.Auth.ExtraKeyEnvs {
			take(k)
		}
		take(d.Auth.BaseURLEnv)
	}
	if d.ModelConfig.Kind == ModelEnv {
		take(d.ModelConfig.EnvKey)
	}
	for k := range d.Env {
		take(k)
	}

	// 远端路径类目录 env 在本地不可写：改写到临时目录。
	tmp, err := os.MkdirTemp("", "bridge-smoke-cfg-*")
	if err == nil {
		for k, v := range env {
			if strings.HasPrefix(v, "/work") {
				env[k] = filepath.Join(tmp, k)
			}
		}
	}
	return env
}

func orNone(s string) string {
	if s == "" {
		return "（不需要）"
	}
	return s
}
