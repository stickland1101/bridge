package sysprobe

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMemInfoMBCheckedPreservesZeroAndReadability(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "meminfo")
	if err := os.WriteFile(path, []byte("MemTotal:       4096 kB\nMemAvailable:      0 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, ok := memInfoMBChecked(path, "MemTotal:"); !ok || v != 4 {
		t.Fatalf("MemTotal = (%d,%v), want (4,true)", v, ok)
	}
	if v, ok := memInfoMBChecked(path, "MemAvailable:"); !ok || v != 0 {
		t.Fatalf("MemAvailable = (%d,%v), want measured zero (0,true)", v, ok)
	}
	if _, ok := memInfoMBChecked(filepath.Join(dir, "missing"), "MemTotal:"); ok {
		t.Fatal("missing meminfo reported ok")
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("MemTotal: not-a-number kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := memInfoMBChecked(bad, "MemTotal:"); ok {
		t.Fatal("malformed meminfo reported ok")
	}
}

func TestLoad1CheckedPreservesZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "loadavg")
	if err := os.WriteFile(path, []byte("0.00 0.01 0.05 1/100 123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := load1Checked(path); err != nil || v != 0 {
		t.Fatalf("load1Checked = (%v,%v), want measured zero", v, err)
	}
	if _, err := load1Checked(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing loadavg should error")
	}
}
