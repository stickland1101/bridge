package sessionclient

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// 「第一条 prompt 早于连接就绪」：读协程先跑、消费方后到，数据必须一字不差。
func TestInputKeepsEarlyData(t *testing.T) {
	payload := strings.Repeat("0123456789abcdef", 4096) // 64KB，正好是管道容量量级
	in := NewInput(8 << 20)
	go in.Feed(strings.NewReader(payload))
	time.Sleep(100 * time.Millisecond) // 模拟还在探测后端/推目录

	var got bytes.Buffer
	if err := in.CopyFrom(0, &got); err != nil {
		t.Fatal(err)
	}
	if got.String() != payload {
		t.Fatalf("丢数据：收到 %d 字节，期望 %d", got.Len(), len(payload))
	}
}

// 上限真的生效：超出后读协程停下；Release 之后继续。
func TestInputBlocksWhenFullAndResumesOnRelease(t *testing.T) {
	in := NewInput(8)
	go in.Feed(io.MultiReader(strings.NewReader("abcdefgh"), strings.NewReader("IJKLMNOP")))
	time.Sleep(100 * time.Millisecond)
	if end := in.End(); end != 8 {
		t.Fatalf("上限 8 字节却读入了 %d", end)
	}
	p, _, err := in.Read(0, 100, nil)
	if err != nil || string(p) != "abcdefgh" {
		t.Fatalf("got %q %v", p, err)
	}
	// 读过不等于释放：这时还应该卡着（要留着重发）。
	time.Sleep(50 * time.Millisecond)
	if in.End() != 8 {
		t.Fatal("未 Release 就继续读入了")
	}
	in.Release(8)
	p, _, err = in.Read(8, 100, nil)
	if err != nil || len(p) == 0 || !strings.HasPrefix("IJKLMNOP", string(p)) {
		t.Fatalf("Release 后应继续读入：%q %v", p, err)
	}
}

// 按偏移重读（断线重发的基础），以及被释放的偏移明确报错而不是给出错误数据。
func TestInputRereadAndTrim(t *testing.T) {
	in := NewInput(1 << 20)
	go in.Feed(strings.NewReader("0123456789"))
	if _, eof, _ := in.Read(10, 1, nil); !eof {
		t.Fatal("读到末尾应报 eof")
	}
	for _, off := range []uint64{0, 3, 9} {
		p, _, err := in.Read(off, 100, nil)
		if err != nil || string(p) != "0123456789"[off:] {
			t.Fatalf("off=%d got %q %v", off, p, err)
		}
	}
	in.Release(4)
	if in.Base() != 4 {
		t.Fatalf("base=%d", in.Base())
	}
	if _, _, err := in.Read(3, 1, nil); !errors.Is(err, ErrTrimmed) {
		t.Fatalf("已释放的偏移应返回 ErrTrimmed，得到 %v", err)
	}
	if p, _, _ := in.Read(4, 3, nil); string(p) != "456" {
		t.Fatalf("got %q", p)
	}
	in.Release(2) // 不能回退
	if in.Base() != 4 {
		t.Fatal("Release 回退了")
	}
}

// 阻塞的 Read 必须能被 stop 叫醒：连接断开时发送协程要能立刻退出。
func TestInputReadStops(t *testing.T) {
	in := NewInput(1 << 20)
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() { _, _, err := in.Read(0, 1, stop); done <- err }()
	time.Sleep(30 * time.Millisecond)
	close(stop)
	select {
	case err := <-done:
		if !errors.Is(err, ErrStopped) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Read 没有被 stop 叫醒")
	}
}

// 大量积压下逐块读取不能是二次方（旧实现每取一块就 memmove 整个余量）。
func TestInputLargeBacklogIsLinear(t *testing.T) {
	const size = 8 << 20
	in := NewInput(size)
	go in.Feed(bytes.NewReader(make([]byte, size)))
	for in.End() < size {
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	var off uint64
	for off < size {
		p, _, err := in.Read(off, 4<<10, nil)
		if err != nil {
			t.Fatal(err)
		}
		off += uint64(len(p))
		in.Release(off)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("消费 8MiB 积压用了 %v", d)
	}
}
