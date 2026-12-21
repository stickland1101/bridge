//go:build linux

package dash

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

func testSocketDir(t *testing.T, pattern string) string {
	t.Helper()
	return testsock.Dir(t, pattern)
}

// TestObserverLongTMPDIR pins the sun_path limit for the passive observer's
// state owner socket: the socket root must stay short even when $TMPDIR is
// over 108 bytes.
func TestObserverLongTMPDIR(t *testing.T) {
	base := t.TempDir()
	long := filepath.Join(base, strings.Repeat("t", 120))
	if len(long) <= 108 {
		t.Fatalf("test TMPDIR too short: %d", len(long))
	}
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", long)

	dir := testSocketDir(t, "bridge-observe-")
	client, _ := startObserverOwner(t, filepath.Join(dir, "state.sock"), filepath.Join(dir, "bridge.db"))
	if _, err := client.ReadRelay(context.Background()); !errors.Is(err, bridgedb.ErrNotFound) {
		t.Fatalf("unpublished observation under long TMPDIR: %v", err)
	}
}
