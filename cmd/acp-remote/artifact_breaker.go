package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/preflight"
)

// artifactBreakerTTL 是 artifact_failed 后对该后端的短熔断窗口。
//
// 背景：resident/unicom 工件下载 403 只说明该后端当前装不上工件，不代表
// 后端网络坏了。旧实现把它当 fatal 直接终止 spawn，或（若走通用后端冷却）
// 把整个 Colab 后端冷却 300s。这里用独立、短时的工件熔断：失败后立即换
// 后端，后续派发在窗口内跳过该后端；窗口到期自然重试，不污染后端健康计数。
const artifactBreakerTTL = 2 * time.Minute

const artifactBreakerVersion = 1

type artifactBreakerEntry struct {
	UntilUnix    int64  `json:"until_unix"`
	MarkedAtUnix int64  `json:"marked_at_unix"`
	TTLSeconds   int64  `json:"ttl_s"`
	Failures     int    `json:"failures,omitempty"`
	Reason       string `json:"reason"`
	InstanceID   string `json:"instance_id,omitempty"`
}

type artifactBreakerState struct {
	Version  int                             `json:"version"`
	Backends map[string]artifactBreakerEntry `json:"backends"`
}

func artifactBreakerPath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_ARTIFACT_BREAKER")); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "bridge", "artifact-breaker.json")
	}
	return filepath.Join(os.TempDir(), "bridge-artifact-breaker.json")
}

func readArtifactBreakerLocked(path string) artifactBreakerState {
	st := artifactBreakerState{Version: artifactBreakerVersion, Backends: map[string]artifactBreakerEntry{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	var loaded artifactBreakerState
	if json.Unmarshal(raw, &loaded) != nil || loaded.Backends == nil {
		return st
	}
	loaded.Version = artifactBreakerVersion
	st.Backends = loaded.Backends
	return st
}

func writeArtifactBreakerLocked(path string, st artifactBreakerState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".artifact-breaker-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func pruneArtifactBreaker(st *artifactBreakerState, now time.Time) {
	if st.Backends == nil {
		st.Backends = map[string]artifactBreakerEntry{}
	}
	for name, e := range st.Backends {
		if e.UntilUnix <= now.Unix() {
			delete(st.Backends, name)
		}
	}
}

func artifactBreakerOpen(backend string, now time.Time) (artifactBreakerEntry, bool) {
	backend = strings.TrimSpace(backend)
	if backend == "" {
		return artifactBreakerEntry{}, false
	}
	st := readArtifactBreakerLocked(artifactBreakerPath())
	e, ok := st.Backends[backend]
	if !ok || e.UntilUnix <= now.Unix() {
		return artifactBreakerEntry{}, false
	}
	return e, true
}

func markArtifactBreaker(target preflight.Target, cause error) (artifactBreakerEntry, error) {
	backend := strings.TrimSpace(target.Backend.Name)
	if backend == "" {
		return artifactBreakerEntry{}, fmt.Errorf("empty backend name")
	}
	reason := strings.TrimSpace(cause.Error())
	if len(reason) > 300 {
		reason = reason[:300] + "…"
	}
	now := time.Now()
	entry := artifactBreakerEntry{
		UntilUnix:    now.Add(artifactBreakerTTL).Unix(),
		MarkedAtUnix: now.Unix(),
		TTLSeconds:   int64(artifactBreakerTTL / time.Second),
		Reason:       reason,
		InstanceID:   targetInstanceID(target),
	}
	path := artifactBreakerPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return entry, err
	}
	lockF, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return entry, err
	}
	defer lockF.Close()
	if err := fslock.Lock(lockF, true); err != nil {
		return entry, err
	}
	defer func() { _ = fslock.Unlock(lockF) }()
	st := readArtifactBreakerLocked(path)
	prev := st.Backends[backend]
	if prev.Failures > 0 && prev.UntilUnix > now.Unix() {
		entry.Failures = prev.Failures + 1
	} else {
		entry.Failures = 1
	}
	pruneArtifactBreaker(&st, now)
	st.Backends[backend] = entry
	if err := writeArtifactBreakerLocked(path, st); err != nil {
		return entry, err
	}
	return entry, nil
}

// filterArtifactBreakerTargets 去掉处于短熔断窗口内的后端，返回保留目标与
// 被跳过的可读描述（写进 rejected / 日志，便于诊断为何换端）。
func filterArtifactBreakerTargets(targets []preflight.Target, now time.Time) (kept []preflight.Target, skipped []string) {
	for _, t := range targets {
		if e, ok := artifactBreakerOpen(t.Backend.Name, now); ok {
			skipped = append(skipped, fmt.Sprintf("artifact_breaker_open backend=%s until=%s reason=%s",
				t.Backend.Name, time.Unix(e.UntilUnix, 0).UTC().Format(time.RFC3339), e.Reason))
			continue
		}
		kept = append(kept, t)
	}
	return kept, skipped
}

// resolveArtifactAlternatives 在 artifact_failed 打开短熔断后用完整候选池
// 重新选择：排除本次已尝试的后端与所有熔断中的后端，保证显式 -backend
// 单目标时也会切到其它可用后端，而不是直接 fatal。
func (r *acpRunner) resolveArtifactAlternatives(tried []preflight.Target) []preflight.Target {
	if r.cfg == nil || r.cfg.rt == nil || r.mgr == nil {
		return nil
	}
	seen := make(map[string]bool, len(tried))
	for _, t := range tried {
		seen[t.Backend.Name] = true
	}
	opts := r.opts
	opts.Want = ""
	plan, err := preflight.Choose(r.ctx, r.cfg.rt, r.mgr, opts)
	if err != nil {
		r.logf("ARTIFACT-BREAKER-RESELECT-ERROR trace=%s err=%v", r.cfg.trace, err)
		return nil
	}
	now := time.Now()
	var out []preflight.Target
	for _, t := range plan.Ordered {
		name := t.Backend.Name
		if seen[name] {
			continue
		}
		if e, open := artifactBreakerOpen(name, now); open {
			r.logf("ARTIFACT-BREAKER-SKIP trace=%s backend=%s until=%s reason=%s",
				r.cfg.trace, name, time.Unix(e.UntilUnix, 0).UTC().Format(time.RFC3339), e.Reason)
			continue
		}
		seen[name] = true
		out = append(out, t)
	}
	return out
}
