package main

// MIGRATION-NOALT-RECOVERY-20261218 验收夹具。
//
// 场景：源租约死亡时没有替代租约（只有死候选），Δ 之后一条健康租约出现。
// 旧行为：选路器对「全死候选」立即返回 no_alternative_lease -> 终局错误帧
// （下游读成 auth_required，失败原文见报告）。
// 新行为：墙钟预算内按有界退避继续观察，替代租约出现后自动 session/load
// resume 原会话并继续输出；只有预算耗尽才写结构化 blocked + inbox 事件。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestMigrationNoAltWaitsForReplacementAndResumes(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "5s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "30ms")
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := t.TempDir()
	leaseA := newFakeLease(t, "lease-a", root)
	leaseB := newFakeLease(t, "lease-b", root)
	local := filepath.Join(root, "local")
	remote := filepath.Join(root, "remote-work")
	readyCheckout(t, remote)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := adapterScript(t, root)

	tasksPath := filepath.Join(root, "tasks.jsonl")
	cfg := &acpConfig{
		trace: "t-noalt", tasksPath: tasksPath, agent: "pi",
		remoteCwd: remote, localCwd: local, estMB: 200,
	}
	f := &acpFlags{adapter: adapter, syncMode: "none"}
	r := newAcpRunner(f, cfg, nil, nil, time.Time{}, nil)
	lg := &logRecorder{}
	r.logf = lg.logf
	out := &streamSink{}
	inR, inW := io.Pipe()
	r.setupIO(inR, out)
	r.opts = preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}

	// t 时只有死候选（没有替代租约）；t+Δ 后健康租约 lease-b 才可见。
	// 旧选路器对全死候选立即返回，直接走终局 exhausted（auth_required 类）。
	dead := migrateTargetFixture("colab-dead", sched.ColabLease{Status: "lost"}, "")
	const delta = 120 * time.Millisecond
	var started atomic.Int64
	r.admitFn = func(preflight.Options) []preflight.Target {
		now := time.Now()
		if started.Load() == 0 {
			started.CompareAndSwap(0, now.UnixNano())
		}
		if now.Sub(time.Unix(0, started.Load())) < delta {
			return []preflight.Target{dead}
		}
		return []preflight.Target{leaseB.target}
	}

	done := make(chan struct{})
	var code int
	var fatal string
	go func() {
		defer close(done)
		code, fatal = r.runTargets([]preflight.Target{leaseA.target}, "")
	}()
	write := func(line string) {
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("写 stdin 失败: %v", err)
		}
	}

	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	write(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"` + remote + `","mcpServers":[]}}`)
	if !out.waitFor(t, `"sessionId":"sid-int"`, 30*time.Second) {
		t.Fatalf("session/new 没有应答: %s", out.String())
	}
	sid := "sid-int"
	syncer := r.currentSyncer()
	if syncer == nil {
		t.Fatal("没有同步器")
	}
	seed := filepath.Join(local, fmt.Sprintf("%d_%s.jsonl", time.Now().UnixMilli(), sid))
	content := "{\"type\":\"session\",\"id\":\"" + sid + "\",\"cwd\":\"" + remote + "\",\"timestamp\":\"2026-12-02T00:00:00Z\"}\n" +
		"{\"type\":\"message\",\"id\":\"m1\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n"
	if err := os.WriteFile(seed, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer.mu.Lock()
	syncer.localPath = seed
	syncer.puller.LocalPath = seed
	syncer.mu.Unlock()

	write(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"one"}]}}`)
	if !out.waitFor(t, "from-home-lease-a", 30*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", out.String())
	}
	if !lg.waitFor(t, "SESSION-SYNC-START", 10*time.Second) {
		t.Fatalf("首个 prompt 后应启动持续同步: %v", lg.lines)
	}

	leaseA.kill()
	if !lg.waitFor(t, "MIGRATE-START", 20*time.Second) {
		t.Fatalf("传输死亡后应进入迁移: %v", lg.lines)
	}
	if !lg.waitFor(t, "MIGRATE-NOALT-WAIT", 5*time.Second) {
		t.Fatalf("无替代租约时应进入有界退避观察而不是终局: %v", lg.lines)
	}
	if !lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 30*time.Second) {
		t.Fatalf("替代租约出现后应自动 resume 原会话: %v", lg.lines)
	}
	if strings.Contains(out.String(), "auth_required") || strings.Contains(fatal, "auth_required") {
		t.Fatalf("恢复路径不得出现 auth_required: out=%s fatal=%s", out.String(), fatal)
	}
	if fatal != "" {
		t.Fatalf("恢复路径不应 fatal: %s", fatal)
	}

	// 迁移后原会话继续在 lease-b 上输出（sessionId 未变）。
	write(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"two"}]}}`)
	if !out.waitFor(t, "from-home-lease-b", 20*time.Second) {
		t.Fatalf("迁移后应由 lease-b 继续原会话: %s | %v", out.String(), lg.lines)
	}

	// 收尾：关掉迁移再让 lease-b 死，runTargets 才会返回。
	_ = os.Setenv("BRIDGE_SESSION_MIGRATE", "0")
	leaseB.kill()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("runTargets 没有结束: %v", lg.lines)
	}
	_ = code
}

// 预算真正耗尽：结构化 error_code + blocked stop_reason + lane inbox blocked；
// 不得伪装 auth_required，也不再标 recoverable 被下游当成可重试终局。
func TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "180ms")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "10ms")
	t.Setenv("BRIDGE_LANE_ID", "lane-noalt-fixture")
	state := t.TempDir()
	t.Setenv("BRIDGE_STATE_DIR", state)
	r, tasksFile := testRunner(t, nil)
	r.cfg.localCwd = t.TempDir()
	r.ctx = context.Background()
	var out bytes.Buffer
	r.rawOutWriter = &out
	r.dispatchExternalID = "sid-noalt"
	r.notePromptRequest([]byte(`{"jsonrpc":"2.0","id":"p-noalt","method":"session/prompt","params":{"sessionId":"sid-noalt"}}`))
	dead := migrateTargetFixture("colab-e", sched.ColabLease{Status: "lost"}, "")
	r.admitFn = func(preflight.Options) []preflight.Target { return []preflight.Target{dead} }

	_, _, _, fatal := r.migrateSession(nil, migrateResult(), []preflight.Target{dead}, 0)
	if fatal == nil || fatal.action != stepFatal {
		t.Fatalf("预算耗尽应 fatal: %+v", fatal)
	}
	raw := out.String()
	if strings.Contains(raw, "auth_required") || strings.Contains(raw, `"recoverable":true`) {
		t.Fatalf("预算耗尽是结构化 blocked，不得伪装 auth_required/recoverable: %s", raw)
	}
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != 2 {
		t.Fatalf("应有通知与错误两帧: %s", raw)
	}
	var frame struct {
		Error struct {
			Message string `json:"message"`
			Data    struct {
				ErrorCode   string `json:"error_code"`
				Recoverable bool   `json:"recoverable"`
				StopReason  string `json:"stop_reason"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &frame); err != nil {
		t.Fatalf("错误帧不是 JSON: %v (%s)", err, lines[1])
	}
	d := frame.Error.Data
	if d.ErrorCode != "no_alternative_lease" || d.Recoverable ||
		d.StopReason != "no_alternative_lease_blocked" {
		t.Fatalf("结构化 blocked 字段不对: %+v (%s)", d, lines[1])
	}
	if !strings.Contains(frame.Error.Message, "error_code=no_alternative_lease") {
		t.Fatalf("错误文案仍应保留 error_code: %s", frame.Error.Message)
	}

	// 任务记录终局必须带结构化 error_code。
	recs := readTaskPhases(t, tasksFile)
	last := recs[len(recs)-1]
	if last["phase"] != "end" || last["error_code"] != "no_alternative_lease" {
		t.Fatalf("终局任务记录应带 error_code=no_alternative_lease: %+v", last)
	}

	// lane inbox 写入一条 blocked 事件（v1 格式）。
	matches, err := filepath.Glob(filepath.Join(state, "lane-inbox", "lane-noalt-fixture", "*-blocked-*.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("应写入恰好一条 inbox blocked 事件: matches=%v err=%v", matches, err)
	}
	rawEvent, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var ev map[string]any
	if err := json.Unmarshal(rawEvent, &ev); err != nil {
		t.Fatalf("inbox 事件不是 JSON: %v", err)
	}
	if ev["kind"] != "blocked" || ev["lane_id"] != "lane-noalt-fixture" ||
		ev["marker"] != "no_alternative_lease_blocked" {
		t.Fatalf("inbox blocked 事件字段不对: %+v", ev)
	}
	if ev["error_code"] != "no_alternative_lease" ||
		!strings.Contains(fmt.Sprint(ev["summary"]), "no_alternative_lease") {
		t.Fatalf("inbox summary/error_code 应带结构化原因: %+v", ev)
	}
}
