package fsinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStatInfoOnTempFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := UID(fi); !ok {
		t.Log("UID unavailable on this platform (expected on Windows)")
	}
	if Inode(fi) == 0 {
		t.Log("inode unavailable on this platform (expected on Windows)")
	}
	total, used, ok := DiskUsage(t.TempDir())
	if !ok || total <= 0 || used < 0 {
		t.Fatalf("DiskUsage total=%d used=%d ok=%v", total, used, ok)
	}
}
