// Package sessionclient 是控制面一侧的会话泵：把本地 stdio 接到执行端的会话上，
// 链路断了就重连续传，对上游（codeg / pi-acp）保持一条不间断的字节流。
package sessionclient

import (
	"errors"
	"io"
	"sync"
)

// Input 是 stdin 的可重放日志：按绝对字节偏移寻址，保留最近一段已读内容。
//
// 为什么不是简单的队列：
//   - 输入从进程启动第一毫秒就要有人读（上游拉起 shim 后立刻写第一条 prompt，
//     内核管道只有 64KB，没人读对端就卡住），而此时后端还没选好、连接还没建。
//   - 连接断了要重发。重发的起点由对端说了算（它收下了多少），所以必须能
//     按偏移回退，而不是"取走即消失"。
//   - 远端彻底不可用时要回落本地执行，本地进程得从第 0 字节开始读。
//
// 只有一个写入方（Feed）；读取方可以有多个且各自记自己的偏移。
type Input struct {
	mu    sync.Mutex
	buf   []byte // buf[start:] 是保留的数据
	start int
	base  uint64 // buf[start] 的绝对偏移
	eof   bool
	max   int
	wake  chan struct{} // 状态一变就 close 并换新：广播给所有等待者
}

// ErrTrimmed 表示请求的偏移已经被 Release 丢弃，无法重放。
var ErrTrimmed = errors.New("sessionclient: input offset no longer retained")

// ErrStopped 表示等待被调用方取消。
var ErrStopped = errors.New("sessionclient: stopped")

// NewInput 创建一个最多保留 max 字节的输入日志。
// 保留量达到上限时 Feed 暂停读取，背压传回上游。
func NewInput(max int) *Input {
	if max <= 0 {
		max = 8 << 20
	}
	return &Input{max: max, wake: make(chan struct{})}
}

func (in *Input) broadcastLocked() {
	close(in.wake)
	in.wake = make(chan struct{})
}

// Feed 持续从 r 读入直到 EOF 或出错。应在独立协程里尽早启动。
func (in *Input) Feed(r io.Reader) {
	chunk := make([]byte, 32<<10)
	for {
		in.mu.Lock()
		for len(in.buf)-in.start >= in.max {
			w := in.wake
			in.mu.Unlock()
			<-w
			in.mu.Lock()
		}
		room := in.max - (len(in.buf) - in.start)
		in.mu.Unlock()
		if room > len(chunk) {
			room = len(chunk)
		}

		n, err := r.Read(chunk[:room])
		in.mu.Lock()
		if n > 0 {
			if in.start > 0 && len(in.buf)+n > cap(in.buf) {
				// 要扩容了：先把已释放的前缀挤掉，多数情况下就不用扩了。
				in.buf = in.buf[:copy(in.buf, in.buf[in.start:])]
				in.start = 0
			}
			in.buf = append(in.buf, chunk[:n]...)
		}
		if err != nil {
			in.eof = true
		}
		in.broadcastLocked()
		in.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// Read 返回偏移 off 处最多 max 字节的拷贝；没有数据时阻塞。
//
// eof=true 表示 off 已到输入末尾且输入已结束（此时 p 为空）。
// stop 关闭时返回 ErrStopped；off 已被丢弃返回 ErrTrimmed。
func (in *Input) Read(off uint64, max int, stop <-chan struct{}) (p []byte, eof bool, err error) {
	in.mu.Lock()
	for {
		if off < in.base {
			in.mu.Unlock()
			return nil, false, ErrTrimmed
		}
		end := in.base + uint64(len(in.buf)-in.start)
		if off < end {
			i := in.start + int(off-in.base)
			n := len(in.buf) - i
			if n > max {
				n = max
			}
			p = append([]byte(nil), in.buf[i:i+n]...)
			in.mu.Unlock()
			return p, false, nil
		}
		if in.eof {
			in.mu.Unlock()
			return nil, true, nil
		}
		w := in.wake
		in.mu.Unlock()
		select {
		case <-w:
		case <-stop:
			return nil, false, ErrStopped
		}
		in.mu.Lock()
	}
}

// Release 允许丢弃偏移 upTo 之前的数据。只进不退。
func (in *Input) Release(upTo uint64) {
	in.mu.Lock()
	defer in.mu.Unlock()
	end := in.base + uint64(len(in.buf)-in.start)
	if upTo > end {
		upTo = end
	}
	if upTo <= in.base {
		return
	}
	in.start += int(upTo - in.base)
	in.base = upTo
	if in.start == len(in.buf) {
		in.buf, in.start = in.buf[:0], 0
		if cap(in.buf) > 1<<20 {
			in.buf = nil // 吃过一次大输入后别一直占着
		}
	}
	in.broadcastLocked()
}

// RebaseTo 把当前缓冲区整体平移到新的绝对偏移，不改动字节内容。
//
// 用于跨进程 attach：新进程的输入日志从 0 开始，但执行端会话已经收过
// 旧进程的 stdin（Welcome.StdinOff=N）。把新到达的 initialize/session/load
// 视作接在 N 之后，发送协程从 N 开始读，正好把新字节发给旧 adapter。
func (in *Input) RebaseTo(base uint64) uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.base = base
	in.broadcastLocked()
	return in.base + uint64(len(in.buf)-in.start)
}

// Rebase 丢弃当前已读入的全部内容，返回新的起始偏移。
//
// 跨租约迁移时用：新执行端是一个全新的进程，stdin 从 0 开始编号，旧租约上
// 已经发过的 initialize/session/new 不能再重放（会重复提交 prompt、重复建
// 会话）。Rebase 之后新偏移 = 旧 End()，配合 Config.StdinBase 让远端偏移
// 与控制面偏移对齐。
func (in *Input) Rebase() uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	end := in.base + uint64(len(in.buf)-in.start)
	in.buf, in.start, in.base = in.buf[:0], 0, end
	if cap(in.buf) > 1<<20 {
		in.buf = nil
	}
	if in.wake == nil {
		in.wake = make(chan struct{})
	}
	in.broadcastLocked()
	return end
}

// Base 返回仍可重放的最小偏移。为 0 表示从头到现在一个字节都没丢。
func (in *Input) Base() uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.base
}

// Append 把 p 追加到输入日志末尾（供 turn 重试等内部注入使用）。
//
// 与 Feed 共用同一把锁串行化；注入的只有几百字节的“继续”prompt，
// 不走 Feed 的背压等待（满了也追加，避免重试 prompt 永远进不去）。
// 追加的字节同样可按偏移重放：断线重连时按对端确认的偏移续发，
// 已确认收下的不会重复提交。
func (in *Input) Append(p []byte) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.buf = append(in.buf, p...)
	in.broadcastLocked()
}

// End 返回已读入的总字节数。
func (in *Input) End() uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.base + uint64(len(in.buf)-in.start)
}

// CopyFrom 从偏移 off 起把输入持续写给 w，直到输入结束或写失败。
// 写过的部分随即释放。用于回落本地执行时把输入交给本地进程。
func (in *Input) CopyFrom(off uint64, w io.Writer) error {
	for {
		p, eof, err := in.Read(off, 32<<10, nil)
		if err != nil {
			return err
		}
		if eof {
			return nil
		}
		if _, err := w.Write(p); err != nil {
			return err
		}
		off += uint64(len(p))
		in.Release(off)
	}
}
