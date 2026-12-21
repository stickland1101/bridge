package sessionclient

import (
	"testing"

	"github.com/stickland1101/bridge/internal/tasklog"
)

// FAIL_TO_PASS: exit 137 is classified as memory_overflow before generic
// tasklog fallbacks, and stderr OOM markers map to the same stable code.
func TestClassifyExit137AsMemoryOverflow(t *testing.T) {
	if got := ClassifyExitError(137, ""); got != "memory_overflow" {
		t.Fatalf("ClassifyExitError(137, empty) = %q, want memory_overflow", got)
	}
	if got := ClassifyExitError(137, "Killed"); got != "memory_overflow" {
		t.Fatalf("ClassifyExitError(137, Killed) = %q, want memory_overflow", got)
	}
	for _, stderr := range []string{
		"oom_killed: Killed",
		"Out of memory: Killed process 123 (python)",
		"bash: cannot allocate memory",
	} {
		if got := tasklog.ClassifyStderr(stderr); got != "memory_overflow" {
			t.Fatalf("ClassifyStderr(%q) = %q, want memory_overflow", stderr, got)
		}
	}
	if got := ClassifyExitError(1, "oom_killed: Killed"); got != "memory_overflow" {
		t.Fatalf("ClassifyExitError(1, oom stderr) = %q, want memory_overflow", got)
	}
}
