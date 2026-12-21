package relay

import (
	"net"
	"strings"
	"sync"
)

// AddrLocks 是同一 relay 进程内跨 group 共享的后端端口占用表。
//
// 为什么需要它：每个 relay.Server（group）有自己的 specs/listeners/addrs，
// holderOf 只能看到本 group 已绑的地址。`executor relay -all` 会在一个进程里
// 建多个 group；若 canonical 同步 / backends.json 把同一个 listen.backend
// 写进了两个不同 group（不同 listen.relay 或 token_file），两个 Server 都认为
// 地址空闲，各自 net.Listen，后启动者报 "bind: address already in use"。
// 这与外部进程抢占不同——监听者就是本进程自己。
//
// 这里按端口做粗粒度占用（relay 只绑回环地址，端口相同即冲突），在
// net.Listen 之前先声明占用；绑失败或监听关闭时释放。这样重复声明只会
// 被跳过并记录状态，不会二次 bind，也不会每 2 秒刷错误日志。
type AddrLocks struct {
	mu     sync.Mutex
	owners map[string]addrLockOwner
}

type addrLockOwner struct {
	id    string
	label string
}

// NewAddrLocks 创建一份进程内共享端口表。多个 relay.Server 传入同一个实例
// 即形成"同一进程只绑一次"的约束；不传时 New 会建私有表，旧行为不变。
func NewAddrLocks() *AddrLocks {
	return &AddrLocks{owners: make(map[string]addrLockOwner)}
}

// addrLockKey 是端口粒度的冲突键。relay 的后端地址形如 127.0.0.1:19021 /
// :19021，必须视为同一个端口；拆分失败时退回原字符串，避免把非法地址误合并。
func addrLockKey(addr string) string {
	addr = strings.TrimSpace(addr)
	if _, port, err := net.SplitHostPort(addr); err == nil && port != "" {
		return port
	}
	return addr
}

// Claim 声明 addr 由 owner 占用。返回 true 表示拿到（或本来就是自己持有）；
// 返回 false 时第二个返回值是已占用者的 label，调用方应跳过 net.Listen。
func (l *AddrLocks) Claim(addr, owner, label string) (bool, string) {
	if l == nil || addr == "" {
		return true, ""
	}
	key := addrLockKey(addr)
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur, ok := l.owners[key]; ok {
		if cur.id == owner {
			return true, ""
		}
		return false, cur.label
	}
	l.owners[key] = addrLockOwner{id: owner, label: label}
	return true, ""
}

// Release 只在 owner 仍持有 addr 时释放，避免误删后声明者抢占的占用。
func (l *AddrLocks) Release(addr, owner string) {
	if l == nil || addr == "" {
		return
	}
	key := addrLockKey(addr)
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur, ok := l.owners[key]; ok && cur.id == owner {
		delete(l.owners, key)
	}
}
