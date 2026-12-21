package dash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 首帧：一次探活往返内先画上次可信快照 + last_seen，并标待确认。
func TestFirstFrameShowsOldValueWithPendingMarker(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "first-frame.json")
	old := time.Now().Add(-2 * time.Hour).Unix()
	written, skipped, err := WriteFirstFrameSnapshot(p, []FirstFrameCard{
		{Name: "colab-a", Online: true, Version: "v1", LastSeenAt: old},
	})
	if err != nil || written != 1 || skipped != 0 {
		t.Fatalf("写快照失败: written=%d skipped=%d err=%v", written, skipped, err)
	}
	// 重启后读出来：值仍是旧的 online=true，但必须标待确认。
	snap, err := LoadFirstFrameSnapshot(p, time.Now(), 90*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := snap["colab-a"]
	if !c.Online || c.LastSeenAt != old {
		t.Fatalf("首帧应画旧值: %+v", c)
	}
	if !FirstFrameNeedsConfirm(c, time.Now(), 90*time.Second) {
		t.Fatal("重启后的快照条目必须标待确认")
	}
	cards := []Backend{{Name: "colab-a"}}
	if n := mergeFirstFrame(cards, snap, time.Now(), 90*time.Second); n != 1 {
		t.Fatalf("应回填 1 张卡，实际 %d", n)
	}
	if !cards[0].Online || !cards[0].NeedsConfirm || !cards[0].SnapshotBacked {
		t.Fatalf("首帧卡应带旧值 + 待确认: %+v", cards[0])
	}
	if cards[0].LastSeenAt != old {
		t.Fatalf("last_seen 应来自快照: %d", cards[0].LastSeenAt)
	}
	// 后台重探已落地时，快照不许覆盖新值。
	probed := []Backend{{Name: "colab-a", ProbeOK: true, Online: false}}
	if n := mergeFirstFrame(probed, snap, time.Now(), 90*time.Second); n != 0 {
		t.Fatalf("已探活的卡不应被快照覆盖: %+v", probed[0])
	}
	if probed[0].Online || probed[0].NeedsConfirm {
		t.Fatalf("探活后的卡应保持新值: %+v", probed[0])
	}
}

// 快照预算：maxBytes/maxEntries 写在定义旁；超预算条目不写并记错误计数。
func TestFirstFrameBudgetSkipsAndCounts(t *testing.T) {
	dir := t.TempDir()
	before := FirstFrameBudgetErrors()
	p := filepath.Join(dir, "first-frame.json")
	cards := []FirstFrameCard{
		{Name: "ok", Online: true, Version: "v1", LastSeenAt: 1},
		{Name: "huge", Online: true, Version: strings.Repeat("x", FirstFrameCardMaxBytes+1), LastSeenAt: 2},
	}
	written, skipped, err := WriteFirstFrameSnapshot(p, cards)
	if err != nil || written != 1 || skipped != 1 {
		t.Fatalf("超预算条目应跳过: written=%d skipped=%d err=%v", written, skipped, err)
	}
	if got := FirstFrameBudgetErrors() - before; got != 1 {
		t.Fatalf("超预算应记 1 次错误计数，实际 %d", got)
	}
	snap, err := LoadFirstFrameSnapshot(p, time.Now(), 90*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snap["huge"]; ok {
		t.Fatal("超预算条目不应写进快照")
	}
	if _, ok := snap["ok"]; !ok {
		t.Fatal("预算内条目应保留")
	}

	// maxEntries：第 257 个条目起跳过并计数。
	before = FirstFrameBudgetErrors()
	many := make([]FirstFrameCard, 0, FirstFrameMaxEntries+3)
	for i := 0; i < FirstFrameMaxEntries+3; i++ {
		many = append(many, FirstFrameCard{Name: fmt.Sprintf("b-%03d", i), Online: true, LastSeenAt: 1})
	}
	written, skipped, err = WriteFirstFrameSnapshot(filepath.Join(dir, "many.json"), many)
	if err != nil || written != FirstFrameMaxEntries || skipped != 3 {
		t.Fatalf("maxEntries 不生效: written=%d skipped=%d err=%v", written, skipped, err)
	}
	if got := FirstFrameBudgetErrors() - before; got != 3 {
		t.Fatalf("超 maxEntries 应记 3 次错误计数，实际 %d", got)
	}
}

// 派生值只算不存：FirstFrameCard 里没有在线数/空闲会话/serviceable 字段。
func TestFirstFrameSnapshotStoresNoDerivedValues(t *testing.T) {
	b, err := json.Marshal(FirstFrameCard{Name: "colab-a", Online: true, Version: "v1", LastSeenAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"online_count", "idle_sessions", "serviceable"} {
		if _, ok := m[k]; ok {
			t.Fatalf("派生值 %q 不应进快照: %s", k, b)
		}
	}
	cards := []Backend{
		{Name: "a", Online: true, Serviceable: true, FreeSessions: 2},
		{Name: "b", Online: false, Serviceable: true, FreeSessions: 1},
	}
	online, idle, serviceable := DerivedSnapshotCounts(cards)
	if online != 1 || idle != 3 || serviceable != 1 {
		t.Fatalf("派生值计算错: online=%d idle=%d serviceable=%d", online, idle, serviceable)
	}
}

// 快照不兼容版本不静默吞：记错误并整份丢弃重探。
func TestFirstFrameIncompatibleVersionCounted(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(p, []byte(`{"version":99,"max_bytes":10,"max_entries":2,"cards":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	before := FirstFrameBudgetErrors()
	if _, err := LoadFirstFrameSnapshot(p, time.Now(), 90*time.Second); err == nil {
		t.Fatal("不兼容快照应报错")
	}
	if got := FirstFrameBudgetErrors() - before; got != 1 {
		t.Fatalf("不兼容快照应记错误计数，实际 %d", got)
	}
}
