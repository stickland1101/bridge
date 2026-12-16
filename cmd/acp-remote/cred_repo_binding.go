package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
)

// Repository binding for dispatch-time capabilities.
//
// A codeg folder is normally a git worktree. The capability must be scoped to
// that folder's repository, not to whichever repository happened to be in the
// static declaration (the production declaration is exact to bridge.git). We
// therefore resolve the folder repository first and keep the declaration only
// as a fallback for non-git folders. BRIDGE_CRED_REPO remains an explicit
// operator pin and wins over the folder.
//
// The folder's origin is a trusted local configuration in the control plane;
// the owner guard below prevents a folder with a typo/fork remote from
// silently escaping the owner named by the declaration. Exact repo bindings
// only: a resolved folder repo never contains a wildcard.

const (
	dispatchRepoSourceFolder      = "folder"
	dispatchRepoSourceFolderMap   = "folder-map"
	dispatchRepoSourceDeclaration = "declaration"

	credLeaseTokenMapMaxBytes = 1 << 20
	credFolderRepoMapMaxBytes = 1 << 20
)

// noteSessionCwd remembers the workspace codeg declared in session/new or
// session/load. Only an absolute path is accepted: every repo selector below
// resolves against a real control-plane folder, and a relative path would be
// interpreted relative to the possibly-placeholder process cwd.
func (r *acpRunner) noteSessionCwd(cwd string) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" || !filepath.IsAbs(cwd) {
		return
	}
	cwd = filepath.Clean(cwd)
	r.sessionCwdMu.Lock()
	r.sessionCwd = cwd
	r.sessionCwdMu.Unlock()
}

func (r *acpRunner) currentSessionCwd() string {
	if r == nil {
		return ""
	}
	r.sessionCwdMu.Lock()
	defer r.sessionCwdMu.Unlock()
	return r.sessionCwd
}

// sessionCwdFromLine extracts params.cwd from a raw session/new or
// session/load client line. It is deliberately side-effect free so the stdin
// pump can call it before any transform/forward decision.
func sessionCwdFromLine(line []byte) string {
	if _, _, cwd, ok := parseSessionNew(line); ok {
		return strings.TrimSpace(cwd)
	}
	if p, ok := parseSessionLoad(line); ok {
		return strings.TrimSpace(p.Cwd)
	}
	return ""
}

// selectDispatchRepo returns the exact repository a dispatch should be bound
// to, plus where the binding came from. It never returns a wildcard for a
// folder: a remote URL that is not a concrete repository is ignored.
//
// The session cwd (codeg's real workspace) is tried before the process cwd
// because production codeg may spawn acp-remote with -cwd /tmp. A non-git
// workspace can still be bound through the operator-owned folder map.
//
// multiRepo means the runner has per-repo leases or a folder map. In that
// deployment the declaration is not a safe fallback: binding a colab task to
// bridge (or vice versa) is exactly the repo-not-allowed failure this path
// exists to prevent. It therefore refuses instead of silently minting the
// declaration's repo. Legacy single-repo deployments keep the fallback.
func selectDispatchRepo(ctx context.Context, sessionCwd, localCwd, declared string, pinned bool, folderRepos map[string]string, multiRepo bool) (repo, source string, err error) {
	declared = strings.TrimSpace(declared)
	if pinned {
		if declared == "" {
			return "", "", nil
		}
		return declared, dispatchRepoSourceDeclaration, nil
	}
	resolveAt := func(cwd string) (string, string, bool, error) {
		cwd = strings.TrimSpace(cwd)
		if cwd == "" {
			return "", "", false, nil
		}
		if rawURL, ok := gitOriginURL(ctx, cwd); ok {
			folderRepo, rerr := repoFromRemoteURL(rawURL)
			if rerr == nil {
				if derr := checkDeclaredOwner(declared, folderRepo); derr != nil {
					return "", "", false, derr
				}
				return folderRepo, dispatchRepoSourceFolder, true, nil
			}
		}
		if folderRepo, ok := folderRepoForPath(folderRepos, cwd); ok {
			if derr := checkDeclaredOwner(declared, folderRepo); derr != nil {
				return "", "", false, derr
			}
			return folderRepo, dispatchRepoSourceFolderMap, true, nil
		}
		return "", "", false, nil
	}
	lastCwd := ""
	for _, cwd := range []string{sessionCwd, localCwd} {
		clean := strings.TrimSpace(cwd)
		if clean == "" || clean == lastCwd {
			continue
		}
		lastCwd = clean
		repo, source, ok, rerr := resolveAt(clean)
		if rerr != nil {
			return "", "", rerr
		}
		if ok {
			return repo, source, nil
		}
	}
	if declared != "" {
		if multiRepo {
			return "", "", fmt.Errorf("cannot resolve task target repository from session cwd %q or process cwd %q; refusing to fall back to declaration %q in a multi-repo deployment",
				strings.TrimSpace(sessionCwd), strings.TrimSpace(localCwd), declared)
		}
		return declared, dispatchRepoSourceDeclaration, nil
	}
	return "", "", nil
}

// lockPlacementRepo resolves the task identity once, before a placement can
// mint. A declaration alone is not evidence of the task's workspace. A
// known, usable session cwd takes precedence over the runner's cwd, including
// when it fails to resolve: do not quietly bind to a different workspace.
func (r *acpRunner) lockPlacementRepo(ctx context.Context) (string, string, error) {
	d := r.credDispatch
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.taskRepo != "" {
		return d.taskRepo, d.repoSource, nil
	}
	cfg := d.cfg
	if cfg.RepoPinned {
		repo, err := credbroker.NormalizeRepoBinding(cfg.Spec.Repo)
		if err != nil {
			return "", "", err
		}
		d.taskRepo, d.repoSource = repo, "pin"
		return d.taskRepo, d.repoSource, nil
	}
	usable := func(dir string) bool { return filepath.IsAbs(dir) && !unsafeWorkspaceRoot(dir) }
	dir := r.currentSessionCwd()
	if !usable(dir) {
		dir = r.cfg.localCwd
	}
	if !usable(dir) {
		return "", "", fmt.Errorf("cred-placement: a task workspace or explicit %s is required", envCredRepo)
	}
	var repo, source string
	if origin, ok := placementGitOrigin(ctx, dir); ok {
		var valid bool
		repo, valid = placementOriginRepo(cfg.BrokerURL, origin)
		if !valid {
			return "", "", fmt.Errorf("cred-placement: task origin is not a supported GitHub repository")
		}
		source = dispatchRepoSourceFolder
	} else if mapped, ok := folderRepoForPath(cfg.FolderRepos, dir); ok {
		repo, source = mapped, dispatchRepoSourceFolderMap
	} else {
		return "", "", fmt.Errorf("cred-placement: no task origin or folder mapping for %q; set %s or pass the task cwd", dir, envCredRepo)
	}
	if err := checkDeclaredOwner(cfg.Spec.Repo, repo); err != nil {
		return "", "", err
	}
	d.taskRepo, d.repoSource = repo, source
	return repo, source, nil
}

func placementGitOrigin(ctx context.Context, dir string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "config", "--local", "--no-includes", "--get-all", "remote.origin.url")
	cmd.Env = []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err == nil
}

// Only a GitHub URL or its configured broker equivalent is evidence of the
// repo. Do not infer an authorized repo from the path of an arbitrary host.
func placementOriginRepo(brokerURL, origin string) (string, bool) {
	prefix, ok := credtools.BrokerRemotePrefix(brokerURL)
	if !ok {
		return "", false
	}
	remote, ok := credtools.BrokerGitRemote(brokerURL, origin)
	if !ok {
		return "", false
	}
	return canonicalRepo(strings.TrimPrefix(remote, prefix))
}

// credFolderRepoMap is the operator-owned mapping for workspaces that are not
// git worktrees (for example the control-plane newapi folder). Mapping a folder
// to an exact repo keeps the capability an exact single-repo binding; wildcards
// are rejected by NormalizeRepoBinding.
type credFolderRepoMap struct {
	Version int               `json:"version,omitempty"`
	Folders map[string]string `json:"folders"`
}

func parseFolderRepoMap(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len(raw) > credFolderRepoMapMaxBytes {
		return nil, fmt.Errorf("folder repo map is larger than %d bytes", credFolderRepoMapMaxBytes)
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var f credFolderRepoMap
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("parse folder repo map: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("parse folder repo map: trailing JSON value")
		}
		return nil, fmt.Errorf("parse folder repo map: %w", err)
	}
	if f.Version != 0 && f.Version != 1 {
		return nil, fmt.Errorf("folder repo map version %d is unsupported", f.Version)
	}
	if len(f.Folders) == 0 {
		return nil, fmt.Errorf("folder repo map has no folders")
	}
	out := make(map[string]string, len(f.Folders))
	for rawFolder, rawRepo := range f.Folders {
		folder := strings.TrimSpace(rawFolder)
		if folder == "" || !filepath.IsAbs(folder) {
			return nil, fmt.Errorf("folder repo map folder %q must be absolute", rawFolder)
		}
		if filepath.Clean(folder) != folder {
			return nil, fmt.Errorf("folder repo map folder %q is not clean", rawFolder)
		}
		if folder == string(filepath.Separator) {
			return nil, fmt.Errorf("folder repo map must not map the filesystem root")
		}
		repo, err := credbroker.NormalizeRepoBinding(rawRepo)
		if err != nil {
			return nil, fmt.Errorf("folder repo map folder %q: %w", folder, err)
		}
		if _, dup := out[folder]; dup {
			return nil, fmt.Errorf("folder repo map has duplicate folder %q", folder)
		}
		out[folder] = repo
	}
	return out, nil
}

// folderRepoForPath returns the longest mapping whose folder contains path
// (path == folder or path is below it).
func folderRepoForPath(folders map[string]string, path string) (string, bool) {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) || len(folders) == 0 {
		return "", false
	}
	path = filepath.Clean(path)
	bestFolder, bestRepo := "", ""
	for folder, repo := range folders {
		if path != folder && !strings.HasPrefix(path, folder+string(filepath.Separator)) {
			continue
		}
		if len(folder) > len(bestFolder) {
			bestFolder, bestRepo = folder, repo
		}
	}
	if bestFolder == "" {
		return "", false
	}
	return bestRepo, true
}

// checkDeclaredOwner refuses a folder repository whose owner differs from the
// declaration's owner. A declaration may be a wildcard repo under an exact
// owner; the owner segment is still meaningful. Unparseable legacy
// declarations are left to the broker to reject rather than turning them into
// a folder-selection failure.
func checkDeclaredOwner(declared, folderRepo string) error {
	declared = strings.TrimSpace(declared)
	if declared == "" {
		return nil
	}
	declaredOwner, err := credbroker.RepoBindingOwner(declared)
	if err != nil {
		return nil
	}
	folderOwner, err := credbroker.RepoBindingOwner(folderRepo)
	if err != nil {
		return err
	}
	if declaredOwner != folderOwner {
		return fmt.Errorf("folder repo %q owner %q differs from declared owner %q", folderRepo, folderOwner, declaredOwner)
	}
	return nil
}

// gitOriginURL reads the worktree's local origin without consulting global
// git config. It is intentionally bounded: this runs on the dispatch path and
// a broken repository must not stall a lane.
func gitOriginURL(ctx context.Context, dir string) (string, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "git", "-C", dir, "config", "--local", "--get", "remote.origin.url").Output()
	if err != nil {
		return "", false
	}
	raw := strings.TrimSpace(string(out))
	return raw, raw != ""
}

// repoFromRemoteURL extracts owner/repo.git from the common remote forms:
// https(s), ssh/git URLs, scp-like git@host:owner/repo, and a bare
// owner/repo.git. Local filesystem remotes are refused; they do not identify a
// GitHub repository and must not be guessed from a parent directory name.
func repoFromRemoteURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("remote URL is empty")
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\`) ||
		strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, "~") {
		return "", fmt.Errorf("remote URL is a local path")
	}

	pathPart := raw
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" {
		switch u.Scheme {
		case "file":
			return "", fmt.Errorf("remote URL uses file scheme")
		case "http", "https", "ssh", "git":
			if u.Host == "" {
				return "", fmt.Errorf("remote URL has no host")
			}
			pathPart = u.Path
		default:
			// scp-like host:path is parsed as an opaque URL by net/url.
			if u.Opaque != "" && u.Host == "" {
				pathPart = u.Opaque
			} else {
				pathPart = u.Path
			}
		}
	} else if i := strings.Index(raw, ":"); i > 0 && !strings.ContainsAny(raw[:i], `/\`) {
		// git@host:owner/repo.git (net/url rejects the '@' before the colon).
		pathPart = raw[i+1:]
	}

	pathPart = strings.Trim(pathPart, "/")
	if pathPart == "" {
		return "", fmt.Errorf("remote URL has no repository path")
	}
	parts := strings.Split(pathPart, "/")
	if len(parts) < 2 {
		return "", fmt.Errorf("remote URL does not name owner/repo")
	}
	owner, repo := parts[len(parts)-2], parts[len(parts)-1]
	if owner == "" || repo == "" {
		return "", fmt.Errorf("remote URL has an empty owner or repository segment")
	}
	return credbroker.NormalizeRepoBinding(owner + "/" + repo)
}

// credLeaseTokenMapFile is the operator-owned map from an exact repository to
// the 0600 token file of the parent lease that covers it. It is deliberately
// separate from the declaration: the declaration describes one fallback
// scope, while four exact leases (bridge, colab-lab, one-agent, newapi) each
// have their own token file.
type credLeaseTokenMapFile struct {
	Version int               `json:"version,omitempty"`
	Tokens  map[string]string `json:"tokens"`
}

// parseLeaseTokenMapFile validates the map at startup. Token contents are not
// read here; the selected file is read and mode-checked on every dispatch so
// lease rotation takes effect without restarting the runner.
func parseLeaseTokenMapFile(path string) (map[string]string, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("lease token map path must be absolute")
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("lease token map: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("lease token map must not be a symlink")
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("lease token map is not a regular file")
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("lease token map mode %04o is not 0600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lease token map: %w", err)
	}
	if len(raw) > credLeaseTokenMapMaxBytes {
		return nil, fmt.Errorf("lease token map is larger than %d bytes", credLeaseTokenMapMaxBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f credLeaseTokenMapFile
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("parse lease token map: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("parse lease token map: trailing JSON value")
		}
		return nil, fmt.Errorf("parse lease token map: %w", err)
	}
	if f.Version != 0 && f.Version != 1 {
		return nil, fmt.Errorf("lease token map version %d is unsupported", f.Version)
	}
	if len(f.Tokens) == 0 {
		return nil, fmt.Errorf("lease token map has no tokens")
	}
	out := make(map[string]string, len(f.Tokens))
	for rawRepo, rawPath := range f.Tokens {
		repo, err := credbroker.NormalizeRepoBinding(rawRepo)
		if err != nil {
			return nil, fmt.Errorf("lease token map repo %q: %w", rawRepo, err)
		}
		if _, dup := out[repo]; dup {
			return nil, fmt.Errorf("lease token map has duplicate repo %q", repo)
		}
		tokenPath := strings.TrimSpace(rawPath)
		if tokenPath == "" {
			return nil, fmt.Errorf("lease token map repo %q has an empty token path", repo)
		}
		if !filepath.IsAbs(tokenPath) {
			return nil, fmt.Errorf("lease token map repo %q token path must be absolute", repo)
		}
		if filepath.Clean(tokenPath) != tokenPath {
			return nil, fmt.Errorf("lease token map repo %q token path is not clean", repo)
		}
		out[repo] = tokenPath
	}
	return out, nil
}

// leaseTokenFileForRepo chooses the parent lease token for the selected repo.
//
//   - A mapped exact repo always uses its own token.
//   - A folder repo that is not mapped and does not equal the declaration's
//     exact repo is refused rather than handed the declaration's token: that
//     would turn a missing mapping into an opaque broker 403.
//   - The single BRIDGE_CRED_LEASE_TOKEN_FILE remains the fallback for the
//     declaration repo and for non-git folders, preserving the old setup.
func folderDerivedRepoSource(source string) bool {
	return source == dispatchRepoSourceFolder || source == dispatchRepoSourceFolderMap
}

func (c credDispatchConfig) leaseTokenFileForRepo(repo, source string) (string, error) {
	repo = strings.TrimSpace(repo)
	if len(c.LeaseTokenFiles) > 0 {
		if canonical, ok := canonicalRepo(repo); ok {
			if p, ok := c.LeaseTokenFiles[canonical]; ok {
				return p, nil
			}
		}
		if folderDerivedRepoSource(source) && !repoMatchesDeclaration(repo, c.Spec.Repo) {
			return "", fmt.Errorf("no lease token mapped for folder repo %q", repo)
		}
	}
	if c.LeaseTokenFile != "" {
		if folderDerivedRepoSource(source) && repo != "" &&
			!repoMatchesDeclaration(repo, c.Spec.Repo) {
			return "", fmt.Errorf("folder repo %q differs from declared repo %q; add a lease token map entry",
				repo, strings.TrimSpace(c.Spec.Repo))
		}
		return c.LeaseTokenFile, nil
	}
	return "", fmt.Errorf("no lease token file configured for repo %q", repo)
}

func canonicalRepo(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	repo, err := credbroker.NormalizeRepoBinding(raw)
	if err != nil {
		return "", false
	}
	return repo, true
}

func repoMatchesDeclaration(repo, declared string) bool {
	declared = strings.TrimSpace(declared)
	if declared == "" {
		return false
	}
	if isWildcardRepoBinding(declared) {
		// The single fallback token may be backed by a wildcard lease; the
		// broker still narrows the child to the concrete folder repo.
		return true
	}
	a, ok := canonicalRepo(repo)
	if !ok {
		return false
	}
	b, ok := canonicalRepo(declared)
	if !ok {
		return false
	}
	return a == b
}

func isWildcardRepoBinding(raw string) bool {
	parts := strings.Split(strings.TrimSpace(raw), "/")
	return len(parts) == 2 && strings.Contains(parts[1], "*")
}
