package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/taskqueue"
)

func TestWriteQueue(t *testing.T) {
	var b bytes.Buffer
	now := time.Now().UnixMilli()
	writeQueue(&b, "/tmp/q.json", []taskqueue.Ticket{
		{ID: "tr-1", PID: 123, EnqueuedAt: now - 1000, EstMB: 300, Want: "colab", Agent: "pi",
			Priority: 5, DeadlineMS: now + 60_000},
		{ID: "tr-2", PID: 124, EnqueuedAt: now - 500},
	})
	out := b.String()
	for _, want := range []string{"/tmp/q.json", "tr-1", "tr-2", "colab", "pi", "300", "PRIO", "1m0s"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q：\n%s", want, out)
		}
	}
	if !strings.Contains(out, "POS") {
		t.Fatalf("缺少表头：\n%s", out)
	}
}

func TestWriteQueueEmpty(t *testing.T) {
	var b bytes.Buffer
	writeQueue(&b, "/tmp/q.json", nil)
	if !strings.Contains(b.String(), "暂无等待任务") {
		t.Fatalf("空队列文案缺失：%q", b.String())
	}
}
