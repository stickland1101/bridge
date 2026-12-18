package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/tasklog"
)

func TestWriteTasksAndFind(t *testing.T) {
	recs := []tasklog.Record{
		{Trace: "tr-1", Kind: "exec", Mode: "remote", Backend: "colab",
			StartedAt: 1_700_000_000_000, ExitCode: 0, DurMS: 1234,
			RemotePID: 42, PeakRSSMB: 88, Argv0: "nvidia-smi"},
		{Trace: "tr-2", Kind: "acp", Mode: "local", Backend: "local",
			StartedAt: 1_700_000_100_000, ExitCode: 1, ErrorCode: "adapter_start_failed",
			Adapter: "claude-agent-acp"},
	}
	var b bytes.Buffer
	writeTasks(&b, recs)
	out := b.String()
	for _, want := range []string{"tr-1", "colab", "nvidia-smi", "tr-2",
		"adapter_start_failed", "claude-agent-acp", "88"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q：\n%s", want, out)
		}
	}
	got, ok := findTask(recs, "tr-2")
	if !ok || got.Kind != "acp" {
		t.Fatalf("findTask = %+v ok=%v", got, ok)
	}
	if _, ok := findTask(recs, "nope"); ok {
		t.Fatal("不存在的 trace 不应命中")
	}
}

func TestWriteTaskDetail(t *testing.T) {
	var b bytes.Buffer
	writeTaskDetail(&b, tasklog.Record{
		Trace: "tr-d", Kind: "exec", Backend: "agent", Mode: "remote",
		Reason: "ready", ExitCode: 0, PeakRSSMB: 12, RemotePID: 7,
	})
	out := b.String()
	for _, want := range []string{"tr-d", "agent", "peak_rss_mb", "12", "remote_pid"} {
		if !strings.Contains(out, want) {
			t.Fatalf("详情缺少 %q：\n%s", want, out)
		}
	}
}

// A-v1：receipt-reuse 相位在 tasks show 里显示 dispatch_id/receipt_id。
func TestWriteTaskDetailReceiptReuse(t *testing.T) {
	var b bytes.Buffer
	writeTaskDetail(&b, tasklog.Record{
		Trace: "tr-r", Kind: "acp", Phase: "receipt-reuse", ExitCode: 0,
		DispatchID: "gap-012-20261127-01", ReceiptID: "rcpt-abcdef0123-2",
	})
	out := b.String()
	for _, want := range []string{"receipt-reuse", "gap-012-20261127-01", "rcpt-abcdef0123-2", "收据复用"} {
		if !strings.Contains(out, want) {
			t.Fatalf("收据复用详情缺少 %q：\n%s", want, out)
		}
	}
}

// A-v1：dispatch 状态判定（completed/running/abandoned/ended-no-receipt/unknown）。
func TestDispatchState(t *testing.T) {
	started := dispatch.Event{DispatchID: "d1", Kind: dispatch.KindStarted, Seq: 1}
	turnEnd := dispatch.Event{DispatchID: "d1", Kind: dispatch.KindTurnEnd, Seq: 2}
	abandoned := dispatch.Event{DispatchID: "d1", Kind: dispatch.KindAbandoned, Seq: 2}
	settled := dispatch.Event{DispatchID: "d1", Kind: dispatch.KindSettled, Seq: 2}
	rcpt := &dispatch.Receipt{ReceiptID: "rcpt-x-1", DispatchID: "d1", Turn: 1}
	cases := []struct {
		name   string
		events []dispatch.Event
		rcpt   *dispatch.Receipt
		want   string
	}{
		{"completed", []dispatch.Event{started}, rcpt, "completed"},
		{"running", []dispatch.Event{started}, nil, "running"},
		{"abandoned", []dispatch.Event{started, abandoned}, nil, "abandoned"},
		{"settled", []dispatch.Event{started, settled}, nil, "settled"},
		{"ended-no-receipt", []dispatch.Event{started, turnEnd}, nil, "ended-no-receipt"},
		{"unknown", nil, nil, "unknown"},
	}
	for _, c := range cases {
		if got := dispatchState(c.events, c.rcpt); got != c.want {
			t.Fatalf("%s: 状态 = %q，想要 %q", c.name, got, c.want)
		}
	}
}
