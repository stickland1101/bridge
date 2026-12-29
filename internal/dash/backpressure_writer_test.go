package dash

import (
	"path/filepath"
	"testing"
	"time"
)

// trunk-gate-12 writer: Refresh 周期把 heavy-queue 状态写成背压样本入 DB,
// dash Snapshot 读回同一行(契约);队列不可用时不写假 0(UNKNOWN 保持缺失)。
func TestRecordQueueBackpressureWritesSample(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bp.db")
	c := &Collector{cfg: Config{BackpressureDBPath: path}}
	now := time.UnixMilli(1_700_000_000_000)
	q := QueueState{
		Available: true, RunningN: 2, QueuedN: 3,
		Queued: []QueueItem{{PID: 11, ElapsedS: 30}, {PID: 12, ElapsedS: 90}},
	}
	c.recordQueueBackpressure(q, now)
	got := readBackpressure(path)
	if len(got) != 1 {
		t.Fatalf("samples = %+v; want 1", got)
	}
	want := got[0]
	if want.Subject != "heavy-queue" || want.Queued != 3 || want.Running != 2 ||
		want.OldestAgeMS != 90_000 || want.Snoozed != 0 || want.ObservedAtMS != now.UnixMilli() {
		t.Fatalf("sample = %+v", want)
	}
	// 第二轮替换而非追加:计数更新、仍一行。
	q.QueuedN, q.Queued = 0, nil
	c.recordQueueBackpressure(q, now.Add(time.Minute))
	got = readBackpressure(path)
	if len(got) != 1 || got[0].Queued != 0 || got[0].ObservedAtMS != now.Add(time.Minute).UnixMilli() {
		t.Fatalf("replaced sample = %+v", got)
	}
}

func TestRecordQueueBackpressureSkipsUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bp.db")
	c := &Collector{cfg: Config{BackpressureDBPath: path}}
	c.recordQueueBackpressure(QueueState{Available: false, Missing: true}, time.Now())
	if got := readBackpressure(path); len(got) != 0 {
		t.Fatalf("unavailable queue wrote %+v; want no sample (UNKNOWN)", got)
	}
	// 未配置写入路径:静默不写、不建 DB。
	c2 := &Collector{cfg: Config{}}
	c2.recordQueueBackpressure(QueueState{Available: true, QueuedN: 1}, time.Now())
}
