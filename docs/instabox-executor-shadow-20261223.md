# InstaBox executable-shadow checkpoint (2026-12-23)

- Lane branch: `fix/instabox-executor-shadow-20261223`
- Base: `12e812104f1e00832acfe241538cec5ff22c8363` (origin/main at push; initial snapshot was `3bd5903`, replayed as new-file commit)
- Marker: `INSTABOX-EXECUTOR-SHADOW-DONE`
- Scope: **checkpoint sub-lane only** — verify bootstrap path and draft executor
  shadow integration spec; **do not enter routing**.
- Real-lane status: **BLOCKED / UNKNOWN** — no approved InstaBox account/network
  path is available on this lease, and the referenced investigation document is
  absent. No paid resource, card binding, or registration action was attempted.

## 1. Gate0 positive evidence

All Gate0 conditions were verified positively; the 12-hex hostname alone is not
treated as sandbox proof.

| Check | Observed | Result |
|---|---|---|
| Lease host | `hostname` = `f385fa121ef3` (not control-plane canonical host) | PASS |
| `/work` + repo | `/work` exists; `/work/bridge` is a git repo (shallow, `HEAD=3bd5903`); remote main later observed at `12e8121` and checkpoint replayed onto it | PASS |
| Remote via broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `/tmp/.gitconfig` has `insteadOf` rewrites for GitHub/CNB URLs to `code.stickland.top` | PASS |
| Free disk | `df -h /` = 108G total, **106G avail** (>= 20G) | PASS |
| Isolation | fresh dir `/work/bridge-instabox-executor-shadow-20261222-184819-27240`; session `/tmp` under `/tmp/instabox-shadow-*` | PASS |

Clone note: direct clone of `https://github.com/stickland1101/bridge.git` timed
out at 120s even though `git ls-remote` returned `3bd5903` rc=0. Workaround used
only broker rewrite + local reference: `git clone --no-hardlinks --depth=1
/work/bridge <isolated-dir>`, then set `origin` to the canonical GitHub URL
(rewritten by `insteadOf`), `remote.origin.tagOpt=--no-tags`, fetch refspec
`+refs/heads/main:refs/remotes/origin/main`, and create
`fix/instabox-executor-shadow-20261223`. No direct anonymous private clone.

## 2. Missing investigation/account path (blocked, not guessed)

Search performed inside the isolated clone (and remote heads):

- `hidden_files/instabox-lease-investigation-20261223.md`: **absent**
- `hidden_files/`: **absent**
- `docs/instabox-lease-investigation-20261223.md`: **absent**
- `git ls-remote --heads origin | grep -i 'instabox|lease-investigation'`: no
  matching branch; only `main` plus this lane's branch locally.
- No approved InstaBox account/token/registration bootstrap path, SSH/WinRM
  endpoint, or real free-machine instance is present on this lease.

Consequence: the real-lane canary cannot be executed here. Its criteria are
captured in the fail-acceptance draft (§5) and gate on explicit evidence; no
pass is inferred from local fixtures or nominal 4C8G/suspend-resume history.

## 3. Bootstrap path verification (real CLI smoke)

Existing CLI path verified with a real built binary (`cmd/bridge`, 30M,
`go1.27.5`) in an isolated temp `HOME` (details in §6):

```bash
HOME="$TMP/home" BRIDGE_EXECUTORS="$TMP/executors" BRIDGE_STATE_DIR="$TMP/state" \
  "$TMP/bridge" executor onboard \
    -provider instabox -name instabox-free -profile vm-systemd \
    -dry-run -json
```

Raw rc = `0`, stderr bytes = `0`; dry-run wrote **0** files. Result summary:

- `dry_run=true`, `name=instabox-free`, `provider=instabox`, `kind=resident`,
  `bootstrap.profile=vm-systemd`
- `listen={'backend': 19021, 'relay': 18883}` — generic provider allocator
  (`ProviderDefaultPorts` currently only registers `prized`; `instabox` uses the
  same base pool and validates through `providerRe`)
- `register_path=/v1/tunnel/register-instabox`,
  `tunnel=wss://code.stickland.top/v1/tunnel/register-instabox`
- rendered nginx location `location = /v1/tunnel/register-instabox` and
  canonical three-way sync checklist (live nginx / `/opt/canonical/...` /
  `deploy/watchdog/canonical/...`)
- rendered systemd bootstrap package containing
  `bridge serve -connect wss://code.stickland.top/v1/tunnel/register-instabox ...`
  and token only via env/file (`-token-env BRIDGE_TOKEN`), no token value emitted
- 6 verify-checklist items (relay health 18883, backend health 19021,
  `executor check`, `sched why`, harmless round-trip, token file 0600)

Bootstrap contract facts from code:

- `internal/executor/onboard.go`: `PlanOnboard` renders resident policy only;
  inline token never printed; `WriteTokenFile` generates 32-byte hex (64 chars)
  with mode `0600` and refuses overwrite.
- `internal/executor/policy.go`: `providerRe` accepts `instabox`; provider
  derives `/v1/tunnel/register-<provider>`. `KindResident` forbids `lease_file`;
  `KindLeased` requires `lease_file` and maps unknown generic leased providers
  to the `colab` sched section. `PlanOnboard` has no `-kind`/`-lease-file` CLI
  flags (see new issue 2).
- Real onboarding still requires nginx three-way sync + relay restart + executor
  bootstrap + verify checklist; this checkpoint does not perform any of those
  control-plane actions.

## 4. Executor shadow integration spec (phase 1, no routing switch)

Non-negotiable guardrail: phase 1 records telemetry only. It **must not** switch
routing reads, alter `sched.json` routing order, or stop production dispatch.
Existing shadow rows cover this (`execmodel-routing-phase1-shadow`,
`execbeat-consumer-phase1-shadow`, both expire 2026-12-28).

### 4.1 Producer descriptor (`internal/execmodel`)

- One descriptor per executor per sample; name must match relay backend name
  (`instabox-free`). `ExecID`/source identity must not be fabricated if absent.
- Measured 4C8G fields: populate `cpu_cores`, `mem_total_mb`, `mem_avail_mb`,
  `load1`, `sessions` as pointers from actual samples; missing measurement stays
  `nil` (unknown), never fake `0`.
- `source`: current vocabulary normalizes `plain`/empty to `resident`; custom
  `instabox` is kept as a non-standard source and `IsLeasedSource` only treats
  `colab`/`kaggle`/`modelscope` as leased (`leased` alias normalizes to
  `colab`). Therefore:
  - if the free machine is modeled as resident/always-on, set
    `source=resident`, omit lease TTL fields;
  - do **not** expect `source=leased`/custom `instabox` to enforce lease TTL in
    routing yet (new issue 3). `Lease{Kind,ID,Status,ExpiresAtMS,Accelerator}`
    may be recorded only from real lease data; expiry remains absolute Unix ms
    with `RemainingS(nowMS)` never negative/invented.
- `Capabilities`: record what the executor actually advertises; include measured
  launch/suspend-resume facts only after real observation.

### 4.2 Consumer (`internal/execbeat` + `cmd/bridge/executor_heartbeat.go`)

- One long-lived stream per executor; phase 1 consumer writes state rows only.
- Single writer per `bridge.db`: lock file `<db>.heartbeat.lock` via `TryLock`;
  a second concurrent writer must fail rc=1 rather than double-write.
- Persistence: `executor_heartbeat_state` row per executor; stale/missed frames
  transition with hysteresis `UNKNOWN/HEALTHY/SUSPECT/DEAD`. No telemetry is
  `UNKNOWN`, never assumed `HEALTHY`.
- Reconnect loop for heartbeat ingest: 1s base, exponential cap 30s, reset after
  a stream survives >= 1 minute. This is separate from serve reverse-tunnel
  reconnect (§5.1).
- State evaluation is record-only; no sched/router read path consumes it in
  phase 1.

### 4.3 Acceptance sequence for real InstaBox lane (future, after unblock)

1. Obtain approved free-only account/bootstrap path and real lease evidence
   (do not bind card, do not create paid resources).
2. Run real `bridge executor onboard -provider instabox -name instabox-free
   -profile vm-systemd` only after three-way nginx/relay readiness; token file
   must be 0600 and never appear in logs/argv/report.
3. `bridge executor apply`/`check` drift 0; relay health 200 on group and
   backend; one harmless real execute/session round-trip through relay.
4. Start one real `executor heartbeat` producer/consumer pair against an
   isolated DB; prove frames persisted, second writer rejected, state
   transitions match frames, and routing/backends production files unchanged.
5. Run 30-minute observation with the fail-acceptance script evidence JSON;
   only then promote out of checkpoint (routing changes are out of scope here).

## 5. Fail-acceptance script draft

Draft file: `scripts/acceptance-instabox-executor-shadow-20261223.sh`
(mode `0755`, bash syntax rc=0). It encodes FAIL_TO_PASS / PASS_TO_PASS local
gates plus a fail-closed real-lane evidence gate (missing evidence -> `UNKNOWN`,
rc=2, never PASS; invalid evidence -> rc=1; `--local-only` returns rc=0 only for
local smoke and still prints real-lane `UNKNOWN`).

### 5.1 Relay reconnect criteria

- `internal/executorlink`: empty targets idle healthy; per-target goroutine
  isolation; full-jitter exponential backoff base 1s, cap 1m, reset after 30s
  stable; path mirror runs before each reconnect; per-target ssh
  `ServerAliveInterval=15s` x3.
- `cmd/bridge serve`: `-reconnect-delay` clamped to >=1s, exponential cap 5m;
  short-lived tunnel (<30s) minimum 5s delay (`shortLiveMinDelay`); backoff reset
  only after >=30s uptime; ±20% jitter; permanent rejection (unauthorized /
  deregistered) stops reconnect and invokes local cleanup once; transient
  errors keep retrying; watchdog exits only when no live sessions remain (holds
  and warns while sessions are preserved).
- Required real-lane booleans: base>=1s, short-lived>=5s, cap<=5m, per-target
  isolation, path mirror on reconnect, permanent reject stops, cleanup ok, no
  token leak in logs.

### 5.2 Cooldown criteria

- Expired overflow cooldown enters half-open admissible; idle health poll does
  not add failures or extend cooldown; real failed probe renews capped; probe
  success clears; another instance's key never extends this instance's
  cooldown/quarantine; migration cooldown waits are segmented and preserve
  attempt budget; resident failure cooldown blocks admission until expiry.
- Required real-lane booleans: expired_half_open_ok, idle_poll_not_extend,
  failure_renews_capped, cross_instance_not_extended,
  preserved_across_reconnect.

### 5.3 Real-lane canary evidence gate

The script validates `--real-evidence <json>` requiring: all Gate0 positives,
non-empty approved account path, free_only true, paid_resources_used=0,
card_bound=false, bootstrap dry-run/check rc=0, token_mode=0600, no token leak,
provider=instabox, relay health 200, real exec round-trip rc=0, >=1 persisted
heartbeat frame, single-writer enforced, routing and production dispatch
unchanged, observation_seconds 0..1800, `fix/*` branch with 7-40 hex commit and
verified head, non-empty new_issues list (may be empty array).

## 6. Smoke / real commands and raw rc

All commands run inside the isolated clone with session temp dir; outputs are
desensitized and contain no token values.

| Module | Exact command | Raw rc | Evidence |
|---|---|---|---|
| Build `cmd/bridge` | `GOTOOLCHAIN=local GOCACHE=/tmp/.cache/go-build go build -o "$TMP/bridge" ./cmd/bridge` (background, `GOMAXPROCS=2`) | `0` | binary 30M at `$TMP/bridge`; initial session-cache build timed out (not counted) |
| Bootstrap CLI dry-run | `HOME="$TMP/home" BRIDGE_EXECUTORS="$TMP/executors" BRIDGE_STATE_DIR="$TMP/state" "$TMP/bridge" executor onboard -provider instabox -name instabox-free -profile vm-systemd -dry-run -json` | `0` | stderr 0 bytes; 0 files written; fields verified above |
| Go contract tests | `GOCACHE=/tmp/.cache/go-build GOTOOLCHAIN=local go test ./internal/executorlink ./internal/executor ./internal/execmodel -count=1` | `0` | `ok` all three packages (`0.126s`, `0.062s`, `0.012s`) |
| Acceptance script syntax | `bash -n scripts/acceptance-instabox-executor-shadow-20261223.sh` | `0` | syntax valid |
| Acceptance script local smoke | `bash scripts/acceptance-instabox-executor-shadow-20261223.sh --binary "$TMP/bridge" --skip-go --local-only` | `0` | `ONBOARD_DRY_RUN=... files_written=0`; real-lane still `UNKNOWN` |
| Acceptance script fail-closed | `bash scripts/acceptance-instabox-executor-shadow-20261223.sh --binary "$TMP/bridge" --skip-go` | `2` | prints `UNKNOWN` + `acceptance_rc=2` (missing real-lane evidence/path) |
| Registry validator | `python3 scripts/validate-lifecycle-registry.py` | `0` | `GREEN registry=docs/lifecycle-registry.md rows=109 cap=42 dead-code=7 dual-write=15 kill-switch=23 shadow=14 workaround=8` |
| Focused reconnect/cooldown tests | see §6.1 | filled below | targeted `cmd/bridge` and `internal/sched` |

### 6.1 Focused reconnect/cooldown tests

All targeted jobs completed rc=0: `cmd/bridge` reconnect 5 tests (`1.025s`),
`internal/sched` cooldown 6 tests (`0.263s`), `cmd/acp-remote` cooldown 4 tests
(`2.078s`). See settlement report §3 for exact commands/output.

## 7. 登记面清单 (registry surface list)

No lifecycle-registry row, env var, flag, schema/DDL, port default table entry,
or routing surface is changed by this lane. New files only: this spec doc,
settlement report, and acceptance script draft.

| Module/file | Registration surface change |
|---|---|
| `docs/lifecycle-registry.md` | **none** (not edited). Existing rows relied on: `execmodel-routing-phase1-shadow` (found 2026-12-21, expires 2026-12-28, `internal/execmodel/state.go:7,157`), `execbeat-consumer-phase1-shadow` (found 2026-12-21, expires 2026-12-28, `internal/execbeat/consumer.go:3`, `cmd/bridge/db.go:64`), `executor-onboard-metadata-dualwrite` (expires 2027-01-04, `internal/executor/policy.go:552`), `manual-insteadof-rewrite` workaround (expires 2026-12-28), `exec-path-mirror-keepalive` workaround (expires 2026-12-28). Validator rc=0 as above. |
| env/flags | **none** — reuses existing `BRIDGE_EXECUTORS`, `BRIDGE_STATE_DIR`, `BRIDGE_TOKEN`, `-provider`, `-name`, `-profile`, `-dry-run`, `-json`, `-reconnect-delay`, `-executors`, `-token-env/-token-file`; no new env or flag. |
| provider/ports | **none** — `ProviderDefaultPorts` still contains only `prized`; `instabox` uses existing generic provider sanitizer/validator and 19021/18883 allocator base. If a dedicated port reservation is later needed, that requires a separate registered change. |
| schema/DDL | **none** — reuses existing `executor_heartbeat_state` and heartbeat lock surface; no migration. |
| routing/sched | **none** — no routing read switch, no order change, no production dispatch change (phase 1 shadow only). Future promotion would require a new/updated shadow row and explicit owner/exit before enabling reads. |
| new shadow row needed? | **not for this checkpoint**; existing phase 1 rows cover record-only integration. A real InstaBox promotion lane must register its own row/evidence/exit or extend the existing rows before entering routing. |

## 8. 新问题 / New issues

1. **Blocked: missing InstaBox investigation/account path (external).**
   Phenomenon: `hidden_files/instabox-lease-investigation-20261223.md` (and
   `hidden_files/`) absent from repo/worktree/remote heads; no approved free
   InstaBox account/bootstrap or endpoint on this lease. Evidence: existence
   checks all false; `git ls-remote --heads origin` shows no matching branch.
   Impact: real-lane canary cannot start; only draft/spec can progress.
   Executor suggestion: provide approved free-only account path + investigation
   doc (or staged bundle) via broker/keeper; keep node `blocked` meanwhile; do
   not bind card or create paid resources.
2. **`executor onboard` cannot express leased providers (`kind=leased`).**
   Phenomenon: `PlanOnboard` hardcodes `KindResident` and CLI has no
   `-kind`/`-lease-file` flags; resident rejects `lease_file`. Evidence:
   `internal/executor/onboard.go`, `cmd/bridge/executor.go` flag set,
   `internal/executor/policy.go` validation. Impact: if InstaBox free
   suspend/resume requires lease TTL gating, onboarding must use a hand-written
   policy JSON + `executor apply` (not `onboard`), or CLI extension is needed.
   Executor suggestion: decide resident-vs-leased model before real onboarding;
   if leased, add explicit CLI fields in a follow-up lane and document manual
   policy workaround now.
3. **`execmodel` source vocabulary has no first-class `instabox` leased
   source.** Phenomenon: `NormalizeSource` maps `leased` to `colab` and
   `IsLeasedSource` only recognizes `colab`/`kaggle`/`modelscope`; custom
   `instabox` stays custom/unknown for lease admission. Evidence:
   `internal/execmodel/model.go` `NormalizeSource`/`IsLeasedSource`. Impact:
   phase 1 shadow must record `source=resident` (or treat lease metadata as
   advisory) and must not rely on lease TTL in routing until vocabulary is
   extended. Executor suggestion: keep phase 1 record-only; if phase 2 routing
   needs InstaBox TTL, add provider-to-owned-source mapping with tests and
   register the change before enabling reads.
4. **Operational note: direct GitHub clone timeout on lease.** Phenomenon:
   `git clone --filter=blob:none --depth=1 https://github.com/...` timed out at
   120s while broker `git ls-remote` succeeded; used isolated local clone +
   broker `insteadOf` remote. Impact: future lanes must avoid long direct clone
   waits; use broker rewrite/local seed and retry rule. Executor suggestion:
   document/inspect broker fetch behavior if this recurs; no secret in logs.
5. **Stale local base vs remote main / shallow push HTTP 400.** Phenomenon:
   `/work/bridge` HEAD `3bd5903` was not an ancestor of remote main `12e8121`
   (beta merge #67 force-updated main); shallow push of a commit whose boundary
   was stale returned HTTP 400. Impact: push silently advertised no update.
   Resolution: fetched current main depth=1 in isolated clone and replayed the
   three added files onto `12e8121`; `/work/bridge` untouched. Executor
   suggestion: verify `ls-remote` main before branching/pushing and replay
   new-only commits on current remote main when snapshot lags.

## 9. Exit / rollback

- This checkpoint changes no code/control-plane config; rollback is simply not
  merging the branch.
- Real InstaBox canary remains blocked until issue 1 is resolved; do not infer
  account access or weaken fail-closed criteria.
- Settlement is **settled pending merge**; marker written only after branch push
  and `ls-remote` head verification.
