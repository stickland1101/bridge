package credtools

import (
	"sort"
	"strings"
)

// watchLockPaths lists the lock files one watch invocation must hold: one per
// file it owns (env file, token file, spec anchor), deduplicated and sorted.
//
// Locking only the first non-empty path left a hole: a duplicate watcher that
// shared the token file but used another env file got a different lock, then
// scrubbed and overwrote the owner's token before KeepAlive refused it. Taking
// every owned path closes that, still before any file is removed. The sorted
// order is the same for every invocation, so overlapping sets cannot deadlock.
func watchLockPaths(envOut, tokenOut, specPath string) []string {
	seen := make(map[string]struct{}, 3)
	out := make([]string, 0, 3)
	for _, p := range []string{envOut, tokenOut, specPath} {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p+".watch.lock")
	}
	sort.Strings(out)
	return out
}

// acquireWatchLocks takes one exclusive lock per path and releases all of them
// on the first refusal, so a partially acquired set never stays held.
func acquireWatchLocks(lockPaths []string, owner string) (func(), error) {
	releases := make([]func(), 0, len(lockPaths))
	for _, p := range lockPaths {
		release, err := acquireWatchLock(p, owner)
		if err != nil {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
			return nil, err
		}
		releases = append(releases, release)
	}
	return func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}, nil
}
