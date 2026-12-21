// Package tunnel 在一条 WebSocket 连接上复用多条逻辑字节流。
//
// 反向挂载模式下，执行端主动外连到 relay，之后 relay 要在这一条长连接上
// 并发转发所有会话 / exec / fs 请求。每条逻辑流用 uint32 id 标识，
// 每条 WS binary message 承载一帧：
//
//	byte 0      : 类型
//	byte 1..4   : stream id (big endian)
//	byte 5..    : payload
//
// 帧类型：
//
//	OPEN   (0x00) 新建流
//	DATA   (0x01) 数据
//	EOF    (0x02) 半关闭：本端不再发送
//	RST    (0x03) 复位：流整体作废（异常/强制中止）
//	PING   (0x04) 保活探测（v2 负载为 8 字节纳秒时间戳）
//	PONG   (0x05) 保活应答（仅 v2）
//	WINDOW (0x06) 流控授信：负载 4 字节大端，表示接收方又消费了多少字节（仅 v2）
//	FIN    (0x07) 正常整关闭：数据已发完且流正常结束（非故障）
//
// 协议版本：
//
//	v1 是历史实现，线上旧二进制仍在说它。它的 ping 应答也是 ping，两端都
//	这么做就会无限回弹；也没有流控。
//	v2 在注册握手时由双方协商（见 cmd/bridge 的 register），多出 PONG 与
//	WINDOW 两种帧。Mux 以 v1 模式运行时不发这两种帧，也**不应答对端的
//	ping**——只要有一端不回弹，风暴就不成立，因此新旧二进制可以任意
//	顺序滚动升级。
//
// 稳定性约束（这一层没有就没有上层的稳定）：
//
//   - 读有 deadline：ReadTimeout 内收不到任何帧就判定对端失联并关闭整条隧道，
//     半开连接不会永远挂着；v2 另有 PONG 超时（默认 3× 心跳间隔，容忍偶发迟到），
//     盯住"还在读、但不再应答"的假活连接。
//   - 写有 deadline：WriteTimeout 内写不出去同样关闭隧道，一条卡死的 TCP
//     不会把所有流一起憋住。
//   - 写走队列：单写 goroutine 按优先级取帧——PING/PONG 永远优先于数据帧，
//     数据帧按流轮询（round-robin），一条流的洪泛既不会饿死控制帧，也不会
//     饿死其他流；发送方只入队（本流队列满时回压在本流内），不再持有写锁
//     等 TCP，读循环回 PONG 也不再被写卡住。
//   - 流有生命周期：Close/RST 之后立刻从表里移除，长连接不会越跑越胖。
//   - 接收缓冲有上限（v2）：发送方超过授信即被复位，慢消费者拖不垮内存。
//
// Stream 实现 net.Conn，可直接喂给 http.Server / websocket，上层代码
// 不需要知道自己跑在隧道里。
package tunnel

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	frameOpen   byte = 0x00
	frameData   byte = 0x01
	frameEOF    byte = 0x02
	frameRST    byte = 0x03
	framePing   byte = 0x04
	framePong   byte = 0x05
	frameWindow byte = 0x06
	// frameFIN 是正常整关闭（区别于 frameRST 的异常/强制复位）。新端收到后
	// 以 TermRemoteClose 收尾，不记作 STREAM-DROP；Close 同时补发一帧 RST
	// 兼容不认识 FIN 的旧端（旧端忽略 FIN，仍按 RST 清理流表）。
	frameFIN byte = 0x07
)

const (
	headerLen = 5
	// MaxPayload 是单帧数据负载上限。大块写会被切片，避免一条流长时间
	// 独占写锁，把别的流（尤其是交互会话）饿住。
	MaxPayload = 32 << 10
	// maxMessage 是可接受的单条 WS 消息上限。v1 对端不切片，可能发来
	// 很大的单帧，所以比 MaxPayload 宽松得多，只用来挡住畸形/恶意长度。
	maxMessage = 16 << 20
)

// 默认参数。心跳 15s 远低于 nginx/LB 常见的 60s 空闲切断；
// v2 的 pong 超时默认是心跳间隔的 3 倍（45s）：容忍连续 2 次 PONG 因
// GC 停顿 / 共享机 CPU 节流 / 瞬时网络抖动迟到。曾默认等于心跳间隔
// （只有一个间隔的容忍），在 Colab/Kaggle 这类被节流的共享 vCPU 上单次
// 迟到就杀整条隧道，把隧道上每条流都打成 STREAM-DROP 后立刻重连，
// 池还活着却持续抖动（RELAY-STREAMDROP-1808）。真半开由 ReadTimeout
// （45s 无任何帧）与 pong 超时（45s 无 PONG）双双兜底，检测延迟不变。
const (
	DefaultWindow        = 256 << 10
	DefaultPingInterval  = 15 * time.Second
	DefaultPongTimeout   = 3 * DefaultPingInterval
	DefaultReadTimeout   = 45 * time.Second
	DefaultWriteTimeout  = 15 * time.Second
	DefaultAcceptBacklog = 256
	// DefaultWriteQueuePerStream 是每条流在写队列中最多积压的帧数（每帧至多
	// MaxPayload 字节）。超限时该流的 Write 阻塞在回压上，只影响自己这一条流。
	DefaultWriteQueuePerStream = 128
)

var (
	// ErrClosed 表示整条隧道已关闭。
	ErrClosed = errors.New("tunnel: closed")
	// ErrStreamClosed 表示这条流已被本端关闭或被对端复位。
	ErrStreamClosed = errors.New("tunnel: stream closed")
	// ErrPongTimeout 表示 v2 隧道在 PongTimeout 内没有收到任何 PONG，
	// 按半开连接处理并关闭整条隧道。v1 不期待 PONG，不会触发。
	ErrPongTimeout = errors.New("tunnel: pong timeout")
)

// Options 调整 Mux 行为；零值字段取默认。
type Options struct {
	// V2 表示握手时双方都声明支持 v2（PONG + 流控）。只有一端支持时必须为 false。
	V2 bool
	// Window 是每条流的接收窗口（字节），仅 v2 生效。
	Window int
	// PingInterval 是心跳间隔；零值取 DefaultPingInterval。
	PingInterval time.Duration
	// PongTimeout 是 v2 等待 PONG 的最长时间；零值取 3×PingInterval
	// （见 DefaultPongTimeout 的注释）。只在 v2 生效，v1 不期待 PONG。
	PongTimeout time.Duration
	// DisableEarlyWindowUpdate 关闭"读到半窗就回 WINDOW 授信"的优化，
	// 改为消费完当前缓冲才授信。零值 false 保持现有早期授信行为。仅 v2 生效。
	DisableEarlyWindowUpdate bool
	// ReadTimeout 是底层连接读超时。
	ReadTimeout time.Duration
	// WriteTimeout 是底层连接写超时。
	WriteTimeout time.Duration
	// AcceptBacklog 是待 Accept 的流队列长度。
	AcceptBacklog int
	// WriteQueuePerStream 是每条流写队列的帧数上限；零值取
	// DefaultWriteQueuePerStream。仅限制回压点，不改变线协议。
	WriteQueuePerStream int
}

func (o Options) withDefaults() Options {
	if o.Window <= 0 {
		o.Window = DefaultWindow
	}
	if o.PingInterval <= 0 {
		o.PingInterval = DefaultPingInterval
	}
	if o.PongTimeout <= 0 {
		o.PongTimeout = 3 * o.PingInterval
	}
	if o.ReadTimeout <= 0 {
		o.ReadTimeout = DefaultReadTimeout
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = DefaultWriteTimeout
	}
	if o.AcceptBacklog <= 0 {
		o.AcceptBacklog = DefaultAcceptBacklog
	}
	if o.WriteQueuePerStream <= 0 {
		o.WriteQueuePerStream = DefaultWriteQueuePerStream
	}
	return o
}

// Stats 是隧道的累计计数，供 relay 的 /v1/agents 与回测使用。
type Stats struct {
	Streams   int           // 当前存活的流
	Opened    uint64        // 累计建流数
	FramesIn  uint64        // 累计收到的帧
	FramesOut uint64        // 累计发出的帧
	BytesIn   uint64        // 累计收到的数据负载字节
	BytesOut  uint64        // 累计发出的数据负载字节
	RTT       time.Duration // 最近一次 ping 往返（仅 v2，未测到为 0）
	V2        bool
}

// wsConn 是 Mux 对底层连接的全部需求。*websocket.Conn 天然满足；
// 测试用假连接注入"写缓慢"场景即可（见 writequeue_test.go）。
type wsConn interface {
	ReadMessage() (messageType int, p []byte, err error)
	WriteMessage(messageType int, data []byte) error
	SetReadDeadline(t time.Time) error
	SetWriteDeadline(t time.Time) error
	SetReadLimit(limit int64)
	Close() error
}

// outFrame 是写队列中的一帧，已拼好整条 WS 消息。
type outFrame struct {
	t       byte
	id      uint32
	buf     []byte
	payload int     // DATA 负载字节数（bytesOut 统计用）
	bp      *[]byte // framePool 句柄，写完后归还
}

// Mux 是一条 WebSocket 上的多路复用器。
//
// gorilla/websocket 要求同一连接同一时刻只有一个 reader 和一个 writer：
// 读在 readLoop 单 goroutine，写在 writeLoop 单 goroutine（从写队列取帧）。
// 此前所有 goroutine 直接抢 writeMu 同步写整帧：任一流的写卡在 TCP 上
// （最长 WriteTimeout）就把全部流与 PING/PONG 一起堵住，PONG 被拖过
// PongTimeout 后整条隧道被误判失联。现在发送方只入队：PING/PONG 走高优先
// 队列，数据帧按流轮询，控制帧至多等一帧在途写。
type Mux struct {
	conn     wsConn
	isServer bool // true: 被动 Accept 流（执行端）；false: 主动 Open 流（relay）
	opt      Options

	// 写队列：wmu 保护以下全部字段；wakeCh 每次状态变化时被关闭重建（广播唤醒）。
	wmu     sync.Mutex
	wakeCh  chan struct{}
	hiQ     []outFrame            // PING/PONG 高优先队列（无流归属，永远先取）
	dataQ   map[uint32][]outFrame // 每流待发帧（OPEN/DATA/EOF/RST/WINDOW 保持同流顺序）
	ready   []uint32              // 有待发帧的流，轮询顺序
	inReady map[uint32]bool       // 流是否已在 ready 中（去重）

	mu      sync.Mutex
	streams map[uint32]*Stream
	nextID  uint32
	err     error

	acceptQ chan *Stream
	done    chan struct{}
	once    sync.Once

	opened    atomic.Uint64
	framesIn  atomic.Uint64
	framesOut atomic.Uint64
	bytesIn   atomic.Uint64
	bytesOut  atomic.Uint64
	rttNanos  atomic.Int64
	// closedStreams 是隧道关闭瞬间流表里的流数。closeWith 会把流表换成空表，
	// 不快照的话事后永远只能看到 0，relay 的 DISCONNECT 日志也就数不出
	// “这次断开同时杀了几个会话”。
	closedStreams atomic.Int64
	// pong 超时：以"第一次发出 PING"为基线，收到 PONG 就推进。
	// pingStarted 避免 watchLoop 在首个 PING 还没发出前误判。
	lastPongNanos atomic.Int64
	pingStarted   atomic.Bool
}

// New 以 v1 兼容模式包装一条已建立的 WS 连接。
// isServer=true 表示被动 Accept，false 表示主动 Open。
func New(conn *websocket.Conn, isServer bool) *Mux {
	return NewWithOptions(conn, isServer, Options{})
}

// NewWithOptions 包装一条已建立的 WS 连接。
func NewWithOptions(conn *websocket.Conn, isServer bool, opt Options) *Mux {
	return newMux(conn, isServer, opt)
}

func newMux(conn wsConn, isServer bool, opt Options) *Mux {
	opt = opt.withDefaults()
	m := &Mux{
		conn:     conn,
		isServer: isServer,
		opt:      opt,
		streams:  make(map[uint32]*Stream),
		nextID:   1,
		acceptQ:  make(chan *Stream, opt.AcceptBacklog),
		done:     make(chan struct{}),
		wakeCh:   make(chan struct{}),
		dataQ:    make(map[uint32][]outFrame),
		inReady:  make(map[uint32]bool),
	}
	conn.SetReadLimit(maxMessage)
	go m.readLoop()
	go m.writeLoop()
	go m.pingLoop()
	if opt.V2 {
		go m.pongWatchLoop()
	}
	return m
}

var framePool = sync.Pool{New: func() any {
	b := make([]byte, 0, headerLen+MaxPayload)
	return &b
}}

// wakeLocked 广播唤醒所有在写队列上等待的 goroutine。调用方须持有 wmu。
func (m *Mux) wakeLocked() {
	close(m.wakeCh)
	m.wakeCh = make(chan struct{})
}

// send 把一帧入队后立即返回；真正的写由 writeLoop 串行完成。
//
//   - PING/PONG 进高优先队列：下一帧被取走的就是它（至多等一帧在途写），
//     不再与各流的数据帧抢写锁，pong 超时不再被单流写卡死级联放大。
//   - 其余帧（OPEN/DATA/EOF/RST/WINDOW）进该流的队列并保持同流顺序：
//     EOF/RST 不会越过排在它前面的 DATA 先到对端，既有"先送达再关"语义不变。
//   - 本流队列满（WriteQueuePerStream 帧）时只阻塞调用方这一条 goroutine，
//     回压不外溢到其他流与控制帧；隧道关闭时立即以 ErrClosed 返回。
//
// 返回 nil 只代表已入队；底层写失败沿用既有语义由 writeLoop 关闭整条隧道，
// 调用方随后在下一次读写中感知到 ErrClosed。
func (m *Mux) send(t byte, id uint32, payload []byte) error {
	bp := framePool.Get().(*[]byte)
	buf := append((*bp)[:0], t, 0, 0, 0, 0)
	binary.BigEndian.PutUint32(buf[1:headerLen], id)
	buf = append(buf, payload...)
	f := outFrame{t: t, id: id, buf: buf, payload: len(payload), bp: bp}
	if t != framePing && t != framePong && cap(buf) > headerLen+MaxPayload {
		f.bp = nil // 超限帧不回池，writeLoop 不归还
	}

	m.wmu.Lock()
	if t == framePing || t == framePong {
		m.hiQ = append(m.hiQ, f)
		m.wakeLocked()
		m.wmu.Unlock()
		return nil
	}
	for len(m.dataQ[id]) >= m.opt.WriteQueuePerStream {
		ch := m.wakeCh
		m.wmu.Unlock()
		select {
		case <-ch:
		case <-m.done:
			if f.bp != nil {
				*f.bp = f.buf
				framePool.Put(f.bp)
			}
			return ErrClosed
		}
		m.wmu.Lock()
	}
	select {
	case <-m.done:
		m.wmu.Unlock()
		if f.bp != nil {
			*f.bp = f.buf
			framePool.Put(f.bp)
		}
		return ErrClosed
	default:
	}
	if !m.inReady[id] {
		m.ready = append(m.ready, id)
		m.inReady[id] = true
	}
	m.dataQ[id] = append(m.dataQ[id], f)
	m.wakeLocked()
	m.wmu.Unlock()
	return nil
}

// writeLoop 是唯一的写 goroutine：高优先队列优先，其次按流轮询取帧。
// 任何写失败（含 WriteTimeout 超时）都意味着这条隧道不再可信，直接关闭
// ——半帧已落上 wire，继续发只会让对端收到损坏的帧序列。
func (m *Mux) writeLoop() {
	for {
		f, ok := m.popFrame()
		if !ok {
			return
		}
		_ = m.conn.SetWriteDeadline(time.Now().Add(m.opt.WriteTimeout))
		err := m.conn.WriteMessage(websocket.BinaryMessage, f.buf)
		if f.bp != nil {
			*f.bp = f.buf
			framePool.Put(f.bp)
		}
		if err != nil {
			m.closeWith(err)
			return
		}
		m.framesOut.Add(1)
		if f.t == frameData {
			m.bytesOut.Add(uint64(f.payload))
		}
	}
}

// popFrame 取下一帧：先高优先队列，再按 ready 的轮询顺序取各流头帧
// （取后把该流重新放回队尾，保证任何流都饿不着别的流）。无帧可取时
// 阻塞到有帧入队或隧道关闭。
func (m *Mux) popFrame() (outFrame, bool) {
	m.wmu.Lock()
	for {
		if len(m.hiQ) > 0 {
			f := m.hiQ[0]
			m.hiQ[0] = outFrame{}
			m.hiQ = m.hiQ[1:]
			m.wmu.Unlock()
			return f, true
		}
		if len(m.ready) > 0 {
			id := m.ready[0]
			m.ready[0] = 0
			m.ready = m.ready[1:]
			m.inReady[id] = false
			q := m.dataQ[id]
			f := q[0]
			q[0] = outFrame{}
			q = q[1:]
			if len(q) > 0 {
				m.dataQ[id] = q
				m.ready = append(m.ready, id)
				m.inReady[id] = true
			} else {
				delete(m.dataQ, id)
			}
			m.wakeLocked() // 本流腾出一格，唤醒可能在回压等待的发送方
			m.wmu.Unlock()
			return f, true
		}
		select {
		case <-m.done:
			m.wmu.Unlock()
			return outFrame{}, false
		default:
		}
		ch := m.wakeCh
		m.wmu.Unlock()
		select {
		case <-ch:
		case <-m.done:
			return outFrame{}, false
		}
		m.wmu.Lock()
	}
}

func (m *Mux) readLoop() {
	for {
		_ = m.conn.SetReadDeadline(time.Now().Add(m.opt.ReadTimeout))
		mt, data, err := m.conn.ReadMessage()
		if err != nil {
			m.closeWith(err)
			return
		}
		if mt != websocket.BinaryMessage || len(data) < headerLen {
			continue
		}
		m.framesIn.Add(1)
		t := data[0]
		id := binary.BigEndian.Uint32(data[1:headerLen])
		payload := data[headerLen:]

		switch t {
		case frameOpen:
			if s := m.accept(id); s != nil && len(payload) > 0 {
				s.push(payload)
			}
		case frameData:
			m.bytesIn.Add(uint64(len(payload)))
			if s := m.lookup(id); s != nil {
				s.push(payload)
			}
			// 未知 id 的数据帧一律丢弃：那是已关闭流的在途残留。
			// （v1 在这里会凭空新建一条流喂给 http.Server，属于缺陷，不沿用。）
		case frameEOF:
			if s := m.lookup(id); s != nil {
				s.remoteEOF()
			}
		case frameFIN:
			if s := m.lookup(id); s != nil {
				m.drop(id)
				s.resetWith(TermRemoteClose)
			}
		case frameRST:
			if s := m.lookup(id); s != nil {
				m.drop(id)
				s.resetWith(TermRemoteRST)
			}
		case frameWindow:
			if len(payload) >= 4 {
				if s := m.lookup(id); s != nil {
					s.grant(int(binary.BigEndian.Uint32(payload[:4])))
				}
			}
		case framePing:
			// v1 的应答也是 ping，两端都这么做就是无限回弹。
			// v2 用 PONG 应答；v1 模式下干脆不应答（读 deadline 靠对端
			// 自己的周期 ping 续命就够了）。
			if m.opt.V2 {
				_ = m.send(framePong, 0, payload)
			}
		case framePong:
			m.lastPongNanos.Store(time.Now().UnixNano())
			if len(payload) >= 8 {
				sent := int64(binary.BigEndian.Uint64(payload[:8]))
				if d := time.Now().UnixNano() - sent; d > 0 {
					m.rttNanos.Store(d)
				}
			}
		}
	}
}

func (m *Mux) pingLoop() {
	t := time.NewTicker(m.opt.PingInterval)
	defer t.Stop()
	var ts [8]byte
	for {
		select {
		case <-t.C:
			if m.opt.V2 && !m.pingStarted.Swap(true) {
				// 首个 PING 的发出时刻就是 pong 超时的起算点。
				m.lastPongNanos.Store(time.Now().UnixNano())
			}
			if m.opt.V2 {
				binary.BigEndian.PutUint64(ts[:], uint64(time.Now().UnixNano()))
				_ = m.send(framePing, 0, ts[:])
			} else {
				_ = m.send(framePing, 0, nil)
			}
		case <-m.done:
			return
		}
	}
}

// pongWatchLoop 在 v2 下盯住 PONG：连续 PongTimeout 没有应答就关隧道。
// 读超时负责收不到"任何帧"的半开连接；这条负责"对面还在读、但不再回 PONG"
// 的假活连接（读 deadline 会被对端的业务帧续命，单靠它发现不了）。
func (m *Mux) pongWatchLoop() {
	every := m.opt.PongTimeout / 2
	if every <= 0 {
		every = time.Millisecond
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if !m.pingStarted.Load() {
				continue
			}
			last := m.lastPongNanos.Load()
			if last == 0 {
				continue
			}
			if d := time.Since(time.Unix(0, last)); d > m.opt.PongTimeout {
				m.closeWith(fmt.Errorf("%w: no pong for %s (ping every %s)", ErrPongTimeout, d.Round(time.Millisecond), m.opt.PingInterval))
				return
			}
		case <-m.done:
			return
		}
	}
}

func (m *Mux) lookup(id uint32) *Stream {
	m.mu.Lock()
	s := m.streams[id]
	m.mu.Unlock()
	return s
}

func (m *Mux) drop(id uint32) {
	m.mu.Lock()
	delete(m.streams, id)
	m.mu.Unlock()
}

// accept 处理对端的 OPEN。积压满时回 RST，让对端立刻知道而不是干等。
func (m *Mux) accept(id uint32) *Stream {
	m.mu.Lock()
	if m.err != nil || m.streams[id] != nil {
		m.mu.Unlock()
		return nil
	}
	s := newStream(m, id)
	m.streams[id] = s
	m.mu.Unlock()
	select {
	case m.acceptQ <- s:
		m.opened.Add(1)
		return s
	default:
		m.drop(id)
		s.resetWith(TermAcceptBacklog)
		_ = m.send(frameRST, id, nil)
		return nil
	}
}

// Open 主动创建一条新流。
func (m *Mux) Open() (*Stream, error) {
	m.mu.Lock()
	if m.err != nil {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	id := m.nextID
	m.nextID += 2 // 主动方用奇数、被动方用偶数，避免对端撞号
	if m.isServer {
		id++
	}
	s := newStream(m, id)
	m.streams[id] = s
	m.mu.Unlock()

	if err := m.send(frameOpen, id, nil); err != nil {
		m.drop(id)
		return nil, err
	}
	m.opened.Add(1)
	return s, nil
}

// Accept 接受对端创建的一条新流。
func (m *Mux) Accept() (*Stream, error) {
	select {
	case s := <-m.acceptQ:
		return s, nil
	case <-m.done:
		return nil, ErrClosed
	}
}

// Close 关闭整条隧道及其上的所有流。
func (m *Mux) Close() { m.closeWith(ErrClosed) }

func (m *Mux) closeWith(err error) {
	m.once.Do(func() {
		m.mu.Lock()
		m.err = err
		streams := m.streams
		m.streams = make(map[uint32]*Stream)
		m.closedStreams.Store(int64(len(streams)))
		m.mu.Unlock()
		close(m.done)
		// 先关底层连接：若 writeLoop 正卡在 TCP 写上，关连接能让它立刻返回；
		// 入队等待者同时由 done 唤醒。
		_ = m.conn.Close()
		for _, s := range streams {
			s.resetWith(TermTunnelClosed)
		}
	})
}

// Done 在隧道关闭时关闭。
func (m *Mux) Done() <-chan struct{} { return m.done }

// Err 返回隧道关闭的原因；未关闭时为 nil。
func (m *Mux) Err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}

// V2 报告本隧道是否以 v2 模式运行。
func (m *Mux) V2() bool { return m.opt.V2 }

// Stats 返回累计计数快照。
//
// Streams 是当前存活的流；隧道已关闭时返回关闭瞬间快照到的流数，
// 这样调用方在 mux.Done() 之后仍能知道“断开时挂了多少条流”。
func (m *Mux) Stats() Stats {
	m.mu.Lock()
	n := len(m.streams)
	m.mu.Unlock()
	if n == 0 {
		if cs := m.closedStreams.Load(); cs > 0 {
			n = int(cs)
		}
	}
	return Stats{
		Streams:   n,
		Opened:    m.opened.Load(),
		FramesIn:  m.framesIn.Load(),
		FramesOut: m.framesOut.Load(),
		BytesIn:   m.bytesIn.Load(),
		BytesOut:  m.bytesOut.Load(),
		RTT:       time.Duration(m.rttNanos.Load()),
		V2:        m.opt.V2,
	}
}

// Stream 是一条逻辑字节流，实现 net.Conn。
//
// Read 必须响应 SetReadDeadline：net/http 在 handler 返回前会起一个后台读
// 预读下一个请求，hijack 时通过设置读 deadline 把它叫醒。deadline 若是
// no-op，那个后台读永远阻塞，WebSocket Upgrade 就会卡死。
// TermReason 是一条流终止的原因（first-wins，Done 关闭后不再变）。
// 过去 reset() 对所有路径一视同仁：对端正常 RST（执行端 HTTP handler
// 结束后关 conn 的常态）、本端窗口溢出 abort、整条隧道关闭全都只剩
// closed=true，上层（relay）只能靠 mux.Err() 猜，err=nil 的真缺陷
// （如窗口溢出）被当正常关闭抑制进日志窗口，根因不可见。
type TermReason string

const (
	// TermNone 表示流尚未终止（至多对端半关闭 EOF）。
	TermNone TermReason = ""
	// TermRemoteRST 表示对端发来 RST（异常/强制复位，或旧端对正常 Close
	// 仍只发 RST）。数据通常已在 RST 前发完（缓冲先读完）；新端正常关闭
	// 改走 TermRemoteClose，不再把每次正常请求结束都算成 drop。
	TermRemoteRST TermReason = "remote-rst"
	// TermRemoteClose 表示对端发来 FIN：正常整关闭。数据已发完，不是故障。
	TermRemoteClose TermReason = "remote-close"
	// TermTunnelClosed 表示整条隧道被关闭（对端断开/读超时/pong 超时/
	// 本端 Close），流随隧道一起作废，具体错误看 Mux.Err()。
	TermTunnelClosed TermReason = "tunnel-closed"
	// TermLocalAbort 表示本端主动强制 abort（RST/溢出/积压拒绝）。
	TermLocalAbort TermReason = "local-abort"
	// TermLocalClose 表示本端正常 Close（发 FIN，不再制造远端 drop）。
	TermLocalClose TermReason = "local-close"
	// TermLocalOverflow 表示 v2 下接收缓冲超过窗口+一帧：对端无视流控
	// 或本端消费者太慢把缓冲喂爆，本端复位保内存。这是真异常信号。
	TermLocalOverflow TermReason = "local-overflow"
	// TermAcceptBacklog 表示被动侧 Accept 队列已满，新流被拒。
	TermAcceptBacklog TermReason = "accept-backlog"
)

type Stream struct {
	mux *Mux
	id  uint32

	mu      sync.Mutex
	buf     []byte // 已收未读的数据：有效区间是 buf[off:]
	off     int
	eof     bool // 对端已半关闭
	closed  bool // 本端 Close 或对端 RST：读写都不再可用
	term    TermReason
	eofSent bool
	readDL  time.Time
	writeDL time.Time
	credit  int // v2：还能向对端发多少字节
	unacked int // v2：已被 Read 消费、尚未授信回对端的字节

	readCh  chan struct{} // 数据/eof/关闭/deadline 变化时唤醒 Read（容量 1）
	writeCh chan struct{} // 授信/关闭/deadline 变化时唤醒 Write（容量 1）
	doneCh  chan struct{} // 流作废时关闭
	once    sync.Once
}

func newStream(m *Mux, id uint32) *Stream {
	return &Stream{
		mux:     m,
		id:      id,
		credit:  m.opt.Window,
		readCh:  make(chan struct{}, 1),
		writeCh: make(chan struct{}, 1),
		doneCh:  make(chan struct{}),
	}
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// push 由 readLoop 调用，把对端数据放进接收缓冲。
func (s *Stream) push(p []byte) {
	if len(p) == 0 {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	// v2 有授信约束：缓冲超过窗口说明对端无视流控，复位这条流保内存。
	// 留一帧的余量给授信在途的情况。
	if s.mux.opt.V2 && len(s.buf)-s.off+len(p) > s.mux.opt.Window+MaxPayload {
		s.mu.Unlock()
		s.abortWith(TermLocalOverflow)
		return
	}
	if s.off > 0 && s.off == len(s.buf) {
		s.buf, s.off = s.buf[:0], 0
	}
	s.buf = append(s.buf, p...)
	s.mu.Unlock()
	wake(s.readCh)
}

func (s *Stream) remoteEOF() {
	s.mu.Lock()
	s.eof = true
	s.mu.Unlock()
	wake(s.readCh)
}

// reset 把流标记为作废并唤醒所有等待者；不发任何帧、不动 Mux 的表。
// 默认原因 TermLocalAbort；对端 RST / 隧道关闭 / 溢出等路径走 resetWith
// 记下真实原因（first-wins，先到的为准）。
func (s *Stream) reset() { s.resetWith(TermLocalAbort) }

func (s *Stream) resetWith(r TermReason) {
	s.mu.Lock()
	s.closed = true
	s.eof = true
	if s.term == TermNone {
		s.term = r
	}
	s.mu.Unlock()
	s.once.Do(func() { close(s.doneCh) })
	wake(s.readCh)
	wake(s.writeCh)
}

// DoneReason 返回流的终止原因；流未终止时为 TermNone（含仅对端 EOF 半关）。
func (s *Stream) DoneReason() TermReason {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.term
}

// RemoteEOF 报告对端是否已半关闭（EOF 帧），且流尚未被作废。
func (s *Stream) RemoteEOF() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eof && s.term == TermNone
}

// abort 主动作废这条流并通知对端。
func (s *Stream) abort() { s.abortWith(TermLocalAbort) }

func (s *Stream) abortWith(r TermReason) {
	s.mu.Lock()
	already := s.closed
	s.mu.Unlock()
	s.mux.drop(s.id)
	s.resetWith(r)
	if !already {
		_ = s.mux.send(frameRST, s.id, nil)
	}
}

func (s *Stream) grant(n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	s.credit += n
	s.mu.Unlock()
	wake(s.writeCh)
}

// Read 读出已到达的数据。对端 RST 之后，缓冲里剩余的数据仍会先被读完。
func (s *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		s.mu.Lock()
		if avail := len(s.buf) - s.off; avail > 0 {
			n := copy(p, s.buf[s.off:])
			s.off += n
			if s.off == len(s.buf) {
				// 缓冲曾经涨得很大就还给 GC，避免一次大传输把内存永久占住。
				if cap(s.buf) > 4*MaxPayload {
					s.buf = nil
				} else {
					s.buf = s.buf[:0]
				}
				s.off = 0
			}
			drained := s.off == len(s.buf)
			var ack int
			if s.mux.opt.V2 && !s.closed {
				s.unacked += n
				if s.mux.opt.DisableEarlyWindowUpdate {
					// 关闭早期授信：只在读空缓冲时归还全部信用。
					if drained {
						ack, s.unacked = s.unacked, 0
					}
				} else if s.unacked >= s.mux.opt.Window/2 {
					// 默认行为：读到半窗就先还信用，别等应用把整窗读完。
					ack, s.unacked = s.unacked, 0
				}
			}
			s.mu.Unlock()
			if ack > 0 {
				var w [4]byte
				binary.BigEndian.PutUint32(w[:], uint32(ack))
				_ = s.mux.send(frameWindow, s.id, w[:])
			}
			return n, nil
		}
		eof, closed, dl := s.eof, s.closed, s.readDL
		s.mu.Unlock()
		if eof || closed {
			return 0, io.EOF
		}
		if err := s.wait(s.readCh, dl); err != nil {
			return 0, err
		}
	}
}

// wait 阻塞到被唤醒、deadline 到期或隧道关闭。
func (s *Stream) wait(ch chan struct{}, dl time.Time) error {
	var tc <-chan time.Time
	if !dl.IsZero() {
		d := time.Until(dl)
		if d <= 0 {
			return os.ErrDeadlineExceeded
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		tc = timer.C
	}
	select {
	case <-ch:
		return nil
	case <-s.mux.done:
		return ErrClosed
	case <-tc:
		return os.ErrDeadlineExceeded
	}
}

// Write 发送数据。v2 下受对端授信约束：对端不读，这里就阻塞，
// 背压一路传回数据源，而不是堆在接收方内存里。物理上还受写队列回压：
// 本流队列满时同样阻塞在本流内，不影响其他流与控制帧。
func (s *Stream) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		s.mu.Lock()
		if s.closed || s.eofSent {
			s.mu.Unlock()
			return total, ErrStreamClosed
		}
		n := len(p)
		if n > MaxPayload {
			n = MaxPayload
		}
		if s.mux.opt.V2 {
			if s.credit <= 0 {
				dl := s.writeDL
				s.mu.Unlock()
				if err := s.wait(s.writeCh, dl); err != nil {
					return total, err
				}
				continue
			}
			if n > s.credit {
				n = s.credit
			}
			s.credit -= n
		}
		s.mu.Unlock()

		if err := s.mux.send(frameData, s.id, p[:n]); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

// CloseWrite 半关闭：告诉对端本端数据发完了，仍可继续读。
func (s *Stream) CloseWrite() error {
	s.mu.Lock()
	if s.closed || s.eofSent {
		s.mu.Unlock()
		return nil
	}
	s.eofSent = true
	s.mu.Unlock()
	return s.mux.send(frameEOF, s.id, nil)
}

// CloseEOF 是 CloseWrite 的旧名。
func (s *Stream) CloseEOF() { _ = s.CloseWrite() }

// Close 正常关闭这条流（net.Conn 语义：读写都结束）并从本端流表移除。
// 与 RST 的区别是发送 FIN 而非仅 RST：新对端按 TermRemoteClose 正常收尾，
// relay 不会把一次正常请求完成记成 RELAY-STREAM-DROP；同时补发 RST 兼容
// 旧端（旧端忽略 FIN，仍按 RST 清理）。已发出的 DATA 在 FIN/RST 之前，
// 对端会先读完缓冲再看到 EOF。
func (s *Stream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	s.mux.drop(s.id)
	s.resetWith(TermLocalClose)
	_ = s.mux.send(frameFIN, s.id, nil)
	_ = s.mux.send(frameRST, s.id, nil)
	return nil
}

// RST 强制复位该流（异常中止）。与 Close 不同，只发 RST，不伪装成正常关闭。
func (s *Stream) RST() { s.abort() }

// Done 在流作废（本端 Close 或对端 RST 或隧道关闭）时关闭。
// 仅对端半关闭（EOF）不会触发。
func (s *Stream) Done() <-chan struct{} { return s.doneCh }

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
	wake(s.readCh) // 唤醒阻塞中的 Read 重新评估 deadline
	return nil
}

func (s *Stream) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	s.writeDL = t
	s.mu.Unlock()
	wake(s.writeCh)
	return nil
}

type tunnelAddr string

func (a tunnelAddr) Network() string { return "tunnel" }
func (a tunnelAddr) String() string  { return string(a) }
