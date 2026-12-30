// Package branch is the pure branch naming and SLA policy seat.
//
// Naming is a closed set: fix/feat/cleanup/docs are the canonical lane types,
// data is scoped to okx and train-candidate to the system repo. investigate/
// report/audit/probe were abolished and merge/integrate are transitional
// legacy types: both are reported, never silently accepted, and never deleted
// here. Protected branches (main, beta, crawl/*, backup/*) are recognised
// separately from lane names.
//
// Nothing in this package talks to git, the broker, the keeper or the database;
// callers decide what to do with a verdict. That keeps the decision testable
// and keeps this lane shadow-only.
package branch

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

// Canonical lane types.
const (
	TypeFix     = "fix"
	TypeFeat    = "feat"
	TypeCleanup = "cleanup"
	TypeDocs    = "docs"
)

// Repo-scoped lane types. They are only legal in their named repository.
const (
	TypeData           = "data"
	TypeTrainCandidate = "train-candidate"
)

// Transitional legacy types. Recognised so inventory can report them, marked
// deprecated so no new branch is created with them.
const (
	TypeMerge     = "merge"
	TypeIntegrate = "integrate"
)

// Abolished types. They are recognised only to explain why a branch is not
// part of the closed set.
const (
	TypeInvestigate = "investigate"
	TypeReport      = "report"
	TypeAudit       = "audit"
	TypeProbe       = "probe"
)

// TypeProtected is the type reported for main/beta/crawl*/backup* names.
const TypeProtected = "protected"

// Reason codes. They are stable machine output.
const (
	ReasonOK                = "ok"
	ReasonLegacyDeprecated  = "legacy-deprecated"
	ReasonProtectedMain     = "protected-main"
	ReasonProtectedBeta     = "protected-beta"
	ReasonProtectedCrawl    = "protected-crawl"
	ReasonProtectedBackup   = "protected-backup"
	ReasonEmpty             = "invalid-empty"
	ReasonUppercase         = "invalid-uppercase"
	ReasonInvalidRef        = "invalid-ref"
	ReasonMultiSlash        = "invalid-multi-slash"
	ReasonUnknownType       = "invalid-unknown-type"
	ReasonMissingDate       = "invalid-missing-date"
	ReasonInvalidDate       = "invalid-date"
	ReasonInvalidSlug       = "invalid-slug"
	ReasonInvalidRevision   = "invalid-revision"
	ReasonRepoScopeMismatch = "invalid-repo-scope"
)

// NameVerdict is the pure classification result. Slug is the human part before
// the date; Date is YYYYMMDD (empty when it could not be parsed). Valid is true
// only for a canonical (or correctly scoped) lane name or a protected name.
// Legacy is true only for the legacy type set.
type NameVerdict struct {
	Type   string `json:"type"`
	Slug   string `json:"slug"`
	Date   string `json:"date"`
	Valid  bool   `json:"valid"`
	Legacy bool   `json:"legacy"`
	Reason string `json:"reason"`
}

// canonicalTypes is the closed set. Repo-scoped and legacy types are handled
// separately so an unknown prefix can never fall through as valid.
var canonicalTypes = map[string]bool{
	TypeFix: true, TypeFeat: true, TypeCleanup: true, TypeDocs: true,
}

var repoScopedTypes = map[string]string{
	TypeData:           "okx",
	TypeTrainCandidate: "system",
}

var legacyTypes = map[string]bool{
	TypeMerge: true, TypeIntegrate: true,
	TypeInvestigate: true, TypeReport: true, TypeAudit: true, TypeProbe: true,
}

var (
	tailRe         = regexp.MustCompile(`^(.+)-([0-9]{8})(?:-r([0-9]+))?$`)
	malformedRevRe = regexp.MustCompile(`^(.+)-([0-9]{8})-r(.*)$`)
)

// Classify classifies a bare branch name without a repository scope. data and
// train-candidate are reported as valid here; call ClassifyInRepo to enforce
// their repository.
func Classify(name string) NameVerdict { return ClassifyInRepo("", name) }

// ClassifyInRepo classifies a bare branch name for repo (owner/name, name or
// empty when unknown). A repo-scoped type outside its repository is invalid
// with invalid-repo-scope; when repo is empty the scope is not enforced.
func ClassifyInRepo(repo, name string) NameVerdict {
	if name == "" || strings.TrimSpace(name) == "" {
		return NameVerdict{Reason: ReasonEmpty}
	}
	if name != strings.TrimSpace(name) || strings.ContainsAny(name, " \t\r\n") {
		return NameVerdict{Reason: ReasonInvalidRef}
	}
	if hasASCIIUpper(name) {
		return NameVerdict{Reason: ReasonUppercase}
	}
	if class := protectionClass(name); class != "" {
		return NameVerdict{
			Type: TypeProtected, Slug: name, Valid: true,
			Reason: "protected-" + class,
		}
	}
	if !branchcleanup.ValidBranchName(name) {
		return NameVerdict{Reason: ReasonInvalidRef}
	}
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return NameVerdict{Reason: ReasonMultiSlash}
	}
	typ, tail := parts[0], parts[1]
	if legacyTypes[typ] {
		slug, date := bestEffortTail(tail)
		return NameVerdict{Type: typ, Slug: slug, Date: date, Legacy: true, Reason: ReasonLegacyDeprecated}
	}
	if !canonicalTypes[typ] {
		if wantRepo, ok := repoScopedTypes[typ]; ok {
			v := parseTail(tail)
			v.Type = typ
			if v.Reason == "" {
				if repo != "" && !strings.EqualFold(repoBase(repo), wantRepo) {
					v.Reason = ReasonRepoScopeMismatch
					return v
				}
				v.Valid = true
				v.Reason = ReasonOK
			}
			return v
		}
		return NameVerdict{Type: typ, Reason: ReasonUnknownType}
	}
	v := parseTail(tail)
	v.Type = typ
	if v.Reason == "" {
		v.Valid = true
		v.Reason = ReasonOK
	}
	return v
}

// parseTail parses slug-YYYYMMDD[-rN]. A structural failure carries a reason
// and leaves Valid false; the date is still echoed when it was present but not
// a real calendar day.
func parseTail(tail string) NameVerdict {
	m := tailRe.FindStringSubmatch(tail)
	if m == nil {
		if malformedRevRe.MatchString(tail) {
			return NameVerdict{Reason: ReasonInvalidRevision}
		}
		return NameVerdict{Reason: ReasonMissingDate}
	}
	slug, date, rev := m[1], m[2], m[3]
	if slug == "" {
		return NameVerdict{Date: date, Reason: ReasonInvalidSlug}
	}
	if _, err := time.Parse("20060102", date); err != nil {
		return NameVerdict{Slug: slug, Date: date, Reason: ReasonInvalidDate}
	}
	if rev != "" {
		n, err := strconv.Atoi(rev)
		if err != nil || n < 1 || (len(rev) > 1 && rev[0] == '0') {
			return NameVerdict{Slug: slug, Date: date, Reason: ReasonInvalidRevision}
		}
	}
	return NameVerdict{Slug: slug, Date: date}
}

// bestEffortTail parses a legacy name without making its format authoritative.
// Legacy is already a reportable state, so a malformed tail only loses slug/
// date detail; the reason stays legacy-deprecated.
func bestEffortTail(tail string) (slug, date string) {
	v := parseTail(tail)
	return v.Slug, v.Date
}

func protectionClass(name string) string {
	switch {
	case name == "main":
		return "main"
	case name == "beta":
		return "beta"
	case name == "crawl" || strings.HasPrefix(name, "crawl/"):
		return "crawl"
	case name == "backup" || strings.HasPrefix(name, "backup/"),
		strings.HasPrefix(name, "backup-"), strings.HasPrefix(name, "backup_"):
		return "backup"
	}
	return ""
}

func repoBase(repo string) string {
	repo = strings.TrimSuffix(strings.TrimSpace(repo), ".git")
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		return repo[i+1:]
	}
	return repo
}

func hasASCIIUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return true
		}
	}
	return false
}
