package main

// SETTLED-MIGRATION-GATE：迁移前的终态门。
//
// codeg 的 status 是一次性闩锁，不能当作“结算完成”的唯一证据；已结算会话如果
// 在收尾时遇到传输抖动，旧逻辑仍会把 res.Migratable 当成租约死亡进入迁移候选，
// 白烧迁移预算并刷出 no_alternative_lease 噪音（probe 5810）。
//
// 判据与收据/留存治理一致，只看 transcript 终态证据：
//   - 最后一条记录是 turn_end 且 stopReason=end_turn；
//   - 没有在飞 prompt；
//   - transcript 在观察窗口内没有继续增长（大小/mtime 不变）。
//
// 三者同时满足才跳过迁移；cancelled/aborted 尾部或仍在增长的僵尸转录一律
// 继续走原迁移路径。

import (
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
)

// settledMigrationQuietWindow 是判定“转录停止增长”的观察窗口。
const settledMigrationQuietWindow = 200 * time.Millisecond

func (r *acpRunner) promptPending() bool {
	r.promptMu.Lock()
	defer r.promptMu.Unlock()
	return len(r.pendingPrompt) > 0
}

// migrationSettledSkipReason 判断当前会话是否已经正常结算。
// 返回 (true, "settled_turn_end stop=end_turn") 表示可跳过迁移；
// 其它情况返回 false，调用方保持原迁移行为。
func (r *acpRunner) migrationSettledSkipReason() (bool, string) {
	sid := r.currentSID()
	if sid == "" {
		sid = r.resumeSID
	}
	if sid == "" {
		return false, ""
	}
	path := findTranscript(sid)
	if path == "" {
		return false, ""
	}
	info, err := dispatch.InspectTranscript(path)
	if err != nil || !info.Exists || info.LastKind != "turn_end" || info.LastStop != "end_turn" {
		return false, ""
	}
	if r.promptPending() {
		return false, ""
	}
	before, err := os.Stat(path)
	if err != nil {
		return false, ""
	}
	time.Sleep(settledMigrationQuietWindow)
	after, err := os.Stat(path)
	if err != nil {
		return false, ""
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return false, ""
	}
	if r.promptPending() {
		return false, ""
	}
	return true, fmt.Sprintf("settled_turn_end stop=%s", info.LastStop)
}
