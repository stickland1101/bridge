package session

import (
	"sync"

	"github.com/stickland1101/bridge/internal/proto"
)

// SeqFrame 是带单调序号的可重放帧。seq 从 1 开始；0 保留给"尚未收到任何帧"。
type SeqFrame struct {
	Seq  uint64
	Type byte
	Data []byte
}

// Wire 把序号 + 数据编码为可在 WS 上发送的两帧：SeqFrame 头 + 原帧。
// 这里仅提供组装帮助；真实发送由 server 侧串行写，避免序号与帧乱序。
func (f SeqFrame) Wire() [][]byte {
	return [][]byte{proto.SeqFrame(f.Seq), proto.New(f.Type, f.Data)}
}

// ReplayBuffer 是一个有界的、按 seq 递增的环形缓冲。
//
// 用途：client 断开期间 server 继续把子进程输出编号缓存；重连时 client 报告
// last_seen，server 回放 seq>last_seen 的帧。若 last_seen 已被缓冲淘汰（缺口），
// 则要求 resync（走 snapshot），绝不静默丢数据。
//
// 并发安全：server 的写 pump 与 WS attach/read goroutine 会并发访问。
type ReplayBuffer struct {
	mu     sync.Mutex
	cap    int
	frames []SeqFrame
	start  int    // 环形队列头
	count  int    // 当前帧数
	base   uint64 // 当前最老帧的 seq（空队列时为 head+1）
	head   uint64 // 最新分配的 seq
}

// NewReplayBuffer 创建容量为 cap 的重放缓冲。cap<=0 时用默认值 512。
func NewReplayBuffer(cap int) *ReplayBuffer {
	if cap <= 0 {
		cap = 512
	}
	return &ReplayBuffer{cap: cap, frames: make([]SeqFrame, cap)}
}

// Append 记录一帧并分配递增 seq。
func (b *ReplayBuffer) Append(typ byte, data []byte) SeqFrame {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.head++
	if b.count == 0 {
		b.base = b.head
	}
	cp := append([]byte(nil), data...)
	f := SeqFrame{Seq: b.head, Type: typ, Data: cp}
	idx := (b.start + b.count) % b.cap
	if b.count < b.cap {
		b.frames[idx] = f
		b.count++
	} else {
		// 覆盖最老帧，队列头前移，base 跟随 +1。
		b.frames[b.start] = f
		b.start = (b.start + 1) % b.cap
		b.base++
	}
	return f
}

// Head 返回当前最新 seq。
func (b *ReplayBuffer) Head() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.head
}

// Base 返回当前仍可回放的最老 seq；无帧时返回 head+1。
func (b *ReplayBuffer) Base() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.count == 0 {
		return b.head + 1
	}
	return b.base
}

// Since 返回所有 seq>lastSeen 且仍在窗口内的帧。
//
// 返回 (frames, ok)：
//   - ok=true  frames 可安全回放（可能为空，表示 client 已是最新）
//   - ok=false 表示缺口：lastSeen 比 head 还新（异常），或比 base-1 还旧
//     （需要的帧已被淘汰），此时调用方应发 Snapshot 走 resync。
func (b *ReplayBuffer) Since(lastSeen uint64) ([]SeqFrame, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if lastSeen > b.head {
		return nil, false // 客户端超前于服务端，异常
	}
	if lastSeen == b.head {
		return []SeqFrame{}, true // 已是最新
	}
	if b.count == 0 || lastSeen+1 < b.base {
		return nil, false // 缺口，需 resync
	}
	need := lastSeen + 1
	out := make([]SeqFrame, 0, b.head-need+1)
	for i := 0; i < b.count; i++ {
		f := b.frames[(b.start+i)%b.cap]
		if f.Seq >= need {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return nil, false // 理论上不该发生：有 head>lastSeen 却取不到帧
	}
	return out, true
}

// Len 返回当前缓冲帧数。
func (b *ReplayBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.count
}
