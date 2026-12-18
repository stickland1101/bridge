package main

// Post-spawn repository probe for dispatch capabilities.
//
// A dispatch capability is always bound to one exact repository. The ACP
// workspace, however, only arrives with session/new (or is a folder mapped by
// the operator), so a binding mistake is otherwise discovered much later by
// the agent itself — usually as a cross-repo 403 that codeg renders as
// turn_end stopReason=auth_required. That is indistinguishable from a real
// credential failure and caused interrupted dispatches to be retried with the
// same wrong binding.
//
// This file adds one explicit check: after the remote session has produced its
// Welcome, ask the broker's git relay for the bound repository's info/refs
// with the very capability handed to the adapter. Success means the token and
// repo binding agree with the broker. Any failure (transport, 401/403 scope
// denial, wrong-bound repo, malformed advertisement) marks the dispatch as
// structured blocked (stop_reason=dispatch_repo_probe_failed_blocked), cancels
// the session and writes a lane-inbox blocked event. It never turns the failure
// into auth_required and never retries with a guessed repository.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
)

const (
	credRepoProbeTimeout    = 10 * time.Second
	credRepoProbeMaxBody    = 64 << 10
	credRepoProbeSnippetMax = 512
	// error_code emitted on the JSON-RPC error frame; surfaceFatalExhausted
	// turns it into stop_reason=dispatch_repo_probe_failed_blocked and the
	// lane-inbox marker of the same name.
	credRepoProbeBlockedCode = "dispatch_repo_probe_failed"
)

type credRepoProbeResult struct {
	OK         bool
	URL        string
	Repo       string
	StatusCode int
	DenialCode string
	Hint       string
	Detail     string
	Err        error
	Snippet    string
	Bytes      int
	Duration   time.Duration
}

type credRepoProbeFunc func(ctx context.Context, brokerURL, token, repo string) credRepoProbeResult

type credRepoProbeTarget struct {
	HandleID  string
	Repo      string
	BrokerURL string
	Token     string
	Backend   string
	Lease     string
}

type credRepoProbeFailure struct {
	HandleID   string
	Repo       string
	Backend    string
	Lease      string
	URL        string
	StatusCode int
	DenialCode string
	Hint       string
	Detail     string
}

// dispatchRepoProbeURL builds the broker relay URL for the bound repo's
// upload-pack advertisement. The exact repo is validated first so a wildcard
// or malformed binding is refused before any network call.
func dispatchRepoProbeURL(brokerURL, repo string) (string, error) {
	repo, err := credbroker.NormalizeRepoBinding(repo)
	if err != nil {
		return "", err
	}
	if err := credbroker.ValidateExactRepoBinding(repo); err != nil {
		return "", err
	}
	prefix, ok := credtools.BrokerRemotePrefix(brokerURL)
	if !ok {
		return "", fmt.Errorf("broker URL is not an http(s) base URL without userinfo/query/fragment")
	}
	u, err := url.Parse(prefix + repo + "/info/refs")
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("service", "git-upload-pack")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// probeDispatchRepoInfoRefs performs the real HTTP probe against the broker.
// It returns a value (never panics) so callers can log a redacted, structured
// result. No credential value appears in URL, Detail or Snippet: the token is
// sent only in the Authorization header and snippets are redacted.
func probeDispatchRepoInfoRefs(ctx context.Context, brokerURL, token, repo string) credRepoProbeResult {
	start := time.Now()
	res := credRepoProbeResult{Repo: strings.TrimSpace(repo)}
	token = strings.TrimSpace(token)
	probeURL, err := dispatchRepoProbeURL(brokerURL, res.Repo)
	if err != nil {
		res.Detail = "invalid repo binding: " + err.Error()
		res.Err = err
		res.Duration = time.Since(start)
		return res
	}
	res.URL = probeURL
	if token == "" {
		res.Err = fmt.Errorf("dispatch capability token is empty")
		res.Detail = "dispatch capability token is empty"
		res.Duration = time.Since(start)
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pctx, cancel := context.WithTimeout(ctx, credRepoProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(pctx, http.MethodGet, probeURL, nil)
	if err != nil {
		res.Err = err
		res.Detail = "build probe request: " + err.Error()
		res.Duration = time.Since(start)
		return res
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/x-git-upload-pack-advertisement")
	req.Header.Set("User-Agent", "bridge-acp-remote/repo-probe")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		res.Err = err
		res.Detail = redactSecrets("probe transport error: " + err.Error())
		res.Duration = time.Since(start)
		return res
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, credRepoProbeMaxBody+1))
	res.StatusCode = resp.StatusCode
	if rerr != nil {
		res.Err = rerr
		res.Detail = redactSecrets("read probe response: " + rerr.Error())
		res.Duration = time.Since(start)
		return res
	}
	truncated := len(body) > credRepoProbeMaxBody
	if truncated {
		body = body[:credRepoProbeMaxBody]
	}
	res.Bytes = len(body)
	res.Snippet = redactSecrets(clipRunes(string(body), credRepoProbeSnippetMax))
	if truncated {
		res.Snippet += "…"
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		bodyText := string(body)
		looksLikeService := strings.Contains(bodyText, "# service=git-upload-pack")
		looksLikeAdvert := strings.Contains(ct, "application/x-git-upload-pack-advertisement")
		if len(body) > 0 && !looksLikeService && !looksLikeAdvert && !looksLikePktLine(body) {
			res.Detail = fmt.Sprintf("HTTP %d did not return a git-upload-pack advertisement", resp.StatusCode)
			res.Err = fmt.Errorf("%s", res.Detail)
			res.Duration = time.Since(start)
			return res
		}
		res.OK = true
		res.Duration = time.Since(start)
		return res
	}
	code, hint := parseProbeDenial(body)
	res.DenialCode, res.Hint = code, hint
	parts := []string{fmt.Sprintf("HTTP %d", resp.StatusCode)}
	if code != "" {
		parts = append(parts, "code="+code)
	}
	if hint != "" {
		parts = append(parts, "hint="+hint)
	}
	res.Detail = redactSecrets(strings.Join(parts, " "))
	res.Err = fmt.Errorf("%s", res.Detail)
	res.Duration = time.Since(start)
	return res
}

func looksLikePktLine(body []byte) bool {
	if len(body) < 4 {
		return false
	}
	for i := 0; i < 4; i++ {
		c := body[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parseProbeDenial(body []byte) (code, hint string) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return "", ""
	}
	var d struct {
		Code  string `json:"code"`
		Hint  string `json:"hint"`
		Error string `json:"error"`
		Scope string `json:"scope"`
	}
	if json.Unmarshal([]byte(trimmed), &d) != nil {
		return "", ""
	}
	code = strings.TrimSpace(d.Code)
	if code == "" {
		code = strings.TrimSpace(d.Error)
	}
	if code == "" && strings.TrimSpace(d.Scope) != "" {
		code = strings.TrimSpace(d.Scope)
	}
	return clipRunes(code, 120), clipRunes(strings.TrimSpace(d.Hint), 240)
}

// armDispatchRepoProbe records the exact handle bound by the latest issuance.
// Called only after the handle is committed as active, so the probe can never
// inspect a capability that is not the one handed to the adapter.
func (r *acpRunner) armDispatchRepoProbe(h *credbroker.DispatchHandle, backend string) {
	if r == nil || r.credDispatch == nil || h == nil {
		return
	}
	brokerURL := strings.TrimSpace(r.credDispatch.cfg.BrokerURL)
	target := &credRepoProbeTarget{
		HandleID:  h.ID,
		Repo:      strings.TrimSpace(h.Repo),
		BrokerURL: brokerURL,
		Token:     h.Token,
		Backend:   strings.TrimSpace(backend),
		Lease:     strings.TrimSpace(h.Lease),
	}
	if target.Backend == "" {
		target.Backend = strings.TrimSpace(h.Backend)
	}
	r.credRepoProbeMu.Lock()
	r.credRepoProbeTarget = target
	r.credRepoProbeDone = ""
	r.credRepoProbeFailure = nil
	r.credRepoProbeMu.Unlock()
}

// verifyDispatchRepoAccess runs the probe at most once per armed handle. It is
// synchronous so the caller (OnWelcome) cancels the session before any prompt
// is forwarded on a wrong repository binding.
func (r *acpRunner) verifyDispatchRepoAccess(ctx context.Context, backend string) {
	if r == nil || r.credDispatch == nil {
		return
	}
	r.credRepoProbeMu.Lock()
	target := r.credRepoProbeTarget
	if target == nil || target.HandleID == "" {
		r.credRepoProbeMu.Unlock()
		return
	}
	if r.credRepoProbeDone == target.HandleID || (r.credRepoProbeFailure != nil && r.credRepoProbeFailure.HandleID == target.HandleID) {
		r.credRepoProbeMu.Unlock()
		return
	}
	fn := r.repoProbeFn
	r.credRepoProbeMu.Unlock()
	if fn == nil {
		fn = probeDispatchRepoInfoRefs
	}
	if backend == "" {
		backend = target.Backend
	}
	res := fn(ctx, target.BrokerURL, target.Token, target.Repo)
	status := res.StatusCode
	code := res.DenialCode
	if code == "" && !res.OK {
		code = res.Detail
	}
	r.logf("CRED-DISPATCH-PROBE trace=%s backend=%s lease=%s repo=%s id=%s ok=%v status=%d code=%s hint=%q dur=%s",
		r.cfg.trace, backend, target.Lease, target.Repo, target.HandleID, res.OK, status,
		clipRunes(code, 160), clipRunes(res.Hint, 160), res.Duration.Round(time.Millisecond))
	if res.OK {
		r.credRepoProbeMu.Lock()
		if r.credRepoProbeTarget == target || (r.credRepoProbeTarget != nil && r.credRepoProbeTarget.HandleID == target.HandleID) {
			r.credRepoProbeDone = target.HandleID
			r.credRepoProbeFailure = nil
		}
		r.credRepoProbeMu.Unlock()
		return
	}
	detail := strings.TrimSpace(res.Detail)
	if detail == "" && res.Err != nil {
		detail = redactSecrets(res.Err.Error())
	}
	if detail == "" {
		detail = "repo probe failed"
	}
	failure := &credRepoProbeFailure{
		HandleID:   target.HandleID,
		Repo:       target.Repo,
		Backend:    backend,
		Lease:      target.Lease,
		URL:        res.URL,
		StatusCode: status,
		DenialCode: res.DenialCode,
		Hint:       res.Hint,
		Detail:     detail,
	}
	r.credRepoProbeMu.Lock()
	if r.credRepoProbeTarget != nil && r.credRepoProbeTarget.HandleID == target.HandleID {
		r.credRepoProbeFailure = failure
	}
	r.credRepoProbeMu.Unlock()
	r.logf("CRED-DISPATCH-PROBE-BLOCKED trace=%s backend=%s lease=%s repo=%s id=%s status=%d code=%s hint=%q detail=%s",
		r.cfg.trace, backend, target.Lease, target.Repo, target.HandleID, status,
		clipRunes(res.DenialCode, 160), clipRunes(res.Hint, 160), clipRunes(detail, 320))
	if r.cancelRun != nil {
		r.cancelRun()
	}
}

func (r *acpRunner) hasRepoProbeFailure() bool {
	if r == nil {
		return false
	}
	r.credRepoProbeMu.Lock()
	defer r.credRepoProbeMu.Unlock()
	return r.credRepoProbeFailure != nil
}

// takeRepoProbeFailure consumes the failure once so exactly one terminal path
// surfaces it (runTargets for initial/deferred, migrateSessionRound for
// migration).
func (r *acpRunner) takeRepoProbeFailure() *credRepoProbeFailure {
	if r == nil {
		return nil
	}
	r.credRepoProbeMu.Lock()
	defer r.credRepoProbeMu.Unlock()
	f := r.credRepoProbeFailure
	r.credRepoProbeFailure = nil
	return f
}

func (r *acpRunner) repoProbeBlockedResult(pf *credRepoProbeFailure, backend string) stepResult {
	if backend == "" && pf != nil {
		backend = pf.Backend
	}
	if backend == "" {
		r.dispatchMu.Lock()
		backend = r.backend
		r.dispatchMu.Unlock()
	}
	repo, lease, status, denial, hint, detail := "", "", 0, "", "", "repo probe failed"
	if pf != nil {
		repo, lease, status, denial, hint, detail = pf.Repo, pf.Lease, pf.StatusCode, pf.DenialCode, pf.Hint, pf.Detail
	}
	code := credRepoProbeBlockedCode
	msg := fmt.Sprintf("派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: repo=%s backend=%s lease=%s status=%d denial=%s hint=%q detail=%s",
		repo, backend, lease, status, denial, hint, detail)
	if hint == "" {
		hint = "-"
	}
	r.logf("CRED-DISPATCH-TERMINAL trace=%s backend=%s repo=%s lease=%s code=%s stop_reason=%s status=%d denial=%s",
		r.cfg.trace, backend, repo, lease, code, code+"_blocked", status, denial)
	// The capability remains on the lease's disk/env side until cleanup; mark
	// it cancelled because the session is ending abnormally.
	r.revokeDispatchCred("dispatch-repo-probe-failed", true)
	r.inflight.releaseAll()
	r.surfaceFatalExhausted(code, backend, msg, false)
	if sid := r.currentSID(); sid != "" {
		r.writeUpstream(sessionErrorNotice(sid, msg))
	}
	if r.flushOut != nil {
		_ = r.flushOut()
	}
	r.emitEnd(1, msg, true)
	r.endTaskWithCode(1, msg, code)
	detailForInbox := fmt.Sprintf("repo=%s status=%d denial=%s hint=%s detail=%s", repo, status, denial, hint, detail)
	r.noteMigrationBlocked(code, detailForInbox, msg)
	return stepResult{action: stepFatal, code: 1, fatal: msg}
}
