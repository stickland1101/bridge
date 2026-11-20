package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/session"
	"github.com/stickland1101/bridge/internal/sessionlog"
)

// 本文件实现 shim 侧断联韧性（R1）：连接断开时按 full-jitter 退避重连，
// 用 Hello{resume_token,last_seen} attach 回同一会话；缺口走 resync；
// 重连彻底失败且此前未输出任何内容时，转本地（FALLBACK）。
//
// 默认关闭：仅当 BRIDGE_SHIM_RESUME=1 时启用，保持旧 client 行为不变。

// seqDeduper 跟踪"已确认输出的最大 seq"，用于重连回放去重。
//
// server 的输出协议是「Seq 帧 + 数据帧」成对出现：收到 Seq 记录 pending，
// 收到数据帧时若 pending<=seen 则跳过（已输出过），否则输出并推进 seen。
type seqDeduper struct {
	seen    uint64
	pending uint64
	hasSeq  bool
}

// onSeq 记录一个序号帧。
func (d *seqDeduper) onSeq(seq uint64) { d.pending = seq; d.hasSeq = true }

// take 判断一个数据帧是否应输出。返回 (emit bool, seq uint64)。
// 没有前置 Seq 帧的旧 server 数据帧总是输出（seq=0，不参与去重）。
func (d *seqDeduper) take() (bool, uint64) {
	if !d.hasSeq {
		return true, 0
	}
	seq := d.pending
	d.hasSeq = false
	if seq <= d.seen {
		return false, seq // 重放帧，跳过
	}
	d.seen = seq
	return true, seq
}

// resilientConfig 是重连参数，均可由 env 覆盖便于回测。
type resilientConfig struct {
	MaxAttempts  int           // 最大重连尝试次数（含首次）；<=0 用 20
	MaxTotalWait time.Duration // 累计退避上限，超过则判定不可恢复；<=0 用 5min
	BaseDelay    time.Duration
	MaxDelay     time.Duration
}

func resilientConfigFromEnv() resilientConfig {
	return resilientConfig{
		MaxAttempts:  atoiOr(envOr("BRIDGE_RESUME_MAX_ATTEMPTS", "20"), 20),
		MaxTotalWait: time.Duration(atoiOr(envOr("BRIDGE_RESUME_MAX_WAIT_S", "300"), 300)) * time.Second,
		BaseDelay:    500 * time.Millisecond,
		MaxDelay:     15 * time.Second,
	}
}

// dialFn 建立一条连接；握手（发 Hello + 读 Welcome）由 run 内部完成。
type dialFn func(ctx context.Context) (*websocket.Conn, error)

// resilientResult 是一次韧性会话的收敛结果。
type resilientResult struct {
	Code     int  // 进程退出码
	Fallback bool // 是否应回落本地（网络不可恢复且此前无输出）
}

// resilientPump 管理带重连的会话转发。
type resilientPump struct {
	dial     dialFn
	stdinBuf *stdinBuffer
	emit     func(kind byte, data []byte) // 输出到本地 stdout/stderr
	logf     func(string, ...any)
	cfg      resilientConfig
	dedup    seqDeduper

	// onReconnect 在每次成功 attach（Welcome.Resumed）后调用，用于触发文件增量同步。
	// 由 shim 注入；nil 表示不做。这样文件同步与网络逻辑解耦（设计文档 §5）。
	onReconnect func()

	// event 记录生命周期事件（断连/重试/恢复），由 shim 注入；nil-safe。
	event func(kind, reason string, fail bool)

	mu        sync.Mutex
	sessID    string
	token     string
	lastSeen  uint64
	hasOutput bool
}

func (p *resilientPump) emitEvent(kind, reason string, fail bool) {
	if p != nil && p.event != nil {
		p.event(kind, reason, fail)
	}
}

// run 主循环：握手 -> 转发 -> 断线退避重连，直到正常退出、context 取消或判定不可恢复。
func (p *resilientPump) run(ctx context.Context) resilientResult {
	bo := session.NewBackoff(p.cfg.BaseDelay, p.cfg.MaxDelay, 2, time.Now().UnixNano())
	totalWait := time.Duration(0)
	attempts := 0

	for {
		if ctx.Err() != nil {
			return resilientResult{Code: 255}
		}
		attempts++
		conn, err := p.dial(ctx)
		if err != nil {
			p.logf("RESUME-DIAL-FAIL attempt=%d err=%v", attempts, err)
			p.emitEvent(sessionlog.KindDisconnect, "dial: "+err.Error(), true)
		} else {
			code, exit, again, herr := p.attempt(conn)
			conn.Close()
			if herr != nil {
				p.logf("RESUME-ATTEMPT-ERR attempt=%d err=%v", attempts, herr)
			}
			if exit {
				return resilientResult{Code: code}
			}
			if !again {
				return resilientResult{Code: code}
			}
			p.emitEvent(sessionlog.KindDisconnect, "connection lost", false)
		}

		// 判定是否还能重连。
		if attempts >= p.cfg.MaxAttempts || totalWait >= p.cfg.MaxTotalWait {
			p.mu.Lock()
			noOutput := !p.hasOutput
			p.mu.Unlock()
			if noOutput {
				p.logf("RESUME-GIVEUP fallback attempts=%d total_wait=%s", attempts, totalWait)
				return resilientResult{Code: 255, Fallback: true}
			}
			p.logf("RESUME-GIVEUP no_fallback attempts=%d total_wait=%s", attempts, totalWait)
			return resilientResult{Code: 255}
		}
		d := bo.Next()
		totalWait += d
		p.emitEvent(sessionlog.KindRetry, "backoff "+d.String(), false)
		p.logf("RESUME-RETRY attempt=%d backoff=%s", attempts, d)
		t := time.NewTimer(d)
		select {
		case <-ctx.Done():
			t.Stop()
			return resilientResult{Code: 255}
		case <-t.C:
		}
	}
}

// attempt 是一次连接内的握手与转发。
// 返回 (code, exit, again, err)：
//
//	exit=true  进程正常退出（收到 exit 帧），code 为退出码
//	again=true 连接中断，应重连
func (p *resilientPump) attempt(conn *websocket.Conn) (code int, exit bool, again bool, err error) {
	p.mu.Lock()
	sid, tok, last := p.sessID, p.token, p.lastSeen
	p.mu.Unlock()

	// 1) 发 Hello。首次 sid/tok 为空表示新建；重连带上表示 attach。
	hello := proto.Hello{SessionID: sid, ResumeToken: tok, LastSeen: last, Protocol: proto.ProtocolVersion, CommandID: newCommandID()}
	if werr := conn.WriteMessage(websocket.BinaryMessage, proto.HelloFrame(hello)); werr != nil {
		return 0, false, true, werr
	}

	// 2) 读 Welcome（握手首帧）。
	_, data, rerr := conn.ReadMessage()
	if rerr != nil {
		return 0, false, true, rerr
	}
	f, perr := proto.Parse(data)
	if perr != nil || f.Type != proto.TypeWelcome {
		return 0, false, true, fmt.Errorf("expected welcome, got 0x%02x", f.Type)
	}
	welcome, jerr := proto.ParseWelcome(f.Data)
	if jerr != nil {
		return 0, false, true, jerr
	}
	// 保存会话身份令牌；resync 时重置去重水位。
	p.mu.Lock()
	if welcome.ResumeToken != "" {
		p.token = welcome.ResumeToken
	}
	p.sessID = welcome.SessionID
	if welcome.Resync {
		p.dedup = seqDeduper{} // 全量重载，重新计数
	}
	p.lastSeen = p.dedup.seen
	onReconnect := p.onReconnect
	p.mu.Unlock()

	// 成功 attach 到既有会话 -> 触发文件增量同步（连通后同步）。
	if welcome.Resumed {
		p.emitEvent(sessionlog.KindResume, "", false)
		if onReconnect != nil {
			onReconnect()
		}
	}

	// 3) 启动 stdin -> conn 转发（随本 attempt 生命周期结束）。
	attemptDone := make(chan struct{})
	var wmu sync.Mutex
	go func() {
		for {
			chunk, ok := p.stdinBuf.next()
			if !ok {
				wmu.Lock()
				_ = conn.WriteMessage(websocket.BinaryMessage, proto.CtrlFrame(proto.Ctrl{EOF: true}))
				wmu.Unlock()
				return
			}
			wmu.Lock()
			werr := conn.WriteMessage(websocket.BinaryMessage, proto.New(proto.TypeStdin, chunk))
			wmu.Unlock()
			if werr != nil {
				return
			}
			select {
			case <-attemptDone:
				return
			default:
			}
		}
	}()
	defer close(attemptDone)

	// 4) 读服务端帧：Seq/数据/exit。
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return 0, false, true, err // 断线 -> 重连
		}
		fr, perr := proto.Parse(data)
		if perr != nil {
			continue
		}
		switch fr.Type {
		case proto.TypeSeq:
			if seq, ok := proto.ParseSeq(fr.Data); ok {
				p.dedup.onSeq(seq)
			}
		case proto.TypeStdout, proto.TypeStderr:
			emit, seq := p.dedup.take()
			if !emit {
				continue
			}
			p.emit(fr.Type, fr.Data)
			p.mu.Lock()
			p.hasOutput = true
			if seq > 0 && seq > p.lastSeen {
				p.lastSeen = seq
			}
			p.mu.Unlock()
		case proto.TypeWelcome:
			// resync（如 bad token）可能在握手后再次到来，重置去重。
			w, _ := proto.ParseWelcome(fr.Data)
			if w.Resync {
				p.dedup = seqDeduper{}
			}
		case proto.TypeExit:
			code, ok := proto.ParseExit(fr.Data)
			if !ok {
				return 1, true, false, nil
			}
			return code, true, false, nil
		}
	}
}

func newCommandID() string {
	// 复用 server 的令牌生成思路：时间 + 随机；这里只需进程内唯一即可。
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), time.Now().Nanosecond())
}

var _ = json.Marshal
