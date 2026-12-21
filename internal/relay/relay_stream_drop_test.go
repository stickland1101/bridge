package relay

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// 问题清单 #48：健康探活每 5 秒一次，执行端处理完请求主动 RST 属于常态，
// relay 却把每条 err=<nil> 的 RELAY-STREAM-DROP 都逐条记下来，12 小时能刷
// 8 万多行。这类“正常关闭但流已作废”的日志按 backend 60 秒窗口抑制：
// 首条立即记，窗口内只累加，下一次放行时带出“此前 N 次未记录”。
func TestStreamDropNilErrRateLimited(t *testing.T) {
	oldWindow := streamDropLogWindow()
	setStreamDropLogWindow(60 * time.Second)
	t.Cleanup(func() { setStreamDropLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	f.rs.streamDrop("kaggle-1", nil, "remote-rst", nil)

	if n := f.logs.count("RELAY-STREAM-DROP backend=kaggle-1"); n != 1 {
		t.Fatalf("首条 err=nil 的 STREAM-DROP 应立即记，实际 %d 条\n%s", n, f.logs.dump())
	}
	if line := f.logs.find("RELAY-STREAM-DROP backend=kaggle-1"); strings.Contains(line, "此前") {
		t.Fatalf("首条不应带抑制计数：%s", line)
	}

	// 同一 backend 在窗口内重复：全部抑制，只累加计数。
	for i := 0; i < 100; i++ {
		f.rs.streamDrop("kaggle-1", nil, "remote-rst", nil)
	}
	if n := f.logs.count("RELAY-STREAM-DROP backend=kaggle-1"); n != 1 {
		t.Fatalf("窗口内同一 backend 只应记 1 条，实际 %d 条\n%s", n, f.logs.dump())
	}

	// 窗口过期：把 last 拨回 61 秒前，下一次放行必须带出抑制数。
	v, ok := f.rs.streamDropLog.Load("kaggle-1")
	if !ok {
		t.Fatal("streamDropLog 未记录 kaggle-1 的限频状态")
	}
	v.(*rateLog).last.Store(time.Now().Unix() - 61)
	f.rs.streamDrop("kaggle-1", nil, "remote-rst", nil)

	if n := f.logs.count("RELAY-STREAM-DROP backend=kaggle-1"); n != 2 {
		t.Fatalf("窗口过期后应再记 1 条，实际 %d 条\n%s", n, f.logs.dump())
	}
	line := f.logs.find("此前 100 次未记录")
	if line == "" || !strings.Contains(line, "backend=kaggle-1") {
		t.Fatalf("放行时应带出 100 次抑制计数，实际日志：\n%s", f.logs.dump())
	}
}

// err 非 nil 是真异常（隧道断开/流被复位），必须逐条可见，绝不进抑制窗口，
// 也不能把 err=nil 的抑制计数带进异常行。
func TestStreamDropRealErrNeverSuppressed(t *testing.T) {
	oldWindow := streamDropLogWindow()
	setStreamDropLogWindow(time.Hour) // 窗口够大：一旦被抑制就一定看得见
	t.Cleanup(func() { setStreamDropLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	boom := errors.New("tunnel closed")

	// 先制造一批 err=nil 噪音，再打真异常：两者互不影响。
	for i := 0; i < 50; i++ {
		f.rs.streamDrop("kaggle-1", nil, "remote-rst", nil)
	}
	const real = 7
	for i := 0; i < real; i++ {
		f.rs.streamDrop("kaggle-1", nil, "tunnel-closed", boom)
	}

	if n := f.logs.count("RELAY-STREAM-DROP backend=kaggle-1"); n != real+1 {
		t.Fatalf("真异常应逐条记（%d 条）+ err=nil 首条，实际 %d 条\n%s", real, n, f.logs.dump())
	}
	if n := f.logs.count("err=tunnel closed"); n != real {
		t.Fatalf("真异常逐条可见，want %d got %d\n%s", real, n, f.logs.dump())
	}
	for _, line := range strings.Split(f.logs.dump(), "\n") {
		if strings.Contains(line, "err=tunnel closed") && strings.Contains(line, "此前") {
			t.Fatalf("真异常行不应带抑制计数：%s", line)
		}
	}
	// err=nil 的抑制状态不该被真异常“冲掉”。
	v, ok := f.rs.streamDropLog.Load("kaggle-1")
	if !ok {
		t.Fatal("streamDropLog 未记录 kaggle-1 的限频状态")
	}
	if got, want := v.(*rateLog).skipped.Load(), int64(49); got != want {
		t.Fatalf("err=nil 抑制计数被真异常污染：want %d got %d", want, got)
	}
}

// 不同 backend 各自独立计数：一个后端刷屏不能把另一个后端的第一条吞掉。
func TestStreamDropPerBackendIndependent(t *testing.T) {
	oldWindow := streamDropLogWindow()
	setStreamDropLogWindow(60 * time.Second)
	t.Cleanup(func() { setStreamDropLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	for i := 0; i < 40; i++ {
		f.rs.streamDrop("kaggle-1", nil, "remote-rst", nil)
	}
	for i := 0; i < 40; i++ {
		f.rs.streamDrop("kaggle-2", nil, "remote-rst", nil)
	}
	f.rs.streamDrop("colab-h", nil, "remote-rst", nil)

	for _, name := range []string{"kaggle-1", "kaggle-2", "colab-h"} {
		if n := f.logs.count("RELAY-STREAM-DROP backend=" + name); n != 1 {
			t.Fatalf("backend %s 应各记 1 条，实际 %d 条\n%s", name, n, f.logs.dump())
		}
	}
	// 窗口过期时各自带出自己的抑制数，不串号。
	for _, name := range []string{"kaggle-1", "kaggle-2"} {
		v, ok := f.rs.streamDropLog.Load(name)
		if !ok {
			t.Fatalf("streamDropLog 未记录 %s", name)
		}
		v.(*rateLog).last.Store(time.Now().Unix() - 61)
	}
	f.rs.streamDrop("kaggle-1", nil, "remote-rst", nil)
	f.rs.streamDrop("kaggle-2", nil, "remote-rst", nil)
	if line := f.logs.find("此前 39 次未记录"); line == "" {
		t.Fatalf("窗口过期应带出 39 次抑制计数，实际：\n%s", f.logs.dump())
	}
	if n := f.logs.count("此前 39 次未记录"); n != 2 {
		t.Fatalf("两个 backend 各应带出一次抑制计数，实际 %d 条\n%s", n, f.logs.dump())
	}
}

// 并发下每个 backend 每窗口仍只放行一条，抑制计数一条不丢。
func TestStreamDropConcurrentNoLostCount(t *testing.T) {
	oldWindow := streamDropLogWindow()
	setStreamDropLogWindow(time.Hour)
	t.Cleanup(func() { setStreamDropLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	const goroutines, per = 16, 25

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				f.rs.streamDrop("kaggle", nil, "remote-rst", nil)
			}
		}()
	}
	wg.Wait()

	if n := f.logs.count("RELAY-STREAM-DROP backend=kaggle"); n != 1 {
		t.Fatalf("并发下同一窗口只应记 1 条，实际 %d 条\n%s", n, f.logs.dump())
	}
	v, ok := f.rs.streamDropLog.Load("kaggle")
	if !ok {
		t.Fatal("streamDropLog 未记录 kaggle 的限频状态")
	}
	if got, want := v.(*rateLog).skipped.Load(), int64(goroutines*per-1); got != want {
		t.Fatalf("并发抑制计数丢数：want %d got %d", want, got)
	}
}
