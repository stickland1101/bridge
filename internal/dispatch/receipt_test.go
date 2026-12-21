package dispatch

import (
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testPaths(t *testing.T) (ledger, receipts string) {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "dispatches.jsonl"), filepath.Join(dir, "receipts.jsonl")
}

// writeTranscript 写一份 codeg 风格 transcript：turn_end 行带 stopReason，
// update 行带 tool_call。turns 指定 turn_end 的个数（每 turn 一行）。
func writeTranscript(t *testing.T, path string, turns int, lastStop string) {
	t.Helper()
	var lines []string
	for i := 0; i < turns; i++ {
		stop := "end_turn"
		if i == turns-1 {
			stop = lastStop
		}
		lines = append(lines,
			fmt.Sprintf(`{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-%d"}}`, i),
			fmt.Sprintf(`{"k":"turn_end","p":{"stopReason":%q,"durationMs":1000}}`, stop),
		)
	}
	if err := os.WriteFile(path, []byte(joinLines(lines)), 0o600); err != nil {
		t.Fatalf("写 transcript 失败: %v", err)
	}
}

// TestInspectTranscriptGzipTransparent：保留治理压缩后，明文缺失时经
// .jsonl.gz 透明读取，结果与明文逐字节一致（收据复用校验不失效）；
// 直接传 .gz 路径同样可读。
func TestInspectTranscriptGzipTransparent(t *testing.T) {
	dir := t.TempDir()
	tx := filepath.Join(dir, "t.jsonl")
	writeTranscript(t, tx, 2, "end_turn")
	plain, err := InspectTranscript(tx)
	if err != nil || !plain.Exists || plain.Compressed {
		t.Fatalf("明文检查 = %+v err=%v", plain, err)
	}
	raw, err := os.ReadFile(tx)
	if err != nil {
		t.Fatal(err)
	}
	gzPath := tx + ".gz"
	gf, err := os.Create(gzPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(gf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	gf.Close()
	if err := os.Remove(tx); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{tx, gzPath} {
		got, err := InspectTranscript(p)
		if err != nil {
			t.Fatalf("InspectTranscript(%s): %v", p, err)
		}
		if !got.Exists || !got.Compressed {
			t.Fatalf("%s 应经归档读取: %+v", p, got)
		}
		if got.Lines != plain.Lines || got.Turns != plain.Turns ||
			got.LastKind != plain.LastKind || got.LastStop != plain.LastStop ||
			got.TailSHA256 != plain.TailSHA256 {
			t.Fatalf("%s 与明文不一致: got=%+v plain=%+v", p, got, plain)
		}
	}
	missing, err := InspectTranscript(filepath.Join(dir, "nope.jsonl"))
	if err != nil || missing.Exists || missing.Compressed {
		t.Fatalf("全缺失应 Exists=false 不报错: %+v err=%v", missing, err)
	}
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

func testReceiptReq(dispatchID, transcript string) ReceiptRequest {
	return ReceiptRequest{
		DispatchID: dispatchID, Trace: "trace-1", Agent: "custom:pi-remote",
		Backend: "colab", ExternalID: "ext-001",
		TranscriptPath: transcript, WorkingDir: "/home/collin/newapi",
	}
}

// T3a：stopReason=rejected 不产生收据。
func TestReceiptRejectedProducesNone(t *testing.T) {
	ledger, receipts := testPaths(t)
	tx := filepath.Join(t.TempDir(), "t.jsonl")
	writeTranscript(t, tx, 1, "rejected")
	if _, err := Claim(ledger, testClaim("gap-rcpt-01", "trace-1")); err != nil {
		t.Fatalf("claim 失败: %v", err)
	}
	rcpt, status, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-01", tx))
	if err != nil {
		t.Fatalf("TryWriteReceipt 失败: %v", err)
	}
	if status != "not-complete" || rcpt != nil {
		t.Fatalf("rejected 的收据 = %+v status=%q，想要 nil/not-complete", rcpt, status)
	}
	if got, _ := LookupReceipt(receipts, "gap-rcpt-01"); got != nil {
		t.Fatalf("rejected 仍写了收据: %+v", got)
	}
}

// T3b：end_turn 写收据；同一 dispatch 第二次写直接返回已有收据，不写第二份。
func TestReceiptWriteAndReuse(t *testing.T) {
	ledger, receipts := testPaths(t)
	tx := filepath.Join(t.TempDir(), "t.jsonl")
	writeTranscript(t, tx, 2, "end_turn")
	if _, err := Claim(ledger, testClaim("gap-rcpt-02", "trace-1")); err != nil {
		t.Fatalf("claim 失败: %v", err)
	}
	rcpt, status, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-02", tx))
	if err != nil || status != "written" || rcpt == nil {
		t.Fatalf("第一次写收据 = %+v status=%q err=%v，想要 written", rcpt, status, err)
	}
	if rcpt.Turn != 2 || rcpt.StopReason != "end_turn" {
		t.Fatalf("收据 turn/stopReason = %d/%q，想要 2/end_turn", rcpt.Turn, rcpt.StopReason)
	}
	if rcpt.ReceiptID != ReceiptIDFor(rcpt.ExecutionRef, 2) {
		t.Fatalf("收据 id = %q，想要 rcpt-<ref12>-2", rcpt.ReceiptID)
	}
	if rcpt.TranscriptLines != 4 || rcpt.TranscriptSHA256 == "" {
		t.Fatalf("收据 transcript 行数/hash = %d/%q，想要 4/非空", rcpt.TranscriptLines, rcpt.TranscriptSHA256)
	}
	// 第二次写：返回已有收据，不写第二份。
	rcpt2, status2, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-02", tx))
	if err != nil || status2 != "exists" || rcpt2 == nil || rcpt2.ReceiptID != rcpt.ReceiptID {
		t.Fatalf("第二次写收据 = %+v status=%q err=%v，想要 exists/同一份", rcpt2, status2, err)
	}
	// ledger 里 receipt 行只有一行。
	events, _ := ReadEvents(ledger, "gap-rcpt-02")
	n := 0
	for _, e := range events {
		if e.Kind == KindReceipt {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("ledger receipt 行 = %d，想要 1", n)
	}
}

// T3c：end_turn + turn 序号错不复用——收据是 turn 2 的，transcript 已到
// turn 3 时 FindReusableReceipt 不返回它，TryWriteReceipt 也不写第二份。
func TestReceiptStaleTurnNotReused(t *testing.T) {
	ledger, receipts := testPaths(t)
	tx := filepath.Join(t.TempDir(), "t.jsonl")
	writeTranscript(t, tx, 2, "end_turn")
	if _, err := Claim(ledger, testClaim("gap-rcpt-03", "trace-1")); err != nil {
		t.Fatalf("claim 失败: %v", err)
	}
	if _, status, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-03", tx)); err != nil || status != "written" {
		t.Fatalf("写收据 status=%q err=%v，想要 written", status, err)
	}
	// 会话在收据之后又跑了一个 turn。
	writeTranscript(t, tx, 3, "end_turn")
	info, err := InspectTranscript(tx)
	if err != nil {
		t.Fatalf("检查 transcript 失败: %v", err)
	}
	if info.Turns != 3 {
		t.Fatalf("累计 turn 数 = %d，想要 3", info.Turns)
	}
	if _, status := FindReusableReceipt(receipts, "gap-rcpt-03", info); status != "stale-turn" {
		t.Fatalf("turn 错配的复用判定 = %q，想要 stale-turn", status)
	}
	if _, status, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-03", tx)); err != nil || status != "stale-turn" {
		t.Fatalf("turn 错配时再写收据 status=%q err=%v，想要 stale-turn（不写第二份）", status, err)
	}
}

// T4：transcript 删除后收据复用失败，返回“未知”而非“完成”。
func TestReceiptTranscriptDeletedIsUnknown(t *testing.T) {
	ledger, receipts := testPaths(t)
	tx := filepath.Join(t.TempDir(), "t.jsonl")
	writeTranscript(t, tx, 1, "end_turn")
	if _, err := Claim(ledger, testClaim("gap-rcpt-04", "trace-1")); err != nil {
		t.Fatalf("claim 失败: %v", err)
	}
	if _, status, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-04", tx)); err != nil || status != "written" {
		t.Fatalf("写收据 status=%q err=%v，想要 written", status, err)
	}
	// transcript 被删/轮转。
	if err := os.Remove(tx); err != nil {
		t.Fatalf("删 transcript 失败: %v", err)
	}
	info, err := InspectTranscript(tx)
	if err != nil {
		t.Fatalf("检查已删 transcript 失败: %v", err)
	}
	if info.Exists {
		t.Fatalf("已删 transcript 仍判存在")
	}
	if _, status := FindReusableReceipt(receipts, "gap-rcpt-04", info); status != "unverifiable" {
		t.Fatalf("transcript 删除后的复用判定 = %q，想要 unverifiable（未知，非完成）", status)
	}
}

// InspectTranscript：turn 计数、最后 kind/stopReason、未闭合 tool_call。
func TestInspectTranscript(t *testing.T) {
	tx := filepath.Join(t.TempDir(), "t.jsonl")
	lines := []string{
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-a"}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolCallId":"tc-b","title":"rm old file"}}`,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"working"}}}`,
	}
	if err := os.WriteFile(tx, []byte(joinLines(lines)), 0o600); err != nil {
		t.Fatalf("写 transcript 失败: %v", err)
	}
	info, err := InspectTranscript(tx)
	if err != nil {
		t.Fatalf("检查失败: %v", err)
	}
	if !info.Exists || info.Lines != 4 || info.Turns != 1 {
		t.Fatalf("检查结果 = %+v，想要 exists/lines=4/turns=1", info)
	}
	if info.LastKind != "agent_message_chunk" && info.LastKind != "update" {
		t.Fatalf("最后 kind = %q，想要 update", info.LastKind)
	}
	if info.LastStop != "end_turn" {
		t.Fatalf("最后 stopReason = %q，想要 end_turn", info.LastStop)
	}
	if len(info.UnclosedToolCalls) != 1 || info.UnclosedToolCalls[0] != "tool_call tc-b (rm old file)" {
		t.Fatalf("未闭合 tool_call = %q，想要 [tool_call tc-b (rm old file)]", info.UnclosedToolCalls)
	}
	if info.TailSHA256 == "" {
		t.Fatalf("尾部 hash 为空")
	}
}

// 月归档：上月文件在写收据时被归档为 receipts-YYYY-MM.jsonl，
// Lookup 仍能跨归档找到收据。
func TestReceiptMonthlyArchive(t *testing.T) {
	ledger, receipts := testPaths(t)
	tx := filepath.Join(t.TempDir(), "t.jsonl")
	writeTranscript(t, tx, 1, "end_turn")
	if _, status, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-05", tx)); err != nil || status != "written" {
		t.Fatalf("写收据 status=%q err=%v，想要 written", status, err)
	}
	// 把 active 文件 mtime 改到上月，再写另一份收据触发归档。
	lastMonth := time.Now().AddDate(0, -1, 0)
	if err := os.Chtimes(receipts, lastMonth, lastMonth); err != nil {
		t.Fatalf("改 mtime 失败: %v", err)
	}
	tx2 := filepath.Join(t.TempDir(), "t2.jsonl")
	writeTranscript(t, tx2, 1, "end_turn")
	if _, status, err := TryWriteReceipt(ledger, receipts, testReceiptReq("gap-rcpt-06", tx2)); err != nil || status != "written" {
		t.Fatalf("第二份收据 status=%q err=%v，想要 written", status, err)
	}
	// 旧收据已归档，但 Lookup 仍找得到。
	if got, _ := LookupReceipt(receipts, "gap-rcpt-05"); got == nil {
		t.Fatalf("归档后旧收据找不到了")
	}
	if got, _ := LookupReceipt(receipts, "gap-rcpt-06"); got == nil {
		t.Fatalf("新收据找不到了")
	}
}
