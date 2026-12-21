// Package taskqueue 是 `bridge exec -wait` 的跨进程 FIFO 票据队列。
//
// 之前的 -wait 只是每个进程各自每 2s 重试预检，多个等待者会一起抢同一个
// 刚释放的槽位，既不公平也不可解释。这里把“谁先到”记到一个 0600 的 JSON
// 文件里，用 flock 串行化：
//
//	Enqueue  → 追加票据（同 trace 幂等）
//	Refresh  → 清掉 PID 已死/启动时间不匹配/已过 deadline 的票据
//	Head     → 我是队首吗？以及前面还有几个
//	Leave    → 拿到槽位/放弃时移除
//
// 排序：Priority 降序 → EnqueuedAt 升序（同优先级先到先得）。
//
// 队列只决定“谁可以先跑预检”，不改变预检本身的准入规则。票据的 PID +
// starttime 用来防止 PID 复用；崩溃的等待者由下一个 Head/Refresh 回收。
package taskqueue

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// DefaultPath 返回票据文件路径（BRIDGE_QUEUE 可覆盖）。
func DefaultPath() string {
	if v := os.Getenv("BRIDGE_QUEUE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/var/lib/bridge/exec-queue.json"
	}
	return filepath.Join(home, ".local", "state", "bridge", "exec-queue.json")
}

// Ticket 是一个等待者。
type Ticket struct {
	ID         string `json:"id"` // trace
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	EnqueuedAt int64  `json:"enqueued_at"` // unix ms
	EstMB      int64  `json:"est_mb,omitempty"`
	Want       string `json:"want,omitempty"`
	Agent      string `json:"agent,omitempty"`
	// Priority 越大越先跑；同优先级按 EnqueuedAt（先到先得）。
	Priority int `json:"priority,omitempty"`
	// DeadlineMS 是绝对 unix 毫秒；超过后票据被回收（调用方也应停止等待）。
	DeadlineMS int64 `json:"deadline_ms,omitempty"`
	// Phase 分段：waiting_token（排队等槽/令牌，尚无 agent 进程）→ exec（已拿到槽位执行）。
	// 空的旧票据按 waiting_token 处理。
	Phase string `json:"phase,omitempty"`
}

const (
	PhaseWaitingToken = "waiting_token"
	PhaseExec         = "exec"
)

type fileFormat struct {
	Version int      `json:"version"`
	Updated int64    `json:"updated"`
	Waiters []Ticket `json:"waiters"`
}

// Store 是队列文件。零值不可用；用 Open。
type Store struct {
	path string
}

// Open 返回队列；path 为空时用 DefaultPath。
func Open(path string) *Store {
	if path == "" {
		path = DefaultPath()
	}
	return &Store{path: path}
}

// Path 返回文件路径。
func (s *Store) Path() string { return s.path }

// Enqueue 追加票据；同 ID 已存在时更新 PID 信息但保留原排队位置。
func (s *Store) Enqueue(t Ticket) (Ticket, error) {
	if t.ID == "" {
		return Ticket{}, errors.New("taskqueue: 缺少 ticket id")
	}
	if t.PID <= 0 {
		t.PID = os.Getpid()
		t.StartTicks = SelfStartTicks()
	}
	if t.EnqueuedAt <= 0 {
		t.EnqueuedAt = time.Now().UnixMilli()
	}
	if t.Phase == "" {
		t.Phase = PhaseWaitingToken
	}
	var out Ticket
	err := s.update(func(f *fileFormat) error {
		for i := range f.Waiters {
			if f.Waiters[i].ID == t.ID {
				// 队首位置不变：只刷新 PID/启动时间，避免重复 enqueue 插队。
				f.Waiters[i].PID = t.PID
				f.Waiters[i].StartTicks = t.StartTicks
				if t.EstMB != 0 {
					f.Waiters[i].EstMB = t.EstMB
				}
				if t.Want != "" {
					f.Waiters[i].Want = t.Want
				}
				if t.Priority != 0 {
					f.Waiters[i].Priority = t.Priority
				}
				if t.DeadlineMS != 0 {
					f.Waiters[i].DeadlineMS = t.DeadlineMS
				}
				if t.Phase != "" {
					f.Waiters[i].Phase = t.Phase
				}
				out = f.Waiters[i]
				return nil
			}
		}
		f.Waiters = append(f.Waiters, t)
		out = t
		return nil
	})
	return out, err
}

// Head 返回当前票据的位置（0=队首）和队列长度。会回收死票据/过期票据，
// 但队列没有可回收项时走纯读快路径：不取写锁、不创建 .lock、不写文件。
func (s *Store) Head(id string) (head bool, pos, total int, err error) {
	if s.path == "" {
		return false, -1, 0, errors.New("taskqueue: 未配置路径")
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, -1, 0, fmt.Errorf("ticket %q 不在队列中", id)
		}
		return false, -1, 0, err
	}
	var f fileFormat
	if err := json.Unmarshal(raw, &f); err != nil || f.Version != 1 || f.Waiters == nil {
		// 与旧路径一致：损坏文件按空队列处理，Head 找不到票据且不写回。
		return false, -1, 0, fmt.Errorf("ticket %q 不在队列中", id)
	}
	now := time.Now()
	reaped := reap(append([]Ticket(nil), f.Waiters...), now)
	sortTickets(reaped)
	if len(reaped) == len(f.Waiters) {
		return locateTicket(reaped, id)
	}

	// 确有可回收项：在 flock 内重新加载并只在实际发生变化时写回。
	var resHead bool
	var resPos, resTotal int
	var resErr error
	err = s.updateChanged(func(g *fileFormat) (bool, error) {
		before := len(g.Waiters)
		g.Waiters = reap(g.Waiters, now)
		sortTickets(g.Waiters)
		resHead, resPos, resTotal, resErr = locateTicket(g.Waiters, id)
		return len(g.Waiters) != before, nil
	})
	if err != nil {
		return false, -1, 0, err
	}
	if resErr != nil {
		return false, -1, 0, resErr
	}
	return resHead, resPos, resTotal, nil
}

func locateTicket(waiters []Ticket, id string) (head bool, pos, total int, err error) {
	pos = -1
	total = len(waiters)
	for i := range waiters {
		if waiters[i].ID == id {
			pos = i
			head = i == 0
			return head, pos, total, nil
		}
	}
	return false, -1, total, fmt.Errorf("ticket %q 不在队列中", id)
}

// Leave 移除票据；不存在视为成功。
// SetPhase 更新票据分段（waiting_token → exec）；eq 不存在时返回 nil。
func (s *Store) SetPhase(id, phase string) error {
	return s.updateChanged(func(f *fileFormat) (bool, error) {
		for i := range f.Waiters {
			if f.Waiters[i].ID == id {
				if f.Waiters[i].Phase == phase {
					return false, nil
				}
				f.Waiters[i].Phase = phase
				return true, nil
			}
		}
		return false, nil
	})
}

// WaitingTokenSet 返回仍存活且处于 waiting_token 分段的票据 ID 集合。
// 僵尸/过期票据不进入集合，供回收器豁免"排队中尚无 agent 进程"的连接。
func (s *Store) WaitingTokenSet() map[string]bool {
	out := map[string]bool{}
	apps, err := s.Snapshot()
	if err != nil {
		return out
	}
	nowMS := time.Now().UnixMilli()
	for _, t := range apps {
		if t.Phase == PhaseExec {
			continue
		}
		if t.DeadlineMS > 0 && nowMS > t.DeadlineMS {
			continue
		}
		if !PIDAlive(t.PID, t.StartTicks) {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(t.ID))] = true
	}
	return out
}

func (s *Store) Leave(id string) error {
	return s.update(func(f *fileFormat) error {
		out := f.Waiters[:0]
		for _, w := range f.Waiters {
			if w.ID != id {
				out = append(out, w)
			}
		}
		f.Waiters = out
		return nil
	})
}

// Snapshot reads the last published queue. Writers publish by atomic rename,
// so it needs no lockfile, and must not reap tickets using the reader's PID
// namespace. Only Head (the scheduler path) reaps dead/expired tickets.
// An initialized empty queue is [], not a missing file or a decode error.
func (s *Store) Snapshot() ([]Ticket, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("taskqueue: decode snapshot: %w", err)
	}
	if f.Version != 1 || f.Waiters == nil {
		return nil, errors.New("taskqueue: invalid snapshot version or missing waiters array")
	}
	for _, t := range f.Waiters {
		if t.ID == "" || t.PID <= 0 || t.EnqueuedAt <= 0 {
			return nil, errors.New("taskqueue: invalid ticket in snapshot")
		}
	}
	sortTickets(f.Waiters)
	return f.Waiters, nil
}

// reap 清掉 PID 已死/starttime 不匹配的票据；超过 24h 的也清掉，防止
// 极端情况下 PID+starttime 仍匹配的僵尸票据永久阻塞队列。
func reap(list []Ticket, now time.Time) []Ticket {
	out := list[:0]
	nowMS := now.UnixMilli()
	for _, t := range list {
		if nowMS-t.EnqueuedAt > 24*3600*1000 {
			continue
		}
		if t.DeadlineMS > 0 && nowMS > t.DeadlineMS {
			continue // 调用方已经超时退出，票据不应继续挡后面的人
		}
		if !PIDAlive(t.PID, t.StartTicks) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// sortTickets 按 priority 降序、EnqueuedAt 升序、ID 字典序稳定排序。
func sortTickets(list []Ticket) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority > list[j].Priority
		}
		if list[i].EnqueuedAt != list[j].EnqueuedAt {
			return list[i].EnqueuedAt < list[j].EnqueuedAt
		}
		return list[i].ID < list[j].ID
	})
}

func (s *Store) update(fn func(*fileFormat) error) error {
	return s.updateChanged(func(f *fileFormat) (bool, error) {
		return true, fn(f)
	})
}

func (s *Store) updateChanged(fn func(*fileFormat) (bool, error)) error {
	if s.path == "" {
		return errors.New("taskqueue: 未配置路径")
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := fslock.Lock(lock, true); err != nil {
		return err
	}
	defer fslock.Unlock(lock)

	f := fileFormat{Version: 1}
	if raw, err := os.ReadFile(s.path); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &f); err != nil {
			// 损坏文件按空队列重建：队列坏了不能让所有任务起不来。
			f = fileFormat{Version: 1}
		}
	}
	if f.Waiters == nil {
		f.Waiters = []Ticket{}
	}
	changed, err := fn(&f)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	sortTickets(f.Waiters)
	f.Version = 1
	f.Updated = time.Now().UnixMilli()
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".exec-queue-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}

// SelfStartTicks 返回当前进程的 /proc/<pid>/stat starttime。
func SelfStartTicks() uint64 {
	t, _ := ProcStartTicks(os.Getpid())
	return t
}

// PIDAlive 判断 pid 是否仍存活且 starttime 匹配。ticks=0 时只检查存活。
func PIDAlive(pid int, ticks uint64) bool {
	if pid <= 0 {
		return false
	}
	cur, ok := ProcStartTicks(pid)
	if !ok {
		return false
	}
	return ticks == 0 || cur == ticks
}

// ProcStartTicks 读取 /proc/<pid>/stat 的 starttime（第 22 个字段）。
func ProcStartTicks(pid int) (uint64, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	s := string(raw)
	// comm 可能包含空格/括号，从最后一个 ')' 之后开始切字段。
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return 0, false
	}
	fields := strings.Fields(s[i+2:])
	// fields[0] 是 state（总第 3 字段）；starttime 是总第 22 字段 → fields[19]。
	if len(fields) < 20 {
		return 0, false
	}
	v, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
