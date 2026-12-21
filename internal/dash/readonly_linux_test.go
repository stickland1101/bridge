//go:build linux

package dash

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

func dashProcRChar(t *testing.T) int64 {
	t.Helper()
	f, err := os.Open("/proc/self/io")
	if err != nil {
		t.Skipf("/proc/self/io unavailable: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "rchar:") {
			n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "rchar:")), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatal("rchar not found in /proc/self/io")
	return 0
}

func TestDashExecQueueReadIsZeroWrite(t *testing.T) {
	dir := t.TempDir()
	qpath := filepath.Join(dir, "exec-queue.json")
	q := taskqueue.Open(qpath)
	if _, err := q.Enqueue(taskqueue.Ticket{
		ID: "readonly-q", PID: os.Getpid(), StartTicks: taskqueue.SelfStartTicks(),
		EstMB: 256,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(qpath + ".lock"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(qpath)
	if err != nil {
		t.Fatal(err)
	}
	stBefore, err := os.Stat(qpath)
	if err != nil {
		t.Fatal(err)
	}
	c := New(loadRouter(t, ""), Config{History: 10, ExecQueuePath: qpath})
	c.Refresh(context.Background())
	snap := c.Snapshot()
	if !snap.ExecQueueOn || snap.ExecQueueErr != "" || len(snap.ExecQueue) != 1 || snap.ExecQueue[0].ID != "readonly-q" {
		t.Fatalf("queue not observed: on=%v err=%q q=%+v", snap.ExecQueueOn, snap.ExecQueueErr, snap.ExecQueue)
	}
	after, err := os.ReadFile(qpath)
	if err != nil {
		t.Fatal(err)
	}
	stAfter, err := os.Stat(qpath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || !stBefore.ModTime().Equal(stAfter.ModTime()) {
		t.Fatalf("dash read mutated exec-queue: bytesEqual=%v mtimeBefore=%v mtimeAfter=%v",
			string(before) == string(after), stBefore.ModTime(), stAfter.ModTime())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "exec-queue.json" {
		t.Fatalf("dash read created queue sidecars: %v", entries)
	}
}

func TestDashRefreshDoesNotRescanTasklog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.jsonl")
	var buf strings.Builder
	for i := 0; i < 12000; i++ {
		fmt.Fprintf(&buf, "{\"phase\":\"end\",\"trace\":\"old-%05d\",\"started_at\":%d}\n", i, 1700000000000+i)
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() < 512<<10 {
		t.Fatalf("fixture too small: %d", st.Size())
	}
	c := New(loadRouter(t, ""), Config{History: 10, TasksPath: path, TasksN: 5})
	c.Refresh(context.Background())
	if err := tasklog.Append(path, tasklog.Record{
		Phase: "end", Trace: "fresh-dash", Kind: "exec",
		StartedAt: time.Now().UnixMilli(), EndedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	before := dashProcRChar(t)
	c.Refresh(context.Background())
	after := dashProcRChar(t)
	snap := c.Snapshot()
	if !snap.TasksOn || snap.TasksErr != "" || len(snap.Tasks) == 0 || snap.Tasks[0].Trace != "fresh-dash" {
		t.Fatalf("fresh task not visible: on=%v err=%q tasks=%+v", snap.TasksOn, snap.TasksErr, snap.Tasks)
	}
	delta := after - before
	if delta > st.Size()/4 {
		t.Fatalf("dash Refresh rescanned full tasklog on small append: rchar delta=%d bytes (file size=%d)", delta, st.Size())
	}
}
