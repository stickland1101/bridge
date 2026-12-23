package credbroker

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limits for the POC. A receive-pack body is buffered because the command
// list (the only place ref names and old/new oids appear) must be parsed
// before the pack is forwarded. A larger body is refused with a clear code
// rather than forwarded unchecked (design doc §5.1 step 2, §7.4 risk 1).
const (
	maxPushBody      = 256 << 20
	maxAdvertiseBody = 16 << 20
	maxPktLine       = 65520
)

// repoPattern restricts forwarded paths to owner/repo.git: no traversal, no
// empty segments.
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*\.git$`)

// GitRelay is the smart-HTTP data plane. It speaks the same endpoints a git
// client uses against a normal host (info/refs, git-upload-pack,
// git-receive-pack), verifies the capability token on every request, injects
// the upstream credential only on the outbound hop, and enforces the ref
// policy on the receive-pack command list.
type GitRelay struct {
	store   *Store
	audit   *AuditLog
	entries map[string]Entry
	client  *http.Client
	locks   keyedMutex
	gitBin  string
	// Cross-request object cache for ancestry checks (see checkAncestry):
	// objects are immutable by OID, so a bare repo per upstream+repo that
	// accumulates only the blobs/commits actually fetched on demand can be
	// shared read-only (via objects/info/alternates) by every throwaway
	// mirror. cacheMu guards cacheDirs; fetchMu serializes writes (fetches)
	// into a cache repo so concurrent pushes cannot corrupt it.
	cacheMu   sync.Mutex
	cacheDirs map[string]string
	fetchMu   sync.Mutex
	// mirror is the optional per-repository bare mirror (CRED_MIRROR). Nil
	// keeps the relay on the byte-for-byte upstream proxy path.
	mirror *GitMirror
}

// NewGitRelay builds the relay over a capability store and a set of entries.
func NewGitRelay(store *Store, audit *AuditLog, entries map[string]Entry) *GitRelay {
	tr := &http.Transport{
		// No proxy inheritance: the broker is the egress point (OSS report
		// §5.3 anti-SSRF table: Transport.Proxy = nil).
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     false, // git smart HTTP is h1 (Daytona h2 caveat, OSS §2.1)
	}
	bin, _ := exec.LookPath("git")
	return &GitRelay{
		store:     store,
		audit:     audit,
		entries:   entries,
		client:    &http.Client{Transport: tr},
		gitBin:    bin,
		cacheDirs: map[string]string{},
	}
}

// EnableGitMirror attaches the broker-side mirror. It is explicit opt-in:
// while it is not called (or Mode is off) every git exchange keeps the legacy
// upstream proxy behaviour byte-for-byte.
func (g *GitRelay) EnableGitMirror(cfg MirrorConfig) error {
	m, err := NewGitMirror(cfg)
	if err != nil {
		return err
	}
	g.mirror = m
	return nil
}

// SetMirrorLogger routes mirror disk/alarm messages into the broker log.
func (g *GitRelay) SetMirrorLogger(f func(format string, args ...any)) {
	if g.mirror != nil {
		g.mirror.SetLogger(f)
	}
}

// MirrorStatus snapshots mirror freshness/stale state for observability.
func (g *GitRelay) MirrorStatus() []MirrorRepoStatus {
	return g.mirror.Status()
}

type gitRoute struct {
	entryName string
	entry     Entry
	repo      string // owner/repo.git, decoded and validated
	repoEsc   string // escaped form for the upstream URL
	tail      string // info/refs | git-upload-pack | git-receive-pack
	tailEsc   string
	op        string
	rawQuery  string
}

// countingReadCloser and countingResponseWriter are the single measurement
// point for git traffic: every fetch/push HTTP exchange passes through
// ServeHTTP, so request-body and response-body bytes are counted there
// regardless of endpoint or upstream path.
type countingReadCloser struct {
	io.ReadCloser
	n int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n += int64(n)
	return n, err
}

type countingResponseWriter struct {
	http.ResponseWriter
	n      int64
	status int
}

func (w *countingResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *countingResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	return n, err
}

func (g *GitRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cw := &countingResponseWriter{ResponseWriter: w}
	var cr *countingReadCloser
	if r.Body != nil {
		cr = &countingReadCloser{ReadCloser: r.Body}
		r.Body = cr
	}
	w = cw
	rt, d := g.route(r)
	if d != nil {
		g.deny(w, nil, d, r)
		return
	}

	token := tokenFromRequest(r)
	// Push requests carry no ref at the HTTP level (the advertisement is
	// read-only, the command list arrives in the body), so they are gated on
	// entry+op+repo here; every command in the body is judged later.
	var cap *Capability
	if rt.op == OpPush {
		cap, d = g.store.AuthorizeOp(token, rt.entryName, rt.repo, rt.op)
	} else {
		cap, d = g.store.Authorize(token, rt.entryName, rt.repo, rt.op, "")
	}
	if d != nil {
		g.deny(w, cap, d, r)
		return
	}
	// One post-transfer row per authorized exchange carries the byte
	// baseline. The pre-transfer allow row above stays fail-closed and
	// byte-free; aggregation is scoped to Event=traffic.git.
	var mnote *mirrorNote
	defer func() {
		ev := eventFor(cap)
		ev.Event = "traffic.git"
		ev.Entry = rt.entryName
		ev.Op = rt.op
		ev.Repo = rt.repo
		ev.Decision = "allow"
		ev.Result = "ok"
		if cw.status >= 400 {
			ev.Result = "error"
		}
		ev.Detail = fmt.Sprintf("repo=%s endpoint=%s status=%d", rt.repo, rt.tail, cw.status)
		if mnote != nil {
			// Shadow mode does not serve, so the response bytes this exchange
			// pulled from upstream are exactly what the mirror would have saved.
			if mnote.State == "shadow_hit" {
				mnote.WouldSave = cw.n
			}
			ev.Detail += " " + mnote.detail()
		}
		if cr != nil {
			ev.BytesIn = cr.n
		}
		ev.BytesOut = cw.n
		_ = g.audit.Write(ev)
	}()

	switch {
	case rt.op == OpPush && rt.tail == "info/refs":
		if d := g.auditAllow(cap, rt, ""); d != nil {
			g.deny(w, cap, d, r)
			return
		}
		g.forwardAdvertise(w, r, rt)
	case rt.op == OpPush:
		g.handleReceivePack(w, r, rt, cap)
	default:
		// upload-pack POST bodies carry the want/have negotiation and are
		// forwarded verbatim — with one exception: git gzip-compresses large
		// bodies (Content-Encoding: gzip). Two shapes cross the compression
		// threshold: a batch promisor fetch on checkout of a tree:0/blob:none
		// partial clone (thousands of wants), and the ls-refs listing a
		// multi-refspec fetch sends first (one prefix line per requested
		// ref; dozens of long branch names are enough). upstreamRequest
		// deliberately does not forward Content-Encoding, so forwarding the
		// compressed bytes would make the upstream parse gzip as pkt-lines
		// (HTTP 400, "expected 'packfile'" for fetch and "expected flush
		// after ref listing" for ls-refs on the client; single-refspec/small
		// bodies stay uncompressed and used to work). Decode here, the same
		// way readPushBody already does for receive-pack, and refuse
		// encodings we cannot decode instead of forwarding them blind.
		body, err := io.ReadAll(io.LimitReader(r.Body, maxPushBody+1))
		if err != nil || len(body) > maxPushBody {
			g.deny(w, cap, &Denial{Code: CodeBadRequest, Entry: rt.entryName, Op: rt.op,
				Hint: "request body unreadable or too large"}, r)
			return
		}
		body, d = decodeRequestBody(body, r.Header.Get("Content-Encoding"), "upload-pack")
		if d != nil {
			d.Entry, d.Op = rt.entryName, rt.op
			g.deny(w, cap, d, r)
			return
		}
		if d := g.auditAllow(cap, rt, ""); d != nil {
			g.deny(w, cap, d, r)
			return
		}
		if served, note := g.tryMirror(w, r, rt, body); note != nil {
			mnote = note
			if served {
				return
			}
		}
		g.forward(w, r, rt, body)
	}
}

// handleReceivePack validates the command list (entry/op/ref/delete) and the
// fast-forward property, then forwards the untouched bytes upstream.
func (g *GitRelay) handleReceivePack(w http.ResponseWriter, r *http.Request, rt *gitRoute, cap *Capability) {
	if r.Method != http.MethodPost {
		g.deny(w, cap, &Denial{Code: CodeBadRequest, Entry: rt.entryName, Op: OpPush,
			Hint: "receive-pack requires POST"}, r)
		return
	}
	body, d := readPushBody(r)
	if d != nil {
		d.Entry, d.Op = rt.entryName, OpPush
		g.deny(w, cap, d, r)
		return
	}
	cmds, packOff, d := parsePushCommands(body)
	if d != nil {
		d.Entry, d.Op = rt.entryName, OpPush
		g.deny(w, cap, d, r)
		return
	}

	// Serialize receive-packs per token: interleaved branch updates on one
	// ticket would race the upstream (design doc §5.1 并发).
	unlock := g.locks.lock(cap.ID)
	defer unlock()

	for _, cmd := range cmds {
		if d := g.checkPushCommand(cap, rt, cmd); d != nil {
			g.deny(w, cap, d, r)
			return
		}
	}
	if d := g.checkAncestry(r.Context(), rt, cmds, body[packOff:]); d != nil {
		g.deny(w, cap, d, r)
		return
	}
	if d := g.auditAllow(cap, rt, pushScope(cmds)); d != nil {
		g.deny(w, cap, d, r)
		return
	}
	// The mirror never serves receive-pack, but a successful push changes
	// what it must advertise. Invalidate before forwarding (a concurrent
	// clone must not keep serving the pre-push head) and again after the
	// receipt, then write through in the background: the push response is
	// never delayed by the mirror refresh.
	mkey := ""
	if g.mirror != nil && g.mirror.Mode() != MirrorOff {
		mkey = mirrorKey(rt.entryName, rt.repo)
		g.mirror.MarkStale(mkey)
	}
	status := g.forward(w, r, rt, body)
	if mkey != "" {
		g.mirror.MarkStale(mkey)
		if status == http.StatusOK {
			if env, err := g.upstreamGitEnv(rt); err == nil {
				g.mirror.RefreshAsync(mkey, mirrorUpstream(rt.entry, rt.repoEsc), env)
			}
		}
	}
}

// route splits /v1/git/<entry>/<owner>/<repo>.git/<tail>. The entry may be
// escaped (git%2Fgithub) or span several segments (git/github), so the longest
// configured prefix wins.
func (g *GitRelay) route(r *http.Request) (*gitRoute, *Denial) {
	esc := r.URL.EscapedPath()
	if !strings.HasPrefix(esc, "/v1/git/") {
		return nil, &Denial{Code: CodeBadRequest, Hint: "unknown route"}
	}
	segs := strings.Split(strings.TrimPrefix(esc, "/v1/git/"), "/")
	name, entry, used := "", Entry{}, 0
	for i := len(segs); i >= 1; i-- {
		cand, err := url.PathUnescape(strings.Join(segs[:i], "/"))
		if err != nil {
			continue
		}
		if e, ok := g.entries[cand]; ok {
			name, entry, used = cand, e, i
			break
		}
	}
	if name == "" {
		return nil, &Denial{Code: CodeBadRequest, Hint: "unknown entry"}
	}
	rest := segs[used:]
	dot := -1
	for i, s := range rest {
		if strings.HasSuffix(s, ".git") {
			dot = i
			break
		}
	}
	if dot < 0 {
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "path does not name a <owner>/<repo>.git"}
	}
	repoEsc := strings.Join(rest[:dot+1], "/")
	repo, err := url.PathUnescape(repoEsc)
	if err != nil || !repoPattern.MatchString(repo) || strings.Contains(repo, "..") {
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "malformed repository path"}
	}
	tailEsc := strings.Join(rest[dot+1:], "/")
	tail, err := url.PathUnescape(tailEsc)
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "malformed path"}
	}

	rt := &gitRoute{
		entryName: name, entry: entry, repo: repo, repoEsc: repoEsc,
		tail: tail, tailEsc: tailEsc, rawQuery: r.URL.RawQuery,
	}
	switch tail {
	case "info/refs":
		switch r.URL.Query().Get("service") {
		case "git-upload-pack":
			rt.op = OpFetch
		case "git-receive-pack":
			rt.op = OpPush
		default:
			return nil, &Denial{Code: CodeBadRequest, Entry: name,
				Hint: "info/refs without a supported service"}
		}
	case "git-upload-pack":
		rt.op = OpFetch
	case "git-receive-pack":
		rt.op = OpPush
	default:
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "unsupported endpoint"}
	}
	return rt, nil
}

// forward performs the outbound request with the upstream credential injected.
// The lane's Authorization (its capability token) is never forwarded. It
// returns the upstream HTTP status (0 when nothing was received) so callers
// like receive-pack can decide whether a write-through refresh is warranted.
func (g *GitRelay) forward(w http.ResponseWriter, r *http.Request, rt *gitRoute, body []byte) int {
	req, secret, err := g.upstreamRequest(r, rt, body)
	if err != nil {
		_ = g.audit.Write(Event{Actor: "lane", Event: "use.git", Entry: rt.entryName,
			Op: rt.op, Decision: "allow", Result: "error", Code: "upstream-error",
			Detail: "upstream credential unavailable"})
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName,
			Op: rt.op, Hint: "upstream credential unavailable"})
		return 0
	}
	_ = secret

	resp, err := g.client.Do(req)
	if err != nil {
		_ = g.audit.Write(Event{Actor: "lane", Event: "use.git", Entry: rt.entryName,
			Op: rt.op, Decision: "allow", Result: "error", Code: "upstream-error",
			Detail: "upstream request failed"})
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName,
			Op: rt.op, Hint: "upstream request failed"})
		return 0
	}
	defer resp.Body.Close()
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	return resp.StatusCode
}

// upstreamGitEnv is the credential environment for broker-spawned git
// processes (ancestry checks and mirror fetches). The secret arrives through
// the environment, never argv, so it cannot leak through ps.
func (g *GitRelay) upstreamGitEnv(rt *gitRoute) ([]string, error) {
	secret, err := rt.entry.Secret()
	if err != nil {
		return nil, err
	}
	user := rt.entry.Username
	if user == "" {
		user = "x-access-token"
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))
	return append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	), nil
}

// tryMirror attempts to serve an upload-pack/info-refs exchange from the
// broker mirror. served=false means the caller must proxy upstream; note is
// always non-nil when the mirror was consulted so the traffic row can carry
// cache_hit/upstream_bytes (UNKNOWN when unmeasured, never a silent 0).
func (g *GitRelay) tryMirror(w http.ResponseWriter, r *http.Request, rt *gitRoute, body []byte) (served bool, note *mirrorNote) {
	m := g.mirror
	if m == nil || m.Mode() == MirrorOff {
		return false, nil
	}
	if !m.Allowed(rt.repo) {
		return false, &mirrorNote{State: "bypass", CacheHit: "UNKNOWN", UpstreamBytes: "UNKNOWN"}
	}
	key := mirrorKey(rt.entryName, rt.repo)
	upstream := mirrorUpstream(rt.entry, rt.repoEsc)
	env, err := g.upstreamGitEnv(rt)
	if err != nil {
		return false, &mirrorNote{State: "bypass", CacheHit: "UNKNOWN", UpstreamBytes: "UNKNOWN"}
	}

	if m.Mode() == MirrorShadow {
		hit, fetched, ferr := m.ensure(r.Context(), key, upstream, env)
		n := &mirrorNote{State: "shadow_miss", CacheHit: "false", UpstreamBytes: "UNKNOWN"}
		if ferr == nil {
			n.UpstreamBytes = strconv.FormatInt(fetched, 10)
			if hit {
				n.State, n.CacheHit = "shadow_hit", "true"
			}
		}
		return false, n
	}

	hit, fetched, ferr := m.ensure(r.Context(), key, upstream, env)
	n := &mirrorNote{State: "miss", CacheHit: "false", UpstreamBytes: strconv.FormatInt(fetched, 10)}
	if ferr != nil {
		if errors.Is(ferr, errMirrorDiskFull) {
			n.State = "degraded"
		} else {
			n.State = "stale"
		}
		n.CacheHit, n.UpstreamBytes = "UNKNOWN", "UNKNOWN"
		return false, n
	}
	if hit {
		n.State, n.CacheHit = "hit", "true"
	}

	proto := r.Header.Get("Git-Protocol")
	if rt.tail == "info/refs" {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header().Set("Cache-Control", "no-cache")
		if err := m.Advertise(r.Context(), key, proto, w); err != nil {
			// Advertise buffers before writing, so a failing child leaves the
			// response untouched and the upstream proxy can still answer.
			m.logf("cred-broker: mirror advertise failed for %s: %v; proxying upstream", key, err)
			n.State, n.CacheHit = "bypass", "false"
			return false, n
		}
		return true, n
	}

	// A promisor/arbitrary-OID want that the mirror cannot resolve must go
	// back to the upstream proxy, never become a bare upload-pack 400.
	if missing, merr := m.WantsMissing(r.Context(), key, body); merr != nil || len(missing) > 0 {
		n.State, n.CacheHit = "bypass", "false"
		return false, n
	}
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	started, serr := m.UploadPack(r.Context(), key, proto, body, w)
	if !started {
		n.State, n.CacheHit = "bypass", "false"
		return false, n
	}
	if serr != nil {
		// The response is already committed; report the failure in the
		// traffic row instead of attempting an impossible second reply.
		n.UpstreamBytes = "UNKNOWN"
	}
	return true, n
}

// forwardAdvertise buffers the receive-pack advertisement, drops the thin-pack
// capability and forwards it. Without thin-pack the client sends a
// self-contained pack, which is what lets the broker index the received pack
// to check fast-forwardness (see checkAncestry).
func (g *GitRelay) forwardAdvertise(w http.ResponseWriter, r *http.Request, rt *gitRoute) {
	req, _, err := g.upstreamRequest(r, rt, nil)
	if err != nil {
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.op})
		return
	}
	resp, err := g.client.Do(req)
	if err != nil {
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.op})
		return
	}
	defer resp.Body.Close()
	copyResponseHeaders(w.Header(), resp.Header)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAdvertiseBody))
	if err != nil {
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.op})
		return
	}
	if out, err := dropPktCapabilities(raw, "thin-pack"); err == nil {
		raw = out
	}
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(raw)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

// upstreamRequest builds the outbound request: upstream URL + injected Basic
// credential, with only the protocol headers git needs forwarded.
// Content-Encoding is intentionally absent from that set: callers must hand
// over a decoded body (fetch via decodeRequestBody, push via readPushBody),
// never compressed bytes paired with a stripped header.
func (g *GitRelay) upstreamRequest(r *http.Request, rt *gitRoute, body []byte) (*http.Request, string, error) {
	secret, err := rt.entry.Secret()
	if err != nil {
		return nil, "", err
	}
	target := strings.TrimSuffix(rt.entry.Upstream, "/") + "/" + rt.repoEsc + "/" + rt.tailEsc
	if rt.rawQuery != "" {
		target += "?" + rt.rawQuery
	}
	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, rd)
	if err != nil {
		return nil, "", err
	}
	for _, h := range []string{"Accept", "Content-Type", "Git-Protocol", "Accept-Language", "User-Agent"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "cred-broker-poc")
	}
	user := rt.entry.Username
	if user == "" {
		user = "x-access-token"
	}
	req.SetBasicAuth(user, secret)
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}
	return req, secret, nil
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vs := range src {
		switch http.CanonicalHeaderKey(k) {
		case "Www-Authenticate", "Set-Cookie", "Connection", "Content-Length", "Transfer-Encoding":
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// checkPushCommand judges the ref dimension of one command: scope, protected
// refs and deletion. Fast-forwardness is checked separately.
//
// Create and fast-forward update are deliberately indistinguishable here:
// Authorize judges the ref name only, and checkAncestry judges the update
// against the live upstream tip (never the client-sent old value), so an
// authorized lane ref may be created and then advanced by fast-forward for
// the life of the capability.
//
// A zero new OID passes only the static merged-source gate (fix/feat source
// ref inside the capability's push scope, never main/master/beta or
// backup/live patterns). It does not need Grant.Delete; checkAncestry
// additionally proves that the live source tip is merged into the live beta
// tip before anything is sent upstream.
func (g *GitRelay) checkPushCommand(cap *Capability, rt *gitRoute, cmd pushCommand) *Denial {
	deleteRef := isZeroOID(cmd.New)
	if d := cap.AuthorizePush(g.store.now(), rt.entryName, rt.repo, cmd.Ref, deleteRef); d != nil {
		return d
	}
	if deleteRef {
		return cap.checkDeleteGrant(rt.entryName, cmd.Ref)
	}
	return nil
}

// Timeouts for the ancestry check. The old implementation ran every git
// operation under the bare request context, so a fetch of a large repo's
// tip snapshots could run until the client's own (90s) push timeout killed
// the connection while the broker still held the per-capability lock. Each
// stage now has a bounded budget and the whole check has an overall budget
// (ancestryOverallTimeout) that fits inside a typical push client's timeout:
// expiry fails closed (a denial), never a hang and never a blind allow.
// They are vars so tests can shrink them.
var (
	ancestryOverallTimeout  = 75 * time.Second
	ancestryLSRemoteTimeout = 30 * time.Second
	ancestryFetchTimeout    = 60 * time.Second
	ancestryIndexTimeout    = 60 * time.Second
	ancestryLocalTimeout    = 15 * time.Second
)

// maxAncestryWalkCommits bounds one walker traversal; exceeding it is
// treated as inconclusive (fail closed after expansion attempts), not as
// proof either way.
const maxAncestryWalkCommits = 1 << 20

// checkAncestry refuses non-fast-forward updates to refs that already exist
// upstream. Whether a push is a fast-forward is decided from the upstream
// tip OID (ls-remote: refs only, no objects) and the commit graph carried
// by the received pack, asking git itself about commit parentage
// (cat-file --batch). This is what catches `git push --force`: the client
// sends old == current tip in that case, so comparing old with the tip is
// not enough.
//
// Why not the previous design (5276, okx): it fetched a depth-1 snapshot
// (commit + trees + blobs) of every updated ref's tip, and on any index or
// walk failure fell back to fetching *all* heads — depth-1, then full
// history — into a throwaway mirror that it then discarded and refetched.
// On a large repo a depth-1 snapshot fetch alone can exceed the push
// client's 90s timeout (the crawl branch tip tree is the payload), so a
// fast-forward update timed out twice even though a new-branch push had
// succeeded. The mirror also grafted every head at the shallow boundary,
// which could lose a valid merge walk (its parent edges were cut), forcing
// the expensive full-refetch fallback on the common merge path.
//
// The replacement resolves only what the proof actually needs, in order:
//
//  1. No tip upstream (ref creation) or tip == new (no-op): no ancestry
//     proof exists to check, so allow without indexing the pack or
//     fetching any object. Upstream receive-pack still validates the pack.
//  2. Index the pack (--fix-thin) in an empty mirror that merely
//     alternates to the shared object cache. A self-contained pack — the
//     normal shape, since forwardAdvertise drops thin-pack — indexes with
//     zero fetches.
//  3. If indexing fails, the pack is thin: scan it for REF_DELTA base OIDs
//     (git index-pack does not report them) and fetch exactly those
//     objects, by OID, on demand (filtered tree:0 first, then plain).
//     A base may be historical, not in any current tip snapshot.
//  4. Walk parents from the new OID by ID (cat-file --batch over the pack
//     plus cache). Reaching the tip ID — including as the *second* parent
//     of a merge whose first-parent object is absent from the mirror —
//     proves fast-forward (5277); merge-base --is-ancestor cannot do this
//     with a missing object in the graph. Exhausting the walk at roots
//     with no missing object proves non-fast-forward.
//  5. Only if the walk is inconclusive (it hit OIDs the pack excluded as
//     "haves") expand, progressively and single-target: fetch the missing
//     OIDs by OID, then the updated refs' commit-only history
//     (--filter=tree:0, no trees/blobs), then other heads one at a time
//     (refs from ls-remote, objects commit-only), re-walking after each
//     stage and stopping as soon as the outcome is decided. A
//     depth-1 snapshot of a single head, fetched into a fresh repo so
//     cached commit-only objects cannot suppress tree/blob transfer, is
//     the last resort for thin-pack bases when the upstream refuses OID
//     wants.
//
// Fetched objects land in a per-upstream-repo cache bare repo shared by
// later pushes on this relay (objects are immutable by OID; tips are
// re-read with ls-remote on every push, so the cache can never make a
// stale tip look current). Nothing is ever fetched for all heads at once.
//
// Deletions use the same walk in reverse: checkPushCommand only admits
// fix/feat source refs, and this function proves the deleted
// ref's live upstream tip is an ancestor of the live beta tip (walking from
// beta, commit-only). Deletion has an empty pack, so the proof relies on the
// bounded on-demand expansions; a disproven or inconclusive proof is refused
// as delete-denied, never forwarded upstream.
//
// Fail-closed: if the pack cannot be indexed or the walk cannot be decided
// after the bounded expansions above, the update is refused as
// non-fast-forward (or delete-denied for a deletion) — exactly the old
// gate's outcome for force/non-FF pushes, which still fail step 4/5 against
// the complete graph. Policy checks (checkPushCommand) run before this point
// and are unchanged.
func (g *GitRelay) checkAncestry(ctx context.Context, rt *gitRoute, cmds []pushCommand, pack []byte) *Denial {
	if g.gitBin == "" {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush,
			Hint: "git binary unavailable; cannot verify fast-forward"}
	}
	ctx, cancel := context.WithTimeout(ctx, ancestryOverallTimeout)
	defer cancel()

	env, err := g.upstreamGitEnv(rt)
	if err != nil {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush, Hint: "upstream credential unavailable"}
	}
	upstream := strings.TrimSuffix(rt.entry.Upstream, "/") + "/" + rt.repoEsc

	// Phase 0: tip OIDs only (ls-remote, no object transfer). A scratch
	// directory is required because runGit executes inside a repo dir.
	tmp, err := os.MkdirTemp("", "cred-broker-push-*")
	if err != nil {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush, Hint: "cannot create mirror"}
	}
	defer os.RemoveAll(tmp)
	if _, err := g.runGitTimeout(ctx, ancestryLocalTimeout, tmp, env, nil, "init", "--bare", "-q"); err != nil {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush, Hint: "cannot init mirror"}
	}

	type proof struct {
		cmd      pushCommand
		tip      string // ancestor OID that must be reached
		from     string // descendant OID to walk from
		delete   bool
		resolved walkOutcome
		missing  []string
	}
	var proofs []*proof
	var betaTip string
	betaLoaded := false
	loadBetaTip := func() (string, *Denial) {
		if betaLoaded {
			return betaTip, nil
		}
		tip, err := g.remoteTip(ctx, tmp, env, upstream, MergeRefBeta)
		if err != nil {
			return "", &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush,
				Hint: "cannot read upstream refs"}
		}
		betaLoaded = true
		betaTip = tip
		return tip, nil
	}
	for _, cmd := range cmds {
		if isZeroOID(cmd.New) {
			if protectedDelete(cmd.Ref) || !deletableSourceRef(cmd.Ref) {
				return &Denial{Code: CodeDeleteDenied, Entry: rt.entryName, Op: OpPush, Scope: cmd.Ref,
					Hint: "ref deletion is limited to merged fix/feat source branches; protected refs are never deletable"}
			}
			tip, err := g.remoteTip(ctx, tmp, env, upstream, cmd.Ref)
			if err != nil {
				return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush,
					Hint: "cannot read upstream refs"}
			}
			if tip == "" {
				return &Denial{Code: CodeDeleteDenied, Entry: rt.entryName, Op: OpPush, Scope: cmd.Ref,
					Hint: "source branch is not present upstream; cannot prove it is merged into beta"}
			}
			bt, d := loadBetaTip()
			if d != nil {
				return d
			}
			if bt == "" {
				return &Denial{Code: CodeDeleteDenied, Entry: rt.entryName, Op: OpPush, Scope: cmd.Ref,
					Hint: "beta ref is missing upstream; cannot prove source branch is merged"}
			}
			proofs = append(proofs, &proof{cmd: cmd, tip: tip, from: bt, delete: true, resolved: walkInconclusive})
			continue
		}
		tip, err := g.remoteTip(ctx, tmp, env, upstream, cmd.Ref)
		if err != nil {
			return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush,
				Hint: "cannot read upstream refs"}
		}
		if tip == "" || strings.EqualFold(tip, cmd.New) {
			continue // creating the ref, or no-op update: nothing to prove
		}
		proofs = append(proofs, &proof{cmd: cmd, tip: tip, from: cmd.New, resolved: walkInconclusive})
	}
	if len(proofs) == 0 {
		return nil
	}

	// Shared object cache (best effort): the mirror sees cached objects via
	// alternates; fetches go to the cache so later pushes reuse them.
	fetchDir := tmp
	if cacheDir := g.cacheRepo(ctx, upstream); cacheDir != "" {
		alt := filepath.Join(tmp, "objects", "info", "alternates")
		if err := os.MkdirAll(filepath.Dir(alt), 0o700); err == nil {
			if err := os.WriteFile(alt, []byte(filepath.Join(cacheDir, "objects")+"\n"), 0o600); err == nil {
				fetchDir = cacheDir
			}
		}
	}

	indexPack := func() error {
		_, err := g.runGitTimeout(ctx, ancestryIndexTimeout, tmp, nil, bytes.NewReader(pack), "index-pack", "--stdin", "--fix-thin")
		return err
	}
	if len(pack) > 0 {
		if err := indexPack(); err != nil {
			// Thin pack: fetch its external delta bases by OID, then retry.
			if bases, serr := scanPackRefDeltaBases(pack); serr == nil && len(bases) > 0 {
				g.fetchOIDs(ctx, tmp, fetchDir, env, upstream, bases)
			}
			if err := indexPack(); err != nil {
				// Last resort for upstreams that refuse OID wants: one
				// head at a time (updated refs first), depth-1 snapshot,
				// retrying the index after each — never all heads at once.
				proofCmds := make([]pushCommand, 0, len(proofs))
				for _, pr := range proofs {
					proofCmds = append(proofCmds, pr.cmd)
				}
				if !g.resolvePackBySingleHeads(ctx, tmp, fetchDir, env, upstream, proofCmds, indexPack) {
					return &Denial{Code: CodeNonFastForward, Entry: rt.entryName, Op: OpPush,
						Hint: "received pack cannot be verified; refusing the update"}
				}
			}
		}
	}

	walkAll := func() {
		for _, p := range proofs {
			if p.resolved == walkProven || p.resolved == walkDisproven {
				continue
			}
			p.resolved, p.missing = g.walkIsAncestor(ctx, tmp, p.tip, p.from)
		}
	}
	allProven := func() bool {
		for _, p := range proofs {
			if p.resolved != walkProven {
				return false
			}
		}
		return true
	}
	disprovenDenial := func(p *proof) *Denial {
		if p.delete {
			return &Denial{Code: CodeDeleteDenied, Entry: rt.entryName, Op: OpPush, Scope: p.cmd.Ref,
				Hint: "source branch is not merged into beta; refusing the delete"}
		}
		return &Denial{Code: CodeNonFastForward, Entry: rt.entryName, Op: OpPush, Scope: p.cmd.Ref,
			Hint: "update is not a fast-forward of the current upstream tip"}
	}
	walkAll()
	if allProven() {
		return nil
	}
	for _, p := range proofs {
		if p.resolved == walkDisproven {
			return disprovenDenial(p)
		}
	}

	collectMissing := func() []string {
		seen := map[string]bool{}
		var out []string
		for _, p := range proofs {
			for _, m := range p.missing {
				k := strings.ToLower(m)
				if !seen[k] {
					seen[k] = true
					out = append(out, m)
				}
			}
		}
		return out
	}

	// Expansion 1: the exact OIDs the walk could not traverse.
	if missing := collectMissing(); len(missing) > 0 {
		g.fetchOIDs(ctx, tmp, fetchDir, env, upstream, missing)
		walkAll()
		if allProven() {
			return nil
		}
	}
	// Expansion 2: commit-only history of the updated refs themselves (for
	// a deletion, of beta, the ref whose history must contain the source tip).
	fetchedRefs := map[string]string{}
	for _, p := range proofs {
		if p.resolved == walkProven {
			continue
		}
		ref := p.cmd.Ref
		if p.delete {
			ref = MergeRefBeta
		}
		if _, ok := fetchedRefs[ref]; ok {
			continue
		}
		local := "refs/cred/tip"
		if p.delete {
			// Key the cached ref by the live beta tip: the shared cache
			// outlives one push, and fetchSingleRef treats an already-present
			// local ref as done. A beta that advanced must fetch its new
			// commits, not reuse the previous tip's ref name.
			local = "refs/cred/beta-" + strings.ToLower(p.from)
		} else if len(fetchedRefs) > 0 {
			local = fmt.Sprintf("refs/cred/tip%d", len(fetchedRefs))
		}
		fetchedRefs[ref] = local
		wantTip := p.tip
		if p.delete {
			// Expansion 2 fetches beta for a deletion; prove beta's tip.
			wantTip = p.from
		}
		g.fetchSingleRefAt(ctx, tmp, fetchDir, env, upstream, ref, wantTip, local, commitOnlyFetchVariants())
	}
	walkAll()
	if allProven() {
		return nil
	}
	// Expansion 3: other heads, one at a time, commit-only, stopping as
	// soon as every proof is decided. Head refs come from ls-remote
	// (metadata only); objects are fetched for a single head per step.
	heads, herr := g.remoteHeadsDetailed(ctx, tmp, env, upstream)
	if herr == nil {
		for i, head := range heads {
			if _, done := fetchedRefs[head.ref]; done {
				continue
			}
			// A disproof needs no more fetching once reached; check
			// decided state before spending another fetch.
			disproven := false
			for _, p := range proofs {
				if p.resolved == walkDisproven {
					disproven = true
				}
			}
			if disproven {
				break
			}
			local := fmt.Sprintf("refs/cred/head%d", i)
			fetchedRefs[head.ref] = local
			g.fetchSingleRefAt(ctx, tmp, fetchDir, env, upstream, head.ref, head.oid, local, commitOnlyFetchVariants())
			walkAll()
			if allProven() {
				return nil
			}
		}
	}
	// Final: a proven non-fast-forward (or unmerged deletion) anywhere
	// dominates; anything still undecided after the bounded, on-demand
	// expansions is refused closed.
	for _, p := range proofs {
		if p.resolved == walkDisproven {
			return disprovenDenial(p)
		}
	}
	for _, p := range proofs {
		if p.resolved != walkProven {
			if p.delete {
				return &Denial{Code: CodeDeleteDenied, Entry: rt.entryName, Op: OpPush, Scope: p.cmd.Ref,
					Hint: "source branch merge into beta cannot be verified; refusing the delete"}
			}
			return &Denial{Code: CodeNonFastForward, Entry: rt.entryName, Op: OpPush,
				Hint: "fast-forward cannot be verified; refusing the update"}
		}
	}
	return nil
}

// remoteTip returns the current OID of one ref, or "" if it does not exist.
func (g *GitRelay) remoteTip(ctx context.Context, dir string, env []string, upstream, ref string) (string, error) {
	out, err := g.runGitTimeout(ctx, ancestryLSRemoteTimeout, dir, env, nil, "ls-remote", "--heads", upstream, ref)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[1] == ref {
			return f[0], nil
		}
	}
	return "", nil
}

type remoteHead struct {
	ref string
	oid string
}

// remoteHeads lists every head ref. Metadata only; no objects move.
func (g *GitRelay) remoteHeads(ctx context.Context, dir string, env []string, upstream string) ([]string, error) {
	heads, err := g.remoteHeadsDetailed(ctx, dir, env, upstream)
	if err != nil {
		return nil, err
	}
	refs := make([]string, 0, len(heads))
	for _, h := range heads {
		refs = append(refs, h.ref)
	}
	return refs, nil
}

// remoteHeadsDetailed lists every head ref -> OID. Metadata only; no
// objects move.
func (g *GitRelay) remoteHeadsDetailed(ctx context.Context, dir string, env []string, upstream string) ([]remoteHead, error) {
	out, err := g.runGitTimeout(ctx, ancestryLSRemoteTimeout, dir, env, nil, "ls-remote", "--heads", upstream)
	if err != nil {
		return nil, err
	}
	var refs []remoteHead
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			refs = append(refs, remoteHead{ref: f[1], oid: f[0]})
		}
	}
	return refs, nil
}

// cacheRepo returns (creating on first use) the shared bare cache repo for
// one upstream repo, or "" if the cache is unavailable (callers then fetch
// into the throwaway mirror, which is still correct, just unshared).
func (g *GitRelay) cacheRepo(ctx context.Context, upstream string) string {
	g.cacheMu.Lock()
	if g.cacheDirs == nil {
		g.cacheDirs = map[string]string{}
	}
	if dir, ok := g.cacheDirs[upstream]; ok {
		g.cacheMu.Unlock()
		return dir
	}
	g.cacheMu.Unlock()

	dir, err := os.MkdirTemp("", "cred-broker-cache-*")
	if err != nil {
		return ""
	}
	if _, err := g.runGitTimeout(ctx, ancestryLocalTimeout, dir, nil, nil, "init", "--bare", "-q"); err != nil {
		_ = os.RemoveAll(dir)
		return ""
	}
	g.cacheMu.Lock()
	if existing, ok := g.cacheDirs[upstream]; ok {
		g.cacheMu.Unlock()
		_ = os.RemoveAll(dir)
		return existing
	}
	g.cacheDirs[upstream] = dir
	g.cacheMu.Unlock()
	return dir
}

func (g *GitRelay) objectPresent(ctx context.Context, dir, oid string) bool {
	if oid == "" {
		return false
	}
	_, err := g.runGitTimeout(ctx, ancestryLocalTimeout, dir, nil, nil, "cat-file", "-e", oid)
	return err == nil
}

// fetchVariants are the extra fetch arguments tried in order for one goal.
func commitOnlyFetchVariants() [][]string {
	return [][]string{
		{"--filter=tree:0"},
		{"--filter=blob:none"},
		{},
	}
}

// fetchOIDs fetches exactly the given objects by OID into fetchDir (the
// cache, or the mirror when no cache). It first tries one filtered batch
// fetch (tree:0 — commits only for commit wants; the wanted object itself
// is always included), then per-OID plain and blob:none retries for
// whatever is still absent. Presence is judged in mirror, which sees the
// cache through alternates. Returns true if any object became present.
func (g *GitRelay) fetchOIDs(ctx context.Context, mirror, fetchDir string, env []string, upstream string, oids []string) bool {
	var missing []string
	seen := map[string]bool{}
	for _, oid := range oids {
		k := strings.ToLower(oid)
		if seen[k] || isZeroOID(oid) {
			continue
		}
		seen[k] = true
		if !g.objectPresent(ctx, mirror, oid) {
			missing = append(missing, oid)
		}
	}
	if len(missing) == 0 {
		return false
	}
	g.fetchMu.Lock()
	defer g.fetchMu.Unlock()
	// Another push may have fetched some into the shared cache meanwhile.
	still := missing[:0]
	for _, oid := range missing {
		if !g.objectPresent(ctx, mirror, oid) {
			still = append(still, oid)
		}
	}
	missing = still
	if len(missing) == 0 {
		return false
	}
	anyNow := false
	const batch = 32
	for i := 0; i < len(missing); i += batch {
		end := min(i+batch, len(missing))
		args := append([]string{"fetch", "-q", "--no-tags", "--filter=tree:0", upstream}, missing[i:end]...)
		_, _ = g.runGitTimeout(ctx, ancestryFetchTimeout, fetchDir, env, nil, args...)
	}
	for _, oid := range missing {
		if g.objectPresent(ctx, mirror, oid) {
			anyNow = true
			continue
		}
		if _, err := g.runGitTimeout(ctx, ancestryFetchTimeout, fetchDir, env, nil, "fetch", "-q", "--no-tags", upstream, oid); err == nil && g.objectPresent(ctx, mirror, oid) {
			anyNow = true
			continue
		}
		if _, err := g.runGitTimeout(ctx, ancestryFetchTimeout, fetchDir, env, nil, "fetch", "-q", "--no-tags", "--filter=blob:none", upstream, oid); err == nil && g.objectPresent(ctx, mirror, oid) {
			anyNow = true
		}
	}
	return anyNow
}

// fetchSingleRef keeps the original signature/behavior (presence judged by
// localRef); callers that know the current remote tip use fetchSingleRefAt.
func (g *GitRelay) fetchSingleRef(ctx context.Context, mirror, fetchDir string, env []string, upstream, ref, localRef string, variants [][]string) bool {
	return g.fetchSingleRefAt(ctx, mirror, fetchDir, env, upstream, ref, "", localRef, variants)
}

// fetchSingleRefAt fetches one ref (exactly one refspec) into fetchDir under
// localRef, trying each variant's extra args in order until wantTip is
// present in mirror. Presence is judged by the current remote tip OID, not
// by whatever commit localRef happens to name: localRef names are reused
// across pushes in the shared cache, and a stale ref must never make the
// broker skip fetching the real tip. Returns whether wantTip is present.
func (g *GitRelay) fetchSingleRefAt(ctx context.Context, mirror, fetchDir string, env []string, upstream, ref, wantTip, localRef string, variants [][]string) bool {
	present := func() bool {
		if wantTip != "" {
			return g.objectPresent(ctx, mirror, wantTip)
		}
		// The ref lives in fetchDir (the cache or the mirror) while the
		// objects are judged in mirror, which sees the cache only through
		// alternates and does not share its refs.
		out, err := g.runGitTimeout(ctx, ancestryLocalTimeout, fetchDir, nil, nil, "rev-parse", "--verify", "-q", localRef+"^{commit}")
		if err != nil {
			return false
		}
		return g.objectPresent(ctx, mirror, strings.TrimSpace(string(out)))
	}
	if present() {
		return true
	}
	g.fetchMu.Lock()
	defer g.fetchMu.Unlock()
	for _, extra := range variants {
		args := []string{"fetch", "-q", "--no-tags"}
		args = append(args, extra...)
		args = append(args, upstream, "+"+ref+":"+localRef)
		if _, err := g.runGitTimeout(ctx, ancestryFetchTimeout, fetchDir, env, nil, args...); err == nil && present() {
			return true
		}
	}
	return present()
}

// appendAlternate adds objectsDir to mirror's alternates so index-pack and
// the walker can see objects fetched into an isolated snapshot repository.
func appendAlternate(mirror, objectsDir string) error {
	infoDir := filepath.Join(mirror, "objects", "info")
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return err
	}
	altFile := filepath.Join(infoDir, "alternates")
	existing, _ := os.ReadFile(altFile)
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == objectsDir {
			return nil
		}
	}
	var b strings.Builder
	b.Write(existing)
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		b.WriteByte('\n')
	}
	b.WriteString(objectsDir + "\n")
	return os.WriteFile(altFile, []byte(b.String()), 0o600)
}

// fetchRefSnapshot fetches one head's depth-1 snapshot into a fresh bare
// repository (with no local refs or objects) and adds its object store as an
// alternate of mirror. The fresh repo is essential: fetching into the shared
// cache can skip trees/blobs when the tip commit is already present from an
// earlier commit-only (tree:0) fetch, because the server assumes a "have"
// commit implies its full tree. It also avoids stale refs/cred/baseN names.
func (g *GitRelay) fetchRefSnapshot(ctx context.Context, mirror string, env []string, upstream, ref string, idx int) bool {
	snap := filepath.Join(mirror, "snap", strconv.Itoa(idx))
	if err := os.MkdirAll(snap, 0o700); err != nil {
		return false
	}
	if _, err := g.runGitTimeout(ctx, ancestryLocalTimeout, snap, nil, nil, "init", "--bare", "-q"); err != nil {
		return false
	}
	if _, err := g.runGitTimeout(ctx, ancestryFetchTimeout, snap, env, nil,
		"fetch", "-q", "--no-tags", "--depth=1", upstream, "+"+ref+":refs/cred/snap"); err != nil {
		return false
	}
	return appendAlternate(mirror, filepath.Join(snap, "objects")) == nil
}

// resolvePackBySingleHeads retries indexPack after fetching one head's
// depth-1 snapshot at a time (updated refs first, then the rest in
// ls-remote order). Each snapshot is fetched into a fresh repository so
// trees/blobs omitted by earlier commit-only fetches are actually
// transferred; its objects are exposed to mirror via alternates. It exists
// only for upstreams that refuse OID wants; the normal path never reaches
// it. Returns true if the pack indexed.
func (g *GitRelay) resolvePackBySingleHeads(ctx context.Context, mirror, fetchDir string, env []string, upstream string, cmds []pushCommand, indexPack func() error) bool {
	_ = fetchDir // snapshots intentionally bypass the shared cache
	heads, err := g.remoteHeads(ctx, mirror, env, upstream)
	if err != nil {
		return false
	}
	ordered := make([]string, 0, len(heads))
	seen := map[string]bool{}
	for _, c := range cmds {
		if !seen[c.Ref] {
			seen[c.Ref] = true
			ordered = append(ordered, c.Ref)
		}
	}
	for _, h := range heads {
		if !seen[h] {
			seen[h] = true
			ordered = append(ordered, h)
		}
	}
	for i, ref := range ordered {
		if !g.fetchRefSnapshot(ctx, mirror, env, upstream, ref, i) {
			continue
		}
		if err := indexPack(); err == nil {
			return true
		}
	}
	return indexPack() == nil
}

// scanPackRefDeltaBases extracts the base OID of every REF_DELTA object in
// a packfile. git index-pack reports only "pack has N unresolved delta(s)"
// without naming the bases, and those bases are exactly the objects a thin
// pack needs from upstream — usually a handful, fetched here by OID
// instead of by snapshotting whole heads. The pack is SHA-1 (the broker's
// mirrors are SHA-1); a malformed pack yields an error and no bases.
func scanPackRefDeltaBases(pack []byte) ([]string, error) {
	if len(pack) < 12 || string(pack[:4]) != "PACK" {
		return nil, fmt.Errorf("cred-broker: not a packfile")
	}
	num := int(binary.BigEndian.Uint32(pack[8:12]))
	r := bufio.NewReader(bytes.NewReader(pack[12:]))
	var bases []string
	seen := map[string]bool{}
	for i := 0; i < num; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return bases, fmt.Errorf("cred-broker: truncated pack object header: %w", err)
		}
		typ := (b >> 4) & 7
		for b&0x80 != 0 {
			if b, err = r.ReadByte(); err != nil {
				return bases, fmt.Errorf("cred-broker: truncated pack object header: %w", err)
			}
		}
		switch typ {
		case 6: // OFS_DELTA: variable-length negative offset follows.
			c, err := r.ReadByte()
			if err != nil {
				return bases, err
			}
			for c&0x80 != 0 {
				if c, err = r.ReadByte(); err != nil {
					return bases, err
				}
			}
		case 7: // REF_DELTA: 20-byte base OID follows.
			var raw [20]byte
			if _, err := io.ReadFull(r, raw[:]); err != nil {
				return bases, err
			}
			oid := hex.EncodeToString(raw[:])
			if !seen[oid] {
				seen[oid] = true
				bases = append(bases, oid)
			}
		}
		zr, err := zlib.NewReader(r)
		if err != nil {
			return bases, fmt.Errorf("cred-broker: pack object %d: %w", i, err)
		}
		_, err = io.Copy(io.Discard, zr)
		_ = zr.Close()
		if err != nil {
			return bases, fmt.Errorf("cred-broker: pack object %d inflate: %w", i, err)
		}
	}
	return bases, nil
}

type walkOutcome int

const (
	walkInconclusive walkOutcome = iota
	walkProven
	walkDisproven
)

// commitBatch is a `git cat-file --batch` child used by the ancestor
// walker: one process serves every parent lookup in a traversal, and a
// missing object is a normal answer ("<oid> missing"), not an error —
// the walker needs missing parents to be distinguishable from roots.
type commitBatch struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func (g *GitRelay) openCommitBatch(ctx context.Context, dir string) (*commitBatch, error) {
	cmd := exec.CommandContext(ctx, g.gitBin, "cat-file", "--batch")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &commitBatch{cmd: cmd, in: in, out: bufio.NewReader(out)}, nil
}

func (b *commitBatch) parents(oid string) ([]string, bool, error) {
	if _, err := io.WriteString(b.in, oid+"\n"); err != nil {
		return nil, false, err
	}
	line, err := b.out.ReadString('\n')
	if err != nil {
		return nil, false, err
	}
	f := strings.Fields(strings.TrimSpace(line))
	if len(f) >= 2 && f[1] == "missing" {
		return nil, false, nil
	}
	if len(f) != 3 {
		return nil, false, fmt.Errorf("cred-broker: unexpected cat-file --batch reply %q", line)
	}
	size, err := strconv.Atoi(f[2])
	if err != nil {
		return nil, false, err
	}
	buf := make([]byte, size+1) // object bytes + the separator newline
	if _, err := io.ReadFull(b.out, buf); err != nil {
		return nil, false, err
	}
	if f[1] != "commit" {
		// A non-commit object (tree/blob) has no parents to walk through;
		// treat it as a root of the commit graph.
		return nil, true, nil
	}
	var parents []string
	for _, hl := range strings.Split(string(buf[:size]), "\n") {
		if hl == "" {
			break
		}
		if rest, ok := strings.CutPrefix(hl, "parent "); ok {
			parents = append(parents, strings.TrimSpace(rest))
		}
	}
	return parents, true, nil
}

func (b *commitBatch) close() {
	_ = b.in.Close()
	_ = b.cmd.Wait()
}

// walkIsAncestor decides whether tip is an ancestor of newOID by walking
// parent edges by OID. Reaching tip's OID proves it — even if tip's own
// object (or a sibling parent's) is absent from the mirror, the case that
// made merge-base --is-ancestor misjudge merge pushes whose tip is a
// merge's second parent (5277). Exhausting the walk at roots with no
// missing object disproves it; any missing object leaves it inconclusive
// and reports the missing OIDs for on-demand fetching.
func (g *GitRelay) walkIsAncestor(ctx context.Context, dir, tip, newOID string) (walkOutcome, []string) {
	batch, err := g.openCommitBatch(ctx, dir)
	if err != nil {
		return walkInconclusive, nil
	}
	defer batch.close()

	visited := map[string]bool{}
	missingSeen := map[string]bool{}
	var missing []string
	queue := []string{newOID}
	for head := 0; head < len(queue); head++ {
		oid := queue[head]
		k := strings.ToLower(oid)
		if visited[k] {
			continue
		}
		visited[k] = true
		if len(visited) > maxAncestryWalkCommits {
			return walkInconclusive, missing
		}
		if strings.EqualFold(oid, tip) {
			return walkProven, nil
		}
		parents, present, err := batch.parents(oid)
		if err != nil {
			return walkInconclusive, missing
		}
		if !present {
			if !missingSeen[k] {
				missingSeen[k] = true
				missing = append(missing, oid)
			}
			continue
		}
		queue = append(queue, parents...)
	}
	if len(missing) > 0 {
		return walkInconclusive, missing
	}
	return walkDisproven, nil
}

func (g *GitRelay) runGit(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	return g.runGitTimeout(ctx, 0, dir, env, stdin, args...)
}

// runGitTimeout is runGit with a per-operation deadline derived from ctx
// (0 = no extra deadline beyond ctx). Ancestry stages pass the budgets
// above so one slow fetch cannot consume the whole push: it fails, and
// the caller either retries a cheaper variant or fails closed.
func (g *GitRelay) runGitTimeout(ctx context.Context, timeout time.Duration, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, g.gitBin, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	} else {
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	}
	if stdin != nil {
		cmd.Stdin = stdin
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

// auditAllow writes the allow row before the upstream call: a use we cannot
// account for must not happen (fail-closed, design doc §2.4).
func (g *GitRelay) auditAllow(cap *Capability, rt *gitRoute, scope string) *Denial {
	ev := eventFor(cap)
	ev.Event = "use.git"
	ev.Entry = rt.entryName
	ev.Op = rt.op
	ev.Scope = scope
	// Attribute the allow row to the basis actually used for this push: the
	// merge binding only when pushing its exact bound ref, otherwise the
	// ordinary ref_allow/policy path.
	if rt.op == OpPush && scope != "" {
		if ev.GrantType == "merge" && scope != ev.TargetRef {
			ev.GrantType = "standard"
		}
		ev.TargetRef = scope
	} else {
		ev.GrantType = "standard"
		ev.TargetRef = ""
	}
	ev.Repo = rt.repo
	if rt.op == OpPush {
		ev.Ref = scope
	}
	ev.Decision = "allow"
	ev.Result = "ok"
	ev.Detail = "repo=" + rt.repo + " endpoint=" + rt.tail
	if err := g.audit.Write(ev); err != nil {
		return &Denial{Code: CodeAuditDown, Entry: rt.entryName, Op: rt.op,
			Hint: "audit log unavailable; refusing the request"}
	}
	return nil
}

func (g *GitRelay) deny(w http.ResponseWriter, cap *Capability, d *Denial, r *http.Request) {
	ev := eventFor(cap)
	ev.Event = "deny"
	ev.Entry = d.Entry
	ev.Op = d.Op
	ev.Scope = d.Scope
	if d.Op == OpPush && d.Scope != "" {
		if ev.GrantType == "merge" && d.Scope != ev.TargetRef {
			ev.GrantType = "standard"
		}
		ev.TargetRef = d.Scope
	} else {
		ev.GrantType = "standard"
		ev.TargetRef = ""
	}
	ev.Decision = "deny"
	ev.Result = "denied"
	ev.Code = string(d.Code)
	if d.Op == OpPush {
		ev.Ref = d.Scope
	}
	ev.Detail = "method=" + r.Method + " path=" + r.URL.Path
	// An audit failure must not turn a denial into an allow.
	_ = g.audit.Write(ev)
	writeDenial(w, statusFor(d.Code), d)
}

func eventFor(cap *Capability) Event {
	ev := Event{Actor: "lane"}
	if cap == nil {
		return ev
	}
	ev.TokenID = cap.ID
	ev.Trace = cap.Trace
	ev.Session = cap.Session
	ev.Lane = cap.Lane
	ev.Backend = cap.Backend
	ev.Lease = cap.Lease
	ev.Repo = cap.Repo
	ev.GrantType, ev.TargetRef = cap.auditGrants()
	return ev
}

func statusFor(code DenialCode) int {
	switch code {
	case CodeTokenMissing, CodeTokenExpired, CodeTokenRevoked:
		return http.StatusUnauthorized
	case CodeBadRequest, CodeBundleInvalid, CodeBundleIncomplete:
		return http.StatusBadRequest
	case CodeRenewTooSoon, CodeRenewCapReached, CodeDuplicateWatcher, CodeWatcherSuperseded:
		return http.StatusTooManyRequests
	case CodeBundleTooLarge:
		return http.StatusRequestEntityTooLarge
	case CodeStaleBase:
		return http.StatusConflict
	case CodeAuditDown, CodeUpstreamError:
		return http.StatusBadGateway
	default:
		return http.StatusForbidden
	}
}

// tokenFromRequest accepts both shapes a git client can produce:
//
//	Authorization: Bearer cbt_...
//	Authorization: Basic base64("x-access-token:cbt_...")
//
// The Basic form is what the credential helper produces, so the helper never
// has to know the relay's header format.
func tokenFromRequest(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if auth == "" {
		return ""
	}
	if len(auth) > 6 && strings.EqualFold(auth[:6], "bearer") {
		return strings.TrimSpace(auth[6:])
	}
	if len(auth) > 5 && strings.EqualFold(auth[:5], "basic") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(auth[5:]))
		if err != nil {
			return ""
		}
		if i := strings.IndexByte(string(raw), ':'); i >= 0 {
			pw := strings.TrimSpace(string(raw)[i+1:])
			if strings.HasPrefix(pw, "cbt_") {
				return pw
			}
		}
	}
	return ""
}

// pushCommand is one line of the receive-pack command list.
type pushCommand struct {
	Old string
	New string
	Ref string
}

func isZeroOID(s string) bool {
	if s == "" {
		return true
	}
	for _, c := range s {
		if c != '0' {
			return false
		}
	}
	return true
}

func isHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func uniqueRefs(cmds []pushCommand) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range cmds {
		if isZeroOID(c.New) || seen[c.Ref] {
			continue
		}
		seen[c.Ref] = true
		out = append(out, c.Ref)
	}
	return out
}

// parsePushCommands reads the pkt-line command section of a receive-pack
// request and returns the commands plus the offset where the pack starts.
//
// When the client negotiated the push-options capability and actually sent
// options (`git push -o k=v`), those options occupy their own pkt-line
// section between the command-list flush and the pack. That section must be
// skipped to find the pack: treating the option lines as pack bytes makes
// index-pack fail and every such fast-forward update is refused as
// non-fast-forward. A push without options sends the pack (or nothing, for
// a pure deletion) immediately after the command flush even when the
// capability was negotiated, so the section is only consumed when the bytes
// after the flush are not the PACK signature.
func parsePushCommands(body []byte) ([]pushCommand, int, *Denial) {
	var out []pushCommand
	hasPushOptions := false
	i := 0
	for {
		if i+4 > len(body) {
			return nil, 0, &Denial{Code: CodeBadRequest, Hint: "truncated pkt-line header"}
		}
		var n int
		if _, err := fmt.Sscanf(string(body[i:i+4]), "%04x", &n); err != nil {
			return nil, 0, &Denial{Code: CodeBadRequest, Hint: "malformed pkt-line length"}
		}
		if n == 0 {
			i += 4
			break // flush: end of the command list
		}
		if n < 4 || n > maxPktLine || i+n > len(body) {
			return nil, 0, &Denial{Code: CodeBadRequest, Hint: "pkt-line length out of range"}
		}
		payload := body[i+4 : i+n]
		i += n
		if len(out) == 0 {
			// A push from a shallow clone may announce its shallow boundary
			// before the command list. These lines are not commands and are
			// forwarded to upstream untouched; accept only a well-formed oid.
			line := bytes.TrimRight(payload, "\r\n")
			boundary := false
			for _, prefix := range []string{"shallow ", "unshallow "} {
				if rest, ok := bytes.CutPrefix(line, []byte(prefix)); ok {
					if !isHexOID(string(rest)) {
						return nil, 0, &Denial{Code: CodeBadRequest, Hint: "malformed shallow boundary"}
					}
					boundary = true
					break
				}
			}
			if boundary {
				continue
			}
		}
		if j := bytes.IndexByte(payload, 0); j >= 0 {
			if len(out) == 0 {
				for _, c := range strings.Fields(string(payload[j+1:])) {
					if c == "push-options" {
						hasPushOptions = true
					}
				}
			}
			payload = payload[:j] // first command carries capabilities after NUL
		}
		payload = bytes.TrimRight(payload, "\n")
		fields := bytes.SplitN(payload, []byte(" "), 3)
		if len(fields) != 3 {
			return nil, 0, &Denial{Code: CodeBadRequest, Hint: "malformed receive-pack command"}
		}
		cmd := pushCommand{Old: string(fields[0]), New: string(fields[1]), Ref: string(fields[2])}
		if !isHexOID(cmd.Old) || !isHexOID(cmd.New) || !strings.HasPrefix(cmd.Ref, "refs/") {
			return nil, 0, &Denial{Code: CodeBadRequest, Hint: "malformed receive-pack command"}
		}
		out = append(out, cmd)
	}
	if len(out) == 0 {
		return nil, 0, &Denial{Code: CodeBadRequest, Hint: "empty receive-pack command list"}
	}
	if hasPushOptions && i+4 <= len(body) && !bytes.Equal(body[i:i+4], []byte("PACK")) {
		// Push-options section: pkt-lines terminated by a flush, then the
		// pack (absent for a pure deletion). Anything malformed here fails
		// closed exactly like a malformed command list.
		for {
			if i+4 > len(body) {
				return nil, 0, &Denial{Code: CodeBadRequest, Hint: "truncated push-options section"}
			}
			var n int
			if _, err := fmt.Sscanf(string(body[i:i+4]), "%04x", &n); err != nil {
				return nil, 0, &Denial{Code: CodeBadRequest, Hint: "malformed push-options length"}
			}
			if n == 0 {
				i += 4
				break
			}
			if n < 4 || n > maxPktLine || i+n > len(body) {
				return nil, 0, &Denial{Code: CodeBadRequest, Hint: "push-options length out of range"}
			}
			i += n
		}
	}
	return out, i, nil
}

// dropPktCapabilities removes named capabilities from the first ref line of a
// pkt-line advertisement and recomputes that line's length.
func dropPktCapabilities(raw []byte, drop ...string) ([]byte, error) {
	dropSet := map[string]bool{}
	for _, d := range drop {
		dropSet[d] = true
	}
	var out bytes.Buffer
	i := 0
	rewritten := false
	for i+4 <= len(raw) {
		var n int
		if _, err := fmt.Sscanf(string(raw[i:i+4]), "%04x", &n); err != nil {
			return nil, fmt.Errorf("cred-broker: malformed advertisement")
		}
		if n == 0 {
			out.Write(raw[i : i+4])
			i += 4
			continue
		}
		if n < 4 || i+n > len(raw) {
			return nil, fmt.Errorf("cred-broker: malformed advertisement")
		}
		payload := raw[i+4 : i+n]
		i += n
		start := i - n
		if rewritten {
			out.Write(raw[start:i])
			continue
		}
		j := bytes.IndexByte(payload, 0)
		if j < 0 {
			out.Write(raw[start:i])
			continue
		}
		lineEnd := ""
		body := payload[j+1:]
		if bytes.HasSuffix(body, []byte("\n")) {
			lineEnd = "\n"
			body = body[:len(body)-1]
		}
		var kept []string
		for _, c := range strings.Fields(string(body)) {
			if !dropSet[c] {
				kept = append(kept, c)
			}
		}
		np := make([]byte, 0, len(payload))
		np = append(np, payload[:j+1]...)
		np = append(np, []byte(strings.Join(kept, " "))...)
		np = append(np, []byte(lineEnd)...)
		fmt.Fprintf(&out, "%04x", len(np)+4)
		out.Write(np)
		rewritten = true
	}
	if i < len(raw) {
		out.Write(raw[i:])
	}
	return out.Bytes(), nil
}

// gunzipBody decodes one gzip layer, bounded by the POC buffer limit.
func gunzipBody(raw []byte, what string) ([]byte, *Denial) {
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Hint: "gzip " + what + " body unreadable"}
	}
	defer zr.Close()
	plain, err := io.ReadAll(io.LimitReader(zr, maxPushBody+1))
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Hint: "gzip " + what + " body unreadable"}
	}
	if len(plain) > maxPushBody {
		return nil, &Denial{Code: CodeBadRequest, Hint: "gzip " + what + " body exceeds the POC buffer limit"}
	}
	return plain, nil
}

// decodeRequestBody transparently gunzips a compressed request body.
// `what` only flavours the denial hints ("push" / "upload-pack"). A body we
// cannot decode is refused, never forwarded blind.
//
// Content-Encoding may arrive as a comma-separated list (applied in listed
// order, so decoded in reverse); git/curl send a single "gzip". If no
// encoding is declared but the body starts with the gzip magic, decode it
// anyway: both upload-pack and receive-pack bodies start with an ASCII
// pkt-line length, so 0x1f 0x8b can never be a legitimate plain body, and an
// ingress that strips the header (observed in front of the production
// broker, where a gzipped ls-refs body draws HTTP 400 "expected flush after
// ref listing" upstream) must not turn into a blind forward of compressed
// bytes. A corrupt gzip stream behind the magic is a clear local 400.
func decodeRequestBody(raw []byte, encoding, what string) ([]byte, *Denial) {
	var tokens []string
	for _, tok := range strings.Split(encoding, ",") {
		if tok = strings.ToLower(strings.TrimSpace(tok)); tok != "" {
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) == 0 {
		if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
			return gunzipBody(raw, what)
		}
		return raw, nil
	}
	body := raw
	for i := len(tokens) - 1; i >= 0; i-- {
		switch tokens[i] {
		case "identity":
		case "gzip", "x-gzip":
			plain, d := gunzipBody(body, what)
			if d != nil {
				return nil, d
			}
			body = plain
		default:
			return nil, &Denial{Code: CodeBadRequest, Hint: "unsupported Content-Encoding"}
		}
	}
	return body, nil
}

// readPushBody buffers the receive-pack request, transparently gunzipping a
// compressed body so the pkt-line command section can be inspected. A body we
// cannot inspect is refused, never forwarded blind.
func readPushBody(r *http.Request) ([]byte, *Denial) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPushBody+1))
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Hint: "cannot read request body"}
	}
	if len(raw) > maxPushBody {
		return nil, &Denial{Code: CodeBadRequest, Hint: "push body exceeds the POC buffer limit"}
	}
	return decodeRequestBody(raw, r.Header.Get("Content-Encoding"), "push")
}

// pushScope renders the refs of a push for the audit row.
func pushScope(cmds []pushCommand) string {
	refs := make([]string, 0, len(cmds))
	for _, c := range cmds {
		refs = append(refs, c.Ref)
	}
	return strings.Join(refs, ",")
}

// keyedMutex serializes work per key (capability id) without a global lock.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}

func (k *keyedMutex) lock(key string) func() {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*sync.Mutex{}
	}
	m, ok := k.m[key]
	if !ok {
		m = &sync.Mutex{}
		k.m[key] = m
	}
	k.mu.Unlock()
	m.Lock()
	return m.Unlock
}
