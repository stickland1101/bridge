package main

// ROOTFIX-L3FIX4：session/load 三处根因的回归测试。
//
//   (a) 首次 load 超时、重试参数合法并成功 -> resumed 且 turn 续跑；
//   (b) 持续失败 -> 降级新建 + 重放，不 cancelled、事件标记降级、
//       不出现 result=resumed；
//   (c) 加载阶段总时长受 loadBudget 约束（死亡确认 + 加载 ≤ 120s 的预算断言）；
//   (d) 正常 load 成功路径不回归（不重放已完成回合）——见
//       TestMigrationDoesNotReplayCompletedTurn 的 L3FIX4 断言段。
//
// 三处根因（conv 1857 探针 P3 证据）：
//   (a) 执行端按 32KB 读 stdout 逐块发帧，帧边界与 NDJSON 行边界无关；
//       旧 takeoverIO.ReadLine 把每帧当一行返回，session/load 的响应正好
//       跨在帧边界上，半行 JSON 被丢弃，于是白等 120s 直到 i/o timeout。
//       修复：读写之间保留跨帧行缓冲（internal/sessionclient/takeover.go）。
//   (b) 重试时重新 captureSessionLoadParams()，但 migrationInputs 已经
//       Rebase 过 stdin（base 前移），Read(0,...) 返回 ErrTrimmed -> nil，
//       session/load 缺 mcpServers，pi 的 zod schema 直接 -32602。
//       修复：迁移开始捕一次、所有尝试复用；且 mcpServers 缺省补 []。
//   (c) 旧代码用 `mres.Exited || !mres.Migratable` 判“迁移成功”，而接管失败
//       返回的正是 outFatal/!Migratable，于是失败也记 result=resumed，再把
//       takeover 错误抛回 codeg -> Prompting/Error/Disconnected -> cancelled。
//       修复：只有 session/load 真的成功（takeoverResult.ok）才记 resumed，
//       否则换租约 / 降级空会话 + 重放。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// loadReplyAdapterScript 写一个能记录每次 session/load 报文的假 adapter。
//
//   - loadfailN：前 N 次 session/load 不回包（模拟 i/o timeout）；
//   - splitPayload：非空时，第 1 次 session/load 用 `cat` 一次性吐这段
//     预置内容（>32KB，用来把 load 响应挤到帧边界上）；
//   - 对 bridge-turn-retry 注入的 continue prompt 返回 RESUMED + turn_end。
func loadReplyAdapterScript(t *testing.T, dir, sid string, loadfailN int, splitPayload []byte) string {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
tag=$(basename "$HOME")
reply() {
  line="$1"; res="$2"
  id=$(printf '%%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  if [ -n "$id" ]; then
    printf '{"jsonrpc":"2.0","id":"%%s","result":%%s}\n' "$id" "$res"
    return
  fi
  id=$(printf '%%s' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%%s,"result":%%s}\n' "$id" "$res"
}
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*) reply "$line" '{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}' ;;
    *'"session/new"'*) reply "$line" '{"sessionId":"%s"}' ;;
    *'"session/load"'*)
      n=0
      [ -f "$HOME/loadcount" ] && n=$(cat "$HOME/loadcount")
      n=$((n+1)); echo "$n" > "$HOME/loadcount"
      printf '%%s\n' "$line" >> "$HOME/loadlines.log"
      # 参数合法性自检：缺 mcpServers 就照 pi 的样子回 -32602。
      case "$line" in
        *'"mcpServers"'*) : ;;
        *) printf '{"jsonrpc":"2.0","id":"bridge-migrate-load","error":{"code":-32602,"message":"Invalid params: mcpServers required"}}\n'
           continue ;;
      esac
      if [ "$n" -le %d ]; then
        sleep 5
        continue
      fi
      if [ "$n" -eq 1 ] && [ -f "$HOME/split.bin" ]; then
        cat "$HOME/split.bin"
        continue
      fi
      reply "$line" '{}' ;;
    *'"session/prompt"'*)
      echo "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"from-$tag\"}}}}"
      case "$line" in
        *bridge-turn-retry*)
          echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"RESUMED-AFTER-MIGRATION"}}}}'
          echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_end"}}}'
          reply "$line" '{"stopReason":"end_turn"}' ;;
      esac ;;
  esac
done
`, sid, loadfailN)
	path := filepath.Join(dir, "loadreply-adapter.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// abortedTail 是一份“停在被传输死亡打断的 turn 上”的会话文件。
func abortedTail(sid, remoteCwd string) string {
	return `{"type":"session","id":"` + sid + `","cwd":"` + remoteCwd + `"}` + "\n" +
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"PROMPT-ONE"}]}}` + "\n" +
		`{"type":"message","message":{"role":"assistant","stopReason":"aborted","content":[],"errorMessage":"aborted"}}` + "\n"
}

// migrateEvents 读回本次会话写的 MIGRATE 事件（sesslog）。
func migrateEvents(t *testing.T) []sessionlog.Event {
	t.Helper()
	var out []sessionlog.Event
	for _, e := range sessionlog.ReadTail(sessionlog.DefaultPath(), 500) {
		if e.Kind == sessionlog.KindMigrate {
			out = append(out, e)
		}
	}
	return out
}

func hasMigrateEvent(events []sessionlog.Event, phase, result string) bool {
	for _, e := range events {
		if !strings.Contains(e.Reason, "phase="+phase) {
			continue
		}
		if result == "" || strings.Contains(e.Reason, "result="+result) {
			return true
		}
	}
	return false
}

// (a) 首次 load 超时、重试参数合法并成功：resumed + turn 续跑。
func TestMigrationLoadRetryKeepsLegalParams(t *testing.T) {
	t.Setenv("BRIDGE_MIGRATE_LOAD_TIMEOUT", "400ms")
	t.Setenv("BRIDGE_MIGRATE_LOAD_RETRY_TIMEOUT", "2s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_DEGRADED_TIMEOUT", "2s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_BUDGET", "20s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "100ms")
	adapter := loadReplyAdapterScript(t, t.TempDir(), "sid-load", 1, nil)
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-load"
	fx.seed(t, abortedTail(sid, fx.remote))
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	fx.leaseA.kill()

	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-RETRY", 40*time.Second) {
		t.Fatalf("首次 load 超时应原样重试: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("重试应接管成功: %v", fx.lg.lines)
	}
	// 重试真的成功了，不是降级。
	if fx.lg.has("MIGRATE-DEGRADED") {
		t.Fatalf("重试成功不应降级: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-LOAD-FAILED") {
		t.Fatalf("重试成功不应判 load 失败: %v", fx.lg.lines)
	}

	// 两次 session/load 的参数都必须合法（都带 mcpServers、同一个 sid）。
	raw, err := os.ReadFile(filepath.Join(fx.leaseB.home, "loadlines.log"))
	if err != nil {
		t.Fatalf("adapter 没有收到 session/load: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 2 {
		t.Fatalf("应有首次 + 重试两次 session/load，实得 %d: %s", len(lines), raw)
	}
	for i, line := range lines {
		if !strings.Contains(line, `"mcpServers"`) {
			t.Fatalf("第 %d 次 session/load 缺 mcpServers（-32602 根因）: %s", i+1, line)
		}
		if !strings.Contains(line, `"sessionId":"`+sid+`"`) {
			t.Fatalf("第 %d 次 session/load 的 sessionId 不对: %s", i+1, line)
		}
		if !strings.Contains(line, `"cwd":"`+fx.remote+`"`) {
			t.Fatalf("第 %d 次 session/load 的 cwd 不对: %s", i+1, line)
		}
	}

	// turn 必须续跑并正常 turn_end，响应 id 改回原 prompt id。
	if !fx.out.waitFor(t, "RESUMED-AFTER-MIGRATION", 20*time.Second) {
		t.Fatalf("重试成功后 turn 应续跑: %s", fx.out.String())
	}
	if !fx.out.waitFor(t, `"id":3`, 20*time.Second) {
		t.Fatalf("迁移 continue 的响应应改回原 prompt id 3: %s", fx.out.String())
	}
	if !fx.out.waitFor(t, `"stopReason":"end_turn"`, 20*time.Second) {
		t.Fatalf("codeg 应收到原 prompt 的正常 turn_end: %s", fx.out.String())
	}
	if strings.Contains(fx.out.String(), "-32602") {
		t.Fatalf("不应出现 -32602: %s", fx.out.String())
	}
}

// (b) 持续失败 -> 降级新建 + 重放，不 cancelled、事件标记降级、无 result=resumed。
func TestMigrationLoadPersistentFailureDegrades(t *testing.T) {
	t.Setenv("BRIDGE_MIGRATE_LOAD_TIMEOUT", "300ms")
	t.Setenv("BRIDGE_MIGRATE_LOAD_RETRY_TIMEOUT", "300ms")
	t.Setenv("BRIDGE_MIGRATE_LOAD_DEGRADED_TIMEOUT", "2s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_BUDGET", "20s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "100ms")
	// 前两次（首次 + 重试）都不回包；第三次（降级）成功。
	adapter := loadReplyAdapterScript(t, t.TempDir(), "sid-degrade", 2, nil)
	fx := newMigrationFixture(t, adapter)
	finished := false
	defer func() {
		if !finished {
			fx.finish(t)
		}
	}()
	sid := "sid-degrade"
	fx.seed(t, abortedTail(sid, fx.remote))
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	fx.leaseA.kill()

	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-RETRY", 40*time.Second) {
		t.Fatalf("首次 load 超时应原样重试: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-DEGRADED", 40*time.Second) {
		t.Fatalf("load 持续失败应降级: %v", fx.lg.lines)
	}
	if got := fx.lg.count("SESSION-TAKEOVER-FAILED"); got != 2 {
		t.Fatalf("首次+重试都应失败（实得 %d）: %v", got, fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("降级空会话应能重建: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-LOAD-FAILED") {
		t.Fatalf("降级成功不应再记 load 失败: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-EXHAUSTED") {
		t.Fatalf("降级成功不应预算耗尽（cancelled 的根因）: %v", fx.lg.lines)
	}

	// 降级后用空会话重建：控制面本地副本不能被覆写（transcript 还在）。
	s := fx.r.currentSyncer()
	if s == nil {
		t.Fatal("没有同步器")
	}
	if local, err := os.ReadFile(s.localPath); err == nil {
		if !strings.Contains(string(local), "PROMPT-ONE") {
			t.Fatalf("降级不应覆写控制面会话文件: %s", local)
		}
	}

	// turn 续跑 + 正常 turn_end，响应 id 仍是 3。
	if !fx.out.waitFor(t, "RESUMED-AFTER-MIGRATION", 20*time.Second) {
		t.Fatalf("降级后 turn 应继续: %s", fx.out.String())
	}
	if !fx.out.waitFor(t, `"id":3`, 20*time.Second) || !fx.out.waitFor(t, `"stopReason":"end_turn"`, 20*time.Second) {
		t.Fatalf("codeg 应收到原 prompt 的正常 turn_end: %s", fx.out.String())
	}

	// 收尾后再看事件流（done 事件在会话结束后才写）。
	fx.finish(t)
	finished = true
	events := migrateEvents(t)
	if !hasMigrateEvent(events, "degraded", "") {
		t.Fatalf("应记 degrade 事件: %+v", events)
	}
	if hasMigrateEvent(events, "done", "resumed") {
		t.Fatalf("加载失败绝不能记 result=resumed: %+v", events)
	}
	if !hasMigrateEvent(events, "done", "degraded_replay") {
		t.Fatalf("降级成功应记 result=degraded_replay: %+v", events)
	}
}

// (a') session/load 响应跨帧（>32KB 回放把响应挤到帧边界上）也要能接管成功。
//
// 这是 conv 1857 的 126s 超时根因：旧实现按帧当行，响应被切断后丢弃。
func TestMigrationLoadResponseSplitAcrossFrames(t *testing.T) {
	t.Setenv("BRIDGE_MIGRATE_LOAD_TIMEOUT", "3s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_RETRY_TIMEOUT", "3s")
	t.Setenv("BRIDGE_MIGRATE_LOAD_BUDGET", "20s")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "100ms")
	adapter := loadReplyAdapterScript(t, t.TempDir(), "sid-split", 0, nil)
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-split"
	fx.seed(t, abortedTail(sid, fx.remote))
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}

	// 32760 字节回放 + 紧跟 load 响应：执行端 32KB 一帧，响应行必被切开。
	notif := `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"REPLAYED-HISTORY"}}}}` + "\n"
	var pad strings.Builder
	for pad.Len()+len(notif) <= 32760 {
		pad.WriteString(notif)
	}
	payload := pad.String() + `{"jsonrpc":"2.0","id":"bridge-migrate-load","result":{}}` + "\n"
	if err := os.WriteFile(filepath.Join(fx.leaseB.home, "split.bin"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}

	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("跨帧的 load 响应应被正确重组: %v", fx.lg.lines)
	}
	if fx.lg.has("MIGRATE-TAKEOVER-RETRY") || fx.lg.has("MIGRATE-LOAD-FAILED") {
		t.Fatalf("首次 load 就该成功，不该重试/降级: %v", fx.lg.lines)
	}
	if !fx.out.waitFor(t, "RESUMED-AFTER-MIGRATION", 20*time.Second) {
		t.Fatalf("turn 应续跑: %s", fx.out.String())
	}
	if fx.out.waitFor(t, "REPLAYED-HISTORY", 200*time.Millisecond) {
		t.Fatalf("回放内容不应转发给 codeg: %s", fx.out.String())
	}
}

// (c) 加载阶段总时长受 loadBudget 硬约束：预算被裁短时仍能降级成功，
// 且不会把 120s 判据烧穿。
func TestMigrationLoadPhaseStaysWithinBudget(t *testing.T) {
	// 最坏情况 500+100+400+100+600=1.7s > budget=1.2s，必须靠 clamp 压住。
	t.Setenv("BRIDGE_MIGRATE_LOAD_TIMEOUT", "500ms")
	t.Setenv("BRIDGE_MIGRATE_LOAD_RETRY_TIMEOUT", "400ms")
	t.Setenv("BRIDGE_MIGRATE_LOAD_DEGRADED_TIMEOUT", "600ms")
	t.Setenv("BRIDGE_MIGRATE_LOAD_BUDGET", "1200ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "100ms")
	// 只有第 1 次 load 卡住：预算只够「首次 + 降级」，重试应被 fitsAfter 挡掉。
	adapter := loadReplyAdapterScript(t, t.TempDir(), "sid-budget", 1, nil)
	fx := newMigrationFixture(t, adapter)
	defer fx.finish(t)
	sid := "sid-budget"
	fx.seed(t, abortedTail(sid, fx.remote))
	fx.write(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"PROMPT-ONE"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-a", 20*time.Second) {
		t.Fatalf("lease-a 没有输出: %s", fx.out.String())
	}
	fx.leaseA.kill()
	if !fx.lg.waitFor(t, "MIGRATE-DEGRADED", 40*time.Second) {
		t.Fatalf("预算内应完成降级: %v", fx.lg.lines)
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 40*time.Second) {
		t.Fatalf("降级后应重建成功: %v", fx.lg.lines)
	}

	// 用 sesslog 的时间戳量加载阶段（takeover-retry -> 重建成功）。
	var first, last int64
	for _, e := range migrateEvents(t) {
		if strings.Contains(e.Reason, "phase=start") || strings.Contains(e.Reason, "phase=prepare") || strings.Contains(e.Reason, "phase=push-session") {
			continue
		}
		if first == 0 || e.TS < first {
			first = e.TS
		}
		if e.TS > last {
			last = e.TS
		}
	}
	if first == 0 || last == 0 {
		t.Fatalf("没有加载阶段的迁移事件: %v", fx.lg.lines)
	}
	elapsed := time.Duration(last-first) * time.Millisecond
	if elapsed > 1200*time.Millisecond+700*time.Millisecond {
		t.Fatalf("加载阶段 %s 超出 loadBudget=1.2s（含 0.7s 余量）", elapsed)
	}
}

// (c') 默认配置的预算算术：死亡确认 + 加载阶段最坏耗时 ≤ 120s 判据。
func TestMigrationLoadBudgetFitsDeadline(t *testing.T) {
	for _, k := range []string{
		"BRIDGE_MIGRATE_LOAD_TIMEOUT", "BRIDGE_MIGRATE_LOAD_RETRY_TIMEOUT",
		"BRIDGE_MIGRATE_LOAD_DEGRADED_TIMEOUT", "BRIDGE_MIGRATE_LOAD_BUDGET",
		"BRIDGE_SESSION_MIGRATE_TAKEOVER_DELAY", "BRIDGE_SESSION_MIGRATE_BUDGET",
	} {
		t.Setenv(k, "")
	}
	cfg := migrationConfigFromEnv()
	if cfg.loadPhaseWorstCase() > cfg.loadBudget {
		t.Fatalf("最坏耗时 %s 超过 loadBudget=%s", cfg.loadPhaseWorstCase(), cfg.loadBudget)
	}
	total := deathConfirmReserve + cfg.loadPhaseWorstCase()
	if total > migrationDeadline {
		t.Fatalf("死亡确认(%s)+加载(%s)=%s 超过 120s 判据", deathConfirmReserve, cfg.loadPhaseWorstCase(), total)
	}
	if got := clampTimeout(time.Minute, time.Now().Add(2*time.Second)); got > 2*time.Second+50*time.Millisecond {
		t.Fatalf("clampTimeout 应裁到剩余预算，实得 %s", got)
	}
	if got := clampTimeout(time.Second, time.Now().Add(-time.Second)); got > 0 {
		t.Fatalf("预算已过期应返回 0，实得 %s", got)
	}
}

// buildSessionLoadParams 必须永远给出合法 ACP 参数：mcpServers 是必填数组。
func TestBuildSessionLoadParamsAlwaysLegal(t *testing.T) {
	cases := []struct {
		name string
		mcp  string
	}{
		{"缺省补空数组", ""},
		{"非数组补空数组", `{"name":"codeg"}`},
		{"原样保留数组", `[{"name":"codeg"}]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body, err := buildSessionLoadParams("sid-1", "/work/proj", json.RawMessage(c.mcp))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			var msg struct {
				Method string `json:"method"`
				Params struct {
					SessionID  string            `json:"sessionId"`
					Cwd        string            `json:"cwd"`
					McpServers []json.RawMessage `json:"mcpServers"`
				} `json:"params"`
			}
			if err := json.Unmarshal(body, &msg); err != nil {
				t.Fatalf("报文不是合法 JSON: %v (%s)", err, body)
			}
			if msg.Method != "session/load" || msg.Params.SessionID != "sid-1" || msg.Params.Cwd != "/work/proj" {
				t.Fatalf("报文不对: %s", body)
			}
			if msg.Params.McpServers == nil {
				t.Fatalf("mcpServers 必须是数组（-32602 根因）: %s", body)
			}
		})
	}
	if _, err := buildSessionLoadParams("sid-1", "rel/path", nil); err == nil {
		t.Fatal("相对 cwd 应拒绝（pi 会回 -32602）")
	}
	if _, err := buildSessionLoadParams("", "/work/proj", nil); err == nil {
		t.Fatal("空 sessionId 应拒绝")
	}
}

// 分类器：adapter 明确拒绝不重试，超时/传输抖动重试。
func TestLoadFailureRetryClassification(t *testing.T) {
	yes := []error{
		fmt.Errorf("session/load: 等待响应超时（id=bridge-migrate-load）"),
		fmt.Errorf("session/load: i/o timeout"),
		fmt.Errorf("session/load: unexpected EOF"),
	}
	for _, err := range yes {
		if !loadFailureRetryable(err) {
			t.Fatalf("%v 应可重试", err)
		}
	}
	no := []error{
		nil,
		fmt.Errorf(`session/load: adapter 返回错误 -32602 Invalid params`),
		fmt.Errorf("session/load: adapter 返回错误 -32603 internal error"),
	}
	for _, err := range no {
		if loadFailureRetryable(err) {
			t.Fatalf("%v 不该重试", err)
		}
	}
}

// count 统计日志里包含 substr 的行数。
func (l *logRecorder) count(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.Contains(s, substr) {
			n++
		}
	}
	return n
}
