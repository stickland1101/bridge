package proto

import (
	"encoding/binary"
	"encoding/json"
	"time"
)

// 本文件定义会话韧性（断联重连）所需的控制帧载荷。
// 设计原则见 docs/session-lifecycle-design.md §6.2：
//   - 分离 connection 与 session；每条可恢复事件带单调 seq；
//   - client 记住 last_seen，重连时带 resume_token；
//   - 缺口太大用 snapshot 兜底；副作用命令带 idempotency key。
//
// 所有载荷都是 JSON（控制面，非热路径），解析成本可忽略。

// ProtocolVersion 是本实现的恢复协议版本。Hello.Protocol 不一致时
// 服务端应回 resync=true 让客户端走 snapshot，而不是尝试续传。
// ProtocolVersion 是可恢复会话握手的版本。
//
//	1：seq + replay 续传输出。
//	2：在 1 之上增加 stdin 字节偏移（Welcome.StdinOff）与输出确认（TypeAck）。
//	   输入断线不丢不重；服务端只淘汰已确认的输出，背压是端到端的。
//
// 双方各自在 Hello / Welcome 里声明自己的版本，按较小者运行。
const ProtocolVersion = 2

// Hello 是客户端重连后的首帧，声明身份与恢复点。
//
// ResumeToken 短时、绑定身份，服务端校验通过才允许 attach 到旧会话；
// LastSeen 是客户端已连续收到的最大 seq（0 表示从头）。
// 首次建连也应发 Hello（SessionID/ResumeToken 为空），表示一次新会话。
type Hello struct {
	SessionID   string `json:"session_id,omitempty"`
	ResumeToken string `json:"resume_token,omitempty"`
	LastSeen    uint64 `json:"last_seen,omitempty"`
	Protocol    int    `json:"protocol"`
	// CommandID 用于 attach 幂等：同一 command_id 的重复 Hello 不重复建会话。
	CommandID string `json:"command_id,omitempty"`
	StdinAck  bool   `json:"stdin_ack,omitempty"`
	// Env 是嵌套会话要继承的显式环境变量（JSON object 编码为字符串，保持
	// Hello 可比较的旧测试契约）。仅首次创建会话时由服务端合并进子进程
	// 环境；重连忽略，避免改变已运行进程的环境。
	Env string `json:"env,omitempty"`
}

// Welcome 是服务端对 Hello 的响应，决定续传还是全量重载。
//
// Resumed=true  表示成功 attach 到原会话，客户端应准备接收 seq > Head 的重放帧；
// Resync=true   表示缺口过大/令牌失效，客户端应丢弃本地状态、装载 Snapshot；
// Head 是服务端当前的 seq 水位（最新已产生的序号）。
type Welcome struct {
	SessionID   string `json:"session_id"`
	Resumed     bool   `json:"resumed"`
	Resync      bool   `json:"resync"`
	Head        uint64 `json:"head"`
	ResumeToken string `json:"resume_token,omitempty"` // 新建会话时 server 下发；重连需带回
	Reason      string `json:"reason,omitempty"`
	// 协议 2：服务端版本，以及它已经收下的 stdin 总字节数。
	// 客户端重连后从这个偏移继续发，不丢也不重。旧服务端不发这两个字段（零值）。
	Protocol int    `json:"protocol,omitempty"`
	StdinOff uint64 `json:"stdin_off,omitempty"`
	StdinAck bool   `json:"stdin_ack,omitempty"`
}

// Heartbeat 双向携带时间戳做 RTT 测量，也作为应用层保活。
type Heartbeat struct {
	TS  int64 `json:"ts"`            // 发送方 UnixNano
	RTT int64 `json:"rtt,omitempty"` // 回包方测得的往返时延（纳秒）
}

// Snapshot 是全量状态兜底帧，用于 last_seen 不在 replay 窗口内时重建。
// Payload 是不透明字节（调用方自定义编码），Head 标记快照对应的 seq 水位。
type Snapshot struct {
	SessionID string `json:"session_id"`
	Head      uint64 `json:"head"`
	Payload   []byte `json:"payload,omitempty"`
}

// SeqFrame 把 64 位序号编码成 8 字节大端帧。
func SeqFrame(seq uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], seq)
	return New(TypeSeq, b[:])
}

// ParseSeq 解码序号帧；不足 8 字节返回 false。
func ParseSeq(data []byte) (uint64, bool) {
	if len(data) < 8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(data[:8]), true
}

// AckFrame 确认客户端已经把 seq 及之前的输出交付给了下游。
func AckFrame(seq uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], seq)
	return New(TypeAck, b[:])
}

// StdinAckFrame acknowledges bytes accepted into the session's stdin queue.
func StdinAckFrame(off uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], off)
	return New(TypeStdinAck, b[:])
}

func HelloFrame(h Hello) []byte         { return jsonFrame(TypeHello, h) }
func WelcomeFrame(w Welcome) []byte     { return jsonFrame(TypeWelcome, w) }
func HeartbeatFrame(h Heartbeat) []byte { return jsonFrame(TypeHeartbeat, h) }
func SnapshotFrame(s Snapshot) []byte   { return jsonFrame(TypeSnapshot, s) }

// EncodeHelloEnv 把嵌套环境变量编码进 Hello.Env；空 map 返回空串。
func EncodeHelloEnv(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	b, err := json.Marshal(env)
	if err != nil {
		return ""
	}
	return string(b)
}

// DecodeHelloEnv 解析 Hello.Env；坏 JSON 返回 nil（调用方按无 env 处理）。
func DecodeHelloEnv(raw string) map[string]string {
	if raw == "" {
		return nil
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func ParseHello(data []byte) (Hello, error) {
	var v Hello
	err := json.Unmarshal(data, &v)
	return v, err
}
func ParseWelcome(data []byte) (Welcome, error) {
	var v Welcome
	err := json.Unmarshal(data, &v)
	return v, err
}
func ParseHeartbeat(data []byte) (Heartbeat, error) {
	var v Heartbeat
	err := json.Unmarshal(data, &v)
	return v, err
}
func ParseSnapshot(data []byte) (Snapshot, error) {
	var v Snapshot
	err := json.Unmarshal(data, &v)
	return v, err
}

func jsonFrame(t byte, v any) []byte {
	b, _ := json.Marshal(v)
	return New(t, b)
}

// NowNano 便于心跳使用统一时间源（可测）。
func NowNano() int64 { return time.Now().UnixNano() }
