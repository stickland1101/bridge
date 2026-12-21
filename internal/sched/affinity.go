package sched

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// Affinity 是一条“这条会话上次在哪个执行端跑过”的持久记忆。
//
// 它和 Lease 的区别是**不绑定进程**：shim 随 codeg 重启一起消失后，租约里的
// PID 立刻失效，但 executor 上的会话文件 / transcript 还在。下次 resume 时
// 调度器靠这条记录把会话送回同一个执行端，而不是按默认排序悄悄拉回本地。
//
// 边界：
//   - 只记录远端落点。本地没有“执行端上下文”可丢，默认选路已经够用；
//   - 只对 sid:<id> 键生效。cwd:<path> 会被同一目录下的多条会话共享，
//     用它来恢复执行端会话会把 A 的上下文喂给 B（见 decideLocked）；
//   - SessionID/ResumeToken 为将来“跨 shim 原地 attach”预留；v1 不写入，
//     因为执行端默认 grace=0 且新 shim 没有输出/输入游标，贸然 attach 会
//     重复输出或触发 stdin offset fatal（见 docs/rewrite-v2-design.md §4.6）。
type Affinity struct {
	Key     string `json:"key"`
	Agent   string `json:"agent"`
	Backend string `json:"backend"`
	// RuntimeID 是执行端自报的 runtime 身份（Colab 租约 id）。临时执行端
	// 换代后旧会话文件不一定还在，调度器据此作废旧 affinity；普通执行端为空。
	RuntimeID   string `json:"runtime_id,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	ResumeToken string `json:"resume_token,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
	// Revision 每次写入自增，用于跨进程 compare-and-set：决策基于旧快照时
	// 不能覆盖并发发生的故障转移/刷新。
	Revision int64 `json:"revision,omitempty"`
}

type affinityFile struct {
	Version int                 `json:"version"`
	Entries map[string]Affinity `json:"entries"`
}

// DefaultAffinityPath 返回默认的亲和文件路径。
//
// 默认放在 leases.json 旁边（受 BRIDGE_LEASES 影响），这样测试和回归脚本
// 只要把 BRIDGE_LEASES 指到临时目录，就不会碰开发机/线上的真实状态。
// BRIDGE_AFFINITY 可显式覆盖。
func DefaultAffinityPath() string {
	if v := os.Getenv("BRIDGE_AFFINITY"); v != "" {
		return v
	}
	return filepath.Join(filepath.Dir(DefaultLeasesPath()), "affinity.json")
}

// affinityPathForStore 为某个 leases 文件派生亲和文件。
//
// BRIDGE_AFFINITY 是显式覆盖，优先级最高；否则放在 leases 文件旁边。
// 测试必须把 BRIDGE_AFFINITY 指到临时目录（newTestManager 已这样做），
// 否则会读写开发机的真实状态。
func affinityPathForStore(leasesPath string) string {
	if v := os.Getenv("BRIDGE_AFFINITY"); v != "" {
		return v
	}
	if leasesPath != "" {
		return filepath.Join(filepath.Dir(leasesPath), "affinity.json")
	}
	return DefaultAffinityPath()
}

// AffinityStore 是 affinity.json 的跨进程读写器。
//
// 所有写操作都在独立 flock 下完成。调用方必须遵守锁顺序：**不要**在持有
// leases 锁时调用这里的方法（sched.Manager 的写入都在 Store.Update 返回之后）。
type AffinityStore struct {
	path     string
	lockPath string
	timeout  time.Duration
}

// OpenAffinityStore 打开亲和文件；path 为空时用默认路径。
func OpenAffinityStore(path string) *AffinityStore {
	if path == "" {
		path = DefaultAffinityPath()
	}
	return &AffinityStore{path: path, lockPath: path + ".lock", timeout: 2 * time.Second}
}

// Path 返回亲和文件路径。
func (s *AffinityStore) Path() string { return s.path }

// Get 读取一条记录。文件不存在、损坏或没有该 key 都返回 ok=false。
func (s *AffinityStore) Get(key string) (Affinity, bool, error) {
	if s == nil || key == "" {
		return Affinity{}, false, nil
	}
	f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return Affinity{}, false, err
	}
	defer f.Close()
	if err := flockTimeout(f, false, s.timeout); err != nil {
		return Affinity{}, false, err
	}
	defer fslock.Unlock(f)
	af, err := s.read()
	if err != nil {
		return Affinity{}, false, err
	}
	a, ok := af.Entries[key]
	return a, ok, nil
}

// List 返回全部记录，最近更新的在前。
func (s *AffinityStore) List() ([]Affinity, error) {
	if s == nil {
		return nil, nil
	}
	f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := flockTimeout(f, false, s.timeout); err != nil {
		return nil, err
	}
	defer fslock.Unlock(f)
	af, err := s.read()
	if err != nil {
		return nil, err
	}
	return sortedAffinities(af), nil
}

// Observe reads the last published affinity snapshot with no filesystem writes.
func (s *AffinityStore) Observe() ([]Affinity, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var af affinityFile
	if err := json.Unmarshal(raw, &af); err != nil {
		return nil, fmt.Errorf("decode affinities: %w", err)
	}
	if af.Version != 1 || af.Entries == nil {
		return nil, fmt.Errorf("invalid affinity version or missing entries map")
	}
	return sortedAffinities(&af), nil
}

func sortedAffinities(af *affinityFile) []Affinity {
	out := make([]Affinity, 0, len(af.Entries))
	for _, a := range af.Entries {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// UpsertCAS 带版本校验地写入：a.Revision 是决策时看到的版本。若记录已被
// 其他进程（例如 SetBackend 故障转移）改过，返回 no-op，让新写入赢。
func (s *AffinityStore) UpsertCAS(a Affinity) error {
	return s.upsert(a, true)
}

// Put 写入/更新一条记录（管理/测试用，不做版本校验）。
func (s *AffinityStore) Put(a Affinity) error {
	return s.upsert(a, false)
}

func (s *AffinityStore) upsert(a Affinity, cas bool) error {
	if s == nil {
		return nil
	}
	if a.Key == "" {
		return fmt.Errorf("affinity: 缺少会话键")
	}
	if a.Backend == "" {
		return fmt.Errorf("affinity: 缺少后端")
	}
	now := time.Now().Unix()
	if a.UpdatedAt <= 0 {
		a.UpdatedAt = now
	}
	return s.update(func(af *affinityFile) error {
		old, ok := af.Entries[a.Key]
		if ok {
			if cas && a.Revision != old.Revision {
				// 快照之后记录变了：保留磁盘上的新记录。
				return errNoWrite
			}
			if a.CreatedAt <= 0 {
				a.CreatedAt = old.CreatedAt
			}
			if a.SessionID == "" {
				a.SessionID = old.SessionID
			}
			if a.ResumeToken == "" {
				a.ResumeToken = old.ResumeToken
			}
			// 普通执行端没有 runtime id：别把旧值抹掉。
			if a.RuntimeID == "" {
				a.RuntimeID = old.RuntimeID
			}
		}
		if a.CreatedAt <= 0 {
			a.CreatedAt = a.UpdatedAt
		}
		a.Revision = old.Revision + 1
		if a.Revision <= 0 {
			a.Revision = 1
		}
		af.Entries[a.Key] = a
		return nil
	})
}

// UpdateBackend 在故障转移后把记录改到新的执行端；记录不存在时 no-op。
func (s *AffinityStore) UpdateBackend(key, backend string, now time.Time) error {
	if s == nil || key == "" || backend == "" {
		return nil
	}
	return s.update(func(af *affinityFile) error {
		a, ok := af.Entries[key]
		if !ok {
			return errNoWrite
		}
		a.Backend = backend
		a.UpdatedAt = now.Unix()
		a.Revision++
		af.Entries[key] = a
		return nil
	})
}

// Delete 删除一条记录（显式放置、clear、后端退役）。缺失时 no-op。
func (s *AffinityStore) Delete(key string) error {
	if s == nil || key == "" {
		return nil
	}
	return s.update(func(af *affinityFile) error {
		if _, ok := af.Entries[key]; !ok {
			return errNoWrite
		}
		delete(af.Entries, key)
		return nil
	})
}

// DeleteStale 只删除版本仍是决策时快照的记录（expectRevision<=0 表示无条件删除）。
//
// 决策用的是决策前的快照；如果另一个进程在这期间刷新了记录（例如故障转移
// 写入了新后端），不能拿旧快照把新记录删掉。
func (s *AffinityStore) DeleteStale(key string, expectRevision int64) error {
	if s == nil || key == "" {
		return nil
	}
	return s.update(func(af *affinityFile) error {
		a, ok := af.Entries[key]
		if !ok {
			return errNoWrite
		}
		if expectRevision > 0 && a.Revision != expectRevision {
			return errNoWrite
		}
		delete(af.Entries, key)
		return nil
	})
}

// Prune 删除过期条目，并按 max 淘汰最旧的记录。keepKey 永不被淘汰
// （刚写入的那条必须保留；UpdatedAt 只有秒级精度，同秒写入会打平）。
// 返回删除条数。ttl<=0 表示不按时间淘汰；max<=0 表示不限条数。
func (s *AffinityStore) Prune(now time.Time, ttl time.Duration, max int, keepKey string) (int, error) {
	if s == nil {
		return 0, nil
	}
	removed := 0
	err := s.update(func(af *affinityFile) error {
		if ttl > 0 {
			for k, a := range af.Entries {
				updated := a.UpdatedAt
				if updated <= 0 {
					updated = a.CreatedAt
				}
				if updated > 0 && now.Sub(time.Unix(updated, 0)) > ttl {
					delete(af.Entries, k)
					removed++
				}
			}
		}
		if max > 0 && len(af.Entries) > max {
			type kv struct {
				key string
				ts  int64
			}
			list := make([]kv, 0, len(af.Entries))
			for k, a := range af.Entries {
				if k == keepKey {
					continue
				}
				ts := a.UpdatedAt
				if ts <= 0 {
					ts = a.CreatedAt
				}
				list = append(list, kv{k, ts})
			}
			sort.Slice(list, func(i, j int) bool {
				if list[i].ts != list[j].ts {
					return list[i].ts < list[j].ts
				}
				return list[i].key < list[j].key
			})
			excess := len(af.Entries) - max
			if excess > len(list) {
				excess = len(list)
			}
			for _, e := range list[:excess] {
				delete(af.Entries, e.key)
				removed++
			}
		}
		if removed == 0 {
			return errNoWrite
		}
		return nil
	})
	return removed, err
}

func (s *AffinityStore) update(fn func(*affinityFile) error) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := flockTimeout(f, true, s.timeout); err != nil {
		return err
	}
	defer fslock.Unlock(f)

	af, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(af); err != nil {
		if err == errNoWrite {
			return nil
		}
		return err
	}
	return s.save(af)
}

func (s *AffinityStore) read() (*affinityFile, error) {
	af := &affinityFile{Version: 1, Entries: map[string]Affinity{}}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return af, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return af, nil
	}
	if err := json.Unmarshal(raw, af); err != nil {
		// 损坏不应让所有会话都起不来：当作空表，下一次写会重建。
		return &affinityFile{Version: 1, Entries: map[string]Affinity{}}, nil
	}
	if af.Entries == nil {
		af.Entries = map[string]Affinity{}
	}
	return af, nil
}

func (s *AffinityStore) save(af *affinityFile) error {
	af.Version = 1
	raw, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	f, err := os.CreateTemp(dir, ".affinity-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.path); err != nil {
		return err
	}
	// rename 本身不保证目录项落盘；崩溃后可能丢掉最后一次写入。
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
