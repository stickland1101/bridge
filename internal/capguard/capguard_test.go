package capguard

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/dynconc"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/sched"
)

// repoRoot locates the repository root relative to this file
// (internal/capguard/), so the guard works from any cwd and in any
// worktree without network or environment setup.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed; cannot locate repo root")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// TestRegistryDefaultsZero is the semantic registry: every
// bridge-invented concurrency/capacity ceiling, asserted at its
// default-construction API, must be 0 (unlimited). Water marks
// (Baseline/Min/Target/Desired) and external measured limits
// (SubqLimit/DS2Limit) are intentionally absent; see capguard.go.
func TestRegistryDefaultsZero(t *testing.T) {
	dyn := dynconc.DefaultPolicy()
	slot := lanequeue.DefaultSlotPolicy()
	sp := sched.DefaultPolicy()

	dynamicCapacity := int64(0)
	if sp.Dynamic != nil {
		dynamicCapacity = int64(sp.Dynamic.Capacity)
	}

	cases := []struct {
		name string
		got  int64
	}{
		{"dynconc.DefaultPolicy.HardMax", int64(dyn.HardMax)},
		{"dynconc.DefaultPolicy.UserMax", int64(dyn.UserMax)},
		{"lanequeue.DefaultSlotPolicy.HardMax", int64(slot.HardMax)},
		{"lanequeue.DefaultHardMaxSlots", int64(lanequeue.DefaultHardMaxSlots)},
		{"sched.DefaultPolicy.Local.MaxLocalCLI", int64(sp.Local.MaxLocalCLI)},
		{"sched.DefaultPolicy.Local.MaxLocalMB", sp.Local.MaxLocalMB},
		{"sched.DefaultPolicy.Local.MaxLocalAdapters", int64(sp.Local.MaxLocalAdapters)},
		{"sched.DefaultPolicy.Dynamic.Capacity", dynamicCapacity},
		{"sched.DefaultPolicy.Colab.ReserveSlots", int64(sp.Colab.ReserveSlots)},
		{"sched.DefaultPolicy.Kaggle.ReserveSlots", int64(sp.Kaggle.ReserveSlots)},
		{"sched.DefaultPolicy.ModelScope.ReserveSlots", int64(sp.ModelScope.ReserveSlots)},
		{"relay.DefaultMaxConns", int64(relay.DefaultMaxConns)},
	}
	for _, c := range cases {
		if c.got != 0 {
			t.Errorf("%s = %d, want 0 (0 = unlimited; a positive default is a self-imposed finite cap)", c.name, c.got)
		}
	}
	if sp.Local.MaxLocalCPUCores != 0 {
		t.Errorf("sched.DefaultPolicy.Local.MaxLocalCPUCores = %v, want 0 (0 = unlimited)", sp.Local.MaxLocalCPUCores)
	}

	// Executor onboard with zero-value options must produce an
	// unlimited policy: max_concurrent=0 and sessions.max=0.
	plan, err := executor.PlanOnboard(executor.OnboardOptions{Provider: "capguard", Name: "capguard-probe"}, nil)
	if err != nil {
		t.Fatalf("executor.PlanOnboard zero-value options: %v", err)
	}
	if plan.Policy.MaxConcurrent != 0 {
		t.Errorf("executor onboard zero-value Policy.MaxConcurrent = %d, want 0 (0 = unlimited)", plan.Policy.MaxConcurrent)
	}
	if plan.Policy.Sessions.Max != 0 {
		t.Errorf("executor onboard zero-value Policy.Sessions.Max = %d, want 0 (0 = unlimited)", plan.Policy.Sessions.Max)
	}
}

// capacityFlagName matches flag names that declare a concurrency /
// capacity ceiling. sync-max-mb is included: a baked-in workspace
// size ceiling blocks spawns exactly like a session cap did.
var capacityFlagName = regexp.MustCompile(`^(max-(jobs|sessions|concurrent|conns|batch)|cap|sync-max-mb)$`)

// TestFlagDefaultsZero AST-scans cmd/ and internal/ (non-test .go)
// for flag definitions of capacity flags and requires the default to
// be the literal 0. A non-literal default expression is also red:
// it forces the author to either write an explicit 0 or add an
// allowlist entry whose semantic default the registry asserts.
// A non-literal flag name with a non-zero literal default is red
// too (flagExprAllowlist): it cannot be classified as non-capacity,
// so it must not smuggle a baked-in ceiling past the name scan.
func TestFlagDefaultsZero(t *testing.T) {
	root := repoRoot(t)
	allowed := map[string]bool{}
	for _, e := range flagAllowlist {
		allowed[e.File+"\x00"+e.Flag] = true
	}
	allowedExpr := map[string]bool{}
	for _, e := range flagExprAllowlist {
		allowedExpr[e.File+"\x00"+e.NameExpr] = true
	}

	fset := token.NewFileSet()
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				t.Errorf("parse %s: %v", rel, perr)
				return nil
			}
			for _, v := range scanFlagDefaults(fset, rel, f, allowed, allowedExpr) {
				t.Error(v)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}

var (
	bridgeMaxAssign  = regexp.MustCompile(`\b(BRIDGE_MAX_[A-Z_]+)=([1-9][0-9]*)`)
	maxConcurrentSet = regexp.MustCompile(`\bmax_concurrent\s*[:=]\s*([1-9][0-9]*)`)
)

// TestDeployTemplatesZero scans deploy templates (*.example and
// entrypoint/install scripts) for baked-in positive capacity values.
// scripts/acceptance-* fixtures are out of scope by construction
// (only deploy/ is walked); see capguard.go for the allowlists.
func TestDeployTemplatesZero(t *testing.T) {
	root := repoRoot(t)
	allowedVars := map[string]bool{}
	for _, e := range templateVarAllowlist {
		allowedVars[e.Var] = true
	}
	allowedPaths := map[string]bool{}
	for _, e := range templatePathAllowlist {
		allowedPaths[e.Path] = true
	}

	err := filepath.WalkDir(filepath.Join(root, "deploy"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		base := d.Name()
		isTemplate := strings.HasSuffix(base, ".example") ||
			strings.Contains(base, "entrypoint") ||
			(strings.HasPrefix(base, "install") && strings.HasSuffix(base, ".sh"))
		if !isTemplate {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if allowedPaths[rel] {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Errorf("read %s: %v", rel, rerr)
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, m := range bridgeMaxAssign.FindAllStringSubmatch(line, -1) {
				if allowedVars[m[1]] {
					continue
				}
				t.Errorf("%s:%d: %s=%s in deploy template, want 0 (0 = unlimited)", rel, i+1, m[1], m[2])
			}
			for _, m := range maxConcurrentSet.FindAllStringSubmatch(line, -1) {
				t.Errorf("%s:%d: max_concurrent=%s in deploy template, want 0 (0 = unlimited)", rel, i+1, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk deploy: %v", err)
	}
}

// TestDashDevConcDefaultZero pins the dash enroll form's concurrency
// input: its shipped default value must be 0 (unlimited). This is
// the injection point that motivated capguard: value="2" silently
// capped every executor enrolled through the UI at 2.
func TestDashDevConcDefaultZero(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "internal", "dash", "page.html"))
	if err != nil {
		t.Fatalf("read internal/dash/page.html: %v", err)
	}
	src := string(data)
	idx := strings.Index(src, `id="devConc"`)
	if idx < 0 {
		t.Fatal(`internal/dash/page.html: devConc input not found (id="devConc"); if the enroll form moved, update capguard to scan its new home`)
	}
	// The input tag spans from the '<input' before devConc to the
	// next '>'; attribute order inside the tag is not assumed.
	start := strings.LastIndex(src[:idx], "<input")
	end := strings.Index(src[idx:], ">")
	if start < 0 || end < 0 {
		t.Fatal("internal/dash/page.html: cannot delimit devConc input tag")
	}
	tag := src[start : idx+end+1]
	m := regexp.MustCompile(`\bvalue="([0-9]+)"`).FindStringSubmatch(tag)
	if m == nil {
		t.Fatalf("internal/dash/page.html: devConc input has no numeric value attribute: %s", tag)
	}
	if m[1] != "0" {
		t.Errorf("internal/dash/page.html: devConc=%s, want devConc=0 (0 = unlimited; a positive shipped default caps every UI-enrolled executor)", m[1])
	}
}

func TestDeployConfigZero(t *testing.T) {
	violations, err := ScanDeployConfig(repoRoot(t))
	if err != nil {
		t.Fatalf("ScanDeployConfig: %v", err)
	}
	for _, v := range violations {
		t.Error(v)
	}
}

// TestScanDeployConfigFixtures proves the scan actually bites on each
// config surface (compose, unit, env, extensionless env), and stays
// green for zero / variable-only / allowlisted values. Fixtures live in
// t.TempDir so no real cap ever sits in the shipped deploy/ tree.
func TestScanDeployConfigFixtures(t *testing.T) {
	write := func(t *testing.T, root, rel, content string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(t *testing.T, root string) []string {
		t.Helper()
		v, err := ScanDeployConfig(root)
		if err != nil {
			t.Fatalf("ScanDeployConfig: %v", err)
		}
		return v
	}

	red := []struct {
		name, rel, content, want string
	}{
		{"compose map", "deploy/compose.yml", "services:\n  bridge:\n    environment:\n      max_concurrent: 2\n", "max_concurrent=2"},
		{"compose list env", "deploy/docker/compose.control.yml", "environment:\n  - BRIDGE_MAX_SESSIONS=4\n", "BRIDGE_MAX_SESSIONS=4"},
		{"compose default expansion", "deploy/compose.yaml", "environment:\n  - BRIDGE_MAX_JOBS=${BRIDGE_MAX_JOBS:-3}\n", "BRIDGE_MAX_JOBS=3"},
		{"systemd Environment", "deploy/systemd/bridge.service", "[Service]\nEnvironment=MAX_SESSIONS=5\n", "MAX_SESSIONS=5"},
		{"systemd ExecStart flag", "deploy/systemd/bridge.service", "[Service]\nExecStart=/opt/bridge/bin/bridge -max-sessions 6\n", "-max-sessions 6"},
		{"env file", "deploy/bridge.env", "MAX_CONCURRENT=7\n", "MAX_CONCURRENT=7"},
		{"extensionless env", "deploy/bridge-env", "max_sessions=8\n", "max_sessions=8"},
		{"ceiling env", "deploy/bridge.env", "BRIDGE_SESSION_MAX_CEILING=4\n", "BRIDGE_SESSION_MAX_CEILING=4"},
		{"relay conns env", "deploy/bridge.env", "RELAY_MAX_CONNS=4\n", "RELAY_MAX_CONNS=4"},
		{"codeg conn compose default", "deploy/compose.yml", "environment:\n  CODEG_MCP_RELAY_MAX_CONN: \"${CODEG_MCP_RELAY_MAX_CONN:-4}\"\n", "CODEG_MCP_RELAY_MAX_CONN=4"},
		{"compose single-quoted", "deploy/compose.yml", "environment:\n  BRIDGE_MAX_SESSIONS: '4'\n", "BRIDGE_MAX_SESSIONS=4"},
		{"compose default no colon", "deploy/compose.yml", "environment:\n  - BRIDGE_MAX_SESSIONS=${BRIDGE_MAX_SESSIONS-4}\n", "BRIDGE_MAX_SESSIONS=4"},
		{"systemd flag equals", "deploy/systemd/bridge.service", "[Service]\nExecStart=/opt/bridge/bin/bridge -max-sessions=6\n", "-max-sessions 6"},
		{"systemd flag max-batch", "deploy/systemd/bridge.service", "[Service]\nExecStart=/opt/bridge/bin/bridge -max-batch 6\n", "-max-batch 6"},
		{"systemd flag session-max-ceiling", "deploy/systemd/bridge.service", "[Service]\nExecStart=/opt/bridge/bin/bridge -session-max-ceiling 6\n", "-session-max-ceiling 6"},
		{"json quoted key", "deploy/agent.json", "{\"max_concurrent\": 4}\n", "max_concurrent=4"},
		{"systemd drop-in conf", "deploy/systemd/bridge.service.d/10-cap.conf", "[Service]\nEnvironment=BRIDGE_MAX_SESSIONS=4\n", "BRIDGE_MAX_SESSIONS=4"},
		{"cron env", "deploy/cron/bridge.cron", "MAX_CONCURRENT=3\n", "MAX_CONCURRENT=3"},
	}
	for _, c := range red {
		t.Run("red/"+c.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, c.rel, c.content)
			v := scan(t, root)
			if len(v) != 1 || !strings.Contains(v[0], c.want) {
				t.Errorf("violations = %v, want exactly one containing %q", v, c.want)
			}
		})
	}

	green := []struct {
		name, rel, content string
	}{
		{"compose zero", "deploy/compose.yml", "environment:\n  max_concurrent: 0\n  - BRIDGE_MAX_SESSIONS=0\n"},
		{"compose var only", "deploy/compose.yml", "environment:\n  - BRIDGE_MAX_SESSIONS=${BRIDGE_MAX_SESSIONS}\n  - BRIDGE_MAX_JOBS=${BRIDGE_MAX_JOBS:-0}\n"},
		{"systemd var flag", "deploy/systemd/bridge.service", "[Service]\nExecStart=/opt/bridge/bin/bridge -max-sessions ${BRIDGE_MAX_SESSIONS}\n"},
		{"env zero", "deploy/bridge.env", "MAX_SESSIONS=0\nMAX_CONCURRENT=0\n"},
		{"allowlisted byte budget", "deploy/bridge.env", "BRIDGE_MAX_OUTPUT=8388608\n"},
		{"example owned by template scan", "deploy/bridge.env.example", "BRIDGE_MAX_SESSIONS=4\n"},
		{"ceiling and conn zero", "deploy/bridge.env", "BRIDGE_SESSION_MAX_CEILING=0\nRELAY_MAX_CONNS=0\n"},
		{"codeg conn default zero", "deploy/compose.yml", "environment:\n  CODEG_MCP_RELAY_MAX_CONN: \"${CODEG_MCP_RELAY_MAX_CONN:-0}\"\n"},
	}
	for _, c := range green {
		t.Run("green/"+c.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, c.rel, c.content)
			if v := scan(t, root); len(v) != 0 {
				t.Errorf("violations = %v, want none", v)
			}
		})
	}

	t.Run("allowlisted path", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "deploy/compose.yml", "environment:\n  max_concurrent: 2\n")
		deployConfigAllowlist = append(deployConfigAllowlist, struct {
			Path   string
			Reason string
			Review string
		}{Path: "deploy/compose.yml", Reason: "test fixture", Review: "test fixture"})
		defer func() { deployConfigAllowlist = deployConfigAllowlist[:len(deployConfigAllowlist)-1] }()
		if v := scan(t, root); len(v) != 0 {
			t.Errorf("violations = %v, want none for allowlisted path", v)
		}
	})
}
