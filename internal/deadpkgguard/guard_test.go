package deadpkgguard

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDeletedAbsent(t *testing.T) {
	if !slices.IsSorted(Deleted) {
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

func TestDeletedFilesAbsent(t *testing.T) {
	if !slices.IsSorted(DeletedFiles) {
		t.Fatal("DeletedFiles not sorted")
	}
	seen := map[string]bool{}
	for _, f := range DeletedFiles {
		if seen[f] || !IsDeletedFile(f) {
			t.Fatalf("dup or IsDeletedFile false: %s", f)
		}
		seen[f] = true
		if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(f))); !os.IsNotExist(err) {
			t.Fatalf("dead file returned: %s", f)
		}
	}
	if IsDeletedFile("internal/bridgedb/store.go") {
		t.Fatal("live bridgedb file wrongly listed")
	}
}
