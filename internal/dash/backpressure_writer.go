package dash

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

// recordQueueBackpressure 是 trunk-gate-12 的生产写入者:每轮 Refresh 把
// heavy-queue 当前状态写成一条背压样本入统一 DB,dash Snapshot 经
// readBackpressure 读回。best-effort:队列状态文件始终权威,打开/写入失败
// 静默降级(下轮重试),绝不阻断采集。
//
// 口径:
//   - 队列不可用(文件缺失/解析失败)=> 不写。缺失保持 UNKNOWN,旧样本靠
//     ObservedAtMS 自然变 stale,不写假 0 冒充"队列空"。
//   - 写入路径 = BackpressureDBPath,空则 BridgeDBPath;两者皆空不写,
//     不隐式创建 DefaultPath(与 executor telemetry 的 opt-in 口径一致)。
//   - Snoozed 恒 0:heavy-queue 无 snooze 概念,该队列确实没有被 snooze
//     的条目(非未知填 0)。OldestAgeMS 取 Queued 条目最大 ElapsedS;
//     counts 大于条目数时为下界。
//   - 每轮 open->write->close,不留长驻句柄:readBackpressure 走
//     immutable=1 被动只读,看不到未 checkpoint 的 WAL;close 触发
//     checkpoint 后样本才对读侧可见。顺带避免 DB 文件被部署替换后
//     长驻句柄写进旧 inode。
func (c *Collector) recordQueueBackpressure(q QueueState, now time.Time) {
	if c == nil || !q.Available {
		return
	}
	var oldestMS int64
	for _, item := range q.Queued {
		if ms := item.ElapsedS * 1000; ms > oldestMS {
			oldestMS = ms
		}
	}
	c.writeBackpressureSample(bridgedb.BackpressureSample{
		ObservedAtMS: now.UnixMilli(),
		Subject:      "heavy-queue",
		Queued:       int64(q.QueuedN),
		Running:      int64(q.RunningN),
		OldestAgeMS:  oldestMS,
		Snoozed:      0,
	})
}

// recordLaneQueueBackpressure feeds the same sample table from the real
// lane dispatch queue (trunk-gate-12 successor): heavy-queue/memmon is not
// deployed on the new server, but lanequeue Stats are observed every
// Refresh. Missing view => no write (UNKNOWN, never fake zero). Running =
// granted+dispatched; OldestAgeMS derives from OldestQueuedMS (enqueue
// timestamp), clamped at 0. Snoozed stays 0: lanequeue has no per-ticket
// snooze state.
var (
	bpWriterActiveOnce sync.Once
	bpWriterFailOnce   sync.Once
)

func (c *Collector) recordLaneQueueBackpressure(v *lanequeue.View, now time.Time) {
	if c == nil {
		return
	}
	if v != nil && !v.Missing {
		c.writeBackpressureSample(laneQueueSample(v.Stats, now))
		return
	}
	// trunk-gate-12: production view is nil/Missing when unified dash read
	// is not enabled or the queue is empty (observed=false), which left
	// the writer silently idle. Read the unified DB directly: a successful
	// query of an empty queue is an observed real zero; any failure stays
	// UNKNOWN (no write) and is logged once instead of silently.
	path := c.backpressureWritePath()
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		logBPWriterIdle("unified DB %s unavailable: %v", path, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	store, err := bridgedb.OpenPassiveReadOnly(ctx, path)
	if err != nil {
		logBPWriterIdle("open %s: %v", path, err)
		return
	}
	view, err := lanequeue.UnifiedViewFromStore(ctx, store, 100, 0, false)
	_ = store.Close()
	if err != nil || view == nil || view.Missing {
		logBPWriterIdle("lane queue read: %v", err)
		return
	}
	bpWriterActiveOnce.Do(func() {
		fmt.Fprintf(os.Stderr, "dash: backpressure writer active subject=lane-queue db=%s\n", path)
	})
	c.writeBackpressureSample(laneQueueSample(view.Stats, now))
}

func logBPWriterIdle(format string, args ...any) {
	bpWriterFailOnce.Do(func() {
		fmt.Fprintf(os.Stderr, "dash: backpressure writer idle: "+format+"\n", args...)
	})
}

func (c *Collector) backpressureWritePath() string {
	path := strings.TrimSpace(c.cfg.BackpressureDBPath)
	if path == "" {
		path = strings.TrimSpace(c.cfg.BridgeDBPath)
	}
	return path
}

func laneQueueSample(st lanequeue.Stats, now time.Time) bridgedb.BackpressureSample {
	var oldestMS int64
	if st.OldestQueuedMS > 0 {
		oldestMS = max(int64(0), now.UnixMilli()-st.OldestQueuedMS)
	}
	return bridgedb.BackpressureSample{
		ObservedAtMS: now.UnixMilli(),
		Subject:      "lane-queue",
		Queued:       int64(st.Queued),
		Running:      int64(st.Granted + st.Dispatched),
		OldestAgeMS:  oldestMS,
	}
}

func (c *Collector) writeBackpressureSample(sample bridgedb.BackpressureSample) {
	path := c.backpressureWritePath()
	if path == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: path, Role: "dash",
		Source: bridgedb.SourceBridge, Version: c.cfg.Version,
	})
	if err != nil {
		return
	}
	defer st.Close()
	_ = st.RecordBackpressure(ctx, sample)
}
