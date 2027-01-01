package deadpkgguard

import "slices"

// sandboxgate removed from list 2026-12-29: re-landed with production
// caller (bridge sandboxgate check), no longer dead.
// Deleted lists internal packages removed as proven dead (zero importers
// in the beta tree, verified 2026-12-29). They must not return.
// mergequeue added 2027-01-01 (bridge-tdd-5 strangle slice 1): the
// combination-gate queue semantics live in trunk-gate.yml (Actions);
// the Go package had zero production importers (only its own thin CLI
// cmd/mergequeue), a duplicate queue set next to task-table truth.
var Deleted = []string{
	"bootstraprelease",
	"branchmgmt",
	"mergequeue",
	"mountguard",
	"publicrelease",
	"releasebootstrap",
	"sockpathguard",
}

// DeletedFiles lists individual files removed as proven dead inside a
// package that otherwise stays alive (file-level guard, repo-relative
// paths, sorted). They must not return.
// bridgedb/queue_lite added 2027-01-01 (bridge-tdd-5 S1): pure decision
// kernels whose header said "callers wire later"; full-repo symbol
// search (QueueLite/PlanCutover/EnforceCircuit/PlanHandWrite) found
// zero production references outside the file and its own test, a
// duplicate queue set next to task-table truth. bridgedb itself stays.
var DeletedFiles = []string{
	"event_dispatch.py",
	"internal/bridgedb/queue_lite.go",
	"internal/bridgedb/queue_lite_test.go",
	"test_event_dispatch.py",
}

// IsDeleted reports whether name is a removed dead package.
func IsDeleted(name string) bool {
	return slices.Contains(Deleted, name)
}

// IsDeletedFile reports whether path is a removed dead file.
func IsDeletedFile(path string) bool {
	return slices.Contains(DeletedFiles, path)
}
