package dash

// 跨实例配置同步与乐观锁的公共底座。
//
// 两个 dash（8765 主面板 / 8767 任务页）共用同一份 backends.json 与
// sched.json，但各自持有独立的 Router 内存。这里用“文件 mtime+大小+inode
// 轮询”发现别人的改动，用基于同一指纹的 ETag 做保存前版本校验，并用
// 配置文件旁边的 .lock 文件上的 flock 串行化跨进程读-改-写。

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/fsinfo"
	"github.com/stickland1101/bridge/internal/fslock"
)

// configSyncInterval 是后台轮询间隔。选 2s：比 dash 5s 采集更及时，
// 又不会在没有任何改动时反复 stat/读文件。GET /api/settings 还会按需
// 立即检查一次，所以页面打开/刷新时看到的一定是当时的磁盘值。
const configSyncInterval = 2 * time.Second

// errConfigConflict 由乐观锁产生，handleSettings 把它映射成 HTTP 409。
var errConfigConflict = errors.New("配置版本冲突")

// fileStamp 是配置文件的版本指纹。inode 一并纳入是因为原子写用 rename，
// 即使两个文件系统把 mtime  truncation 到同一秒、大小也相同，inode 仍不同。
type fileStamp struct {
	mod  int64
	size int64
	ino  int64
}

// etag 是给前端回传/回送的版本号；文件不存在时用固定值，不把“缺文件”
// 与“版本 0”混为一谈。
func (s fileStamp) etag() string {
	if s.mod == 0 && s.size == 0 && s.ino == 0 {
		return "absent"
	}
	return fmt.Sprintf("%d-%d-%d", s.mod, s.size, s.ino)
}

func (s fileStamp) equal(o fileStamp) bool { return s == o }

func fileStampOf(path string) (fileStamp, error) {
	if path == "" {
		return fileStamp{}, nil
	}
	fi, err := os.Stat(path)
	if os.IsNotExist(err) {
		return fileStamp{}, nil
	}
	if err != nil {
		return fileStamp{}, err
	}
	st := fileStamp{mod: fi.ModTime().UnixNano(), size: fi.Size()}
	st.ino = int64(fsinfo.Inode(fi))
	return st, nil
}

func (c *Collector) configPath(kind string) string {
	switch kind {
	case "backends":
		return c.cfg.BackendsPath
	case "sched":
		return c.cfg.SchedPolicyPath
	default:
		return ""
	}
}

// configVersions 返回当前磁盘版本，供 GET 回填给前端。
func (c *Collector) configVersions() map[string]string {
	out := map[string]string{}
	for _, kind := range []string{"backends", "sched"} {
		st, err := fileStampOf(c.configPath(kind))
		if err != nil {
			out[kind] = "unreadable"
			continue
		}
		out[kind] = st.etag()
	}
	return out
}

// SyncConfigsFromDisk 检查两份配置文件的指纹；发现变化就把磁盘值同步进
// 本实例。backends 变化会调 Router.Reload()（随之清健康缓存/失败冷却），
// sched 由各读取点现读文件，这里只推进指纹。文件暂时读不到时保留旧内存
// 配置并返回错误，下一次轮询/请求会重试，不需要重启 dash。
//
// GET /api/settings 会在返回前调用它，所以跨实例保存后另一侧第一次刷新
// 设置页就能看到新值；Run 的后台轮询负责让选路内存也及时跟上。
func (c *Collector) SyncConfigsFromDisk() error {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	return c.syncConfigsLocked()
}

func (c *Collector) syncConfigsLocked() error {
	var firstErr error
	if path := c.cfg.BackendsPath; path != "" {
		st, err := fileStampOf(path)
		if err != nil {
			firstErr = err
		} else if !st.equal(c.stamps["backends"]) {
			// 文件不存在时 st 是零值：保留内存里的旧配置，等文件回来。
			if st.etag() != "absent" {
				if err := c.rt.Reload(path); err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else {
					c.stamps["backends"] = st
				}
			} else {
				c.stamps["backends"] = st
			}
		}
	}
	if path := c.cfg.SchedPolicyPath; path != "" {
		st, err := fileStampOf(path)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			c.stamps["sched"] = st
		}
	}
	return firstErr
}

// withConfigWrite 在各保存动作外层做三件事：串行化本实例的保存/轮询、
// 用 flock 串行化其他实例、在读盘后按 ETag 校验版本。fn 执行时已持有
// 跨进程写锁，且 fn 内部的读文件/校验/落盘/本实例 Reload 都在锁内完成。
func (c *Collector) withConfigWrite(kind string, expected map[string]string, fn func() error) error {
	path := c.configPath(kind)
	if path == "" {
		return fmt.Errorf("未配置 %s 文件", kind)
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	unlock, err := lockConfigFile(path)
	if err != nil {
		return fmt.Errorf("获取 %s 配置写锁失败：%w", kind, err)
	}
	defer unlock()
	// 先吸收别的实例已经落盘的改动：routing 校验用的后端名取自本实例
	// Router，必须是保存这一刻的磁盘事实，而不是几小时前的快照。
	if err := c.syncConfigsLocked(); err != nil {
		fmt.Fprintf(os.Stderr, "dash: 保存前同步配置失败: %v\n", err)
	}
	cur, err := fileStampOf(path)
	if err != nil {
		return fmt.Errorf("读取 %s 配置版本失败：%w", kind, err)
	}
	if want, ok := expected[kind]; ok && want != cur.etag() {
		return fmt.Errorf("%w：%s 配置已被其他实例或页面修改（提交版本 %s，当前版本 %s），请刷新后重试",
			errConfigConflict, kind, want, cur.etag())
	}
	if err := fn(); err != nil {
		return err
	}
	if st, err := fileStampOf(path); err == nil {
		c.stamps[kind] = st
	}
	return nil
}

// lockConfigFile 在配置文件旁建一个稳定的锁文件并加排他 flock。
// 不能锁配置文件本身：保存用原子 rename 换 inode，锁会随旧 inode 失效。
// 进程崩溃时内核自动释放，不会留下“死锁”。
func lockConfigFile(path string) (func(), error) {
	lockPath := path + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := fslock.Lock(f, true); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = fslock.Unlock(f)
		_ = f.Close()
	}, nil
}
