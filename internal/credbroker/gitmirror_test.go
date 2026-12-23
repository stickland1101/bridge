package credbroker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeMirrorMode(t *testing.T) {
	cases := map[string]string{
		"": MirrorOff, "off": MirrorOff, "0": MirrorOff, "false": MirrorOff,
		"shadow": MirrorShadow, "observe": MirrorShadow,
		"on": MirrorOn, "1": MirrorOn, "true": MirrorOn, "yes": MirrorOn,
		"bogus": "",
	}
	for in, want := range cases {
		if got := normalizeMirrorMode(in); got != want {
			t.Errorf("normalizeMirrorMode(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMirrorAllowedClosedSet(t *testing.T) {
	m, err := NewGitMirror(MirrorConfig{Mode: MirrorOn, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"owner/bridge.git", "owner/colab-lab.git", "owner/okx.git", "owner/newapi.git", "owner/one-agent.git"} {
		if !m.Allowed(repo) {
			t.Errorf("%s should be in the closed set", repo)
		}
	}
	for _, repo := range []string{"owner/other.git", "owner/bridge2.git", "bridge"} {
		if m.Allowed(repo) {
			t.Errorf("%s should be outside the closed set", repo)
		}
	}
}

// TestMirrorSingleflightCollapsesConcurrentRefreshes is the fail-first unit
// gate: N concurrent requests for one repository must cause exactly one
// upstream fetch, not N.
func TestMirrorSingleflightCollapsesConcurrentRefreshes(t *testing.T) {
	var calls int32
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	m, err := NewGitMirror(MirrorConfig{
		Mode: MirrorOn, Dir: t.TempDir(), Repos: []string{"demo"},
		fetch: func(ctx context.Context, dir, upstream string, env []string) (int64, error) {
			atomic.AddInt32(&calls, 1)
			once.Do(func() { close(started) })
			<-release
			return 42, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	const n = 10
	type res struct {
		hit  bool
		byte int64
		err  error
	}
	results := make(chan res, n)
	for i := 0; i < n; i++ {
		go func() {
			hit, b, err := m.ensure(context.Background(), "git/test/owner/demo.git", "http://up/owner/demo.git", nil)
			results <- res{hit, b, err}
		}()
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("fetch never started")
	}
	// Give every goroutine time to join the in-flight refresh.
	time.Sleep(50 * time.Millisecond)
	close(release)
	var leaders int
	for i := 0; i < n; i++ {
		r := <-results
		if r.err != nil || !r.hit {
			t.Fatalf("ensure[%d] hit=%v err=%v", i, r.hit, r.err)
		}
		if r.byte != 0 {
			leaders++
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("upstream fetches = %d, want 1 (singleflight)", got)
	}
	if leaders != 1 {
		t.Fatalf("byte-counting leaders = %d, want exactly 1", leaders)
	}
}

func TestMirrorTTLRefreshesOnceExpired(t *testing.T) {
	var calls int32
	now := time.Unix(1000, 0)
	m, err := NewGitMirror(MirrorConfig{
		Mode: MirrorOn, Dir: t.TempDir(), TTL: time.Minute,
		fetch: func(ctx context.Context, dir, upstream string, env []string) (int64, error) {
			atomic.AddInt32(&calls, 1)
			return 0, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now }
	ctx := context.Background()
	if hit, _, err := m.ensure(ctx, "k", "http://up", nil); !hit || err != nil {
		t.Fatalf("first ensure hit=%v err=%v", hit, err)
	}
	if hit, _, err := m.ensure(ctx, "k", "http://up", nil); !hit || err != nil {
		t.Fatalf("fresh ensure hit=%v err=%v", hit, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("fresh window fetched %d times, want 1", got)
	}
	now = now.Add(2 * time.Minute)
	if hit, _, err := m.ensure(ctx, "k", "http://up", nil); !hit || err != nil {
		t.Fatalf("expired ensure hit=%v err=%v", hit, err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expired window fetched %d times, want 2", got)
	}
}

func TestMirrorDiskCapDegrades(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ballast"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewGitMirror(MirrorConfig{
		Mode: MirrorOn, Dir: dir, MaxBytes: 1024,
		fetch: func(ctx context.Context, dir, upstream string, env []string) (int64, error) {
			t.Fatal("fetch must not run over the disk cap")
			return 0, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	hit, _, err := m.ensure(context.Background(), "k", "http://up", nil)
	if hit || err == nil {
		t.Fatalf("over-cap ensure hit=%v err=%v, want degraded error", hit, err)
	}
	if st := m.Status(); len(st) != 1 || !st[0].Stale {
		t.Fatalf("over-cap repository must be observable as stale: %+v", st)
	}
}

func TestWantedOIDs(t *testing.T) {
	a := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	b := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	v0 := mirrorPktLine("want "+a+" multi_ack_detailed side-band-64k\n") +
		mirrorPktLine("want "+b+"\n") + "0000" + mirrorPktLine("done\n")
	if got := wantedOIDs([]byte(v0)); len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("v0 wants = %v", got)
	}
	v2 := mirrorPktLine("command=fetch\n") + mirrorPktLine("object-format=sha1\n") + mirrorPktLine("0001") +
		mirrorPktLine("want "+b+"\n") + mirrorPktLine("filter blob:none\n") + "0000"
	if got := wantedOIDs([]byte(v2)); len(got) != 1 || got[0] != b {
		t.Fatalf("v2 wants = %v", got)
	}
	if got := wantedOIDs([]byte("garbage")); got != nil {
		t.Fatalf("garbage wants = %v", got)
	}
}

func TestMirrorNoteDetail(t *testing.T) {
	n := &mirrorNote{State: "hit", CacheHit: "true", UpstreamBytes: "0"}
	if got := n.detail(); got != "mirror=hit cache_hit=true upstream_bytes=0" {
		t.Fatalf("detail = %q", got)
	}
	s := &mirrorNote{State: "shadow_hit", CacheHit: "true", UpstreamBytes: "123", WouldSave: 99}
	if got := s.detail(); got != "mirror=shadow_hit cache_hit=true upstream_bytes=123 would_save_bytes=99" {
		t.Fatalf("shadow detail = %q", got)
	}
	var nilNote *mirrorNote
	if got := nilNote.detail(); got != "" {
		t.Fatalf("nil detail = %q", got)
	}
}

func TestMirrorRejectsBadConfig(t *testing.T) {
	if _, err := NewGitMirror(MirrorConfig{Mode: "bogus", Dir: t.TempDir()}); err == nil {
		t.Fatal("unknown mode must fail")
	}
	if _, err := NewGitMirror(MirrorConfig{Mode: MirrorOn, Dir: "relative"}); err == nil {
		t.Fatal("relative dir must fail")
	}
	if _, err := NewGitMirror(MirrorConfig{Mode: MirrorOn}); err == nil {
		t.Fatal("empty dir must fail")
	}
}

func TestMirrorRepoDirIsSanitized(t *testing.T) {
	m, err := NewGitMirror(MirrorConfig{Mode: MirrorOn, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	dir := m.repoDir("git/github/../../etc/passwd")
	if filepath.Dir(dir) != m.cfg.Dir {
		t.Fatalf("repoDir escaped the mirror root: %s", dir)
	}
	if base := filepath.Base(dir); base != filepath.Base(filepath.Clean(filepath.Join(m.cfg.Dir, base))) {
		t.Fatalf("repoDir is not a single path element: %s", dir)
	}
}

func TestMirrorFlightErrorIsSharedThenRetried(t *testing.T) {
	var calls int32
	fail := true
	m, err := NewGitMirror(MirrorConfig{
		Mode: MirrorOn, Dir: t.TempDir(),
		fetch: func(ctx context.Context, dir, upstream string, env []string) (int64, error) {
			atomic.AddInt32(&calls, 1)
			if fail {
				return 0, fmt.Errorf("upstream down")
			}
			return 7, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if hit, _, err := m.ensure(ctx, "k", "http://up", nil); hit || err == nil {
		t.Fatalf("failed fetch must not report a hit: hit=%v err=%v", hit, err)
	}
	if st := m.Status(); len(st) != 1 || st[0].LastError == "" || !st[0].Stale {
		t.Fatalf("failed mirror must be observable: %+v", st)
	}
	fail = false
	if hit, n, err := m.ensure(ctx, "k", "http://up", nil); !hit || err != nil || n != 7 {
		t.Fatalf("retry hit=%v bytes=%d err=%v", hit, n, err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("fetch calls = %d, want 2", got)
	}
}

func TestConfigMirrorValidation(t *testing.T) {
	base := Config{DataAddr: "127.0.0.1:0", AdminSocket: "/tmp/mirror-test.sock", StateDir: "/tmp/mirror-test-state"}
	bad := base
	bad.Mirror = "bogus"
	if err := bad.Validate(); err == nil {
		t.Fatal("unknown mirror mode must be rejected")
	}
	rel := base
	rel.Mirror = MirrorOn
	rel.MirrorDir = "relative"
	if err := rel.Validate(); err == nil {
		t.Fatal("relative mirror_dir must be rejected")
	}
	neg := base
	neg.MirrorMaxBytes = -1
	if err := neg.Validate(); err == nil {
		t.Fatal("negative mirror_max_bytes must be rejected")
	}
	ok := base
	ok.Mirror = "On"
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid mirror config rejected: %v", err)
	}
	if ok.Mirror != MirrorOn {
		t.Fatalf("mirror mode not normalized: %q", ok.Mirror)
	}
}
