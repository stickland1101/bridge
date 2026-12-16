package credbroker

import (
	"fmt"
	"strings"
)

// IsGit reports whether this dispatch uses the Git credential plane. An empty
// kind defaults to Git when a lease declaration has no grants to infer from.
func (s DispatchSpec) IsGit() bool {
	kind, err := issueKind(s.Kind, s.Grants)
	return err == nil && kind == KindGit
}

// Placement grants are intentionally narrower than the shared legacy defaults
// (in particular they never include investigate/*). Ordinary pushes still
// pass Authorize's protected-ref gate; beta needs an explicit merge binding.
var placementRefAllow = []string{"refs/heads/fix/*", "refs/heads/feat/*", MergeRefBeta, "refs/heads/crawl/*"}

func placementRefAllowed(ref string) bool {
	return leaseBranchPattern(ref, true) == nil && refPatternCovered(ref, placementRefAllow)
}

func validatePlacementBinding(s DispatchSpec) error {
	if strings.TrimSpace(s.Backend) == "" || strings.TrimSpace(s.Lease) == "" {
		return fmt.Errorf("cred-placement: concrete backend and lease are required")
	}
	if err := ValidateExactRepoBinding(s.Repo); err != nil {
		return fmt.Errorf("cred-placement: %w", err)
	}
	return nil
}

func (s DispatchSpec) validatePlacement(derive bool) error {
	if err := validatePlacementBinding(s); err != nil {
		return err
	}
	if !s.IsGit() {
		return fmt.Errorf("cred-placement: expected a Git capability")
	}
	if err := s.validate(derive); err != nil {
		return err
	}
	for _, g := range s.Grants {
		for _, ref := range g.RefAllow {
			if !placementRefAllowed(ref) {
				return fmt.Errorf("cred-placement: ref_allow %q is outside fix/feat/beta/crawl policy", ref)
			}
		}
	}
	return nil
}

// placementLeaseGrants intersects legacy parent scopes with placement policy
// when no grants were declared. Keep all parent denies and do not introduce a
// merge permission or an operation. Always issue a child, never the parent.
func placementLeaseGrants(parent []Grant) []Grant {
	var out []Grant
	for _, g := range cloneGrants(parent) {
		g.RefAllow = filterPlacementRefs(g.RefAllow)
		g.Force, g.Delete = false, false
		if _, merge, err := mergeGrantTarget(g); err != nil || (!merge && len(g.RefAllow) == 0) {
			var ops []string
			for _, op := range g.Ops {
				if !strings.EqualFold(strings.TrimSpace(op), OpPush) {
					ops = append(ops, op)
				}
			}
			g.Ops, g.MergeRef, g.AllowIntegration = ops, "", false
		}
		if len(g.Ops) != 0 {
			out = append(out, g)
		}
	}
	return out
}

// Legacy bootstrap accepts single-segment prefix globs. A legacy pattern
// outside our vocabulary is dropped, not replaced with a guessed expansion.
func filterPlacementRefs(refs []string) []string {
	var out []string
	for _, ref := range refs {
		if placementRefAllowed(ref) {
			out = append(out, ref)
		}
	}
	return out
}
