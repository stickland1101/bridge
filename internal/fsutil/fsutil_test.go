package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

// S1 happy: writes content, creates parent dirs, honors perm.
// S2 boundary: empty data writes empty file.
// S3 error: empty path rejected.
// S4 wiring: channelhealth.SaveState delegates here (covered by its suite).
// S5 regression: overwrite replaces old content atomically, no tmp residue.
func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a", "b", "state.json")
	if err := WriteFileAtomic(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != "hello" {
		t.Fatalf("got %q err %v", got, err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("perm %v", fi.Mode().Perm())
	}
	if err := WriteFileAtomic(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); len(got) != 0 {
		t.Fatalf("empty write got %q", got)
	}
	if err := WriteFileAtomic("", []byte("x"), 0o600); err == nil {
		t.Fatal("empty path must error")
	}
	ents, _ := os.ReadDir(filepath.Dir(p))
	if len(ents) != 1 {
		t.Fatalf("tmp residue: %v", ents)
	}
}
