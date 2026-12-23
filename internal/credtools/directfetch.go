package credtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// Direct-fetch lane mode (cred-broker S1, default off).
//
// When BRIDGE_CRED_DIRECT_FETCH is on, GitHub fetch traffic goes straight to
// github.com instead of traversing the broker git relay. The capability token
// still never reaches github.com: the helper asks the broker's
// POST /v1/capability/direct-fetch endpoint to exchange the capability for a
// short-lived, repository-scoped GitHub App installation token and emits that
// as x-access-token. Push stays on the broker relay (url.<broker>.pushInsteadOf)
// so ref_allow/protected-ref enforcement remains in the path.
//
// The flag is read by the installer (bridge cred install / spawn gate) and by
// the helper itself (env or the per-host helper argument `--direct` written
// into gitconfig). While it is off, the legacy broker insteadOf rewrite and
// host-gated helper behaviour are unchanged byte-for-byte.
const EnvDirectFetch = "BRIDGE_CRED_DIRECT_FETCH"

// DirectFetchEnabled reports whether the direct-fetch lane mode flag is on.
func DirectFetchEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv(EnvDirectFetch))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// cleanDirectFetchRepo validates the exact clean HTTPS GitHub URL shape the
// direct helper accepts. Anything with userinfo, query/fragment, encoded path
// separators, extra segments, non-443 ports, or a missing/odd path fails closed.
func cleanDirectFetchRepo(req gitCredRequest) (string, bool) {
	if req.URLInvalid {
		return "", false
	}
	if !strings.EqualFold(strings.TrimSpace(req.Protocol), "https") {
		return "", false
	}
	host := strings.TrimSpace(req.Host)
	if host == "" || strings.ContainsAny(host, "/\\?#@ \t\r\n") {
		return "", false
	}
	name := host
	port := ""
	if strings.HasPrefix(host, "[") {
		return "", false
	}
	if i := strings.LastIndex(host, ":"); i >= 0 {
		if strings.Count(host, ":") != 1 {
			return "", false
		}
		name, port = host[:i], host[i+1:]
		if port == "" {
			return "", false
		}
		n, err := strconv.Atoi(port)
		if err != nil || n != 443 {
			return "", false
		}
	}
	if !strings.EqualFold(name, GitHubHost) {
		return "", false
	}
	path := strings.TrimSpace(req.Path)
	if path == "" || strings.ContainsAny(path, "\\?#%\x00\r\n") {
		return "", false
	}
	path = strings.TrimPrefix(path, "/")
	path = strings.TrimSuffix(path, "/")
	path = strings.TrimSuffix(path, ".git")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || !validOwnerRepoPart(parts[0]) || !validOwnerRepoPart(parts[1]) {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}

func directFetchExchangeURL(rawBroker string) (string, bool) {
	raw := strings.TrimSpace(rawBroker)
	if raw == "" {
		raw = DefaultBrokerURL
	}
	u, ok := parseBrokerURL(raw)
	if !ok {
		return "", false
	}
	u.Path = strings.TrimRight(u.Path, "/") + credbroker.DirectFetchPath
	u.RawPath = ""
	return u.String(), true
}

func validCredentialOutputValue(v string, max int) bool {
	if v == "" || len(v) > max {
		return false
	}
	for _, r := range v {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// exchangeDirectFetchToken asks the broker to mint a repo-scoped installation
// token for this capability. It sends the capability only in the Authorization
// header (never URL/argv/log) and never forwards it across redirects.
func exchangeDirectFetchToken(ctx context.Context, brokerRaw, capabilityToken, repo string) (string, error) {
	if !strings.HasPrefix(capabilityToken, "cbt_") || !validCredentialOutputValue(capabilityToken, 4096) {
		return "", errors.New("direct fetch: invalid capability token shape")
	}
	endpoint, ok := directFetchExchangeURL(brokerRaw)
	if !ok {
		return "", errors.New("direct fetch: invalid broker URL")
	}
	body, err := json.Marshal(map[string]string{"repo": repo})
	if err != nil {
		return "", err
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+capabilityToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("direct fetch: redirect refused")
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("direct fetch: broker exchange failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("direct fetch: broker status %d", resp.StatusCode)
	}
	var out struct {
		Username string `json:"username"`
		Token    string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", errors.New("direct fetch: invalid broker response")
	}
	if !validCredentialOutputValue(out.Token, 4096) {
		return "", errors.New("direct fetch: broker returned empty token")
	}
	return out.Token, nil
}

func runDirectFetchHelper(req gitCredRequest, getenv func(string) string, stdout io.Writer) int {
	repo, ok := cleanDirectFetchRepo(req)
	if !ok {
		return 1
	}
	token := strings.TrimSpace(getenv(EnvCredToken))
	instToken, err := exchangeDirectFetchToken(context.Background(), getenv(EnvCredURL), token, repo)
	if err != nil {
		return 1
	}
	fmt.Fprintf(stdout, "username=%s\npassword=%s\n", DefaultCredUsername, instToken)
	return 0
}

// InstallDirectFetchRewrite writes the direct-fetch gitconfig contract:
//   - GitHub fetch stays on https://github.com (no broker insteadOf);
//   - GitHub push rewrites to the broker via url.<broker>.pushInsteadOf so
//     ref_allow remains enforced;
//   - exact github.com credential requests use useHttpPath and invoke the
//     helper with --direct, which exchanges the capability at the broker;
//   - the CNB rewrite remains broker-side as before.
//
// It never writes a credential.
func InstallDirectFetchRewrite(gitconfigPath, brokerURL string) error {
	prefix, ok := BrokerRemotePrefix(brokerURL)
	if !ok {
		return fmt.Errorf("credtools: invalid broker URL for direct-fetch git rewrite")
	}
	if err := EnsureGitConfig(gitconfigPath); err != nil {
		return err
	}
	// Remove our GitHub values from the broker insteadOf key so fetch no
	// longer goes through the broker; keep unrelated user insteadOf entries.
	if err := removeGitConfigValues(gitconfigPath, "url."+prefix+".insteadOf", func(v string) bool {
		return v == gitHubURLPrefix || v == gitHubSSHPrefix
	}); err != nil {
		return err
	}
	// Push still routes through the broker.
	pushKey := "url." + prefix + ".pushInsteadOf"
	if vals := gitConfigValues(gitconfigPath, pushKey); len(vals) != 2 ||
		!((vals[0] == gitHubURLPrefix && vals[1] == gitHubSSHPrefix) ||
			(vals[0] == gitHubSSHPrefix && vals[1] == gitHubURLPrefix)) {
		if err := gitConfigSet(gitconfigPath, "--replace-all", pushKey, gitHubURLPrefix); err != nil {
			return err
		}
		if err := gitConfigSet(gitconfigPath, "--add", pushKey, gitHubSSHPrefix); err != nil {
			return err
		}
	}
	const hostScope = "credential.https://github.com"
	if err := gitConfigSet(gitconfigPath, "--replace-all", hostScope+".helper", "!"+HelperName+" --direct"); err != nil {
		return err
	}
	if err := gitConfigSet(gitconfigPath, "--replace-all", hostScope+".useHttpPath", "true"); err != nil {
		return err
	}
	if err := InstallCredentialHelperRewrite(gitconfigPath); err != nil {
		return err
	}
	if err := installCNBRemoteRewrite(gitconfigPath, brokerURL); err != nil {
		return err
	}

	// Verify the persisted contract: no GitHub broker insteadOf values and
	// direct URL expansion does not resolve to the broker.
	for _, v := range gitConfigValues(gitconfigPath, "url."+prefix+".insteadOf") {
		if v == gitHubURLPrefix || v == gitHubSSHPrefix {
			return errors.New("credtools: direct-fetch gitconfig retained a GitHub broker insteadOf")
		}
	}
	if vals := gitConfigValues(gitconfigPath, pushKey); len(vals) != 2 {
		return errors.New("credtools: direct-fetch pushInsteadOf did not persist")
	}
	if vals := gitConfigValues(gitconfigPath, hostScope+".helper"); len(vals) != 1 || vals[0] != "!"+HelperName+" --direct" {
		return errors.New("credtools: direct-fetch GitHub helper did not persist")
	}
	if vals := gitConfigValues(gitconfigPath, hostScope+".useHttpPath"); len(vals) != 1 || !strings.EqualFold(vals[0], "true") {
		return errors.New("credtools: direct-fetch useHttpPath did not persist")
	}
	if err := verifyDirectFetchGitHubFetchURL(gitconfigPath); err != nil {
		return err
	}
	return nil
}

// cleanupDirectFetchRewrite removes the direct-only gitconfig keys so turning
// the flag back off restores the legacy broker contract. Only exact values
// written by InstallDirectFetchRewrite are removed; unrelated values stay.
func cleanupDirectFetchRewrite(gitconfigPath, prefix string) error {
	pushKey := "url." + prefix + ".pushInsteadOf"
	if err := removeGitConfigValues(gitconfigPath, pushKey, func(v string) bool {
		return v == gitHubURLPrefix || v == gitHubSSHPrefix
	}); err != nil {
		return err
	}
	const hostScope = "credential.https://github.com"
	directHelper := "!" + HelperName + " --direct"
	hadDirect := false
	for _, v := range gitConfigValues(gitconfigPath, hostScope+".helper") {
		if v == directHelper {
			hadDirect = true
		}
	}
	if err := removeGitConfigValues(gitconfigPath, hostScope+".helper", func(v string) bool {
		return v == directHelper
	}); err != nil {
		return err
	}
	if !hadDirect {
		return nil
	}
	return removeGitConfigValues(gitconfigPath, hostScope+".useHttpPath", func(v string) bool {
		return strings.EqualFold(v, "true")
	})
}

func removeGitConfigValues(path, key string, remove func(string) bool) error {
	vals := gitConfigValues(path, key)
	if len(vals) == 0 {
		return nil
	}
	kept := make([]string, 0, len(vals))
	for _, v := range vals {
		if !remove(v) {
			kept = append(kept, v)
		}
	}
	if len(kept) == len(vals) {
		return nil
	}
	if len(kept) == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", "config", "--file", path, "--unset-all", key)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = out
			// Exit 5 means the key is absent; only tolerate that after the
			// filter says all values were ours (a concurrent removal is fine).
			if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 5 {
				return nil
			}
			return fmt.Errorf("credtools: git config direct-fetch cleanup failed: %w", err)
		}
		return nil
	}
	if err := gitConfigSet(path, "--replace-all", key, kept[0]); err != nil {
		return err
	}
	for _, v := range kept[1:] {
		if err := gitConfigSet(path, "--add", key, v); err != nil {
			return err
		}
	}
	return nil
}

func verifyDirectFetchGitHubFetchURL(path string) error {
	const want = gitHubURLPrefix + "bridge-rewrite-check/repository.git"
	env := make([]string, 0)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
			env = append(env, v)
		}
	}
	env = append(env, "GIT_CONFIG_GLOBAL="+path, "GIT_CONFIG_NOSYSTEM=1", "GIT_DIR="+os.DevNull)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--get-url", want)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != want {
		return errors.New("credtools: direct-fetch GitHub URL did not resolve directly")
	}
	return nil
}
