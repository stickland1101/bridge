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

// Lease 是一条“会话在哪里跑”的租约。
//
// PID 是控制面上持有这条会话的进程：本地会话是 shim/包装器（它一直等到
// 子进程退出），远端会话也是 shim（它一直持有隧道）。adapter_pid 是
// codeg 的 node adapter，用来核对本地内存账本。
type Lease struct {
	Key        string `json:"key"`
	Agent      string `json:"agent"`
	Backend    string `json:"backend"` // local 或执行端名字
	Mode       string `json:"mode"`    // local | remote
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	AdapterPID int    `json:"adapter_pid,omitempty"`
	// SessionID/ResumeToken 是执行端可恢复会话的凭据，供将来跨 shim
	// 重启 attach；当前用于观测，不写日志。
	SessionID   string `json:"session_id,omitempty"`
	ResumeToken string `json:"resume_token,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	HeartbeatAt int64  `json:"heartbeat_at"`
	EstLocalMB  int64  `json:"est_local_mb"`
	EstRemoteMB int64  `json:"est_remote_mb"`
}

// Alive 判断这条租约的持有进程是否还活着（PID 存在且 starttime 对得上，
// 防 PID 复用）。租约文件里的死租约要等下一次 Decide 里的 reap 才会清掉，
// 所以展示层数活会话必须自己判活，不能直接数租约条数。
func (l Lease) Alive() bool { return pidAlive(l.PID, l.StartTicks) }

// leasesFile 是 leases.json 的结构。
type leasesFile struct {
	Version int              `json:"version"`
	Leases  map[string]Lease `json:"leases"`
}

// DefaultLeasesPath 返回运行期租约文件（BRIDGE_LEASES 可覆盖）。
func DefaultLeasesPath() string {
	if v := os.Getenv("BRIDGE_LEASES"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/tmp/bridge-leases.json"
	}
	return filepath.Join(home, ".local", "state", "bridge", "leases.json")
}

// remoteLeaseTTL：远端 shim 死了以后，保留租约一段时间供重连续传；
// 超过这个时间才当作孤儿回收。
const remoteLeaseTTL = 10 * time.Minute

// Store 是 leases.json 的跨进程读写器。所有写操作都在 flock 下完成。
type Store struct {
	path     string
	lockPath string
	timeout  time.Duration
}

// OpenStore 打开租约文件；path 为空时用默认路径。
func OpenStore(path string) *Store {
	if path == "" {
		path = DefaultLeasesPath()
	}
	return &Store{path: path, lockPath: path + ".lock", timeout: 2 * time.Second}
}

// Path 返回租约文件路径。
func (s *Store) Path() string { return s.path }

// Snapshot 在读锁下返回租约快照。
func (s *Store) Snapshot() ([]Lease, int64, error) {
	f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	if err := flockTimeout(f, false, s.timeout); err != nil {
		return nil, 0, err
	}
	defer fslock.Unlock(f)
	lf, err := s.read()
	if err != nil {
		return nil, 0, err
	}
	return sortedLeases(lf), time.Now().Unix(), nil
}

// Observe reads an atomically published lease snapshot without creating a
// lockfile or applying the writer's recovery policy to a corrupt document.
func (s *Store) Observe() ([]Lease, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var lf leasesFile
	if err := json.Unmarshal(raw, &lf); err != nil {
		return nil, fmt.Errorf("decode leases: %w", err)
	}
	if lf.Version != 1 || lf.Leases == nil {
		return nil, fmt.Errorf("invalid leases version or missing leases map")
	}
	return sortedLeases(&lf), nil
}

func sortedLeases(lf *leasesFile) []Lease {
	out := make([]Lease, 0, len(lf.Leases))
	for _, l := range lf.Leases {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// errNoWrite 用于“只读决策”（observe/queue/fail）：不落盘。
var errNoWrite = fmt.Errorf("no write")

// Update 在排他锁下读-改-写租约文件。fn 返回 errNoWrite 表示本次不保存。
func (s *Store) Update(fn func(*leasesFile) error) error {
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

	lf, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(lf); err != nil {
		if err == errNoWrite {
			return nil
		}
		return err
	}
	return s.save(lf)
}

func (s *Store) read() (*leasesFile, error) {
	lf := &leasesFile{Version: 1, Leases: map[string]Lease{}}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return lf, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return lf, nil
	}
	if err := json.Unmarshal(raw, lf); err != nil {
		// 文件损坏不应让所有会话都起不来：当作空表，下一次写会重建。
		return &leasesFile{Version: 1, Leases: map[string]Lease{}}, nil
	}
	if lf.Leases == nil {
		lf.Leases = map[string]Lease{}
	}
	return lf, nil
}

func (s *Store) save(lf *leasesFile) error {
	lf.Version = 1
	raw, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	f, err := os.CreateTemp(dir, ".leases-*")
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
	return os.Rename(name, s.path)
}

// reap 删除已经不可能还活着的租约。
//
// 本地租约：PID 不存在或 starttime 对不上（PID 复用）就删。
// 远端租约：shim 死了以后保留 remoteLeaseTTL，给重连续传留窗口。
func reap(lf *leasesFile, now time.Time) {
	for k, l := range lf.Leases {
		if l.PID <= 0 {
			delete(lf.Leases, k)
			continue
		}
		if pidAlive(l.PID, l.StartTicks) {
			continue
		}
		if l.Mode == "remote" {
			hb := l.HeartbeatAt
			if hb == 0 {
				hb = l.CreatedAt
			}
			if now.Unix()-hb < int64(remoteLeaseTTL.Seconds()) {
				continue
			}
		}
		delete(lf.Leases, k)
	}
}

// flockTimeout 用非阻塞锁 + 短重试实现带超时的锁，避免一个卡死的
// 进程让所有新会话在启动路径上无限等待。Windows 走 LockFileEx（见 fslock）。
func flockTimeout(f *os.File, exclusive bool, timeout time.Duration) error {
	if err := fslock.LockTimeout(f, exclusive, timeout); err != nil {
		if err == os.ErrDeadlineExceeded {
			return fmt.Errorf("leases 锁等待超时（%s）", timeout)
		}
		return err
	}
	return nil
}
