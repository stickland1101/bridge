// 执行端断开的死亡信号（ROOTFIX-L2）。
//
// relay 过去在 DISCONNECT 只写一行日志，sched（准入）与 colab-lab（探活短路）
// 只能靠各自的健康轮询慢慢发现执行端已经死了：实测 2026-12-01 晚五次
// websocket 1006 闪断，每次约 50 秒后 codeg 才把会话打成 cancelled，而死亡
// 确认的整体延迟约 4 分钟——这段时间里新派发会绑到尸体租约上 spawn-fail。
//
// 本文件把“断开”分类成异常/计划两类，异常时立刻落死亡标记（内存 + 共享
// 状态文件 + 事件流），重新注册成功时清除，把死亡确认从分钟级压到秒级。
//
// 分类规则（详见 classifyDisconnect）：
//
//	计划类：relay 自己关的隧道（group 停用、后端被策略删除、同名新注册顶替、
//	        进程退出）与对端发来的正常关闭帧（1000/1001/1005）。
//	        计划类不标死：否则停一个 group 会让 sched 把所有执行端永久停绑。
//	异常类：1006 abnormal closure、unexpected EOF、读超时/写超时、
//	        连接重置/broken pipe、以及其它无法识别的错误（无法区分按异常
//	        处理，reason 里带上原始错误，由消费者过滤）。
//
// 为什么计划内 StopLease 在 relay 侧表现为异常（实测结论，报告里有）：
// 执行端收到 SIGTERM 时（colab-lab 的 StopLease 走 kill → bridge serve 的
// 信号分支）调用的是 tunnel.Mux.Close()，它只关 TCP 连接、**不发 WebSocket
// 关闭帧**，所以 relay 读到的是 1006 abnormal closure，与网络闪断完全一致。
// 因此在 relay 侧不可能把“计划内停止”和“异常断开”可靠分开——事件里保留
// 原始 reason，由知道自己是计划内停止的消费者（colab-lab 在 StopLease 前
// 已把租约置 stopping/stopped，见 executor_lease.py）按租约状态过滤。
package relay

import (
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/execstate"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// 断开分类（写进日志与事件 reason 的前缀）。
const (
	// DisconnectAbnormal 是异常断开：立即标死并写事件。
	DisconnectAbnormal = "abnormal"
	// DisconnectPlanned 是计划内断开：只记日志，不标死。
	DisconnectPlanned = "planned"
)

// DeathSink 接收异常断开/恢复的通知。execstate.Reporter 是生产实现；
// nil 时 relay 只在内存里记（状态端点可见，不落盘）。
type DeathSink interface {
	// MarkDead 记一次异常死亡。
	MarkDead(name string, at time.Time, reason string, uptime time.Duration) error
	// ClearDead 清除死亡标记，返回之前是否存在。
	ClearDead(name string) (bool, error)
}

// DeadInfo 是 relay 内存里的死亡记录。
type DeadInfo struct {
	Name   string
	DeadAt time.Time
	Reason string
	Uptime time.Duration
}

// DeadView 是 /v1/agents 的 dead 数组项。
type DeadView struct {
	Name    string `json:"name"`
	DeadAt  string `json:"dead_at"`
	Reason  string `json:"reason"`
	UptimeS int64  `json:"uptime_s"`
	AgeS    int64  `json:"age_s"`
}

// classifyDisconnect 把一个已断开的隧道归类。
//
// closedBy 是 relay 自己关闭隧道时记下的原因（空表示对端断开）：
//
//	"group-disabled"  运维停用了这个 relay group
//	"backend-removed" 策略删掉了这个后端（SyncBackends 关监听并踢人）
//	"replaced"        同名执行端重连，新隧道顶替旧隧道
//	"relay-close"     进程退出/整体关闭
//
// 这些都不代表执行端死了，必须归到计划类，否则一次运维停 group 会让
// sched 把所有执行端标死并停绑，直到它们重新注册——那是比原问题更大的故障。
func classifyDisconnect(err error, closedBy string) (kind, reason string) {
	if closedBy != "" {
		return DisconnectPlanned, "planned: relay closed tunnel (" + closedBy + ")"
	}
	if err == nil {
		// 隧道关了却没记下原因：无法区分，按异常处理（保守：宁可多标一次死，
		// 重新注册即清除），reason 里写明“原因未知”。
		return DisconnectAbnormal, "abnormal: tunnel closed without error (unknown cause)"
	}
	if errors.Is(err, tunnel.ErrClosed) {
		// 本端 Close()：调用方漏标 closedBy，仍按计划类处理（relay 主动关闭
		// 绝不等于执行端死亡）。
		return DisconnectPlanned, "planned: relay closed tunnel"
	}

	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		switch ce.Code {
		case websocket.CloseNormalClosure, websocket.CloseGoingAway:
			return DisconnectPlanned, "planned: peer normal closure " + strconv.Itoa(ce.Code) + detail(ce.Text)
		case websocket.CloseNoStatusReceived:
			return DisconnectPlanned, "planned: peer closed without status frame"
		case websocket.CloseAbnormalClosure:
			return DisconnectAbnormal, "abnormal: 1006 abnormal closure" + detail(ce.Text)
		default:
			return DisconnectAbnormal, "abnormal: close " + strconv.Itoa(ce.Code) + detail(ce.Text)
		}
	}

	s := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		strings.Contains(s, "unexpected eof"):
		return DisconnectAbnormal, "abnormal: unexpected EOF"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return DisconnectAbnormal, "abnormal: read/write timeout (" + err.Error() + ")"
	}
	switch {
	case strings.Contains(s, "i/o timeout"),
		strings.Contains(s, "deadline exceeded"),
		strings.Contains(s, "timed out"):
		return DisconnectAbnormal, "abnormal: read/write timeout (" + err.Error() + ")"
	case strings.Contains(s, "connection reset"),
		strings.Contains(s, "broken pipe"),
		strings.Contains(s, "connection refused"),
		strings.Contains(s, "connection abort"):
		return DisconnectAbnormal, "abnormal: connection reset (" + err.Error() + ")"
	}
	return DisconnectAbnormal, "abnormal: " + err.Error()
}

func detail(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return " (" + text + ")"
}

// markExecutorDead 在内存态标死并落盘；失败只记日志（不能因为一个状态
// 文件写不进去就让 relay 的注册/转发路径失败）。
func (s *Server) markExecutorDead(name, reason string, since time.Time) {
	now := time.Now()
	info := DeadInfo{Name: name, DeadAt: now, Reason: reason, Uptime: now.Sub(since)}
	s.mu.Lock()
	if s.dead == nil {
		s.dead = map[string]DeadInfo{}
	}
	s.dead[name] = info
	s.mu.Unlock()
	if sink := s.cfg.DeathSink; sink != nil {
		if err := sink.MarkDead(name, now, reason, info.Uptime); err != nil {
			s.cfg.Logf("DEATH-SIGNAL name=%s 落盘失败（内存态仍生效）：%v", name, err)
			return
		}
	}
	s.cfg.Logf("DEATH-SIGNAL name=%s dead_at=%s reason=%q uptime=%s（sched 停绑 / 消费者探活短路）",
		name, now.UTC().Format(time.RFC3339), reason, info.Uptime.Round(time.Second))
}

// clearExecutorDead 清除死亡标记（重新注册成功），返回之前是否标死。
func (s *Server) clearExecutorDead(name string) bool {
	s.mu.Lock()
	_, inMem := s.dead[name]
	delete(s.dead, name)
	s.mu.Unlock()
	was := inMem
	if sink := s.cfg.DeathSink; sink != nil {
		if prev, err := sink.ClearDead(name); err != nil {
			s.cfg.Logf("DEATH-SIGNAL name=%s 清除标记失败：%v", name, err)
		} else if prev {
			was = true
		}
	}
	return was
}

// DeadExecutors 返回内存里的死亡快照（按名字排序）。
func (s *Server) DeadExecutors() []DeadView {
	now := time.Now()
	s.mu.RLock()
	out := make([]DeadView, 0, len(s.dead))
	for _, d := range s.dead {
		out = append(out, DeadView{
			Name: d.Name, DeadAt: d.DeadAt.UTC().Format(time.RFC3339),
			Reason: d.Reason, UptimeS: int64(d.Uptime / time.Second),
			AgeS: int64(now.Sub(d.DeadAt) / time.Second),
		})
	}
	s.mu.RUnlock()
	sortByName(out)
	return out
}

// seedDead 从持久化标记恢复内存态（relay 重启后 /v1/agents 仍能报告死亡，
// 直到执行端重新注册或标记超过 execstate.StaleAfter 被消费者忽略）。
func (s *Server) seedDead(marks map[string]execstate.Mark) {
	if len(marks) == 0 {
		return
	}
	s.mu.Lock()
	if s.dead == nil {
		s.dead = map[string]DeadInfo{}
	}
	for name, m := range marks {
		at := m.Time()
		if at.IsZero() {
			continue
		}
		if time.Since(at) > execstate.StaleAfter {
			continue // 陈旧标记不再复活（等重新注册或消费者探活兜底）
		}
		s.dead[name] = DeadInfo{Name: name, DeadAt: at, Reason: m.Reason,
			Uptime: time.Duration(m.UptimeS) * time.Second}
	}
	s.mu.Unlock()
}

func sortByName(v []DeadView) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j].Name < v[j-1].Name; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// seedDeadFromSink 在构造时从持久化标记恢复内存态（可选能力：
// execstate.Reporter 实现了 Dead()；其它 Sink 不要求）。
func (s *Server) seedDeadFromSink() {
	type deadLister interface {
		Dead() map[string]execstate.Mark
	}
	if ds, ok := s.cfg.DeathSink.(deadLister); ok {
		s.seedDead(ds.Dead())
	}
}
