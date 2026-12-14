package credbroker

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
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
	secrets secretResolverSlot
}

// SetSecretResolver attaches the encrypted keyring. It is safe to call before
// the relay starts serving; the relay never caches a resolved token itself.
func (g *GitRelay) SetSecretResolver(r SecretResolver) { g.secrets.Set(r) }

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
		store:   store,
		audit:   audit,
		entries: entries,
		client:  &http.Client{Transport: tr},
		gitBin:  bin,
	}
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

func (g *GitRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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

	switch {
	case rt.op == OpPush && rt.tail == "info/refs":
		if d := g.auditAllow(cap, rt, ""); d != nil {
			g.deny(w, cap, d, r)
			return
		}
		g.forwardAdvertise(w, r, rt, cap)
	case rt.op == OpPush:
		g.handleReceivePack(w, r, rt, cap)
	default:
		// upload-pack POST bodies carry the want/have negotiation and must be
		// forwarded verbatim.
		body, err := io.ReadAll(io.LimitReader(r.Body, maxPushBody+1))
		if err != nil || len(body) > maxPushBody {
			g.deny(w, cap, &Denial{Code: CodeBadRequest, Entry: rt.entryName, Op: rt.op,
				Hint: "request body unreadable or too large"}, r)
			return
		}
		if d := g.auditAllow(cap, rt, ""); d != nil {
			g.deny(w, cap, d, r)
			return
		}
		g.forward(w, r, rt, cap, body)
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
	g.forward(w, r, rt, cap, body)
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
// The lane's Authorization (its capability token) is never forwarded.
func (g *GitRelay) forward(w http.ResponseWriter, r *http.Request, rt *gitRoute, cap *Capability, body []byte) {
	req, secret, err := g.upstreamRequest(r, rt, body)
	if err != nil {
		ev := eventFor(cap)
		ev.Event = "use.git"
		ev.Entry = rt.entryName
		ev.Op = rt.op
		ev.Decision = "allow"
		ev.Result = "error"
		ev.Code = "upstream-error"
		ev.Detail = "upstream credential unavailable"
		_ = g.audit.Write(ev)
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName,
			Op: rt.op, Hint: "upstream credential unavailable"})
		return
	}
	_ = secret

	resp, err := g.client.Do(req)
	if err != nil {
		ev := eventFor(cap)
		ev.Event = "use.git"
		ev.Entry = rt.entryName
		ev.Op = rt.op
		ev.Decision = "allow"
		ev.Result = "error"
		ev.Code = "upstream-error"
		ev.Detail = "upstream request failed"
		_ = g.audit.Write(ev)
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName,
			Op: rt.op, Hint: "upstream request failed"})
		return
	}
	defer resp.Body.Close()
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// forwardAdvertise buffers the receive-pack advertisement, drops the thin-pack
// capability and forwards it. Without thin-pack the client sends a
// self-contained pack, which is what lets the broker index the received pack
// to check fast-forwardness (see checkAncestry).
func (g *GitRelay) forwardAdvertise(w http.ResponseWriter, r *http.Request, rt *gitRoute, cap *Capability) {
	req, _, err := g.upstreamRequest(r, rt, nil)
	if err != nil {
		ev := eventFor(cap)
		ev.Event, ev.Entry, ev.Op = "use.git", rt.entryName, rt.op
		ev.Decision, ev.Result, ev.Code = "allow", "error", "upstream-error"
		ev.Detail = "upstream credential unavailable"
		_ = g.audit.Write(ev)
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.op, Hint: "upstream credential unavailable"})
		return
	}
	resp, err := g.client.Do(req)
	if err != nil {
		ev := eventFor(cap)
		ev.Event, ev.Entry, ev.Op = "use.git", rt.entryName, rt.op
		ev.Decision, ev.Result, ev.Code = "allow", "error", "upstream-error"
		ev.Detail = "upstream request failed"
		_ = g.audit.Write(ev)
		writeDenial(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: rt.op, Hint: "upstream request failed"})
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
func (g *GitRelay) upstreamRequest(r *http.Request, rt *gitRoute, body []byte) (*http.Request, string, error) {
	secret, err := rt.entry.credential(r.Context(), g.secrets.Get())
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
func (g *GitRelay) checkPushCommand(cap *Capability, rt *gitRoute, cmd pushCommand) *Denial {
	if d := cap.Authorize(g.store.now(), rt.entryName, rt.repo, OpPush, cmd.Ref); d != nil {
		return d
	}
	if isZeroOID(cmd.New) {
		// Deletion is always refused in the POC. Grant.Delete exists for
		// forward compatibility but removing a remote ref is never part of a
		// lane's job and has no fast-forward analogue.
		return &Denial{Code: CodeDeleteDenied, Entry: rt.entryName, Op: OpPush, Scope: cmd.Ref,
			Hint: "ref deletion is not allowed"}
	}
	return nil
}

// checkAncestry refuses non-fast-forward updates. It fetches the current tip
// of each updated ref into a throwaway mirror (depth 1), indexes the received
// pack there and asks git itself whether tip is an ancestor of the new oid.
// This is what catches `git push --force`: the client sends old == current tip
// in that case, so comparing old with the tip is not enough.
//
// Fail-closed: if the pack cannot be indexed or the walk cannot be completed,
// the update is refused as non-fast-forward.
func (g *GitRelay) checkAncestry(ctx context.Context, rt *gitRoute, cmds []pushCommand, pack []byte) *Denial {
	if g.gitBin == "" {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush,
			Hint: "git binary unavailable; cannot verify fast-forward"}
	}
	tmp, err := os.MkdirTemp("", "cred-broker-push-*")
	if err != nil {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush, Hint: "cannot create mirror"}
	}
	defer os.RemoveAll(tmp)

	if _, err := g.runGit(ctx, tmp, nil, nil, "init", "--bare", "-q"); err != nil {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush, Hint: "cannot init mirror"}
	}
	secret, err := rt.entry.credential(ctx, g.secrets.Get())
	if err != nil {
		return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush, Hint: "upstream credential unavailable"}
	}
	user := rt.entry.Username
	if user == "" {
		user = "x-access-token"
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	)
	upstream := strings.TrimSuffix(rt.entry.Upstream, "/") + "/" + rt.repoEsc

	tips := map[string]string{}
	for _, ref := range uniqueRefs(cmds) {
		// ls-remote tells "ref does not exist yet" apart from "fetch failed";
		// the former legitimately allows creating the ref.
		out, err := g.runGit(ctx, tmp, env, nil, "ls-remote", "--heads", upstream, ref)
		if err != nil {
			return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush,
				Hint: "cannot read upstream refs"}
		}
		if strings.TrimSpace(string(out)) == "" {
			continue
		}
		local := "refs/cred/" + strings.TrimPrefix(ref, "refs/heads/")
		if _, err := g.runGit(ctx, tmp, env, nil, "fetch", "-q", "--no-tags", "--depth=1",
			upstream, "+"+ref+":"+local); err != nil {
			return &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpPush,
				Hint: "cannot fetch the upstream tip"}
		}
		if sha, err := g.runGit(ctx, tmp, nil, nil, "rev-parse", "--verify", local); err == nil {
			tips[ref] = strings.TrimSpace(string(sha))
		}
	}

	if len(pack) > 0 {
		if _, err := g.runGit(ctx, tmp, nil, bytes.NewReader(pack), "index-pack", "--stdin"); err != nil {
			return &Denial{Code: CodeNonFastForward, Entry: rt.entryName, Op: OpPush,
				Hint: "received pack cannot be verified; refusing the update"}
		}
	}

	for _, cmd := range cmds {
		tip := tips[cmd.Ref]
		if tip == "" || strings.EqualFold(tip, cmd.New) {
			continue // creating a ref, or no-op update
		}
		if _, err := g.runGit(ctx, tmp, nil, nil, "merge-base", "--is-ancestor", tip, cmd.New); err != nil {
			return &Denial{Code: CodeNonFastForward, Entry: rt.entryName, Op: OpPush, Scope: cmd.Ref,
				Hint: "update is not a fast-forward of the current upstream tip"}
		}
	}
	return nil
}

func (g *GitRelay) runGit(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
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
	ev.Decision = "deny"
	ev.Result = "denied"
	ev.Code = string(d.Code)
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
	return ev
}

func statusFor(code DenialCode) int {
	switch code {
	case CodeTokenMissing, CodeTokenExpired, CodeTokenRevoked:
		return http.StatusUnauthorized
	case CodeBadRequest, CodeBundleInvalid, CodeBundleIncomplete:
		return http.StatusBadRequest
	case CodeRenewTooSoon, CodeRenewCapReached:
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
func parsePushCommands(body []byte) ([]pushCommand, int, *Denial) {
	var out []pushCommand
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
		if j := bytes.IndexByte(payload, 0); j >= 0 {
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
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
		return raw, nil
	case "gzip":
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, &Denial{Code: CodeBadRequest, Hint: "gzip push body unreadable"}
		}
		defer zr.Close()
		plain, err := io.ReadAll(io.LimitReader(zr, maxPushBody+1))
		if err != nil || len(plain) > maxPushBody {
			return nil, &Denial{Code: CodeBadRequest, Hint: "gzip push body exceeds the POC buffer limit"}
		}
		return plain, nil
	default:
		return nil, &Denial{Code: CodeBadRequest, Hint: "unsupported Content-Encoding"}
	}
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
