//go:build unix

package stateowner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/testsock"
)

func testOwnerSocketDir(t *testing.T) string {
	t.Helper()
	return testsock.Dir(t, "b-sock-")
}

// TestOwnerLongTMPDIR pins the sun_path limit: t.TempDir() follows $TMPDIR, so
// an operator TMPDIR over 108 bytes would push owner.sock past sockaddr_un's
// limit. The socket directory must stay short regardless of TMPDIR length.
func TestOwnerLongTMPDIR(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "owner-longtmp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	long := filepath.Join(base, strings.Repeat("t", 120))
	if len(long) <= 108 {
		t.Fatalf("test TMPDIR too short: %d", len(long))
	}
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", long)

	dir := testOwnerSocketDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, socket := filepath.Join(dir, "state.db"), filepath.Join(dir, "owner.sock")
	c, _ := startOwner(t, socket, path)
	if _, err := c.ReadRelay(context.Background()); !errors.Is(err, bridgedb.ErrNotFound) {
		t.Fatalf("unpublished observation under long TMPDIR: %v", err)
	}
}
