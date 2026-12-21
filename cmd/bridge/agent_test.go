package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/agents"
	"github.com/stickland1101/bridge/internal/sched"
)

// fakeAgentAPI 是 agentAPI 的内存实现，记录调用顺序便于断言回滚。
type fakeAgentAPI struct {
	registered []sched.CodegCustomAgent
	agents     []sched.CodegAgent
	conns      []sched.CodegConnection

	saveErr     error
	deleteErr   error
	listErr     error
	settingsErr error

	// saveMutate 在 SaveCustomAgent 落盘前篡改条目，用于构造核对失败。
	saveMutate func(*sched.CodegCustomAgent)
	// onList 在每次 ListConnections 前回调，用于模拟会话结束。
	onList func()

	saves   []json.RawMessage
	deletes []string
	enable  []string
	ops     []string
}

func (f *fakeAgentAPI) ListCustomAgents(ctx context.Context) ([]sched.CodegCustomAgent, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]sched.CodegCustomAgent(nil), f.registered...), nil
}

func (f *fakeAgentAPI) SaveCustomAgent(ctx context.Context, raw json.RawMessage) error {
	f.ops = append(f.ops, "save")
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saves = append(f.saves, append(json.RawMessage(nil), raw...))
	var doc struct {
		RegistryID       string          `json:"registryId"`
		Name             string          `json:"name"`
		Version          string          `json:"version"`
		DistributionKind string          `json:"distributionKind"`
		Spec             json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for i := range f.registered {
		if f.registered[i].RegistryID == doc.RegistryID {
			f.registered[i].Spec = doc.Spec
			if f.saveMutate != nil {
				f.saveMutate(&f.registered[i])
			}
			return nil
		}
	}
	entry := sched.CodegCustomAgent{
		RegistryID: doc.RegistryID, AgentType: "custom:" + doc.RegistryID,
		Name: doc.Name, Version: doc.Version, DistributionKind: doc.DistributionKind, Spec: doc.Spec,
	}
	if f.saveMutate != nil {
		f.saveMutate(&entry)
	}
	f.registered = append(f.registered, entry)
	return nil
}

func (f *fakeAgentAPI) DeleteCustomAgent(ctx context.Context, registryID string) error {
	f.ops = append(f.ops, "delete")
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deletes = append(f.deletes, registryID)
	out := f.registered[:0]
	for _, a := range f.registered {
		if normalizeAgentID(a.RegistryID) != normalizeAgentID(registryID) {
			out = append(out, a)
		}
	}
	f.registered = out
	return nil
}

func (f *fakeAgentAPI) ListAgents(ctx context.Context) ([]sched.CodegAgent, error) {
	return append([]sched.CodegAgent(nil), f.agents...), nil
}

func (f *fakeAgentAPI) SetAgentEnabled(ctx context.Context, agentType string, enabled bool) error {
	f.ops = append(f.ops, "setenabled")
	if f.settingsErr != nil {
		return f.settingsErr
	}
	f.enable = append(f.enable, agentType)
	for i := range f.agents {
		if f.agents[i].AgentType == agentType {
			f.agents[i].Enabled = enabled
		}
	}
	return nil
}

func (f *fakeAgentAPI) ListConnections(ctx context.Context) ([]sched.CodegConnection, error) {
	if f.onList != nil {
		f.onList()
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]sched.CodegConnection(nil), f.conns...), nil
}

func (f *fakeAgentAPI) deleteCount() int { return len(f.deletes) }

// newTestDeps 建立一套隔离的 deps：所有路径都在 t.TempDir 下。
func newTestDeps(t *testing.T) *agentDeps {
	t.Helper()
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	configDir := filepath.Join(root, "config")
	for _, d := range []string{stateDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	return &agentDeps{
		API:            &fakeAgentAPI{},
		Now:            func() time.Time { return now },
		Out:            &out,
		Home:           root,
		StateDir:       stateDir,
		ConfigDir:      configDir,
		ManifestPath:   filepath.Join(configDir, "remote-agents.yaml"),
		DisabledDir:    filepath.Join(stateDir, "disabled"),
		TranscriptsDir: filepath.Join(root, "transcripts"),
		BinariesDir:    filepath.Join(root, "binaries"),
		Poll:           time.Millisecond,
		RemoteCheck:    func(context.Context, string) (bool, string, error) { return true, "test", nil },
		Smoke:          func(context.Context, string, time.Duration) error { return nil },
		PurgeRemote:    func(context.Context, string) error { return nil },
	}
}

// writeSpecFile 在活跃位置写一份合法的 spec。
func writeSpecFile(t *testing.T, deps *agentDeps, id, sha string, args []string) string {
	t.Helper()
	spec := map[string]any{
		"registryId":       id,
		"name":             id,
		"version":          "0.1.0",
		"distributionKind": "binary",
		"spec": map[string]any{"binary": map[string]any{
			"linux-x86_64": map[string]any{
				"archive": "http://example/acp-remote.tar.gz",
				"cmd":     "./acp-remote",
				"args":    args,
				"env":     map[string]string{},
				"sha256":  sha,
			},
		}},
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	p := deps.specPath(id)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func baseOpts() agentOptions {
	return agentOptions{StaleAfter: 15 * time.Minute, DrainTimeout: time.Second}
}

const shaA = "c24af523a24b66a8a042314f889d3daf0240d1f054d414d390df93abd40c0760"
const shaB = "1111111111111111111111111111111111111111111111111111111111111111"

func TestAgentLoadRegistersAndVerifies(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-load", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)

	if err := agentLoad(context.Background(), deps, "TEST-load", baseOpts()); err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(api.saves) != 1 {
		t.Fatalf("saves = %d, want 1", len(api.saves))
	}
	if len(api.registered) != 1 || api.registered[0].RegistryID != "TEST-load" {
		t.Fatalf("registered = %+v", api.registered)
	}
	if deps.API.(*fakeAgentAPI).deleteCount() != 0 {
		t.Fatalf("不应 delete")
	}
}

func TestAgentLoadIdempotentWhenSpecMatches(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-idem", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	// 预置一份完全一致的注册。
	spec := mustSpecJSON(t, "TEST-idem", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-idem", Spec: spec}}

	if err := agentLoad(context.Background(), deps, "TEST-idem", baseOpts()); err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(api.saves) != 0 {
		t.Fatalf("sha/args 一致时不应 save，实际 %d 次", len(api.saves))
	}
}

func TestAgentLoadMissingSpecFails(t *testing.T) {
	deps := newTestDeps(t)
	err := agentLoad(context.Background(), deps, "TEST-missing", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "未找到") {
		t.Fatalf("err = %v", err)
	}
}

func TestAgentLoadSpecIDMismatchFails(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "OTHER-id", shaA, []string{"-adapter", "/work/test"})
	// 请求一个 spec 文件不匹配的 id，需先复制一份到该 id 的路径下。
	raw, _ := os.ReadFile(deps.specPath("OTHER-id"))
	if err := os.WriteFile(deps.specPath("TEST-mismatch"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	err := agentLoad(context.Background(), deps, "TEST-mismatch", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("err = %v", err)
	}
}

func TestAgentLoadRemoteMissingFails(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-remote", shaA, []string{"-adapter", "/work/missing"})
	deps.RemoteCheck = func(context.Context, string) (bool, string, error) { return false, "colab", nil }
	err := agentLoad(context.Background(), deps, "TEST-remote", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "远端产物不存在") {
		t.Fatalf("err = %v", err)
	}
	if len(deps.API.(*fakeAgentAPI).saves) != 0 {
		t.Fatal("远端缺失时不应 save")
	}
}

func TestAgentLoadSkipRemoteCheck(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-skip", shaA, []string{"-adapter", "/work/missing"})
	deps.RemoteCheck = func(context.Context, string) (bool, string, error) {
		t.Fatal("skip-remote-check 时不应调用远端检查")
		return false, "", nil
	}
	opts := baseOpts()
	opts.SkipRemoteCheck = true
	if err := agentLoad(context.Background(), deps, "TEST-skip", opts); err != nil {
		t.Fatalf("load: %v", err)
	}
}

// 注册后核对不一致 → 必须回滚：原本不存在就 delete 掉刚注册的。
func TestAgentLoadVerifyMismatchRollsBackNewRegistration(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-rb-new", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	// save 实际写入的提示是 shaB：核对必然失败。
	api.saveMutate = func(c *sched.CodegCustomAgent) {
		c.Spec = mustSpecJSON(t, "TEST-rb-new", shaB, []string{"-adapter", "/work/test"})
	}

	err := agentLoad(context.Background(), deps, "TEST-rb-new", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "回滚") {
		t.Fatalf("err = %v", err)
	}
	if !contains(api.ops, "save") || !contains(api.ops, "delete") {
		t.Fatalf("ops = %v, want save then delete", api.ops)
	}
	if len(api.registered) != 0 {
		t.Fatalf("回滚后不应残留注册: %+v", api.registered)
	}
}

// 原本已存在 → 核对不一致时必须还原旧 spec，而不是删除。
func TestAgentLoadVerifyMismatchRestoresPrior(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-rb-prior", shaA, []string{"-adapter", "/work/new"})
	api := deps.API.(*fakeAgentAPI)
	priorSpec := mustSpecJSON(t, "TEST-rb-prior", shaB, []string{"-adapter", "/work/old"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-rb-prior", Spec: priorSpec}}
	// 只篡改第一次 save（新 spec），回滚那次必须写回真实旧 spec。
	mutated := 0
	api.saveMutate = func(c *sched.CodegCustomAgent) {
		mutated++
		if mutated == 1 {
			c.Spec = mustSpecJSON(t, "TEST-rb-prior", shaA+"bad", []string{"-adapter", "/work/new"})
		}
	}

	err := agentLoad(context.Background(), deps, "TEST-rb-prior", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "已回滚到原注册") {
		t.Fatalf("err = %v", err)
	}
	if len(api.registered) != 1 {
		t.Fatalf("必须保留注册项: %+v", api.registered)
	}
	info, perr := sched.SummarizeCustomAgentSpec(api.registered[0].Spec)
	if perr != nil {
		t.Fatal(perr)
	}
	if info.SHA256 != shaB {
		t.Fatalf("应还原旧 sha=%s，实际 %s", shaB, info.SHA256)
	}
	if len(api.deletes) != 0 {
		t.Fatalf("不应 delete 原有注册")
	}
}

func TestAgentLoadSmokeFailureRollsBack(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-smoke", shaA, []string{"-adapter", "/work/test"})
	deps.Smoke = func(context.Context, string, time.Duration) error { return errors.New("boom") }
	err := agentLoad(context.Background(), deps, "TEST-smoke", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "冒烟失败") {
		t.Fatalf("err = %v", err)
	}
	if len(deps.API.(*fakeAgentAPI).registered) != 0 {
		t.Fatalf("冒烟失败后应回滚注册")
	}
}

// ---------------- unload ----------------

func TestAgentUnloadRefusesLiveSession(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-live", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-live", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-live", Spec: spec}}
	api.conns = []sched.CodegConnection{{ID: "sess-live-1", AgentType: "custom:TEST-live", Status: "prompting"}}

	err := agentUnload(context.Background(), deps, "TEST-live", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "活会话") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "sess-live-1") {
		t.Fatalf("必须报出会话 id: %v", err)
	}
	if api.deleteCount() != 0 {
		t.Fatal("有活会话时绝不能 delete")
	}
	if _, statErr := os.Stat(deps.specPath("TEST-live")); statErr != nil {
		t.Fatal("拒绝卸载时 spec 文件应保持原样")
	}
}

// list_connections 漏报时，transcript 还在跑（最后一条不是 turn_end）也必须拦住。
func TestAgentUnloadTranscriptCatchesMissedLiveSession(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-tx", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-tx", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-tx", Spec: spec}}
	// 连接表故意为空（漏报），transcript 仍在跑。
	writeTranscript(t, deps, "TEST-tx", "sess-tx-1", `{"v":1,"k":"header"}`, `{"t":1,"k":"update","p":{}}`)

	err := agentUnload(context.Background(), deps, "TEST-tx", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "活会话") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "sess-tx-1") {
		t.Fatalf("必须报出 transcript 会话 id: %v", err)
	}
	if api.deleteCount() != 0 {
		t.Fatal("transcript 仍活跃时绝不能 delete")
	}
}

// 陈旧 transcript（超过时效窗口）不应拦住卸载。
func TestAgentUnloadStaleTranscriptDoesNotBlock(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-stale", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-stale", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-stale", Spec: spec}}
	p := writeTranscript(t, deps, "TEST-stale", "sess-old", `{"t":1,"k":"update","p":{}}`)
	old := deps.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if err := agentUnload(context.Background(), deps, "TEST-stale", baseOpts()); err != nil {
		t.Fatalf("陈旧 transcript 不应阻止卸载: %v", err)
	}
	if api.deleteCount() != 1 {
		t.Fatalf("deletes = %d, want 1", api.deleteCount())
	}
}

func TestAgentUnloadArchivesSpecKeepsCache(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-arc", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-arc", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-arc", Spec: spec}}
	cache := deps.cachePath("TEST-arc")
	if err := os.MkdirAll(filepath.Join(cache, "0.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := agentUnload(context.Background(), deps, "TEST-arc", baseOpts()); err != nil {
		t.Fatalf("unload: %v", err)
	}
	if _, err := os.Stat(deps.specPath("TEST-arc")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("活跃 spec 应已移走")
	}
	if _, err := os.Stat(deps.disabledPath("TEST-arc")); err != nil {
		t.Fatalf("spec 应归档到 disabled/: %v", err)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("默认应保留缓存: %v", err)
	}
	if api.deleteCount() != 1 {
		t.Fatalf("deletes = %d", api.deleteCount())
	}
}

func TestAgentUnloadPurgeRemovesCacheAndRemote(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-purge", shaA, []string{"-adapter", "/work/purge-me"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-purge", shaA, []string{"-adapter", "/work/purge-me"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-purge", Spec: spec}}
	cache := deps.cachePath("TEST-purge")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	var remoteArg string
	deps.PurgeRemote = func(_ context.Context, a string) error { remoteArg = a; return nil }

	opts := baseOpts()
	opts.Purge = true
	if err := agentUnload(context.Background(), deps, "TEST-purge", opts); err != nil {
		t.Fatalf("unload: %v", err)
	}
	if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("--purge 应删除缓存")
	}
	if remoteArg != "/work/purge-me" {
		t.Fatalf("远端清理由 adapter 驱动，got %q", remoteArg)
	}
}

func TestAgentUnloadRejectsResidentWithoutForce(t *testing.T) {
	deps := newTestDeps(t)
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "TEST-resident", Resident: true, Adapter: "/work/test"},
	}}); err != nil {
		t.Fatal(err)
	}
	writeSpecFile(t, deps, "TEST-resident", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-resident", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-resident", Spec: spec}}

	err := agentUnload(context.Background(), deps, "TEST-resident", baseOpts())
	if err == nil || !strings.Contains(err.Error(), "常驻") {
		t.Fatalf("err = %v", err)
	}
	if api.deleteCount() != 0 {
		t.Fatal("常驻 agent 默认不能被卸载")
	}

	opts := baseOpts()
	opts.Force = true
	if err := agentUnload(context.Background(), deps, "TEST-resident", opts); err != nil {
		t.Fatalf("force unload: %v", err)
	}
	if api.deleteCount() != 1 {
		t.Fatalf("force 后应 delete，got %d", api.deleteCount())
	}
}

func TestAgentUnloadDrainDisablesThenWaits(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-drain", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-drain", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-drain", Spec: spec}}
	api.agents = []sched.CodegAgent{{AgentType: "custom:TEST-drain", Enabled: true}}
	// 第一次查询有活会话，之后消失：drain 应等到它结束。
	calls := 0
	api.conns = []sched.CodegConnection{{ID: "sess-drain", AgentType: "custom:TEST-drain", Status: "prompting"}}
	deps.Poll = time.Millisecond
	origList := api.conns
	api.onList = func() {
		calls++
		if calls > 1 {
			api.conns = nil
		}
	}
	_ = origList

	opts := baseOpts()
	opts.Drain = true
	opts.DrainTimeout = 2 * time.Second
	if err := agentUnload(context.Background(), deps, "TEST-drain", opts); err != nil {
		t.Fatalf("drain unload: %v", err)
	}
	if !contains(api.enable, "custom:TEST-drain") {
		t.Fatalf("drain 必须先禁新建会话: %v", api.enable)
	}
	if api.deleteCount() != 1 {
		t.Fatalf("deletes = %d, want 1", api.deleteCount())
	}
}

func TestAgentUnloadDrainTimeoutFails(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-drain-to", shaA, []string{"-adapter", "/work/test"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-drain-to", shaA, []string{"-adapter", "/work/test"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-drain-to", Spec: spec}}
	api.agents = []sched.CodegAgent{{AgentType: "custom:TEST-drain-to", Enabled: true}}
	api.conns = []sched.CodegConnection{{ID: "sess-forever", AgentType: "custom:TEST-drain-to", Status: "prompting"}}

	opts := baseOpts()
	opts.Drain = true
	opts.DrainTimeout = 5 * time.Millisecond
	opts.StaleAfter = time.Hour
	// 让时钟每轮前进 10ms，几轮后必然超过 deadline。
	step := 0
	deps.Now = func() time.Time {
		step++
		return baseNow.Add(time.Duration(step) * 10 * time.Millisecond)
	}
	err := agentUnload(context.Background(), deps, "TEST-drain-to", opts)
	if err == nil || !strings.Contains(err.Error(), "drain 超时") {
		t.Fatalf("err = %v", err)
	}
	if api.deleteCount() != 0 {
		t.Fatal("drain 超时不能 delete")
	}
}

var baseNow = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

func TestAgentUnloadRefusesWhenRegistryReadFails(t *testing.T) {
	deps := newTestDeps(t)
	api := deps.API.(*fakeAgentAPI)
	api.listErr = errors.New("codeg down")
	err := agentUnload(context.Background(), deps, "TEST-x", baseOpts())
	if err == nil {
		t.Fatal("读取注册表失败时必须报错")
	}
}

// ---------------- list / status ----------------

func TestAgentListMergesManifestAndRegistry(t *testing.T) {
	deps := newTestDeps(t)
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "pi-remote", Resident: true, Adapter: "/work/pi"},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	api.registered = []sched.CodegCustomAgent{{RegistryID: "opencode-remote", AgentType: "custom:opencode-remote"}}
	api.agents = []sched.CodegAgent{{AgentType: "custom:pi-remote", Enabled: true}}

	if err := agentList(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("list: %v", err)
	}
	out := deps.Out.(*strings.Builder).String()
	if !strings.Contains(out, "pi-remote") || !strings.Contains(out, "opencode-remote") {
		t.Fatalf("list 输出应同时包含清单与注册表项:\n%s", out)
	}
}

func TestAgentStatusReportsLiveAndSpec(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-status", shaA, []string{"-adapter", "/work/status"})
	api := deps.API.(*fakeAgentAPI)
	spec := mustSpecJSON(t, "TEST-status", shaA, []string{"-adapter", "/work/status"})
	api.registered = []sched.CodegCustomAgent{{RegistryID: "TEST-status", Spec: spec}}
	api.agents = []sched.CodegAgent{{AgentType: "custom:TEST-status", Enabled: true}}

	opts := baseOpts()
	opts.JSON = true
	if err := agentStatus(context.Background(), deps, "TEST-status", opts); err != nil {
		t.Fatalf("status: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(deps.Out.(*strings.Builder).String()), &got); err != nil {
		t.Fatalf("status 应输出合法 JSON: %v\n%s", err, deps.Out.(*strings.Builder).String())
	}
	if got["registered"] != true {
		t.Fatalf("registered = %v", got["registered"])
	}
	if got["enabled"] != true {
		t.Fatalf("enabled = %v", got["enabled"])
	}
}

// ---------------- reconcile ----------------

func TestAgentReconcileRegistersMissingResident(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "pi-remote", shaA, []string{"-adapter", "/work/pi"})
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "pi-remote", Resident: true, Adapter: "/work/pi"},
		{RegistryID: "opencode-remote", Resident: false, Adapter: "/work/opencode"},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	api.agents = []sched.CodegAgent{{AgentType: "custom:pi-remote", Enabled: false}}

	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(api.registered) != 1 || api.registered[0].RegistryID != "pi-remote" {
		t.Fatalf("应补注册 pi-remote: %+v", api.registered)
	}
	if !contains(api.enable, "custom:pi-remote") {
		t.Fatal("resident 被禁用后应重新 enable")
	}
}

func TestAgentReconcileFixesDrift(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "pi-remote", shaA, []string{"-adapter", "/work/pi-new"})
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "pi-remote", Resident: true, Adapter: "/work/pi-new"},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	// 注册表里是旧 args/sha。
	api.registered = []sched.CodegCustomAgent{{RegistryID: "pi-remote", Spec: mustSpecJSON(t, "pi-remote", shaB, []string{"-adapter", "/work/pi-old"})}}
	api.agents = []sched.CodegAgent{{AgentType: "custom:pi-remote", Enabled: true}}

	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	info, err := sched.SummarizeCustomAgentSpec(api.registered[0].Spec)
	if err != nil {
		t.Fatal(err)
	}
	if info.SHA256 != shaA || info.Adapter != "/work/pi-new" {
		t.Fatalf("应修正为 spec 文件的版本: %+v", info)
	}
}

func TestAgentReconcileSkipsOnDemand(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "opencode-remote", shaA, []string{"-adapter", "/work/opencode"})
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "opencode-remote", Resident: false, Adapter: "/work/opencode"},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(api.saves) != 0 {
		t.Fatal("on-demand agent 不在 reconcile 范围内")
	}
}

func TestAgentReconcileWritesDefaultManifest(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "pi-remote", shaA, []string{"-adapter", "/work/pi"})
	writeSpecFile(t, deps, "claude-remote", shaA, []string{"-adapter", "/work/claude"})
	if _, err := os.Stat(deps.ManifestPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("前置条件：清单应不存在")
	}
	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	m, ok, err := loadManifest(deps.ManifestPath)
	if err != nil || !ok {
		t.Fatalf("应生成默认清单: ok=%v err=%v", ok, err)
	}
	if len(m.Agents) == 0 {
		t.Fatal("默认清单不应为空")
	}
	for _, a := range m.Agents {
		if a.RegistryID == "qoder-remote" {
			t.Fatal("默认清单不应含 qoder-remote（另一协调员负责）")
		}
	}
}

// ---------------- 辅助 ----------------

func mustSpecJSON(t *testing.T, id, sha string, args []string) json.RawMessage {
	t.Helper()
	spec := map[string]any{"binary": map[string]any{
		"linux-x86_64": map[string]any{
			"archive": "http://example/acp-remote.tar.gz",
			"cmd":     "./acp-remote",
			"args":    args,
			"sha256":  sha,
		},
	}}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeTranscript(t *testing.T, deps *agentDeps, agentID, sessionID string, lines ...string) string {
	t.Helper()
	dir := deps.transcriptPath(agentID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, sessionID+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// mtime 对齐 deps.Now()，否则真实的“现在”与测试时钟相差数小时，
	// 新鲜度窗口会把刚写的 transcript 判成陈旧。
	ts := deps.Now()
	if err := os.Chtimes(p, ts, ts); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestLiveFromTranscriptsIgnoresGzipArchive：保留治理契约——新鲜的
// .jsonl.gz（已结算归档）绝不判活；同尾巴的明文 .jsonl 仍判活（对照组）。
func TestLiveFromTranscriptsIgnoresGzipArchive(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	midTurn := []byte(`{"k":"update","p":{"sessionUpdate":"agent_message_chunk"}}` + "\n")
	plain := filepath.Join(dir, "live-plain.jsonl")
	archived := filepath.Join(dir, "archived.jsonl.gz")
	for _, p := range []string{plain, archived} {
		if err := os.WriteFile(p, midTurn, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatal(err)
		}
	}
	live, err := liveFromTranscripts(dir, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 1 || live[0].ID != "live-plain" {
		t.Fatalf("只应判活明文会话，got %+v", live)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// agent create 的驱动表必须包含 codebuddy-remote，且默认按需。
func TestAgentCommandKnowsCodebuddy(t *testing.T) {
	d, ok := agents.Get("codebuddy-remote")
	if !ok {
		t.Fatal("cmd/bridge 依赖的驱动表里没有 codebuddy-remote")
	}
	if d.Resident {
		t.Error("codebuddy-remote 默认应按需")
	}
}

// cmdAgent 只接管 create/list；其余子命令应走通用层而非本文件。
// 这里只验证分派不会 panic 在未知参数上（help 走 usage）。
func TestAgentUsageMentionsCreateAndList(t *testing.T) {
	for _, want := range []string{"create", "list"} {
		if !containsStr(agentUsage, want) {
			t.Errorf("usage 缺 %q", want)
		}
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// ---------------- agent-ops 消费 ----------------

// queueOp 往 deps 的意向队列写一条 op。
func queueOp(t *testing.T, deps *agentDeps, op agents.Op) agents.Op {
	t.Helper()
	got, err := agents.AppendOp(deps.opsPath(), op)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// opByID 从队列里取一条 op（队列新在前，顺序无关）。
func opByID(t *testing.T, deps *agentDeps, id string) agents.Op {
	t.Helper()
	ops, err := agents.ReadOps(deps.opsPath(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range ops {
		if op.ID == id {
			return op
		}
	}
	t.Fatalf("队列里找不到 op %s", id)
	return agents.Op{}
}

func statusRec(t *testing.T, deps *agentDeps, id string) agents.AgentStatusRec {
	t.Helper()
	st, err := agents.LoadStatusFile(deps.statusPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range st.Agents {
		if normalizeAgentID(r.RegistryID) == id {
			return r
		}
	}
	t.Fatalf("状态文件里找不到 %s: %+v", id, st.Agents)
	return agents.AgentStatusRec{}
}

func TestAgentReconcileConsumesLoadOp(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-load-op", shaA, []string{"-adapter", "/work/test"})
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "TEST-load-op", Resident: false, Adapter: "/work/test"},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	api.agents = []sched.CodegAgent{{AgentType: "custom:TEST-load-op", Enabled: true}}

	op := queueOp(t, deps, agents.Op{Kind: agents.OpLoad, RegistryID: "TEST-load-op", Actor: "tester"})

	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(api.registered) != 1 || api.registered[0].RegistryID != "TEST-load-op" {
		t.Fatalf("load op 应真正注册: %+v", api.registered)
	}
	got := opByID(t, deps, op.ID)
	if got.Status != agents.OpDone || got.Result != "loaded" || got.UpdatedAt == 0 {
		t.Fatalf("op 应写回 done: %+v", got)
	}
	if rec := statusRec(t, deps, "TEST-load-op"); rec.Registration != agents.RegLoaded {
		t.Fatalf("状态文件应写回 loaded: %+v", rec)
	}

	// 第二次 reconcile：done 的 op 不再执行（幂等）。
	saves := len(api.saves)
	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if len(api.saves) != saves {
		t.Fatalf("done 的 op 不应再执行（save 次数 %d -> %d）", saves, len(api.saves))
	}
}

func TestAgentReconcileUnloadOpBlockedByLiveSession(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-unload-live", shaA, []string{"-adapter", "/work/live"})
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "TEST-unload-live", Resident: false, Adapter: "/work/live"},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	api.registered = []sched.CodegCustomAgent{{
		RegistryID: "TEST-unload-live", AgentType: "custom:TEST-unload-live",
		Spec: mustSpecJSON(t, "TEST-unload-live", shaA, []string{"-adapter", "/work/live"}),
	}}
	api.conns = []sched.CodegConnection{{
		ID: "sess-live-1", AgentType: "custom:TEST-unload-live", Status: "prompting",
	}}

	op := queueOp(t, deps, agents.Op{Kind: agents.OpUnload, RegistryID: "TEST-unload-live"})

	err := agentReconcile(context.Background(), deps, baseOpts())
	if err == nil {
		t.Fatal("活会话挡住 unload 时 reconcile 应报失败")
	}
	got := opByID(t, deps, op.ID)
	if got.Status != agents.OpFailed || !strings.Contains(got.Error, "活会话") {
		t.Fatalf("unload op 应 failed 且说明活会话: %+v", got)
	}
	if api.deleteCount() != 0 {
		t.Fatal("被活会话挡住时绝不能 delete")
	}
	if len(api.registered) != 1 {
		t.Fatal("注册项应保持不变")
	}
	if rec := statusRec(t, deps, "TEST-unload-live"); rec.Error == "" {
		t.Fatalf("状态文件应记录失败原因: %+v", rec)
	}
}

func TestAgentReconcileResidentOpUpdatesManifest(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "TEST-resident", shaA, []string{"-adapter", "/work/res"})
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "TEST-resident", Resident: false, Adapter: "/work/res"},
	}}); err != nil {
		t.Fatal(err)
	}
	op := queueOp(t, deps, agents.Op{
		Kind: agents.OpResident, RegistryID: "TEST-resident",
		Args: map[string]any{"resident": true},
	})
	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := opByID(t, deps, op.ID)
	if got.Status != agents.OpDone || got.Result != "resident=true" {
		t.Fatalf("resident op 应 done: %+v", got)
	}
	mf, err := agents.LoadManifest(deps.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := mf.Get("TEST-resident")
	if !ok || !entry.Resident || entry.Adapter != "/work/res" {
		t.Fatalf("manifest 应保留 adapter 并置 resident: %+v ok=%v", entry, ok)
	}
}

func TestAgentReconcileSkipsNonPendingOps(t *testing.T) {
	deps := newTestDeps(t)
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "TEST-done", Resident: false},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	queueOp(t, deps, agents.Op{Kind: agents.OpUnload, RegistryID: "TEST-done", Status: agents.OpDone})

	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(api.ops) != 0 {
		t.Fatalf("非 pending 的 op 不应执行: %v", api.ops)
	}
}

func TestAgentReconcileMissingOpsFileIsNoop(t *testing.T) {
	deps := newTestDeps(t)
	writeSpecFile(t, deps, "pi-remote", shaA, []string{"-adapter", "/work/pi"})
	if err := writeManifest(deps.ManifestPath, remoteAgentManifest{Agents: []remoteAgentEntry{
		{RegistryID: "pi-remote", Resident: true, Adapter: "/work/pi"},
	}}); err != nil {
		t.Fatal(err)
	}
	api := deps.API.(*fakeAgentAPI)
	api.agents = []sched.CodegAgent{{AgentType: "custom:pi-remote", Enabled: true}}
	if err := agentReconcile(context.Background(), deps, baseOpts()); err != nil {
		t.Fatalf("没有队列文件时 reconcile 不应报错: %v", err)
	}
}
