package credbroker

import (
	"fmt"
	"strings"
)

// capabilityBinding is the broker's record of where a capability may be
// dispatched. Clients compare this evidence to an independently chosen target;
// they must not populate these fields from their own request.
type capabilityBinding struct {
	Repo    string `json:"repo"`
	Lane    string `json:"lane"`
	Lease   string `json:"lease"`
	Backend string `json:"backend"`
	Kind    string `json:"kind"`
}

func (c *Capability) binding() capabilityBinding {
	return capabilityBinding{Repo: c.Repo, Lane: c.Lane, Lease: c.Lease, Backend: c.Backend, Kind: c.KindOrDefault()}
}

func (b capabilityBinding) check(want capabilityBinding, inheritRepo bool) error {
	if b.Lane == "" || !strings.EqualFold(b.Lane, strings.TrimSpace(want.Lane)) {
		return &Denial{Code: CodeLaneMismatch, Hint: "capability is bound to a different lane"}
	}
	if b.Lease != strings.TrimSpace(want.Lease) || b.Backend != strings.TrimSpace(want.Backend) {
		return &Denial{Code: CodeLeaseMismatch, Hint: "capability is not bound to the admitted lease and backend"}
	}
	if (b.Kind != KindGit && b.Kind != KindAI && b.Kind != KindAPI) || (want.Kind != "" && b.Kind != want.Kind) {
		return fmt.Errorf("cred-broker: capability kind does not match the declaration")
	}
	repo := strings.TrimSpace(want.Repo)
	if b.Kind == KindGit || b.Repo != "" {
		if err := ValidateExactRepoBinding(b.Repo); err != nil {
			return &Denial{Code: CodeRepoNotAllowed, Hint: err.Error()}
		}
	}
	if (repo != "" && !sameRepoBinding(b.Repo, repo)) || (repo == "" && !inheritRepo && b.Repo != "") {
		return &Denial{Code: CodeRepoNotAllowed, Hint: "capability is bound to a different repository"}
	}
	return nil
}

func checkAdmittedBinding(lease, backend, lane string) error {
	if strings.TrimSpace(lease) == "" || strings.TrimSpace(backend) == "" || strings.TrimSpace(lane) == "" {
		return &Denial{Code: CodeLeaseMismatch, Hint: "admitted lease, backend and lane are required"}
	}
	return nil
}
