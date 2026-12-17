package tasklog

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppendReadMergesPhases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	start := Record{Phase: "start", Trace: "t1", Kind: "exec", Backend: "colab",
		Mode: "remote", Argv0: "go", EstMB: 800, StartedAt: 10, Reason: "ready"}
	end := Record{Phase: "end", Trace: "t1", ExitCode: 3, DurMS: 1200,
		RemotePID: 42, PeakRSSMB: 512, Truncated: true, EndedAt: 11}
	if err := Append(path, start); err != nil {
		t.Fatal(err)
	}
	if err := Append(path, end); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got=%+v", got)
	}
	r := got[0]
	if r.Phase != "end" || r.ExitCode != 3 || r.DurMS != 1200 || r.RemotePID != 42 ||
		r.PeakRSSMB != 512 || !r.Truncated || r.Argv0 != "go" || r.Backend != "colab" {
		t.Fatalf("merge=%+v", r)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode/stat: %v %v", st, err)
	}
}

func TestReadSkipsBrokenAndOrdersNewest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	_ = Append(path, Record{Phase: "start", Trace: "old", StartedAt: 1})
	_ = Append(path, Record{Phase: "start", Trace: "new", StartedAt: 2})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("not json\n{\"trace\":\"\",\"phase\":\"start\"}\n")
	f.Close()
	got, err := Read(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Trace != "new" {
		t.Fatalf("got=%+v", got)
	}
}

func TestReadMissingIsEmpty(t *testing.T) {
	got, err := Read(filepath.Join(t.TempDir(), "nope.jsonl"), 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

func TestAppendRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	old := MaxBytes
	MaxBytes = 50
	t.Cleanup(func() { MaxBytes = old })
	for i := 0; i < 3; i++ {
		if err := Append(path, Record{Phase: "start", Trace: "t", StartedAt: int64(i), Error: "0123456789012345678901234567890123456789"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("应有轮转文件: %v", err)
	}
	got, err := Read(path, 0)
	if err != nil || len(got) == 0 {
		t.Fatalf("轮转后当前文件应可读: %v %v", got, err)
	}
}

func TestTailBufferKeepsLastBytes(t *testing.T) {
	tb := NewTail(10)
	_, _ = tb.Write([]byte("0123456789abc"))
	if got := tb.String(); got != "3456789abc" {
		t.Fatalf("tail=%q", got)
	}
	_, _ = tb.Write([]byte("XYZ"))
	if got := tb.String(); got != "6789abcXYZ" {
		t.Fatalf("tail=%q", got)
	}
}

func TestStderrTailMerges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	_ = Append(path, Record{Phase: "start", Trace: "t", StartedAt: 1})
	_ = Append(path, Record{Phase: "end", Trace: "t", StderrTail: "boom", ExitCode: 3, EndedAt: 2})
	recs, err := Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].StderrTail != "boom" || recs[0].ExitCode != 3 {
		t.Fatalf("recs=%+v err=%v", recs, err)
	}
}

func TestReadMergesFallbackAttempts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	base := int64(1700000000000)
	rows := []Record{
		{Phase: "start", Trace: "tr-f", Kind: "exec", Backend: "colab", Mode: "remote",
			StartedAt: base, QueuedMS: 500},
		{Phase: "end", Trace: "tr-f", Backend: "colab", Mode: "remote",
			ExitCode: 1, Error: "503", ErrorCode: "backend_unavailable",
			EndedAt: base + 100, DurMS: 100, RemotePID: 11, PeakRSSMB: 20},
		{Phase: "start", Trace: "tr-f", Kind: "exec", Backend: "agent", Mode: "remote",
			FallbackFrom: "colab", Reason: "ready"},
		{Phase: "end", Trace: "tr-f", Backend: "agent", Mode: "remote",
			ExitCode: 0, EndedAt: base + 300, DurMS: 200},
	}
	for _, r := range rows {
		if err := Append(path, r); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := Read(path, 10)
	if err != nil || len(recs) != 1 {
		t.Fatalf("Read = %+v err=%v", recs, err)
	}
	got := recs[0]
	if got.Backend != "agent" || got.FallbackFrom != "colab" {
		t.Fatalf("fallback 上下文错误: %+v", got)
	}
	if got.ExitCode != 0 || got.Error != "" || got.ErrorCode != "" {
		t.Fatalf("成功记录不应保留上次失败: %+v", got)
	}
	if got.StartedAt != base || got.QueuedMS != 500 {
		t.Fatalf("首次开始/排队时间丢失: %+v", got)
	}
	if got.DurMS != 200 || got.RemotePID != 0 || got.PeakRSSMB != 0 {
		t.Fatalf("最终尝试字段错误: %+v", got)
	}
}

func TestReadIncrementalCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	if err := Append(path, Record{
		Phase: "start", Trace: "big", StartedAt: 1,
		Reason: strings.Repeat("x", 128<<10),
	}); err != nil {
		t.Fatal(err)
	}
	recs, err := Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].Trace != "big" {
		t.Fatalf("initial Read=%+v err=%v", recs, err)
	}
	st1, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	firstSize := st1.Size()

	type span struct{ off, n int64 }
	var spans []span
	oldHook := readSpanHook
	readSpanHook = func(p string, off, n int64) {
		if p == path {
			spans = append(spans, span{off, n})
		}
	}
	t.Cleanup(func() { readSpanHook = oldHook })

	if err := Append(path, Record{Phase: "end", Trace: "big", ExitCode: 7, EndedAt: 2}); err != nil {
		t.Fatal(err)
	}
	st2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	newBytes := st2.Size() - firstSize
	recs, err = Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].Phase != "end" || recs[0].ExitCode != 7 || len(recs[0].Reason) != 128<<10 {
		t.Fatalf("incremental Read=%+v err=%v", recs, err)
	}
	if len(spans) != 1 || spans[0].off != firstSize || spans[0].n != newBytes {
		t.Fatalf("incremental read spans=%+v, want offset=%d n=%d", spans, firstSize, newBytes)
	}
	if newBytes >= 4096 {
		t.Fatalf("test fixture too small to prove no full rescan: newBytes=%d", newBytes)
	}

	spans = nil
	recs, err = Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].ExitCode != 7 {
		t.Fatalf("repeat Read=%+v err=%v", recs, err)
	}
	if len(spans) != 0 {
		t.Fatalf("unchanged Read scanned bytes: %+v", spans)
	}
}

func TestReadDetectsOverwriteAndRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.jsonl")
	lineA := "{\"phase\":\"start\",\"trace\":\"aa\",\"started_at\":1}\n"
	lineB := strings.Replace(lineA, "\"aa\"", "\"bb\"", 1)
	if len(lineA) != len(lineB) {
		t.Fatalf("fixture lines must have same size")
	}
	if err := os.WriteFile(path, []byte(lineA), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].Trace != "aa" {
		t.Fatalf("Read A=%+v err=%v", recs, err)
	}
	// 同 inode、同大小的覆盖写：tail 指纹必须发现并重扫。
	if err := os.WriteFile(path, []byte(lineB), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err = Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].Trace != "bb" {
		t.Fatalf("Read overwritten=%+v err=%v", recs, err)
	}
	// 轮转：旧文件改名 .1，新文件从头读，不能粘旧 trace。
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	lineC := "{\"phase\":\"start\",\"trace\":\"rot\",\"started_at\":3}\n"
	if err := os.WriteFile(path, []byte(lineC), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err = Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].Trace != "rot" {
		t.Fatalf("Read rotated=%+v err=%v", recs, err)
	}
	// 截断为更短文件也必须重置游标。
	lineD := "{\"phase\":\"start\",\"trace\":\"d\",\"started_at\":4}\n"
	if err := os.WriteFile(path, []byte(lineD), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err = Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].Trace != "d" {
		t.Fatalf("Read truncated=%+v err=%v", recs, err)
	}
}

func TestReadWaitsForCompleteLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.jsonl")
	if err := Append(path, Record{Phase: "start", Trace: "first", StartedAt: 1}); err != nil {
		t.Fatal(err)
	}
	recs, err := Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].Trace != "first" {
		t.Fatalf("initial Read=%+v err=%v", recs, err)
	}
	line := `{"phase":"end","trace":"first","exit_code":9,"ended_at":2}`
	half := len(line) / 2
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line[:half]); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	recs, err = Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].ExitCode != 0 {
		t.Fatalf("partial line should not apply: %+v err=%v", recs, err)
	}
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line[half:] + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	recs, err = Read(path, 0)
	if err != nil || len(recs) != 1 || recs[0].ExitCode != 9 {
		t.Fatalf("completed line Read=%+v err=%v", recs, err)
	}
}

func TestReadIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.jsonl")
	fixture := []byte("{\"phase\":\"start\",\"trace\":\"r\",\"started_at\":1}\n")
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	entriesBefore, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := Read(path, 0); err != nil {
			t.Fatal(err)
		}
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	entriesAfter, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) || beforeInfo.Mode() != afterInfo.Mode() {
		t.Fatalf("Read mutated tasks file")
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("Read created sidecar files: before=%d after=%d", len(entriesBefore), len(entriesAfter))
	}
	for _, e := range entriesAfter {
		if e.Name() != "tasks.jsonl" {
			t.Fatalf("Read created unexpected entry %q", e.Name())
		}
	}
	missing := filepath.Join(dir, "missing.jsonl")
	if recs, err := Read(missing, 0); err != nil || len(recs) != 0 {
		t.Fatalf("missing Read=%+v err=%v", recs, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("Read created missing file or lock: %v", err)
	}
}
