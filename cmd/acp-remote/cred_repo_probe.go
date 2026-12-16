package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// Pre-dispatch repository probe (lane-capbind1448).
//
// Minting a capability is not proof the lane can use it against its target
// repository: a mis-pointed token map, a missing per-repo lease, or a broker
// entry that cannot reach the upstream repo all surface only later, inside
// the lane, as an opaque git 403. The probe closes that gap at dispatch time:
// after a successful mint it asks the broker git relay for the selected
// repo's info/refs advertisement using the just-minted capability. Anything
// but HTTP 200 refuses the dispatch and names the repository.
//
// The probe is read-only (git-upload-pack advertisement), uses the lane
// capability itself (never an upstream credential), and never logs the token.

const credRepoProbeTimeout = 10 * time.Second

// repoProbeFunc is the injectable probe seam for tests: it returns the HTTP
// status the broker git endpoint answered for (repo, token), or an error for
// a transport failure.
type repoProbeFunc func(ctx context.Context, brokerURL, repo, token string) (int, error)

// probeDispatchRepo runs the configured probe for one minted capability and
// turns a non-200 answer into a loud, repo-naming error.
func (d *credDispatchIssuer) probeDispatchRepo(ctx context.Context, repo, token string) error {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return fmt.Errorf("repo probe: no repository selected")
	}
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("repo probe for %q: minted capability token is empty", repo)
	}
	fn := d.repoProbe
	if fn == nil {
		fn = httpRepoProbe
	}
	status, err := fn(ctx, d.cfg.BrokerURL, repo, token)
	if err != nil {
		return fmt.Errorf("repo probe for %q: %w", repo, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("repo probe for %q: broker git endpoint returned HTTP %d (dispatch refused)", repo, status)
	}
	return nil
}

// httpRepoProbe performs GET {broker}/v1/git/git/github/{repo}/info/refs
// ?service=git-upload-pack with the lane capability as a Bearer token. The
// response body is discarded (bounded); only the status matters here.
func httpRepoProbe(ctx context.Context, brokerURL, repo, token string) (int, error) {
	base := strings.TrimRight(strings.TrimSpace(brokerURL), "/")
	if base == "" {
		return 0, fmt.Errorf("broker URL is empty")
	}
	canonical, err := credbroker.NormalizeRepoBinding(repo)
	if err != nil {
		return 0, fmt.Errorf("repo %q is not an exact owner/repo binding: %w", repo, err)
	}
	parts := strings.Split(canonical, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	endpoint := base + "/v1/git/git/github/" + parts[0] + "/" + parts[1] +
		"/info/refs?service=git-upload-pack"
	pctx, cancel := context.WithTimeout(ctx, credRepoProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Git-Protocol", "version=2")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, nil
}
