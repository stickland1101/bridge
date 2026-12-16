package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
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
