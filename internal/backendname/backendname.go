// Package backendname is the single source of truth for backend identity
// spellings shared by routing, preflight, dash, relay and the unified DB.
//
// New configuration, logs, dash cards and DB rows write the canonical name.
// Legacy spellings are read-only aliases with an owner and an exact exit date;
// they are never a second writable identity. See docs/lifecycle-registry.md
// (row backend-name-unicom-alias) for the exit path.
package backendname

import "strings"

const (
	// Unicom is the canonical backend identity of the resident Windows
	// executor. It is the spelling new backends.json/routing/DB rows use.
	Unicom = "unicom"
	// UnicomHost is the machine hostname reported by the executor. It was
	// also used as a canary backend name; it is an alias, not a second backend.
	UnicomHost = "unicom-win"
	// LegacyAgent is the pre-rename relay/backend name.
	LegacyAgent = "agent"
)

// Alias is one legacy spelling and its exit contract.
type Alias struct {
	Name      string
	Canonical string
	Kind      string
	Owner     string
	Exit      string
	Evidence  string
}

var aliases = []Alias{
	{
		Name: LegacyAgent, Canonical: Unicom, Kind: "backend",
		Owner: "router", Exit: "2027-01-04",
		Evidence: "docs/lifecycle-registry.md backend-name-unicom-alias",
	},
	{
		Name: UnicomHost, Canonical: Unicom, Kind: "host/canary-backend",
		Owner: "router", Exit: "2027-01-04",
		Evidence: "docs/lifecycle-registry.md backend-name-unicom-alias",
	},
}

// Aliases returns a copy of the registered legacy spellings.
func Aliases() []Alias { return append([]Alias(nil), aliases...) }

// AliasFor reports the alias registration for name (case-insensitive).
func AliasFor(name string) (Alias, bool) {
	n := strings.TrimSpace(name)
	for _, a := range aliases {
		if strings.EqualFold(n, a.Name) {
			return a, true
		}
	}
	return Alias{}, false
}

// IsAlias reports whether name is a registered legacy spelling.
func IsAlias(name string) bool {
	_, ok := AliasFor(name)
	return ok
}

// Canonical returns the canonical spelling of name. Unknown names are
// returned trimmed and unchanged: the package never invents an identity.
func Canonical(name string) string {
	n := strings.TrimSpace(name)
	if a, ok := AliasFor(n); ok {
		return a.Canonical
	}
	return n
}

// Equal reports whether a and b name the same backend. It is the only
// comparison routing/preflight/dash should use for backend identity.
func Equal(a, b string) bool {
	return strings.EqualFold(Canonical(a), Canonical(b))
}

// CanonicalList maps names to canonical form and removes duplicates while
// preserving first-seen order. Empty entries are dropped.
func CanonicalList(names []string) []string {
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		c := Canonical(n)
		if c == "" {
			continue
		}
		k := strings.ToLower(c)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out
}

// Conflict is one canonical identity written under more than one spelling.
type Conflict struct {
	Canonical string
	Names     []string
}

// Conflicts reports canonical identities that appear under multiple distinct
// spellings. Callers must not silently create a second authority: log the
// conflict (with the alias exit date) or fail closed, never rename silently.
func Conflicts(names []string) []Conflict {
	byCanon := map[string][]string{}
	order := make([]string, 0)
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		c := Canonical(n)
		k := strings.ToLower(c)
		if _, ok := byCanon[k]; !ok {
			order = append(order, k)
			byCanon[k] = []string{c}
		}
		dup := false
		for _, got := range byCanon[k] {
			if strings.EqualFold(got, n) {
				dup = true
				break
			}
		}
		if !dup {
			byCanon[k] = append(byCanon[k], n)
		}
	}
	var out []Conflict
	for _, k := range order {
		if len(byCanon[k]) > 1 {
			out = append(out, Conflict{Canonical: byCanon[k][0], Names: append([]string(nil), byCanon[k]...)})
		}
	}
	return out
}
