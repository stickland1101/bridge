package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testLedger(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "dispatches.jsonl")
}

func testClaim(id, trace string) ClaimRequest {
	return ClaimRequest{
		DispatchID: id, Agent: "custom:pi-remote",
		WorkingDir: "/home/collin/newapi", Backend: "colab",
		ExternalID: "ext-001", PromptSHA256: PromptSHA256("do GAP-012"),
		Trace: trace,
	}
}

// T1：同一 dispatch_id 两次 claim，第二次返回已有行且不启动
// （duplicate 行可查；started 行仍只有一行）。
func TestClaimDuplicate(t *testing.T) {
	p := testLedger(t)
	first, err := Claim(p, testClaim("gap-012-20261127-01", "trace-aaa"))
	if err != nil {
		t.Fatalf("第一次 claim 失败: %v", err)
	}
	if first.Status != ClaimStarted {
		t.Fatalf("第一次 claim 状态 = %q，想要 %q", first.Status, ClaimStarted)
	}
	second, err := Claim(p, testClaim("gap-012-20261127-01", "trace-bbb"))
	if err != nil {
		t.Fatalf("第二次 claim 失败: %v", err)
	}
	if second.Status != ClaimDuplicate {
		t.Fatalf("第二次 claim 状态 = %q，想要 %q", second.Status, ClaimDuplicate)
	}
	if second.Existing == nil || second.Existing.Trace != "trace-aaa" {
		t.Fatalf("第二次 claim 没返回已有的那一行: %+v", second.Existing)
	}
	events, err := ReadEvents(p, "gap-012-20261127-01")
	if err != nil {
		t.Fatalf("读 ledger 失败: %v", err)
	}
	var started, duplicate int
	for _, e := range events {
		switch e.Kind {
		case KindStarted:
			started++
		case KindDuplicate:
			duplicate++
		}
	}
	if started != 1 || duplicate != 1 {
		t.Fatalf("started=%d duplicate=%d，想要 1/1（事件：%+v）", started, duplicate, events)
	}
}

// T1b：派发脚本预写的 started 行（trace 为空）可被带 token 的 claim 接管，
// token 不对的 claim 被拒。
func TestClaimAdoptScriptPlaceholder(t *testing.T) {
	p := testLedger(t)
	token := NewClaimToken()
	// 脚本在调 codeg API 之前预写 started 行（trace 为空，detail 绑 token）。
	if _, err := AppendEvent(p, Event{
		DispatchID: "gap-036-20261127-01", Kind: KindStarted,
		Agent: "custom:qoder-cn-remote", WorkingDir: "/home/collin/newapi",
		ExternalID: "ext-719", PromptSHA256: shortHash(PromptSHA256("do GAP-036")),
		Detail: ClaimTokenDetail(token),
	}); err != nil {
		t.Fatalf("脚本预写 started 失败: %v", err)
	}
	// token 对上 → 接管。
	adopted, err := Claim(p, ClaimRequest{
		DispatchID: "gap-036-20261127-01", ClaimToken: token,
		Agent: "custom:qoder-cn-remote", WorkingDir: "/home/collin/newapi",
		ExternalID: "ext-719", PromptSHA256: PromptSHA256("do GAP-036"), Trace: "trace-719",
	})
	if err != nil {
		t.Fatalf("接管 claim 失败: %v", err)
	}
	if adopted.Status != ClaimAdopted {
		t.Fatalf("接管 claim 状态 = %q，想要 %q", adopted.Status, ClaimAdopted)
	}
	// 另一路（token 不同）再 claim → duplicate。
	other, err := Claim(p, ClaimRequest{
		DispatchID: "gap-036-20261127-01", ClaimToken: NewClaimToken(),
		ExternalID: "ext-720", PromptSHA256: PromptSHA256("do GAP-036"), Trace: "trace-720",
	})
	if err != nil {
		t.Fatalf("第二路 claim 失败: %v", err)
	}
	if other.Status != ClaimDuplicate {
		t.Fatalf("第二路 claim 状态 = %q，想要 %q", other.Status, ClaimDuplicate)
	}
}

// T1c：v1 回退键——dispatch_id 为空时，同一 external_id + 同一 prompt
// 文本的第二次 claim 也是 duplicate；prompt 差一个字即视为不同派发。
func TestClaimFallbackKey(t *testing.T) {
	p := testLedger(t)
	base := ClaimRequest{
		Agent: "custom:pi-remote", WorkingDir: "/home/collin/newapi",
		ExternalID: "ext-100", Trace: "trace-1",
	}
	c1 := base
	c1.PromptSHA256 = PromptSHA256("do the thing")
	if res, err := Claim(p, c1); err != nil || res.Status != ClaimStarted {
		t.Fatalf("第一次 claim = %+v, err=%v，想要 started", res, err)
	}
	c2 := base
	c2.PromptSHA256 = PromptSHA256("do the thing")
	c2.Trace = "trace-2"
	if res, err := Claim(p, c2); err != nil || res.Status != ClaimDuplicate {
		t.Fatalf("同一 prompt 第二次 claim = %+v, err=%v，想要 duplicate", res, err)
	}
	c3 := base
	c3.PromptSHA256 = PromptSHA256("do the thing!")
	c3.Trace = "trace-3"
	if res, err := Claim(p, c3); err != nil || res.Status != ClaimStarted {
		t.Fatalf("差一个字的 prompt claim = %+v, err=%v，想要 started（v1 盲区：键不等）", res, err)
	}
}

// T2：flock 下 10 并发 claim，只有一行 started。
func TestClaimConcurrent(t *testing.T) {
	p := testLedger(t)
	var wg sync.WaitGroup
	results := make([]ClaimResult, 10)
	errs := make([]error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = Claim(p, testClaim("gap-race-20261127-01", fmt.Sprintf("trace-%d", i)))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("claim %d 失败: %v", i, err)
		}
	}
	started := 0
	for _, r := range results {
		if r.Status == ClaimStarted {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("started 次数 = %d，想要 1（结果：%+v）", started, results)
	}
	events, _ := ReadEvents(p, "gap-race-20261127-01")
	var nStarted int
	for _, e := range events {
		if e.Kind == KindStarted {
			nStarted++
		}
	}
	if nStarted != 1 {
		t.Fatalf("ledger 里 started 行 = %d，想要 1", nStarted)
	}
}

// seq 单调：同一 dispatch 的事件 seq 从 1 起严格递增。
func TestSeqMonotonic(t *testing.T) {
	p := testLedger(t)
	for i := 0; i < 5; i++ {
		if _, err := AppendEvent(p, Event{DispatchID: "gap-seq-01", Kind: KindTurnRetry, Attempt: i + 1}); err != nil {
			t.Fatalf("append %d 失败: %v", i, err)
		}
	}
	events, err := ReadEvents(p, "gap-seq-01")
	if err != nil {
		t.Fatalf("读 ledger 失败: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("事件数 = %d，想要 5", len(events))
	}
	for i, e := range events {
		if e.Seq != i+1 {
			t.Fatalf("第 %d 个事件 seq=%d，想要 %d", i, e.Seq, i+1)
		}
	}
}

// 损坏行容错：坏行跳过，不整文件作废；后续 claim 仍能读到已有行。
func TestCorruptLineTolerated(t *testing.T) {
	p := testLedger(t)
	if _, err := Claim(p, testClaim("gap-corrupt-01", "trace-1")); err != nil {
		t.Fatalf("第一次 claim 失败: %v", err)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("打开 ledger 失败: %v", err)
	}
	_, _ = f.WriteString("{not json\n\n")
	_ = f.Close()
	if res, err := Claim(p, testClaim("gap-corrupt-01", "trace-2")); err != nil || res.Status != ClaimDuplicate {
		t.Fatalf("坏行后第二次 claim = %+v, err=%v，想要 duplicate", res, err)
	}
}

// 终结后不再算 duplicate：已有 receipt 的 dispatch 可重新 claim
// （复用走收据路径，不走 duplicate 拒绝）。
func TestClaimAfterReceiptNotDuplicate(t *testing.T) {
	p := testLedger(t)
	if _, err := Claim(p, testClaim("gap-done-01", "trace-1")); err != nil {
		t.Fatalf("第一次 claim 失败: %v", err)
	}
	if _, err := AppendEvent(p, Event{DispatchID: "gap-done-01", Kind: KindReceipt, Detail: "receipt_id=rcpt-x-1"}); err != nil {
		t.Fatalf("写 receipt 事件失败: %v", err)
	}
	res, err := Claim(p, testClaim("gap-done-01", "trace-2"))
	if err != nil {
		t.Fatalf("终结后 claim 失败: %v", err)
	}
	if res.Status != ClaimStarted {
		t.Fatalf("终结后 claim 状态 = %q，想要 started（收据路径接管复用判定）", res.Status)
	}
}

// dispatch_id 格式与 execution_ref。
func TestDispatchIDValidation(t *testing.T) {
	if got := CleanDispatchID("gap-012-20261127-01"); got != "gap-012-20261127-01" {
		t.Fatalf("合法 id 被拒: %q", got)
	}
	for _, bad := range []string{"", "short", "a b", "-lead", ".dot", "x/y", strings.Repeat("a", 129)} {
		if got := CleanDispatchID(bad); got != "" {
			t.Fatalf("非法 id %q 通过校验: %q", bad, got)
		}
	}
	ref := ExecutionRef("gap-012-20261127-01")
	if len(ref) != 32 {
		t.Fatalf("execution_ref 长度 = %d，想要 32", len(ref))
	}
	if ref != ExecutionRef("gap-012-20261127-01") {
		t.Fatalf("execution_ref 不确定")
	}
	if ref == ExecutionRef("gap-012-20261127-02") {
		t.Fatalf("不同 dispatch_id 算出相同 execution_ref")
	}
	if got := NewDispatchID(); CleanDispatchID(got) == "" {
		t.Fatalf("生成的 dispatch_id 不合法: %q", got)
	}
}

// turn_retry 计数与 unknown 清单往返。
func TestTurnRetryCountAndUnknown(t *testing.T) {
	p := testLedger(t)
	if _, err := Claim(p, testClaim("gap-retry-01", "trace-1")); err != nil {
		t.Fatalf("claim 失败: %v", err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := AppendEvent(p, Event{DispatchID: "gap-retry-01", Kind: KindTurnRetry, Attempt: i}); err != nil {
			t.Fatalf("append turn_retry %d 失败: %v", i, err)
		}
	}
	n, err := TurnRetryCount(p, "gap-retry-01")
	if err != nil || n != 3 {
		t.Fatalf("turn_retry 计数 = %d, err=%v，想要 3", n, err)
	}
	items := []string{"tool_call abc (rm -rf /tmp/x)", "tool_call def"}
	if _, err := AppendEvent(p, Event{DispatchID: "gap-retry-01", Kind: KindUnknown, Detail: UnknownDetail(items, "1006 预算耗尽")}); err != nil {
		t.Fatalf("append unknown 失败: %v", err)
	}
	got, err := LatestUnknown(p, "gap-retry-01")
	if err != nil {
		t.Fatalf("读 unknown 失败: %v", err)
	}
	if len(got) != len(items) || got[0] != items[0] || got[1] != items[1] {
		t.Fatalf("unknown 清单 = %q，想要 %q", got, items)
	}
}
