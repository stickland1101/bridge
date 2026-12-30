package kernel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// reports/ was archived out of tree (1010 files, 11.6MB); only a pointer
// README may live there so the directory cannot regrow.
func TestReportsDirPointerOnly(t *testing.T) {
	root := filepath.Join("..", "..", "reports")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("reports pointer missing: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "README.md" {
			t.Fatalf("reports/ must contain only README.md pointer, found %s", e.Name())
		}
	}
	body, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil || len(body) > 4096 || !strings.Contains(string(body), "reports-removal-manifest") {
		t.Fatalf("reports/README.md pointer absent, oversized, or missing manifest cite: %v", err)
	}
}
