package main

// Multi-repo dispatch repository binding happens before the remote adapter is
// started, but codeg only sends the real workspace in session/new (or
// session/load). The process -cwd may be just the /tmp placeholder. Waiting for
// the capability to arrive is therefore too early: session cwd is still empty
// and selection refuses to guess.
//
// The gate below bridges exactly that window. When the process cwd cannot
// resolve a repository in a multi-repo deployment, acp-remote:
//   - locally answers codeg's initialize (using the cached adapter profile) so
//     codeg proceeds to send session/new;
//   - records params.cwd from session/new/session/load without answering it;
//   - lets runTargets issue the capability for that real workspace, start the
//     adapter, and replay the buffered initialize + session/new to it;
//   - drops the adapter's duplicate initialize response (the client already got
//     the local one), while forwarding the real session/new response unchanged.
//
// It does not guess a repository, does not fall back to the declaration, and
// does not use the deferred session/load path (that remains for missing leases).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"
)

const repoBindingCwdWaitDefault = 30 * time.Second

type dispatchCwdGate struct {
	r *acpRunner

	mu      sync.Mutex
	initIDs map[string]struct{}

	cwdOnce  sync.Once
	cwdReady chan struct{}
}

func newDispatchCwdGate(r *acpRunner) *dispatchCwdGate {
	return &dispatchCwdGate{
		r:        r,
		initIDs:  map[string]struct{}{},
		cwdReady: make(chan struct{}),
	}
}

// repoBindingNeedsSessionCwd reports whether issuing a capability right now
// would be refused only because the real workspace is not known yet.
func (r *acpRunner) repoBindingNeedsSessionCwd(ctx context.Context) bool {
	if r == nil || r.credDispatch == nil || r.cfg == nil {
		return false
	}
	d := r.credDispatch
	if d.err != nil || d.cfg.RepoPinned {
		return false
	}
	multiRepo := len(d.cfg.LeaseTokenFiles) > 0 || len(d.cfg.FolderRepos) > 0
	if !multiRepo || r.currentSessionCwd() != "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_, _, err := selectDispatchRepo(ctx, "", r.cfg.localCwd, d.cfg.Spec.Repo, false, d.cfg.FolderRepos, true)
	return err != nil
}

func (r *acpRunner) enableDispatchCwdGateIfNeeded(ctx context.Context) {
	if r == nil || r.preBind != nil || r.deferHandshakeOn() {
		return
	}
	if !r.repoBindingNeedsSessionCwd(ctx) {
		return
	}
	r.preBind = newDispatchCwdGate(r)
	r.logf("DISPATCH-CWD-GATE-ON trace=%s process_cwd=%s：进程 cwd 无法解析多仓任务，先本地应答 initialize 等 session/new 的真实 cwd",
		r.cfg.trace, r.cfg.localCwd)
}

func (g *dispatchCwdGate) noteCwd(cwd string) {
	if g == nil || strings.TrimSpace(cwd) == "" {
		return
	}
	g.cwdOnce.Do(func() { close(g.cwdReady) })
}

// observeClientLine runs on the raw stdin line. It only answers initialize:
// session/new is left untouched so the real adapter produces the sessionId.
func (g *dispatchCwdGate) observeClientLine(line []byte) {
	if g == nil {
		return
	}
	method, id := parseDeferTarget(line)
	if method != "initialize" || len(id) == 0 {
		return
	}
	key := string(bytes.TrimSpace(id))
	g.mu.Lock()
	if _, done := g.initIDs[key]; done {
		g.mu.Unlock()
		return
	}
	g.initIDs[key] = struct{}{}
	g.mu.Unlock()

	prof, cached := g.r.initializeProfile()
	g.r.writeUpstream(jsonRPCResult(id, prof))
	if g.r.cold != nil {
		g.r.cold.markLocalInitAnswered(key)
	}
	g.r.logf("DISPATCH-CWD-INIT-LOCAL trace=%s id=%s cached=%v（等待 session/new 的真实 cwd，session/new 仍交给 adapter 应答）",
		g.r.cfg.trace, key, cached)
}

// keepAdapterLine decides whether a downstream adapter frame is forwarded to
// codeg. Responses to initialize ids we already answered locally are dropped;
// every other frame (including session/new) is untouched.
func (g *dispatchCwdGate) keepAdapterLine(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	if g == nil || len(trimmed) == 0 || trimmed[0] != '{' {
		return true
	}
	var msg struct {
		Method string          `json:"method"`
		ID     json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return true
	}
	if msg.Method != "" || len(msg.ID) == 0 {
		return true
	}
	key := string(bytes.TrimSpace(msg.ID))
	g.mu.Lock()
	_, dup := g.initIDs[key]
	g.mu.Unlock()
	if !dup {
		return true
	}
	g.r.logf("DISPATCH-CWD-INIT-DROP trace=%s id=%s（adapter 对已本地应答 initialize 的重复响应已丢弃）",
		g.r.cfg.trace, key)
	return false
}

func (r *acpRunner) awaitDispatchCwd() {
	if r == nil || r.preBind == nil || r.currentSessionCwd() != "" {
		return
	}
	budget := repoBindingCwdWaitDefault
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	r.logf("DISPATCH-CWD-WAIT trace=%s budget=%s process_cwd=%s（等待 codeg session/new/load 的真实 cwd）",
		r.cfg.trace, budget, r.cfg.localCwd)
	t := time.NewTimer(budget)
	defer t.Stop()
	select {
	case <-r.preBind.cwdReady:
		r.logf("DISPATCH-CWD-READY trace=%s session_cwd=%s", r.cfg.trace, r.currentSessionCwd())
	case <-t.C:
		r.logf("DISPATCH-CWD-TIMEOUT trace=%s budget=%s process_cwd=%s", r.cfg.trace, budget, r.cfg.localCwd)
	case <-ctx.Done():
		r.logf("DISPATCH-CWD-CANCELLED trace=%s err=%v", r.cfg.trace, ctx.Err())
	}
}

// dispatchCwdWriter is the adapter->codeg line filter for keepAdapterLine.
type dispatchCwdWriter struct {
	w    io.Writer
	gate *dispatchCwdGate
	buf  bytes.Buffer
}

func newDispatchCwdWriter(w io.Writer, gate *dispatchCwdGate) *dispatchCwdWriter {
	return &dispatchCwdWriter{w: w, gate: gate}
}

func (d *dispatchCwdWriter) Write(p []byte) (int, error) {
	d.buf.Write(p)
	for {
		line, err := d.buf.ReadBytes('\n')
		if err != nil {
			d.buf.Write(line) // half line: wait for the rest
			return len(p), nil
		}
		if d.gate.keepAdapterLine(line) {
			if _, werr := d.w.Write(line); werr != nil {
				return len(p), werr
			}
		}
	}
}

func (d *dispatchCwdWriter) Flush() error {
	if d.buf.Len() > 0 {
		line := append([]byte(nil), d.buf.Bytes()...)
		d.buf.Reset()
		if d.gate.keepAdapterLine(line) {
			if _, err := d.w.Write(line); err != nil {
				return err
			}
		}
	}
	return nil
}
