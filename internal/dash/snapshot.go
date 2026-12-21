package dash

// Dash 首帧快照（P3）。
//
// 快照只存"第一帧要画的字段"：backend 名、online、version、last_seen。
// 派生值（在线数、空闲会话总数、serviceable）只在渲染时算，不进快照。
//
// 预算写在定义旁：单卡 maxBytes + 全局 maxBytes + maxEntries。超预算的
// 条目不写，并记错误计数（FirstFrameBudgetErrors），不静默丢。
//
// 重启后快照条目一律算旧值：读出来先按旧值画，打"待确认"，等后台重探
// 落地再替换。

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"time"
)

const (
	// FirstFrameCardMaxBytes 是单张卡片的字节上限。
	FirstFrameCardMaxBytes = 512
	// FirstFrameMaxBytes 是整份快照的字节上限。
	FirstFrameMaxBytes = 64 * 1024
	// FirstFrameMaxEntries 是快照最多保存的后端数。
	FirstFrameMaxEntries = 256
	// firstFrameSchemaVersion 是快照结构版本；不兼容时整份丢弃重探。
	firstFrameSchemaVersion = 1
)

// FirstFrameCard 是第一帧要画的字段全集。刻意不含 Sessions/Idle 等派生值。
type FirstFrameCard struct {
	Name       string `json:"name"`
	Online     bool   `json:"online"`
	Version    string `json:"version,omitempty"`
	LastSeenAt int64  `json:"last_seen_at,omitempty"`
}

// FirstFrameSnapshot 是落盘结构；预算字段随定义一起声明。
type FirstFrameSnapshot struct {
	Version    int              `json:"version"`
	MaxBytes   int              `json:"max_bytes"`
	MaxEntries int              `json:"max_entries"`
	Cards      []FirstFrameCard `json:"cards"`
}

var firstFrameBudgetErrs atomic.Int64

// FirstFrameBudgetErrors 返回因预算被跳过的条目累计数。
func FirstFrameBudgetErrors() int64 { return firstFrameBudgetErrs.Load() }

// WriteFirstFrameSnapshot 写快照；超预算的条目跳过并计数，不静默丢。
func WriteFirstFrameSnapshot(path string, cards []FirstFrameCard) (written, skipped int, err error) {
	if path == "" {
		return 0, 0, errors.New("dash: empty first-frame snapshot path")
	}
	snap := FirstFrameSnapshot{
		Version:    firstFrameSchemaVersion,
		MaxBytes:   FirstFrameMaxBytes,
		MaxEntries: FirstFrameMaxEntries,
		Cards:      make([]FirstFrameCard, 0, len(cards)),
	}
	total := 0
	seen := make(map[string]bool, len(cards))
	for _, c := range cards {
		if len(snap.Cards) >= FirstFrameMaxEntries {
			skipped++
			continue
		}
		if c.Name == "" || seen[c.Name] {
			skipped++
			continue
		}
		b, merr := json.Marshal(c)
		if merr != nil || len(b) > FirstFrameCardMaxBytes {
			skipped++
			continue
		}
		if total+len(b) > FirstFrameMaxBytes {
			skipped++
			continue
		}
		total += len(b)
		seen[c.Name] = true
		snap.Cards = append(snap.Cards, c)
		written++
	}
	if skipped > 0 {
		firstFrameBudgetErrs.Add(int64(skipped))
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return written, skipped, err
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return written, skipped, err
		}
	}
	return written, skipped, os.WriteFile(path, b, 0o644)
}

// LoadFirstFrameSnapshot 读快照。confirmAfter 之内有 last_seen 的条目算可信，
// 否则 NeedsConfirm=true（重启后一律旧值）。返回 map 按 backend 名索引。
func LoadFirstFrameSnapshot(path string, now time.Time, confirmAfter time.Duration) (map[string]FirstFrameCard, error) {
	out := make(map[string]FirstFrameCard)
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return out, err
	}
	var snap FirstFrameSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return out, err
	}
	if snap.Version != firstFrameSchemaVersion || snap.MaxBytes > FirstFrameMaxBytes || snap.MaxEntries > FirstFrameMaxEntries {
		firstFrameBudgetErrs.Add(1)
		return out, errors.New("dash: incompatible first-frame snapshot")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if confirmAfter <= 0 {
		confirmAfter = 90 * time.Second
	}
	for _, c := range snap.Cards {
		if c.Name == "" {
			continue
		}
		if len(c.Name) > 128 {
			firstFrameBudgetErrs.Add(1)
			continue
		}
		out[c.Name] = c // NeedsConfirm 在消费侧现算，不落快照
	}
	return out, nil
}

// FirstFrameNeedsConfirm 判断一条快照是否该标"待确认"。
func FirstFrameNeedsConfirm(c FirstFrameCard, now time.Time, confirmAfter time.Duration) bool {
	if c.LastSeenAt <= 0 {
		return true
	}
	if now.IsZero() {
		now = time.Now()
	}
	if confirmAfter <= 0 {
		confirmAfter = 90 * time.Second
	}
	return time.Unix(c.LastSeenAt, 0).Add(confirmAfter).Before(now)
}

// DerivedSnapshotCounts 从当前卡片算派生值：只算不存，不进快照。
func DerivedSnapshotCounts(cards []Backend) (online, idleSessions, serviceable int) {
	for _, c := range cards {
		if c.Online {
			online++
		}
		idleSessions += c.FreeSessions
		if c.Online && !c.Expired && c.Serviceable {
			serviceable++
		}
	}
	return
}

// mergeFirstFrame 把快照旧值铺进尚未探活落地的卡片，并打待确认标记。
// 返回打了标记的卡片数。后台重探落地后调用方重画即可覆盖。
func mergeFirstFrame(cards []Backend, snap map[string]FirstFrameCard, now time.Time, confirmAfter time.Duration) int {
	if len(snap) == 0 {
		return 0
	}
	marked := 0
	for i := range cards {
		c, ok := snap[cards[i].Name]
		if !ok || cards[i].ProbeOK {
			continue
		}
		if cards[i].Name == "" || c.Name == "" {
			continue
		}
		cards[i].Online = c.Online
		cards[i].Version = c.Version
		cards[i].LastSeenAt = c.LastSeenAt
		cards[i].NeedsConfirm = FirstFrameNeedsConfirm(c, now, confirmAfter)
		cards[i].SnapshotBacked = true
		marked++
	}
	return marked
}

// sortFirstFrameCards 稳定排序，保证同输入写出的快照字节稳定。
func sortFirstFrameCards(cards []FirstFrameCard) {
	sort.SliceStable(cards, func(i, j int) bool { return cards[i].Name < cards[j].Name })
}
