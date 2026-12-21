package tunnel

import (
	"net"
	"sync"
)

// Listener 把一条反向隧道上的逻辑流暴露成 net.Listener，
// 从而可以直接喂给 http.Server.Serve —— 执行端复用已有的
// HTTP/WebSocket/HMAC 处理逻辑，无需为反向模式重写任何 handler。
type Listener struct {
	mux    *Mux
	addr   net.Addr
	closed chan struct{}
	once   sync.Once
}

// NewListener 基于 mux 创建一个 listener。传入的 addr 仅用于日志展示。
func NewListener(mux *Mux, addr string) *Listener {
	return &Listener{mux: mux, addr: tunnelAddr(addr), closed: make(chan struct{})}
}

// Accept 阻塞到有新流、listener 关闭或隧道关闭。
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	default:
	}
	select {
	case s := <-l.mux.acceptQ:
		return s, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-l.mux.done:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *Listener) Addr() net.Addr { return l.addr }

// 保证接口在编译期成立。
var _ net.Listener = (*Listener)(nil)
var _ net.Conn = (*Stream)(nil)
