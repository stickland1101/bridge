package capinv_test

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/backtest"
	"github.com/stickland1101/bridge/internal/capinv"
	"github.com/stickland1101/bridge/internal/channelhealth"
	"github.com/stickland1101/bridge/internal/config"
	"github.com/stickland1101/bridge/internal/dash"
	"github.com/stickland1101/bridge/internal/dynconc"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/mailbox"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/server"
)

// 0 = unlimited is the bridge default. This test walks the shipped default
// structs named by the no-cap campaign (policy / declaredMax / dynconc /
// lanequeue / profile) and fails on any positive cap-like field that is not
// registered with an explicit source.
func TestDefaultConcurrencyCaps(t *testing.T) {
	cases := []struct {
		area string
		v    any
	}{
		{"lanequeue", lanequeue.DefaultSlotPolicy()},
		{"dynconc", dynconc.DefaultPolicy()},
		{"sched.policy", sched.DefaultPolicy()},
		{"sched.memprofile", sched.MemProfilePolicy{}},
		{"config", config.Config{}},
		{"executor.policy", executor.Policy{}},
		{"executor.bootstrap", executor.Bootstrap{}},
		{"server.config", server.Config{}},
		{"dash.backend", dash.Backend{}},
		{"channelhealth.config", channelhealth.Config{}},
	}
	var bad []string
	for _, c := range cases {
		for _, r := range capinv.Residues(c.area, c.v) {
			if err := capinv.Check(r.Area, r.Path, r.Value); err != nil {
				bad = append(bad, err.Error())
			}
		}
	}
	if len(bad) > 0 {
		t.Fatalf("finite default caps (0 = unlimited; register a real source):\n  %s", strings.Join(bad, "\n  "))
	}
}

// concurrencyDefaultName matches Default* constants that bound concurrency,
// sessions, jobs, queue depth or connection slots. Time/byte safety bounds are
// deliberately out of this family.
var concurrencyDefaultName = regexp.MustCompile(`(?i)^[Dd]efault[A-Za-z0-9_]*(max|hardmax)[A-Za-z0-9_]*(depth|sessions|jobs|slots|concurrent|conns|inflight|capacity)$`)

// TestDefaultConcurrencyCapConstants is the whole-repo source scan: a new
// finite Default*Max* concurrency constant must not appear without being 0.
func TestDefaultConcurrencyCapConstants(t *testing.T) {
	root := repoRoot(t)
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		rel, _ := filepath.Rel(root, path)
		ast.Inspect(f, func(n ast.Node) bool {
			gd, ok := n.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				return true
			}
			for _, sp := range gd.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) || !concurrencyDefaultName.MatchString(name.Name) {
						continue
					}
					if isZeroLiteral(vs.Values[i]) {
						continue
					}
					bad = append(bad, fmt.Sprintf("%s: %s = %s", rel, name.Name, exprText(vs.Values[i])))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("finite Default* concurrency caps in source (0 = unlimited):\n  %s", strings.Join(bad, "\n  "))
	}
}

func isZeroLiteral(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == "0"
}

func exprText(e ast.Expr) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, token.NewFileSet(), e); err != nil {
		return fmt.Sprintf("%T", e)
	}
	return b.String()
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// TestRegisteredCapsMatchCode pins registry values to the code so a silent
// drift fails here instead of in production.
func TestRegisteredCapsMatchCode(t *testing.T) {
	dp := dynconc.DefaultPolicy()
	checks := []struct {
		area, name string
		value      int
	}{
		{"dynconc", "Policy.SubqLimit", dp.SubqLimit},
		{"dynconc", "Policy.DS2Limit", dp.DS2Limit},
		{"lanequeue", "DefaultMaxAttempts", lanequeue.DefaultMaxAttempts},
	}
	for _, c := range checks {
		if err := capinv.Check(c.area, c.name, c.value); err != nil {
			t.Error(err)
		}
	}
	for _, e := range capinv.Registry {
		if e.Value <= 0 || strings.TrimSpace(e.Source) == "" {
			t.Errorf("registry entry %s.%s must have a positive value and a source: %+v", e.Area, e.Name, e)
		}
	}
}

func TestDefaultCapsAreUnlimited(t *testing.T) {
	if got := relay.DefaultMaxConns; got != 0 {
		t.Errorf("relay.DefaultMaxConns=%d, want 0", got)
	}
	if got := config.DefaultSessionMaxCeiling; got != 0 {
		t.Errorf("config.DefaultSessionMaxCeiling=%d, want 0", got)
	}
	if got := backtest.DefaultActionCacheMaxEntries; got != 0 {
		t.Errorf("backtest.DefaultActionCacheMaxEntries=%d, want 0", got)
	}
	if got := mailbox.DefaultPollLimit; got != 0 {
		t.Errorf("mailbox.DefaultPollLimit=%d, want 0", got)
	}
	if got := mailbox.DefaultMaxAttempts; got != 0 {
		t.Errorf("mailbox.DefaultMaxAttempts=%d, want 0", got)
	}
	if got := mailbox.DefaultMaxPendingPerLane; got != 0 {
		t.Errorf("mailbox.DefaultMaxPendingPerLane=%d, want 0", got)
	}
	if got := channelhealth.DefaultStableInFlightMax; got != 0 {
		t.Errorf("channelhealth.DefaultStableInFlightMax=%d, want 0", got)
	}
	if got := channelhealth.DefaultStableHardCap; got != 0 {
		t.Errorf("channelhealth.DefaultStableHardCap=%d, want 0", got)
	}
}

// TestZeroMeansUnlimitedExplicitCapPreserved covers both halves of the
// contract: no default truncation, but an explicit user/measured cap still wins.
func TestZeroMeansUnlimitedExplicitCapPreserved(t *testing.T) {
	if got := (lanequeue.SlotPolicy{Desired: 25}).Effective(); got != 25 {
		t.Errorf("lanequeue desired 25 effective=%d, want 25 with no hard max", got)
	}
	if got := (lanequeue.SlotPolicy{Desired: 25, HardMax: 20}).Effective(); got != 20 {
		t.Errorf("lanequeue explicit hard max 20 effective=%d, want 20", got)
	}

	pol := dynconc.DefaultPolicy()
	if pol.HardMax != 0 || pol.UserMax != 0 {
		t.Fatalf("dynconc default hard/user max = %d/%d, want 0/0", pol.HardMax, pol.UserMax)
	}
	if got := pol.Clamp(30); got != 30 {
		t.Errorf("dynconc clamp(30)=%d, want 30 with no cap", got)
	}
	if got := (dynconc.Policy{HardMax: 20}).Clamp(30); got != 20 {
		t.Errorf("dynconc explicit hard max clamp(30)=%d, want 20", got)
	}
	if got := (dynconc.Policy{UserMax: 22}).Clamp(30); got != 22 {
		t.Errorf("dynconc explicit user max clamp(30)=%d, want 22", got)
	}

	dir := t.TempDir()
	st, err := lanequeue.Open(lanequeue.Options{
		Path: filepath.Join(dir, "q.db"), MaxDepth: 600,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	})
	if err != nil {
		t.Fatalf("default hard max rejected explicit max_depth 600: %v", err)
	}
	st.Close()
	if _, err := lanequeue.Open(lanequeue.Options{
		Path: filepath.Join(dir, "q2.db"), MaxDepth: 601, HardMaxDepth: 600,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	}); !errors.Is(err, lanequeue.ErrInvalid) {
		t.Fatalf("explicit hard max 600 with max_depth 601 err=%v, want ErrInvalid", err)
	}
	if _, err := lanequeue.Open(lanequeue.Options{
		Path: filepath.Join(dir, "q3.db"), MaxBacktestDepth: 65, HardMaxBacktestDepth: 64,
		LedgerPath: filepath.Join(dir, "dispatches.jsonl"),
	}); !errors.Is(err, lanequeue.ErrInvalid) {
		t.Fatalf("explicit backtest hard max 64 with depth 65 err=%v, want ErrInvalid", err)
	}
}
