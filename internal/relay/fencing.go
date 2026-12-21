package relay

// 本文件是阶段 3 的注册 fencing 状态机。
//
// 背景（4598）：同名高频重注册会把健康隧道顶掉，旧持有者的在途 DISCONNECT /
// 流操作反过来杀掉新隧道的会话。这里给每次成功注册分配一对
// (generation, token)：generation 进程内全局单调，token 每次随机。
// 所有会改变注册归属的操作（关闭隧道、注销名字、转发流）都必须带上这对值，
// relay 在 s.mu 下原子比对，不匹配就拒绝——旧持有者再也写不回当前状态。
//
// 与阶段 2（internal/tunnel）正交：这里不碰隧道内部，只管归属与准入。

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/auth"
)

// DefaultRegisterDedupeWindow 是注册幂等键的默认去重窗口（NATS 模式）。
// 2 分钟足够覆盖重连风暴，又不会把真正的重新注册压掉。
const DefaultRegisterDedupeWindow = 2 * time.Minute

// fence 是一次注册的持有凭证。generation 单调、token 随机，两者同时匹配才算
// 当前持有者；只有 generation 没有 token 时，旧持有者仍可猜到数值顶替。
type fence struct {
	generation uint64
	token      string
}

func (f fence) equal(o fence) bool {
	return f.generation != 0 && f.token != "" && f.generation == o.generation && f.token == o.token
}

func (f fence) String() string {
	return fmt.Sprintf("gen=%d token=%s", f.generation, f.token)
}

// newFence 分配下一对 fencing 值。generation 由 Server 的原子计数器给出，
// token 复用 auth.NewNonce（16 字节 crypto/rand 的 hex），不引入新随机源。
func (s *Server) newFence() (fence, error) {
	token, err := auth.NewNonce()
	if err != nil {
		return fence{}, err
	}
	return fence{generation: s.nextGeneration.Add(1), token: token}, nil
}

// regRecord 是某个后端名最近一次被接受注册的幂等记录。
type regRecord struct {
	idKey      string    // NATS 风格幂等键（空 = 老执行端，不参与去重）
	runID      string    // frp 风格实例身份
	lease      string    // 该次注册绑定的租约标识
	generation uint64    // 该次注册的 fencing generation
	at         time.Time // 接受时间（去重窗口起点）
}

// registerDecision 是注册准入结果。admitRegister 在 s.mu 下产出，调用方据此
// 决定回 ack 还是拒绝；真正的提交在 ack 写完后由 commitRegister 原子完成。
type registerDecision struct {
	action string // "accept" / "dedupe" / "noop" / "reject-id"
	reason string // 拒绝/去重原因（日志与 BackendStatus.Reject）
	gen    uint64 // 去重/无操作时应回给客户端的当前 generation
	old    *agent // 被顶替的旧 agent（accept 时有值）
	prev   regRecord
}

const (
	registerAccept = "accept"
	registerDedupe = "dedupe"
	registerNoop   = "noop"
	registerReject = "reject-id"
)

// admitRegister 在 s.mu 下完成注册准入的原子判定与提交。
//
// 顺序（identity = runID 或 idKey 非空，老执行端两者都空时走 legacy 顶替）：
//  1. 幂等键命中 + 2 分钟窗口 + 当前仍有持有者 → dedupe（无操作，ack 带 dedupe=1）。
//  2. 不同 runID 想占健康隧道的名字 → 拒绝（frp：实例不同不得顶替）。
//  3. 同 runID 在健康隧道上重注册 → noop（zrok：健康隧道不动，ack 带 noop=1）。
//  4. 其余情况（旧隧道已死/无持有者/legacy 注册）→ 接受，分配新 fence。
//
// 第 1、2、3 条都要求 old != nil：隧道已死时同一个幂等键也必须能重新注册，
// 否则 2 分钟去重窗口会把故障恢复挡在门外。
func (s *Server) admitRegister(name, runID, idKey, lease string, now time.Time, f fence) registerDecision {
	s.mu.Lock()
	defer s.mu.Unlock()

	old := s.agents[name]
	prev := s.regs[name]
	identity := runID != "" || idKey != ""
	identityOn := identity && old != nil
	// 租约轮换：新 lease 已通过校验，与旧注册绑定的 lease 不同。此时旧注册
	// 的身份不再具有约束力，必须放行新 lease 接管（不能被不同 runID 拒绝或
	// 同 runID 的 healthy noop 挡在门外）。
	leaseSwitch := s.cfg.RequireLease && lease != "" && old != nil && old.lease != lease

	if !leaseSwitch {
		if identityOn && idKey != "" && prev.idKey == idKey && now.Sub(prev.at) < s.dedupeWindow() {
			return registerDecision{action: "dedupe", gen: prev.generation}
		}
		if identity && old != nil && old.runID != "" && runID != "" && old.runID != runID && agentHealthy(old) {
			return registerDecision{action: registerReject, gen: old.fence.generation, reason: "实例身份不符：名字已由另一 runID 持有"}
		}
		if identityOn && old.runID == runID && agentHealthy(old) {
			return registerDecision{action: registerNoop, gen: old.fence.generation}
		}
	}

	return registerDecision{action: registerAccept, gen: f.generation, old: old, prev: prev}
}

// commitRegister 在 ack 写完后把新 agent 原子挂进 agents 表。并发注册时若
// 已有更大 generation 的持有者抢先提交，本次提交被拒（旧写回不得覆盖新状态）。
// relay 正在关闭（Close 已置位）时同样拒绝：Close 已经把 agents 表清空了，
// 晚到的提交不能再挂进来（否则它的处理器会阻塞在 mux.Done 上）。
func (s *Server) commitRegister(name, runID, idKey string, now time.Time, f fence, ag *agent) (*agent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing.Load() {
		return nil, false
	}
	if cur := s.agents[name]; cur != nil && cur.fence.generation >= f.generation {
		s.cfg.Logf("FENCE-REJECT op=register name=%s %s current_gen=%d", name, f.String(), cur.fence.generation)
		return cur, false
	}
	old := s.agents[name]
	if old != nil {
		old.retiring.Store(true)
		// 旧隧道还在 drain：记进 detached，Close 时要能一起收掉。
		if s.detached == nil {
			s.detached = make(map[*agent]struct{})
		}
		s.detached[old] = struct{}{}
	}
	s.agents[name] = ag
	s.regs[name] = regRecord{idKey: idKey, runID: runID, lease: ag.lease, generation: f.generation, at: now}
	delete(s.rejects, name)
	return old, true
}

// dedupeWindow 返回配置的去重窗口；<=0 时用 2 分钟默认值。
func (s *Server) dedupeWindow() time.Duration {
	if s.cfg.RegisterDedupeWindow > 0 {
		return s.cfg.RegisterDedupeWindow
	}
	return DefaultRegisterDedupeWindow
}

// agentRunID 返回当前持有者的实例身份（只用于拒绝日志）。
func (s *Server) agentRunID(name string) string {
	s.mu.RLock()
	ag := s.agents[name]
	s.mu.RUnlock()
	if ag == nil {
		return ""
	}
	return ag.runID
}

// agentHealthy 报告 agent 的隧道还在运行。nil mux（单测占位）按不健康处理，
// 避免测试里的伪 agent 误判为“活跃持有者”。
func agentHealthy(ag *agent) bool {
	return ag != nil && ag.mux != nil && ag.mux.Err() == nil
}

// Fence 返回 name 当前持有者的 (generation, token)。ok=false 表示没有持有者。
// 只读快照：调用方拿到的值用于随后 CloseTunnel/Unregister/OpenStream 的比对。
func (s *Server) Fence(name string) (generation uint64, token string, ok bool) {
	s.mu.RLock()
	ag := s.agents[name]
	s.mu.RUnlock()
	if ag == nil {
		return 0, "", false
	}
	return ag.fence.generation, ag.fence.token, true
}

// fenceMatches 在 s.mu 下原子比对 name 的当前持有者凭证。
func (s *Server) fenceMatches(name string, f fence) (*agent, bool) {
	s.mu.RLock()
	ag := s.agents[name]
	s.mu.RUnlock()
	if ag == nil || !ag.fence.equal(f) {
		return ag, false
	}
	return ag, true
}

// fenceRejectLogWindow 是 FENCE-REJECT 的抑制窗口。旧持有者/旧凭证可能
// 每 5 秒重试一次，不限频时 12 小时能刷出 3 万多行（问题清单 #48）。
// 5 分钟窗口让首条真故障立即留痕，之后按窗口汇总“此前 N 次未记录”，
// 既保可见性又把持续重试压到每后端每窗口最多一行。
//
// 是变量而非常量，测试用短窗口验证抑制与计数语义。用 atomic 保存
// （同 relay.go 的 streamDropLogWindow），避免测试赋值与日志 goroutine 读取的竞争。
var fenceRejectLogWindowNanos atomic.Int64

func fenceRejectLogWindow() time.Duration {
	return time.Duration(fenceRejectLogWindowNanos.Load())
}

func setFenceRejectLogWindow(d time.Duration) {
	fenceRejectLogWindowNanos.Store(int64(d))
}

// fenceReject 记一条写回被拒日志，便于事后核对旧持有者是否还在尝试接管。
//
// 按 (op,name) 限频：首条立即记，窗口内只累加 skipped，下一次放行时把
// “此前 N 次未记录”带出来——与 logEmpty 的 rateLog 语义一致。op 参与键是
// 为了不把 close/unregister 这类罕见真错误藏在 forward 噪音后面；注册准入
// 路径（commitRegister 的 op=register）不走这里，仍逐条记录。
func (s *Server) fenceReject(op, name string, f fence) {
	v, _ := s.fenceRejectLog.LoadOrStore(op+"\x00"+name, &rateLog{})
	rl := v.(*rateLog)
	ok, note := rl.allow(time.Now().Unix(), fenceRejectLogWindow())
	if !ok {
		return
	}
	cur, _, hasHolder := s.Fence(name)
	current := fmt.Sprintf("gen=%d", cur)
	if !hasHolder {
		current = "none"
	}
	s.cfg.Logf("FENCE-REJECT op=%s name=%s %s current=%s%s", op, name, f.String(), current, note)
}

// CloseTunnel 只有持有当前 (generation, token) 的一方可以关闭隧道。
// 旧持有者调用返回 false 且不会动当前隧道（compare-and-close）。
func (s *Server) CloseTunnel(name, token string, generation uint64) bool {
	f := fence{generation: generation, token: token}
	ag, ok := s.fenceMatches(name, f)
	if !ok {
		s.fenceReject("close", name, f)
		return false
	}
	s.mu.Lock()
	if s.agents[name] != ag || !ag.fence.equal(f) {
		s.mu.Unlock()
		s.fenceReject("close", name, f)
		return false
	}
	if ag.closed == "" {
		ag.closed = "fenced-close"
	}
	s.mu.Unlock()
	ag.mux.Close()
	s.cfg.Logf("FENCE-OK op=close name=%s %s", name, f.String())
	return true
}

// Unregister 只有持有当前 (generation, token) 的一方可以注销名字。
// 注销是 compare-and-delete：匹配才摘 map、关隧道并清掉幂等记录。
func (s *Server) Unregister(name, token string, generation uint64) bool {
	f := fence{generation: generation, token: token}
	ag, ok := s.fenceMatches(name, f)
	if !ok {
		s.fenceReject("unregister", name, f)
		return false
	}
	s.mu.Lock()
	if s.agents[name] != ag || !ag.fence.equal(f) {
		s.mu.Unlock()
		s.fenceReject("unregister", name, f)
		return false
	}
	delete(s.agents, name)
	delete(s.regs, name)
	if ag.closed == "" {
		ag.closed = "unregistered"
	}
	s.mu.Unlock()
	ag.mux.Close()
	s.cfg.Logf("FENCE-OK op=unregister name=%s %s", name, f.String())
	return true
}

// agentForFence 是转发流的准入：控制面连接到达时带上当时快照到的 fence。
// empty=true 表示当前没有任何执行端挂载（调用方按“空载”快速拒绝，不记
// FENCE-REJECT）：探活方每 5 秒打一次空载端口并不是 fencing 冲突，逐条记
// FENCE-REJECT 正是问题清单 #48 的主要噪音源。
//
// 只有“当前确有持有者、但来者拿的是非零且不匹配的旧凭证”才算真正的
// stale forward，仍记 FENCE-REJECT。fence 为零表示 accept 时还没有持有者
// （随后执行端恰好注册上来），此时采用当前持有者，避免把注册竞态误报成
// 旧持有者写回——与“有执行端就转发”的语义一致。
func (s *Server) agentForFence(name string, f fence) (ag *agent, empty bool) {
	s.mu.RLock()
	cur := s.agents[name]
	s.mu.RUnlock()
	if cur == nil {
		return nil, true
	}
	if f.generation == 0 || cur.fence.equal(f) {
		return cur, false
	}
	s.fenceReject("forward", name, f)
	return nil, false
}

// closeDetached 关闭已从 agents 表摘下的 agent（顶替 drain、后端删除、
// group 停用、进程退出）。这些是 relay 自己发起的计划内动作，不再做 fence
// 比对——比对只针对“外部旧持有者写回当前状态”。
func (s *Server) closeDetached(ag *agent, reason string) {
	if ag == nil {
		return
	}
	s.mu.Lock()
	if ag.closed == "" {
		ag.closed = reason
	}
	s.mu.Unlock()
	ag.mux.Close()
}
