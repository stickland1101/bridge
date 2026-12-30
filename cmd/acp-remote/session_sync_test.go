package main

// 会话状态持续同步 + 迁移可见性的单元测试（ROOTFIX-L3）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
	"github.com/stickland1101/bridge/internal/sessionfile"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// —— lineTap：turn_end 触发点 ————————————————————————

func TestLineTapDetectsTurnEndOncePerLine(t *testing.T) {
	var got []string
	var mu sync.Mutex
	var down bytes.Buffer
	tap := newLineTap(&down, func(line []byte) {
		mu.Lock()
		got = append(got, string(line))
		mu.Unlock()
	})
	// 故意把一行拆成两次写：半行不应触发，拼好后触发一次。
	if _, err := tap.Write([]byte(`{"type":"session/update","x":`)); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("半行不应触发: %v", got)
	}
	if _, err := tap.Write([]byte("\"turn_end\"}\n")); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.Contains(got[0], "turn_end") {
		t.Fatalf("完整行应触发一次: %v", got)
	}
	// 下游字节必须原样（观察者只读）。
	if down.String() != "{\"type\":\"session/update\",\"x\":\"turn_end\"}\n" {
		t.Fatalf("下游被改写: %q", down.String())
	}
	// 残行由 Flush 兜底。
	if _, err := tap.Write([]byte(`{"stopReason":"end_turn"}`)); err != nil {
		t.Fatal(err)
	}
	if err := tap.Flush(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !strings.Contains(got[1], "stopReason") {
		t.Fatalf("Flush 应交付残行: %v", got)
	}
}

func TestOnSessionLineStartsSyncOnce(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.cfg.agent = "pi"
	// 无会话时不启动。
	r.onSessionLine([]byte(`{"type":"other"}`))
	if s := r.currentSyncer(); s != nil {
		t.Fatal("没有 sessionId 时不应启动同步器")
	}
	r.dispatchMu.Lock()
	r.dispatchExternalID = "sid-turn"
	r.dispatchMu.Unlock()
	r.onSessionLine([]byte(`{"type":"turn_end"}`))
	s := r.currentSyncer()
	if s == nil {
		t.Fatal("turn_end 应触发同步")
	}
	if s.sid != "sid-turn" {
		t.Fatalf("sid = %q", s.sid)
	}
	// 再次触发不应重建（同一 syncers）。
	r.onSessionLine([]byte(`{"type":"turn_end"}`))
	if again := r.currentSyncer(); again != s {
		t.Fatal("同一会话不应重建同步器")
	}
	s.stop()
}

func TestSessionSyncLocalPathAndStop(t *testing.T) {
	dir := t.TempDir()
	r, _ := testRunner(t, nil)
	r.cfg.localCwd = dir
	s := r.startSessionSync("abc-123")
	if s == nil {
		t.Fatal("startSessionSync 返回 nil")
	}
	if !strings.Contains(s.localPath, "abc-123") || !strings.HasSuffix(s.localPath, ".jsonl") {
		t.Fatalf("localPath = %q", s.localPath)
	}
	if got := r.startSessionSync("abc-123"); got != s {
		t.Fatal("同 sid 应复用")
	}
	// 换 sid 时旧的自动停。
	s2 := r.startSessionSync("def-456")
	if s2 == s {
		t.Fatal("换 sid 应重建")
	}
	r.stopSessionSync()
	if r.currentSyncer() != nil {
		t.Fatal("stopSessionSync 应清空")
	}
}

// —— 迁移握手（takeover）————————————————————————

// fakeTakeover 是 TakeoverIO 的脚本化替身：按行记录写入，按脚本回读。
type fakeTakeover struct {
	mu      sync.Mutex
	writes  []string
	replies [][]byte
}

func (f *fakeTakeover) WriteLine(line []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, string(line))
	return nil
}

func (f *fakeTakeover) ReadLine(timeout time.Duration) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.replies) == 0 {
		return nil, errors.New("no more replies")
	}
	out := f.replies[0]
	f.replies = f.replies[1:]
	return out, nil
}

func (f *fakeTakeover) written() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

func TestRunTakeoverSequence(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.cfg.remoteCwd = "/work/proj"
	init := []byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","method":"initialize","params":{"protocolVersion":1}}`)
	mcp := json.RawMessage(`[{"name":"codeg"}]`)
	f := &fakeTakeover{replies: [][]byte{
		[]byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","result":{"protocolVersion":1}}`),
		// session/load 期间的会话回放：必须被吞掉（不报错、不转发）。
		[]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"chunk":"replayed"}}`),
		[]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"chunk":"replayed2"}}`),
		[]byte(`{"jsonrpc":"2.0","id":"bridge-migrate-load","result":{}}`),
	}}
	if err := r.runTakeover(f, init, mcp, "sid-1", "", 30*time.Second, nil); err != nil {
		t.Fatalf("takeover 失败: %v", err)
	}
	w := f.written()
	if len(w) != 3 {
		t.Fatalf("应只写 3 行（initialize/initialized/load），实得 %d: %v", len(w), w)
	}
	if !strings.Contains(w[0], `"method":"initialize"`) {
		t.Fatalf("第一行应是 initialize: %s", w[0])
	}
	if !strings.Contains(w[1], "notifications/initialized") {
		t.Fatalf("第二行应是 notifications/initialized: %s", w[1])
	}
	var load struct {
		Method string `json:"method"`
		Params struct {
			SessionID  string            `json:"sessionId"`
			Cwd        string            `json:"cwd"`
			McpServers []json.RawMessage `json:"mcpServers"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(w[2]), &load); err != nil {
		t.Fatal(err)
	}
	if load.Method != "session/load" || load.Params.SessionID != "sid-1" {
		t.Fatalf("load 报文不对: %s", w[2])
	}
	if load.Params.Cwd != "/work/proj" || len(load.Params.McpServers) != 1 {
		t.Fatalf("load 参数应带 cwd+mcpServers: %s", w[2])
	}
}

func TestRunTakeoverAdapterError(t *testing.T) {
	r, _ := testRunner(t, nil)
	f := &fakeTakeover{replies: [][]byte{
		[]byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","result":{}}`),
		[]byte(`{"jsonrpc":"2.0","id":"bridge-migrate-load","error":{"code":-32602,"message":"Unknown sessionId: x"}}`),
	}}
	err := r.runTakeover(f, nil, nil, "x", "", 30*time.Second, nil)
	if err == nil || !strings.Contains(err.Error(), "Unknown sessionId") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunTakeoverNeedsSessionID(t *testing.T) {
	r, _ := testRunner(t, nil)
	if err := r.runTakeover(&fakeTakeover{}, nil, nil, "", "", 30*time.Second, nil); err == nil {
		t.Fatal("没有 sessionId 时应拒绝")
	}
}

func TestAwaitACPResultSkipsForeignIDs(t *testing.T) {
	f := &fakeTakeover{replies: [][]byte{
		[]byte(`not json at all`),
		[]byte(`{"jsonrpc":"2.0","id":7,"result":{}}`),
		[]byte(`{"jsonrpc":"2.0","id":"bridge-migrate-init","result":{"ok":true}}`),
	}}
	if err := awaitACPResult(f, "bridge-migrate-init", 2*time.Second); err != nil {
		t.Fatalf("err = %v", err)
	}
}

// —— stdin 捕获（迁移时复用 codeg 的原始报文）———————————

func feedInput(t *testing.T, lines ...string) *sessionclient.Input {
	t.Helper()
	in := sessionclient.NewInput(1 << 20)
	in.Feed(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	return in
}

func TestCaptureInitializeLineRewritesID(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.in = feedInput(t,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"fs":true}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work","mcpServers":[{"name":"codeg"}]}}`,
	)
	line := r.captureInitializeLine()
	if len(line) == 0 {
		t.Fatal("应捕获 initialize")
	}
	var msg struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		Params struct {
			ProtocolVersion int `json:"protocolVersion"`
		} `json:"params"`
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		t.Fatal(err)
	}
	if msg.ID != "bridge-migrate-init" || msg.Method != "initialize" || msg.Params.ProtocolVersion != 1 {
		t.Fatalf("报文不对: %s", line)
	}
	// 原始 clientCapabilities 必须保留（不同 codeg 版本能力不同）。
	var raw map[string]any
	if err := json.Unmarshal(line, &raw); err != nil {
		t.Fatal(err)
	}
	params, _ := raw["params"].(map[string]any)
	if params["clientCapabilities"] == nil {
		t.Fatalf("params 丢失: %s", line)
	}

	mcp := r.captureSessionLoadParams()
	if !strings.Contains(string(mcp), "codeg") {
		t.Fatalf("mcpServers = %s", mcp)
	}
}

// —— git 快照 ————————————————————————————————

func TestCaptureGitSnapshot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	run("commit", "--allow-empty", "-q", "-m", "init")
	snap := captureGit(dir)
	if snap == nil || len(snap.Head) != 40 {
		t.Fatalf("snap = %+v", snap)
	}
	if snap.Dirty {
		t.Fatal("刚提交应是干净的")
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// intent-to-add：让 diff HEAD 能看到新文件（未跟踪文件靠工作区 tar 同步）。
	run("add", "-N", "a.txt")
	snap2 := captureGit(dir)
	if snap2 == nil || !snap2.Dirty || !strings.Contains(snap2.Diff, "a.txt") {
		t.Fatalf("未提交改动应进快照: %+v", snap2)
	}
	if snap2.Head != snap.Head {
		t.Fatal("HEAD 不应变化")
	}
	if captureGit(filepath.Join(dir, "nope")) != nil {
		t.Fatal("非 git 目录应返回 nil")
	}
}

func TestWriteGitSnapshot(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	writeGitSnapshot("tr-1", "sid-1", &gitSnapshot{Head: "abc", Dirty: true, Diff: "d"})
	raw, err := os.ReadFile(filepath.Join(dir, ".local", "state", "bridge", "session-git", "tr-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"head":"abc"`) {
		t.Fatalf("内容 = %s", raw)
	}
}

// —— 同步不致命：读失败只记日志 ————————————————————

func TestSyncOnceWithoutClientIsNoop(t *testing.T) {
	r, _ := testRunner(t, nil)
	s := r.startSessionSync("sid-noclient")
	defer s.stop()
	s.syncOnce("tick") // 不应 panic、不应阻塞
}

func TestSessionEventWritesSessionlog(t *testing.T) {
	dir := t.TempDir()
	r, _ := testRunner(t, nil)
	r.cfg.localCwd = dir
	r.sesslog = newTestSessionlog(t, dir)
	r.migrateEvent("start", "lease-a", "lease-b", 3*time.Second, "resumed", false)
	raw := readSessionlog(t, dir)
	if !strings.Contains(raw, "MIGRATE") || !strings.Contains(raw, "from=lease-a") {
		t.Fatalf("sessionlog 缺迁移事件: %s", raw)
	}
}

// —— 迁移准入/预算 ————————————————————————————

func TestMigrationConfigEnv(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "0")
	if migrationConfigFromEnv().enabled {
		t.Fatal("BRIDGE_SESSION_MIGRATE=0 应关闭迁移")
	}
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "90s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_LEASES", "2")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "1s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_ATTEMPTS", "3")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "250ms")
	cfg := migrationConfigFromEnv()
	if !cfg.enabled || cfg.total != 90*time.Second || cfg.maxLeases != 2 || cfg.recheck != time.Second {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.takeoverAttempts != 3 || cfg.takeoverDelay != 250*time.Millisecond {
		t.Fatalf("takeover cfg = %+v", cfg)
	}
}

func TestLeaseKeyPrefersLeaseName(t *testing.T) {
	if got := leaseKey(preflight.Target{Backend: client.Backend{Name: "colab"}}); got != "backend:colab" {
		t.Fatalf("got %q", got)
	}
	if got := leaseKey(preflight.Target{
		Backend: client.Backend{Name: "colab-2"},
		Lease:   schedLease("colab-1"),
	}); got != "lease:colab-1" {
		t.Fatalf("got %q", got)
	}
}

func TestMigrationTargetSkipsTriedLeases(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	var calls int
	r.admitFn = func(preflight.Options) []preflight.Target {
		calls++
		return []preflight.Target{
			{Backend: client.Backend{Name: "a"}, Lease: schedLease("a")},
			{Backend: client.Backend{Name: "b"}, Lease: schedLease("b")},
		}
	}
	got, ok := r.migrationTarget(time.Now().Add(5*time.Second), &migrationTried{source: leaseGeneration{identity: "lease:a"}}, 10*time.Millisecond)
	if !ok || got.Backend.Name != "b" {
		t.Fatalf("应选 b: %+v ok=%v", got, ok)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestMigrationTargetWaitsForRecheckThenGivesUp(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	var calls int
	r.admitFn = func(preflight.Options) []preflight.Target { calls++; return nil }
	start := time.Now()
	if _, ok := r.migrationTarget(time.Now().Add(120*time.Millisecond), &migrationTried{}, 20*time.Millisecond); ok {
		t.Fatal("没有健康租约应返回 false")
	}
	if calls < 2 {
		t.Fatalf("应按 recheck 重试，calls=%d", calls)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("不应超预算: %v", d)
	}
}

// —— 迁移决策：走 handleSessionResult ——————————————————

func TestHandleSessionResultMigratesOnTransportDeath(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	r, _ := testRunner(t, nil)
	s := r.handleSessionResult(nil, sessionclient.Result{
		Code: 1, Reason: "abnormal close (1006)", ErrorCode: "transport_abnormal_close",
		Migratable: true,
	}, 0, twoTargets())
	if s.action != stepMigrate {
		t.Fatalf("action = %v, want stepMigrate", s.action)
	}
}

func TestHandleSessionResultNormalExitDoesNotMigrate(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	r, _ := testRunner(t, nil)
	// 正常退出：Even 若被误标为 Migratable 也不该迁移。
	s := r.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 0, Migratable: true}, 0, twoTargets())
	if s.action != stepExit || s.code != 0 {
		t.Fatalf("action/code = %v/%d", s.action, s.code)
	}
	// 协议错误（不可迁移）：保持原有语义（这里无可回退 → 致命）。
	s = r.handleSessionResult(nil, sessionclient.Result{
		Code: 1, Reason: "stdin offset out of range", ErrorCode: "protocol_error", NeverConnected: true,
	}, 0, twoTargets())
	if s.action != stepFatal {
		t.Fatalf("协议错误不应迁移，action = %v", s.action)
	}
}

func TestHandleSessionResultSwitchOffReverts(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "0")
	r, _ := testRunner(t, nil)
	s := r.handleSessionResult(nil, sessionclient.Result{
		Code: 1, Reason: "resume_expired", ErrorCode: "resume_expired",
		Migratable: true, NeverConnected: true,
	}, 0, twoTargets())
	if s.action != stepFatal {
		t.Fatalf("关掉迁移应回到旧的致命语义，action = %v", s.action)
	}
}

func TestMigrateSessionBudgetExhaustedIsFatal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "60ms")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "10ms")
	r, tasksFile := testRunner(t, nil)
	r.cfg.localCwd = dir
	r.ctx = context.Background()
	r.admitFn = func(preflight.Options) []preflight.Target { return nil }
	deadline := time.Now().Add(3 * time.Second)
	_, _, _, fatal := r.migrateSession(nil, sessionclient.Result{
		Reason: "abnormal close (1006)", ErrorCode: "transport_abnormal_close", Migratable: true,
	}, twoTargets(), 0)
	if fatal == nil || fatal.action != stepFatal {
		t.Fatalf("预算耗尽应 fatal: %+v", fatal)
	}
	if !strings.Contains(fatal.fatal, "迁移预算耗尽") {
		t.Fatalf("fatal = %q", fatal.fatal)
	}
	if time.Now().After(deadline) {
		t.Fatal("预算没有生效")
	}
	recs := readTaskPhases(t, tasksFile)
	if len(recs) == 0 {
		t.Fatal("应有任务记录")
	}
	last := recs[len(recs)-1]
	if last["phase"] != "end" || !strings.Contains(strings.ToLower(toStr(last["error"])), "预算耗尽") {
		t.Fatalf("最后一条应是失败 end 记录: %+v", last)
	}
}

func toStr(v any) string {
	s, _ := v.(string)
	return s
}

func TestWaitBudgetDefaults(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_WAIT", "")
	r, _ := testRunner(t, nil)
	if got := r.waitBudget(&acpFlags{}); got != 10*time.Minute {
		t.Fatalf("默认应排队 10 分钟，得到 %v", got)
	}
	if got := r.waitBudget(&acpFlags{waitMax: time.Minute, waitSet: true}); got != time.Minute {
		t.Fatalf("显式 -wait 应生效，得到 %v", got)
	}
	if got := r.waitBudget(&acpFlags{waitMax: 0, waitSet: true}); got != 0 {
		t.Fatalf("显式 -wait 0 应不排队，得到 %v", got)
	}
	t.Setenv("BRIDGE_DISPATCH_WAIT", "0")
	if got := r.waitBudget(&acpFlags{}); got != 0 {
		t.Fatalf("BRIDGE_DISPATCH_WAIT=0 应关闭排队，得到 %v", got)
	}
	if dispatchRecheck() != 15*time.Second {
		t.Fatalf("recheck 默认应为 15s，得到 %v", dispatchRecheck())
	}
}

// —— 测试小工具 ————————————————————————————————

func schedLease(name string) sched.ColabLease { return sched.ColabLease{Backend: name} }

func newTestSessionlog(t *testing.T, dir string) *sessionlog.Writer {
	t.Helper()
	w := sessionlog.NewWriter(filepath.Join(dir, "sessions.jsonl"), "id-1", dir)
	w.SetTrace("tr-1")
	return w
}

func readSessionlog(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "sessions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// —— ROOTFIX-L3FIX3：首回合死亡兜底 + 迁移后继续 ————————————

func TestStartSessionSyncBootstrapsHeaderImmediately(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(dir, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(dir, ".pi", "agent"))
	r, _ := testRunner(t, nil)
	r.cfg.localCwd = dir
	r.cfg.remoteCwd = "/work/proj"
	s := r.startSessionSync("sid-boot")
	if s == nil {
		t.Fatal("startSessionSync 返回 nil")
	}
	defer r.stopSessionSync()
	data, err := os.ReadFile(s.localPath)
	if err != nil {
		t.Fatalf("会话建立后应立刻有控制面副本: %v", err)
	}
	if id := sessionfile.HeaderID(data); id != "sid-boot" {
		t.Fatalf("header id = %q，内容=%s", id, data)
	}
	// 首回合内死亡（还没有任何 message）也必须可 push：这就是 conv 1816
	// 的 push-session 前置条件。
	pulled, ok := s.puller.ForPush("/work/proj")
	if !ok || sessionfile.HeaderID(pulled) != "sid-boot" {
		t.Fatalf("header-only 会话文件应可 push: ok=%v data=%s", ok, pulled)
	}
}

func TestEnsureBootstrapDoesNotClobberExistingMessages(t *testing.T) {
	dir := t.TempDir()
	r, _ := testRunner(t, nil)
	r.cfg.localCwd = dir
	path := filepath.Join(dir, "100_sid-keep.jsonl")
	content := sessionfile.HeaderLine("sid-keep", "/work", time.Now())
	content = append(content, []byte(`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`+"\n")...)
	if err := sessionfile.WriteLocal(path, content); err != nil {
		t.Fatal(err)
	}
	s := &sessionSyncer{r: r, sid: "sid-keep", localPath: path, puller: &sessionfile.Puller{LocalPath: path}}
	created, err := s.ensureBootstrap()
	if err != nil || created {
		t.Fatalf("已有内容不应重建: created=%v err=%v", created, err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), `"text":"hi"`) {
		t.Fatalf("已有消息被覆盖: %s", got)
	}
}

func TestMigrationResumeInfoDetectsAbortedTail(t *testing.T) {
	cases := []struct {
		name     string
		content  []byte
		degraded bool
		want     bool
		reason   string
	}{
		{
			name: "aborted tail",
			content: []byte(`{"type":"session","id":"sid"}` + "\n" +
				`{"type":"message","message":{"role":"assistant","stopReason":"aborted","content":[]}}` + "\n"),
			want: true, reason: "assistant_aborted",
		},
		{
			name: "completed turn",
			content: []byte(`{"type":"session","id":"sid"}` + "\n" +
				`{"type":"message","message":{"role":"assistant","stopReason":"end_turn","content":[{"type":"text","text":"done"}]}}` + "\n"),
			want: false,
		},
		{
			name:    "header only first-turn death",
			content: sessionfile.HeaderLine("sid", "/work", time.Now()),
			want:    true, reason: "empty_transcript",
		},
		{
			name: "degraded no file",
			want: true, reason: "no_local_file", degraded: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r, _ := testRunner(t, nil)
			r.cfg.localCwd = dir
			r.promptForwarded = true
			path := filepath.Join(dir, "1_sid.jsonl")
			if c.content != nil {
				if err := sessionfile.WriteLocal(path, c.content); err != nil {
					t.Fatal(err)
				}
			}
			r.syncer = &sessionSyncer{r: r, sid: "sid", localPath: path, puller: &sessionfile.Puller{LocalPath: path}}
			got := r.migrationResumeInfo(c.degraded)
			if got.needed != c.want || (c.reason != "" && got.reason != c.reason) {
				t.Fatalf("resumeInfo = %+v, want needed=%v reason=%s", got, c.want, c.reason)
			}
		})
	}
}

func TestTakeoverRetryable(t *testing.T) {
	yes := []string{
		"takeover failed: session/load: read tcp 1->2: i/o timeout",
		"takeover failed: session/load: 等待响应超时（id=bridge-migrate-load）",
		"takeover failed: unexpected EOF",
	}
	for _, s := range yes {
		if !takeoverRetryable(s) {
			t.Errorf("应可重试: %s", s)
		}
	}
	no := []string{
		"takeover failed: session/load: adapter 返回错误 -32602: Unknown sessionId",
		"resume_expired",
		"abnormal close (1006)",
	}
	for _, s := range no {
		if takeoverRetryable(s) {
			t.Errorf("不应重试: %s", s)
		}
	}
}
