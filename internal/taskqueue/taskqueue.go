// Package taskqueue 是 `bridge exec -wait` 的跨进程 FIFO 票据队列。
//
// 之前的 -wait 只是每个进程各自每 2s 重试预检，多个等待者会一起抢同一个
// 刚释放的槽位，既不公平也不可解释。这里把“谁先到”记到一个 0600 的 JSON
// 文件里，用 flock 串行化：
//
//	Enqueue    → 追加票据（同 trace 幂等；换所有者时 epoch 递增）
//	Head       → 我是队首吗？以及前面还有几个（无变化时不写回）
//	HeadOwned  → 同上，并校验 pid/epoch 所有权，旧所有者会得到 ErrOwnershipLost
//	Leave      → 拿到槽位/放弃时移除（兼容旧调用）
//	LeaveOwned → 只移除仍归本票据所有的条目，旧所有者不能删掉新票据
//
// 排序：Priority 降序 → EnqueuedAt 升序（同优先级先到先得）。
//
// 队列只决定“谁可以先跑预检”，不改变预检本身的准入规则。票据的 PID +
// starttime + PID namespace 用来防止 PID 复用和跨 PID namespace 误回收；
// 崩溃的等待者由下一次 Head 回收。只有在票据属于当前 PID namespace 时才
// 用本地 /proc 判定死亡，其他 namespace 的票据只按显式 deadline/24h 兜底。
// 纯读者用 Snapshot，不拿锁也不写文件。
package taskqueue

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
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

// ErrNotFound 表示票据不在队列中（或已超时被回收）。
var ErrNotFound = errors.New("taskqueue: ticket 不在队列中")

// ErrOwnershipLost 表示同 trace 已被新的所有者/epoch 接管，或凭据已过期。
var ErrOwnershipLost = errors.New("taskqueue: ticket 所有权已失效")

// Ticket 是一个等待者。
type Ticket struct {
	ID         string `json:"id"` // trace
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	// PIDNS 是写入进程看到的 /proc/self/ns/pid inode；0 表示旧版本未记录。
	// 不同 PID namespace 里的本地 /proc 不能互相判定存活。
	PIDNS uint64 `json:"pidns,omitempty"`
	// Owner + Epoch 是同一个 trace 的所有权栅栏：每次所有权转移 Epoch 递增，
	// 旧所有者的 HeadOwned/LeaveOwned/Enqueue 都会被拒绝，不会误删新票据。
	Owner      string `json:"owner,omitempty"`
	Epoch      int64  `json:"epoch,omitempty"`
	EnqueuedAt int64  `json:"enqueued_at"` // unix ms
	EstMB      int64  `json:"est_mb,omitempty"`
	Want       string `json:"want,omitempty"`
	Agent      string `json:"agent,omitempty"`
	// Priority 越大越先跑；同优先级按 EnqueuedAt（先到先得）。
	Priority int `json:"priority,omitempty"`
	// DeadlineMS 是绝对 unix 毫秒；超过后票据被回收（调用方也应停止等待）。
	DeadlineMS int64 `json:"deadline_ms,omitempty"`
}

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

// Enqueue 追加票据；同 ID 且同一所有者时保持原排队位置并刷新元数据。
// 同 ID 被不同进程（或不同 PID namespace）重新入队时，所有权转移且 Epoch
// 递增；持有旧票据的进程之后用旧 Ticket 调用 HeadOwned/LeaveOwned 会失败。
func (s *Store) Enqueue(t Ticket) (Ticket, error) {
	if t.ID == "" {
		return Ticket{}, errors.New("taskqueue: 缺少 ticket id")
	}
	if t.PID <= 0 {
		t.PID = os.Getpid()
		t.StartTicks = SelfStartTicks()
	}
	if t.PIDNS == 0 {
		t.PIDNS = SelfPIDNS()
	}
	if t.EnqueuedAt <= 0 {
		t.EnqueuedAt = time.Now().UnixMilli()
	}
	var out Ticket
	err := s.mutate(func(f *fileFormat, existed, corrupt bool) (bool, error) {
		for i := range f.Waiters {
			if f.Waiters[i].ID != t.ID {
				continue
			}
			cur := f.Waiters[i]
			sameOwner := false
			if t.Owner != "" {
				if cur.Owner != "" && (cur.Owner != t.Owner || (t.Epoch != 0 && cur.Epoch != t.Epoch)) {
					return false, fmt.Errorf("%w: %q", ErrOwnershipLost, t.ID)
				}
				if cur.Owner == "" && cur.PID != t.PID {
					return false, fmt.Errorf("%w: %q", ErrOwnershipLost, t.ID)
				}
				sameOwner = true
			} else if t.Epoch != 0 {
				if cur.Epoch != t.Epoch {
					return false, fmt.Errorf("%w: %q", ErrOwnershipLost, t.ID)
				}
				sameOwner = true
			} else if cur.Owner == "" || (cur.PID == t.PID && cur.StartTicks == t.StartTicks && cur.PIDNS == t.PIDNS) {
				sameOwner = true
			}
			if sameOwner {
				// 队首位置不变：只刷新 PID/启动时间，避免重复 enqueue 插队。
				if cur.Owner == "" {
					if t.Owner != "" {
						cur.Owner = t.Owner
					} else {
						cur.Owner = newOwnerToken()
					}
					cur.Epoch = nextEpoch(cur.Epoch)
				}
				cur.PID = t.PID
				cur.StartTicks = t.StartTicks
				if t.PIDNS != 0 {
					cur.PIDNS = t.PIDNS
				}
			} else {
				// 同 trace 的新等待者接管：保留原位置但换所有权并递增 epoch。
				cur.Owner = newOwnerToken()
				cur.Epoch = nextEpoch(cur.Epoch)
				cur.PID = t.PID
				cur.StartTicks = t.StartTicks
				if t.PIDNS != 0 {
					cur.PIDNS = t.PIDNS
				}
			}
			if t.Agent != "" {
				cur.Agent = t.Agent
			}
			if t.EstMB != 0 {
				cur.EstMB = t.EstMB
			}
			if t.Want != "" {
				cur.Want = t.Want
			}
			if t.Priority != 0 {
				cur.Priority = t.Priority
			}
			if t.DeadlineMS != 0 {
				cur.DeadlineMS = t.DeadlineMS
			}
			f.Waiters[i] = cur
			out = cur
			return false, nil
		}
		if t.Owner == "" {
			t.Owner = newOwnerToken()
		}
		if t.Epoch <= 0 {
			t.Epoch = 1
		} else {
			t.Epoch = nextEpoch(t.Epoch)
		}
		f.Waiters = append(f.Waiters, t)
		out = t
		return true, nil
	})
	return out, err
}

// Head 返回当前票据的位置（0=队首）和队列长度。会回收死票据/过期票据；
// 如果没有任何变化则不写队列文件。旧 API 只按 ID 查询，不做所有权校验；
// 等待进程应使用 HeadOwned 传入 Enqueue 返回的 Ticket。
func (s *Store) Head(id string) (head bool, pos, total int, err error) {
	return s.head(Ticket{ID: id}, false)
}

// HeadOwned 与 Head 相同，但要求 t.Owner/Epoch/PID 仍与队列中的票据一致。
// 同 trace 被新进程接管后旧进程会得到 ErrOwnershipLost，而不是继续排队或
// 删除新票据。无变化时是纯读，不产生写事务。
func (s *Store) HeadOwned(t Ticket) (head bool, pos, total int, err error) {
	if t.ID == "" {
		return false, -1, 0, errors.New("taskqueue: 缺少 ticket id")
	}
	return s.head(t, true)
}

func (s *Store) head(t Ticket, owned bool) (head bool, pos, total int, err error) {
	pos = -1
	if s.path == "" {
		return false, -1, 0, errors.New("taskqueue: 未配置路径")
	}
	f, existed, corrupt, err := loadQueueFile(s.path)
	if err != nil {
		return false, -1, 0, err
	}
	if !existed || corrupt {
		return false, -1, 0, fmt.Errorf("%w: %q", ErrNotFound, t.ID)
	}
	if owned {
		idx := findTicket(f.Waiters, t.ID)
		if idx < 0 {
			return false, -1, 0, fmt.Errorf("%w: %q", ErrNotFound, t.ID)
		}
		if err := checkOwnedAt(f.Waiters[idx], t); err != nil {
			return false, -1, 0, err
		}
	}
	// Fast path: read-only observation when there is nothing to reap. This is
	// the common 2s poll of non-head waiters, so it must not rewrite the file.
	reaped := append([]Ticket(nil), f.Waiters...)
	reaped = reap(reaped, time.Now())
	if len(reaped) == len(f.Waiters) {
		sortTickets(reaped)
		return locateTicket(reaped, t, owned)
	}

	// Something is reapable: serialize the actual mutation under flock and
	// re-check, so two processes never both write the same reclamation.
	var resHead bool
	var resPos, resTotal int
	var resErr error
	err = s.mutate(func(lf *fileFormat, existed2, corrupt2 bool) (bool, error) {
		if !existed2 || corrupt2 {
			return false, fmt.Errorf("%w: %q", ErrNotFound, t.ID)
		}
		if owned {
			idx := findTicket(lf.Waiters, t.ID)
			if idx < 0 {
				return false, fmt.Errorf("%w: %q", ErrNotFound, t.ID)
			}
			if err := checkOwnedAt(lf.Waiters[idx], t); err != nil {
				return false, err
			}
		}
		lf.Waiters = reap(lf.Waiters, time.Now())
		sortTickets(lf.Waiters)
		resHead, resPos, resTotal, resErr = locateTicket(lf.Waiters, t, owned)
		// 不强制 changed=true：若另一个进程已抢先完成同一回收，重新加载后
		// 队列已无变化，mutate 的 DeepEqual 检查会跳过第二次写盘。
		return false, nil
	})
	if err != nil {
		return false, -1, 0, err
	}
	return resHead, resPos, resTotal, resErr
}

func findTicket(list []Ticket, id string) int {
	for i := range list {
		if list[i].ID == id {
			return i
		}
	}
	return -1
}

func checkOwnedAt(cur, t Ticket) error {
	if t.Owner != "" {
		if cur.Owner != t.Owner || (t.Epoch != 0 && cur.Epoch != t.Epoch) {
			return fmt.Errorf("%w: %q", ErrOwnershipLost, t.ID)
		}
		return nil
	}
	if t.Epoch != 0 {
		if cur.Epoch != t.Epoch {
			return fmt.Errorf("%w: %q", ErrOwnershipLost, t.ID)
		}
		return nil
	}
	if t.PID != 0 && (cur.PID != t.PID || (t.StartTicks != 0 && cur.StartTicks != t.StartTicks)) {
		return fmt.Errorf("%w: %q", ErrOwnershipLost, t.ID)
	}
	if t.PIDNS != 0 && cur.PIDNS != t.PIDNS {
		return fmt.Errorf("%w: %q", ErrOwnershipLost, t.ID)
	}
	return nil
}

func locateTicket(list []Ticket, t Ticket, owned bool) (head bool, pos, total int, err error) {
	total = len(list)
	for i := range list {
		if list[i].ID != t.ID {
			continue
		}
		if owned {
			if err := checkOwnedAt(list[i], t); err != nil {
				return false, -1, total, err
			}
		}
		return i == 0, i, total, nil
	}
	return false, -1, total, fmt.Errorf("%w: %q", ErrNotFound, t.ID)
}

// Leave 移除票据；不存在视为成功。旧 API 只按 ID 删除，等待进程应使用
// LeaveOwned，避免旧进程误删同 trace 新进程刚入队的票据。
func (s *Store) Leave(id string) error {
	return s.leave(Ticket{ID: id}, false)
}

// LeaveOwned 只移除仍归 t 所有的票据；同 trace 已被接管时返回
// ErrOwnershipLost 且不修改队列。票据已不存在视为成功。
func (s *Store) LeaveOwned(t Ticket) error {
	if t.ID == "" {
		return errors.New("taskqueue: 缺少 ticket id")
	}
	return s.leave(t, true)
}

func (s *Store) leave(t Ticket, owned bool) error {
	if t.ID == "" {
		return errors.New("taskqueue: 缺少 ticket id")
	}
	return s.mutate(func(f *fileFormat, existed, corrupt bool) (bool, error) {
		if existed && !corrupt {
			idx := findTicket(f.Waiters, t.ID)
			if idx < 0 {
				return false, nil
			}
			if owned {
				if err := checkOwnedAt(f.Waiters[idx], t); err != nil {
					return false, err
				}
			}
			f.Waiters = append(f.Waiters[:idx], f.Waiters[idx+1:]...)
			return true, nil
		}
		if owned {
			// 等待进程放弃时发现队列已不存在：不要重新创建空文件。
			return false, nil
		}
		// 兼容旧 CLI 语义：Leave 一个未初始化的队列会建立空队列文件。
		return true, nil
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

// reap 清掉本地 PID namespace 里 PID 已死/starttime 不匹配的票据；
// 其他/未知 namespace 的票据不能拿本进程的 /proc 判定，只按显式 deadline
// 或 24h 兜底，避免跨 namespace 误回收仍然存活的等待者。超过 24h 的也清掉，
// 防止极端情况下僵尸票据永久阻塞队列。
func reap(list []Ticket, now time.Time) []Ticket {
	out := list[:0]
	nowMS := now.UnixMilli()
	selfNS := SelfPIDNS()
	for _, t := range list {
		if nowMS-t.EnqueuedAt > 24*3600*1000 {
			continue
		}
		if t.DeadlineMS > 0 && nowMS > t.DeadlineMS {
			continue // 调用方已经超时退出，票据不应继续挡后面的人
		}
		if selfNS == 0 {
			// 非 Linux：PID 是全局主机 PID 语义，兼容旧 PIDAlive 行为。
			if t.PIDNS == 0 && !PIDAlive(t.PID, t.StartTicks) {
				continue
			}
		} else if t.PIDNS == selfNS && !PIDAlive(t.PID, t.StartTicks) {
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

func loadQueueFile(path string) (f fileFormat, existed bool, corrupt bool, err error) {
	f = fileFormat{Version: 1, Waiters: []Ticket{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return f, false, false, nil
		}
		return f, false, false, err
	}
	existed = true
	if len(strings.TrimSpace(string(raw))) == 0 {
		return f, true, false, nil
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		// 损坏文件按空队列处理；是否重建由具体写操作决定，Head 不因此写盘。
		return fileFormat{Version: 1, Waiters: []Ticket{}}, true, true, nil
	}
	if f.Waiters == nil {
		f.Waiters = []Ticket{}
	}
	return f, true, false, nil
}

func (s *Store) mutate(fn func(f *fileFormat, existed, corrupt bool) (bool, error)) error {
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

	f, existed, corrupt, err := loadQueueFile(s.path)
	if err != nil {
		return err
	}
	old := append([]Ticket(nil), f.Waiters...)
	changed, err := fn(&f, existed, corrupt)
	if err != nil {
		return err
	}
	if f.Waiters == nil {
		f.Waiters = []Ticket{}
	}
	sortTickets(f.Waiters)
	if !changed && reflect.DeepEqual(old, f.Waiters) {
		return nil
	}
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

func nextEpoch(cur int64) int64 {
	if cur < 0 {
		cur = 0
	}
	return cur + 1
}

func newOwnerToken() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("owner-%d-%d", os.Getpid(), time.Now().UnixNano())
}

var (
	pidNSOnce sync.Once
	selfPIDNS uint64
)

// SelfPIDNS 返回当前进程的 PID namespace inode（Linux /proc/self/ns/pid）；
// 非 Linux 或不可读时为 0，此时不做基于 /proc 的跨进程回收。
func SelfPIDNS() uint64 {
	pidNSOnce.Do(func() {
		raw, err := os.Readlink("/proc/self/ns/pid")
		if err != nil {
			return
		}
		i := strings.IndexByte(raw, '[')
		j := strings.IndexByte(raw, ']')
		if i < 0 || j <= i+1 {
			return
		}
		v, err := strconv.ParseUint(raw[i+1:j], 10, 64)
		if err == nil {
			selfPIDNS = v
		}
	})
	return selfPIDNS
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
