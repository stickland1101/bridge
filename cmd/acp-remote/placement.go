package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
)

// placementClient binds all preparation and session requests to one route.
// A proxy's initial choice can differ from preflight's sample (or from a
// direct pool probe). Verify it with the same stickiness key used for every
// subsequent request, before doing any work or issuing a capability there.
func (r *acpRunner) placementClient(ctx context.Context, target *preflight.Target) (*client.Client, error) {
	b := target.Backend
	want := firstNonEmpty(strings.TrimSpace(target.Lease.ID), strings.TrimSpace(target.Health.RuntimeID))
	direct, dedicated := leaseDirectURL(r.f.cfgPath, target.Lease.Backend)
	if dedicated {
		b.URL = direct
	}
	if dedicated || want != "" {
		// A TCP fallback could take effect only on a later call and silently
		// land on a different runtime, after health has already passed.
		b.FallbackURL = ""
	}
	c := client.New(b)
	c.StickyTrace = preflight.NewTraceID() // new pin for each physical placement, not for the whole dispatch
	if want == "" {
		// Resident and legacy backends may not have a runtime identity. Do
		// not dispatch a lease-bound capability onto an unverified route.
		if r.credDispatch != nil && target.Lease.Backend != "" {
			return c, fmt.Errorf("selected lease has no runtime identity")
		}
		return c, nil
	}
	hctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	h := c.Health(hctx)
	if !h.OK || h.RuntimeID != want {
		return c, fmt.Errorf("selected lease did not match placement health")
	}
	target.Health = h
	return c, nil
}
