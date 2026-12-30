package fsutil

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// Property: for arbitrary payloads/perms, read-back equals input, perm is
// honored, and no temp residue remains. Deterministic seed.
func TestWriteFileAtomicProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(20261229))
	dir := t.TempDir()
	perms := []os.FileMode{0o600, 0o640, 0o644, 0o755}
	for i := 0; i < 64; i++ {
		data := make([]byte, rng.Intn(4096))
		rng.Read(data)
		perm := perms[rng.Intn(len(perms))]
		p := filepath.Join(dir, "sub", "f.bin")
		if err := WriteFileAtomic(p, data, perm); err != nil {
			t.Fatalf("iter %d: %v", i, err)
		}
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("iter %d: mismatch err=%v", i, err)
		}
		if fi, _ := os.Stat(p); fi.Mode().Perm() != perm {
			t.Fatalf("iter %d: perm %v want %v", i, fi.Mode().Perm(), perm)
		}
		ents, _ := os.ReadDir(filepath.Dir(p))
		if len(ents) != 1 {
			t.Fatalf("iter %d: residue %v", i, ents)
		}
	}
}

// Error paths leave prior content intact and no residue.
func TestWriteFileAtomicErrors(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(filepath.Join(blocker, "f"), []byte("y"), 0o600); err == nil {
		t.Fatal("parent-is-file must error")
	}
	sub := filepath.Join(dir, "adir")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(sub, []byte("y"), 0o600); err == nil {
		t.Fatal("path-is-dir must error")
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("tmp residue %s", e.Name())
		}
	}
}
