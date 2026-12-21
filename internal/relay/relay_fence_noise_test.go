package relay

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// 问题清单 #48 根因：空载 backend 被探活方每 5 秒 forward 一次。accept 时
// 没有持有者，ServeBackend 快照到零 fence；handleConn 旧路径把它当
// FENCE-REJECT 逐条记录。空载不是 fencing 冲突，必须快速 503，且不能记
// FENCE-REJECT / RELAY-STREAM-DROP。
func TestEmptyBackendProbesDoNotLookLikeFenceRejects(t *testing.T) {
	oldEmpty, oldFence, oldDrop := emptyLogWindow(), fenceRejectLogWindow(), streamDropLogWindow()
	setEmptyLogWindow(time.Minute)
	setFenceRejectLogWindow(time.Minute)
	setStreamDropLogWindow(time.Minute)
	t.Cleanup(func() {
		setEmptyLogWindow(oldEmpty)
		setFenceRejectLogWindow(oldFence)
		setStreamDropLogWindow(oldDrop)
	})

	f := newFixture(t, Config{})
	for i := 0; i < 20; i++ {
		if code, _ := f.get("/v1/health"); code != 503 {
			t.Fatalf("空载应快速 503，得到 %d", code)
		}
	}
	if n := f.logs.count("FENCE-REJECT"); n != 0 {
		t.Fatalf("空载探活不应记 FENCE-REJECT，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.logs.count("RELAY-STREAM-DROP"); n != 0 {
		t.Fatalf("空载拒绝不应记 RELAY-STREAM-DROP，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.rs.StreamDrops(); n != 0 {
		t.Fatalf("空载拒绝不应增加杀流计数，实际 %d", n)
	}
	if n := f.logs.count("空载"); n != 1 {
		t.Fatalf("空载日志应按窗口聚合为 1 行，实际 %d\n%s", n, f.logs.dump())
	}
}

// 空载日志窗口内聚合，窗口过期才再记一条并带出抑制计数。5 个空载 backend
// 持续探活时，日志量从每 backend 每分钟数行降到每 backend 每窗口一行。
func TestEmptyLogAggregatesCountPerBackend(t *testing.T) {
	oldWindow := emptyLogWindow()
	setEmptyLogWindow(60 * time.Second)
	t.Cleanup(func() { setEmptyLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	for i := 0; i < 20; i++ {
		f.rs.logEmpty("colab-b")
	}
	if n := f.logs.count("BACKEND colab-b 空载"); n != 1 {
		t.Fatalf("窗口内同一 backend 只应记 1 行，实际 %d\n%s", n, f.logs.dump())
	}
	if line := f.logs.find("BACKEND colab-b 空载"); strings.Contains(line, "此前") {
		t.Fatalf("首条空载日志不应带抑制计数：%s", line)
	}

	v, ok := f.rs.emptyLog.Load("colab-b")
	if !ok {
		t.Fatal("emptyLog 未记录 colab-b 的限频状态")
	}
	v.(*rateLog).last.Store(time.Now().Unix() - 61)
	f.rs.logEmpty("colab-b")

	if n := f.logs.count("BACKEND colab-b 空载"); n != 2 {
		t.Fatalf("窗口过期后应再记 1 行，实际 %d\n%s", n, f.logs.dump())
	}
	if line := f.logs.find("此前 19 次未记录"); line == "" || !strings.Contains(line, "colab-b") {
		t.Fatalf("放行时应带出 19 次抑制计数，实际日志：\n%s", f.logs.dump())
	}

	// 另一个 backend 独立计数，不受 colab-b 的影响。
	f.rs.logEmpty("colab-c")
	if n := f.logs.count("BACKEND colab-c 空载"); n != 1 {
		t.Fatalf("不同 backend 应各自立即记首条，实际 %d\n%s", n, f.logs.dump())
	}
}

// accept 时恰好没持有者、随后执行端注册上来：零 fence 表示“没有快照”，
// 应使用当前持有者转发，而不是把自己伪装成 stale holder 记 FENCE-REJECT。
func TestZeroFenceAdoptsCurrentHolder(t *testing.T) {
	oldWindow := fenceRejectLogWindow()
	setFenceRejectLogWindow(time.Minute)
	t.Cleanup(func() { setFenceRejectLogWindow(oldWindow) })

	f := newFixture(t, Config{})
	f.executor(echoHandler())

	client, server := net.Pipe()
	defer client.Close()
	go f.rs.handleConn(server, "agent", fence{})
	fmt.Fprint(client, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
	buf := make([]byte, 256)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := client.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "pong") {
		t.Fatalf("零 fence 应转发给当前持有者，得到 %q err=%v\n%s", buf[:n], err, f.logs.dump())
	}
	if got := f.logs.count("FENCE-REJECT"); got != 0 {
		t.Fatalf("注册竞态不应记 FENCE-REJECT，实际 %d\n%s", got, f.logs.dump())
	}
}

// 真 stale 反例：当前有持有者，但连接拿的是非零旧凭证 → 仍必须记
// FENCE-REJECT 并 503，不能因为压噪把真故障一起吞掉。
func TestStaleForwardStillFenceRejected(t *testing.T) {
	f := newFixture(t, Config{})
	f.executor(echoHandler())
	cur, tok, ok := f.rs.Fence("agent")
	if !ok || cur == 0 {
		t.Fatal("执行端注册后应有 fence")
	}

	client, server := net.Pipe()
	defer client.Close()
	go f.rs.handleConn(server, "agent", fence{generation: cur + 1, token: tok})
	fmt.Fprint(client, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
	buf := make([]byte, 64)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := client.Read(buf)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 503") {
		t.Fatalf("旧凭证转发应被 503 拒绝，得到 %q err=%v", buf[:n], err)
	}
	if n := f.logs.count("FENCE-REJECT op=forward name=agent"); n != 1 {
		t.Fatalf("真 stale forward 仍应记 1 条 FENCE-REJECT，实际 %d\n%s", n, f.logs.dump())
	}
}

// 空载时即使连接带着上一轮的旧 snapshot（非零 fence），当前没有持有者，
// 也按空载处理：这不是写回当前状态，不该产生 FENCE-REJECT。
func TestEmptyWithStaleSnapshotStillFastRejects(t *testing.T) {
	f := newFixture(t, Config{})

	client, server := net.Pipe()
	defer client.Close()
	go f.rs.handleConn(server, "agent", fence{generation: 7, token: "old"})
	fmt.Fprint(client, "GET /v1/health HTTP/1.1\r\nHost: x\r\n\r\n")
	buf := make([]byte, 64)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := client.Read(buf)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 503") {
		t.Fatalf("空载应 503，得到 %q err=%v", buf[:n], err)
	}
	if n := f.logs.count("FENCE-REJECT"); n != 0 {
		t.Fatalf("空载 + 旧 snapshot 不应记 FENCE-REJECT，实际 %d\n%s", n, f.logs.dump())
	}
	if n := f.logs.count("空载"); n != 1 {
		t.Fatalf("空载应记 1 行聚合日志，实际 %d\n%s", n, f.logs.dump())
	}
}
