package fsutil

import (
	"os"
	"strings"
	"testing"
)

// decouple-2 batch2 migration guard (red, frozen): the three hand-rolled
// tmp+rename writers must delegate to fsutil instead of re-implementing
// atomic write locally.
//
// S1 happy: each caller references fsutil.WriteFileAtomic (or the JSON
// variant WriteJSONAtomic built on it).
// S2 boundary: perm literals stay at call sites (0600/0600/0644) so the
// migration cannot silently widen/narrow file modes.
// S3 error: no caller keeps its own os.Rename/CreateTemp error path.
// S4 wiring: production callers (agents.SaveStatusFile,
// laneqsink.atomicWriteFile, mcpregistry.FileStore.Save) are the files
// checked, not test doubles.
// S5 regression: reintroducing a hand-rolled tmp+rename in any of the
// three files turns this test red again.
func TestAtomicWriteMigrationGuardBatch2(t *testing.T) {
	cases := []struct {
		path string
		perm string
	}{
		{"../agents/status.go", "0o600"},
		{"../laneqsink/settings.go", "0o600"},
		{"../mcpregistry/store.go", "0o644"},
	}
	for _, c := range cases {
		raw, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		src := string(raw)
		if !strings.Contains(src, "fsutil.WriteFileAtomic") &&
			!strings.Contains(src, "fsutil.WriteJSONAtomic") {
			t.Errorf("%s: does not delegate to fsutil atomic write", c.path)
		}
		if !strings.Contains(src, c.perm) {
			t.Errorf("%s: perm literal %s missing at call site", c.path, c.perm)
		}
		if strings.Contains(src, "os.Rename") {
			t.Errorf("%s: still hand-rolls os.Rename", c.path)
		}
		if strings.Contains(src, "os.CreateTemp") {
			t.Errorf("%s: still hand-rolls os.CreateTemp", c.path)
		}
	}
}
