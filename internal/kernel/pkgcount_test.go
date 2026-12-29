package kernel

import (
	"os"
	"path/filepath"
	"testing"
)

// Kernel-6 budget guard: internal package dirs must not grow; ceiling
// ratchets down as small families merge into the kernel packages.
func TestInternalPackageCountBudget(t *testing.T) {
	dirs := map[string]bool{}
	err := filepath.Walk("../../internal", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && filepath.Ext(path) == ".go" {
			dirs[filepath.Dir(path)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) > 126 {
		t.Fatalf("internal package dirs = %d, budget <= 126", len(dirs))
	}
}
