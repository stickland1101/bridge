package credbroker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// This file is the migration tool for the static staged PAT: read the staged
// credential file, encrypt it into the keystore as a git entry, prove the entry
// is usable, then list every copy of the value and (only inside an explicitly
// allowed root) delete them.
//
// It never prints a value. Paths, mode, size and an HMAC fingerprint of the
// *file content* are the only facts in the report.

// Copy location kinds. They exist so the report can say "this is the staged
// file" apart from "this HOME .git-credentials is a copy of it".
const (
	CopyKindStaged  = "staged"
	CopyKindHome    = "home"
	CopyKindPointer = "pointer"
)

// StagedCopy is one place the credential value may exist. It carries no value
// and no hash of the value, only an equality flag computed with the keystore's
// HMAC fingerprint key.
type StagedCopy struct {
	Path         string `json:"path"`
	Kind         string `json:"kind"`
	Mode         string `json:"mode,omitempty"`
	Size         int64  `json:"size,omitempty"`
	MatchesEntry bool   `json:"matches_entry"`
	Removable    bool   `json:"removable"`
	Reason       string `json:"reason,omitempty"`
	Deleted      bool   `json:"deleted,omitempty"`
}

// MigrateOptions is the migration job description.
type MigrateOptions struct {
	// StagedPath is the source of truth: the 0600 file holding the PAT.
	StagedPath string
	// EntryName is the keystore entry name (also the entry's key_ref).
	EntryName string
	// Actor is recorded in the audit rows.
	Actor string
	// Replace allows updating an existing entry instead of failing.
	Replace bool
	// SearchRoots are directories scanned for copies (.git-credentials and
	// friends). They are only read, never written.
	SearchRoots []string
	// DeleteRoots are the only directories deletion may happen under. An empty
	// list means "report only", which is the safe default: deleting a copy the
	// operator did not name is how a working checkout breaks.
	DeleteRoots []string
	// Policy narrows the git entry policy. Empty selects the conservative lane
	// default (fetch+push on fix/feat refs).
	Policy KeyPolicy
	// Upstream overrides https://<host>. Empty uses the staged file's host.
	Upstream string
	// ExpiresAt / RotateAfterDays are the entry lifetime metadata.
	ExpiresAt       time.Time
	RotateAfterDays int
}

// MigrateReport is the machine-readable outcome. It is safe to paste into a
// report: no value, no value hash, no token prefix.
type MigrateReport struct {
	Entry       string       `json:"entry"`
	Version     int          `json:"version"`
	Fingerprint string       `json:"-"`
	Username    string       `json:"username"`
	Upstream    string       `json:"upstream"`
	Usable      bool         `json:"usable"`
	Copies      []StagedCopy `json:"copies"`
	Deleted     []string     `json:"deleted,omitempty"`
	Skipped     []string     `json:"skipped,omitempty"`
	Warnings    []string     `json:"warnings,omitempty"`
}

// MigrateStagedGitCredential performs the whole flow: read → import → verify →
// enumerate copies → delete (inside DeleteRoots only) → verify again.
func MigrateStagedGitCredential(ks *KeyStore, opt MigrateOptions) (*MigrateReport, error) {
	if ks == nil {
		return nil, fmt.Errorf("cred-migrate: no keystore")
	}
	raw, mode, err := ReadStagedFile(opt.StagedPath)
	if err != nil {
		return nil, err
	}
	creds, err := ParseGitCredentials(raw)
	if err != nil {
		return nil, err
	}
	creds[0].Username = strings.TrimSpace(creds[0].Username)
	in := GitEntryInput(opt.EntryName, creds[0], opt.Upstream, opt.Policy)
	in.ExpiresAt = opt.ExpiresAt
	in.RotateAfterDays = opt.RotateAfterDays

	entry, err := ks.Put(opt.Actor, in, opt.Replace)
	if err != nil {
		return nil, err
	}
	if err := ks.Verify(entry.Name); err != nil {
		return nil, fmt.Errorf("cred-migrate: imported entry is not usable: %w", err)
	}

	rep := &MigrateReport{
		Entry: entry.Name, Version: entry.Version, Fingerprint: entry.Fingerprint,
		Username: entry.Username, Upstream: entry.Upstream, Usable: true,
	}
	// The staged file is always reported even if the scan roots are empty.
	rep.Copies = append(rep.Copies, StagedCopy{
		Path: opt.StagedPath, Kind: CopyKindStaged, Mode: mode.String(),
		Size: int64(len(raw)), MatchesEntry: true,
		Removable: underRoots(opt.StagedPath, opt.DeleteRoots),
	})
	if !underRoots(opt.StagedPath, opt.DeleteRoots) {
		rep.Copies[0].Reason = "outside the delete roots; leaving it for the operator"
	}
	rep.Copies = append(rep.Copies, findStagedCopies(ks, raw, opt.StagedPath, opt.SearchRoots, opt.DeleteRoots)...)

	if len(opt.DeleteRoots) == 0 {
		rep.Warnings = append(rep.Warnings,
			"no delete roots: nothing was removed; re-run with -delete-roots once the copy list is reviewed")
	}
	for i := range rep.Copies {
		c := &rep.Copies[i]
		if !c.Removable || !c.MatchesEntry {
			continue
		}
		if err := os.Remove(c.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			rep.Skipped = append(rep.Skipped, c.Path)
			c.Reason = "remove failed: " + scrubErr(err)
			continue
		}
		c.Deleted = true
		rep.Deleted = append(rep.Deleted, c.Path)
	}
	// Deleting every copy must not have broken the entry: this is the whole
	// point of migrating before deleting.
	if err := ks.Verify(entry.Name); err != nil {
		return rep, fmt.Errorf("cred-migrate: entry stopped being usable after deleting copies: %w", err)
	}
	if err := ks.auditKey(Event{
		Actor: defaultKeyActor(opt.Actor), Event: "key.migrate", Entry: entry.Name, Kind: KindGit,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("version=%d copies=%d deleted=%d", entry.Version, len(rep.Copies), len(rep.Deleted)),
	}); err != nil {
		return rep, err
	}
	return rep, nil
}

// findStagedCopies scans the roots for the well-known copy shapes. It never
// follows a symlinked directory and never descends more than a few levels.
func findStagedCopies(ks *KeyStore, staged []byte, stagedPath string, roots, deleteRoots []string) []StagedCopy {
	var out []StagedCopy
	seen := map[string]bool{filepath.Clean(stagedPath): true}
	fp := ks.fileFingerprint(staged)

	add := func(path, kind string) {
		clean := filepath.Clean(path)
		if seen[clean] {
			return
		}
		seen[clean] = true
		fi, err := os.Lstat(clean)
		if err != nil {
			return
		}
		if !fi.Mode().IsRegular() {
			return
		}
		body, err := os.ReadFile(clean)
		if err != nil {
			return
		}
		c := StagedCopy{
			Path: clean, Kind: kind, Mode: fi.Mode().String(), Size: fi.Size(),
			MatchesEntry: ks.fileFingerprint(body) == fp,
			Removable:    underRoots(clean, deleteRoots),
		}
		if !c.Removable {
			c.Reason = "outside the delete roots"
		}
		out = append(out, c)
	}

	// Pointer copies: an env var that names a credential path. The value of the
	// variable is a path (not a secret), so reporting it is safe.
	for _, env := range []string{"GIT_CREDENTIALS", "GIT_CONFIG_GLOBAL", "GIT_ASKPASS", "SSH_ASKPASS"} {
		v := strings.TrimSpace(os.Getenv(env))
		if v == "" || !filepath.IsAbs(v) {
			continue
		}
		if fi, err := os.Lstat(v); err == nil && fi.Mode().IsRegular() {
			body, rerr := os.ReadFile(v)
			c := StagedCopy{Path: v, Kind: CopyKindPointer, Mode: fi.Mode().String(),
				Size: fi.Size(), Removable: underRoots(v, deleteRoots)}
			if rerr == nil {
				c.MatchesEntry = ks.fileFingerprint(body) == fp
			}
			if !c.Removable {
				c.Reason = "outside the delete roots"
			}
			if !seen[filepath.Clean(v)] {
				seen[filepath.Clean(v)] = true
				out = append(out, c)
			}
		}
	}

	names := map[string]bool{
		".git-credentials": true, "git-credentials": true,
		".git-credentials.bak": true, ".git-credentials.orig": true,
	}
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != root && strings.Count(strings.TrimPrefix(path, root), string(os.PathSeparator)) >= 3 {
					return filepath.SkipDir
				}
				return nil
			}
			if names[d.Name()] || strings.HasSuffix(d.Name(), ".git-credentials") {
				add(path, CopyKindHome)
			}
			return nil
		})
	}
	return out
}

// fileFingerprint is the HMAC label for a whole file's content. Equality of two
// such labels means "same bytes" without exposing a hash an attacker could
// verify a guessed PAT against offline.
func (k *KeyStore) fileFingerprint(body []byte) string {
	return k.fingerprint(string(body))
}

func underRoots(path string, roots []string) bool {
	clean := filepath.Clean(path)
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		r := filepath.Clean(root)
		if clean == r {
			return true
		}
		if strings.HasPrefix(clean, r+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// scrubErr keeps an error message path-free: os errors can carry the path of a
// credential file, which is not a secret but does not belong in an audit row
// either.
func scrubErr(err error) string {
	if err == nil {
		return ""
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		return "path error"
	}
	return "error"
}
