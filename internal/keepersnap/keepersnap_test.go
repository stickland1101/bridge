package keepersnap

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

func writeTestFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func TestCollectAssemblesFields(t *testing.T) {
	root := t.TempDir()
	memPath := filepath.Join(root, "meminfo")
	writeTestFile(t, memPath, []byte("MemTotal: 4096000 kB\nMemAvailable: 1572864 kB\n"), 0o600)

	state := filepath.Join(root, "state")
	dispatchLock := filepath.Join(state, "dispatches.jsonl.lock")
	writeTestFile(t, dispatchLock, nil, 0o600)
	writeTestFile(t, filepath.Join(state, "tasks.jsonl.lock"), nil, 0o600)
	lf, err := os.OpenFile(dispatchLock, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := fslock.Lock(lf, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = fslock.Unlock(lf)
		_ = lf.Close()
	})

	trRoot := filepath.Join(root, "acp-transcripts")
	trDir := filepath.Join(trRoot, "pi-remote")
	tr1 := filepath.Join(trDir, "a.jsonl")
	tr2 := filepath.Join(trDir, "b.jsonl")
	writeTestFile(t, tr1, make([]byte, 100), 0o600)
	writeTestFile(t, tr2, make([]byte, 250), 0o600)
	tm1 := time.Unix(1700000000, 0)
	tm2 := time.Unix(1700000100, 0)
	if err := os.Chtimes(tr1, tm1, tm1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tr2, tm2, tm2); err != nil {
		t.Fatal(err)
	}

	inbox := filepath.Join(root, "lane-inbox")
	writeTestFile(t, filepath.Join(inbox, "lane-a", "1-start-20261216T010203Z.json"), []byte(`{}`), 0o600)
	writeTestFile(t, filepath.Join(inbox, "lane-a", "7-done-20261216T010204Z.json"), []byte(`{}`), 0o600)
	writeTestFile(t, filepath.Join(inbox, "lane-b", "3-milestone-20261216T010205Z.json"), []byte(`{}`), 0o600)
	// 非事件文件（Lane 状态文件）不应影响最大 seq。
	writeTestFile(t, filepath.Join(inbox, "lane-b", ".keeper-seen.json"), []byte(`{}`), 0o600)

	cfg := Config{
		DiskPath:        root,
		MeminfoPath:     memPath,
		StateDir:        state,
		TranscriptsPath: trRoot,
		InboxPath:       inbox,
		Now:             func() time.Time { return time.Unix(1700000500, 0) },
	}
	snap := Collect(cfg)

	if snap.V != Version || snap.TS != 1700000500 {
		t.Fatalf("header mismatch: v=%d ts=%d", snap.V, snap.TS)
	}
	if snap.DFFreeGB <= 0 {
		t.Fatalf("df_free_gb = %v, want > 0", snap.DFFreeGB)
	}
	if snap.MemAvailableMB != 1536 {
		t.Fatalf("mem_available_mb = %d, want 1536", snap.MemAvailableMB)
	}
	if got := snap.Locks["dispatch"]; !got.Exists || !got.Held || got.Path != dispatchLock {
		t.Fatalf("dispatch lock = %+v, want exists+held at %s", got, dispatchLock)
	}
	if got := snap.Locks["tasks"]; !got.Exists || got.Held {
		t.Fatalf("tasks lock = %+v, want exists+not held", got)
	}
	if got := snap.Locks["exec_queue"]; got.Exists || got.Held {
		t.Fatalf("exec_queue lock = %+v, want absent", got)
	}
	if snap.Transcripts.Path != trRoot || snap.Transcripts.Bytes != 350 || snap.Transcripts.Files != 2 {
		t.Fatalf("transcripts = %+v", snap.Transcripts)
	}
	if snap.Transcripts.Mtime != tm2.Unix() {
		t.Fatalf("transcripts.mtime = %d, want %d", snap.Transcripts.Mtime, tm2.Unix())
	}
	if snap.Inbox.Path != inbox || snap.Inbox.MaxSeq != 7 || snap.Inbox.Lanes != 2 || snap.Inbox.Files != 3 {
		t.Fatalf("inbox = %+v", snap.Inbox)
	}
	if len(snap.Errors) != 0 {
		t.Fatalf("errors = %v, want empty", snap.Errors)
	}
	if snap.Rev == "" {
		t.Fatal("rev must be populated")
	}
	if got := revOf(snap); got != snap.Rev {
		t.Fatalf("revOf(snap)=%s want %s", got, snap.Rev)
	}

	// 时间戳变化但内容不变时 rev 必须稳定；内容变化时 rev 必须变化。
	other := snap
	other.TS = snap.TS + 99
	if got := revOf(other); got != snap.Rev {
		t.Fatalf("rev changed on timestamp only: %s vs %s", got, snap.Rev)
	}
	other.Inbox.MaxSeq++
	if got := revOf(other); got == snap.Rev {
		t.Fatal("rev did not change after inbox content changed")
	}

	// JSON 字段名必须与 keeper 消费口径兼容。
	b, err := Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"df_free_gb", "mem_available_mb", "locks", "transcripts", "inbox", "errors", "rev"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("json missing %q: %s", key, b)
		}
	}
	if tr, ok := raw["transcripts"].(map[string]any); !ok || tr["bytes"] == nil || tr["mtime"] == nil {
		t.Fatalf("json transcripts missing bytes/mtime: %s", b)
	}
	if in, ok := raw["inbox"].(map[string]any); !ok || in["max_seq"] == nil {
		t.Fatalf("json inbox missing max_seq: %s", b)
	}
}

func TestCollectMissingPathsDegrade(t *testing.T) {
	root := t.TempDir()
	cfg := Config{
		DiskPath:        filepath.Join(root, "no-disk"),
		MeminfoPath:     filepath.Join(root, "no-meminfo"),
		StateDir:        filepath.Join(root, "no-state"),
		TranscriptsPath: filepath.Join(root, "no-transcripts"),
		InboxPath:       filepath.Join(root, "no-inbox"),
		Now:             func() time.Time { return time.Unix(1700000600, 0) },
	}
	snap := Collect(cfg)
	if snap.DFFreeGB != 0 || snap.MemAvailableMB != 0 {
		t.Fatalf("missing sources must zero values: df=%v mem=%d", snap.DFFreeGB, snap.MemAvailableMB)
	}
	if snap.Transcripts.Bytes != 0 || snap.Transcripts.Files != 0 || snap.Transcripts.Mtime != 0 {
		t.Fatalf("missing transcripts = %+v", snap.Transcripts)
	}
	if snap.Inbox.MaxSeq != 0 || snap.Inbox.Files != 0 || snap.Inbox.Lanes != 0 {
		t.Fatalf("missing inbox = %+v", snap.Inbox)
	}
	if snap.Locks == nil {
		t.Fatal("locks must be non-nil even when state dir is missing")
	}
	if got := snap.Locks["dispatch"]; got.Exists || got.Held || got.Error != "" {
		t.Fatalf("missing dispatch lock = %+v, want silent absent", got)
	}
	if snap.Errors == nil || len(snap.Errors) < 4 {
		t.Fatalf("errors = %v, want disk/meminfo/transcripts/inbox", snap.Errors)
	}
	joined := strings.Join(snap.Errors, "\n")
	for _, want := range []string{"disk:", "meminfo:", "transcripts:", "inbox:"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("errors missing %q: %v", want, snap.Errors)
		}
	}
	b, err := Marshal(snap)
	if err != nil {
		t.Fatalf("Marshal on degraded snapshot: %v", err)
	}
	if !strings.Contains(string(b), `"errors":[`) {
		t.Fatalf("degraded snapshot JSON missing errors: %s", b)
	}
}

func TestCollectInboxMalformedAndTranscriptsCap(t *testing.T) {
	root := t.TempDir()
	inbox := filepath.Join(root, "inbox")
	writeTestFile(t, filepath.Join(inbox, "lane-x", "4-blocked-20261216T020304Z.json"), []byte(`{}`), 0o600)
	writeTestFile(t, filepath.Join(inbox, "lane-x", "bad.json"), []byte(`{}`), 0o600)
	in, errs := collectInbox(inbox)
	if in.MaxSeq != 4 || in.Files != 1 || in.Lanes != 1 {
		t.Fatalf("inbox = %+v", in)
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "malformed") {
		t.Fatalf("inbox errs = %v, want one malformed warning", errs)
	}

	// 单文件转录根也应可统计。
	trFile := filepath.Join(root, "one.jsonl")
	writeTestFile(t, trFile, make([]byte, 42), 0o600)
	tr, trErrs := collectTranscripts(trFile)
	if len(trErrs) != 0 || tr.Bytes != 42 || tr.Files != 1 || tr.Mtime == 0 {
		t.Fatalf("single-file transcripts = %+v errs=%v", tr, trErrs)
	}
}
