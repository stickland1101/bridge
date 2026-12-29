package deadpkgguard

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestDeletedAbsent(t *testing.T) {
	if !sort.StringsIsSorted(Deleted) {
		t.Fatal("Deleted not sorted")
	}
	seen := map[string]bool{}
	for _, d := range Deleted {
		if seen[d] || !IsDeleted(d) {
			t.Fatalf("dup or IsDeleted false: %s", d)
		}
		seen[d] = true
		if _, err := os.Stat(filepath.Join("..", d)); !os.IsNotExist(err) {
			t.Fatalf("dead package returned: %s", d)
		}
	}
	if IsDeleted("frame") {
		t.Fatal("frame wrongly listed")
	}
}
