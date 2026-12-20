package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

// credPlaneProbeTimeout bounds the deploy-gate readiness probe. A missing
// admin socket or a stopped broker fails immediately; a hung listener must
// not stall admission for longer than one probe.
const credPlaneProbeTimeout = 300 * time.Millisecond

// credPlaneDialTransient keeps the deploy hold narrow: only a socket that is
// absent/refusing/timing out is a deploy window. Permission or path-length
// errors are configuration bugs and must keep their immediate, explicit
// failure instead of hiding behind a ten-minute queue budget.
func credPlaneDialTransient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EAGAIN) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// credPlaneUnavailableReason reports why a credential-plane spawn cannot be
// admitted right now (deploy/container rebuild window). Empty means ready.
//
// The admin socket is the process the parent-lease binding and capability
// issuance talk to; dialing it is the cheapest truthful readiness check. In
// lease mode the parent token is also re-read on every dispatch, so a missing
// token file is the same transient deploy condition and is held, not burned.
func (r *acpRunner) credPlaneUnavailableReason() string {
	d := r.credDispatch
	if d == nil || d.err != nil {
		return ""
	}
	cfg := d.cfg
	var reasons []string
	if sock := strings.TrimSpace(cfg.AdminSocket); sock != "" {
		conn, err := net.DialTimeout("unix", sock, credPlaneProbeTimeout)
		if err != nil {
			if credPlaneDialTransient(err) {
				reasons = append(reasons, fmt.Sprintf("admin socket %s: %v", sock, err))
			}
		} else {
			_ = conn.Close()
		}
	}
	if cfg.credDispatchLeaseMode() {
		if f := strings.TrimSpace(cfg.LeaseTokenFile); f != "" {
			if _, err := os.Stat(f); os.IsNotExist(err) {
				reasons = append(reasons, fmt.Sprintf("lease token %s: %v", f, err))
			}
		}
		for repo, raw := range cfg.LeaseTokenFiles {
			f := strings.TrimSpace(raw)
			if f == "" {
				continue
			}
			if _, err := os.Stat(f); os.IsNotExist(err) {
				reasons = append(reasons, fmt.Sprintf("lease token %s (%s): %v", repo, f, err))
			}
		}
	}
	return strings.Join(reasons, "; ")
}

// isCredPlaneDeployWindowError recognizes the concrete transport failures
// produced while the credential broker is rebuilding: the 0600 admin unix
// socket is absent/refusing/timing out, or the per-repo parent lease token
// file has not been recreated yet. It deliberately excludes deterministic
// configuration/permission/path-length/denial errors so fail-closed stays
// immediate for real misconfiguration. Categorizing these as transient routes
// them through the existing spawn breaker backoff+retry/requeue path instead
// of burning the target with capability_unavailable on the first attempt.
func isCredPlaneDeployWindowError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	adminDeploy := strings.Contains(msg, "cred-dispatch") && strings.Contains(msg, "admin socket")
	tokenDeploy := strings.Contains(msg, "lease capability unavailable") &&
		strings.Contains(msg, "lease token file") &&
		(errors.Is(err, fs.ErrNotExist) || strings.Contains(msg, "no such file or directory"))
	if !adminDeploy && !tokenDeploy {
		return false
	}
	for _, deterministic := range []string{
		"not configured",
		"must be",
		"not a symlink",
		"not a regular file",
		"is not 0600",
		"mode ",
		"empty",
		"exactly one token",
		"no lease token",
		"differs from declared",
		"is not clean",
		"is larger than",
		"unsupported",
		"permission denied",
		"invalid argument",
		"file name too long",
		"status 4",
		"status 5",
	} {
		if strings.Contains(msg, deterministic) {
			return false
		}
	}
	if credPlaneDialTransient(err) {
		return true
	}
	for _, needle := range []string{
		"connect: no such file or directory",
		"connect: connection refused",
		"connection refused",
		"resource temporarily unavailable",
		"i/o timeout",
		"client.timeout exceeded",
		"context deadline exceeded",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (r *acpRunner) credHoldLogf(format string, args ...any) {
	if r.logf != nil {
		r.logf(format, args...)
	}
}

func (r *acpRunner) credHoldTrace() string {
	if r.cfg == nil {
		return ""
	}
	return r.cfg.trace
}

// holdForCredPlane is the deploy drain/pause gate for an already-queued spawn.
// It waits for the credential plane with the normal recheck backoff, bounded
// by the same queue deadline as every other admission wait. True means the
// plane is ready (or this runner is not in deferred/queued mode); false means
// the budget expired or the run was cancelled, and the caller must surface an
// explicit queue-exhausted error instead of cancelling the spawn silently.
func (r *acpRunner) holdForCredPlane(deadline time.Time) bool {
	if r.dh == nil {
		return true
	}
	reason := r.credPlaneUnavailableReason()
	if reason == "" {
		return true
	}
	held := time.Now()
	r.credHoldLogf("DISPATCH-CRED-DEPLOY-HOLD trace=%s reason=%s", r.credHoldTrace(), reason)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			r.credHoldLogf("DISPATCH-CRED-DEPLOY-TIMEOUT trace=%s held=%s reason=%s",
				r.credHoldTrace(), time.Since(held).Round(time.Millisecond), reason)
			return false
		}
		wait := dispatchRecheck()
		if wait > remaining {
			wait = remaining
		}
		if r.ctx != nil {
			select {
			case <-time.After(wait):
			case <-r.ctx.Done():
				return false
			}
		} else {
			time.Sleep(wait)
		}
		if r.credPlaneUnavailableReason() == "" {
			r.credHoldLogf("DISPATCH-CRED-DEPLOY-RESUME trace=%s held=%s",
				r.credHoldTrace(), time.Since(held).Round(time.Millisecond))
			return true
		}
	}
}
