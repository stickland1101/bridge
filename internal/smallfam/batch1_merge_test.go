package smallfam

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDecouple5Batch1PackagesMerged freezes batch1 of decouple-5: the five
// small-family source packages must be gone, merged into their family target.
func TestDecouple5Batch1PackagesMerged(t *testing.T) {
	for _, gone := range []string{"branchpolicy", "relayframe", "sessionguard", "sessionlog", "sessiontmp"} {
		if _, err := os.Stat(filepath.Join("..", gone)); !os.IsNotExist(err) {
			t.Errorf("internal/%s still exists, want merged away", gone)
		}
	}
	for _, want := range []string{"branch", "relay", "session"} {
		if _, err := os.Stat(filepath.Join("..", want)); err != nil {
			t.Errorf("internal/%s missing: %v", want, err)
		}
	}
}
