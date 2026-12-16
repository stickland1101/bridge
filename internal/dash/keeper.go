package dash

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/stickland1101/bridge/internal/keepersnap"
	"github.com/stickland1101/bridge/internal/laneinbox"
)

// handleKeeperSnapshot 返回 keeper 只读复合快照。
//
// 只接受 GET；读取路径不触碰任何写接口，鉴权沿用 Handler 的既有认证链
// （与 /api/state 等只读视图同级）。响应受 keepersnap.MaxOutputBytes 限制。
func (c *Collector) handleKeeperSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	cfg := keepersnap.DefaultConfig()
	if c.cfg.KeeperSnapshot != nil {
		cfg = *c.cfg.KeeperSnapshot
	}
	snap := keepersnap.Collect(cfg)
	b, err := keepersnap.Marshal(snap)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// handleKeeperInboxWake 返回 lane inbox 唤醒的只读状态（水位/最近事件/待唤醒）。
//
// 只接受 GET；Peek 现场扫描 inbox 根目录 + 已落盘水位，不写文件、不推进水位，
// 因此 keeper 高频轮询这个端点也不会消费 serve 循环尚未发出的唤醒。inbox
// 目录缺失时 available=false 并在 errors 里说明，仍回 200（fail-open，与
// /api/keeper/snapshot 的降级口径一致）。路径优先级：显式 InboxWake 配置 >
// KeeperSnapshot.InboxPath（水位文件为同级 lane-inbox-wake.json）> 默认状态目录。
func (c *Collector) handleKeeperInboxWake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	cfg := laneinbox.DefaultConfig()
	if c.cfg.KeeperSnapshot != nil && strings.TrimSpace(c.cfg.KeeperSnapshot.InboxPath) != "" {
		cfg.Root = c.cfg.KeeperSnapshot.InboxPath
		cfg.WatermarkPath = laneinbox.DefaultWatermarkPath(cfg.Root)
	}
	if c.cfg.InboxWake != nil {
		cfg = *c.cfg.InboxWake
	}
	if cfg.MaxRecent <= 0 || cfg.MaxRecent > 200 {
		cfg.MaxRecent = laneinbox.DefaultMaxRecent
	}
	st := laneinbox.New(cfg).Peek()
	b, err := json.Marshal(st)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(b) > keepersnap.MaxOutputBytes {
		http.Error(w, "inbox-wake status exceeds output cap", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}
