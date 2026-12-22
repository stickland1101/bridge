// Git credential helper: the only lane-side piece that speaks git.
//
// It answers a git credential request from the token in the environment:
//
//	git config --global credential.helper '!cred-git-helper'
//	export BRIDGE_CRED_TOKEN=cbt_...
//
// or, on a lane that only ever receives the single `bridge` binary:
//
//	git config --global credential.helper '!/usr/local/bin/bridge cred-git-helper'
//
// The token never touches .git/config, the remote URL, argv or disk; it is
// read from BRIDGE_CRED_TOKEN when git asks for a credential. Nothing is
// printed on failure, so a missing token degrades to "no credential" instead
// of a confusing interactive prompt.
//
// Host gating (fix/cred-helper-cbt-remote-20261215): a capability token
// (cbt_...) is a *broker* credential, not a GitHub credential. The broker
// exchanges it for the scoped upstream secret server-side; GitHub rejects
// cbt_ presented directly ("Invalid username or token"). The helper must
// therefore never hand a capability token to github.com (or any other
// non-broker host). It returns the token only when the request host matches
// the broker host in BRIDGE_CRED_URL. A lane reaches the broker through the
// rewritten remote form:
//
//	BRIDGE_CRED_URL=https://code.stickland.top/v1/cred
//	github: https://github.com/<owner>/<repo>.git
//	broker: https://code.stickland.top/v1/cred/v1/git/git/github/<owner>/<repo>.git
//
// The rewrite is installed in the lane's global gitconfig as a prefix
// insteadOf (see InstallBrokerRemoteRewrite, driven by the spawn gate /
// `bridge cred refresh-lane`):
//
//	url.<broker>/v1/git/git/github/.insteadOf = https://github.com/
//	url.<broker>/v1/git/git/github/.insteadOf = git@github.com:
//
// so `git clone https://github.com/<owner>/<repo>.git` actually talks to the
// broker, the helper sees the broker host, and the token never reaches
// github.com. The broker still enforces repo/ref scope itself (403
// repo-not-allowed / protected-ref / scope-exceeded); host gating here is
// defence in depth, not a substitute for broker authorization.
//
// Legacy exception: a non-capability token (a direct PAT / installation
// token for the standalone helper) with no BRIDGE_CRED_URL configured keeps
// the historical behaviour (any host). As soon as BRIDGE_CRED_URL is set —
// i.e. this is a capability-plane lane — every token is broker-host-only.
//
// The same code backs cmd/cred-git-helper and `bridge cred git-helper`.
package credtools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// EnvCredToken is the capability token variable git's helper reads; never rename it.
const EnvCredToken = "BRIDGE_CRED_TOKEN"
const EnvCredUsername = "BRIDGE_CRED_USERNAME"

// EnvCredURL is the broker base URL; its host is the only host a cbt_ may be handed to.
const EnvCredURL = "BRIDGE_CRED_URL"

// Direct fetch mode (default off): when BRIDGE_CRED_DIRECT=on, a github.com
// credential request is exchanged at the broker's capability-gated mint
// endpoint for a short-lived installation token. BRIDGE_CRED_DIRECT_OP selects
// the mint operation ("fetch" default -> contents:read, "push" ->
// contents:write). The capability token is still sent only to the broker host.
const EnvCredDirect = "BRIDGE_CRED_DIRECT"
const EnvCredDirectOp = "BRIDGE_CRED_DIRECT_OP"
const directMintPath = "/v1/git/mint"

// DefaultBrokerURL is the canonical capability broker base used when a lane
// has no BRIDGE_CRED_URL. The broker is shared lane infrastructure, not a
// per-lane secret: without this fallback, a clean lane that only carries the
// capability helper skipped the insteadOf rewrite and cloned GitHub directly.
const DefaultBrokerURL = "https://code.stickland.top/v1/cred"

// EffectiveBrokerURL trims raw and falls back to DefaultBrokerURL when raw is
// empty. Explicit non-empty values are preserved unchanged so invalid input is
// rejected rather than silently replaced.
func EffectiveBrokerURL(raw string) string {
	if u := strings.TrimSpace(raw); u != "" {
		return u
	}
	return DefaultBrokerURL
}

// DefaultCredUsername is reported when the lane does not override it.
const DefaultCredUsername = "x-access-token"

// GitHubHost is the upstream host a capability token must never be sent to.
const GitHubHost = "github.com"

// BrokerGitEntryPath is the broker git relay entry path: <BRIDGE_CRED_URL>/v1/git/git/github/<owner>/<repo>.git.
const BrokerGitEntryPath = "/v1/git/git/github/"

const (
	gitHubURLPrefix = "https://github.com/"
	gitHubSSHPrefix = "git@github.com:"
)

var capabilityTokenPrefixes = []string{"cbt_", "cbk_"}

func isCapabilityToken(tok string) bool {
	for _, p := range capabilityTokenPrefixes {
		if strings.HasPrefix(tok, p) {
			return true
		}
	}
	return false
}

type gitCredRequest struct {
	Protocol   string
	Host       string
	Path       string
	Username   string
	URLInvalid bool
}

func hostnameOf(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.TrimSuffix(host, "]")
}

func isGitHubHost(hostname string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	return h == GitHubHost || strings.HasSuffix(h, "."+GitHubHost)
}

func parseBrokerURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, '#') || hasURLWhitespace(raw) {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || hasURLWhitespace(u.Path) {
		return nil, false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, false
	}
	return u, true
}

func hasURLWhitespace(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0
}

func brokerBasePrefix(brokerURL string) (string, bool) {
	return brokerEntryPrefix(brokerURL, BrokerGitEntryPath)
}

// BrokerRemotePrefix returns the insteadOf replacement prefix for GitHub remotes.
func BrokerRemotePrefix(brokerURL string) (string, bool) {
	return brokerBasePrefix(brokerURL)
}

func validOwnerRepoPart(s string) bool {
	if s == "" || s == "." || s == ".." || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

func parseGitHubRemote(remote string) (owner, repo string, ok bool) {
	remote = strings.TrimSpace(remote)
	if remote == "" || strings.ContainsAny(remote, " \t\r\n") {
		return "", "", false
	}
	rest := ""
	switch {
	case strings.HasPrefix(remote, "git@"+GitHubHost+":"):
		rest = strings.TrimPrefix(remote, "git@"+GitHubHost+":")
	case strings.HasPrefix(remote, "ssh://git@"+GitHubHost+"/"):
		rest = strings.TrimPrefix(remote, "ssh://git@"+GitHubHost+"/")
	case strings.HasPrefix(remote, "https://"+GitHubHost+"/"), strings.HasPrefix(remote, "http://"+GitHubHost+"/"):
		i := strings.Index(remote, "://")
		rest = remote[i+3+len(GitHubHost)+1:]
	case strings.HasPrefix(remote, GitHubHost+"/"):
		rest = strings.TrimPrefix(remote, GitHubHost+"/")
	default:
		return "", "", false
	}
	if strings.ContainsAny(rest, "?#@") {
		return "", "", false
	}
	rest = strings.TrimSuffix(rest, "/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return "", "", false
	}
	owner, repo = parts[0], parts[1]
	repo = strings.TrimSuffix(repo, ".git")
	if repo == "" {
		repo = parts[1]
	}
	if !validOwnerRepoPart(owner) || !validOwnerRepoPart(repo) {
		return "", "", false
	}
	return owner, repo, true
}

// BrokerGitRemote rewrites a GitHub remote to broker form; idempotent for broker form; rejects non-GitHub/extra segments/embedded creds.
func BrokerGitRemote(brokerURL, remote string) (string, bool) {
	prefix, ok := brokerBasePrefix(brokerURL)
	if !ok {
		return "", false
	}
	if strings.HasPrefix(strings.TrimSpace(remote), prefix) {
		if _, _, ok := parseGitHubRemote(brokerEntryToGitHub(strings.TrimSpace(remote), prefix)); ok {
			return strings.TrimSpace(remote), true
		}
		return "", false
	}
	owner, repo, ok := parseGitHubRemote(remote)
	if !ok {
		return "", false
	}
	return prefix + owner + "/" + repo + ".git", true
}

func brokerEntryToGitHub(remote, prefix string) string {
	return gitHubURLPrefix + strings.TrimPrefix(remote, prefix)
}

// EnsureGitConfig bootstraps the file before Git writes it. Git's lock-and-rename
// preserves an existing file's mode. Never truncate, chmod, or follow a symlink
// at the target path; concurrent initializers can safely reuse the new file.
func EnsureGitConfig(path string) error {
	check := func() error {
		fi, err := os.Lstat(path)
		if err == nil && !fi.Mode().IsRegular() {
			return errors.New("credtools: Git config must be a regular file")
		}
		return err
	}
	if err := check(); !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return check()
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// InstallCredentialHelperRewrite ensures gitconfigPath selects the capability
// credential helper and does not retain a staged credential store. Existing
// accepted spellings are preserved; it never writes a credential.
func InstallCredentialHelperRewrite(gitconfigPath string) error {
	if err := EnsureGitConfig(gitconfigPath); err != nil {
		return err
	}
	const key = "credential.helper"
	if ok, _ := gitHelperOK(gitConfigValues(gitconfigPath, key)); !ok {
		if err := gitConfigSet(gitconfigPath, "--replace-all", key, "!"+HelperName); err != nil {
			return err
		}
	}
	if ok, detail := gitHelperOK(gitConfigValues(gitconfigPath, key)); !ok {
		return fmt.Errorf("credtools: credential helper rewrite failed: %s", detail)
	}
	return nil
}

// InstallBrokerRemoteRewrite bootstraps and verifies GitHub and CNB insteadOf
// rules in gitconfigPath. It never writes a credential.
func InstallBrokerRemoteRewrite(gitconfigPath, brokerURL string) error {
	prefix, ok := brokerBasePrefix(brokerURL)
	if !ok {
		return fmt.Errorf("credtools: invalid broker URL for git remote rewrite")
	}
	if err := EnsureGitConfig(gitconfigPath); err != nil {
		return err
	}
	if err := installInsteadOf(gitconfigPath, prefix, gitHubURLPrefix, gitHubSSHPrefix); err != nil {
		return err
	}
	// A flag-off refresh may follow a direct-fetch canary on the same lane:
	// drop the direct-only keys so the legacy contract is fully restored.
	if err := cleanupDirectFetchRewrite(gitconfigPath, prefix); err != nil {
		return err
	}
	return installCNBRemoteRewrite(gitconfigPath, brokerURL)
}

// verifyInsteadOf asks a fresh Git process to expand each remote offline.
// Isolate it from local, system, and injected config so only persisted rules
// can satisfy the audit. Do not report Git output (it can contain credentials).
func verifyInsteadOf(path, prefix string, upstreams ...string) error {
	const suffix = "bridge-rewrite-check/repository.git"
	env := make([]string, 0)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
			env = append(env, v)
		}
	}
	env = append(env, "GIT_CONFIG_GLOBAL="+path, "GIT_CONFIG_NOSYSTEM=1", "GIT_DIR="+os.DevNull)
	for _, upstream := range upstreams {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, "git", "ls-remote", "--get-url", upstream+suffix)
		cmd.Env = env
		out, err := cmd.Output()
		cancel()
		if err != nil || strings.TrimSpace(string(out)) != prefix+suffix {
			return errors.New("credtools: Git insteadOf rewrite did not resolve to the broker")
		}
	}
	return nil
}

func gitConfigValues(path, key string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "config", "--file", path, "--get-all", key).Output()
	if err != nil {
		return nil
	}
	var vals []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			vals = append(vals, l)
		}
	}
	return vals
}

func gitConfigSet(path, op, key, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "config", "--file", path, op, key, value)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = out
		return fmt.Errorf("credtools: git config rewrite failed: %w", err)
	}
	return nil
}

func hostMatchesBroker(reqHost string, broker *url.URL, reqProtocol string) bool {
	if broker == nil {
		return false
	}
	reqHost = strings.TrimSpace(reqHost)
	if reqHost == "" {
		return false
	}
	reqName := strings.ToLower(hostnameOf(reqHost))
	brokerName := strings.ToLower(broker.Hostname())
	if reqName == "" || reqName != brokerName {
		return false
	}
	// Effective ports must match exactly: a broker URL without a port means
	// the scheme default (443/80), so host:8443 is a different origin and
	// must not receive the token.
	_, reqPort, _ := net.SplitHostPort(reqHost)
	brokerPort := broker.Port()
	if brokerPort == "" {
		if broker.Scheme == "https" {
			brokerPort = "443"
		} else {
			brokerPort = "80"
		}
	}
	if reqPort == "" {
		// git omits the port only when it is the scheme default.
		switch reqProtocol {
		case "http":
			reqPort = "80"
		case "https", "":
			if broker.Scheme == "http" && reqProtocol == "" {
				reqPort = "80"
			} else {
				reqPort = "443"
			}
		default:
			reqPort = brokerPort
		}
	}
	return reqPort == brokerPort
}

func tokenAllowedForRequest(token string, req gitCredRequest, brokerURL string) bool {
	if token == "" {
		return false
	}
	if req.Protocol != "" && req.Protocol != "https" && req.Protocol != "http" {
		return false
	}
	broker, brokerOK := parseBrokerURL(brokerURL)
	if brokerOK {
		return hostMatchesBroker(req.Host, broker, req.Protocol)
	}
	if strings.TrimSpace(brokerURL) != "" {
		return !isCapabilityToken(token)
	}
	if isCapabilityToken(token) {
		return false
	}
	_ = isGitHubHost(hostnameOf(req.Host))
	return true
}

// RunGitHelper implements the git credential-helper protocol; a token that must not go to the requesting host yields silence (exit 0).
// In direct-fetch mode (env flag or the per-host helper argument --direct),
// an exact clean HTTPS github.com request exchanges the capability at the
// broker for a repo-scoped installation token; malformed/mismatched paths or
// exchange failures fail closed with exit 1 and no output.
func RunGitHelper(args []string, getenv func(string) string, stdin io.Reader, stdout io.Writer) int {
	op := ""
	directArg := false
	for _, a := range args {
		if a == "--direct" {
			directArg = true
			continue
		}
		if op == "" {
			op = a
		}
	}
	directMode := directArg || DirectFetchEnabled(getenv)
	token := strings.TrimSpace(getenv(EnvCredToken))
	user := strings.TrimSpace(getenv(EnvCredUsername))
	if user == "" {
		user = DefaultCredUsername
	}
	var req gitCredRequest
	if stdin != nil {
		sc := bufio.NewScanner(stdin)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				break
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "protocol":
				req.Protocol = strings.TrimSpace(v)
			case "host":
				req.Host = strings.TrimSpace(v)
			case "path":
				req.Path = strings.TrimSpace(v)
			case "username":
				req.Username = strings.TrimSpace(v)
			case "url":
				rawURL := strings.TrimSpace(v)
				u, err := url.Parse(rawURL)
				if err == nil && u.Host != "" {
					if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(strings.ToLower(rawURL), "%") {
						req.URLInvalid = true
					}
					if req.Protocol == "" {
						req.Protocol = u.Scheme
					}
					if req.Host == "" {
						req.Host = u.Host
					}
					if req.Path == "" {
						req.Path = strings.TrimPrefix(u.Path, "/")
					}
				} else {
					req.URLInvalid = true
				}
			}
		}
	}
	switch op {
	case "get":
		if directMode && strings.EqualFold(hostnameOf(req.Host), GitHubHost) {
			return runDirectFetchHelper(req, getenv, stdout)
		}
		if directModeEnabled(getenv(EnvCredDirect)) && strings.EqualFold(hostnameOf(req.Host), GitHubHost) {
			if minted, ok := directMintCredential(token, req, getenv); ok {
				fmt.Fprintf(stdout, "username=%s\npassword=%s\n", DefaultCredUsername, minted)
			}
			return 0
		}
		if !tokenAllowedForRequest(token, req, getenv(EnvCredURL)) {
			return 0
		}
		fmt.Fprintf(stdout, "username=%s\npassword=%s\n", user, token)
	case "store", "erase":
	}
	return 0
}

func directModeEnabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "1", "true", "yes":
		return true
	default:
		return false
	}
}

type directMintWireRequest struct {
	Repo string `json:"repo"`
	Op   string `json:"op"`
}

type directMintWireResponse struct {
	Token string `json:"token"`
	Repo  string `json:"repo"`
	Op    string `json:"op"`
}

// directMintCredential exchanges the capability token for a short-lived
// installation token at the broker. Any failure is silent (false): the helper
// never leaks a credential or breaks the git command.
func directMintCredential(token string, req gitCredRequest, getenv func(string) string) (string, bool) {
	if !isCapabilityToken(token) {
		return "", false
	}
	if req.Protocol != "" && req.Protocol != "https" && req.Protocol != "http" {
		return "", false
	}
	op := strings.ToLower(strings.TrimSpace(getenv(EnvCredDirectOp)))
	if op == "" {
		op = "fetch"
	}
	if op != "fetch" && op != "push" {
		return "", false
	}
	path := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(req.Path), "/"), "/")
	if path == "" || strings.ContainsAny(path, "?#@ \t\r\n") {
		return "", false
	}
	parts := strings.Split(path, "/")
	if len(parts) != 2 {
		return "", false
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !validOwnerRepoPart(owner) || !validOwnerRepoPart(repo) {
		return "", false
	}
	repoBinding := owner + "/" + repo

	rawBroker := getenv(EnvCredURL)
	if strings.TrimSpace(rawBroker) == "" {
		rawBroker = EffectiveBrokerURL(rawBroker)
	}
	broker, ok := parseBrokerURL(rawBroker)
	if !ok {
		return "", false
	}
	brokerHost := strings.ToLower(broker.Hostname())
	if brokerHost == GitHubHost || strings.HasSuffix(brokerHost, "."+GitHubHost) {
		return "", false
	}
	target := *broker
	target.Path = strings.TrimRight(target.Path, "/") + directMintPath
	target.RawPath = ""
	target.RawQuery = ""
	target.ForceQuery = false

	body, err := json.Marshal(directMintWireRequest{Repo: repoBinding, Op: op})
	if err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), strings.NewReader(string(body)))
	if err != nil {
		return "", false
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return "", false
	}
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", false
	}
	var minted directMintWireResponse
	if err := json.Unmarshal(rawResp, &minted); err != nil {
		return "", false
	}
	minted.Token = strings.TrimSpace(minted.Token)
	if minted.Token == "" || strings.ContainsAny(minted.Token, " \t\r\n") ||
		minted.Repo != repoBinding || minted.Op != op {
		return "", false
	}
	return minted.Token, true
}
