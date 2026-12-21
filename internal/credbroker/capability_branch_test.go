package credbroker

import (
	"strings"
	"testing"
)

func TestValidateLaneBranchName(t *testing.T) {
	for _, ok := range []string{
		"fix/outcome-gate-20261221", "feat/topic", "beta", "crawl/full-20261126",
		"refs/heads/fix/nested/topic",
	} {
		if err := ValidateLaneBranchName(ok); err != nil {
			t.Errorf("ValidateLaneBranchName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"report/one", "investigate/two", "complete", "", "main", "refs/heads/report/x"} {
		err := ValidateLaneBranchName(bad)
		if err == nil {
			t.Errorf("ValidateLaneBranchName(%q) = nil, want refusal", bad)
			continue
		}
		if !strings.Contains(err.Error(), "fix/<topic>") {
			t.Errorf("ValidateLaneBranchName(%q) error %q lacks rename hint", bad, err)
		}
	}
}
