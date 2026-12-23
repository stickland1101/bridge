package credbroker

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// enableMirror attaches the mirror to the relay of an existing e2e fixture.
// The production closed set is replaced with the fixture repo name so the
// same code path is exercised without a five-repo clone.
func (e *e2e) enableMirror(t *testing.T, mode string, ttl time.Duration) {
	t.Helper()
	if err := e.server.Git.EnableGitMirror(MirrorConfig{
		Mode: mode, Dir: t.TempDir(), TTL: ttl,
		MaxBytes: 1 << 30, Repos: []string{"demo"},
	}); err != nil {
		t.Fatal(err)
	}
	e.server.Git.SetMirrorLogger(func(format string, args ...any) { t.Logf(format, args...) })
}

func (e *e2e) upstreamFetches() int { return int(atomic.LoadInt32(&e.upFetches)) }
func (e *e2e) resetUpstreamFetches() {
	atomic.StoreInt32(&e.upFetches, 0)
}

// concurrentClones runs n real git clones in parallel. It deliberately does
// not call t.Fatalf from the goroutines; errors come back to the caller.
func (e *e2e) concurrentClones(n int, extra ...string) []error {
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			dir, err := os.MkdirTemp(filepath.Dir(e.root), fmt.Sprintf("clone-%d-", i))
			if err != nil {
				errs <- err
				return
			}
			args := append(authArgs(e.token), "clone", "-q")
			args = append(args, extra...)
			args = append(args, e.url, dir)
			cmd := exec.Command(e.gitBin, args...)
			cmd.Env = e.env
			if out, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Errorf("clone %d: %v: %s", i, err, out)
				return
			}
			errs <- nil
		}(i)
	}
	var out []error
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			out = append(out, err)
		}
	}
	return out
}

// TestE2EMirrorCollapsesConcurrentClones is the fail-first acceptance gate:
// without the mirror ten same-repo clones each pull upstream; with it the
// singleflight refresh pulls once and the rest are served locally.
func TestE2EMirrorCollapsesConcurrentClones(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	// Control group (mirror off): reproduce N upstream pulls first.
	e.resetUpstreamFetches()
	if errs := e.concurrentClones(10); len(errs) > 0 {
		t.Fatalf("control clones failed: %v", errs)
	}
	control := e.upstreamFetches()
	if control < 10 {
		t.Fatalf("control upstream fetches = %d, want >=10 (N pulls reproduced)", control)
	}

	// Mirror group.
	e.enableMirror(t, MirrorOn, time.Hour)
	e.resetUpstreamFetches()
	if errs := e.concurrentClones(10); len(errs) > 0 {
		t.Fatalf("mirror clones failed: %v", errs)
	}
	served := e.upstreamFetches()
	if served > 2 {
		t.Fatalf("mirror upstream fetches = %d, want <=2 (singleflight)", served)
	}

	// Metering: a served request must say cache_hit=true with an explicit
	// upstream_bytes value (0 when nothing was pulled for that request).
	var hits int
	for _, ev := range e.events() {
		if ev.Event != "traffic.git" {
			continue
		}
		if strings.Contains(ev.Detail, "mirror=hit cache_hit=true upstream_bytes=") {
			hits++
		}
	}
	if hits == 0 {
		t.Fatalf("no traffic.git row recorded a mirror hit: %+v", e.events())
	}
}

// TestE2EMirrorShadowMetersWithoutServing checks the shadow exit: traffic is
// still proxied, but the would-hit and would-save bytes are recorded.
func TestE2EMirrorShadowMetersWithoutServing(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	e.enableMirror(t, MirrorShadow, time.Hour)
	_ = e.clone("shadow")

	var shadowHit bool
	for _, ev := range e.events() {
		if strings.Contains(ev.Detail, "mirror=shadow_hit") &&
			strings.Contains(ev.Detail, "would_save_bytes=") &&
			!strings.Contains(ev.Detail, "would_save_bytes=0") {
			shadowHit = true
		}
	}
	if !shadowHit {
		t.Fatalf("shadow mode did not record a would-hit with saved bytes: %+v", e.events())
	}
}

// TestE2EMirrorPushThenCloneSeesNewHead is the consistency gate: the push
// invalidates the mirror, so an immediate read waits for the refresh instead
// of returning the pre-push head.
func TestE2EMirrorPushThenCloneSeesNewHead(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	e.enableMirror(t, MirrorOn, time.Hour)
	work := e.clone("work")
	e.commit(work, "MIRROR.md", "new head\n", "mirror push")
	head := strings.TrimSpace(mustStdout(t, work, e, "rev-parse", "HEAD"))
	e.mustRun(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/mirror")...)

	out := e.mustRun("", append(authArgs(e.token), "ls-remote", e.url, "refs/heads/fix/mirror")...)
	if got := strings.Fields(out)[0]; got != head {
		t.Fatalf("ls-remote after push = %s, want %s (stale mirror served)", got, head)
	}
}

// TestE2EMirrorCorruptOrMissingFallsBack: a damaged mirror must degrade to the
// upstream proxy, never a 502.
func TestE2EMirrorCorruptOrMissingFallsBack(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	e.enableMirror(t, MirrorOn, time.Hour)
	_ = e.clone("populate")

	st := e.server.Git.MirrorStatus()
	if len(st) != 1 {
		t.Fatalf("mirror status = %+v", st)
	}
	if err := os.RemoveAll(filepath.Join(st[0].Dir, "objects")); err != nil {
		t.Fatal(err)
	}
	clone := e.clone("after-corrupt")
	if got := strings.TrimSpace(mustStdout(t, clone, e, "rev-parse", "HEAD")); got != e.bareRev("refs/heads/main") {
		t.Fatalf("corrupt-mirror clone HEAD = %s, want upstream main %s", got, e.bareRev("refs/heads/main"))
	}

	// Missing mirror directory: the next request recreates and refetches it.
	if err := os.RemoveAll(st[0].Dir); err != nil {
		t.Fatal(err)
	}
	clone = e.clone("after-missing")
	if got := strings.TrimSpace(mustStdout(t, clone, e, "rev-parse", "HEAD")); got != e.bareRev("refs/heads/main") {
		t.Fatalf("missing-mirror clone HEAD = %s, want upstream main %s", got, e.bareRev("refs/heads/main"))
	}
}

// TestE2EMirrorPartialCloneFilter: filter/promisor requests are served by a
// complete mirror, and lazy blob fetches still resolve (no bare 400).
func TestE2EMirrorPartialCloneFilter(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	e.enableMirror(t, MirrorOn, time.Hour)
	partial := e.clone("partial-mirror", "--filter=blob:none", "--no-checkout")
	missing := mustStdout(t, partial, e, "rev-list", "--objects", "--missing=print", "HEAD")
	if !strings.Contains(missing, "?") {
		t.Fatalf("expected missing blobs in the partial clone, got:\n%s", missing)
	}
	body, err := e.runWithEnv(partial, []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Bearer " + e.token,
	}, "cat-file", "-p", "HEAD:README.md")
	if err != nil {
		t.Fatalf("lazy blob fetch through mirror failed: %v\n%s", err, body)
	}
	if strings.TrimSpace(body) != "demo" {
		t.Fatalf("lazy blob = %q, want demo", body)
	}
}

// TestE2EMirrorOffIsUnchanged pins the default: no mirror is attached and the
// relay keeps the legacy proxy path.
func TestE2EMirrorOffIsUnchanged(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	if e.server.Git.mirror != nil {
		t.Fatal("mirror must be off by default")
	}
	_ = e.clone("plain")
}
