package a2a

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestFileStore(t *testing.T) (*FileStore, *time.Time) {
	t.Helper()
	now := time.Unix(1_700_000_000, 0)
	fs, err := NewFileStore(FileStoreConfig{
		Root:       t.TempDir(),
		SigningKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:    "https://files.example/files",
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return fs, &now
}

func TestFileStorePutDedupeRead(t *testing.T) {
	fs, _ := newTestFileStore(t)
	h1, err := fs.Put([]byte("content"))
	if err != nil {
		t.Fatal(err)
	}
	h2, err := fs.Put([]byte("content"))
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("dedupe hash mismatch: %s vs %s", h1, h2)
	}
	if !fs.Has(h1) {
		t.Fatal("object missing")
	}
	got, err := fs.Read(h1)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "content" {
		t.Fatalf("read %q", got)
	}
	info, err := fs.Stat(h1)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 7 {
		t.Fatalf("size %d", info.Size())
	}
	if _, err := fs.Read(strings.Repeat("a", 64)); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("missing object: %v", err)
	}
	if _, _, err := fs.PutReader(strings.NewReader("streamed")); err != nil {
		t.Fatal(err)
	}
}

func TestFileStoreSummarizePolicy(t *testing.T) {
	fs, _ := newTestFileStore(t)

	small, err := fs.Put([]byte("short text"))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := fs.Summarize(small, 0)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Truncated || sum.Binary || sum.Text != "short text" {
		t.Fatalf("unexpected small summary: %+v", sum)
	}

	largeText := []byte(strings.Repeat("A", 50_000))
	large, err := fs.Put(largeText)
	if err != nil {
		t.Fatal(err)
	}
	sum, err = fs.Summarize(large, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Truncated {
		t.Fatal("large text not truncated")
	}
	if int64(len(sum.Text)) >= sum.Size {
		t.Fatal("summary contains the whole large object")
	}
	if !strings.Contains(sum.Text, "bytes omitted") {
		t.Fatalf("summary missing omission marker: %q", sum.Text)
	}
	if sum.Note == "" {
		t.Fatal("summary missing context policy note")
	}

	binary, err := fs.Put([]byte{0, 1, 2, 3, 0, 4})
	if err != nil {
		t.Fatal(err)
	}
	sum, err = fs.Summarize(binary, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Binary || sum.Text != "" {
		t.Fatalf("binary content leaked: %+v", sum)
	}
}

func TestSignedURLExpiryAndTampering(t *testing.T) {
	fs, now := newTestFileStore(t)
	hash, err := fs.Put([]byte("signed payload"))
	if err != nil {
		t.Fatal(err)
	}
	rawURL, err := fs.SignedURL(hash, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fs.VerifyURL(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	if got != hash {
		t.Fatalf("verified hash %s, want %s", got, hash)
	}

	*now = now.Add(3 * time.Minute)
	if _, err := fs.VerifyURL(rawURL); !errors.Is(err, ErrURLExpired) {
		t.Fatalf("expired URL accepted: %v", err)
	}

	*now = time.Unix(1_700_000_000, 0)
	*now = now.Add(-1 * time.Minute) // still valid window; restore base clock
	tampered := strings.Replace(rawURL, "sig=", "sig=0", 1)
	if _, err := fs.VerifyURL(tampered); !errors.Is(err, ErrURLSignature) {
		t.Fatalf("tampered signature accepted: %v", err)
	}
	badPath := strings.Replace(rawURL, hash, strings.Repeat("b", 64), 1)
	if _, err := fs.VerifyURL(badPath); err == nil {
		t.Fatal("URL with swapped path accepted")
	}
	if _, err := fs.SignedURL(hash, 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("zero TTL accepted: %v", err)
	}
	if _, err := fs.SignedURL("../bad", time.Minute); !errors.Is(err, ErrBadHash) {
		t.Fatalf("bad hash accepted: %v", err)
	}
}

func TestFileStoreConfigValidation(t *testing.T) {
	if _, err := NewFileStore(FileStoreConfig{Root: t.TempDir()}); err == nil {
		t.Fatal("missing signing key accepted")
	}
	if _, err := NewFileStore(FileStoreConfig{SigningKey: []byte("k")}); err == nil {
		t.Fatal("missing root accepted")
	}
}

func TestFileStorePutFile(t *testing.T) {
	fs, _ := newTestFileStore(t)
	host := t.TempDir() + "/a.txt"
	if err := os.WriteFile(host, []byte("from file"), 0o644); err != nil {
		t.Fatal(err)
	}
	hash, size, err := fs.PutFile(host)
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len("from file")) {
		t.Fatalf("size %d", size)
	}
	data, err := fs.Read(hash)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, []byte("from file")) {
		t.Fatalf("data %q", data)
	}
}
