package sessionclient

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/laneinbox"
	"github.com/stickland1101/bridge/internal/sessionfile"
)

func setupSilentLengthFixture(t *testing.T, fixture string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", root)
	data, err := os.ReadFile(filepath.Join("..", "sessionfile", "testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, sessionfile.EncodeCwd("/tmp"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026_sess-1.jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func injectedPromptText(t *testing.T, line string) (string, string) {
	t.Helper()
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Prompt []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"prompt"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		t.Fatalf("invalid injected prompt: %v: %s", err, line)
	}
	if req.Method != "session/prompt" || len(req.Params.Prompt) == 0 {
		t.Fatalf("unexpected injected request: %s", line)
	}
	return strings.Trim(string(req.ID), `"`), req.Params.Prompt[0].Text
}

func runSilentLengthCase(t *testing.T, fixture, preTool string, wantTokens string) {
	setupSilentLengthFixture(t, fixture)
	stateDir := t.TempDir()
	t.Setenv("BRIDGE_STATE_DIR", stateDir)
	h := newRetryHarness(t, 3)
	h.tr.SetLocalCwd("/tmp")
	var blocked []string
	h.tr.SetOnSilentLengthBlocked(func(sessionID, detail string) {
		blocked = append(blocked, sessionID+"|"+detail)
		if _, err := laneinbox.NotifyBlocked("", "lane-silent-length-test", "ext-silent-1", detail, "trace-silent", "fix/test", "deadbeef"); err != nil {
			t.Errorf("NotifyBlocked: %v", err)
		}
	})
	h.tr.ObserveClientLine([]byte(promptReq))
	if preTool != "" {
		h.tr.ObserveServerLine([]byte(preTool))
	}
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	if got := h.tr.ObserveServerLine([]byte(endTurn)); got != nil {
		t.Fatalf("第 1 次静默 length 应扣住响应，got %q", got)
	}
	injected := h.waitInject(t)
	id, text := injectedPromptText(t, injected)
	if id != "bridge-turn-retry-1" {
		t.Fatalf("注入 id=%q，want bridge-turn-retry-1", id)
	}
	for _, want := range []string{"checkpoint-push", "禁止整文件读取", "拆成小块"} {
		if !strings.Contains(text, want) {
			t.Fatalf("自动 continuing prompt 缺少 %q：%s", want, text)
		}
	}
	if strings.Contains(text, "连续 0 次") || strings.Contains(text, "error_code=silent_length_end_turn") {
		t.Fatalf("第 1 次不应直接报错：%s", text)
	}
	if !h.hasLog("TURN-RETRY-SILENT-LENGTH") || !h.hasLog("output_tokens="+wantTokens) {
		t.Fatalf("应记录 SILENT-LENGTH output_tokens=%s，logs=%v", wantTokens, h.logs)
	}

	// 第 2 次连续静默 length：显形错误 + 写入 lane inbox blocked。
	if preTool != "" {
		h.tr.ObserveServerLine([]byte(preTool))
	}
	secondResp := "{\"jsonrpc\":\"2.0\",\"id\":\"bridge-turn-retry-1\",\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(secondResp))
	if got == nil {
		t.Fatal("第 2 次静默 length 应放行并附错误提示")
	}
	out := string(got)
	if !strings.Contains(out, "error_code=silent_length_end_turn") {
		t.Fatalf("第 2 次应显形 silent_length_end_turn：%s", out)
	}
	if !strings.Contains(out, `"id":7`) {
		t.Fatalf("错误提示后的原响应应改回原 prompt id 7：%s", out)
	}
	if len(blocked) != 1 || !strings.Contains(blocked[0], "streak=2") || !strings.Contains(blocked[0], "output_tokens="+wantTokens) {
		t.Fatalf("blocked hook=%v，want 1 次含 streak=2 output_tokens=%s", blocked, wantTokens)
	}
	if !h.hasLog("TURN-RETRY-VISIBLE-ERROR code=silent_length_end_turn") {
		t.Fatalf("应记录可见错误日志：%v", h.logs)
	}
	laneDir := filepath.Join(stateDir, "lane-inbox", "lane-silent-length-test")
	ents, err := os.ReadDir(laneDir)
	if err != nil {
		t.Fatal(err)
	}
	var evFile string
	for _, e := range ents {
		if strings.Contains(e.Name(), "-blocked-") && strings.HasSuffix(e.Name(), ".json") {
			evFile = filepath.Join(laneDir, e.Name())
		}
	}
	if evFile == "" {
		t.Fatalf("lane inbox 中应写入 blocked 事件，entries=%v", ents)
	}
	raw, err := os.ReadFile(evFile)
	if err != nil {
		t.Fatal(err)
	}
	var ev laneinbox.NotifyEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Kind != "blocked" || ev.LaneID != "lane-silent-length-test" || ev.ExternalID != "ext-silent-1" || ev.Seq != 1 {
		t.Fatalf("unexpected inbox event: %+v", ev)
	}
	h.noInject(t, 30*time.Millisecond)
}

func TestSilentLengthFixtureAEndTurnAfterToolOutput1(t *testing.T) {
	tool := "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"tool_call\",\"toolCallId\":\"t1\",\"title\":\"bash\"}}}\n"
	runSilentLengthCase(t, "silent-length-a.jsonl", tool, "1")
}

func TestSilentLengthFixtureBReasoningOnlyOutput16384(t *testing.T) {
	runSilentLengthCase(t, "silent-length-b.jsonl", "", "16384")
}

func TestSilentLengthTailUnknownExplainsDegradation(t *testing.T) {
	h := newRetryHarness(t, 3)
	h.tr.SetLocalCwd(t.TempDir())
	h.tr.ObserveClientLine([]byte(promptReq))
	tool := "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"tool_call\",\"toolCallId\":\"t1\",\"title\":\"bash\"}}}\n"
	h.tr.ObserveServerLine([]byte(tool))
	endTurn := "{\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"stopReason\":\"end_turn\"}}\n"
	got := h.tr.ObserveServerLine([]byte(endTurn))
	if !bytes.Contains(got, []byte("error_code=silent_length_tail_unknown")) {
		t.Fatalf("UNKNOWN 应显形说明降级而不是假装正常：%s", got)
	}
	if !h.hasLog("TURN-RETRY-UNKNOWN") {
		t.Fatalf("应记录 UNKNOWN 日志：%v", h.logs)
	}
	h.noInject(t, 30*time.Millisecond)
}
