# InstaBox free canary next wiring settlement (2026-12-23)

- Marker: `INSTABOX-CANARY-NEXT-0948-DONE`
- Branch: `fix/instabox-canary-next-0948-20261223`
- Base / beta baseline: `9008646` (`90086467`)
- Branch head (code): `d9cd2e889a2592a7da41965593f3e6b8afb1688f`
- Settlement: this report is the follow-up commit on the same branch; the
  pushed tip is reported in the `lane_notify` done event.
- Real-lane canary: **UNKNOWN / BLOCKED** (no account/network path/upstream
  endpoint/evidence). No traffic switch was performed or claimed.

## 1. Scope and result

Task: audit the bridge-side scheduling and credential entry points for an
InstaBox free canary, split the gaps small, and fill the minimal wiring on this
branch. Key handling stays `cred://cloud/instabox` only; no plaintext
credential, card binding, payment, or production traffic change.

Result: the bridge-side generic leased-provider path is wired and locally
smoked. The real InstaBox lane remains unrun because this lease has no approved
InstaBox account, network path, or upstream endpoint. `UNKNOWN` is not reported
as `PASS`.

## 2. Gate0

| Check | Evidence |
| --- | --- |
| Control host | `workspace_info` reports `control_host=hcss-ecs-47d5` |
| `/work` present | `ls -d /work` -> `/work` |
| Disk >= 20G | `df -h /work` -> overlay 108G total, 106G available |
| Isolated clone | `/tmp/lane-0948-72570340`; `git rev-parse --show-toplevel` returns that path |
| Broker clone path | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; injected `insteadOf` rewrites and `credential.helper=!cred-git-helper` present |
| Forbidden flags | not used (`--no-filter`, `--unshallow`, `--find-object` absent) |

## 3. Delivered

1. `internal/execmodel/model.go`: `SourceInstaBox` and leased-source
   classification. `SourceFromRuntime("leased","instabox")` -> `instabox`;
   resident still wins over runtime kind.
2. `internal/sched/dynamic.go`: `IsLeasedDynamicSource("instabox")` -> true, so
   dynamic scoring applies TTL-lease fields/downweight instead of treating it
   as resident. Routing remains shadow-only (`DYN-SHADOW`); no enforce mode.
3. `internal/executor/onboard.go`: `PlanOnboard` emits `kind=leased` when a
   lease file is supplied. Previously it always emitted `kind=resident`, which
   made the documented leased-onboard path impossible.
4. `cmd/bridge/executor.go`: new `executor onboard -lease-file FILE` flag.
   Without it, behavior is unchanged (resident).
5. Tests:
   - `internal/execmodel/model_test.go`: InstaBox leased source, resident wins.
   - `internal/sched/dynamic_test.go`: InstaBox dynamic leased classification.
   - `internal/executor/onboard_test.go`: leased onboard plan, register path,
     colab policy fallback.
   - `internal/credbroker/ai_test.go`: exact `cloud/instabox` entry -> model
     probe, chat, quota, and `ai.usage` audit attribution against a real mock
     upstream HTTP server.
   - `internal/credevents/adapters_test.go`: `ai.usage` -> `cred_events` row
     with `entry=cloud/instabox`, model scope, capability id, token detail.
   - `internal/dash/creds_test.go`: `cloud/instabox` write-only import/list;
     value and fingerprint never echoed.
6. `docs/instabox-canary-next-20261223.md`: audit, registration surfaces, real
   canary requirements, rollback, open issues.
7. `scripts/acceptance-instabox-canary-next-20261223.sh`: local wiring smoke and
   fail-closed `--real --evidence` mode.

No registry row, env var, dual-write, or schema change was added. Reasons are in
§5 and in the doc.

## 4. Smoke (real commands, rc, output)

### 4.1 Wiring acceptance script

Command:

```sh
cd /tmp/lane-0948-72570340
bash scripts/acceptance-instabox-canary-next-20261223.sh
echo SMOKE_RC=$?
```

Result: `SMOKE_RC=0`. Key output:

```text
== focused wiring tests ==
ok  github.com/stickland1101/bridge/internal/execmodel
ok  github.com/stickland1101/bridge/internal/sched
ok  github.com/stickland1101/bridge/internal/executor
ok  github.com/stickland1101/bridge/internal/credevents
ok  github.com/stickland1101/bridge/internal/credbroker
ok  github.com/stickland1101/bridge/internal/dash

== build bridge ==

== leased onboard dry-run (instabox) ==
ONBOARD_PLAN=PASS kind=leased provider=instabox register=/v1/tunnel/register-instabox lease_file=present

== result ==
LOCAL_SMOKE=PASS (wiring only; real InstaBox lane remains UNKNOWN)
```

The onboard step is a real CLI execution, not a unit call:

```sh
HOME=$TMP/home $TMP/bridge executor onboard \
  -provider instabox -name instabox-canary \
  -lease-file $TMP/instabox-lease.json -dry-run -json
```

`ONBOARD_PLAN=PASS` is parsed from that JSON (`kind=leased`,
`provider=instabox`, `lease_file` present, register path
`/v1/tunnel/register-instabox`).

### 4.2 Real-evidence mode must fail closed

Command:

```sh
bash scripts/acceptance-instabox-canary-next-20261223.sh --real
echo REAL_MODE_RC=$?
```

Result: `REAL_MODE_RC=2`. Output ends with:

```text
== real-lane evidence ==
CANARY=UNKNOWN (no real-lane evidence file)
```

This is the required behavior: absent real evidence is UNKNOWN, not PASS.

### 4.3 Vet

Command:

```sh
go vet ./internal/execmodel ./internal/sched ./internal/executor \
  ./internal/credbroker ./internal/credevents ./internal/dash ./cmd/bridge
echo VET_RC=$?
```

Result: `VET_RC=0`.

### 4.4 Focused broker and dash tests

Commands:

```sh
go test ./internal/credbroker \
  -run 'TestAIInstaBoxEntryModelsChatUsage|TestAIKeyIssueAndChatDeductsQuota|TestAIModelsEndpointFiltersWhitelist' \
  -timeout 120s
go test ./internal/dash \
  -run 'TestCredInstaBoxEntryWriteOnly|TestCredProviderKeyImportNoEchoNoFingerprint' \
  -timeout 120s
```

Result: both `ok` (rc=0); the InstaBox tests are `PASS`.

## 5. Registration surfaces

- Registry (`docs/lifecycle-registry.md`): **none**. No new feature gate, kill
  switch, or lifecycle row. This extends the existing leased-runtime/provider
  vocabulary and the existing onboard plan path; it does not add a runtime
  surface. A provider name is not a lifecycle feature.
- Env vars: **none**. Existing `BRIDGE_SCHED`/routing/credential env unchanged.
- Dual-write: **none new**. `ai.usage` already flows through the broker audit
  sink to unified `cred_events`; this branch adds attribution tests only.
- Conflict surface: changed files are
  `cmd/bridge/executor.go`, `internal/credbroker/ai_test.go`,
  `internal/credevents/adapters_test.go`, `internal/dash/creds_test.go`,
  `internal/execmodel/model.go`, `internal/executor/onboard.go`,
  `internal/executor/onboard_test.go`, `internal/sched/dynamic.go`,
  `internal/sched/dynamic_test.go`, `internal/execmodel/model_test.go`,
  `docs/instabox-canary-next-20261223.md`,
  `reports/instabox-canary-next-20261223.md`, and
  `scripts/acceptance-instabox-canary-next-20261223.sh`. The sibling
  `fix/instabox-executor-shadow-20261223` touches only docs/reports/script, so
  there is no direct file overlap, but both add InstaBox documents.
- Schema: **none**. No JSON policy key, SQLite DDL, or wire field added;
  `lease_file` already exists.

## 6. New issues

1. **Real InstaBox canary unrun.** No approved InstaBox account, network path,
   or upstream endpoint on this lease; no real evidence. Status stays
   BLOCKED/UNKNOWN and no traffic switch is reported.
2. **Referenced commits absent.** `8191@1bae3e7`, `8075`, `8077` are not in the
   bridge clone (`1bae3e7` is not a valid object name; no 8191/8075/8077 commits
   in `git log --all`). Their smoke registration and settlement branches cannot
   be cross-checked locally.
3. **No InstaBox default ports.** `ProviderDefaultPorts` only has `prized`.
   Onboarding on a shared host must pass explicit ports; otherwise allocation is
   first-come-first-served.
4. **Doctor does not probe AI entries.** `bridge cred doctor` checks broker
   `/healthz`, not `/v1/ai/<entry>/v1/models`. The model probe needs a
   capability; a doctor-side probe would be a separate feature.
5. **InstaBox runtime tier is `other`.** `RuntimeTierOfKind("leased","instabox")`
   is the lowest tier. This is conservative for a free canary; promoting it
   needs a real-lane measurement, not this wiring.
6. **Full `internal/credbroker` suite did not finish in 90s** on the shared host
   during this run (rc=124), while the focused AI tests pass in under a second.
   This may be host contention or a long existing test; needs triage and is not
   attributed to this branch.

## 7. Push and status

Only this task branch is pushed to the beta remote (`origin`), never `main`.
This branch does not merge itself into beta. The real canary remains UNKNOWN
until a real InstaBox lane produces evidence accepted by the `--real` gate.
