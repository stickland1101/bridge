package branchcleanup

import (
	"fmt"
	"strings"
)

// NameClass is one member of the closed branch-naming set. The set is
// deliberately finite and ordered (see NameClasses); every valid branch name
// classifies to exactly one member, with unknown as a declared member instead
// of an empty or implicit result.
type NameClass string

const (
	// NameClassIntegration is a long-lived integration ref (main/master/beta).
	NameClassIntegration NameClass = "integration"
	// NameClassProtected is a keep-pattern ref (backup*/live* and friends).
	NameClassProtected NameClass = "protected"
	// NameClassCheckpoint is a wip/<lane> checkpoint ref.
	NameClassCheckpoint NameClass = "checkpoint"
	// NameClassFix is the fix/* lane namespace.
	NameClassFix NameClass = "fix"
	// NameClassFeat is the feat/* lane namespace.
	NameClassFeat NameClass = "feat"
	// NameClassInvestigate is the investigate/* audit namespace.
	NameClassInvestigate NameClass = "investigate"
	// NameClassCrawl is the crawl/* namespace (also carries an integration ref
	// in other repos; this classifier only names the namespace).
	NameClassCrawl NameClass = "crawl"
	// NameClassUnknown is a valid branch name outside the declared namespaces.
	// It is a naming violation, never a pass.
	NameClassUnknown NameClass = "unknown"
)

// namePrefixRule maps one topic namespace to a class. Order is the matching
// priority; longest/most specific first if a namespace is ever nested.
type namePrefixRule struct {
	Class  NameClass
	Prefix string
	Note   string
}

// namePrefixRules is the single source of truth for topic namespaces. The
// namespaces are the ones the repo/broker actually use: fix/feat are the
// ordinary lane write scope (credbroker DefaultLaneRefAllow), investigate is
// the audit scope, crawl is the additional scoped namespace, and wip is the
// checkpoint ref written by acp-remote.
var namePrefixRules = []namePrefixRule{
	{NameClassCheckpoint, "wip/", "acp-remote session checkpoint refs"},
	{NameClassFix, "fix/", "ordinary lane write scope"},
	{NameClassFeat, "feat/", "ordinary lane write scope"},
	{NameClassInvestigate, "investigate/", "read-only investigations and audits"},
	{NameClassCrawl, "crawl/", "scoped crawl namespace / crawl integration ref"},
}

// integrationNames are the long-lived integration branches. They mirror the
// push-protected integration refs (main/master/beta) and are always protected
// from cleanup.
var integrationNames = []string{"main", "master", "beta"}

// nameClassOrder is the published order of the closed set. It is the order
// used by JSON output, documentation and the SLA registry.
var nameClassOrder = []NameClass{
	NameClassIntegration,
	NameClassProtected,
	NameClassCheckpoint,
	NameClassFix,
	NameClassFeat,
	NameClassInvestigate,
	NameClassCrawl,
	NameClassUnknown,
}

// NameClasses returns the closed set in its published order. Callers must not
// assume membership beyond this list; IsNameClass is the membership test.
func NameClasses() []NameClass {
	return append([]NameClass(nil), nameClassOrder...)
}

// IsNameClass reports whether c is a declared member of the closed set.
func IsNameClass(c NameClass) bool {
	for _, known := range nameClassOrder {
		if c == known {
			return true
		}
	}
	return false
}

// BranchName is the naming determination for one branch.
type BranchName struct {
	Branch      string    `json:"branch"`
	Ref         string    `json:"ref"`
	Class       NameClass `json:"class"`
	Protected   bool      `json:"protected"`
	Integration bool      `json:"integration"`
}

// ClassifyBranchName normalizes a branch name or refs/heads/... ref with the
// same rules as cleanup and returns exactly one closed-set class. Invalid git
// branch names are errors (fail closed); valid names outside the declared
// namespaces are NameClassUnknown.
func ClassifyBranchName(raw string) (BranchName, error) {
	ref, branch, err := normalizeSourceBranch(raw)
	if err != nil {
		return BranchName{}, err
	}
	bn := BranchName{Branch: branch, Ref: ref}
	for _, name := range integrationNames {
		if branch == name {
			bn.Class = NameClassIntegration
			bn.Protected = true
			bn.Integration = true
			return bn, nil
		}
	}
	// Reuse the cleanup keep patterns so naming protection and delete
	// protection cannot drift apart.
	if protectedBranch(branch, ref, nil) {
		bn.Class = NameClassProtected
		bn.Protected = true
		return bn, nil
	}
	for _, rule := range namePrefixRules {
		if strings.HasPrefix(branch, rule.Prefix) {
			bn.Class = rule.Class
			return bn, nil
		}
	}
	bn.Class = NameClassUnknown
	return bn, nil
}

// RemoteHead is one advertised remote branch with its tip.
type RemoteHead struct {
	BranchName
	Tip string `json:"tip"`
}

// ParseLSRemoteHeads parses `git ls-remote --heads` output into normalized
// branch entries. Malformed lines and refs outside refs/heads/ are skipped so a
// caller never turns unrelated remote output into a branch.
func ParseLSRemoteHeads(stdout string) []RemoteHead {
	var out []RemoteHead
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasPrefix(fields[1], "refs/heads/") {
			continue
		}
		bn, err := ClassifyBranchName(fields[1])
		if err != nil {
			continue
		}
		out = append(out, RemoteHead{BranchName: bn, Tip: fields[0]})
	}
	return out
}

// ParseLSRemoteTip exposes the single tip parser used by cleanup/precheck.
func ParseLSRemoteTip(stdout, ref string) string { return parseLSRemoteTip(stdout, ref) }

// ValidateNameClassRegistry is used by tests/startup checks to prove the
// registry has no duplicate or empty members.
func ValidateNameClassRegistry() error {
	seen := map[NameClass]bool{}
	for _, c := range nameClassOrder {
		if strings.TrimSpace(string(c)) == "" {
			return fmt.Errorf("branch naming: empty class in closed set")
		}
		if seen[c] {
			return fmt.Errorf("branch naming: duplicate class %q", c)
		}
		seen[c] = true
	}
	for _, rule := range namePrefixRules {
		if !seen[rule.Class] || rule.Prefix == "" || !strings.HasSuffix(rule.Prefix, "/") {
			return fmt.Errorf("branch naming: bad prefix rule %+v", rule)
		}
	}
	return nil
}
