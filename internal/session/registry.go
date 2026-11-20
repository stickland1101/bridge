package session

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Session 是会话的一等公民表示（见设计文档 §8）。
type Session struct {
	ID           string
	State        State
	Backend      string
	Cwd          string
	Argv         []string
	PID          int
	ResumeToken  string
	LastSeen     uint64
	Replay       *ReplayBuffer
	CreatedAt    time.Time
	LastActiveAt time.Time
	DetachAt     time.Time
	Attachments  int // 当前附件数；0 表示无 client 连接
}

// NewSession 创建一个处于 NEW 状态的会话，附带重放缓冲。
func NewSession(id, backend, cwd string, argv []string, replayCap int) *Session {
	now := time.Now()
	return &Session{
		ID:           id,
		State:        StateNew,
		Backend:      backend,
		Cwd:          cwd,
		Argv:         append([]string(nil), argv...),
		Replay:       NewReplayBuffer(replayCap),
		CreatedAt:    now,
		LastActiveAt: now,
	}
}

// Transition 按状态机校验后转换；非法转换返回错误且不改状态。
func (s *Session) Transition(to State) error {
	if !CanTransition(s.State, to) {
		return ErrInvalidTransition{From: s.State, To: to}
	}
	s.State = to
	switch to {
	case StateSuspended:
		s.DetachAt = time.Now()
		s.Attachments = 0
	case StateActive:
		s.Attachments = 1
		s.DetachAt = time.Time{}
		s.LastActiveAt = time.Now()
	}
	return nil
}

// Registry 是线程安全的会话注册表。
type Registry struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	max      int // 最大 ACTIVE 会话数；<=0 表示不限
}

// NewRegistry 创建注册表。max<=0 不限容量。
func NewRegistry(max int) *Registry {
	return &Registry{sessions: make(map[string]*Session), max: max}
}

// Add 注册会话（须处于 NEW）。
func (r *Registry) Add(s *Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sessions[s.ID]; exists {
		return fmt.Errorf("session: 重复 id %s", s.ID)
	}
	r.sessions[s.ID] = s
	return nil
}

// Get 返回会话指针；不存在返回 nil。
func (r *Registry) Get(id string) *Session {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sessions[id]
}

// Remove 删除会话。
func (r *Registry) Remove(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, id)
}

// ActiveCount 统计 ACTIVE 会话数（占槽位者）。
func (r *Registry) ActiveCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := 0
	for _, s := range r.sessions {
		if s.State == StateActive {
			n++
		}
	}
	return n
}

// HasCapacity 是否还能接纳一个新的 ACTIVE 会话。
// SUSPENDED/QUEUED/FALLBACK 均不占 ACTIVE 槽位（借鉴 Slurm：挂起释放资源）。
func (r *Registry) HasCapacity() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.max <= 0 {
		return true
	}
	n := 0
	for _, s := range r.sessions {
		if s.State == StateActive {
			n++
		}
	}
	return n < r.max
}

// List 按创建时间排序返回所有会话快照（副本，避免外部改内部状态）。
func (r *Registry) List() []Session {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// ByState 返回指定状态的会话数。
func (r *Registry) ByState(st State) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := 0
	for _, s := range r.sessions {
		if s.State == st {
			n++
		}
	}
	return n
}
