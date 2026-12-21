package a2a

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func testMeta(t *testing.T, logical string, data []byte) FileMeta {
	t.Helper()
	sum := sha256.Sum256(data)
	m := FileMeta{
		LogicalPath: logical,
		SHA256:      hex.EncodeToString(sum[:]),
		Size:        int64(len(data)),
		MTime:       time.Unix(1_700_000_000, 0).UTC(),
		Backend:     "colab-c",
		TaskID:      "task-1",
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("meta: %v", err)
	}
	return m
}

func TestValidateLogicalPath(t *testing.T) {
	valid := []string{
		"README.md",
		"repo/a/b.txt",
		"dir/with space/file.txt",
		"unicode/文件.txt",
	}
	for _, p := range valid {
		if err := ValidateLogicalPath(p); err != nil {
			t.Errorf("valid path %q rejected: %v", p, err)
		}
	}
	invalid := map[string]error{
		"":            ErrInvalidLogicalPath,
		"/etc/passwd": ErrAbsolutePath,
		"/":           ErrAbsolutePath,
		"../escape":   ErrInvalidLogicalPath,
		"a/../../b":   ErrInvalidLogicalPath,
		"a/./b":       ErrInvalidLogicalPath,
		"./a":         ErrInvalidLogicalPath,
		"a//b":        ErrInvalidLogicalPath,
		"..":          ErrInvalidLogicalPath,
		".":           ErrInvalidLogicalPath,
		`a\b`:         ErrAbsolutePath,
		`..\escape`:   ErrAbsolutePath,
		"C:/windows":  ErrAbsolutePath,
		"D:\\data":    ErrAbsolutePath,
		"a\x00b":      ErrInvalidLogicalPath,
	}
	for p, want := range invalid {
		err := ValidateLogicalPath(p)
		if !errors.Is(err, want) {
			t.Errorf("path %q: got %v, want %v", p, err, want)
		}
	}
}

func TestResolvePathStaysUnderRoot(t *testing.T) {
	root := t.TempDir()
	got, err := ResolvePath(root, "a/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, root) {
		t.Fatalf("resolved outside root: %s", got)
	}
	if _, err := ResolvePath(root, "../../etc/passwd"); err == nil {
		t.Fatal("escape was accepted")
	}
}

func TestFileMetaRoundTrip(t *testing.T) {
	data := []byte("hello artifact\n")
	meta := testMeta(t, "src/hello.txt", data)

	art, err := FileArtifact(meta, data, nil, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(art)
	if err != nil {
		t.Fatal(err)
	}
	var decoded a2a.Artifact
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	got, err := FileMetaFromArtifact(&decoded)
	if err != nil {
		t.Fatal(err)
	}
	if got.LogicalPath != meta.LogicalPath || got.SHA256 != meta.SHA256 || got.Size != meta.Size {
		t.Fatalf("round trip mismatch: %+v vs %+v", got, meta)
	}
	if !got.MTime.Equal(meta.MTime) {
		t.Fatalf("mtime mismatch: %v vs %v", got.MTime, meta.MTime)
	}
	if got.Backend != meta.Backend || got.TaskID != meta.TaskID {
		t.Fatalf("backend/task mismatch: %+v", got)
	}
}

func TestChunkStreamRoundTrip(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 40_000) // 640 KiB
	meta := testMeta(t, "build/out.bin", data)
	enc := &ChunkEncoder{Meta: meta, TaskID: "task-1", ChunkSize: 64 << 10}
	events, err := enc.Encode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 {
		t.Fatalf("expected multiple chunks, got %d", len(events))
	}
	if events[0].Append {
		t.Fatal("first chunk must have append=false")
	}
	if events[0].LastChunk {
		t.Fatal("first chunk must not be last")
	}
	for i := 1; i < len(events); i++ {
		if !events[i].Append {
			t.Fatalf("chunk %d append=false", i)
		}
	}
	if !events[len(events)-1].LastChunk {
		t.Fatal("final chunk missing lastChunk")
	}

	root := t.TempDir()
	rx, err := NewChunkReceiver(root, meta)
	if err != nil {
		t.Fatal(err)
	}
	for i, ev := range events {
		done, err := rx.Apply(ev)
		if err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
		if done != (i == len(events)-1) {
			t.Fatalf("chunk %d done=%v", i, done)
		}
	}
	got, err := os.ReadFile(filepath.Join(root, "build/out.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("reassembled bytes differ")
	}
	info, err := os.Stat(filepath.Join(root, "build/out.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(meta.MTime) {
		t.Fatalf("mtime not restored: %v", info.ModTime())
	}
}

func TestChunkStreamEmptyFile(t *testing.T) {
	meta := testMeta(t, "empty.txt", nil)
	events, err := (&ChunkEncoder{Meta: meta, TaskID: "task-1"}).Encode(bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || !events[0].LastChunk || events[0].Append {
		t.Fatalf("unexpected empty stream: %+v", events)
	}
	root := t.TempDir()
	rx, err := NewChunkReceiver(root, meta)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := rx.Apply(events[0]); err != nil || !done {
		t.Fatalf("empty apply: done=%v err=%v", done, err)
	}
	info, err := os.Stat(filepath.Join(root, "empty.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 0 {
		t.Fatalf("size=%d", info.Size())
	}
}

func corruptRaw(t *testing.T, ev *a2a.TaskArtifactUpdateEvent) {
	t.Helper()
	part := ev.Artifact.Parts[0]
	raw, ok := part.Content.(a2a.Raw)
	if !ok || len(raw) == 0 {
		t.Fatal("expected non-empty raw part")
	}
	raw[0] ^= 0xff
	part.Content = raw
}

func TestChunkCorruptionRejectedWithoutWrite(t *testing.T) {
	data := bytes.Repeat([]byte("abcdefgh"), 32<<10)
	meta := testMeta(t, "corrupt/data.bin", data)
	events, err := (&ChunkEncoder{Meta: meta, TaskID: "task-1", ChunkSize: 32 << 10}).Encode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	corruptRaw(t, events[1])

	root := t.TempDir()
	rx, err := NewChunkReceiver(root, meta)
	if err != nil {
		t.Fatal(err)
	}
	var lastErr error
	for _, ev := range events {
		if _, err := rx.Apply(ev); err != nil {
			lastErr = err
			break
		}
	}
	if !errors.Is(lastErr, ErrHashMismatch) {
		t.Fatalf("got %v, want ErrHashMismatch", lastErr)
	}
	if _, err := os.Stat(filepath.Join(root, "corrupt/data.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination written despite corrupt chunk: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".a2a-chunk-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestEncoderRejectsSourceHashMismatch(t *testing.T) {
	meta := testMeta(t, "x.txt", []byte("right"))
	_, err := (&ChunkEncoder{Meta: meta, TaskID: "task-1"}).Encode(strings.NewReader("wrong"))
	if !errors.Is(err, ErrSizeMismatch) && !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("got %v, want size or hash mismatch", err)
	}

	// Same size, different content.
	meta2 := testMeta(t, "y.txt", []byte("abcd"))
	_, err = (&ChunkEncoder{Meta: meta2, TaskID: "task-1"}).Encode(strings.NewReader("abce"))
	if !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("got %v, want hash mismatch", err)
	}
}

func TestReceiverRejectsDeclaredHashMismatch(t *testing.T) {
	data := []byte("payload")
	meta := testMeta(t, "p.txt", data)
	events, err := (&ChunkEncoder{Meta: meta, TaskID: "task-1"}).Encode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	events[0].Artifact.Metadata[MetaSHA256] = strings.Repeat("0", 64)

	root := t.TempDir()
	rx, err := NewChunkReceiver(root, meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rx.Apply(events[0]); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("got %v, want ErrHashMismatch", err)
	}
	if _, err := os.Stat(filepath.Join(root, "p.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("destination exists after rejected stream")
	}
}

func TestChunkOrderViolations(t *testing.T) {
	data := bytes.Repeat([]byte("z"), 300<<10)
	meta := testMeta(t, "ordered.bin", data)
	events, err := (&ChunkEncoder{Meta: meta, TaskID: "task-1", ChunkSize: 100 << 10}).Encode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 {
		t.Fatal("need 3 chunks")
	}

	root := t.TempDir()
	rx, err := NewChunkReceiver(root, meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rx.Apply(events[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := rx.Apply(events[2]); !errors.Is(err, ErrChunkOrder) {
		t.Fatalf("skipped chunk accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "ordered.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("destination written after order violation")
	}

	// Duplicate first chunk.
	rx2, err := NewChunkReceiver(t.TempDir(), meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rx2.Apply(events[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := rx2.Apply(events[0]); !errors.Is(err, ErrChunkOrder) {
		t.Fatalf("duplicate chunk accepted: %v", err)
	}
}

func TestFileArtifactInlineVersusURL(t *testing.T) {
	small := []byte("small file")
	smallMeta := testMeta(t, "small.txt", small)
	art, err := FileArtifact(smallMeta, small, nil, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := art.Parts[0].Content.(a2a.Raw); !ok {
		t.Fatalf("small file not inlined: %T", art.Parts[0].Content)
	}

	large := bytes.Repeat([]byte("L"), int(DefaultInlineThreshold)) // exactly 1 MiB: URL branch
	largeMeta := testMeta(t, "large.bin", large)
	store, err := NewFileStore(FileStoreConfig{
		Root:       t.TempDir(),
		SigningKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:    "https://files.example/files",
	})
	if err != nil {
		t.Fatal(err)
	}
	art, err = FileArtifact(largeMeta, large, store, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, ok := art.Parts[0].Content.(a2a.URL)
	if !ok {
		t.Fatalf("large file not URL-referenced: %T", art.Parts[0].Content)
	}
	hash, err := store.VerifyURL(string(u))
	if err != nil {
		t.Fatal(err)
	}
	if hash != largeMeta.SHA256 {
		t.Fatalf("signed URL hash %s, want %s", hash, largeMeta.SHA256)
	}
	got, err := store.Read(hash)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, large) {
		t.Fatal("stored bytes differ")
	}
}

func TestFileMetaFromFile(t *testing.T) {
	root := t.TempDir()
	host := filepath.Join(root, "sub", "a.txt")
	if err := os.MkdirAll(filepath.Dir(host), 0o755); err != nil {
		t.Fatal(err)
	}
	data := []byte("file on disk")
	if err := os.WriteFile(host, data, 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := FileMetaFromFile(root, host, "local", "task-9")
	if err != nil {
		t.Fatal(err)
	}
	if meta.LogicalPath != "sub/a.txt" {
		t.Fatalf("logical path %q", meta.LogicalPath)
	}
	if meta.SHA256 != testMeta(t, "x", data).SHA256 {
		t.Fatal("hash mismatch")
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := FileMetaFromFile(root, outside, "local", "task-9"); err == nil {
		t.Fatal("file outside root accepted")
	}
}
