package kit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// decouple-1-pr336-wire guard (PR336 transplant onto current main).
// S1 happy: triplet bootstrap packages stay collapsed (<=1 survivor;
// main has deleted all three, zero is collapsed, do not resurrect).
// S2 boundary: guard tolerates missing optional dirs.
// S3 error: duplicate exact-semantics helpers must not remain in wired pkgs.
// S4 wiring: a2aacp/channelhealth/sched production files import kit.
// S5 regression: kit helpers keep exact semantics (kit_mutation_test.go);
// trim-semantics copies are intentionally NOT wired (different Then).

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
	present := 0
	for _, dup := range []string{"publicrelease", "bootstraprelease", "releasebootstrap"} {
		if _, err := os.Stat(filepath.Join(root, "internal", dup)); err == nil {
			present++
		}
	}
	if present > 1 {
		t.Errorf("triplet not collapsed: %d of publicrelease/bootstraprelease/releasebootstrap present", present)
	}
}

func TestDecoupleKitWiredCallers(t *testing.T) {
	root := repoRoot(t)
	for _, f := range []string{
		"internal/a2aacp/acp.go",
		"internal/channelhealth/decide.go",
		"internal/sched/decide.go",
		"internal/sched/mem_account.go",
	} {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"github.com/stickland1101/bridge/internal/kit"`) {
			t.Errorf("%s does not import kit (PR336 caller wiring missing)", f)
		}
	}
}

func TestDecoupleExactDuplicatesRemoved(t *testing.T) {
	root := repoRoot(t)
	for _, f := range []string{
		"internal/a2aacp/acp.go",
		"internal/channelhealth/decide.go",
		"internal/sched/decide.go",
		"internal/sched/mem_account.go",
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
