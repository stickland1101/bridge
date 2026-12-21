package credbroker

import "fmt"

// maxUnixSocketPathLen is the Linux sockaddr_un limit: sun_path holds 108
// bytes including the terminating NUL, so a pathname socket path may be at
// most 107 bytes. net.Listen("unix", path) with a longer path fails with an
// opaque "bind: invalid argument"; a dial fails just as opaquely. Paths
// built from a long $TMPDIR (t.TempDir() in tests, or an operator-chosen
// socket directory in production) hit this routinely, so every broker
// socket path is checked against the limit up front with an actionable
// error instead.
const maxUnixSocketPathLen = 107

// checkUnixSocketPath refuses a unix socket path that cannot fit in
// sockaddr_un.sun_path. It is a byte limit, not a rune limit.
func checkUnixSocketPath(path string) error {
	if len(path) > maxUnixSocketPathLen {
		return fmt.Errorf("unix socket path is %d bytes, exceeding the %d-byte sun_path limit: %q; use a shorter socket path (e.g. under /run or /tmp)",
			len(path), maxUnixSocketPathLen, path)
	}
	return nil
}
