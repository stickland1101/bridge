// Package envsep defines execution environment tiers and the isolation rules
// that keep backtest work away from production lane slots, shared workspaces,
// temporary directories, and unbounded resource use.
//
// Phase 1 scope: tier parsing, workspace/session-tmp validation, and resource
// limit clamping. Scheduling/dispatch integration lives in lanequeue/router.
package envsep

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Tier is an execution environment class.
type Tier string

const (
	// TierProd is the default production lane environment. It uses the shared
	// lane queue quota and production backends.
	TierProd Tier = "prod"
	// TierStaging is pre-production. It is isolated from backtest workspaces
	// and uses staging-tagged backends.
	TierStaging Tier = "staging"
	// TierBacktest is disposable verification/benchmark work. It has its own
	// queue quota, its own backend pool, a dedicated workspace root, a
	// per-lane temp directory, and hard resource caps.
	TierBacktest Tier = "backtest"
)

var (
	ErrInvalidTier   = errors.New("envsep: invalid environment tier")
	ErrInvalidLaneID = errors.New("envsep: invalid lane id")
	ErrWorkspace     = errors.New("envsep: workspace violates tier isolation")
	ErrLimitExceeded = errors.New("envsep: resource limit exceeded")
)

var laneIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ParseTier normalizes a tier name. Empty defaults to prod for backward
// compatibility with existing tickets and backends.json entries.
func ParseTier(s string) (Tier, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", string(TierProd):
		return TierProd, nil
	case string(TierStaging):
		return TierStaging, nil
	case string(TierBacktest):
		return TierBacktest, nil
	default:
		return "", fmt.Errorf("%w: %q (want prod|staging|backtest)", ErrInvalidTier, s)
	}
}

// NormalizeTier returns the canonical tier string; invalid/empty falls back to
// prod. Callers that must reject invalid input use ParseTier.
func NormalizeTier(s string) string {
	t, err := ParseTier(s)
	if err != nil {
		return string(TierProd)
	}
	return string(t)
}

// Backtest task-class names are owned by fix/backtest-check-gate-post-20261216
// (b3b9a22, internal/backtest). envsep only maps these opaque lane-queue
// metadata strings to the backtest environment tier; it does not redefine the
// check/gate/post semantics, stages, blocking rules, candidate tree, or
// dependency/lease model.
const (
	backtestTaskClassCheck = "backtest.check"
	backtestTaskClassGate  = "backtest.gate"
	backtestTaskClassPost  = "backtest.post"
)

// TierForTaskClass maps the aligned check/gate/post task classes to the
// backtest environment tier. Unrecognised task classes are left to the
// subsystem that owns them.
func TierForTaskClass(taskClass string) (Tier, bool) {
	switch strings.TrimSpace(taskClass) {
	case backtestTaskClassCheck, backtestTaskClassGate, backtestTaskClassPost:
		return TierBacktest, true
	default:
		return "", false
	}
}

// ResolveTier resolves env_tier with optional task_class alignment. When
// env_tier is empty and task_class is one of the aligned backtest classes,
// the request defaults to the backtest tier. An explicit tier that conflicts
// with a backtest task class is rejected fail-closed.
func ResolveTier(envTier, taskClass string) (Tier, error) {
	t, err := ParseTier(envTier)
	if err != nil {
		return "", err
	}
	want, ok := TierForTaskClass(taskClass)
	if !ok {
		return t, nil
	}
	if strings.TrimSpace(envTier) == "" {
		return want, nil
	}
	if t != want {
		return "", fmt.Errorf("%w: task_class %q requires env_tier %s (got %s)",
			ErrInvalidTier, strings.TrimSpace(taskClass), want, t)
	}
	return t, nil
}

// ValidateLaneID checks the lane identifier used for workspace and /tmp
// isolation. It deliberately rejects path separators and "..".
func ValidateLaneID(laneID string) error {
	laneID = strings.TrimSpace(laneID)
	if !laneIDPattern.MatchString(laneID) || strings.Contains(laneID, "..") {
		return fmt.Errorf("%w: %q (allowed: [A-Za-z0-9][A-Za-z0-9._-]{0,127}, no '..')", ErrInvalidLaneID, laneID)
	}
	return nil
}

// Limits are the effective hard caps handed to the execution endpoint.
type Limits struct {
	MaxMemMB    int64 `json:"max_mem_mb,omitempty"`
	MaxCPUPct   int   `json:"max_cpu_pct,omitempty"`
	MaxDiskMB   int64 `json:"max_disk_mb,omitempty"`
	MaxRuntimeS int   `json:"max_runtime_s,omitempty"`
}

// Policy controls environment separation defaults. Zero values normalize to
// the conservative defaults below.
type Policy struct {
	// BacktestRoot is the only directory tree backtest workspaces may live in.
	BacktestRoot string `json:"backtest_root"`
	// TmpRoot is the parent of per-lane /tmp/lane-<lane_id> directories.
	TmpRoot string `json:"tmp_root"`
	// Backtest resource caps. A zero request is clamped to the cap; a request
	// above the cap is rejected fail-closed.
	BacktestMaxMemMB    int64 `json:"backtest_max_mem_mb"`
	BacktestMaxCPUPct   int   `json:"backtest_max_cpu_pct"`
	BacktestMaxDiskMB   int64 `json:"backtest_max_disk_mb"`
	BacktestMaxRuntimeS int   `json:"backtest_max_runtime_s"`
}

const (
	DefaultBacktestRoot = "/work/backtest"
	DefaultTmpRoot      = "/tmp"
	// 0 表示默认不设自设资源帽，由真实执行失败/资源遥测驱动。
	DefaultBacktestMaxMemMB   = 0
	DefaultBacktestMaxCPUPct  = 0
	DefaultBacktestMaxDiskMB  = 0
	DefaultBacktestMaxRuntime = 0
)

// DefaultPolicy returns the safe defaults for phase 1.
func DefaultPolicy() Policy {
	return Policy{
		BacktestRoot:        DefaultBacktestRoot,
		TmpRoot:             DefaultTmpRoot,
		BacktestMaxMemMB:    DefaultBacktestMaxMemMB,
		BacktestMaxCPUPct:   DefaultBacktestMaxCPUPct,
		BacktestMaxDiskMB:   DefaultBacktestMaxDiskMB,
		BacktestMaxRuntimeS: DefaultBacktestMaxRuntime,
	}
}

// Normalize fills missing/invalid fields with defaults and cleans roots.
func (p Policy) Normalize() Policy {
	def := DefaultPolicy()
	if strings.TrimSpace(p.BacktestRoot) == "" {
		p.BacktestRoot = def.BacktestRoot
	}
	p.BacktestRoot = filepath.Clean(p.BacktestRoot)
	if !filepath.IsAbs(p.BacktestRoot) {
		p.BacktestRoot = def.BacktestRoot
	}
	if strings.TrimSpace(p.TmpRoot) == "" {
		p.TmpRoot = def.TmpRoot
	}
	p.TmpRoot = filepath.Clean(p.TmpRoot)
	if !filepath.IsAbs(p.TmpRoot) {
		p.TmpRoot = def.TmpRoot
	}
	if p.BacktestMaxMemMB < 0 {
		p.BacktestMaxMemMB = def.BacktestMaxMemMB
	}
	if p.BacktestMaxCPUPct < 0 || p.BacktestMaxCPUPct > 100 {
		p.BacktestMaxCPUPct = def.BacktestMaxCPUPct
	}
	if p.BacktestMaxDiskMB < 0 {
		p.BacktestMaxDiskMB = def.BacktestMaxDiskMB
	}
	if p.BacktestMaxRuntimeS < 0 {
		p.BacktestMaxRuntimeS = def.BacktestMaxRuntimeS
	}
	return p
}

// PolicyFromEnv reads optional overrides from BRIDGE_BACKTEST_* variables.
// Invalid or out-of-range values fall back to defaults (never looser).
func PolicyFromEnv() Policy {
	p := DefaultPolicy()
	if v := strings.TrimSpace(os.Getenv("BRIDGE_BACKTEST_ROOT")); v != "" && filepath.IsAbs(v) {
		p.BacktestRoot = filepath.Clean(v)
	}
	if v := strings.TrimSpace(os.Getenv("BRIDGE_BACKTEST_TMP_ROOT")); v != "" && filepath.IsAbs(v) {
		p.TmpRoot = filepath.Clean(v)
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("BRIDGE_BACKTEST_MAX_MEM_MB")), 10, 64); err == nil && n > 0 {
		p.BacktestMaxMemMB = n
	}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("BRIDGE_BACKTEST_MAX_CPU_PCT"))); err == nil && n > 0 && n <= 100 {
		p.BacktestMaxCPUPct = n
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("BRIDGE_BACKTEST_MAX_DISK_MB")), 10, 64); err == nil && n > 0 {
		p.BacktestMaxDiskMB = n
	}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("BRIDGE_BACKTEST_MAX_RUNTIME_S"))); err == nil && n > 0 {
		p.BacktestMaxRuntimeS = n
	}
	return p.Normalize()
}

func withinRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// ValidateWorkspace enforces workspace isolation:
//   - workingDir must be an absolute, clean path;
//   - prod/staging must not live under the backtest root;
//   - backtest must live under BacktestRoot AND include laneID as a path
//     segment, so two lanes can never share or overwrite one workspace.
//
// When the path or root already exists, symlink escapes are also rejected.
func (p Policy) ValidateWorkspace(tier Tier, workingDir, laneID string) error {
	p = p.Normalize()
	workingDir = strings.TrimSpace(workingDir)
	if workingDir == "" || !filepath.IsAbs(workingDir) {
		return fmt.Errorf("%w: working_dir must be absolute: %q", ErrWorkspace, workingDir)
	}
	clean := filepath.Clean(workingDir)
	if clean == string(filepath.Separator) {
		return fmt.Errorf("%w: refusing root directory %q", ErrWorkspace, clean)
	}
	root := filepath.Clean(p.BacktestRoot)
	if tier == TierBacktest {
		if err := ValidateLaneID(laneID); err != nil {
			return err
		}
		if !withinRoot(root, clean) {
			return fmt.Errorf("%w: backtest workspace %q must be under %q", ErrWorkspace, clean, root)
		}
		rel, _ := filepath.Rel(root, clean)
		segment := strings.Split(filepath.ToSlash(rel), "/")[0]
		if segment != laneID {
			return fmt.Errorf("%w: backtest workspace %q must be under %q (lane %q)", ErrWorkspace, clean, filepath.Join(root, laneID), laneID)
		}
		if err := checkSymlinkEscape(root, clean); err != nil {
			return err
		}
		return nil
	}
	// prod / staging must never reuse a backtest workspace.
	if withinRoot(root, clean) || clean == root {
		return fmt.Errorf("%w: %s workspace %q must not be inside backtest root %q", ErrWorkspace, tier, clean, root)
	}
	return nil
}

// checkSymlinkEscape resolves existing root/path and re-checks containment.
// Non-existent paths are allowed (workspace may be created at dispatch time).
func checkSymlinkEscape(root, path string) error {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil // root not created yet; lexical check already passed
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		// Path may not exist yet: resolve the deepest existing ancestor.
		anc := path
		for {
			parent := filepath.Dir(anc)
			if parent == anc {
				return nil
			}
			anc = parent
			if rp, e := filepath.EvalSymlinks(anc); e == nil {
				rest, rerr := filepath.Rel(anc, path)
				if rerr != nil {
					return fmt.Errorf("%w: cannot resolve workspace %q", ErrWorkspace, path)
				}
				realPath = filepath.Join(rp, rest)
				break
			}
		}
	}
	if !withinRoot(realRoot, realPath) {
		return fmt.Errorf("%w: workspace %q escapes backtest root %q via symlink", ErrWorkspace, path, root)
	}
	return nil
}

// BacktestWorkspace returns the canonical isolated workspace path for a lane.
func (p Policy) BacktestWorkspace(laneID, suffix string) (string, error) {
	p = p.Normalize()
	if err := ValidateLaneID(laneID); err != nil {
		return "", err
	}
	base := filepath.Join(p.BacktestRoot, laneID)
	suffix = strings.TrimSpace(suffix)
	if suffix == "" {
		return base, nil
	}
	if filepath.IsAbs(suffix) || strings.Contains(suffix, "..") {
		return "", fmt.Errorf("%w: invalid workspace suffix %q", ErrWorkspace, suffix)
	}
	return filepath.Join(base, suffix), nil
}

// SessionTmpDir returns the session-private temp directory. Backtest lanes
// always get /tmp/lane-<lane_id>; prod/staging return "" (no override) so
// existing behavior is unchanged.
func (p Policy) SessionTmpDir(tier Tier, laneID string) (string, error) {
	if tier != TierBacktest {
		return "", nil
	}
	p = p.Normalize()
	if err := ValidateLaneID(laneID); err != nil {
		return "", err
	}
	return filepath.Join(p.TmpRoot, "lane-"+laneID), nil
}

// LimitsFor resolves effective resource limits for a tier. Prod/staging have
// no phase-1 caps; backtest clamps zero values to the cap and rejects requests
// that exceed a cap (fail-closed instead of silently under-declaring).
func (p Policy) LimitsFor(tier Tier, requested Limits) (Limits, error) {
	if tier != TierBacktest {
		return requested, nil
	}
	p = p.Normalize()
	cap := Limits{
		MaxMemMB:    p.BacktestMaxMemMB,
		MaxCPUPct:   p.BacktestMaxCPUPct,
		MaxDiskMB:   p.BacktestMaxDiskMB,
		MaxRuntimeS: p.BacktestMaxRuntimeS,
	}
	out := requested
	check := func(name string, req, hard int64) (int64, error) {
		if req < 0 {
			return 0, fmt.Errorf("%w: %s must be >= 0", ErrLimitExceeded, name)
		}
		if hard <= 0 {
			return req, nil
		}
		if req == 0 {
			return hard, nil
		}
		if req > hard {
			return 0, fmt.Errorf("%w: %s=%d exceeds backtest cap %d", ErrLimitExceeded, name, req, hard)
		}
		return req, nil
	}
	var err error
	if out.MaxMemMB, err = check("max_mem_mb", requested.MaxMemMB, cap.MaxMemMB); err != nil {
		return Limits{}, err
	}
	cpu, err := check("max_cpu_pct", int64(requested.MaxCPUPct), int64(cap.MaxCPUPct))
	if err != nil {
		return Limits{}, err
	}
	out.MaxCPUPct = int(cpu)
	if out.MaxDiskMB, err = check("max_disk_mb", requested.MaxDiskMB, cap.MaxDiskMB); err != nil {
		return Limits{}, err
	}
	rt, err := check("max_runtime_s", int64(requested.MaxRuntimeS), int64(cap.MaxRuntimeS))
	if err != nil {
		return Limits{}, err
	}
	out.MaxRuntimeS = int(rt)
	return out, nil
}
