//go:build linux

package tasklog

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func procRChar(t *testing.T) int64 {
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

func TestReadDoesNotFullRescanOnAppend(t *testing.T) {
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
	// 先读一次预热进程内游标（修前无缓存，但无妨）。
	if _, err := Read(path, 5); err != nil {
		t.Fatal(err)
	}
	if err := Append(path, Record{Phase: "end", Trace: "fresh", StartedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	before := procRChar(t)
	recs, err := Read(path, 5)
	after := procRChar(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) == 0 || recs[0].Trace != "fresh" {
		t.Fatalf("fresh record not visible: %+v", recs[0])
	}
	delta := after - before
	if delta > st.Size()/4 {
		t.Fatalf("Read rescanned full history on small append: rchar delta=%d bytes (file size=%d)", delta, st.Size())
	}
}
