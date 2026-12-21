package main

// FI-FIX-20261206 单测（二）：耗尽后自动重驱一次、可恢复类 stopReason/code 区分、
// 以及「session/load 超时 → 同租约重试成功（不换租约、不耗尽）」的端到端用例。

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// 耗尽时若还有在途 prompt，应自动重驱一次（而不是把连接交给僵尸态）。
func TestFIExhaustionRedrivesOncePendingPrompt(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "3s")
	// 旧夹具只验证耗尽重驱与终局帧；显式关闭无替代挂起。
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_LEASES", "1")
	t.Setenv("BRIDGE_MIGRATE_LOAD_BUDGET", "200ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "10ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "10ms")
	r, _ := testRunner(t, nil)
	r.cfg.localCwd = t.TempDir()
	r.ctx = context.Background()
	lg := &logRecorder{}
	r.logf = lg.logf
	var out bytes.Buffer
	r.rawOutWriter = &out
	// 有在途 prompt：耗尽后必须重驱一次。
	r.dispatchMu.Lock()
	r.promptForwarded = true
	r.dispatchMu.Unlock()
	r.dispatchExternalID = "sid-redrive"
	r.notePromptRequest([]byte(`{"jsonrpc":"2.0","id":"p-re","method":"session/prompt","params":{"sessionId":"sid-redrive"}}`))
	// 源租约已死，候选是另一条（prepare 会失败，用于快速烧名额）。
	dead := migrateTargetFixture("colab-a", sched.ColabLease{Status: "lost"}, "")
	alive := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active"}, failingBackend(t))
	r.admitFn = func(preflight.Options) []preflight.Target { return []preflight.Target{alive} }

	_, _, _, fatal := r.migrateSession(nil, migrateResult(), []preflight.Target{dead}, 0)
	if fatal == nil {
		t.Fatal("prepare 全失败应 fatal")
	}
	if got := lg.count("MIGRATE-REDRIVE"); got != 1 {
		t.Fatalf("有在途 prompt 时应重驱恰好 1 次，实得 %d: %v", got, lg.lines)
	}
	if !lg.has("MIGRATE-EXHAUSTED") {
		t.Fatalf("重驱后仍失败应登记 exhausted: %v", lg.lines)
	}
	// 可恢复类：结构化标注 recoverable=true 且 stop_reason 与 auth_required 可区分。
	if !bytes.Contains(out.Bytes(), []byte(`"recoverable":true`)) {
		t.Fatalf("耗尽帧应带 recoverable=true: %s", out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte(`"stop_reason":"migration_exhausted_recoverable"`)) {
		t.Fatalf("耗尽帧应带可判读的 stop_reason: %s", out.String())
	}
	if bytes.Contains(out.Bytes(), []byte("auth_required")) {
		t.Fatalf("可恢复耗尽不得伪装成鉴权失败: %s", out.String())
	}
}

// surfaceFatalRecoverable：可恢复/永久两类必须能被监督层区分。
func TestFISurfaceFatalRecoverableDistinguishesCode(t *testing.T) {
	r, _ := testRunner(t, nil)
	var out bytes.Buffer
	r.rawOutWriter = &out
	r.dispatchExternalID = "sid-f"
	r.notePromptRequest([]byte(`{"jsonrpc":"2.0","id":"p-f","method":"session/prompt","params":{"sessionId":"sid-f"}}`))
	r.surfaceFatalRecoverable("migration_exhausted", "colab-c", "detail", true)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("应是 chunk + error 两帧，实得 %d: %s", len(lines), out.String())
	}
	var errFrame struct {
		Error struct {
			Data struct {
				ErrorCode   string `json:"error_code"`
				Recoverable bool   `json:"recoverable"`
				StopReason  string `json:"stop_reason"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &errFrame); err != nil {
		t.Fatalf("error 帧不是合法 JSON: %v (%s)", err, lines[1])
	}
	d := errFrame.Error.Data
	if !d.Recoverable || d.StopReason != "migration_exhausted_recoverable" || d.ErrorCode != "migration_exhausted" {
		t.Fatalf("可恢复类标注不对: %+v", d)
	}
	if strings.Contains(lines[0], "auth_required") {
		t.Fatalf("文案不得写 auth_required: %s", lines[0])
	}

	// 永久失败（鉴权/参数类）不得带可恢复标记。
	out.Reset()
	r.notePromptRequest([]byte(`{"jsonrpc":"2.0","id":"p-g","method":"session/prompt","params":{"sessionId":"sid-f"}}`))
	r.surfaceFatalRecoverable("remote_session_failed", "colab-c", "permanent", false)
	var perm struct {
		Error struct {
			Data map[string]any `json:"data"`
		} `json:"error"`
	}
	second := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(second) != 2 {
		t.Fatalf("应是两帧: %s", out.String())
	}
	if err := json.Unmarshal([]byte(second[1]), &perm); err != nil {
		t.Fatalf("error 帧不是合法 JSON: %v", err)
	}
	if perm.Error.Data["recoverable"] != false {
		t.Fatalf("永久失败应 recoverable=false: %+v", perm.Error.Data)
	}
	if _, has := perm.Error.Data["stop_reason"]; has {
		t.Fatalf("永久失败不应带可恢复 stop_reason: %+v", perm.Error.Data)
	}
}

// 端到端：session/load 连续两次超时后在同一租约上重试成功——不换租约、不耗尽。
//
// 旧实现里首次 load 失败即「这条租约作废」，三条冷却租约各烧一轮就到
// exhausted（conv 3577，251s）。这里把加载阶段预算压到只够一次尝试，
// 让失败必然落在租约级重试路径上。
//
// 时间尺度必须分离：预算=loadTimeout+100ms，失败后剩余 <300ms
// （takeoverDelay 50ms + minLoadTimeout 200ms），fitsAfter/canAttempt
// 必然拒绝在同轮内重试/降级，失败落在 LEASE-RETRY 路径——该性质只依赖
// 参数算术，与调度无关。旧值 250ms/300ms 的问题是总预算与 adapter
// 启动+initialize 握手同量级：整包负载下握手即可吃掉整个窗口，连第 3
// 次（本应秒回的）load 都被裁到 i/o timeout，多得一次重试（实测重试=3，
// 断言 ==2 flake）。1s 级预算给握手留 ~10x 余量，挂起的 load 仍由
// adapter 的 sleep 5 保证必然超时，断言不变强也不变弱。
func TestFILoadTimeoutRetriesOnSameLease(t *testing.T) {
	t.Setenv("BRIDGE_MIGRATE_LOAD_TIMEOUT", "1s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_RETRY_TIMEOUT", "1s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_DEGRADED_TIMEOUT", "1s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_BUDGET", "1.1s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "50ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_LEASE_RETRIES", "3")
	// 前两次 session/load 不回包（i/o timeout），第三次成功。
	adapter := loadReplyAdapterScript(t, t.TempDir(), "sid-samelease", 2, nil)
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-samelease"
	fx.seed(t, abortedTail(sid, fx.remote))
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	fx.leaseA.kill()

	if !fx.lg.waitFor(t, "MIGRATE-LEASE-RETRY", 40*time.Second) {
		t.Fatalf("加载超时应同租约重试而不是立刻换租约: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("同租约重试应接管成功: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-LOAD-FAILED") {
		t.Fatalf("同租约重试成功不该判该租约不可用（会烧名额）: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-EXHAUSTED") {
		t.Fatalf("不得预算耗尽: %v", fx.lg.lines)
	}
	if got := fx.lg.count("MIGRATE-LEASE-RETRY"); got != 2 {
		t.Fatalf("应在同一租约上重试 2 次，实得 %d: %v", got, fx.lg.lines)
	}
	if got := fx.lg.count("MIGRATE-START"); got != 1 {
		t.Fatalf("应只有一轮迁移（未做跨租约重试/重驱），实得 %d 次 MIGRATE-START", got)
	}
	if !fx.out.waitFor(t, "RESUMED-AFTER-MIGRATION", 20*time.Second) {
		t.Fatalf("重试成功后 turn 应续跑: %s", fx.out.String())
	}
	if !fx.out.waitFor(t, `"stopReason":"end_turn"`, 20*time.Second) {
		t.Fatalf("codeg 应收到正常 turn_end: %s", fx.out.String())
	}
}
