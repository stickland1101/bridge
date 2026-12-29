package dash

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 变异补强: writer 路径回退/优先级/空白、oldest 取最大、nil 与坏路径静默。
func TestRecordQueueBackpressurePathFallbackAndPrecedence(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	q := QueueState{Available: true, QueuedN: 1, RunningN: 1}

	// BackpressureDBPath 空白 -> 回退 BridgeDBPath(带空白须 Trim)。
	fallback := filepath.Join(t.TempDir(), "fallback.db")
	c := &Collector{cfg: Config{BackpressureDBPath: "  ", BridgeDBPath: " " + fallback + " "}}
	c.recordQueueBackpressure(q, now)
	if got := readBackpressure(fallback); len(got) != 1 || got[0].Queued != 1 {
		t.Fatalf("fallback sample = %+v", got)
	}

	// 两者皆配:写 BackpressureDBPath,不写 BridgeDBPath。
	primary := filepath.Join(t.TempDir(), "primary.db")
	bridge := filepath.Join(t.TempDir(), "bridge.db")
	c2 := &Collector{cfg: Config{BackpressureDBPath: primary, BridgeDBPath: bridge}}
	c2.recordQueueBackpressure(q, now)
	if got := readBackpressure(primary); len(got) != 1 {
		t.Fatalf("primary sample = %+v", got)
	}
	if _, err := os.Stat(bridge); !os.IsNotExist(err) {
		t.Fatalf("bridge db should not be created, stat err = %v", err)
	}

	// 两者皆空白:不写、不崩。
	c3 := &Collector{cfg: Config{BackpressureDBPath: " ", BridgeDBPath: "\t"}}
	c3.recordQueueBackpressure(q, now)
}

func TestRecordQueueBackpressureOldestAndGuards(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	path := filepath.Join(t.TempDir(), "bp.db")
	c := &Collector{cfg: Config{BackpressureDBPath: path}}
	// oldest 取最大 ElapsedS(不在末尾),负 elapsed 不拉低。
	q := QueueState{
		Available: true, QueuedN: 4, RunningN: 0,
		Queued: []QueueItem{
			{PID: 1, ElapsedS: 10}, {PID: 2, ElapsedS: 120},
			{PID: 3, ElapsedS: -5}, {PID: 4, ElapsedS: 60},
		},
	}
	c.recordQueueBackpressure(q, now)
	got := readBackpressure(path)
	if len(got) != 1 || got[0].OldestAgeMS != 120_000 || got[0].Running != 0 || got[0].Queued != 4 {
		t.Fatalf("sample = %+v; want oldest 120000", got)
	}
	// 全零 elapsed -> oldest 0(真实空等,非缺失)。
	q.Queued = []QueueItem{{PID: 5, ElapsedS: 0}}
	c.recordQueueBackpressure(q, now.Add(time.Second))
	if got = readBackpressure(path); len(got) != 1 || got[0].OldestAgeMS != 0 {
		t.Fatalf("zero-elapsed sample = %+v", got)
	}
	// nil collector 静默。
	var nilC *Collector
	nilC.recordQueueBackpressure(q, now)
	// 坏路径(父目录不存在)静默降级,不 panic。
	bad := &Collector{cfg: Config{BackpressureDBPath: filepath.Join(t.TempDir(), "nope", "bp.db")}}
	bad.recordQueueBackpressure(q, now)
	// 负计数被 Record 拒绝:不落假样本(旧样本保持)。
	q.QueuedN = -1
	c.recordQueueBackpressure(q, now.Add(2*time.Second))
	if got = readBackpressure(path); len(got) != 1 || got[0].Queued != 4 {
		t.Fatalf("negative-count sample = %+v; want previous kept", got)
	}
}

func TestReadBackpressureEmptyAndBadPath(t *testing.T) {
	if got := readBackpressure(""); got != nil {
		t.Fatalf("empty path = %+v; want nil", got)
	}
	if got := readBackpressure(filepath.Join(t.TempDir(), "missing.db")); len(got) != 0 {
		t.Fatalf("missing db = %+v; want empty", got)
	}
	// 非 DB 文件:空,不崩。
	junk := filepath.Join(t.TempDir(), "junk.db")
	if err := os.WriteFile(junk, []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readBackpressure(junk); len(got) != 0 {
		t.Fatalf("junk db = %+v; want empty", got)
	}
}
