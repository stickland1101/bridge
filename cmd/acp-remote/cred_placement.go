package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/router"
)

// verifyPlacementTarget proves the destination before minting or writing to
// it. Pool backends may be rotating proxies: their URL, token, and cached
// health cannot authorize a concrete lease. Every subsequent request must
// use this same client so a rotation after the proof also fails closed.
func verifyPlacementTarget(ctx context.Context, cfgPath string, target preflight.Target) (*client.Client, client.Health, error) {
	lease := target.Lease
	if target.Backend.Local || lease.Backend == "" || strings.TrimSpace(lease.ID) == "" || strings.TrimSpace(lease.ID) != lease.ID {
		return nil, client.Health{}, fmt.Errorf("cred-placement: a concrete remote backend and lease are required")
	}
	pol, direct, ok := leaseDirectPolicy(cfgPath, lease.Backend)
	if !ok || (pol.Name != "" && pol.Name != lease.Backend) {
		return nil, client.Health{}, fmt.Errorf("cred-placement: no unique direct executor policy for %s", lease.Backend)
	}
	file := router.ResolveTokenFile(cfgPath, pol.TokenFile)
	raw, err := os.ReadFile(file)
	token := strings.TrimSpace(string(raw))
	if err != nil || len(token) < 24 {
		return nil, client.Health{}, fmt.Errorf("cred-placement: executor token_file is unavailable for %s", lease.Backend)
	}
	b := target.Backend
	b.Name, b.URL = lease.Backend, direct
	// Do not inherit the generic backend's credentials or a token-file
	// fallback. A new placement can read a rotated key; this one is pinned.
	b.Token, b.TokenFile, b.TokenEnv = token, "", ""
	b.Env = make(map[string]string, len(target.Backend.Env))
	for key, value := range target.Backend.Env {
		if !placementCredentialKey(key) {
			b.Env[key] = value
		}
	}
	c, err := client.NewForPlacement(b, lease.ID)
	if err != nil {
		return nil, client.Health{}, err
	}
	pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	h := c.Health(pctx)
	if !h.OK || h.RuntimeID != lease.ID {
		return nil, client.Health{}, fmt.Errorf("cred-placement: direct health does not match lease %s on %s", lease.ID, lease.Backend)
	}
	if err := c.VerifyPlacement(pctx); err != nil {
		return nil, client.Health{}, fmt.Errorf("cred-placement: verify lease %s on %s: %w", lease.ID, lease.Backend, err)
	}
	return c, h, nil
}

const dispatchEnvDir = "/tmp/.acp-env"

// placementEnvArgv is understood by the executor spawn gate. Source failure
// must stop the command, not start Git or the adapter with inherited env. The
// runner owns deletion so load retries on this same placement can re-use it.
func placementEnvArgv(file string, args ...string) []string {
	const script = `envf="$1"; shift; set -a; . "$envf" || exit 1; set +a; exec "$@"`
	return append([]string{"/bin/sh", "-c", script, "acp-env", file}, args...)
}

// uploadPlacementEnv uses the capability ID, not the task trace, for the file
// name. Return the intended path even for an ambiguous PUT failure so the
// caller can attempt deletion and revoke the pending capability independently.
func uploadPlacementEnv(ctx context.Context, c workspaceSyncClient, id string, pairs []string) (string, error) {
	if id == "" || len(credtools.MissingCredKeys(pairs)) != 0 {
		return "", fmt.Errorf("incomplete placement credential")
	}
	body, err := renderEnvFile(pairs)
	if err != nil {
		return "", err
	}
	if len(body) > 64<<10 {
		return "", fmt.Errorf("placement env exceeds spawn gate size limit")
	}
	name := "acp-" + envFileTrace(id) + ".env"
	file := path.Join(dispatchEnvDir, name)
	if err := c.PutFile(ctx, dispatchEnvDir, name, body, 0o600); err != nil {
		return file, fmt.Errorf("write private placement env: %w", err)
	}
	// Current executors honor tar mode. Keep the explicit chmod check, but
	// identify the private file to the gate instead of using the parent ticket
	// for this spawn. An insecure file is refused by the active gate.
	code, err := c.Exec(ctx, client.ExecReq{Argv: placementEnvArgv(file, "/bin/chmod", "0600", file), Cwd: "/tmp", TimeoutS: 10}, nil)
	if err != nil {
		return file, fmt.Errorf("chmod private placement env: %w", err)
	}
	if code != 0 {
		return file, fmt.Errorf("chmod private placement env: exit %d", code)
	}
	return file, nil
}

// Cleanup is always sent on the same signed client, even after cancellation.
// The plain removal is for a partial write/expired file that the spawn gate
// cannot read. It can only use the executor's existing maintenance env.
func cleanupPlacementEnv(c workspaceSyncClient, file string) error {
	if file == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := []string{"/bin/rm", "-f", "--", file}
	code, err := c.Exec(ctx, client.ExecReq{Argv: placementEnvArgv(file, cmd...), Cwd: "/tmp", TimeoutS: 4}, nil)
	if err == nil && code == 0 {
		return nil
	}
	code, err = c.Exec(ctx, client.ExecReq{Argv: cmd, Cwd: "/tmp", TimeoutS: 4}, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("remove private placement env: exit %d", code)
	}
	return nil
}

type checkoutCredential struct {
	file   string
	repo   string
	broker string
}

// Do not probe an arbitrary origin (or accidentally pass via cached GitHub
// credentials). Check the effective rewrite without changing Git config, then
// use only the capability helper for this read. All dynamic values are args.
const placementOriginProbeScript = `set -e
cd "$1"
effective=$(git ls-remote --get-url origin 2>/dev/null) || exit 3
case "$effective" in "$2"*) ;; *) exit 4 ;; esac
remote=${effective#"$2"}
remote=$(printf '%s' "${remote%/}" | LC_ALL=C tr '[:upper:]' '[:lower:]')
if [ "$remote" != "$3" ] && [ "$remote.git" != "$3" ]; then exit 5; fi
GIT_TERMINAL_PROMPT=0 git -c credential.helper= -c 'credential.helper=!cred-git-helper' -c http.extraHeader= -c http.followRedirects=false ls-remote --heads origin >/dev/null 2>&1
`

func placementOriginReachable(ctx context.Context, c workspaceSyncClient, dir string, cred checkoutCredential) (bool, string) {
	prefix, ok := credtools.BrokerRemotePrefix(cred.broker)
	if !ok {
		return false, "invalid placement broker URL"
	}
	pctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	code, err := c.Exec(pctx, client.ExecReq{
		Argv: placementEnvArgv(cred.file, "/bin/sh", "-c", placementOriginProbeScript, "checkout-origin", dir, prefix, cred.repo),
		Cwd:  "/tmp", TimeoutS: 10,
	}, nil)
	if err != nil {
		return false, "signed origin probe failed: " + err.Error()
	}
	switch code {
	case 0:
		return true, ""
	case 4:
		return false, "no matching broker rewrite (origin was not contacted)"
	case 5:
		return false, "effective origin differs from the locked task repository"
	default:
		return false, fmt.Sprintf("origin probe with placement capability exited %d", code)
	}
}
