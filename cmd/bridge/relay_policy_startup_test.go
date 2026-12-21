package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidatePolicyDirStartupRejectsBadPaths(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	if err := validatePolicyDirStartup(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing policy dir should fail startup with its path: %v", err)
	}
	file := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validatePolicyDirStartup(file); err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("non-directory policy path should fail startup with its path: %v", err)
	}
	if err := validatePolicyDirStartup(root); err != nil {
		t.Fatalf("readable directory should pass startup validation: %v", err)
	}
}
