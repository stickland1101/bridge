package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/tasklog"
)

// extractDispatchMarker：标记解析。
func TestExtractDispatchMarker(t *testing.T) {
	id, token := extractDispatchMarker("[dispatch:gap-012-20261127-01:0123456789abcdef]\n做 GAP-012")
	if id != "gap-012-20261127-01" || token != "0123456789abcdef" {
		t.Fatalf("带 token 的标记解析 = %q/%q", id, token)
	}
	id, token = extractDispatchMarker("[dispatch:gap-012-20261127-01] 做 GAP-012")
	if id != "gap-012-20261127-01" || token != "" {
		t.Fatalf("无 token 的标记解析 = %q/%q", id, token)
	}
	for _, text := range []string{"", "做 GAP-012", "[dispatch:short]\n做事", "[dispatch:gap-012-20261127-01:bad token!]\n做事"} {
		if id, token := extractDispatchMarker(text); id != "" || token != "" {
			t.Fatalf("非法/缺失标记 %q 解析出 %q/%q", text, id, token)
		}
	}
}

// parseSessionPrompt：只认 session/prompt 的 text 块。
func TestParseSessionPrompt(t *testing.T) {
	text, ok := parseSessionPrompt([]byte(`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"s1","prompt":[{"type":"text","text":"do work"},{"type":"text","text":" more"}]}}` + "\n"))
	if !ok || text != "do work more" {
		t.Fatalf("prompt 文本 = %q ok=%v，想要 do work more/true", text, ok)
	}
	if _, ok := parseSessionPrompt([]byte(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/x"}}` + "\n")); ok {
		t.Fatal("session/new 不应被认成 prompt")
	}
	if _, ok := parseSessionPrompt([]byte(`not json`)); ok {
		t.Fatal("非 JSON 不应被认成 prompt")
	}
}

// isOutcomeUnknown：outcome unknown 判定。
func TestIsOutcomeUnknown(t *testing.T) {
	for _, r := range []string{
		"resume_expired",
		"transport_abnormal_close",
		"abnormal close (1006) after 3 retries: close 1006",
	} {
		if !isOutcomeUnknown(r) {
			t.Fatalf("%q 应判 unknown", r)
		}
	}
	for _, r := range []string{
		"adapter_start_failed",
		"cancelled",
		"exit code 1",
		"",
	} {
		if isOutcomeUnknown(r) {
			t.Fatalf("%q 不应判 unknown", r)
		}
	}
}

// findTranscript：按 external_id 跨 agent 目录找 transcript。
func TestFindTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "share", "codeg", "acp-transcripts", "pi-remote")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "ext-abc.jsonl")
	if err := os.WriteFile(want, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findTranscript("ext-abc"); got != want {
		t.Fatalf("findTranscript = %q，想要 %q", got, want)
	}
	if got := findTranscript("ext-missing"); got != "" {
		t.Fatalf("不存在的 external_id 应返回空，got %q", got)
	}
	// 保留治理压缩后：明文缺失时回退到 .jsonl.gz 已结算归档。
	gzPath := filepath.Join(dir, "ext-gz.jsonl.gz")
	if err := os.WriteFile(gzPath, []byte("not-checked-here"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findTranscript("ext-gz"); got != gzPath {
		t.Fatalf("findTranscript(ext-gz) = %q，想要归档 %q", got, gzPath)
	}
}

// checkStartupDispatch：启动时显式 dispatch_id 检查。
func TestCheckStartupDispatch(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(dir, "dispatches.jsonl")
	receipts := filepath.Join(dir, "receipts.jsonl")
	tasks := filepath.Join(dir, "tasks.jsonl")
	t.Setenv("BRIDGE_DISPATCH_LEDGER", ledger)
	t.Setenv("BRIDGE_DISPATCH_RECEIPTS", receipts)
	cfg := &acpConfig{trace: "trace-startup", agent: "pi", remoteCwd: "/work/x", tasksPath: tasks}

	// 无 claim、无收据 → 继续正常流程。
	if done, code := checkStartupDispatch(cfg, "gap-start-01", false); done || code != 0 {
		t.Fatalf("无 claim 时应继续，got done=%v code=%d", done, code)
	}

	// 未终结的 claim → 拒绝（exit 2 + duplicate 行）。
	if _, err := dispatch.Claim(ledger, dispatch.ClaimRequest{
		DispatchID: "gap-start-02", Agent: "pi", WorkingDir: "/work/x",
		ExternalID: "ext-1", PromptSHA256: dispatch.PromptSHA256("do it"), Trace: "trace-other",
	}); err != nil {
		t.Fatal(err)
	}
	if done, code := checkStartupDispatch(cfg, "gap-start-02", false); !done || code != 2 {
		t.Fatalf("未终结 claim 应拒绝，got done=%v code=%d", done, code)
	}
	events, _ := dispatch.ReadEvents(ledger, "gap-start-02")
	var dup int
	for _, e := range events {
		if e.Kind == dispatch.KindDuplicate {
			dup++
		}
	}
	if dup != 1 {
		t.Fatalf("duplicate 行 = %d，想要 1", dup)
	}

	// 已完成有收据 → 复用退出 0，tasks.jsonl 记 receipt-reuse 相位。
	// 独立 trace：tasklog.Read 按 trace 合并同 trace 的 start/end，复用
	// 上面 duplicate 场景的 trace 会把两条终局相位并成一条（真实运行的
	// trace 每 run 唯一，这里只是测试场景隔离）。
	cfg.trace = "trace-startup-reuse"
	tx := filepath.Join(dir, "t.jsonl")
	if err := os.WriteFile(tx, []byte(
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-1"}}`+"\n"+
			`{"k":"turn_end","p":{"stopReason":"end_turn"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.Claim(ledger, dispatch.ClaimRequest{
		DispatchID: "gap-start-03", Agent: "pi", WorkingDir: "/work/x",
		ExternalID: "ext-3", PromptSHA256: dispatch.PromptSHA256("do it"), Trace: "trace-3",
	}); err != nil {
		t.Fatal(err)
	}
	rcpt, status, err := dispatch.TryWriteReceipt(ledger, receipts, dispatch.ReceiptRequest{
		DispatchID: "gap-start-03", Trace: "trace-3", Agent: "pi",
		Backend: "colab", ExternalID: "ext-3", TranscriptPath: tx, WorkingDir: "/work/x",
	})
	if err != nil || status != "written" || rcpt == nil {
		t.Fatalf("写收据 status=%q err=%v", status, err)
	}
	done, code := checkStartupDispatch(cfg, "gap-start-03", false)
	if !done || code != 0 {
		t.Fatalf("有收据应复用退出 0，got done=%v code=%d", done, code)
	}
	recs, err := tasklog.Read(tasks, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range recs {
		if r.Phase == "receipt-reuse" && r.DispatchID == "gap-start-03" && r.ReceiptID == rcpt.ReceiptID {
			found = true
		}
	}
	if !found {
		t.Fatalf("tasks.jsonl 里没有 receipt-reuse 记录：%+v", recs)
	}
}

// gitHead：非 git 目录返回 ""，不报错。
func TestGitHeadNonRepo(t *testing.T) {
	if got := gitHead(t.TempDir()); got != "" {
		t.Fatalf("非 git 目录的 gitHead = %q，想要空", got)
	}
}

// reusableReceipt：无收据时 status=none（runner 方法的纯查部分）。
func TestReusableReceiptNone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BRIDGE_DISPATCH_RECEIPTS", filepath.Join(dir, "receipts.jsonl"))
	r := &acpRunner{cfg: &acpConfig{trace: "t"}}
	if _, status := r.reusableReceipt("gap-none-01"); status != "none" {
		t.Fatalf("无收据时 status=%q，想要 none", status)
	}
}
