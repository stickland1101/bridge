package kit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// decouple-1-kit guard. Scenarios:
// S1 happy: triplet bootstrap packages collapse to canonical publicrelease.
// S2 boundary: guard tolerates missing optional dirs (only asserts named ones).
// S3 error: duplicate exact-semantics helpers must not reappear in wired pkgs.
// S4 wiring: kit has >=3 production callers outside internal/kit (R5).
// S5 regression: kit helpers keep exact semantics (covered in kit_test.go);
//    trim-semantics copies are intentionally NOT wired (different Then).

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd() // internal/kit
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(wd, "..", "..")
}

func TestDecoupleTripletCollapsed(t *testing.T) {
	root := repoRoot(t)
	if _, err := os.Stat(filepath.Join(root, "internal", "publicrelease", "bootstrap.go")); err != nil {
		t.Errorf("canonical publicrelease missing: %v", err)
	}
	for _, dup := range []string{"bootstraprelease", "releasebootstrap"} {
		if _, err := os.Stat(filepath.Join(root, "internal", dup)); !os.IsNotExist(err) {
			t.Errorf("triplet duplicate internal/%s still present", dup)
		}
	}
}

func TestDecoupleKitHasProductionCallers(t *testing.T) {
	root := repoRoot(t)
	callers := 0
	for _, top := range []string{"cmd", "internal"} {
		_ = filepath.Walk(filepath.Join(root, top), func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			if strings.Contains(p, filepath.Join("internal", "kit")+string(os.PathSeparator)) {
				return nil
			}
			b, err := os.ReadFile(p)
			if err == nil && strings.Contains(string(b), `"github.com/stickland1101/bridge/internal/kit"`) {
				callers++
			}
			return nil
		})
	}
	if callers < 3 {
		t.Errorf("kit production callers=%d want >=3 (R5 dead package)", callers)
	}
}

func TestDecoupleExactDuplicatesRemoved(t *testing.T) {
	root := repoRoot(t)
	for _, f := range []string{
		"internal/a2aacp/acp.go",
		"internal/channelhealth/decide.go",
		"internal/sched/decide.go",
	} {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, dup := range []string{"func firstNonEmpty(", "func containsString("} {
			if strings.Contains(string(b), dup) {
				t.Errorf("%s still defines duplicate %s", f, dup)
			}
		}
	}
}
