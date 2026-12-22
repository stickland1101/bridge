# channel-health S2: classification transfer shadow log

Status: checkpoint. Scope is observational only; this does not change routing,
breaker state, the configured failover chain, or the STABLE_MODEL binding.

## Chain

The diagnostic chain is fixed for the temporary-member layer:

```
TEMP_MODEL -> subq -> STABLE_MODEL
```

`ShadowChainIDs()` is the only definition. It is deliberately separate from
`DefaultFailoverChain()`: the shadow view answers "what would the
classification decide across these three members", while `Decide` keeps using
the operator-configured chain.

## Decision record

`BuildShadowDecision(cfg, state, class, now, lookup)` is a pure function. For
each member it records:

- presence in the config, stored circuit state and classification;
- consecutive failures, transfer threshold and observation/quota fields;
- `healthy` plus the exact `HealthyForDecision` reason;
- the would-be edge to the next member (`would_transfer`, reason).

Every record carries `shadow=true` and `applied=false`. A `selected` member is
only a shadow observation; nothing dispatches it.

`AppendShadowDecisionLog(path, decision)` appends one JSON line under the same
adjacent-file flock used by channel-health state, creates the file 0600, and
never writes a credential value.

## CLI

```
bridge channel-health shadow [-config FILE] [-state FILE] \
    -kind p0|normal|volume [-log FILE] [-json]
```

Without `-log` the decision is printed only. With `-log` the same decision is
also appended as one JSON line.

## Verification

- `go test ./internal/channelhealth -run TestShadow -count=1`
- `go test ./internal/channelhealth -count=1`
- `go test ./cmd/bridge -count=1`
- `bash test/channel_health_smoke.sh <bridge-binary>`

The fail-first fixture is `internal/channelhealth/shadow_test.go`: before the
shadow API existed it failed to build with `undefined: ShadowChainIDs` /
`BuildShadowDecision` / `AppendShadowDecisionLog`.
