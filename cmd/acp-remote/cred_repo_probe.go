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
	"os"
	"strconv"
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

	// Probe failure classes. Transient transport/5xx/429 failures may recover
	// on another lease with bounded backoff; deterministic missing/denial/
	// malformed-binding failures fail closed immediately with repo+backend.
	credRepoProbeClassTransient = "transient"
	credRepoProbeClassMissing   = "missing"
	credRepoProbeClassDenied    = "denied"
	credRepoProbeClassInvalid   = "invalid"

	// Transient probe retries are bounded by wall-clock budget rather than by
	// the number of scheduler candidates: one slow broker/network window can
	// time out every candidate once (~18s each in trace b0e6fb14), and a fixed
	// 4-attempt cap then terminates with no external even though the same
	// candidates become healthy moments later. The budget is measured from
	// the first transient probe failure of the dispatch; candidates are reused
	// in order after wrapping. Deterministic failures never enter this path.
	credRepoProbeRetryBudgetDefault      = 3 * time.Minute
	credRepoProbeRetryMaxAttemptsDefault = 32
)

type credRepoProbeResult struct {
	OK           bool
	URL          string
	Repo         string
	StatusCode   int
	DenialCode   string
	Hint         string
	Detail       string
	Err          error
	FailureClass string
	Snippet      string
	Bytes        int
	Duration     time.Duration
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
	HandleID     string
	Repo         string
	Backend      string
	Lease        string
	URL          string
	StatusCode   int
	DenialCode   string
	Hint         string
	Detail       string
	FailureClass string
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
		res.FailureClass = credRepoProbeClassInvalid
		res.Duration = time.Since(start)
		return res
	}
	res.URL = probeURL
	if token == "" {
		res.Err = fmt.Errorf("dispatch capability token is empty")
		res.Detail = "dispatch capability token is empty"
		res.FailureClass = credRepoProbeClassInvalid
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
		res.FailureClass = credRepoProbeClassInvalid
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
		res.FailureClass = credRepoProbeClassTransient
		res.Duration = time.Since(start)
		return res
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, credRepoProbeMaxBody+1))
	res.StatusCode = resp.StatusCode
	if rerr != nil {
		res.Err = rerr
		res.Detail = redactSecrets("read probe response: " + rerr.Error())
		res.FailureClass = credRepoProbeClassTransient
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
			res.FailureClass = credRepoProbeClassInvalid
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
	res.FailureClass = classifyRepoProbeStatus(resp.StatusCode)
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

// classifyRepoProbeStatus separates a broker/transport hiccup from a stable
// denial or missing repository. Only clearly transient statuses are retried.
func classifyRepoProbeStatus(status int) string {
	switch {
	case status == http.StatusRequestTimeout || status == http.StatusTooEarly ||
		status == http.StatusTooManyRequests || status >= 500:
		return credRepoProbeClassTransient
	case status == http.StatusNotFound || status == http.StatusGone:
		return credRepoProbeClassMissing
	case status == http.StatusBadRequest || status == http.StatusMethodNotAllowed ||
		status == http.StatusNotAcceptable || status == http.StatusLengthRequired ||
		status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity:
		return credRepoProbeClassInvalid
	case status >= 400 && status < 500:
		return credRepoProbeClassDenied
	default:
		return credRepoProbeClassInvalid
	}
}

// classifyRepoProbeResult is the fallback classifier for injected probe
// functions that only fill status/detail fields.
func classifyRepoProbeResult(res credRepoProbeResult) string {
	if res.FailureClass != "" {
		return res.FailureClass
	}
	if res.OK {
		return ""
	}
	if res.StatusCode > 0 {
		return classifyRepoProbeStatus(res.StatusCode)
	}
	d := strings.ToLower(res.Detail)
	if res.Err != nil {
		d += " " + strings.ToLower(res.Err.Error())
	}
	for _, needle := range []string{
		"invalid repo binding", "broker url", "token is empty", "build probe request",
		"advertisement", "malformed", "repo-not-allowed", "denied", "forbidden",
		"not found", "no such", "missing",
	} {
		if strings.Contains(d, needle) {
			return credRepoProbeClassInvalid
		}
	}
	return credRepoProbeClassTransient
}

func (f *credRepoProbeFailure) transient() bool {
	return f != nil && f.FailureClass == credRepoProbeClassTransient
}

// repoProbeRetryDelay is a bounded exponential backoff rooted at the existing
// migration takeoverDelay (default 2s) and capped at 30s.
func repoProbeRetryDelay(base time.Duration, retry int) time.Duration {
	if base <= 0 {
		base = 2 * time.Second
	}
	const capWait = 30 * time.Second
	if base > capWait {
		base = capWait
	}
	wait := base
	for i := 1; i < retry && wait < capWait; i++ {
		wait *= 2
		if wait > capWait {
			wait = capWait
		}
	}
	return wait
}

// repoProbeRetryBudget reads the wall-clock retry budget. An explicit 0/off
// disables retries; unset/invalid uses the minute-level default so a slow
// broker window can be ridden out instead of exhausting every candidate once.
func repoProbeRetryBudget() time.Duration {
	raw := strings.TrimSpace(strings.ToLower(os.Getenv("BRIDGE_REPO_PROBE_RETRY_BUDGET")))
	if raw == "" {
		return credRepoProbeRetryBudgetDefault
	}
	switch raw {
	case "0", "off", "false", "no", "disable", "disabled":
		return 0
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return credRepoProbeRetryBudgetDefault
}

func repoProbeRetryMaxAttempts() int {
	if raw := strings.TrimSpace(os.Getenv("BRIDGE_REPO_PROBE_RETRY_ATTEMPTS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 {
			return n
		}
	}
	return credRepoProbeRetryMaxAttemptsDefault
}

// resetRepoProbeRetryBudget starts a fresh probe burst after a suspend. The
// per-burst wall-clock budget is unchanged; the suspend backoff is the throttle
// between bursts (bounded by the migration suspend window).
func (r *acpRunner) resetRepoProbeRetryBudget() {
	if r == nil {
		return
	}
	r.credRepoProbeMu.Lock()
	r.credRepoProbeDeadline = time.Time{}
	r.credRepoProbeRetries = 0
	r.credRepoProbeMu.Unlock()
}

// beginRepoProbeRetry consumes one bounded retry slot. The primary bound is a
// wall-clock budget shared by all candidates (minute-level by default), with a
// generous hard attempt cap as a safety net. Candidate reuse happens in the
// caller by wrapping the target index, so a transient window that outlasts one
// pass over four candidates no longer ends the spawn immediately.
func (r *acpRunner) beginRepoProbeRetry(pf *credRepoProbeFailure, backend string) (attempt, maxAttempts int, wait time.Duration, ok bool) {
	if r == nil || pf == nil {
		return 0, 1, 0, false
	}
	cfg := migrationConfigFromEnv()
	budget := repoProbeRetryBudget()
	maxAttempts = repoProbeRetryMaxAttempts()
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if backend == "" {
		backend = pf.Backend
	}
	now := time.Now()
	r.credRepoProbeMu.Lock()
	used := r.credRepoProbeRetries
	if r.credRepoProbeDeadline.IsZero() && budget > 0 {
		r.credRepoProbeDeadline = now.Add(budget)
	}
	deadline := r.credRepoProbeDeadline
	remaining := time.Duration(0)
	if budget > 0 && !deadline.IsZero() {
		remaining = deadline.Sub(now)
	}
	attemptsSoFar := used + 1
	exhausted := func() {
		r.credRepoProbeMu.Unlock()
		r.logf("CRED-DISPATCH-PROBE-EXHAUSTED trace=%s backend=%s lease=%s repo=%s class=%s attempts=%d budget=%s remaining=%s status=%d code=%s detail=%s",
			r.cfg.trace, backend, pf.Lease, pf.Repo, pf.FailureClass, attemptsSoFar, budget.Round(time.Millisecond),
			remaining.Round(time.Millisecond), pf.StatusCode, pf.DenialCode, clipRunes(pf.Detail, 240))
	}
	if budget <= 0 || attemptsSoFar >= maxAttempts || remaining <= 0 {
		exhausted()
		return 0, maxAttempts, 0, false
	}
	wait = repoProbeRetryDelay(cfg.takeoverDelay, used+1)
	if wait >= remaining {
		exhausted()
		return 0, maxAttempts, 0, false
	}
	r.credRepoProbeRetries = used + 1
	r.credRepoProbeMu.Unlock()
	attempt = used + 2 // initial attempt counted as 1
	r.logf("CRED-DISPATCH-PROBE-RETRY trace=%s backend=%s lease=%s repo=%s class=%s attempt=%d/%d wait=%s budget=%s remaining=%s status=%d code=%s detail=%s",
		r.cfg.trace, backend, pf.Lease, pf.Repo, pf.FailureClass, attempt, maxAttempts, wait.Round(time.Millisecond),
		budget.Round(time.Millisecond), remaining.Round(time.Millisecond),
		pf.StatusCode, pf.DenialCode, clipRunes(pf.Detail, 240))
	return attempt, maxAttempts, wait, true
}

func (r *acpRunner) repoProbeRetryAttempts() int {
	if r == nil {
		return 0
	}
	r.credRepoProbeMu.Lock()
	defer r.credRepoProbeMu.Unlock()
	return r.credRepoProbeRetries + 1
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
	r.credRepoProbeDegraded = ""
	r.credRepoProbeMu.Unlock()
}

// repoProbeCacheKey identifies one verified broker+repository binding. The
// lease and capability handle are deliberately excluded: a migration re-issues
// the capability on another lease, but the repository binding fact is the same.
func repoProbeCacheKey(brokerURL, repo string) string {
	brokerURL = strings.TrimRight(strings.TrimSpace(brokerURL), "/")
	repo = strings.TrimSpace(repo)
	if normalized, err := credbroker.NormalizeRepoBinding(repo); err == nil {
		repo = normalized
	}
	return brokerURL + "|" + repo
}

// repoProbeDegradeEnabled is the operator/test switch for degrading a
// transient migration probe on evidence. Default on: a transient probe must
// not end a resumable lane when the same binding was already verified or the
// workspace checkout proves it.
func repoProbeDegradeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_REPO_PROBE_DEGRADE"))) {
	case "0", "off", "false", "no", "disable", "disabled":
		return false
	}
	return true
}

func (r *acpRunner) rememberRepoProbeSuccess(target *credRepoProbeTarget) {
	if r == nil || target == nil {
		return
	}
	key := repoProbeCacheKey(target.BrokerURL, target.Repo)
	r.credRepoProbeMu.Lock()
	if r.credRepoProbeKnown == nil {
		r.credRepoProbeKnown = map[string]time.Time{}
	}
	r.credRepoProbeKnown[key] = time.Now()
	r.credRepoProbeMu.Unlock()
}

// setRepoProbeMigration scopes evidence-based degrade to migration resume:
// spawn probes keep their existing strict fail-closed semantics.
func (r *acpRunner) setRepoProbeMigration(on bool) {
	if r == nil {
		return
	}
	r.credRepoProbeMu.Lock()
	r.credRepoProbeMigration = on
	r.credRepoProbeMu.Unlock()
}

// setRepoProbeEvidence installs an optional checkout-based evidence source for
// the current verification. It is cleared by the caller after verify returns.
func (r *acpRunner) setRepoProbeEvidence(fn func(context.Context, string) (bool, string)) {
	if r == nil {
		return
	}
	r.credRepoProbeMu.Lock()
	r.credRepoProbeEvidence = fn
	r.credRepoProbeMu.Unlock()
}

// repoProbeDegradeReason returns a non-empty, loggable reason when a transient
// probe may pass on evidence: a known repo cache hit or an existing checkout
// whose origin matches the bound repo. It never returns a reason for a
// deterministic failure class, and it is scoped to migration resume.
func (r *acpRunner) repoProbeDegradeReason(ctx context.Context, target *credRepoProbeTarget) string {
	if r == nil || target == nil || !repoProbeDegradeEnabled() {
		return ""
	}
	key := repoProbeCacheKey(target.BrokerURL, target.Repo)
	r.credRepoProbeMu.Lock()
	migration := r.credRepoProbeMigration
	_, known := r.credRepoProbeKnown[key]
	evidence := r.credRepoProbeEvidence
	r.credRepoProbeMu.Unlock()
	if !migration {
		// Spawn keeps its existing strict semantics; evidence-based degrade is
		// a migration-resume behavior only.
		return ""
	}
	if known {
		return "known_repo_cache_hit"
	}
	if evidence != nil {
		if ok, detail := evidence(ctx, target.Repo); ok {
			detail = strings.TrimSpace(detail)
			if detail != "" {
				return "existing_checkout:" + detail
			}
			return "existing_checkout"
		}
	}
	return ""
}

// takeRepoProbeDegraded returns and clears the reason of the last degraded
// probe, so a resumed migration can state it instead of looking like a plain OK.
func (r *acpRunner) takeRepoProbeDegraded() string {
	if r == nil {
		return ""
	}
	r.credRepoProbeMu.Lock()
	defer r.credRepoProbeMu.Unlock()
	reason := r.credRepoProbeDegraded
	r.credRepoProbeDegraded = ""
	return reason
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
	class := classifyRepoProbeResult(res)
	if res.OK {
		class = ""
	}
	r.logf("CRED-DISPATCH-PROBE trace=%s backend=%s lease=%s repo=%s id=%s class=%s ok=%v status=%d code=%s hint=%q dur=%s",
		r.cfg.trace, backend, target.Lease, target.Repo, target.HandleID, class, res.OK, status,
		clipRunes(code, 160), clipRunes(res.Hint, 160), res.Duration.Round(time.Millisecond))
	if res.OK {
		r.credRepoProbeMu.Lock()
		if r.credRepoProbeTarget == target || (r.credRepoProbeTarget != nil && r.credRepoProbeTarget.HandleID == target.HandleID) {
			r.credRepoProbeDone = target.HandleID
			r.credRepoProbeFailure = nil
		}
		r.credRepoProbeMu.Unlock()
		r.rememberRepoProbeSuccess(target)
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
		HandleID:     target.HandleID,
		Repo:         target.Repo,
		Backend:      backend,
		Lease:        target.Lease,
		URL:          res.URL,
		StatusCode:   status,
		DenialCode:   res.DenialCode,
		Hint:         res.Hint,
		Detail:       detail,
		FailureClass: class,
	}
	if class == credRepoProbeClassTransient {
		if reason := r.repoProbeDegradeReason(ctx, target); reason != "" {
			// Evidence already proves this exact binding; do not cancel the
			// attempt and do not record a probe failure. The log is the
			// contract: degraded is explicit and carries its reason.
			r.logf("CRED-DISPATCH-PROBE-DEGRADED trace=%s backend=%s lease=%s repo=%s id=%s class=%s degraded=true reason=%s status=%d code=%s hint=%q detail=%s",
				r.cfg.trace, backend, target.Lease, target.Repo, target.HandleID, class, reason, status,
				clipRunes(res.DenialCode, 160), clipRunes(res.Hint, 160), clipRunes(detail, 320))
			r.credRepoProbeMu.Lock()
			if r.credRepoProbeTarget != nil && r.credRepoProbeTarget.HandleID == target.HandleID {
				r.credRepoProbeDone = target.HandleID
				r.credRepoProbeFailure = nil
				r.credRepoProbeDegraded = reason
			}
			r.credRepoProbeMu.Unlock()
			return
		}
	}
	r.credRepoProbeMu.Lock()
	if r.credRepoProbeTarget != nil && r.credRepoProbeTarget.HandleID == target.HandleID {
		r.credRepoProbeFailure = failure
	}
	r.credRepoProbeMu.Unlock()
	if class == credRepoProbeClassTransient {
		r.logf("CRED-DISPATCH-PROBE-TRANSIENT trace=%s backend=%s lease=%s repo=%s id=%s class=%s status=%d code=%s hint=%q detail=%s",
			r.cfg.trace, backend, target.Lease, target.Repo, target.HandleID, class, status,
			clipRunes(res.DenialCode, 160), clipRunes(res.Hint, 160), clipRunes(detail, 320))
	} else {
		r.logf("CRED-DISPATCH-PROBE-BLOCKED trace=%s backend=%s lease=%s repo=%s id=%s class=%s status=%d code=%s hint=%q detail=%s",
			r.cfg.trace, backend, target.Lease, target.Repo, target.HandleID, class, status,
			clipRunes(res.DenialCode, 160), clipRunes(res.Hint, 160), clipRunes(detail, 320))
	}
	// Abort only the current attempt for a transient failure so the same run
	// can switch lease and retry; deterministic failures also cancel the root
	// as before and go straight to structured blocked.
	r.cancelDispatchAttempt()
	if class != credRepoProbeClassTransient && r.cancelRun != nil {
		r.cancelRun()
	}
}

// cancelDispatchAttempt stops the active session attempt without poisoning the
// run context, so a transient probe failure can switch leases and retry.
func (r *acpRunner) cancelDispatchAttempt() {
	if r == nil {
		return
	}
	r.attemptCancelMu.Lock()
	cancel := r.attemptCancel
	r.attemptCancelMu.Unlock()
	if cancel != nil {
		cancel()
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
	repo, lease, status, denial, hint, detail, class := "", "", 0, "", "", "repo probe failed", ""
	if pf != nil {
		repo, lease, status, denial, hint, detail, class = pf.Repo, pf.Lease, pf.StatusCode, pf.DenialCode, pf.Hint, pf.Detail, pf.FailureClass
	}
	attempts := r.repoProbeRetryAttempts()
	code := credRepoProbeBlockedCode
	msg := fmt.Sprintf("派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: class=%s attempts=%d repo=%s backend=%s lease=%s status=%d denial=%s hint=%q detail=%s",
		class, attempts, repo, backend, lease, status, denial, hint, detail)
	if hint == "" {
		hint = "-"
	}
	r.logf("CRED-DISPATCH-TERMINAL trace=%s backend=%s repo=%s lease=%s class=%s attempts=%d code=%s stop_reason=%s status=%d denial=%s",
		r.cfg.trace, backend, repo, lease, class, attempts, code, code+"_blocked", status, denial)
	// Terminal blocked (including transient retry exhaustion): stop any
	// background work rooted at this run before surfacing the error.
	if r.cancelRun != nil {
		r.cancelRun()
	}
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
