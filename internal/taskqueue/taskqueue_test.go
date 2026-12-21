package taskqueue

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFIFOEnqueueHeadLeave(t *testing.T) {
	q := Open(filepath.Join(t.TempDir(), "queue.json"))
	for _, id := range []string{"a", "b", "c"} {
		if _, err := q.Enqueue(Ticket{ID: id, PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
			t.Fatal(err)
		}
	}
	head, pos, total, err := q.Head("a")
	if err != nil || !head || pos != 0 || total != 3 {
		t.Fatalf("a: head=%v pos=%d total=%d err=%v", head, pos, total, err)
	}
	head, pos, total, err = q.Head("b")
	if err != nil || head || pos != 1 || total != 3 {
		t.Fatalf("b: head=%v pos=%d total=%d err=%v", head, pos, total, err)
	}
	if err := q.Leave("a"); err != nil {
		t.Fatal(err)
	}
	head, pos, _, err = q.Head("b")
	if err != nil || !head || pos != 0 {
		t.Fatalf("b after leave: head=%v pos=%d err=%v", head, pos, err)
	}
	// 重复 enqueue 不应插队。
	if _, err := q.Enqueue(Ticket{ID: "c", PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
		t.Fatal(err)
	}
	head, pos, _, err = q.Head("c")
	if err != nil || head || pos != 1 {
		t.Fatalf("c duplicate: head=%v pos=%d err=%v", head, pos, err)
	}
	// 不存在的票据应报错，而不是静默当成队首。
	if _, _, _, err := q.Head("nope"); err == nil {
		t.Fatal("未知 ticket 应报错")
	}
}

func TestReapDeadTickets(t *testing.T) {
	q := Open(filepath.Join(t.TempDir(), "queue.json"))
	// 999999 基本不可能存在；即便存在，starttime=1 也不会匹配。
	if _, err := q.Enqueue(Ticket{ID: "dead", PID: 999999, StartTicks: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(Ticket{ID: "live", PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
		t.Fatal(err)
	}
	head, pos, total, err := q.Head("live")
	if err != nil || !head || pos != 0 || total != 1 {
		t.Fatalf("head=%v pos=%d total=%d err=%v", head, pos, total, err)
	}
	snap, err := q.Snapshot()
	if err != nil || len(snap) != 1 || snap[0].ID != "live" {
		t.Fatalf("snapshot=%+v err=%v", snap, err)
	}
}

func TestCorruptQueueRebuilds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := Open(path)
	if _, err := q.Enqueue(Ticket{ID: "a", PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
		t.Fatal(err)
	}
	head, pos, total, err := q.Head("a")
	if err != nil || !head || pos != 0 || total != 1 {
		t.Fatalf("head=%v pos=%d total=%d err=%v", head, pos, total, err)
	}
}

func TestQueueFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.json")
	q := Open(path)
	if _, err := q.Enqueue(Ticket{ID: "a", PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode/stat: %v %v", st, err)
	}
}

func TestPriorityBeatsFIFO(t *testing.T) {
	q := Open(filepath.Join(t.TempDir(), "queue.json"))
	for _, tk := range []Ticket{
		{ID: "low", PID: os.Getpid(), StartTicks: SelfStartTicks(), Priority: 0},
		{ID: "high", PID: os.Getpid(), StartTicks: SelfStartTicks(), Priority: 10},
	} {
		if _, err := q.Enqueue(tk); err != nil {
			t.Fatal(err)
		}
	}
	head, pos, total, err := q.Head("high")
	if err != nil || !head || pos != 0 || total != 2 {
		t.Fatalf("high: head=%v pos=%d total=%d err=%v", head, pos, total, err)
	}
	head, pos, _, err = q.Head("low")
	if err != nil || head || pos != 1 {
		t.Fatalf("low: head=%v pos=%d err=%v", head, pos, err)
	}
	// 同优先级仍先到先得。
	if _, err := q.Enqueue(Ticket{ID: "same", PID: os.Getpid(), StartTicks: SelfStartTicks(), Priority: 0}); err != nil {
		t.Fatal(err)
	}
	if _, pos, _, err = q.Head("low"); err != nil || pos != 1 {
		t.Fatalf("low should stay before same: pos=%d err=%v", pos, err)
	}
	if _, pos, _, err = q.Head("same"); err != nil || pos != 2 {
		t.Fatalf("same: pos=%d err=%v", pos, err)
	}
}

func TestExpiredDeadlineReaped(t *testing.T) {
	q := Open(filepath.Join(t.TempDir(), "queue.json"))
	if _, err := q.Enqueue(Ticket{
		ID: "expired", PID: os.Getpid(), StartTicks: SelfStartTicks(),
		DeadlineMS: time.Now().Add(-time.Second).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(Ticket{ID: "live", PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
		t.Fatal(err)
	}
	if snap, err := q.Snapshot(); err != nil || len(snap) != 2 {
		t.Fatalf("readers should not reap; snapshot=%+v err=%v", snap, err)
	}
	_, _, total, err := q.Head("live")
	if err != nil || total != 1 {
		t.Fatalf("Head should reap; total=%d err=%v", total, err)
	}
}

func TestHeadUnchangedIsZeroWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.json")
	q := Open(path)
	if _, err := q.Enqueue(Ticket{ID: "a", PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path + ".lock"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stBefore, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		head, pos, total, err := q.Head("a")
		if err != nil || !head || pos != 0 || total != 1 {
			t.Fatalf("Head: head=%v pos=%d total=%d err=%v", head, pos, total, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stAfter, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || !stBefore.ModTime().Equal(stAfter.ModTime()) {
		t.Fatalf("Head rewrote unchanged queue: bytesEqual=%v mtimeBefore=%v mtimeAfter=%v",
			string(before) == string(after), stBefore.ModTime(), stAfter.ModTime())
	}
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("read-only Head created lock sidecar: err=%v", err)
	}
}
