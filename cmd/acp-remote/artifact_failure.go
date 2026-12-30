package main

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
)

// artifactFailureInfo is the classification of an artifact ensure failure.
// Only global manifest/config mistakes are fatal; everything backend-local
// (permission/version/disk/network/missing/unknown) is handled by switching
// candidate or backing off in queue, never by burning backend health.
type artifactFailureInfo struct {
	Class  string
	Exit   int
	Global bool
	Code   string
	Detail string
}

var (
	artifactExitRe = regexp.MustCompile(`\(exit=(\d+)\)`)
	artifactURLRe  = regexp.MustCompile(`https?://[^\s"']+`)
)

// artifactConfigNeedles are the only exit=0 texts classified global config
// fatal. No bare "manifest": local config errors are always wrapped
// "artifact config invalid" by ensureArtifacts (or exit 2 from the ensure
// script), while an exit=0 transport error mentioning a manifest fetch
// must fail over/back off, never fatal (plan-adaa14a9).
var artifactConfigNeedles = []string{
	"artifact config invalid",
	"没有提供",
	"未声明",
	"清单中没有工件",
	"清单里没有",
}

// classifyArtifactFailure maps the artifact ensure error text (including the
// exit code appended by internal/artifact.Ensure) to a stable class and
// dispatch-decision error_code.
func classifyArtifactFailure(err error) artifactFailureInfo {
	info := artifactFailureInfo{Class: "unknown", Code: "artifact_failed"}
	if err == nil {
		return info
	}
	msg := strings.TrimSpace(err.Error())
	lower := strings.ToLower(msg)
	if m := artifactExitRe.FindStringSubmatch(msg); len(m) == 2 {
		info.Exit, _ = strconv.Atoi(m[1])
	}
	info.Detail = artifactFailureDetail(msg)
	// needles are lowercase literals matched against the lowered message.
	has := func(needles ...string) bool {
		for _, n := range needles {
			if strings.Contains(lower, n) {
				return true
			}
		}
		return false
	}
	// Global config/manifest errors are deterministic and must keep an
	// explicit, named fatal so operations can fix the manifest once instead
	// of silently probing every backend forever. Exit codes are the
	// contract: ensure script exit 2 = invalid manifest, exit 3 = backend
	// download failure, exit 4 = missing after unpack. A nonzero exit other
	// than 2 is backend-local even when its text mentions "manifest" —
	// classifying it global would fatal-cancel the spawn with no candidate
	// switch, breaker, or backoff (plan-adaa14a9). Text needles therefore
	// only apply when no exit code was reported (local config load).
	if info.Exit == 2 || (info.Exit == 0 && has(artifactConfigNeedles...)) {
		info.Class = "config"
		info.Global = true
		info.Code = "artifact_config_invalid"
		return info
	}
	// Ordered: first matching class wins (version before permission etc.).
	for _, tc := range []struct {
		class   string
		needles []string
	}{
		{"version", []string{"sha256 mismatch", "checksum", "版本"}},
		{"permission", []string{"returned error: 403", "returned error: 401", "http 403", "http 401", "status 403", "status 401", "repo-not-allowed", "forbidden", "permission", "权限", "unauthorized"}},
		{"disk", []string{"no space left", "disk quota", "enospc", "磁盘", "空间不足", "quota exceeded"}},
		{"missing", []string{"missing after unpack", "missing required", "404", "not found", "不存在", "缺失", "缺少"}},
		{"network", []string{"download failed", "curl exit=", "curl: (", "timeout", "timed out", "connection", "network", "temporary failure", "try again"}},
	} {
		if has(tc.needles...) {
			info.Class = tc.class
			break
		}
	}
	return info
}

// artifactFailureDetail extracts a short, URL-redacted detail for logs.
func artifactFailureDetail(msg string) string {
	detail := strings.TrimSpace(msg)
	if i := strings.Index(detail, "): "); i >= 0 {
		detail = strings.TrimSpace(detail[i+3:])
	} else if i := strings.Index(detail, "):"); i >= 0 && i+2 < len(detail) {
		detail = strings.TrimSpace(detail[i+2:])
	}
	detail = artifactURLRe.ReplaceAllString(detail, "<url>")
	detail = strings.Join(strings.Fields(detail), " ")
	r := []rune(detail)
	if len(r) > 240 {
		detail = string(r[:240]) + "…"
	}
	return detail
}

// handleArtifactSpawnFailure is the single non-fatal path for backend-local
// artifact failures: short artifact breaker (with consecutive failure count),
// immediate candidate switch when one exists, otherwise measured backoff and
// queue retry. Global config failures never reach here.
func (r *acpRunner) handleArtifactSpawnFailure(target preflight.Target, err error, info artifactFailureInfo, targets []preflight.Target, i int) ([]preflight.Target, stepResult) {
	backend := target.Backend.Name
	entry, merr := markArtifactBreaker(target, err)
	failures := 1
	if merr != nil {
		r.logf("ARTIFACT-BREAKER-ERROR trace=%s backend=%s err=%v", r.cfg.trace, backend, merr)
	} else {
		failures = entry.Failures
		if failures < 1 {
			failures = 1
		}
		r.logf("ARTIFACT-BREAKER-OPEN trace=%s backend=%s until=%s ttl_s=%d failures=%d reason=%v",
			r.cfg.trace, backend, time.Unix(entry.UntilUnix, 0).UTC().Format(time.RFC3339),
			entry.TTLSeconds, failures, err)
	}
	now := time.Now()
	kept := append([]preflight.Target(nil), targets[:i+1]...)
	for j := i + 1; j < len(targets); j++ {
		if be, open := artifactBreakerOpen(targets[j].Backend.Name, now); open {
			r.logf("ARTIFACT-BREAKER-SKIP trace=%s backend=%s until=%s reason=%s",
				r.cfg.trace, targets[j].Backend.Name,
				time.Unix(be.UntilUnix, 0).UTC().Format(time.RFC3339), be.Reason)
			continue
		}
		kept = append(kept, targets[j])
	}
	for _, alt := range r.resolveArtifactAlternatives(kept) {
		r.logf("ARTIFACT-BREAKER-SWITCH trace=%s from=%s to=%s", r.cfg.trace, backend, alt.Backend.Name)
		kept = append(kept, alt)
	}
	if i < len(kept)-1 {
		nextName := kept[i+1].Backend.Name
		r.decisionf("spawn", "next", "artifact_failed",
			"backend=%s step=%s class=%s exit=%d reason=artifact_failover failures=%d next=%s err=%v",
			backend, artifactStep.nextLabel, info.Class, info.Exit, failures, nextName, err)
		r.endAttempt(1, err.Error(), "artifact_failed")
		if r.f != nil && r.f.verbose {
			r.logf("ARTIFACT-FAILOVER trace=%s from=%s to=%s class=%s exit=%d", r.cfg.trace, backend, nextName, info.Class, info.Exit)
		}
		r.inflight.releaseAll()
		return kept, stepResult{action: stepNext}
	}
	wait := spawnRetryBackoff(failures)
	r.decisionf("spawn", "queue", "artifact_failed",
		"backend=%s step=%s class=%s exit=%d reason=artifact_backoff failures=%d wait=%s err=%v",
		backend, artifactStep.nextLabel, info.Class, info.Exit, failures, wait, err)
	r.endAttempt(1, err.Error(), "artifact_failed")
	r.inflight.releaseAll()
	if !r.waitSpawnBackoff(wait, "spawn", "artifact_failed", backend, err) {
		if cause := r.spawnBudgetCause(); cause != nil {
			return kept, r.spawnBudgetExhaustedResult("spawn", backend, artifactStep.nextLabel, cause, "spawn_budget_exhausted")
		}
		if r.deferHandshakeOn() {
			r.requeueWanted = true
			return kept, stepResult{action: stepNext}
		}
		return kept, r.transientRetryExhausted("spawn", "artifact_failed", backend, err)
	}
	// The measured backoff above is the retry pacing: the next ensure must
	// re-probe the endpoint, not be refused by the shared-cache fetch
	// backoff (permanent failures park it for 3600s) and counted as a
	// second, classless failure without ever hitting the endpoint.
	r.artifactBypassBackoff = true
	return kept, stepResult{action: stepRetry}
}

// handleDeterministicSpawnFailure handles confirmed backend-local deterministic
// failures (checkout not ready, adapter probe failed): short spawn breaker,
// switch if another candidate exists, otherwise backoff+queue retry. Never
// fatal-cancels on a single candidate.
func (r *acpRunner) handleDeterministicSpawnFailure(target preflight.Target, err error, errCode, stage, backoffReason, failoverReason, prefix, stepLabel string, targets []preflight.Target, i int) ([]preflight.Target, stepResult) {
	backend := target.Backend.Name
	targets = r.failoverDeterministicStep(target, err, errCode, targets, i)
	failures := 1
	if e, ok := spawnBreakerOpen(backend, time.Now()); ok && e.Failures > 0 {
		failures = e.Failures
	}
	if i < len(targets)-1 {
		nextName := targets[i+1].Backend.Name
		if prefix == "CHECKOUT" {
			r.logf("DISPATCH-CHECKOUT-NEXT trace=%s backend=%s next=%s reason=%s",
				r.cfg.trace, backend, nextName, err)
		}
		r.decisionf(stage, "next", errCode,
			"backend=%s step=%s reason=%s failures=%d next=%s err=%v",
			backend, stepLabel, failoverReason, failures, nextName, err)
		r.endAttempt(1, err.Error(), errCode)
		r.inflight.releaseAll()
		return targets, stepResult{action: stepNext}
	}
	wait := spawnRetryBackoff(failures)
	if prefix == "CHECKOUT" {
		r.logf("DISPATCH-CHECKOUT-BACKOFF trace=%s backend=%s failures=%d wait=%s reason=%s",
			r.cfg.trace, backend, failures, wait, backoffReason)
	}
	r.decisionf(stage, "queue", errCode,
		"backend=%s step=%s reason=%s failures=%d wait=%s err=%v",
		backend, stepLabel, backoffReason, failures, wait, err)
	r.endAttempt(1, err.Error(), errCode)
	r.inflight.releaseAll()
	if !r.waitSpawnBackoff(wait, stage, errCode, backend, err) {
		if cause := r.spawnBudgetCause(); cause != nil {
			return targets, r.spawnBudgetExhaustedResult(stage, backend, stepLabel, cause, "spawn_budget_exhausted")
		}
		if r.deferHandshakeOn() {
			r.requeueWanted = true
			return targets, stepResult{action: stepNext}
		}
		return targets, r.transientRetryExhausted(stage, errCode, backend, err)
	}
	return targets, stepResult{action: stepRetry}
}
