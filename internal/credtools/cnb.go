package credtools

import (
	"fmt"
	"strings"
)

// CNB is the second git upstream the capability plane knows about. CNB write
// credentials live in the broker keystore (entry git/cnb), never in a lane
// file or argv; the lane reaches them through the same broker git relay as
// GitHub.
const (
	CNBHost            = "cnb.cool"
	BrokerCNBEntryPath = "/v1/git/git/cnb/"

	cnbURLPrefix = "https://cnb.cool/"
	cnbSSHPrefix = "git@cnb.cool:"
)

// brokerEntryPrefix returns <broker>/v1/git/git/<entry>/ regardless of the
// broker path prefix.
func brokerEntryPrefix(brokerURL, entryPath string) (string, bool) {
	u, ok := parseBrokerURL(brokerURL)
	if !ok {
		return "", false
	}
	base := strings.TrimRight(u.EscapedPath(), "/")
	if i := strings.Index(base, "/v1/git/"); i >= 0 {
		base = base[:i]
	}
	return u.Scheme + "://" + u.Host + base + entryPath, true
}

// BrokerCNBRemotePrefix returns the insteadOf replacement prefix for CNB remotes.
func BrokerCNBRemotePrefix(brokerURL string) (string, bool) {
	return brokerEntryPrefix(brokerURL, BrokerCNBEntryPath)
}

func parseCNBRemote(remote string) (owner, repo string, ok bool) {
	remote = strings.TrimSpace(remote)
	if remote == "" || strings.ContainsAny(remote, " \t\r\n") {
		return "", "", false
	}
	rest := ""
	switch {
	case strings.HasPrefix(remote, "git@"+CNBHost+":"):
		rest = strings.TrimPrefix(remote, "git@"+CNBHost+":")
	case strings.HasPrefix(remote, "ssh://git@"+CNBHost+"/"):
		rest = strings.TrimPrefix(remote, "ssh://git@"+CNBHost+"/")
	case strings.HasPrefix(remote, "https://"+CNBHost+"/"), strings.HasPrefix(remote, "http://"+CNBHost+"/"):
		i := strings.Index(remote, "://")
		rest = remote[i+3+len(CNBHost)+1:]
	case strings.HasPrefix(remote, CNBHost+"/"):
		rest = strings.TrimPrefix(remote, CNBHost+"/")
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
	owner, repo = parts[0], strings.TrimSuffix(parts[1], ".git")
	if repo == "" {
		repo = parts[1]
	}
	if !validOwnerRepoPart(owner) || !validOwnerRepoPart(repo) {
		return "", "", false
	}
	return owner, repo, true
}

// BrokerCNBRemote rewrites a CNB remote to broker form and is idempotent for
// an already-rewritten remote. It rejects extra path segments, query strings,
// embedded credentials and lookalike hosts.
func BrokerCNBRemote(brokerURL, remote string) (string, bool) {
	prefix, ok := BrokerCNBRemotePrefix(brokerURL)
	if !ok {
		return "", false
	}
	remote = strings.TrimSpace(remote)
	if strings.HasPrefix(remote, prefix) {
		if _, _, ok := parseCNBRemote(cnbURLPrefix + strings.TrimPrefix(remote, prefix)); ok {
			return remote, true
		}
		return "", false
	}
	owner, repo, ok := parseCNBRemote(remote)
	if !ok {
		return "", false
	}
	return prefix + owner + "/" + repo + ".git", true
}

// installInsteadOf writes one insteadOf key plus its SSH form, idempotently.
func installInsteadOf(gitconfigPath, prefix, httpsValue, sshValue string) error {
	key := "url." + prefix + ".insteadOf"
	vals := gitConfigValues(gitconfigPath, key)
	if len(vals) != 2 || !((vals[0] == httpsValue && vals[1] == sshValue) || (vals[0] == sshValue && vals[1] == httpsValue)) {
		if err := gitConfigSet(gitconfigPath, "--replace-all", key, httpsValue); err != nil {
			return err
		}
		if err := gitConfigSet(gitconfigPath, "--add", key, sshValue); err != nil {
			return err
		}
	}
	return verifyInsteadOf(gitconfigPath, prefix, httpsValue, sshValue)
}

// installCNBRemoteRewrite is the CNB half of InstallBrokerRemoteRewrite.
func installCNBRemoteRewrite(gitconfigPath, brokerURL string) error {
	prefix, ok := BrokerCNBRemotePrefix(brokerURL)
	if !ok {
		return fmt.Errorf("credtools: invalid broker URL for CNB remote rewrite")
	}
	return installInsteadOf(gitconfigPath, prefix, cnbURLPrefix, cnbSSHPrefix)
}
