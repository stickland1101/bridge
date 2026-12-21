// 2026-12-15 lane spawn 即 cancelled（无转录、无 session）回归测试。
//
// 根因：runTargets 的凭据面两步（派发前刷新 lease 凭据、capability-only
// 下发）失败时直接 `return 1`——不换租约、不写任务记录、不回任何
// JSON-RPC 错误，acp-remote 在 codeg 的 initialize/session/new 还没应答
// 时就 EOF，codeg 只能记成 cancelled 空壳。切换窗口里旧租约或 broker
// derive 抖动让一批 lane 同时这样静默死亡（约 14s）。
//
// 修复后应证明：
//  1. 非最后一租约失败 -> stepNext（换租约），且任务记录留痕（errCode）；
//  2. 最后一租约失败 -> stepFatal（不是本地回退：fail-closed 不许绕过
//     capability 用本地 adapter + 静态 PAT），fatal 文案含拒绝回退，
//     终局任务记录带 errCode；
//  3. 延迟绑定（defer）模式 -> stepNext 回排队，绝不终局静默退出；
//  4. 握手完成前终局（无 prompt、无 sid）时，冷启动窗口里未应答的
//     initialize/session/new 请求逐条收到显式 JSON-RPC 错误帧，
//     code 不是静默 EOF；已应答过的 id 不得二次应答。
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tasklog"
)

func credFailRunner(t *testing.T, out *bytes.Buffer) (*acpRunner, *[]tasklog.Record) {
	t.Helper()
	var recs []tasklog.Record
	r := &acpRunner{
		// localAdapter 故意配上：证明凭据面失败终局也不会本地回退。
		f:          &acpFlags{localAdapter: "/nonexistent/local-adapter"},
		cfg:        &acpConfig{trace: "t-1918", agent: "pi", remoteCwd: "/work/x", localCwd: "/tmp"},
		startedAt:  time.Now(),
		errTail:    tasklog.NewTail(4096),
		logf:       func(string, ...any) {},
		appendTask: func(rec tasklog.Record) { recs = append(recs, rec) },
	}
	r.rawOutWriter = out
	return r, &recs
}

func TestCredRefreshFailureStepsToNextLease(t *testing.T) {
	var out bytes.Buffer
	r, recs := credFailRunner(t, &out)
	err := errors.New("lane refresh failed: version_stale_no_updater")
	s := r.handleStepError(stepTarget("colab-a"), err, "cred_refresh_failed", 0, 2, credRefreshStep)
	if s.action != stepNext {
		t.Fatalf("非最后一租约刷新失败应换租约，got %+v", s)
	}
	if len(*recs) == 0 {
		t.Fatal("换租约必须写任务记录留痕，不能静默")
	}
	last := (*recs)[len(*recs)-1]
	if last.ErrorCode != "cred_refresh_failed" || !strings.Contains(last.Error, "version_stale_no_updater") {
		t.Fatalf("任务记录应带 errCode 与原始原因: %+v", last)
	}
}

func TestCredRefreshFailureTerminalNoLocalFallback(t *testing.T) {
	var out bytes.Buffer
	r, recs := credFailRunner(t, &out)
	// 握手前：codeg 的 initialize/session/new 还没应答（冷启动窗口登记）。
	r.cold = newColdStart(r, coldStartConfig{initBudget: time.Hour, readyBudget: 2 * time.Hour})
	r.cold.observeClientLine([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	r.cold.observeClientLine([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/x"}}`))

	err := errors.New("lane refresh failed: bridge_subcommand_missing")
	s := r.handleStepError(stepTarget("colab-a"), err, "cred_refresh_failed", 0, 1, credRefreshStep)
	if s.action != stepFatal {
		t.Fatalf("最后一租约刷新失败应显式终局（不许本地回退绕过 fail-closed），got %+v", s)
	}
	if !strings.Contains(s.fatal, "refusing static-PAT fallback") || !strings.Contains(s.fatal, "bridge_subcommand_missing") {
		t.Fatalf("终局文案应可诊断且含拒绝回退: %q", s.fatal)
	}
	found := false
	for _, rec := range *recs {
		if rec.ErrorCode == "cred_refresh_failed" && rec.Phase == "end" {
			found = true
		}
	}
	if !found {
		t.Fatalf("终局必须写任务记录且带 errCode（留痕）: %+v", *recs)
	}
	// 握手未答的两个请求各收到一条显式错误帧（不是静默 EOF）。
	frames := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(frames) != 2 {
		t.Fatalf("应回 2 条握手错误帧，got %d: %q", len(frames), out.String())
	}
	var ids []string
	for _, fr := range frames {
		var msg struct {
			ID    json.RawMessage `json:"id"`
			Error struct {
				Code int `json:"code"`
				Data struct {
					ErrorCode string `json:"error_code"`
				} `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(fr), &msg); err != nil {
			t.Fatalf("错误帧不是合法单行 JSON: %v (%q)", err, fr)
		}
		if msg.Error.Code != -32000 || msg.Error.Data.ErrorCode != "cred_refresh_failed" {
			t.Fatalf("错误帧分类不对: %s", fr)
		}
		ids = append(ids, string(msg.ID))
	}
	if ids[0] != "1" || ids[1] != "2" {
		t.Fatalf("错误帧应按请求顺序回 initialize/session/new 的 id，got %v", ids)
	}
}

func TestCapabilityFailureTerminalNoLocalFallback(t *testing.T) {
	var out bytes.Buffer
	r, recs := credFailRunner(t, &out)
	err := errors.New("capability-only: capability issuance failed: cred-dispatch: admin socket: dial refused")
	s := r.handleStepError(stepTarget("colab-a"), err, "capability_unavailable", 0, 1, capabilityStep)
	if s.action != stepFatal {
		t.Fatalf("最后一租约 capability 失败应显式终局，got %+v", s)
	}
	if !strings.Contains(s.fatal, "no capability could be issued") || !strings.Contains(s.fatal, "refusing static-PAT fallback") {
		t.Fatalf("终局文案应可诊断: %q", s.fatal)
	}
	found := false
	for _, rec := range *recs {
		if rec.ErrorCode == "capability_unavailable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("终局必须写任务记录且带 errCode: %+v", *recs)
	}
}

func TestCredFailureInDeferredModeRequeues(t *testing.T) {
	var out bytes.Buffer
	r, _ := credFailRunner(t, &out)
	r.dh = newDeferredHandshake()
	err := errors.New("lane refresh failed: version_stale_no_updater")
	// 延迟绑定模式：即便只剩最后一条租约，也只能回排队（预算耗尽由
	// queueExhausted 回显式错误），绝不能像旧裸 return 那样静默退出。
	s := r.handleStepError(stepTarget("colab-a"), err, "cred_refresh_failed", 0, 1, credRefreshStep)
	if s.action != stepNext {
		t.Fatalf("deferred 模式凭据失败应回排队（stepNext），got %+v", s)
	}
	s = r.handleStepError(stepTarget("colab-a"), err, "capability_unavailable", 0, 1, capabilityStep)
	if s.action != stepNext {
		t.Fatalf("deferred 模式 capability 失败应回排队（stepNext），got %+v", s)
	}
}

func TestSurfaceFatalDrainSkipsAnsweredIDs(t *testing.T) {
	var out bytes.Buffer
	r, _ := credFailRunner(t, &out)
	r.cold = newColdStart(r, coldStartConfig{initBudget: time.Hour, readyBudget: 2 * time.Hour})
	// 真实握手顺序：两个请求先登记，adapter 只答了 initialize。
	r.cold.observeClientLine([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	r.cold.observeClientLine([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/x"}}`))
	r.cold.observeAdapterLine([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}`))
	r.surfaceFatal("cred_refresh_failed", "colab-a", "boom")
	// 只应回未答的 session/new（id=2），已答的 initialize(id=1) 不得二次应答。
	if got := len(strings.Split(strings.TrimSpace(out.String()), "\n")); out.Len() == 0 || got != 1 {
		t.Fatalf("已答 id 不得二次应答、未答 id 应回一条，got %q", out.String())
	}
	if !strings.Contains(out.String(), `"id":2`) || strings.Contains(out.String(), `"id":1`) {
		t.Fatalf("错误帧应只带未答的 session/new id=2: %q", out.String())
	}
	// drain 幂等：第二次终局通知不应重复回帧。
	before := out.Len()
	r.surfaceFatal("cred_refresh_failed", "colab-a", "boom2")
	if out.Len() != before {
		t.Fatalf("drain 后重复 surfaceFatal 不得再回帧: %q", out.String())
	}
}
