package laneinbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func writeEvent(t *testing.T, root, lane string, seq int, kind, summary string) {
	t.Helper()
	dir := filepath.Join(root, lane)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, itoa(seq)+"-"+kind+"-20261216T010203Z.json")
	payload := `{"summary":"` + summary + `","branch":"fix/x","commit":"abc123"}`
	if err := os.WriteFile(name, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func testWatcher(t *testing.T, clk *fakeClock) (*Watcher, string, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "lane-inbox")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	wmPath := filepath.Join(base, WatermarkFileName)
	w := New(Config{
		Root:          root,
		WatermarkPath: wmPath,
		Debounce:      60 * time.Second,
		Now:           clk.Now,
	})
	return w, root, wmPath
}

func pollBaseline(t *testing.T, w *Watcher) Status {
	t.Helper()
	batch, st := w.Poll()
	if batch.Woken {
		t.Fatalf("baseline poll woke: %+v", batch)
	}
	if !st.Baseline || !st.Available {
		t.Fatalf("baseline status = %+v", st)
	}
	return st
}

func TestPollNewSeqTriggersAfterDebounce(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, _ := testWatcher(t, clk)

	writeEvent(t, root, "lane-a", 1, "start", "began")
	st := pollBaseline(t, w)
	if st.Watermark["lane-a"] != 1 {
		t.Fatalf("baseline watermark = %v, want lane-a=1", st.Watermark)
	}

	writeEvent(t, root, "lane-a", 2, "done", "finished")
	batch, _ := w.Poll()
	if batch.Woken {
		t.Fatal("woke inside debounce window")
	}
	clk.Advance(59 * time.Second)
	if batch, _ := w.Poll(); batch.Woken {
		t.Fatal("woke at +59s, debounce is 60s")
	}
	clk.Advance(2 * time.Second)
	batch, st = w.Poll()
	if !batch.Woken {
		t.Fatal("did not wake after debounce elapsed")
	}
	if len(batch.Events) != 1 || batch.Events[0].Kind != "done" || batch.Events[0].Seq != 2 {
		t.Fatalf("batch events = %+v", batch.Events)
	}
	if batch.Events[0].Summary != "finished" {
		t.Fatalf("payload summary not parsed: %+v", batch.Events[0])
	}
	if len(batch.Lanes) != 1 || batch.Lanes[0] != "lane-a" {
		t.Fatalf("batch lanes = %v", batch.Lanes)
	}
	if st.Watermark["lane-a"] != 2 {
		t.Fatalf("watermark after wake = %v, want 2", st.Watermark)
	}
	if len(st.Pending) != 0 {
		t.Fatalf("pending after wake = %+v", st.Pending)
	}
}

func TestPollDebounceCoalescesBurst(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, _ := testWatcher(t, clk)
	pollBaseline(t, w)

	writeEvent(t, root, "lane-a", 1, "done", "a done")
	writeEvent(t, root, "lane-b", 1, "blocked", "b blocked")
	if batch, _ := w.Poll(); batch.Woken {
		t.Fatal("woke immediately on discovery")
	}
	clk.Advance(30 * time.Second)
	writeEvent(t, root, "lane-a", 2, "done", "a done again")
	if batch, _ := w.Poll(); batch.Woken {
		t.Fatal("woke at +30s")
	}
	clk.Advance(30 * time.Second)
	if batch, _ := w.Poll(); batch.Woken {
		t.Fatal("woke without a full quiet window after last event")
	}
	clk.Advance(31 * time.Second)
	batch, st := w.Poll()
	if !batch.Woken {
		t.Fatal("burst did not wake after quiet window")
	}
	if len(batch.Events) != 3 {
		t.Fatalf("coalesced events = %+v, want all 3", batch.Events)
	}
	if len(batch.Lanes) != 2 {
		t.Fatalf("batch lanes = %v, want lane-a+lane-b", batch.Lanes)
	}
	if st.Watermark["lane-a"] != 2 || st.Watermark["lane-b"] != 1 {
		t.Fatalf("watermarks = %v", st.Watermark)
	}
}

func TestRestartWatermarkNoReplay(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, wmPath := testWatcher(t, clk)
	pollBaseline(t, w)

	writeEvent(t, root, "lane-a", 1, "done", "finished")
	w.Poll()
	clk.Advance(61 * time.Second)
	if batch, _ := w.Poll(); !batch.Woken {
		t.Fatal("pre-restart poll did not wake")
	}
	if _, err := os.Stat(wmPath); err != nil {
		t.Fatalf("watermark not persisted: %v", err)
	}

	w2 := New(Config{Root: root, WatermarkPath: wmPath, Debounce: 60 * time.Second, Now: clk.Now})
	clk.Advance(time.Hour)
	if batch, st := w2.Poll(); batch.Woken {
		t.Fatalf("restart replayed emitted wake: %+v (status %+v)", batch, st)
	}

	writeEvent(t, root, "lane-a", 2, "done", "second")
	w2.Poll()
	w3 := New(Config{Root: root, WatermarkPath: wmPath, Debounce: 60 * time.Second, Now: clk.Now})
	if batch, _ := w3.Poll(); batch.Woken {
		t.Fatal("restarted watcher woke inside debounce")
	}
	clk.Advance(61 * time.Second)
	if batch, _ := w3.Poll(); !batch.Woken {
		t.Fatal("pending wake lost across restart")
	}
	if batch, _ := w3.Poll(); batch.Woken {
		t.Fatal("wake fired twice")
	}
}

func TestPendingDebounceSurvivesProcessRestart(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, wmPath := testWatcher(t, clk)
	pollBaseline(t, w)

	writeEvent(t, root, "lane-a", 1, "done", "finished")
	if batch, _ := w.Poll(); batch.Woken {
		t.Fatal("woke on discovery poll")
	}
	w2 := New(Config{Root: root, WatermarkPath: wmPath, Debounce: 60 * time.Second, Now: clk.Now})
	clk.Advance(61 * time.Second)
	batch, _ := w2.Poll()
	if !batch.Woken {
		t.Fatal("first poll after restart did not resume persisted debounce clock")
	}
	if len(batch.Events) != 1 || batch.Events[0].Seq != 1 {
		t.Fatalf("events = %+v", batch.Events)
	}
	writeEvent(t, root, "lane-a", 2, "blocked", "stuck")
	if batch, _ := w2.Poll(); batch.Woken {
		t.Fatal("new event woke without debounce after restart")
	}
	clk.Advance(61 * time.Second)
	if batch, _ := w2.Poll(); !batch.Woken {
		t.Fatal("new event did not wake after its debounce")
	}
}

func TestPollMissingDirectoryFailOpen(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, wmPath := testWatcher(t, clk)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	batch, st := w.Poll()
	if batch.Woken {
		t.Fatal("missing dir woke")
	}
	if st.Available {
		t.Fatalf("missing dir reported available: %+v", st)
	}
	if !strings.Contains(strings.Join(st.Errors, "\n"), "lane-inbox") {
		t.Fatalf("errors do not mention lane-inbox: %v", st.Errors)
	}
	if _, err := os.Stat(wmPath); err != nil {
		t.Fatalf("baseline watermark not persisted on missing dir: %v", err)
	}

	writeEvent(t, root, "lane-a", 5, "done", "old done")
	batch, _ = w.Poll()
	if batch.Woken {
		t.Fatal("replayed history after inbox appeared")
	}
	writeEvent(t, root, "lane-a", 6, "done", "new done")
	w.Poll()
	clk.Advance(61 * time.Second)
	if batch, _ := w.Poll(); !batch.Woken {
		t.Fatal("new event after missing-dir period did not wake")
	}
}

func TestPeekDoesNotConsume(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, wmPath := testWatcher(t, clk)

	st := w.Peek()
	if !st.Baseline || !st.Available {
		t.Fatalf("pre-poll peek = %+v", st)
	}
	if _, err := os.Stat(wmPath); !os.IsNotExist(err) {
		t.Fatalf("peek created watermark file (err=%v)", err)
	}

	pollBaseline(t, w)
	writeEvent(t, root, "lane-a", 1, "done", "finished")
	for i := 0; i < 3; i++ {
		st = w.Peek()
		if len(st.Pending) != 1 || st.Pending[0].Seq != 1 {
			t.Fatalf("peek %d pending = %+v, want the done event", i, st.Pending)
		}
		if st.Watermark["lane-a"] != 0 {
			t.Fatalf("peek advanced watermark: %v", st.Watermark)
		}
	}
	clk.Advance(61 * time.Second)
	if batch, _ := w.Poll(); batch.Woken {
		t.Fatal("wake fired on discovery poll without debounce")
	}
	clk.Advance(61 * time.Second)
	if batch, _ := w.Poll(); !batch.Woken {
		t.Fatal("peek consumed the wake; poll did not fire")
	}
}

func TestProgressEventsAdvanceSilently(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, _ := testWatcher(t, clk)
	pollBaseline(t, w)

	writeEvent(t, root, "lane-a", 1, "start", "began")
	writeEvent(t, root, "lane-a", 2, "milestone", "halfway")
	batch, st := w.Poll()
	if batch.Woken {
		t.Fatal("progress events woke")
	}
	if st.Watermark["lane-a"] != 2 {
		t.Fatalf("watermark did not advance past progress events: %v", st.Watermark)
	}
	clk.Advance(time.Hour)
	if batch, _ := w.Poll(); batch.Woken {
		t.Fatal("progress events woke late")
	}
}

func TestCorruptWatermarkFailOpen(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, wmPath := testWatcher(t, clk)
	writeEvent(t, root, "lane-a", 5, "done", "old")

	if err := os.WriteFile(wmPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	batch, st := w.Poll()
	if batch.Woken {
		t.Fatal("corrupt watermark replayed history")
	}
	if st.Watermark["lane-a"] != 5 {
		t.Fatalf("corrupt watermark did not baseline: %+v", st)
	}
	if !strings.Contains(strings.Join(st.Errors, "\n"), "watermark:") {
		t.Fatalf("corrupt watermark error not reported: %v", st.Errors)
	}
	w2 := New(Config{Root: root, WatermarkPath: wmPath, Debounce: 60 * time.Second, Now: clk.Now})
	if _, st2 := w2.Poll(); strings.Contains(strings.Join(st2.Errors, "\n"), "watermark:") {
		t.Fatalf("rewritten watermark still reported corrupt: %v", st2.Errors)
	}
}

func TestMalformedPayloadStillWakes(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	w, root, _ := testWatcher(t, clk)
	pollBaseline(t, w)

	dir := filepath.Join(root, "lane-a")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "1-done-20261216T010203Z.json")
	if err := os.WriteFile(name, []byte("not json at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Poll()
	clk.Advance(61 * time.Second)
	batch, _ := w.Poll()
	if !batch.Woken {
		t.Fatal("malformed payload suppressed the wake")
	}
	if batch.Events[0].ParseErr == "" {
		t.Fatalf("parse error not recorded: %+v", batch.Events[0])
	}
}

func TestDefaultPaths(t *testing.T) {
	t.Setenv("BRIDGE_STATE_DIR", "/tmp/some-state")
	if got := DefaultRoot(); got != "/tmp/some-state/lane-inbox" {
		t.Fatalf("DefaultRoot = %s", got)
	}
	if got := DefaultWatermarkPath("/tmp/some-state/lane-inbox"); got != "/tmp/some-state/"+WatermarkFileName {
		t.Fatalf("DefaultWatermarkPath = %s", got)
	}
}
