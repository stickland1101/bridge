// Package procsample 按远端进程树采样 RSS。
//
// 一次性任务/ACP 会话的进程退出后，执行端的 /v1/procs 里就查不到了；
// 要回答“那次 trace 的峰值内存是多少”，必须在运行期间边跑边采。
// 采样只发 /v1/procs?pid=<root>，不读取命令行内容，也不修改远端状态。
package procsample

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// Node is one process in a tree snapshot. RSSMB is resident memory in MB and
// CPUMs is cumulative user+system CPU time in milliseconds.
type Node struct {
	PID   int
	PPID  int
	RSSMB int64
	CPUMs int64
}

// TreeStats is the aggregated observation for a process tree.
type TreeStats struct {
	RSSMB int64
	CPUMs int64
	Procs int
}

// TreeAggregate sums RSS/CPU and counts the process tree rooted at root. The
// table is indexed by PID to avoid O(n²); an unknown root returns the zero
// TreeStats. Cycles are tolerated defensively.
func TreeAggregate(list []Node, root int) TreeStats {
	children := make(map[int][]Node, len(list))
	byPID := make(map[int]Node, len(list))
	for _, p := range list {
		byPID[p.PID] = p
		children[p.PPID] = append(children[p.PPID], p)
	}
	seen := map[int]bool{}
	var out TreeStats
	var walk func(int)
	walk = func(pid int) {
		if seen[pid] {
			return
		}
		seen[pid] = true
		if p, ok := byPID[pid]; ok {
			out.RSSMB += p.RSSMB
			out.CPUMs += p.CPUMs
			out.Procs++
		}
		for _, ch := range children[pid] {
			walk(ch.PID)
		}
	}
	walk(root)
	return out
}

// TreeRSS 汇总 root 及其全部子孙的 RSS（MB）和进程数。
// 进程表按 PID 建索引，避免 O(n²)；不在表里的 root 返回 (0,0)。
func TreeRSS(list []client.Proc, root int) (rssMB int64, procs int) {
	nodes := make([]Node, 0, len(list))
	for _, p := range list {
		nodes = append(nodes, Node{PID: p.PID, PPID: p.PPID, RSSMB: p.RSSM})
	}
	st := TreeAggregate(nodes, root)
	return st.RSSMB, st.Procs
}

// Sample 等待 pidCh 给出远端根 PID，然后立即采样一次，之后每 interval
// 采样一次（默认 10s），把峰值写入 peak。stop/ctx 任一结束即返回。
//
// logf 可为 nil；verbose 只控制日志，不影响采样本身。
func Sample(ctx context.Context, c *client.Client, pidCh <-chan int,
	stop <-chan struct{}, interval time.Duration, verbose bool,
	logf func(string, ...any), peak *atomic.Int64) {
	if c == nil || peak == nil {
		return
	}
	if interval <= 0 {
		interval = 10 * time.Second
	}
	var pid int
	select {
	case pid = <-pidCh:
	case <-stop:
		return
	case <-ctx.Done():
		return
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	warned := false
	sampleOnce := func() bool {
		ps := c.ProcsFor(ctx, pid, 200)
		if ps.ErrText != "" {
			if !warned {
				warned = true
				if verbose {
					logf("remote rss unavailable: %s backend=%s", ps.ErrText, c.B.Name)
				}
			}
			return false
		}
		rss, n := TreeRSS(ps.List, pid)
		if rss <= 0 {
			return true
		}
		for {
			old := peak.Load()
			if rss <= old || peak.CompareAndSwap(old, rss) {
				break
			}
		}
		if verbose {
			logf("remote rss pid=%d rss=%dMB procs=%d backend=%s", pid, rss, n, c.B.Name)
		}
		return true
	}
	// 不在 Meta 后立即采样：旧版 relay/执行端对同一隧道上的并发请求
	// 兼容性差，短任务（<1 个周期）也不值得多开一条流。长任务从第一个
	// 周期开始采，峰值仍然有代表性。
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-t.C:
			sampleOnce()
		}
	}
}

// FormatMB 便于日志/测试统一格式。
func FormatMB(v int64) string { return fmt.Sprintf("%dMB", v) }
