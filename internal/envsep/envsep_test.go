package envsep

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseTier(t *testing.T) {
	cases := map[string]Tier{"": TierProd, "prod": TierProd, "PROD": TierProd, "staging": TierStaging, " Backtest ": TierBacktest}
	for in, want := range cases {
		got, err := ParseTier(in)
		if err != nil || got != want {
			t.Fatalf("ParseTier(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseTier("dev"); !errors.Is(err, ErrInvalidTier) {
		t.Fatalf("ParseTier(dev) err=%v", err)
	}
}

func TestValidateLaneID(t *testing.T) {
	for _, ok := range []string{"lane-backtestenv1103", "a", "A.b_c-1"} {
		if err := ValidateLaneID(ok); err != nil {
			t.Fatalf("ValidateLaneID(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "../x", "a/b", ".hidden", "has space", strings.Repeat("x", 129), "a..b"} {
		if err := ValidateLaneID(bad); !errors.Is(err, ErrInvalidLaneID) {
			t.Fatalf("ValidateLaneID(%q) err=%v", bad, err)
		}
	}
}

func TestWorkspaceIsolation(t *testing.T) {
	p := DefaultPolicy().Normalize()
	lane := "lane-backtestenv1103"
	if err := p.ValidateWorkspace(TierBacktest, "/work/backtest/"+lane+"/repo", lane); err != nil {
		t.Fatalf("valid backtest workspace rejected: %v", err)
	}
	// Backtest must stay under the dedicated root and under its own lane segment.
	for _, bad := range []string{
		"/work/x",
		"/work/backtest",
		"/work/backtest/other-lane/repo",
		"/work/backtest/" + lane + "/../other/repo",
		"relative/path",
		"/",
	} {
		if err := p.ValidateWorkspace(TierBacktest, bad, lane); err == nil {
			t.Fatalf("backtest workspace %q accepted", bad)
		}
	}
	// Missing/invalid lane id fails closed.
	if err := p.ValidateWorkspace(TierBacktest, "/work/backtest/x/repo", ""); !errors.Is(err, ErrInvalidLaneID) {
		t.Fatalf("missing lane id err=%v", err)
	}
	// Prod/staging must not reuse backtest workspaces.
	if err := p.ValidateWorkspace(TierProd, "/work/backtest/"+lane+"/repo", lane); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("prod in backtest root err=%v", err)
	}
	if err := p.ValidateWorkspace(TierProd, "/work/bridge-lane-backtestenv1103", lane); err != nil {
		t.Fatalf("prod workspace rejected: %v", err)
	}
	if err := p.ValidateWorkspace(TierStaging, "/work/backtest", lane); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("staging at backtest root err=%v", err)
	}
}

func TestWorkspaceSymlinkEscapeRejected(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "backtest")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	lane := "lane-symlink"
	if err := os.Symlink(outside, filepath.Join(root, lane)); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	p := DefaultPolicy()
	p.BacktestRoot = root
	if err := p.ValidateWorkspace(TierBacktest, filepath.Join(root, lane, "repo"), lane); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("symlink escape err=%v", err)
	}
}

func TestBacktestWorkspaceAndTmp(t *testing.T) {
	p := DefaultPolicy().Normalize()
	lane := "lane-x"
	ws, err := p.BacktestWorkspace(lane, "repo")
	if err != nil || ws != "/work/backtest/lane-x/repo" {
		t.Fatalf("BacktestWorkspace = %q, %v", ws, err)
	}
	if _, err := p.BacktestWorkspace(lane, "../escape"); err == nil {
		t.Fatal("suffix traversal accepted")
	}
	tmp, err := p.SessionTmpDir(TierBacktest, lane)
	if err != nil || tmp != "/tmp/lane-lane-x" {
		t.Fatalf("SessionTmpDir = %q, %v", tmp, err)
	}
	if tmp, err := p.SessionTmpDir(TierProd, lane); err != nil || tmp != "" {
		t.Fatalf("prod SessionTmpDir = %q, %v", tmp, err)
	}
}

func TestLimitsFor(t *testing.T) {
	p := DefaultPolicy().Normalize()
	got, err := p.LimitsFor(TierBacktest, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if got.MaxMemMB != 0 || got.MaxCPUPct != 0 || got.MaxDiskMB != 0 || got.MaxRuntimeS != 0 {
		t.Fatalf("default backtest limits should be unlimited: %+v", got)
	}
	got, err = p.LimitsFor(TierBacktest, Limits{MaxMemMB: 512, MaxCPUPct: 25, MaxDiskMB: 1024, MaxRuntimeS: 60})
	if err != nil || got.MaxMemMB != 512 || got.MaxCPUPct != 25 || got.MaxDiskMB != 1024 || got.MaxRuntimeS != 60 {
		t.Fatalf("custom backtest limits = %+v, %v", got, err)
	}
	// 显式设置的帽仍生效；默认不限时仅拒绝负值。
	capPol := Policy{BacktestMaxMemMB: 1024, BacktestMaxCPUPct: 50, BacktestMaxDiskMB: 8192, BacktestMaxRuntimeS: 7200}.Normalize()
	if _, err := capPol.LimitsFor(TierBacktest, Limits{MaxMemMB: 2048}); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("over-cap mem err=%v", err)
	}
	if _, err := capPol.LimitsFor(TierBacktest, Limits{MaxCPUPct: 75}); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("over-cap cpu err=%v", err)
	}
	if _, err := p.LimitsFor(TierBacktest, Limits{MaxMemMB: -1}); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("negative limit err=%v", err)
	}
	if got, err := p.LimitsFor(TierProd, Limits{MaxMemMB: 99999}); err != nil || got.MaxMemMB != 99999 {
		t.Fatalf("prod limits changed: %+v, %v", got, err)
	}
}

func TestPolicyFromEnv(t *testing.T) {
	t.Setenv("BRIDGE_BACKTEST_ROOT", "/tmp/bt-root")
	t.Setenv("BRIDGE_BACKTEST_MAX_MEM_MB", "256")
	t.Setenv("BRIDGE_BACKTEST_MAX_CPU_PCT", "200")   // invalid -> default
	t.Setenv("BRIDGE_BACKTEST_TMP_ROOT", "relative") // invalid -> default
	p := PolicyFromEnv()
	if p.BacktestRoot != "/tmp/bt-root" || p.BacktestMaxMemMB != 256 || p.BacktestMaxCPUPct != DefaultBacktestMaxCPUPct || p.TmpRoot != DefaultTmpRoot {
		t.Fatalf("PolicyFromEnv = %+v", p)
	}
}

func TestTaskClassAlignment(t *testing.T) {
	// Names and semantics are owned by fix/backtest-check-gate-post-20261216
	// (b3b9a22); envsep only aligns the environment tier.
	for _, tc := range []string{"backtest.check", "backtest.gate", "backtest.post", " backtest.gate "} {
		got, ok := TierForTaskClass(tc)
		if !ok || got != TierBacktest {
			t.Fatalf("TierForTaskClass(%q) = %q, %v", tc, got, ok)
		}
	}
	for _, tc := range []string{"", "check", "backtest.other", "prod.check"} {
		if got, ok := TierForTaskClass(tc); ok || got != "" {
			t.Fatalf("TierForTaskClass(%q) unexpectedly mapped to %q", tc, got)
		}
	}
	// Empty env_tier defaults to backtest for aligned task classes.
	if got, err := ResolveTier("", "backtest.gate"); err != nil || got != TierBacktest {
		t.Fatalf("ResolveTier(empty, backtest.gate) = %q, %v", got, err)
	}
	// Explicit matching tier is accepted; conflicting tier fails closed.
	if got, err := ResolveTier("backtest", "backtest.check"); err != nil || got != TierBacktest {
		t.Fatalf("ResolveTier(backtest, backtest.check) = %q, %v", got, err)
	}
	for _, tier := range []string{"prod", "staging"} {
		if _, err := ResolveTier(tier, "backtest.post"); !errors.Is(err, ErrInvalidTier) {
			t.Fatalf("ResolveTier(%s, backtest.post) err=%v", tier, err)
		}
	}
	// Unrelated task classes keep normal tier behavior.
	if got, err := ResolveTier("", "lane.regular"); err != nil || got != TierProd {
		t.Fatalf("ResolveTier(empty, lane.regular) = %q, %v", got, err)
	}
	if got, err := ResolveTier("staging", "lane.regular"); err != nil || got != TierStaging {
		t.Fatalf("ResolveTier(staging, lane.regular) = %q, %v", got, err)
	}
}
