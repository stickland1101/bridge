// Package branchinventory builds a read-only inventory of remote branches.
//
// It takes one live `git ls-remote --heads` snapshot and classifies every
// advertised head using only objects that are already present in the local
// object database. It never fetches, pushes, deletes or updates a ref: a head
// whose object is missing is reported as UNKNOWN, not merged and not orphan.
//
// Classes are a closed set:
//
//	protected            a long-lived/mainline name, an integration base, or
//	                     a cleanup keep pattern; never a delete candidate
//	merged-not-deleted   the tip is an ancestor of a live integration base
//	orphan               no common ancestor with any integration base
//	unmerged             a common ancestor exists but the tip is not merged
//	unknown              cannot be decided from local evidence
//
// "orphan" is deliberately the unrelated-history case, matching the earlier
// bridge branch audit vocabulary. A branch with a common ancestor but no merge
// stays "unmerged" (valuable/in-flight), so it is not silently called orphan.
package branchinventory

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/stickland1101/bridge/internal/branchcleanup"
	branchpolicy "github.com/stickland1101/bridge/internal/branch"
)

const (
	StatusComplete = "complete"
	StatusPartial  = "partial"

	ClassProtected        = "protected"
	ClassMergedNotDeleted = "merged-not-deleted"
	ClassOrphan           = "orphan"
	ClassUnmerged         = "unmerged"
	ClassUnknown          = "unknown"

	BaseStatusOK            = "ok"
	BaseStatusNotAdvertised = "not-advertised"
	BaseStatusObjectMissing = "object-missing"
	BaseStatusError         = "error"

	ReasonIntegrationBase   = "integration-base"
	ReasonKeepPattern       = "cleanup-keep-pattern"
	ReasonMergedInto        = "merged-into:"
	ReasonNoCommonAncestor  = "no-common-ancestor"
	ReasonCommonAncestor    = "common-ancestor"
	ReasonLocalObjectMiss   = "local-object-missing"
	ReasonBaseUnavailable   = "base-unavailable"
	ReasonAncestryError     = "ancestry-check-error"
	ReasonMergeBaseError    = "merge-base-check-error"
	ReasonObjectCheckError  = "object-check-error"
	ReasonNoRemoteHeads     = "remote-advertises-no-heads"
	ReasonEmptyBaseSnapshot = "base-not-advertised"
)

// Options configures Inventory. Bases are bare branch names or refs/heads/...
// values; the default for callers is main and beta.
type Options struct {
	Dir          string
	Remote       string
	Repo         string
	Bases        []string
	KeepPatterns []string
	Runner       branchcleanup.Runner
}

// Base is one integration base resolved from the live snapshot. Tip is the
// live advertised head; Status says whether its object is usable locally.
type Base struct {
	Name   string `json:"name"`
	Ref    string `json:"ref"`
	Tip    string `json:"tip,omitempty"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Entry is one remote head. MergedInto/CommonWith only contain bases whose
// checks actually ran and returned a positive result.
type Entry struct {
	Branch        string   `json:"branch"`
	Ref           string   `json:"ref"`
	Tip           string   `json:"tip"`
	Class         string   `json:"class"`
	Reason        string   `json:"reason"`
	ObjectPresent bool     `json:"object_present"`
	Protected     bool     `json:"protected,omitempty"`
	MergedInto    []string `json:"merged_into,omitempty"`
	CommonWith    []string `json:"common_with,omitempty"`
}

// Result is the machine-readable inventory. Counts always contains every
// class (zero included) so a consumer cannot mistake a missing key for a pass.
type Result struct {
	Status  string         `json:"status"`
	Remote  string         `json:"remote"`
	Heads   int            `json:"heads"`
	Bases   []Base         `json:"bases"`
	Entries []Entry        `json:"entries"`
	Counts  map[string]int `json:"counts"`
	Unknown int            `json:"unknown"`
}

// ExitCode is 0 only when the snapshot is complete and nothing is UNKNOWN;
// 4 means partial evidence (UNKNOWN is never a pass), 1 is a hard error.
func (r Result) ExitCode() int {
	if r.Status == StatusComplete {
		return 0
	}
	if r.Status == StatusPartial {
		return 4
	}
	return 1
}

// Inventory takes one ls-remote snapshot and classifies it without fetching.
func Inventory(ctx context.Context, opts Options) (Result, error) {
	remote := strings.TrimSpace(opts.Remote)
	if remote == "" {
		remote = branchcleanup.DefaultRemote
	}
	if strings.HasPrefix(remote, "-") || strings.ContainsAny(remote, " \t\r\n") {
		return Result{}, fmt.Errorf("invalid remote %q", remote)
	}
	runner := opts.Runner
	if runner == nil {
		runner = branchcleanup.GitRunner{}
	}
	res := Result{
		Remote: remote,
		Counts: map[string]int{
			ClassProtected: 0, ClassMergedNotDeleted: 0, ClassOrphan: 0,
			ClassUnmerged: 0, ClassUnknown: 0,
		},
	}
	run := func(args ...string) branchcleanup.CmdResult {
		return runner.Run(ctx, opts.Dir, args...)
	}

	ls := run("ls-remote", "--heads", remote)
	if ls.ExitCode != 0 {
		return res, fmt.Errorf("git ls-remote --heads %s failed: %s", remote, strings.TrimSpace(joinOutput(ls)))
	}
	heads := parseHeads(ls.Stdout)
	res.Heads = len(heads)
	if len(heads) == 0 {
		return res, fmt.Errorf("%s: %s", remote, ReasonNoRemoteHeads)
	}

	bases := normalizeBases(opts.Bases, remote)
	if len(bases) == 0 {
		return res, fmt.Errorf("at least one integration base is required")
	}
	baseTips := map[string]string{}
	baseStatus := map[string]string{}
	for _, base := range bases {
		ref := "refs/heads/" + base
		b := Base{Name: base, Ref: ref}
		tip, ok := heads[ref]
		if !ok {
			b.Status = BaseStatusNotAdvertised
			b.Reason = ReasonEmptyBaseSnapshot
			baseStatus[base] = b.Status
			res.Bases = append(res.Bases, b)
			continue
		}
		b.Tip = tip
		obj := run("cat-file", "-e", tip+"^{commit}")
		switch {
		case obj.ExitCode == 0:
			b.Status = BaseStatusOK
			baseTips[base] = tip
		case obj.ExitCode > 0:
			// git cat-file -e exits 128 for a missing object (and 1 in some
			// versions); every positive nonzero is "not available locally".
			b.Status = BaseStatusObjectMissing
			b.Reason = ReasonLocalObjectMiss
		default:
			b.Status = BaseStatusError
			b.Reason = ReasonObjectCheckError
		}
		baseStatus[base] = b.Status
		res.Bases = append(res.Bases, b)
	}

	// Contains batch: one rev-list per available base gives the full
	// ancestor set, so classifying N heads costs O(bases) git calls instead
	// of N*bases merge-base --is-ancestor calls. A failed rev-list (shallow
	// clone, missing objects) is UNKNOWN evidence for that base, never a
	// negative. Loaded lazily on first head that needs ancestry.
	var baseAncestors map[string]map[string]bool
	baseAncestryErr := map[string]bool{}
	loadAncestors := func() {
		if baseAncestors != nil {
			return
		}
		baseAncestors = map[string]map[string]bool{}
		for _, base := range bases {
			baseTip, ok := baseTips[base]
			if !ok {
				continue
			}
			if !isHexOID(baseTip) {
				// ls-remote fields are unvalidated; never let a forged
				// "-..." tip reach argv as an option.
				baseAncestryErr[base] = true
				continue
			}
			rl := run("rev-list", baseTip)
			if rl.ExitCode != 0 {
				baseAncestryErr[base] = true
				continue
			}
			set := map[string]bool{}
			for _, line := range strings.Split(rl.Stdout, "\n") {
				if oid := strings.TrimSpace(line); oid != "" {
					set[oid] = true
				}
			}
			if !set[baseTip] {
				// Empty output (or a set missing the tip itself) cannot
				// prove negatives.
				baseAncestryErr[base] = true
				continue
			}
			baseAncestors[base] = set
		}
	}

	refs := make([]string, 0, len(heads))
	for ref := range heads {
		refs = append(refs, ref)
	}
	sort.Strings(refs)

	for _, ref := range refs {
		name := strings.TrimPrefix(ref, "refs/heads/")
		e := Entry{Branch: name, Ref: ref, Tip: heads[ref]}
		if protected, reason := protection(opts.Repo, name, bases, opts.KeepPatterns); protected {
			e.Class, e.Reason, e.Protected = ClassProtected, reason, true
			res.Entries = append(res.Entries, e)
			res.Counts[e.Class]++
			continue
		}

		obj := run("cat-file", "-e", e.Tip+"^{commit}")
		if obj.ExitCode != 0 {
			e.Class = ClassUnknown
			e.Reason = ReasonLocalObjectMiss
			if obj.ExitCode < 0 {
				e.Reason = ReasonObjectCheckError
			}
			res.Entries = append(res.Entries, e)
			res.Counts[e.Class]++
			continue
		}
		e.ObjectPresent = true

		if len(baseTips) == 0 {
			e.Class, e.Reason = ClassUnknown, ReasonBaseUnavailable
			res.Entries = append(res.Entries, e)
			res.Counts[e.Class]++
			continue
		}

		loadAncestors()
		ancestryErr := false
		for _, base := range bases {
			if _, ok := baseTips[base]; !ok {
				continue
			}
			if baseAncestryErr[base] {
				ancestryErr = true
				continue
			}
			if baseAncestors[base][e.Tip] {
				e.MergedInto = append(e.MergedInto, base)
			}
		}
		if len(e.MergedInto) > 0 {
			e.Class = ClassMergedNotDeleted
			e.Reason = ReasonMergedInto + strings.Join(e.MergedInto, ",")
			res.Entries = append(res.Entries, e)
			res.Counts[e.Class]++
			continue
		}
		if ancestryErr {
			e.Class, e.Reason = ClassUnknown, ReasonAncestryError
			res.Entries = append(res.Entries, e)
			res.Counts[e.Class]++
			continue
		}

		// A missing/incomplete base could still contain this tip. Do not call
		// it orphan or unmerged without all configured bases proved.
		unavailable := false
		for _, base := range bases {
			if baseStatus[base] != BaseStatusOK {
				unavailable = true
				break
			}
		}
		if unavailable {
			e.Class, e.Reason = ClassUnknown, ReasonBaseUnavailable
			res.Entries = append(res.Entries, e)
			res.Counts[e.Class]++
			continue
		}

		mergeErr := false
		for _, base := range bases {
			mb := run("merge-base", e.Tip, baseTips[base])
			switch mb.ExitCode {
			case 0:
				if strings.TrimSpace(mb.Stdout) != "" {
					e.CommonWith = append(e.CommonWith, base)
				}
			case 1:
				// Unrelated history with this base.
			default:
				mergeErr = true
			}
		}
		switch {
		case mergeErr:
			e.Class, e.Reason = ClassUnknown, ReasonMergeBaseError
		case len(e.CommonWith) > 0:
			e.Class, e.Reason = ClassUnmerged, ReasonCommonAncestor
		default:
			e.Class, e.Reason = ClassOrphan, ReasonNoCommonAncestor
		}
		res.Entries = append(res.Entries, e)
		res.Counts[e.Class]++
	}

	res.Unknown = res.Counts[ClassUnknown]
	res.Status = StatusComplete
	for _, b := range res.Bases {
		if b.Status != BaseStatusOK {
			res.Status = StatusPartial
			break
		}
	}
	if res.Unknown > 0 {
		res.Status = StatusPartial
	}
	return res, nil
}

func isHexOID(s string) bool {
	if len(s) < 40 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func parseHeads(stdout string) map[string]string {
	heads := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasPrefix(fields[1], "refs/heads/") {
			continue
		}
		heads[fields[1]] = fields[0]
	}
	return heads
}

func normalizeBases(raw []string, remote string) []string {
	seen := map[string]bool{}
	var out []string
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			base := strings.TrimSpace(part)
			if base == "" {
				continue
			}
			switch {
			case strings.HasPrefix(base, "refs/heads/"):
				base = strings.TrimPrefix(base, "refs/heads/")
			case remote != "" && strings.HasPrefix(base, "refs/remotes/"+remote+"/"):
				base = strings.TrimPrefix(base, "refs/remotes/"+remote+"/")
			case remote != "" && strings.HasPrefix(base, remote+"/"):
				base = strings.TrimPrefix(base, remote+"/")
			}
			if !branchcleanup.ValidBranchName(base) || seen[base] {
				continue
			}
			seen[base] = true
			out = append(out, base)
		}
	}
	return out
}

func protection(repo, branch string, bases, keep []string) (bool, string) {
	for _, base := range bases {
		if branch == base {
			return true, ReasonIntegrationBase
		}
	}
	if v := branchpolicy.ClassifyInRepo(repo, branch); v.Type == branchpolicy.TypeProtected {
		return true, v.Reason
	}
	if branchcleanup.IsProtectedBranch(branch, keep) {
		for _, p := range keep {
			if p = strings.TrimSpace(p); p != "" {
				if ok, _ := path.Match(p, branch); ok || p == branch {
					return true, ReasonKeepPattern + ":" + p
				}
			}
		}
		return true, ReasonKeepPattern
	}
	return false, ""
}

func joinOutput(r branchcleanup.CmdResult) string {
	parts := make([]string, 0, 3)
	for _, s := range []string{r.Stdout, r.Stderr, r.Err} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}
