# InstaBox executor shadow checkpoint settlement (2026-12-23)

- Branch: `fix/instabox-executor-shadow-20261223`
- Base: `12e812104f1e00832acfe241538cec5ff22c8363` (checkpoint commit replayed from initial snapshot `3bd5903` after remote main force-updated)
- Marker: `INSTABOX-EXECUTOR-SHADOW-DONE`
- Status: **settled pending merge** (checkpoint only; real-lane canary is
  **blocked/UNKNOWN**, routing not entered)
- Deliverables: `docs/instabox-executor-shadow-20261223.md`,
  `scripts/acceptance-instabox-executor-shadow-20261223.sh`, this report.

## 1. What was delivered

1. Gate0 positive evidence recorded (lease host, `/work` git repo, broker
   remote via `insteadOf`, 106G free disk, isolated clone/temp).
2. Bootstrap path verified with real `bridge` binary smoke: `executor onboard
   -provider instabox -name instabox-free -profile vm-systemd -dry-run -json`
   returns rc=0, plans resident policy/register `/v1/tunnel/register-instabox`,
   bootstrap systemd package, 6 verify gates, zero files written, no token leak.
3. Executor shadow integration spec drafted for phase 1 record-only telemetry
   (descriptor fields, single-writer lock, state hysteresis, reconnect loop,
   explicit no routing switch/no production dispatch change).
4. Fail-acceptance script draft created for relay reconnect / cooldown /
   real-lane canary criteria; missing real evidence fails closed rc=2 UNKNOWN.
5. Blocked item reported without guessing: referenced
   `hidden_files/instabox-lease-investigation-20261223.md` absent and no
   approved free InstaBox account/network path on this lease. No paid resource,
   card binding, or production config action performed.

## 2. 登记面清单 (registry surface)

- `docs/lifecycle-registry.md`: **not modified**; validator rc=0
  (`GREEN registry=docs/lifecycle-registry.md rows=109 cap=42 dead-code=7
  dual-write=15 kill-switch=23 shadow=14 workaround=8`).
- Env/flags: **none new**; reused existing onboard/serve/heartbeat flags/env.
- Provider/ports: **none**; `ProviderDefaultPorts` still only `prized`;
  `instabox` uses existing generic provider validation/port allocator.
- Schema/DDL: **none**; reuses `executor_heartbeat_state` + heartbeat lock.
- Routing/sched: **none**; phase 1 shadow records only, no routing read switch,
  no production dispatch change.
- Existing shadow rows relied on: `execmodel-routing-phase1-shadow` and
  `execbeat-consumer-phase1-shadow` (both expire 2026-12-28). Future promotion
  out of shadow requires its own registered row/exit.

## 3. 冒烟 (smoke: module / exact command / raw rc)

Run in isolated clone `/work/bridge-instabox-executor-shadow-20261222-184819-27240`
with session temp dir; outputs desensitized, no token values.

| Module | Exact command | Raw rc | Result |
|---|---|---|---|
| build `cmd/bridge` | `GOTOOLCHAIN=local GOCACHE=/tmp/.cache/go-build go build -o "$TMP/bridge" ./cmd/bridge` (with `GOMAXPROCS=2`, background) | `0` | 30M binary; first session-cache attempt timed out and is not counted |
| onboard CLI dry-run | `HOME="$TMP/home" BRIDGE_EXECUTORS="$TMP/executors" BRIDGE_STATE_DIR="$TMP/state" "$TMP/bridge" executor onboard -provider instabox -name instabox-free -profile vm-systemd -dry-run -json` | `0` | `dry_run=true`, `provider=instabox`, `kind=resident`, `profile=vm-systemd`, `register_path=/v1/tunnel/register-instabox`, `listen=19021/18883`; stderr 0 bytes; files_written=0 |
| contract tests | `GOCACHE=/tmp/.cache/go-build GOTOOLCHAIN=local go test ./internal/executorlink ./internal/executor ./internal/execmodel -count=1` | `0` | all packages `ok` |
| reconnect tests (serve) | `GOCACHE=/tmp/.cache/go-build GOTOOLCHAIN=local go test ./cmd/bridge -count=1 -v -run '^(TestBackoffAfterSession|TestReconnectBackoffBounds|TestRunReversePermanentRejectCleansUp|TestRunReversePermanentRejectCleanupErrorStillStops|TestRunReverseTransientKeepsBackoff)$'` | `0` | `ok github.com/stickland1101/bridge/cmd/bridge 1.025s` |
| cooldown tests (sched) | `GOCACHE=/tmp/.cache/go-build GOTOOLCHAIN=local go test ./internal/sched -count=1 -v -run '^(TestOverflowHalfOpenIdleHealthPollDoesNotRenew|TestOverflowHalfOpenProbeFailureRenewsCapped|TestOverflowCooldownOldInstanceDoesNotBlockNewInstance|TestCooldownHalfOpenProbeFailureRenewsAtBase|TestRenewCheckoutQuarantineForDoesNotExtendOtherInstance|TestResidentFailureCooldownBlocksAdmission)$'` | `0` | `ok github.com/stickland1101/bridge/internal/sched 0.263s` |
| cooldown tests (acp-remote) | `GOCACHE=/tmp/.cache/go-build GOTOOLCHAIN=local go test ./cmd/acp-remote -count=1 -v -run '^(TestMigCool5881ExpiredCooldownHalfOpenProbe|TestMigCool5881HealthyPreferredOverHalfOpen|TestMigrationTerminalCooldownBacksOffAndResumes|TestMigCoolCombinedGateCooldownFailsFastWithGrace)$'` | `0` | `PASS` / `ok github.com/stickland1101/bridge/cmd/acp-remote 2.078s` (4 tests) |
| acceptance script syntax | `bash -n scripts/acceptance-instabox-executor-shadow-20261223.sh` | `0` | syntax valid |
| acceptance script local smoke | `bash scripts/acceptance-instabox-executor-shadow-20261223.sh --binary "$TMP/bridge" --skip-go --local-only` | `0` | `ONBOARD_DRY_RUN=instabox-free ... files_written=0`; real-lane printed `UNKNOWN` |
| acceptance script fail-closed | `bash scripts/acceptance-instabox-executor-shadow-20261223.sh --binary "$TMP/bridge" --skip-go` | `2` | `real_lane_canary=UNKNOWN acceptance_rc=2` missing real evidence/path |
| registry validator | `python3 scripts/validate-lifecycle-registry.py` | `0` | `GREEN ... rows=109 cap=42 ...` |

### 3.1 acp-remote cooldown test result

Background job finished before push: raw rc=`0`; all 4 targeted tests PASS
(`TestMigrationTerminalCooldownBacksOffAndResumes`,
`TestMigCool5881ExpiredCooldownHalfOpenProbe`,
`TestMigCool5881HealthyPreferredOverHalfOpen`,
`TestMigCoolCombinedGateCooldownFailsFastWithGrace`); package
`ok .../cmd/acp-remote 2.078s`.

## 4. 新问题 / New issues

1. **Blocked external path:** `hidden_files/instabox-lease-investigation-20261223.md`
   absent (`hidden_files/` absent), no matching remote branch, no approved free
   InstaBox account/bootstrap/endpoint on lease. Impact: real-lane canary cannot
   run; only checkpoint/spec progress. Suggestion: keeper/broker provide
   approved free-only account path + investigation doc; remain blocked, never
   bind card/create paid resources or guess a path.
2. **`executor onboard` resident-only:** `PlanOnboard` hardcodes resident and CLI
   lacks `-kind`/`-lease-file`; if InstaBox suspend/resume needs lease TTL,
   onboard can't express it. Evidence: `internal/executor/onboard.go`,
   `cmd/bridge/executor.go`, `internal/executor/policy.go`. Suggestion: decide
   resident vs leased; if leased, manual policy + `executor apply` for now or
   follow-up CLI extension with tests.
3. **No first-class InstaBox leased source in `execmodel`:** `NormalizeSource`
   maps `leased` to `colab`, `IsLeasedSource` only knows
   `colab/kaggle/modelscope`; custom `instabox` is not lease-gated. Impact:
   phase 1 shadow must not rely on lease TTL in routing; record resident or
   advisory lease data only. Suggestion: keep record-only; add explicit
   provider source mapping + registry row before any phase 2 read switch.
4. **Operational clone note:** direct GitHub clone timed out at 120s while
   broker `ls-remote` worked; workaround was isolated local clone from
   `/work/bridge` + broker-rewritten origin. No secret involved. Suggestion:
   reuse broker rewrite/local seed and retry rule; investigate broker fetch
   latency if recurring.
5. **Stale base snapshot / shallow push HTTP 400:** `/work/bridge` HEAD
   `3bd5903` was no longer an ancestor of remote main (broker `ls-remote` showed
   main `12e8121`, force-updated by beta merge #67); pushing the shallow
   boundary directly returned broker HTTP 400 (`send-pack unexpected
   disconnect`) and advertised branch absent. Resolved without touching `/work`:
   fetched `origin main` `--depth=1` into isolated clone, replayed the three
   new files as a fresh commit `87dbd98` onto `12e8121`, then pushed the
   `fix/instabox-executor-shadow-20261223` ref. Suggestion: lanes should
   `git ls-remote origin refs/heads/main` before assuming `/work/bridge` HEAD is
   current; rebase new-only commits onto fetched remote main before push.

## 5. Boundary / next step

- No routing, production config, paid resource, card binding, or secret was
  touched. Branch contains only docs/report/script.
- Next lane after unblock: execute real free-only InstaBox canary per spec,
  produce `--real-evidence` JSON, then decide phase 2 in a separately
  registered routing/lease lane.
