// Package proto 定义 bridge 的线协议。
//
// 设计目标：极简、无歧义、可双向复用。
// 每个 WebSocket binary message 承载一个 Frame：
//
//	byte 0     : 类型
//	byte 1..   : 负载
//
// 之所以不复用 JSON 包裹一切，是因为 stdio 透传是热路径，
// 每字节开销都会放大到整条会话；二进制头只多 1 字节。
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
)

const (
	TypeStdin  byte = 0x01 // client -> server: 写入子进程 stdin
	TypeStdout byte = 0x02 // server -> client: 子进程 stdout
	TypeStderr byte = 0x03 // server -> client: 子进程 stderr
	TypeExit   byte = 0x04 // server -> client: 4 字节大端有符号退出码，随后连接关闭
	TypeMeta   byte = 0x06 // server -> client: JSON Meta，会话建立后首帧
	TypeCtrl   byte = 0x07 // client -> server: JSON Ctrl，窗口尺寸/信号

	// 会话韧性扩展（0x08~0x0C），不碰热路径 0x01/0x02/0x03。
	// 旧 client/server 不认识这些类型时会忽略（shim 的 switch 无 default 分支，
	// server 侧对未知类型 continue），因此可独立、向后兼容地灰度启用。
	TypeHello     byte = 0x08 // 双向: JSON Hello，握手/恢复点协商（首帧）
	TypeWelcome   byte = 0x09 // server -> client: JSON Welcome，告知 resumed/head/resync
	TypeSeq       byte = 0x0A // server -> client: 8 字节大端 seq，标记后续帧序号
	TypeSnapshot  byte = 0x0B // server -> client: JSON/二进制 全量状态兜底
	TypeHeartbeat byte = 0x0C // 双向: JSON Heartbeat，保活 + RTT 测量
	TypeAck       byte = 0x0D // client -> server: 8 字节大端 seq，确认已输出到该序号（协议 2）
	TypeStdinAck  byte = 0x0E // server -> client: 8 字节大端 stdin offset
)

// CredSpawnRejected is the failure code used before Exec streams or a session starts.
const CredSpawnRejected = "cred_spawn_rejected"

// MaxFrame 单帧上限，防止恶意方用超大帧耗尽内存。
const MaxFrame = 4 << 20 // 4 MiB

// ErrShortFrame 表示收到的帧连类型字节都不够。
var ErrShortFrame = errors.New("proto: short frame")

// Frame 是解析后的协议帧。
type Frame struct {
	Type byte
	Data []byte
}

// New 组装一个完整帧。
func New(t byte, data []byte) []byte {
	out := make([]byte, 1+len(data))
	out[0] = t
	copy(out[1:], data)
	return out
}

// Parse 拆分帧。
func Parse(b []byte) (Frame, error) {
	if len(b) < 1 {
		return Frame{}, ErrShortFrame
	}
	return Frame{Type: b[0], Data: b[1:]}, nil
}

// ExitFrame 编码退出码帧。
func ExitFrame(code int) []byte {
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(int32(code)))
	return New(TypeExit, buf[:])
}

// ParseExit 解码退出码帧。
func ParseExit(data []byte) (int, bool) {
	if len(data) < 4 {
		return 0, false
	}
	return int(int32(binary.BigEndian.Uint32(data[:4]))), true
}

// Meta 会话建立时的元信息，便于客户端日志与排障。
type Meta struct {
	PID     int      `json:"pid"`
	Backend string   `json:"backend"`
	Cwd     string   `json:"cwd"`
	Argv    []string `json:"argv"`
}

// Ctrl 控制指令：窗口尺寸、信号、以及 stdin 半关闭。
//
// EOF 是必需的：WebSocket 没有半关闭语义，pi-acp 关掉 stdin 后
// 远端必须知道"不会再有输入"，否则 pi 会一直等待。
type Ctrl struct {
	Cols   int    `json:"cols,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Signal string `json:"signal,omitempty"`
	EOF    bool   `json:"eof,omitempty"`
	// Close 表示客户端不会再回来，服务端应立即回收会话而不是等 detach 宽限期。
	// 旧服务端不认识这个字段，会按普通断开处理。
	Close bool `json:"close,omitempty"`
}

// MetaFrame 编码 Meta。
func MetaFrame(m Meta) []byte {
	b, _ := json.Marshal(m)
	return New(TypeMeta, b)
}

// CtrlFrame 编码 Ctrl。
func CtrlFrame(c Ctrl) []byte {
	b, _ := json.Marshal(c)
	return New(TypeCtrl, b)
}
