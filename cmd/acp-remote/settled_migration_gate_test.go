package main

// 已结算会话迁移门（SETTLED-MIGRATION-GATE）验收：
//  1. transcript 已经 turn_end(end_turn) 且停长、无在飞 prompt：可迁移的传输
//     死亡结果不得再进入迁移候选（不再烧 no_alternative_lease 预算）。
//  2. 反例：cancelled 僵尸的 transcript 仍在增长：不得被误当已结算跳过迁移。
//  3. 在飞/未结算会话的迁移语义保持不变。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sessionclient"
)

func writeCodegTranscript(t *testing.T, home, sid, content string) string {
	t.Helper()
	dir := filepath.Join(home, ".local", "share", "codeg", "acp-transcripts", "pi")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sid+".jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func setRunnerSessionID(r *acpRunner, sid string) {
	r.dispatchMu.Lock()
	r.dispatchExternalID = sid
	r.dispatchMu.Unlock()
}

func settledMigrationResult(reason string) sessionclient.Result {
	return sessionclient.Result{
		Code: 1, Reason: reason, ErrorCode: "transport_abnormal_close",
		Migratable: true,
	}
}

// FAIL_TO_PASS 1：正常结算会话（turn_end/end_turn、转录停长、无在飞 prompt）
// 遇到可迁移传输死亡时，必须跳过迁移并写一行带原因的决策日志。
func TestSettledMigrationGateSkipsSettledTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	writeCodegTranscript(t, os.Getenv("HOME"), "sid-settled",
		`{"k":"session_start","p":{}}`+"\n"+
			`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done"}}}`+"\n"+
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`+"\n")
	r, _ := testRunner(t, nil)
	setRunnerSessionID(r, "sid-settled")
	lg := &logRecorder{}
	r.logf = lg.logf

	s := r.handleSessionResult(nil, settledMigrationResult("abnormal close (1006)"), 0, twoTargets())
	if s.action != stepExit || s.code != 0 {
		t.Fatalf("已结算会话应跳过迁移并正常收尾，得到 action=%v code=%d fatal=%q log=%v",
			s.action, s.code, s.fatal, lg.snapshot())
	}
	if !lg.has("MIGRATE-SKIP") {
		t.Fatalf("跳过迁移必须留决策日志 MIGRATE-SKIP: %v", lg.snapshot())
	}
	if !lg.has("reason=settled_turn_end") {
		t.Fatalf("决策日志必须带可判读原因 reason=settled_turn_end: %v", lg.snapshot())
	}
	if got := lg.count("MIGRATE-SKIP"); got != 1 {
		t.Fatalf("决策日志应恰好一行 MIGRATE-SKIP，实得 %d: %v", got, lg.snapshot())
	}
	if lg.has("MIGRATE-START") {
		t.Fatalf("已结算会话不得进入迁移候选: %v", lg.snapshot())
	}
}

// FAIL_TO_PASS 2：cancelled 僵尸的 transcript 仍在持续增长（即使尾部是
// turn_end/end_turn）也不能当已结算跳过迁移。
func TestSettledMigrationGateRejectsGrowingCancelledZombie(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	path := writeCodegTranscript(t, os.Getenv("HOME"), "sid-cancelled-zombie",
		`{"k":"session_start","p":{}}`+"\n"+
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`+"\n")
	// 持续往 transcript 追加新的完整 turn_end：文件大小/mtime 一直在变，
	// 模拟 codeg 状态已被 cancelled 闩锁但会话实际仍在生长的僵尸。
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer f.Close()
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				_, _ = f.WriteString(`{"k":"turn_end","p":{"stopReason":"end_turn"}}` + "\n")
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()

	r, _ := testRunner(t, nil)
	setRunnerSessionID(r, "sid-cancelled-zombie")
	lg := &logRecorder{}
	r.logf = lg.logf

	s := r.handleSessionResult(nil, settledMigrationResult("cancelled"), 0, twoTargets())
	if s.action != stepMigrate {
		t.Fatalf("仍在增长的 cancelled 僵尸不得被当结算跳过，得到 action=%v code=%d log=%v",
			s.action, s.code, lg.snapshot())
	}
	if lg.has("MIGRATE-SKIP") {
		t.Fatalf("增长的 transcript 不应产生 MIGRATE-SKIP: %v", lg.snapshot())
	}
}

// 反例补充：tail 的 turn_end stopReason 不是 end_turn（如 cancelled）本身
// 就不是已结算证据，静态文件也不得跳过迁移。
func TestSettledMigrationGateRejectsCancelledStopReason(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	writeCodegTranscript(t, os.Getenv("HOME"), "sid-cancelled-tail",
		`{"k":"session_start","p":{}}`+"\n"+
			`{"k":"turn_end","p":{"stopReason":"cancelled"}}`+"\n")
	r, _ := testRunner(t, nil)
	setRunnerSessionID(r, "sid-cancelled-tail")
	lg := &logRecorder{}
	r.logf = lg.logf

	s := r.handleSessionResult(nil, settledMigrationResult("cancelled"), 0, twoTargets())
	if s.action != stepMigrate {
		t.Fatalf("cancelled 终局不应被当已结算跳过，得到 action=%v code=%d log=%v",
			s.action, s.code, lg.snapshot())
	}
}

// 正常在飞会话（未 turn_end + 有 pending prompt）的迁移不得回归。
func TestSettledMigrationGateKeepsInFlightMigration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	writeCodegTranscript(t, os.Getenv("HOME"), "sid-inflight",
		`{"k":"session_start","p":{}}`+"\n"+
			`{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-1"}}`+"\n")
	r, _ := testRunner(t, nil)
	setRunnerSessionID(r, "sid-inflight")
	r.notePromptRequest([]byte(`{"jsonrpc":"2.0","id":"p-1","method":"session/prompt","params":{"sessionId":"sid-inflight"}}`))
	lg := &logRecorder{}
	r.logf = lg.logf

	s := r.handleSessionResult(nil, settledMigrationResult("abnormal close (1006)"), 0, twoTargets())
	if s.action != stepMigrate {
		t.Fatalf("在飞会话必须保持迁移，得到 action=%v code=%d log=%v", s.action, s.code, lg.snapshot())
	}
	if lg.has("MIGRATE-SKIP") {
		t.Fatalf("在飞会话不得被结算门跳过: %v", lg.snapshot())
	}
	for _, line := range lg.snapshot() {
		if strings.Contains(line, "reason=settled_turn_end") {
			t.Fatalf("在飞会话不应命中结算门: %s", line)
		}
	}
}
