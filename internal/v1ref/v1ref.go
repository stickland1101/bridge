// Package tunnel 在一条 WebSocket 连接上复用多条逻辑字节流。
//
// 用途：反向连接模式下，执行端主动外连到中继(relay)，之后中继需要
// 在同一个长连接上并发转发多个会话/exec 请求。每条逻辑流用一个 uint32
// id 标识，帧格式（每条 WS binary message 承载一帧）：
//
//	byte 0      : 类型
//	byte 1..4   : stream id (big endian)
//	byte 5..    : payload
//
// 类型：
//
//	frameData (0x01) 数据
//	frameEOF  (0x02) 本端不再发送该流的数据（半关闭）
//	frameRST  (0x03) 强制关闭该流
//	framePing (0x04) 保活
//
// Stream 实现 net.Conn，可直接喂给 http.Server / websocket 等现成的
// “面向连接”代码，从而复用 bridge 已有的全部 HTTP/WS 处理逻辑。
// 本文件是 v1 隧道实现的冻结副本（取自 main 分支 internal/tunnel/tunnel.go），
// 只用于互通回测：验证新 Mux 与仍在线上运行的旧二进制能双向互通。
// 不要在产品代码里引用，也不要修它的 bug —— 它的价值就是"和线上旧版一模一样"。
package v1ref

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	frameOpen byte = 0x00
	frameData byte = 0x01
	frameEOF  byte = 0x02
	frameRST  byte = 0x03
	framePing byte = 0x04
)

var (
	ErrClosed = errors.New("tunnel: closed")
)

// Mux 是一条 WebSocket 上的多路复用器。
// gorilla/websocket 要求：同一连接同一时刻只有一个 reader 和一个 writer。
// 因此读在 readLoop 单 goroutine，写由 writeMu 串行化。
type Mux struct {
	conn     *websocket.Conn
	isServer bool // server 端 accept 流；client 端 Open 流

	writeMu sync.Mutex
	mu      sync.Mutex
	streams map[uint32]*Stream
	nextID  uint32
	acceptQ chan *Stream
	done    chan struct{}
	once    sync.Once
}

// New 包装一条已建立的 WS 连接。isServer=true 表示被动 accept，false 表示主动 Open。
func New(conn *websocket.Conn, isServer bool) *Mux {
	m := &Mux{
		conn:     conn,
		isServer: isServer,
		streams:  make(map[uint32]*Stream),
		nextID:   1,
		acceptQ:  make(chan *Stream, 64),
		done:     make(chan struct{}),
	}
	go m.readLoop()
	go m.pingLoop()
	return m
}

func (m *Mux) send(t byte, id uint32, payload []byte) error {
	buf := make([]byte, 5+len(payload))
	buf[0] = t
	binary.BigEndian.PutUint32(buf[1:5], id)
	copy(buf[5:], payload)
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	return m.conn.WriteMessage(websocket.BinaryMessage, buf)
}

func (m *Mux) readLoop() {
	defer m.Close()
	for {
		mt, data, err := m.conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.BinaryMessage || len(data) < 5 {
			continue
		}
		t := data[0]
		id := binary.BigEndian.Uint32(data[1:5])
		payload := data[5:]

		m.mu.Lock()
		s := m.streams[id]
		m.mu.Unlock()

		switch t {
		case frameOpen:
			// 对端新建了一条流（server 端才会收到）。payload 携带可选的初始数据。
			m.handleNew(id)
			if ns, ok := m.streams[id]; ok && len(payload) > 0 {
				ns.push(payload)
			}
		case frameData:
			if s != nil {
				s.push(payload)
			} else if m.isServer {
				// 首个数据帧早于 open 帧到达（理论上 open 先发，这里兜底）。
				m.handleNew(id)
				if ns, ok := m.streams[id]; ok {
					ns.push(payload)
				}
			}
		case frameEOF:
			if s != nil {
				s.markEOF()
			}
		case frameRST:
			if s != nil {
				s.markClosed()
				m.drop(id)
			}
		case framePing:
			_ = m.send(framePing, 0, nil)
		}
	}
}

func (m *Mux) pingLoop() {
	t := time.NewTicker(PingInterval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			_ = m.send(framePing, 0, nil)
		case <-m.done:
			return
		}
	}
}

func (m *Mux) alloc() uint32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.nextID
	m.nextID += 2 // client 用奇数, server 用偶数, 避免对端撞号
	if m.isServer {
		id += 1
	}
	return id
}

func (m *Mux) drop(id uint32) {
	m.mu.Lock()
	delete(m.streams, id)
	m.mu.Unlock()
}

// Open 主动创建一条新流（仅 client 端使用）。
func (m *Mux) Open() (*Stream, error) {
	select {
	case <-m.done:
		return nil, ErrClosed
	default:
	}
	s := newStream(m, m.alloc())
	m.mu.Lock()
	m.streams[s.id] = s
	m.mu.Unlock()
	if err := m.send(frameOpen, s.id, nil); err != nil {
		m.drop(s.id)
		return nil, err
	}
	return s, nil
}

// Accept 接受对端创建的一条新流（仅 server 端使用）。
func (m *Mux) Accept() (*Stream, error) {
	select {
	case s := <-m.acceptQ:
		return s, nil
	case <-m.done:
		return nil, ErrClosed
	}
}

// register 由 readLoop 之外创建被动流时调用（见 handleNew）。
func (m *Mux) handleNew(id uint32) {
	s := newStream(m, id)
	m.mu.Lock()
	m.streams[id] = s
	m.mu.Unlock()
	select {
	case m.acceptQ <- s:
	default: // 队列满则丢弃, 对端写会收到 RST
		m.drop(id)
	}
}

// Close 关闭整条隧道。
func (m *Mux) Close() {
	m.once.Do(func() {
		close(m.done)
		m.writeMu.Lock()
		_ = m.conn.WriteControl(websocket.CloseMessage, nil, time.Now().Add(time.Second))
		_ = m.conn.Close()
		m.writeMu.Unlock()
		m.mu.Lock()
		for _, s := range m.streams {
			s.markClosed()
		}
		m.streams = make(map[uint32]*Stream)
		m.mu.Unlock()
	})
}

// Done 在隧道关闭时关闭。
func (m *Mux) Done() <-chan struct{} { return m.done }

// Stream 是一条逻辑字节流，实现 net.Conn。
//
// Read 必须响应 SetReadDeadline：net/http 在 handler 返回前会启动一个
// 后台读（connReader.backgroundRead）预读下一个请求字节，hijack 时通过
// abortPendingRead 设置读 deadline 并等待其返回。如果 SetReadDeadline 是
// no-op，那个后台读会永远阻塞 → gorilla 的 Upgrade 卡死 → WS 会话超时。
type Stream struct {
	mux *Mux
	id  uint32

	mu     sync.Mutex
	buf    []byte
	eof    bool
	closed bool
	notify chan struct{} // 数据到达 / eof / 关闭时唤醒 Read（容量 1）
	readDL time.Time     // 读截止时间，零值表示无限制

	once sync.Once
}

func newStream(m *Mux, id uint32) *Stream {
	return &Stream{mux: m, id: id, notify: make(chan struct{}, 1)}
}

func (s *Stream) signal() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *Stream) push(p []byte) {
	if len(p) == 0 {
		return
	}
	s.mu.Lock()
	s.buf = append(s.buf, p...)
	s.mu.Unlock()
	s.signal()
}

func (s *Stream) markEOF() {
	s.mu.Lock()
	s.eof = true
	s.mu.Unlock()
	s.signal()
}

func (s *Stream) markClosed() {
	s.mu.Lock()
	s.closed = true
	s.eof = true
	s.mu.Unlock()
	s.signal()
}

func (s *Stream) Read(p []byte) (int, error) {
	for {
		s.mu.Lock()
		if len(s.buf) > 0 {
			n := copy(p, s.buf)
			s.buf = s.buf[n:]
			s.mu.Unlock()
			return n, nil
		}
		eof := s.eof
		dl := s.readDL
		s.mu.Unlock()
		if eof {
			return 0, io.EOF
		}

		var timer *time.Timer
		var tc <-chan time.Time
		if !dl.IsZero() {
			d := time.Until(dl)
			if d <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			timer = time.NewTimer(d)
			tc = timer.C
		}

		select {
		case <-s.notify:
			if timer != nil {
				timer.Stop()
			}
			continue
		case <-s.mux.done:
			if timer != nil {
				timer.Stop()
			}
			return 0, ErrClosed
		case <-tc:
			return 0, os.ErrDeadlineExceeded
		}
	}
}

func (s *Stream) Write(p []byte) (int, error) {
	select {
	case <-s.mux.done:
		return 0, ErrClosed
	default:
	}
	if err := s.mux.send(frameData, s.id, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// CloseEOF 半关闭：通知对端本端数据发送完毕。
func (s *Stream) CloseEOF() {
	s.once.Do(func() { _ = s.mux.send(frameEOF, s.id, nil) })
}

// Close 作为 net.Conn 的关闭：半关闭即可，隧道本身由 Mux 统一管理。
func (s *Stream) Close() error { s.CloseEOF(); s.markClosed(); return nil }

// RST 强制复位该流。
func (s *Stream) RST() { s.markClosed(); _ = s.mux.send(frameRST, s.id, nil) }

func (s *Stream) LocalAddr() net.Addr  { return tunnelAddr("tunnel") }
func (s *Stream) RemoteAddr() net.Addr { return tunnelAddr("tunnel") }

func (s *Stream) SetDeadline(t time.Time) error {
	_ = s.SetReadDeadline(t)
	_ = s.SetWriteDeadline(t)
	return nil
}
func (s *Stream) SetReadDeadline(t time.Time) error {
	s.mu.Lock()
	s.readDL = t
	s.mu.Unlock()
	s.signal() // 唤醒正在阻塞的 Read 以重新评估 deadline
	return nil
}
func (s *Stream) SetWriteDeadline(time.Time) error { return nil }

type tunnelAddr string

func (a tunnelAddr) Network() string { return "tunnel" }
func (a tunnelAddr) String() string  { return string(a) }

// PingInterval 在线上实现里是常量 20s；这里做成变量只为让互通测试跑得快。
var PingInterval = 20 * time.Second
