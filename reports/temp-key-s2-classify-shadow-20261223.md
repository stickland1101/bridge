# TEMP-KEY S2: classification transfer shadow checkpoint

- Marker: `TEMP-KEY-S2-CLASSIFY-SHADOW-DONE`
- Branch: `fix/temp-key-s2-classify-shadow-20261223`
- Repo: `bridge`
- Base: `main` @ `12e812104f1e00832acfe241538cec5ff22c8363`
- Checkpoint head: `918117e4fc0821abf2d5e82eed24324f53c7ae01`
- Isolated checkout: `/work/bridge-tempkey2-4b0330ac`
- Session tmp: `/tmp/bridge-tempkey2-4b0330ac`
- Status: **已结算待合** (only merged counts as complete)

## Gate0

| Condition | Result | Evidence |
|---|---|---|
| lease host | yes | session runs in the `/work` lease workspace; hostname is a 12-hex value and is not treated as sandbox proof by itself |
| `/work/bridge` is a git repo | yes | `git rev-parse --is-inside-work-tree` -> `true` |
| remote via insteadOf -> broker | yes | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `git config --get-regexp insteadOf` has `https://github.com/` -> broker and `git@github.com:` -> broker |
| `df >= 20G` | yes | `df -h /work` -> `107G` available |
| isolated directory unique | yes | `/work/bridge-tempkey2-4b0330ac`; no shared checkout used |
| session-specific `/tmp` | yes | `/tmp/bridge-tempkey2-4b0330ac` |

Clone used the normal GitHub spelling with the broker `insteadOf` rewrite; no
anonymous direct connection and no credential value was logged.

## Scope / non-overlap

This checkpoint adds a shadow-only classification view over the fixed chain
`TEMP_MODEL -> subq -> STABLE_MODEL`:

- `internal/channelhealth/shadow.go` (new): pure `BuildShadowDecision`, JSONL
  append with flock/0600, `ShadowChainIDs`.
- `internal/channelhealth/shadow_test.go` (new): fail-first fixture covering
  classification transfers, below-threshold hold, no mutation of state or the
  STABLE binding, concurrent append and secret non-leakage.
- `cmd/bridge/channelhealth.go`: new `shadow` subcommand.
- `docs/channel-health-shadow-20261223.md`: spec.

Non-overlap with the in-flight `errclass` lane (`fix/api-errclass-extract-20261223`):
that lane changes `internal/channelhealth/{config,decide,probe,types}.go` and
`internal/laneqsink/model.go`. This checkpoint does not modify any of those
files and does not import the unmerged `internal/errclass` package. The only
shared package is `internal/channelhealth`, through new files and a CLI file
that the errclass lane does not touch.

## Fail-first fixture

Before the implementation:

```
$ go test ./internal/channelhealth -run 'TestShadow' -count=1
# github.com/stickland1101/bridge/internal/channelhealth [github.com/stickland1101/bridge/internal/channelhealth.test]
internal/channelhealth/shadow_test.go:64:12: undefined: ShadowChainIDs
internal/channelhealth/shadow_test.go:78:7: undefined: BuildShadowDecision
internal/channelhealth/shadow_test.go:122:7: undefined: BuildShadowDecision
internal/channelhealth/shadow_test.go:147:7: undefined: BuildShadowDecision
internal/channelhealth/shadow_test.go:148:12: undefined: AppendShadowDecisionLog
internal/channelhealth/shadow_test.go:183:10: undefined: BuildShadowDecision
internal/channelhealth/shadow_test.go:184:15: undefined: AppendShadowDecisionLog
internal/channelhealth/shadow_test.go:213:11: undefined: ShadowDecision
FAIL	github.com/stickland1101/bridge/internal/channelhealth [build failed]
FAIL
```

After the implementation: `ok github.com/stickland1101/bridge/internal/channelhealth 0.093s`
(5/5 shadow tests PASS).

## Verification

| Command | Result | rc |
|---|---|---|
| `go build ./cmd/bridge` | build OK | 0 |
| `go test ./internal/channelhealth -run 'TestShadow' -count=1 -v` | 5 PASS; `ok ... 0.093s` | 0 |
| `go test ./internal/channelhealth -count=1` | `ok github.com/stickland1101/bridge/internal/channelhealth 1.222s` | 0 |
| `go test ./cmd/bridge -count=1` | `ok github.com/stickland1101/bridge/cmd/bridge 174.388s` | 0 |

## Smoke

Module: `internal/channelhealth` + `cmd/bridge channel-health shadow`.
Binary: `/tmp/bridge-tempkey2-4b0330ac/bin/bridge`.
State: synthetic three-member state in the session tmp directory (dummy env
values, no real upstream, no real secret).

Exact command:

```
bridge channel-health shadow \
  -state /tmp/bridge-tempkey2-4b0330ac/smoke-state.json \
  -kind normal -log /tmp/bridge-tempkey2-4b0330ac/smoke-shadow.jsonl
```

Result (desensitized, rc=0):

```
class=normal shadow=true applied=false selected=STABLE_MODEL stable_binding=gptload/deepseek-v4.1-flash
member TEMP_MODEL   present=true  state=open      classification=rate_limited   failures=2 transfer_after=2 healthy=false reason=open:rate_limited
member subq         present=true  state=open      classification=auth_disabled  failures=1 transfer_after=1 healthy=false reason=open:auth_disabled
member STABLE_MODEL present=true  state=closed    classification=ok             failures=0 transfer_after=0 healthy=true  reason=
transfer TEMP_MODEL -> subq classification=rate_limited would_transfer=true reason=open:rate_limited
transfer subq -> STABLE_MODEL classification=auth_disabled would_transfer=true reason=open:auth_disabled
```

The appended JSONL line was valid JSON with `"shadow":true,"applied":false`,
and the file mode was `600`. Existing full smoke also passed:

```
$ bash test/channel_health_smoke.sh /tmp/bridge-tempkey2-4b0330ac/bin/bridge
...
SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed
rc=0
```

## Registration surface checklist

| Surface | Status | Note |
|---|---|---|
| registry | none | no new model/channel/backend registry entry; the chain uses existing `TEMP_MODEL`, `subq`, `STABLE_MODEL` IDs |
| env | none | no new environment variable; existing config/state flags are reused |
| dual-write | none | shadow log is write-only observational JSONL; channel-health state and the STABLE binding are not written |
| conflict surface | checked | no overlap with the in-flight errclass files listed above; fixed shadow chain is separate from the configured `Decide` chain |
| schema | additive, private | new JSONL record `ShadowDecision`; no migration, no DB table, no change to existing JSON schemas (`shadow`/`applied` make it self-identifying) |

## New issues

None found in this checkpoint. The `errclass` extraction (8085) is still in
flight; after it merges, the shadow member classification can be sourced from
its shared `Info` instead of the current `channelhealth.Classification`
strings. That is a follow-up, not a defect in this checkpoint.

## Settlement

- Pushed only `fix/temp-key-s2-classify-shadow-20261223`.
- `main`/`beta` untouched; no branch deleted.
- Checkpoint head self-check: `git ls-remote --heads origin fix/temp-key-s2-classify-shadow-20261223`
  returned `918117e4fc0821abf2d5e82eed24324f53c7ae01`.
- Merge is still required before this is complete.
