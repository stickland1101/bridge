// Package testsock provides short directories for tests that bind unix
// sockets. A socket path must fit sockaddr_un.sun_path (107 bytes on Linux),
// while t.TempDir() honours $TMPDIR and may be much longer than that. When the
// test temp dir is too long, Dir hashes it into a short directory under a
// short base (normally /tmp) and removes that directory at test cleanup.
package testsock

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// maxDirLen leaves room for a socket file name below the 107-byte sun_path
// limit (108 bytes including the terminating NUL).
const maxDirLen = 80

// Dir returns a directory suitable for a unix socket. It keeps the test's own
// temp dir when that is short enough, so isolation is unchanged in normal
// environments. With a long $TMPDIR it returns a deterministic short path
// derived from a hash of the temp dir: distinct tests/sessions stay distinct,
// and t.Cleanup removes the directory afterwards.
func Dir(t testing.TB, prefix string) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS != "windows" {
		// t.TempDir creates its first directory 0700 but later ones with
		// 0777&umask; state-owner sockets require a private parent.
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatalf("testsock: chmod %s: %v", dir, err)
		}
	}
	if runtime.GOOS == "windows" || len(dir) <= maxDirLen {
		return dir
	}
	base := shortBase()
	if base == "" {
		// No short base available: keep the isolated (if long) test dir so
		// the caller still fails for the real reason, not a shared path.
		return dir
	}
	sum := sha256.Sum256([]byte(dir))
	short := filepath.Join(base, sanitizePrefix(prefix)+hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(short, 0o700); err != nil {
		t.Fatalf("testsock: create %s: %v", short, err)
	}
	if err := os.Chmod(short, 0o700); err != nil {
		t.Fatalf("testsock: chmod %s: %v", short, err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	return short
}

// shortBase returns a short existing directory for hashed socket dirs.
func shortBase() string {
	for _, dir := range []string{"/tmp", "/var/tmp", os.TempDir()} {
		if dir == "" || len(dir) > maxDirLen {
			continue
		}
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
	}
	return ""
}

func sanitizePrefix(prefix string) string {
	prefix = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, prefix)
	prefix = strings.Trim(prefix, "-")
	if prefix == "" {
		return "sock-"
	}
	if len(prefix) > 16 {
		prefix = prefix[:16]
	}
	return prefix + "-"
}
