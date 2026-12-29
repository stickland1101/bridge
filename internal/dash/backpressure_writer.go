package dash

import (
	"context"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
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
	path := strings.TrimSpace(c.cfg.BackpressureDBPath)
	if path == "" {
		path = strings.TrimSpace(c.cfg.BridgeDBPath)
	}
	if path == "" {
		return
	}
	var oldestMS int64
	for _, item := range q.Queued {
		if ms := item.ElapsedS * 1000; ms > oldestMS {
			oldestMS = ms
		}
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
	_ = st.RecordBackpressure(ctx, bridgedb.BackpressureSample{
		ObservedAtMS: now.UnixMilli(),
		Subject:      "heavy-queue",
		Queued:       int64(q.QueuedN),
		Running:      int64(q.RunningN),
		OldestAgeMS:  oldestMS,
		Snoozed:      0,
	})
}
