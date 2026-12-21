package testsock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDirHashesLongTMPDIRAndCleansUp pins the two properties that make the
// helper safe under session-isolated (and therefore possibly very long)
// TMPDIR: the socket directory stays short, and it is removed at cleanup.
func TestDirHashesLongTMPDIRAndCleansUp(t *testing.T) {
	base := t.TempDir()
	long := filepath.Join(base, strings.Repeat("t", 120))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}

	var first, second string
	t.Run("first", func(t *testing.T) {
		t.Setenv("TMPDIR", long)
		first = Dir(t, "b-sock-")
		if len(first) > maxDirLen {
			t.Fatalf("socket dir is %d bytes, want <= %d: %q", len(first), maxDirLen, first)
		}
		if _, err := os.Stat(first); err != nil {
			t.Fatalf("socket dir not created: %v", err)
		}
	})
	t.Run("second", func(t *testing.T) {
		t.Setenv("TMPDIR", long)
		second = Dir(t, "b-sock-")
	})
	if first == second {
		t.Fatalf("two test temp dirs hashed to the same socket dir: %s", first)
	}
	for _, dir := range []string{first, second} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("socket dir not cleaned up: %s (%v)", dir, err)
		}
	}
}
