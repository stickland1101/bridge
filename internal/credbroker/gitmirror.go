package credbroker

// gitmirror.go is the broker-side per-repository bare mirror with singleflight
// refresh. It is the broker-plane backstop for the first traffic root cause:
// N lanes cloning the same repository used to mean N full upstream pulls. With
// a mirror, the first request in a TTL window pulls once and every concurrent
// request for the same repository waits on that one flight; later requests are
// served locally until the TTL (or a push) makes the mirror stale.
//
// Scope is deliberately closed: only the five repositories named in
// mirrorClosedRepos (overridable for tests/ops through MirrorConfig.Repos) are
// mirrored. Every other repository keeps the old byte-for-byte proxy path.
//
// Modes: off (default), shadow and on. Shadow refreshes the mirror and records
// whether a request would have hit (and how many bytes it would have saved)
// but still proxies upstream, so the estimate can be reconciled against the
// real traffic rows before turning the mirror on. On serves upload-pack and
// info/refs from the mirror. receive-pack is never served from the mirror: it
// keeps the upstream + ref-policy path, and a push only invalidates the mirror
// (write-through happens asynchronously; a clone right after a push waits for
// the refresh instead of seeing an old head).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	MirrorOff    = "off"
	MirrorShadow = "shadow"
	MirrorOn     = "on"

	mirrorDefaultTTL       = 5 * time.Minute
	mirrorDefaultMaxBytes  = int64(4 << 30) // 4 GiB; cap is the hard disk gate
	mirrorDefaultRetention = 7 * 24 * time.Hour
	mirrorScanInterval     = time.Minute
	mirrorFetchTimeout     = 10 * time.Minute
	mirrorServeTimeout     = 30 * time.Minute
)

// mirrorClosedRepos is the production closed set (repo name without .git).
var mirrorClosedRepos = []string{"bridge", "colab-lab", "okx", "newapi", "one-agent"}

// MirrorConfig is the operator-facing mirror configuration. Zero values take
// the defaults above; Mode is the only required field (off means disabled).
type MirrorConfig struct {
	Mode      string
	Dir       string
	TTL       time.Duration
	MaxBytes  int64
	Retention time.Duration
	Repos     []string

	// fetch is a test seam for the upstream transfer. When nil, the mirror
	// runs `git fetch` against the upstream URL. It returns the number of
	// upstream bytes received (0 when unmeasured).
	fetch func(ctx context.Context, dir, upstream string, env []string) (int64, error)
}

// mirrorNote is the per-request metering attached to the traffic.git audit row.
// UpstreamBytes is a string on purpose: an unmeasured transfer is "UNKNOWN",
// never a misleading 0.
type mirrorNote struct {
	State         string // hit|miss|stale|bypass|degraded|shadow_hit|shadow_miss|off
	CacheHit      string // true|false|UNKNOWN
	UpstreamBytes string // decimal bytes or UNKNOWN
	WouldSave     int64  // shadow only: bytes this request would not have pulled
}

func (n *mirrorNote) detail() string {
	if n == nil {
		return ""
	}
	s := fmt.Sprintf("mirror=%s cache_hit=%s upstream_bytes=%s", n.State, n.CacheHit, n.UpstreamBytes)
	if n.State == "shadow_hit" || n.State == "shadow_miss" {
		s += fmt.Sprintf(" would_save_bytes=%d", n.WouldSave)
	}
	return s
}

// mirrorRepo is one repository's mirror state. mu guards every field; the
// flight is the singleflight slot (non-nil while one refresh is running).
type mirrorRepo struct {
	key string
	dir string

	mu            sync.Mutex
	flight        *mirrorFlight
	lastFetch     time.Time
	lastUsed      time.Time
	stale         bool
	lastErr       string
	upstreamBytes int64
	background    bool
}

type mirrorFlight struct {
	done  chan struct{}
	err   error
	bytes int64
}

// MirrorRepoStatus is the observable freshness/stale snapshot.
type MirrorRepoStatus struct {
	Key         string `json:"key"`
	Dir         string `json:"dir"`
	Fresh       bool   `json:"fresh"`
	Stale       bool   `json:"stale"`
	AgeSeconds  int64  `json:"age_seconds"`
	LastError   string `json:"last_error,omitempty"`
	UpstreamSum int64  `json:"upstream_bytes"`
	Fetching    bool   `json:"fetching"`
}

// GitMirror owns the mirror root and one mirrorRepo per entry/repository.
type GitMirror struct {
	cfg     MirrorConfig
	gitBin  string
	allowed map[string]bool
	logf    func(format string, args ...any)
	now     func() time.Time

	mu         sync.Mutex
	repos      map[string]*mirrorRepo
	totalBytes int64
	scanned    time.Time
	lastAlarm  time.Time
}

var errMirrorDiskFull = errors.New("cred-broker: mirror disk cap reached")

// normalizeMirrorMode maps config/env spellings to off|shadow|on.
func normalizeMirrorMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "off", "0", "false", "no", "disabled":
		return MirrorOff
	case "shadow", "observe":
		return MirrorShadow
	case "on", "1", "true", "yes", "enabled":
		return MirrorOn
	default:
		return ""
	}
}

// NewGitMirror validates the configuration and prepares the mirror root. It
// never clones an upstream: repositories are created lazily on first request.
func NewGitMirror(cfg MirrorConfig) (*GitMirror, error) {
	mode := normalizeMirrorMode(cfg.Mode)
	if mode == "" {
		return nil, fmt.Errorf("cred-broker: unknown mirror mode %q (want off, shadow or on)", cfg.Mode)
	}
	cfg.Mode = mode
	if cfg.TTL <= 0 {
		cfg.TTL = mirrorDefaultTTL
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = mirrorDefaultMaxBytes
	}
	if cfg.Retention <= 0 {
		cfg.Retention = mirrorDefaultRetention
	}
	if cfg.Dir == "" {
		return nil, errors.New("cred-broker: mirror dir is required")
	}
	if !filepath.IsAbs(cfg.Dir) {
		return nil, errors.New("cred-broker: mirror dir must be absolute")
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("cred-broker: mirror dir: %w", err)
	}
	bin, _ := exec.LookPath("git")
	repos := cfg.Repos
	if len(repos) == 0 {
		repos = mirrorClosedRepos
	}
	allowed := make(map[string]bool, len(repos))
	for _, r := range repos {
		r = strings.TrimSuffix(strings.TrimSpace(r), ".git")
		if r != "" {
			allowed[r] = true
		}
	}
	m := &GitMirror{
		cfg:     cfg,
		gitBin:  bin,
		allowed: allowed,
		logf:    func(format string, args ...any) {},
		now:     time.Now,
		repos:   map[string]*mirrorRepo{},
	}
	return m, nil
}

// SetLogger lets the broker route mirror alarms into its normal log.
func (m *GitMirror) SetLogger(f func(format string, args ...any)) {
	if f != nil {
		m.logf = f
	}
}

func (m *GitMirror) Mode() string {
	if m == nil {
		return MirrorOff
	}
	return m.cfg.Mode
}

// Allowed reports whether repo (owner/name.git) is in the closed mirror set.
func (m *GitMirror) Allowed(repo string) bool {
	if m == nil || !strings.Contains(repo, "/") {
		return false
	}
	name := strings.TrimSuffix(repo[strings.LastIndex(repo, "/")+1:], ".git")
	return m.allowed[name]
}

func (m *GitMirror) repoDir(key string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		default:
			return '_'
		}
	}, key)
	safe = strings.Trim(safe, ".")
	if safe == "" {
		safe = "repo"
	}
	return filepath.Join(m.cfg.Dir, safe+".git")
}

// mirrorReady reports whether the mirror still has its bare-repo skeleton. A
// deleted directory is treated as stale so the next request re-creates and
// refetches it instead of serving a failure.
func mirrorReady(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "HEAD"))
	return err == nil
}

// repo returns (creating on first use) the state for one entry/repository.
func (m *GitMirror) repo(key string) *mirrorRepo {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.repos[key]; ok {
		return r
	}
	r := &mirrorRepo{key: key, dir: m.repoDir(key), stale: true}
	m.repos[key] = r
	return r
}

// diskUsage refreshes the cached mirror size at most once per scan interval.
// It also applies retention (drop idle repositories) and raises the cap alarm.
func (m *GitMirror) diskUsage() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if now.Sub(m.scanned) < mirrorScanInterval && m.scanned.After(time.Time{}) {
		return m.totalBytes
	}
	for key, r := range m.repos {
		r.mu.Lock()
		idle := r.flight == nil && now.Sub(r.lastUsed) > m.cfg.Retention
		r.mu.Unlock()
		if idle {
			_ = os.RemoveAll(r.dir)
			delete(m.repos, key)
		}
	}
	m.totalBytes = treeBytes(m.cfg.Dir)
	m.scanned = now
	if m.totalBytes > m.cfg.MaxBytes && now.Sub(m.lastAlarm) > m.cfg.TTL {
		m.lastAlarm = now
		m.logf("cred-broker: mirror disk usage %d exceeds cap %d; degrading to direct proxy",
			m.totalBytes, m.cfg.MaxBytes)
	}
	return m.totalBytes
}

// OverCap reports the cached disk-gate verdict.
func (m *GitMirror) OverCap() bool {
	if m == nil {
		return false
	}
	return m.diskUsage() > m.cfg.MaxBytes
}

// Status snapshots every mirror repository for health/observability.
func (m *GitMirror) Status() []MirrorRepoStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	repos := make([]*mirrorRepo, 0, len(m.repos))
	for _, r := range m.repos {
		repos = append(repos, r)
	}
	m.mu.Unlock()
	now := m.now()
	out := make([]MirrorRepoStatus, 0, len(repos))
	for _, r := range repos {
		r.mu.Lock()
		st := MirrorRepoStatus{
			Key: r.key, Dir: r.dir, Stale: r.stale,
			Fresh:     !r.stale && now.Sub(r.lastFetch) < m.cfg.TTL,
			LastError: r.lastErr, UpstreamSum: r.upstreamBytes,
			Fetching: r.flight != nil,
		}
		if !r.lastFetch.IsZero() {
			st.AgeSeconds = int64(now.Sub(r.lastFetch).Seconds())
		}
		r.mu.Unlock()
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// MarkStale invalidates a repository after a push. The next fetch request (or
// the asynchronous write-through) refreshes it before serving, so a clone
// immediately after a push can never observe the pre-push head.
func (m *GitMirror) MarkStale(key string) {
	if m == nil {
		return
	}
	r := m.repo(key)
	r.mu.Lock()
	r.stale = true
	r.mu.Unlock()
}

// RefreshAsync kicks one background write-through fetch after a push. It is
// deliberately asynchronous: the push receipt must not wait for the mirror.
func (m *GitMirror) RefreshAsync(key, upstream string, env []string) {
	if m == nil || m.cfg.Mode != MirrorOn {
		return
	}
	r := m.repo(key)
	r.mu.Lock()
	if r.background {
		r.mu.Unlock()
		return
	}
	r.background = true
	r.mu.Unlock()
	go func() {
		defer func() {
			r.mu.Lock()
			r.background = false
			r.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), mirrorFetchTimeout)
		defer cancel()
		_, _, _ = m.ensure(ctx, key, upstream, env)
	}()
}

// ensure makes the mirror fresh, collapsing concurrent refreshes of the same
// repository into one upstream fetch. It returns hit=true when the caller may
// serve locally, plus the bytes fetched by this call (0 on a pure hit).
func (m *GitMirror) ensure(ctx context.Context, key, upstream string, env []string) (hit bool, fetched int64, err error) {
	r := m.repo(key)
	for {
		r.mu.Lock()
		now := m.now()
		r.lastUsed = now
		if !r.stale && !r.lastFetch.IsZero() && now.Sub(r.lastFetch) < m.cfg.TTL && mirrorReady(r.dir) {
			r.mu.Unlock()
			return true, 0, nil
		}
		if f := r.flight; f != nil {
			// Another request is already pulling this repository: wait for
			// the same result instead of issuing a second upstream fetch.
			r.mu.Unlock()
			select {
			case <-f.done:
				// Waiters did not pull anything themselves: only the leader's
				// row carries the upstream byte count, so summing rows cannot
				// double-count one fetch.
				return f.err == nil, 0, f.err
			case <-ctx.Done():
				return false, 0, ctx.Err()
			}
		}
		f := &mirrorFlight{done: make(chan struct{})}
		r.flight = f
		r.mu.Unlock()

		if m.OverCap() {
			f.err = errMirrorDiskFull
			f.bytes = 0
			r.mu.Lock()
			r.flight = nil
			r.stale = true
			r.lastErr = f.err.Error()
			close(f.done)
			r.mu.Unlock()
			return false, 0, f.err
		}

		bytesIn, ferr := m.fetchRepo(ctx, r, upstream, env)

		r.mu.Lock()
		f.err, f.bytes = ferr, bytesIn
		if ferr == nil {
			r.lastFetch = m.now()
			r.stale = false
			r.lastErr = ""
			r.upstreamBytes += bytesIn
		} else {
			// A failed refresh keeps the old objects but must never be
			// served as fresh: callers fall back to the upstream proxy.
			r.stale = true
			r.lastErr = ferr.Error()
		}
		r.flight = nil
		close(f.done)
		r.mu.Unlock()
		return ferr == nil, bytesIn, ferr
	}
}

// fetchRepo initialises the bare mirror on first use and fetches heads/tags.
// It returns the upstream bytes received (pack files written during the call).
func (m *GitMirror) fetchRepo(ctx context.Context, r *mirrorRepo, upstream string, env []string) (int64, error) {
	if m.gitBin == "" {
		return 0, errors.New("git binary unavailable")
	}
	first := false
	if _, err := os.Stat(filepath.Join(r.dir, "HEAD")); err != nil {
		if err := os.MkdirAll(r.dir, 0o700); err != nil {
			return 0, fmt.Errorf("mirror mkdir: %w", err)
		}
		if _, err := m.runGit(ctx, r.dir, nil, "init", "--bare", "-q"); err != nil {
			return 0, err
		}
		for _, kv := range [][2]string{
			{"uploadpack.allowFilter", "true"},
			{"uploadpack.allowAnySHA1InWant", "true"},
			{"uploadpack.allowReachableSHA1InWant", "true"},
			{"gc.auto", "0"},
		} {
			if _, err := m.runGit(ctx, r.dir, nil, "config", kv[0], kv[1]); err != nil {
				return 0, err
			}
		}
		first = true
	}
	objs := filepath.Join(r.dir, "objects")
	before := treeBytes(objs)

	if m.cfg.fetch != nil {
		n, err := m.cfg.fetch(ctx, r.dir, upstream, env)
		if err != nil {
			return 0, err
		}
		if first {
			m.setHEAD(ctx, r.dir, upstream, env)
		}
		return n, nil
	}

	_, err := m.runGitTimeout(ctx, mirrorFetchTimeout, r.dir, env,
		"fetch", "-q", "--prune", "--no-tags", "--no-write-fetch-head", upstream,
		"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
	if err != nil {
		return 0, err
	}
	if first {
		m.setHEAD(ctx, r.dir, upstream, env)
	}
	n := treeBytes(objs) - before
	if n < 0 {
		n = 0
	}
	return n, nil
}

// setHEAD points the mirror HEAD at the upstream default branch so a clone
// checks out the same branch it would have checked out upstream.
func (m *GitMirror) setHEAD(ctx context.Context, dir, upstream string, env []string) {
	out, err := m.runGitTimeout(ctx, 30*time.Second, dir, env, "ls-remote", "--symref", upstream, "HEAD")
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			// "ref: refs/heads/main\tHEAD"
			if strings.HasPrefix(line, "ref: ") && strings.HasSuffix(line, "\tHEAD") {
				ref := strings.TrimSuffix(strings.TrimPrefix(line, "ref: "), "\tHEAD")
				if strings.HasPrefix(ref, "refs/heads/") {
					_, _ = m.runGit(ctx, dir, nil, "symbolic-ref", "HEAD", ref)
					return
				}
			}
		}
	}
	// Fallback: first mirrored head, preferring the conventional names.
	out, _ = m.runGit(ctx, dir, nil, "for-each-ref", "--format=%(refname)", "refs/heads/")
	var heads []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			heads = append(heads, l)
		}
	}
	pref := func(name string) bool {
		for _, h := range heads {
			if h == "refs/heads/"+name {
				_, _ = m.runGit(ctx, dir, nil, "symbolic-ref", "HEAD", h)
				return true
			}
		}
		return false
	}
	for _, name := range []string{"beta", "main", "master"} {
		if pref(name) {
			return
		}
	}
	if len(heads) > 0 {
		_, _ = m.runGit(ctx, dir, nil, "symbolic-ref", "HEAD", heads[0])
	}
}

func protoEnv(proto string) []string {
	if proto == "" {
		return nil
	}
	return []string{"GIT_PROTOCOL=" + proto}
}

// Advertise writes the upload-pack ref advertisement (info/refs). Protocol v2
// has no "# service=" preamble; v0 does, exactly like git http-backend.
func (m *GitMirror) Advertise(ctx context.Context, key, proto string, w io.Writer) error {
	r := m.repo(key)
	env := append(os.Environ(), protoEnv(proto)...)
	out, err := m.runGitTimeout(ctx, mirrorServeTimeout, r.dir, env,
		"upload-pack", "--stateless-rpc", "--advertise-refs", ".")
	if err != nil {
		return err
	}
	if proto != "version=2" {
		if _, err := io.WriteString(w, mirrorPktLine("# service=git-upload-pack\n")+"0000"); err != nil {
			return err
		}
	}
	_, err = w.Write(out)
	return err
}

// UploadPack streams a stateless-rpc upload-pack request from the mirror. It
// buffers the first chunk before committing the HTTP response: a child that
// fails without producing output can still be replaced by the upstream proxy.
// started reports whether anything was written to w.
func (m *GitMirror) UploadPack(ctx context.Context, key, proto string, body []byte, w io.Writer) (started bool, err error) {
	r := m.repo(key)
	cmd := exec.CommandContext(ctx, m.gitBin, "upload-pack", "--stateless-rpc", ".")
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), protoEnv(proto)...)
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return false, err
	}
	buf := make([]byte, 32*1024)
	n, rerr := io.ReadFull(out, buf)
	if n == 0 && rerr != nil {
		_ = cmd.Wait()
		return false, fmt.Errorf("upload-pack: %v: %s", rerr, strings.TrimSpace(stderr.String()))
	}
	if _, werr := w.Write(buf[:n]); werr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return true, werr
	}
	_, cerr := io.Copy(w, out)
	werr := cmd.Wait()
	if werr != nil {
		return true, fmt.Errorf("upload-pack: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return true, cerr
}

// WantsMissing returns the want OIDs the mirror cannot resolve. A promisor or
// arbitrary-OID request that names an absent object must go back to the
// upstream proxy instead of being answered with a bare upload-pack error.
func (m *GitMirror) WantsMissing(ctx context.Context, key string, body []byte) ([]string, error) {
	oids := wantedOIDs(body)
	if len(oids) == 0 {
		return nil, nil
	}
	r := m.repo(key)
	cmd := exec.CommandContext(ctx, m.gitBin, "cat-file", "--batch-check=%(objectname)")
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader(strings.Join(oids, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		return oids, err
	}
	var missing []string
	present := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 {
			present[f[0]] = true
		}
	}
	for _, oid := range oids {
		if !present[oid] {
			missing = append(missing, oid)
		}
	}
	return missing, nil
}

// wantedOIDs extracts want lines from a v0 or v2 upload-pack request body.
func wantedOIDs(body []byte) []string {
	var out []string
	seen := map[string]bool{}
	rest := body
	for len(rest) >= 4 {
		var n int
		if _, err := fmt.Sscanf(string(rest[:4]), "%04x", &n); err != nil || n < 4 || n > len(rest) {
			break
		}
		if n == 4 {
			rest = rest[4:]
			continue
		}
		line := string(rest[4:n])
		rest = rest[n:]
		if strings.HasPrefix(line, "want ") {
			f := strings.Fields(line)
			if len(f) >= 2 && isHexOID(f[1]) && !seen[f[1]] {
				seen[f[1]] = true
				out = append(out, f[1])
			}
		}
	}
	return out
}

func mirrorPktLine(s string) string {
	return fmt.Sprintf("%04x%s", len(s)+4, s)
}

// treeBytes sums regular file sizes below root (0 when absent).
func treeBytes(root string) int64 {
	var total int64
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func (m *GitMirror) runGit(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return m.runGitTimeout(ctx, 0, dir, env, args...)
}

func (m *GitMirror) runGitTimeout(ctx context.Context, timeout time.Duration, dir string, env []string, args ...string) ([]byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, m.gitBin, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	} else {
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return stdout.Bytes(), fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// mirrorKey is the per-entry, per-repository namespace (upstreams differ even
// when the owner/repo spelling matches).
func mirrorKey(entryName, repo string) string {
	return entryName + "/" + repo
}

// mirrorUpstream is the repository URL the mirror fetches from, matching the
// credential entry's upstream base.
func mirrorUpstream(entry Entry, repoEsc string) string {
	return strings.TrimSuffix(entry.Upstream, "/") + "/" + repoEsc
}
