# CRED-DOCTOR-BOOTSTRAP-DONE — bridge cred doctor bootstrap grading

- Branch: `fix/cred-doctor-bootstrap-20261217` (not deployed, not merged to main)
- Baseline: `main=869c5f06ed17c8695f1e1b47645689a251399851` (ls-remote re-verified at start)
- `fix/cred-install-nourl-20261217`: absent from remote at baseline check (5815 cancelled; report only, not merged)
- Gate0: host `6fc7f56d1285` (not `hcss-ecs-47d5`), `/work` present, 107G free.
- Session isolated under `/tmp/lane-doctorboot-*`; original HOME `credential.helper` untouched; no token read/printed.
- Global `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/` added as requested.

## Repro originals (real build, clean HOME, env -i with only HOME/PATH/BRIDGE_CRED_URL)

### Before fix — baseline `869c5f0`

```
installed .../bin/cred-git-helper
installed .../bin/cred-lease
CRED-INSTALL-OK ...
INSTALL_RC=0
...
bridge dev credential plane (ready=false)
  features: dispatch-env,git-helper,lease
  [FAIL] env        1/7 keys missing=BRIDGE_CRED_TOKEN,BRIDGE_CRED_EXPIRES,BRIDGE_CRED_MAX_EXPIRES,BRIDGE_CRED_ID,BRIDGE_CRED_LANE,BRIDGE_CRED_LEASE (required)
  [ok  ] helpers    helper+lease present (required)
  [ok  ] gitconfig  credential.helper = capability helper (required)
  [ok  ] broker-remote url.<broker>/v1/git/git/github/insteadOf -> https://github.com/ present (required)
  [ok  ] staged-pat no staged PAT on disk
  [ok  ] static-token-env no static token variables
  [ok  ] version    unversioned (dev) build
  [ok  ] broker     skipped
DOCTOR_RC=1
```

Command form: `bridge cred install -dir <bin>` then
`bridge cred doctor -capability-only -no-broker`.

### After fix — branch worktree

```
CRED-INSTALL-OK ...
INSTALL_RC=0
...
bridge dev credential plane mode=bootstrap (ready=true)
  features: dispatch-env,git-helper,lease
  [skip] env        skipped: bootstrap: no capability yet (1/7 keys present, capability values absent)
  [ok  ] helpers    helper+lease present (required)
  [ok  ] gitconfig  credential.helper = capability helper (required)
  [ok  ] broker-remote url.<broker>/v1/git/git/github/insteadOf -> https://github.com/ present (required)
  [ok  ] staged-pat no staged PAT on disk
  [ok  ] static-token-env no static token variables
  [ok  ] version    unversioned (dev) build
  [ok  ] broker     skipped
DOCTOR_RC=0
```

## Grading criteria (single source of truth: `Doctor`)

`internal/credtools/doctor.go:265` classifies using the six capability values
(`TOKEN, EXPIRES, MAX_EXPIRES, ID, LANE, LEASE`; URL is optional in bootstrap):

| Observed env | Mode | env check | Core helper/gitconfig/rewrite | Result |
|---|---|---|---|---|
| all six capability values absent, `-require-capability`/`-strict` not set, URL may be present | `bootstrap` | `OK=true`, `Skipped=true`, `Fatal=false`, detail `skipped: bootstrap: no capability yet` | still really read/verified; fatal if `-capability-only`, or if URL is present (active bootstrap), or strict | rc=0 if core checks pass; rc=1 if helper/rewrite/gitconfig broken |
| any 1..5 capability values present (partial), or missing URL with capability values present | `full` | `OK=false`, `Fatal=true` always (partial injection is never downgraded to bootstrap) | required | rc=1 (even without `-capability-only`) |
| all seven present | `full` | full 7/7 validation; token shape/expiry fatal semantics preserved | required | rc=0 when all valid |
| capability absent + `-require-capability` or `-strict` | `full` | `OK=false`, `Fatal=true` (bootstrap grading disabled) | required | rc=1 |

- URL absent + capability absent + no flags remains legacy report-only
  (preserves `TestDoctorCapabilityOnlyIsFatal` non-capability-only lane).
- Output observability: text header prints `mode=bootstrap|full` and skipped
  item renders `[skip] env ...`; JSON includes `"mode"` and
  `"skipped": true` (`doctor.go:191,204,724,729`).
- `-require-capability` added; `-strict` implies it (`doctor.go:683,713`).

## Caller audit table

| Caller | How it invokes doctor / gate | Env form | Outcome / handling |
|---|---|---|---|
| `cmd/bridge/cred.go:44` | only production `RunDoctor` call | pass-through | Full on dispatched lane (7 keys); bootstrap URL-only during pre-capability bootstrap -> new bootstrap grading |
| `deploy/acp-remote.env.example:82`; `docs/cred-dispatch-lane-env-20261214.md:128,172`; `docs/executor-guides/execution-path-template.md:21`; `docs/executor-guides/executor-docs-on-lease.md:19` | external bootstrap/on-lane self-check CLI (`-capability-only`, sometimes `-require-version`) | bootstrap URL-only before issuance / full on dispatched lane | bootstrap skip env rc0 if core checks pass; full still validates 7/7. Fail-closed external checks must add `-require-capability` or `-strict` |
| `internal/credtools/install_remote_test.go:194` | `RunDoctor -capability-only -no-broker` | full 7 fake keys | full mode unchanged; passes |
| Dispatch/proof: `internal/credgate/gate.go:489` `PrepareSpawn` | No doctor call; `resolveCreds` `:832` merges only seven keys, `MissingCredKeys` `:862`, `validateCredShape` `:866` fail closed | requires all seven | hard-verified before spawn; rewrite proof `:606,:697` and `RefreshLocal :994` |
| Dispatch/proof: `cmd/acp-remote/cred_dispatch.go:626` | No doctor call; post-issuance `MissingCredKeys(fresh)` rejects/disposes handle | fresh 7-key issuance | hard-verified; `checkLaneCredPlane :387,:571` also checks version/feature/helper |
| Dispatch/proof: `cmd/acp-remote/cred_refresh.go:268` (`main.go:3045`, `migrate.go:730`) | No doctor call; `:258` verifies `GitConfigOK`, `GitRemoteRewriteOK>0`, `GitRewriteProof==BrokerRewriteProof` | refresh report proof | hard-verified before dispatch; failures abort before issuance |

No dispatch/proof code path calls `cred doctor`, so fail-closed dispatch was
not weakened. The explicit `-require-capability` mode is available for any
caller that wants doctor itself to reject bootstrap URL-only state.

## Tests

- `GOCACHE=<session> go test ./internal/credtools/... ./internal/credgate/... -count=1` -> PASS.
- New `internal/credtools/doctor_bootstrap_test.go`:
  - `TestDoctorBootstrapGrading`: bootstrap skip + real helper/gitconfig/rewrite
    verification; broken rewrite/helper/missing tools fail fatal; full 7/7 pass;
    partial 1/7, 6/7, missing URL fail fatal with and without `-capability-only`;
    `-require-capability` and `-strict` disable bootstrap and reject URL-only.
  - `TestCredDoctorBootstrapSubprocess`: builds real `./cmd/bridge`, clean HOME,
    minimal env (`env -i` form), binary in PATH; runs actual `cred install` then
    subprocess `cred doctor`. Covers bootstrap rc0 + text/JSON `mode`/`[skip]`,
    broken rewrite rc!=0, broken helper rc!=0, full seven rc0, partial failure,
    `-require-capability` rejection.
- Updated existing expectations for new grading:
  `TestDoctorMissingKeysAreReportedByNameOnly` (partial now hard fail) and
  `TestDoctorCapabilityOnlyIsFatal` (bootstrap env skipped, core checks fatal).
- `go test ./cmd/bridge/...` was also run: only
  `TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable` failed due this session's
  `/tmp/.pi/...` temp path permissions; reproduced identically on baseline
  `869c5f0` worktree, unrelated to this change.

## Deploy-order hint

1. Before replacing the container, put the fixed binary/shims on the lease
   volume and run on the clean bootstrap HOME (URL-only env):
   `bridge cred doctor -capability-only -no-broker` -> expect
   `mode=bootstrap`, `[skip] env ...`, `[ok] helpers/gitconfig/broker-remote`, rc=0.
2. Verify broken rewrite/helper still yields rc!=0 (doctor is not a fake OK).
3. Once the lane has all seven capability values, run
   `bridge cred doctor -capability-only -no-broker` -> expect `mode=full`,
   `7/7 keys`, rc=0; for a hard capability-only gate use `-require-capability`.
4. Only after these lease-volume checks, replace/restart the container/serve.

## New issues / notes

- Pre-existing unrelated test failure in `cmd/bridge`
  (`TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable`) due temp directory
  permission handling in this host session; verified on baseline.
- External docs/scripts that need doctor to fail closed against bootstrap must
  explicitly pass `-require-capability` or `-strict`; `-capability-only` alone
  now intentionally accepts bootstrap URL-only state.
