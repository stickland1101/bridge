package tunnel

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// slowFakeConn 是一个假的底层连接：DATA 帧写入被人为拖慢（模拟 TCP 发送
// 缓冲打满、慢速写出的连接），控制帧立即写出；每次写都记录顺序供断言。
// 旧实现是各 goroutine 抢 writeMu 同步写整帧，这种场景下 PONG 与其他流
// 会被一帧接一帧的慢数据写无限期拖住；写队列实现必须让控制帧至多等一帧
// 在途写、其他流靠轮询得到公平份额。
type slowFakeConn struct {
	dataDelay time.Duration

	mu      sync.Mutex
	written []writtenFrame
	closed  chan struct{}
	once    sync.Once
}

type writtenFrame struct {
	t    byte
	id   uint32
	when time.Time
}

func newSlowFakeConn(dataDelay time.Duration) *slowFakeConn {
	return &slowFakeConn{dataDelay: dataDelay, closed: make(chan struct{})}
}

func (f *slowFakeConn) ReadMessage() (int, []byte, error) {
	<-f.closed
	return websocket.BinaryMessage, nil, websocket.ErrCloseSent
}

func (f *slowFakeConn) WriteMessage(_ int, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if data[0] == frameData && f.dataDelay > 0 {
		select {
		case <-time.After(f.dataDelay):
		case <-f.closed:
			return websocket.ErrCloseSent
		}
	}
	f.mu.Lock()
	f.written = append(f.written, writtenFrame{t: data[0], id: uint32(data[1])<<24 | uint32(data[2])<<16 | uint32(data[3])<<8 | uint32(data[4]), when: time.Now()})
	f.mu.Unlock()
	return nil
}

func (f *slowFakeConn) SetReadDeadline(time.Time) error  { return nil }
func (f *slowFakeConn) SetWriteDeadline(time.Time) error { return nil }
func (f *slowFakeConn) SetReadLimit(int64)               {}
func (f *slowFakeConn) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (f *slowFakeConn) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.written)
}

func (f *slowFakeConn) indexOf(match func(writtenFrame) bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, w := range f.written {
		if match(w) {
			return i
		}
	}
	return -1
}

// 单流洪泛（每帧慢写）时：PONG 必须插队到最前面附近，其他流的数据帧
// 必须轮询到，不能排在数百帧洪泛之后。
func TestWriteQueueControlPriorityAndFairness(t *testing.T) {
	fake := newSlowFakeConn(120 * time.Millisecond)
	m := newMux(fake, false, Options{
		V2:                       true,
		PingInterval:             time.Hour,
		PongTimeout:              time.Hour,
		ReadTimeout:              time.Hour,
		WriteTimeout:             10 * time.Second,
		WriteQueuePerStream:      32,
		DisableEarlyWindowUpdate: true,
	})
	t.Cleanup(m.Close)

	var floodDone atomic.Bool
	go func() {
		defer floodDone.Store(true)
		payload := make([]byte, 1024)
		for i := 0; i < 400; i++ {
			if err := m.send(frameData, 1, payload); err != nil {
				return
			}
		}
	}()

	// 等洪泛真正开始在途写（至少 3 帧已落盘，且队列已被灌满）。
	eventually(t, 3*time.Second, "洪泛开始出帧", func() bool { return fake.count() >= 3 })

	// 洪泛在途期间打入一帧 PONG（控制帧）与另一条流的一帧数据。
	beforePong := fake.count()
	if err := m.send(framePong, 0, make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	beforeOther := fake.count()
	if err := m.send(frameData, 2, []byte("other")); err != nil {
		t.Fatal(err)
	}

	eventually(t, 3*time.Second, "PONG 与其他流数据帧写出", func() bool {
		return fake.indexOf(func(w writtenFrame) bool { return w.t == framePong }) >= 0 &&
			fake.indexOf(func(w writtenFrame) bool { return w.t == frameData && w.id == 2 }) >= 0
	})

	pongAt := fake.indexOf(func(w writtenFrame) bool { return w.t == framePong })
	otherAt := fake.indexOf(func(w writtenFrame) bool { return w.t == frameData && w.id == 2 })

	// 控制帧至多等一帧在途慢写：PONG 的落盘位置应在打入时刻之后的前 2 帧内。
	if pongAt > beforePong+1 {
		t.Fatalf("PONG 被排在第 %d 帧（打入时已写 %d 帧）：控制帧没有优先", pongAt, beforePong)
	}
	// 其他流轮询：至多等\"在途一帧 + 本流一轮\"，不得排在洪泛队列尾部。
	if otherAt > beforeOther+3 {
		t.Fatalf("流 2 数据被排在第 %d 帧（打入时已写 %d 帧）：轮询公平性未生效", otherAt, beforeOther)
	}
	// 断言时洪泛必须仍未写完（否则队列根本没积压，测试无意义）。
	if floodDone.Load() {
		t.Fatal("洪泛已全部写完，写队列测试场景不成立")
	}
}

// 集成场景（真实 WS 连接）：流 A 被对端\"只接受不读\"地卡住、写入被流控与
// 写队列回压挡住期间，隧道不死、PONG/RTT 正常、另一条流的回显畅通。
// 这正是旧实现写锁同步写场景下的级联故障：A 的写占住 writeMu 堵住全隧道。
func TestStuckStreamDoesNotBlockTunnel(t *testing.T) {
	opener, acceptor := muxPair(t, Options{
		V2:           true,
		Window:       4 << 20,
		PingInterval: 30 * time.Millisecond,
		PongTimeout:  2 * time.Second,
		WriteTimeout: 5 * time.Second,
		ReadTimeout:  5 * time.Second,
	})

	// 第一条流（卡死流）对端只 Accept 不读；其余流回显。
	var accepted atomic.Int32
	go func() {
		for {
			s, err := acceptor.Accept()
			if err != nil {
				return
			}
			if accepted.Add(1) > 1 {
				go func() { _, _ = io.Copy(s, s) }()
			}
			// 第一流故意无人读：窗口耗尽后发送方被信用挡住。
		}
	}()

	stuck, err := opener.Open()
	if err != nil {
		t.Fatal(err)
	}
	stuckDone := make(chan error, 1)
	go func() {
		big := make([]byte, 8<<20)
		_, err := stuck.Write(big)
		stuckDone <- err
	}()

	// 给卡死流时间堵满窗口/写队列。
	time.Sleep(250 * time.Millisecond)
	select {
	case err := <-stuckDone:
		t.Fatalf("卡死流写入居然已返回（err=%v）：测试场景未成立（应被流控挡住）", err)
	default:
	}

	// 其余流回显必须通畅且快速。
	other, err := opener.Open()
	if err != nil {
		t.Fatalf("卡死期间新建流失败：%v", err)
	}
	defer other.Close()
	_ = other.SetDeadline(time.Now().Add(2 * time.Second))
	want := []byte("hello-other-stream")
	if _, err := other.Write(want); err != nil {
		t.Fatalf("卡死期间其他流写入失败：%v", err)
	}
	got := make([]byte, len(want))
	if _, err := io.ReadFull(other, got); err != nil {
		t.Fatalf("卡死期间其他流回显失败：%v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("其他流回显不一致：%q", got)
	}

	// 隧道没被拖死：PONG 仍在往返（RTT 有值），且没有报 pong 超时关闭。
	eventually(t, 2*time.Second, "PONG RTT 正常", func() bool { return opener.Stats().RTT > 0 })
	select {
	case <-opener.Done():
		t.Fatalf("隧道被卡死流拖死（Err=%v）", opener.Err())
	default:
	}

	// 关隧道能叫醒被挡住的写入 goroutine，不留泄漏。
	opener.Close()
	select {
	case <-stuckDone:
	case <-time.After(2 * time.Second):
		t.Fatal("隧道关闭后卡死写入未被叫醒")
	}
}

// 写队列满时发送方被回压但可由隧道关闭叫醒，且回压只作用于本流：
// 同一时刻另一流的控制帧（EOF）仍能入队并写出。
func TestWriteQueueBackpressureOnlyBlocksOwnStream(t *testing.T) {
	fake := newSlowFakeConn(80 * time.Millisecond)
	m := newMux(fake, false, Options{
		V2:                  true,
		PingInterval:        time.Hour,
		PongTimeout:         time.Hour,
		ReadTimeout:         time.Hour,
		WriteTimeout:        10 * time.Second,
		WriteQueuePerStream: 4,
	})
	t.Cleanup(m.Close)

	payload := make([]byte, 64)
	blocked := make(chan error, 1)
	go func() {
		for i := 0; i < 50; i++ {
			if err := m.send(frameData, 1, payload); err != nil {
				blocked <- err
				return
			}
		}
		blocked <- nil
	}()

	// 流 1 的队列被灌满后入队阻塞；同期间流 2 的帧应能写出（轮询公平）。
	if err := m.send(frameData, 2, payload); err != nil {
		t.Fatal(err)
	}
	eventually(t, 3*time.Second, "流 2 在流 1 回压期间写出", func() bool {
		return fake.indexOf(func(w writtenFrame) bool { return w.t == frameData && w.id == 2 }) >= 0
	})

	// 隧道关闭必须叫醒回压中的入队者（返回 ErrClosed）。
	m.Close()
	select {
	case err := <-blocked:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("回压入队被叫醒应返回 ErrClosed，得到 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("隧道关闭后回压入队未被叫醒")
	}
}
