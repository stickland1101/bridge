package deadpkgguard

// sandboxgate removed from list 2026-12-29: re-landed with production
// caller (bridge sandboxgate check), no longer dead.
// Deleted lists internal packages removed as proven dead (zero importers
// in the beta tree, verified 2026-12-29). They must not return.
var Deleted = []string{
	"bootstraprelease",
	"branchmgmt",
	"mountguard",
	"publicrelease",
	"releasebootstrap",
	"sockpathguard",
}

// IsDeleted reports whether name is a removed dead package.
func IsDeleted(name string) bool {
	for _, d := range Deleted {
		if d == name {
			return true
		}
	}
	return false
}
