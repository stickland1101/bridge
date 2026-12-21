package credbroker

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// This file holds the import-time parsers shared by the CLI
// (cmd/cred-key), the dash admin UI and the staged-PAT migration tool. It never
// echoes a value: every function returns either metadata or a shape error.

// GitCredential is one parsed `https://user:token@host` line. Secret carries
// the token, so a GitCredential must not be logged or serialised.
type GitCredential struct {
	Host     string
	Username string
	Secret   string
}

// ParseGitCredentials parses the body of a git-credentials file (one
// scheme://user:token@host per line). It refuses a mixed set: migrating two
// different tokens into one entry would silently drop one of them.
//
// Blank lines and comments (#) are ignored so a hand-written staging file with
// a note does not break the import.
func ParseGitCredentials(data []byte) ([]GitCredential, error) {
	var out []GitCredential
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil {
			return nil, fmt.Errorf("cred-import: staged line is not a URL")
		}
		if u.Scheme != "https" && u.Scheme != "http" {
			return nil, fmt.Errorf("cred-import: staged line scheme %q is not http(s)", u.Scheme)
		}
		if u.Host == "" {
			return nil, fmt.Errorf("cred-import: staged line has no host")
		}
		if u.User == nil {
			return nil, fmt.Errorf("cred-import: staged line has no user:token")
		}
		user := u.User.Username()
		secret, ok := u.User.Password()
		if !ok || secret == "" {
			return nil, fmt.Errorf("cred-import: staged line has no token")
		}
		out = append(out, GitCredential{Host: u.Hostname(), Username: user, Secret: secret})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cred-import: no credential line found")
	}
	first := out[0]
	for _, c := range out[1:] {
		if c.Secret != first.Secret || c.Username != first.Username {
			return nil, fmt.Errorf("cred-import: staged file holds %d different credentials; import one at a time", len(out))
		}
	}
	return out, nil
}

// GitEntryInput turns a parsed credential into a keystore import payload. The
// caller supplies the entry name, the upstream and (optionally) a narrower
// policy; the defaults are the conservative lane defaults from
// normalizePolicy.
func GitEntryInput(name string, cred GitCredential, upstream string, policy KeyPolicy) KeyInput {
	if strings.TrimSpace(upstream) == "" {
		upstream = "https://" + cred.Host
	}
	user := strings.TrimSpace(cred.Username)
	if user == "" {
		user = "x-access-token"
	}
	return KeyInput{
		Name:     name,
		Kind:     KindGit,
		Username: user,
		Upstream: upstream,
		Policy:   policy,
		Secret:   cred.Secret,
	}
}

// EntryRefFor derives the key_ref an entry should carry for a given keystore
// name. It is the same string the operator writes in broker config; it is here
// only so the CLI and the docs cannot disagree about the spelling.
func EntryRefFor(name string) string {
	return "key/" + strings.TrimPrefix(strings.TrimSpace(name), "key/")
}

// ReadStagedFile reads a staged credential file under the same discipline as
// the master key: regular file, not a symlink, not group/other readable. The
// content is returned to the caller, which must not log it.
func ReadStagedFile(path string) ([]byte, os.FileMode, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, fmt.Errorf("cred-import: staged file %s does not exist", path)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("cred-import: staged file unreadable")
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fi.Mode(), fmt.Errorf("cred-import: staged path %s is a symlink", path)
	}
	if !fi.Mode().IsRegular() {
		return nil, fi.Mode(), fmt.Errorf("cred-import: staged path %s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fi.Mode(), fmt.Errorf("cred-import: staged file %s mode %04o is group/other accessible", path, fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fi.Mode(), fmt.Errorf("cred-import: staged file unreadable")
	}
	return raw, fi.Mode(), nil
}
