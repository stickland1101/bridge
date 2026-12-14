package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadOneSecretFileMode(t *testing.T) {
	dir := t.TempDir()
	ok := filepath.Join(dir, "ok.pem")
	if err := os.WriteFile(ok, []byte("secret-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := readOneSecret("token", ok, false); err != nil || v != "secret-value" {
		t.Fatalf("0600 file: v=%q err=%v", v, err)
	}

	bad := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(bad, []byte("secret-value"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readOneSecret("token", bad, false); err == nil {
		t.Fatal("0644 secret file must be refused")
	}

	if _, err := readOneSecret("token", "", false); err == nil {
		t.Fatal("missing source must be refused")
	}
	if _, err := readOneSecret("token", ok, true); err == nil {
		t.Fatal("two sources must be refused")
	}
}
