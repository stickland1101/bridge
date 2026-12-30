package channelhealth

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/fsutil"
)

// decouple-2 wiring: SaveState atomic write delegates to fsutil.
func TestFsutilWriteFileAtomicWiring(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "state.json")
	if err := fsutil.WriteFileAtomic(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "{}" {
		t.Fatalf("%q %v", b, err)
	}
}
