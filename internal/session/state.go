// Package session 是会话生命周期的纯逻辑：状态机与重连退避。
// 刻意与网络、进程解耦，便于单测；执行端的会话引擎（internal/server）
// 每次状态变化都用这里的转换表做校验。
package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// —— 会话迁移/续跑的读游标契约（借 gugu 的 agent 读游标契约）——
//
// 关键口径：进度点不是「源端写了多少」，而是「目标租约确认收到多少」。
// 最新行号、最新 turn_end、文件存在都只是观察值，不是已投递的证据；
// 只有带 lease/sessionId/内容指纹的回执才能推进 Delivered。回执必须
// 从当前连续已投递前缀开始（From == Delivered），否则就是 gap：后到的
// 进度点不许越过前面未确认的段，先补 gap 再推进。
//
// 这条纯逻辑刻意放在无 I/O 的 session 包里，便于单测；实现不依赖
// 任何外部会话存储（不借 gugu 的 Supabase 实现）。

// State 是执行端一条会话的生命周期状态。
//
//	          attach                  进程退出              exit 送达 / 宽限到期
//	QUEUED ──────────► ACTIVE ◄─────► SUSPENDED ──┐
//	   │                 │   detach/attach        ├──► EXITED ──────────► DESTROYED
//	   │                 └────────────────────────┘                          ▲
//	   └── 排队超时 / 客户端离开 ─────────────────────────────────────────────┤
//	        ACTIVE / SUSPENDED ── 销毁（宽限到期、client close、kill、停机）──┘
//
// 本地回落（FALLBACK）不是执行端的状态：那是控制面 shim 的决定，记录在
// sessionlog 的事件流里。
type State string

const (
	// StateQueued：会话槽位已满，连接在排队；还没有进程。
	StateQueued State = "QUEUED"
	// StateActive：进程在跑，有一条附件（WebSocket）连着。
	StateActive State = "ACTIVE"
	// StateSuspended：进程在跑，附件断了；输出进环，等待在宽限期内重连。
	StateSuspended State = "SUSPENDED"
	// StateExited：进程已退出、输出已读完；退出码与尾部输出等待被取走。
	StateExited State = "EXITED"
	// StateDestroyed：终态。进程组已回收，会话从注册表移除。
	StateDestroyed State = "DESTROYED"
)

var allowedTransitions = map[State]map[State]bool{
	StateQueued:    {StateActive: true, StateDestroyed: true},
	StateActive:    {StateSuspended: true, StateExited: true, StateDestroyed: true},
	StateSuspended: {StateActive: true, StateExited: true, StateDestroyed: true},
	StateExited:    {StateDestroyed: true},
	StateDestroyed: {},
}

// CanTransition 判断 from -> to 是否合法。
func CanTransition(from, to State) bool {
	return allowedTransitions[from][to]
}

// Terminal 报告 s 是否为终态。
func (s State) Terminal() bool { return s == StateDestroyed }

// Running 报告该状态下进程是否仍在运行（占着会话槽位）。
func (s State) Running() bool { return s == StateActive || s == StateSuspended }

// ErrInvalidTransition 描述非法状态转换。
type ErrInvalidTransition struct{ From, To State }

func (e ErrInvalidTransition) Error() string {
	return fmt.Sprintf("session: 非法状态转换 %s -> %s", e.From, e.To)
}

// DeliveryAck 是一次目标端回执：只有这种事件算「已投递」。
//
// From/To 是会话转录中非空行的半开区间（[From, To)）；Hash 是该区间的
// 内容指纹，必须与调用方实际发给目标端的字节一致。Lease/SessionID 把
// 回执绑定到正确的目标租约与会话，避免跨租约/跨会话串账。
type DeliveryAck struct {
	Lease     string
	SessionID string
	Kind      string
	From      int64
	To        int64
	Hash      string
}

const (
	// DeliveryKindSessionLoad 是迁移 session/load 成功（JSON-RPC result）对应的回执。
	DeliveryKindSessionLoad = "session_load_ack"
	// DeliveryKindSegment 是续跑中一段转录被目标端明确确认的回执。
	DeliveryKindSegment = "segment_ack"
)

var (
	ErrNotDeliveryEvidence = errors.New("session: 事件不是已投递证据")
	ErrDeliveryGap         = errors.New("session: 进度点越过未确认段")
	ErrDeliveryHash        = errors.New("session: 回执与实际投递内容不一致")
	ErrDeliveryInvalid     = errors.New("session: 无效投递回执")
	ErrSourceAhead         = errors.New("session: 源端存在未投递段")
)

// IsDeliveryEvidence 判断一个事件能否作为「已消费/已投递」的证据。
//
// 只认白名单回执。SessionStart / Stop / compact / turn_end 以及转录增长、
// 文件存在都不是证据：它们只能说明源端发生过什么，不能说明目标租约收到。
func IsDeliveryEvidence(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case DeliveryKindSessionLoad, DeliveryKindSegment:
		return true
	}
	return false
}

// ReadCursor 是已确认投递的连续前缀（Delivered 为下一行的半开偏移）。
//
// pending 保存乱序到达的回执：它们永远不参与推进，直到前面的 gap 被补上。
type ReadCursor struct {
	Delivered int64
	pending   map[int64]DeliveryAck
}

// Advance 用一条回执推进游标。
//
// payloadHash 是调用方真正发给目标端的那段内容的指纹；回执 Hash 必须与它
// 相等，避免「目标端回了个成功但对应的是另一份内容」。回执 From 必须刚好
// 等于当前 Delivered；From 更大说明前面有未确认段（gap），只暂存不推进。
func (c *ReadCursor) Advance(ack DeliveryAck, payloadHash string) error {
	if !IsDeliveryEvidence(ack.Kind) {
		return fmt.Errorf("%w: kind=%q", ErrNotDeliveryEvidence, ack.Kind)
	}
	if ack.Lease == "" || ack.SessionID == "" || ack.Hash == "" ||
		ack.From < 0 || ack.To <= ack.From {
		return fmt.Errorf("%w: %+v", ErrDeliveryInvalid, ack)
	}
	if !strings.EqualFold(ack.Hash, payloadHash) {
		return fmt.Errorf("%w: ack=%s payload=%s", ErrDeliveryHash, ack.Hash, payloadHash)
	}
	if ack.From < c.Delivered {
		if ack.To <= c.Delivered {
			return nil // 已确认段的重复回执，不倒退
		}
		return fmt.Errorf("%w: delivered=%d ack=[%d,%d)", ErrDeliveryInvalid, c.Delivered, ack.From, ack.To)
	}
	if ack.From > c.Delivered {
		if c.pending == nil {
			c.pending = make(map[int64]DeliveryAck)
		}
		if old, ok := c.pending[ack.From]; !ok || ack.To > old.To {
			c.pending[ack.From] = ack
		}
		return fmt.Errorf("%w: delivered=%d ack.from=%d", ErrDeliveryGap, c.Delivered, ack.From)
	}
	c.Delivered = ack.To
	// 补好 gap 后，按 From 顺序消费之前暂存的后到回执。
	for {
		next, ok := c.pending[c.Delivered]
		if !ok {
			break
		}
		delete(c.pending, c.Delivered)
		c.Delivered = next.To
	}
	return nil
}

// Gap 报告源端是否已越过已确认投递的前缀。true 表示不能把源端进度当进度点。
func (c ReadCursor) Gap(sourceLines int64) bool { return sourceLines > c.Delivered }

// PendingCount 返回暂存但未确认的回执数（仅供日志/测试观察）。
func (c ReadCursor) PendingCount() int { return len(c.pending) }

// ResumePoint 返回可安全续跑的行号：绝不超过已投递证据，也不越过源端
// 尚未确认的段。源端还有未投递内容时直接报错，调用方必须先补 gap。
func (c ReadCursor) ResumePoint(sourceLines int64) (int64, error) {
	if c.Gap(sourceLines) {
		return 0, fmt.Errorf("%w: source=%d delivered=%d", ErrSourceAhead, sourceLines, c.Delivered)
	}
	if sourceLines < c.Delivered {
		return 0, fmt.Errorf("%w: source=%d delivered=%d", ErrDeliveryInvalid, sourceLines, c.Delivered)
	}
	return c.Delivered, nil
}

// HashDelivered 计算会话转录 [from, to) 非空行的指纹。
//
// 第 0 行（pi session header）按 session id 规范化，屏蔽控制面/执行端
// cwd 差异；其余行原样参与 hash。区间越界返回错误。
func HashDelivered(data []byte, from, to int64) (string, error) {
	lines := make([][]byte, 0)
	for _, ln := range bytes.Split(data, []byte("\n")) {
		ln = bytes.TrimSuffix(ln, []byte("\r"))
		if len(bytes.TrimSpace(ln)) == 0 {
			continue
		}
		lines = append(lines, ln)
	}
	if from < 0 || to < from || to > int64(len(lines)) {
		return "", fmt.Errorf("%w: lines=%d range=[%d,%d)", ErrDeliveryInvalid, len(lines), from, to)
	}
	var buf bytes.Buffer
	for i := from; i < to; i++ {
		ln := lines[i]
		if i == 0 && from == 0 {
			var h struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			if json.Unmarshal(ln, &h) == nil && h.Type == "session" && h.ID != "" {
				ln = []byte("session:" + h.ID)
			}
		}
		buf.Write(ln)
		buf.WriteByte('\n')
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), nil
}
