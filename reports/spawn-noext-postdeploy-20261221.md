# SPAWN-NOEXT-POSTDEPLOY-DONE

- Lane: `fix/spawn-noext-postdeploy-20261221`
- Marker: `SPAWN-NOEXT-POSTDEPLOY-DONE`
- Repo / workdir: `bridge` (isolated clone of `main` at `f71f9ec2`, the PR#49 merge)
- Date: 2026-12-20 (UTC)
- Verdict: **probe_failed (transient transport timeout), not capability_revoked and not a backend selection failure**

## Gate0

- `hostname`: `20dd7c6f3aca` (executor container; `workspace_info` reports control host `hcss-ecs-47d5`)
- `pwd`: `/work/bridge-spawn-noext-20261220224646-12440`
- `df -h /work`: 108G total, 106G available (well above the 20G gate)

## Incident and exact trace

Lane 7331 is `fix/newapi-gap60-20261221`. It ended cancelled with **no external_id** while 16/17 neighbours in the 7317-7333 batch got one. The dispatch-side brief recovered on the control plane (`/tmp/dispatch-7331-rootfix.py`) names the trace and the failure class:

> 7331 gap60 NOEXT ... trace b0e6fb14 dispatch_repo_probe_failed class=transient attempts=4 dur_ms=72636 repo=stickland1101/newapi.git lease=lease-cred-newapi-20261216 detail=probe transport Get code.stickland.top/.../info/refs context deadline exceeded; 候选 colab-a/f/b/c 依次 capability refresh_ok+ok、checkout allow_unknown，每候选 probe 超时换下一，4 候选 72s 耗尽终局 cancelled 无 external。

This is independently confirmed in the control-plane state logs:

`tasks.jsonl:2771-2772` (start/end):

```json
{"phase":"start","trace":"b0e6fb14","kind":"acp","agent":"pi","backend":"colab-a",...,"started_at":1797804027993}
{"phase":"end","trace":"b0e6fb14","kind":"acp","agent":"pi","backend":"colab-a",...,"started_at":1797804027993,"ended_at":1797804100630,"dur_ms":72636,"exit_code":1,
 "error":"派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: class=transient attempts=4 repo=stickland1101/newapi.git backend=colab-c lease=lease-cred-newapi-20261216 status=0 denial= hint=\"\" detail=probe transport error: Get \"https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git/info/refs?service=git-upload-pack\": context deadline exceeded",
 "error_code":"dispatch_repo_probe_failed"}
```

`sessions.jsonl:18116` has the same terminal record (`kind=END`, `code=1`, `fail=true`, `ms=72636`, `trace=b0e6fb14`).

The candidate walk in `dispatch-decision.log:7010-7029`:

| time (UTC) | backend | capability | checkout |
|---|---|---|---|
| 22:00:28 | colab-a | refresh_ok + ok (lease f05fe4693794) | allow_unknown |
| 22:00:45 | colab-f | refresh_ok + ok (lease 776a485951d6) | allow_unknown |
| 22:01:03 | colab-b | refresh_ok + ok (lease d242fbfe0126) | allow_unknown |
| 22:01:26 | colab-c | refresh_ok + ok (lease 9f3074b33dbc) | allow_unknown |

Every candidate issued a capability successfully and then the repository probe timed out. The terminal record is emitted at 22:01:40, i.e. 72.6s after the first select.

## Why 72.6s exactly

In `cmd/acp-remote`:

- `credRepoProbeTimeout = 10 * time.Second` (`cred_repo_probe.go`)
- `beginRepoProbeRetry` sets `maxAttempts = migrationConfigFromEnv().leaseRetries + 1`; default `leaseRetries = 3`, so **4 attempts** (`migrate.go:145,151`)
- `repoProbeRetryDelay` is exponential from `takeoverDelay` (default 2s), capped at 30s: 2s + 4s + 8s = 14s of backoff
- 4 × 10s probe + 14s backoff + roughly 4 × 4s of candidate checkout/capability setup ≈ 73s

The observed `dur_ms=72636` matches this budget almost exactly. The retry budget, not a denial, is what ended the lane.

## Same failure before PR#49 (not a regression introduced by f71f9ec)

Trace `f37cb6a0`, `tasks.jsonl:2003-2005`, ended at 16:27:14Z with `dur_ms=80492` and the identical signature:

```text
class=transient attempts=4 repo=stickland1101/newapi.git backend=colab-f
lease=lease-cred-newapi-20261216 status=0 denial= hint=""
detail=probe transport error: Get ".../newapi.git/info/refs?service=git-upload-pack": context deadline exceeded
error_code=dispatch_repo_probe_failed
```

`dispatch-decision.log:5811-5830` shows the same four-candidate walk (`colab`, `colab-d`, `colab-e`, `colab-f`), each with `capability refresh_ok` and `ok`. This predates the PR#49 merge (21:23Z), so the class is pre-existing; PR#49 simply does not cover it.

## PR#49 is deployed and does work for its own class

`/tmp/bridge-deploy-state.json` on the control plane records `{"new":"f71f9ec","old":"d7847e4",...}` and the canary script `/tmp/canary-f71f9ec.py` was run against it. Post-deploy deterministic failover is visible for neighbour `aa363c2b`:

- `dispatch-decision.log:6999`: `stage=checkout outcome=next error_code=checkout_not_ready backend=colab`
- `7000`: reselect `colab-a`
- `7005`: reselect `colab-f`
- The dispatch ledger shows `aa363c2b` accepted on `colab-f` with external `01a29577-b1bf-723c-95a8-8785f54909fd`.

So the breaker/failover fix works for deterministic checkout failures. It does **not** shorten an all-candidates-transient probe window, because `transient` is deliberately retried rather than breaker-shorted.

The retry succeeded later: gap60 was re-dispatched as `fix/newapi-gap60b-20261221` (`/tmp/brief-gap60b.txt`, "7331 NOEXT cancelled重派"), trace `3719990e`, accepted at 22:03 on `colab` with external `01a2957b-209d-7072-b04a-0a85010beb90`. That is strong evidence the repo itself was not blocked or revoked at 22:00.

## Hypothesis table

| # | Hypothesis | Evidence for | Evidence against | Verdict |
|---|---|---|---|---|
| H1 | `capability_revoked` | None for b0e6fb14 | Every candidate logged `capability outcome=refresh_ok` and `outcome=ok`; terminal `status=0 denial= hint=""`; the known revoked case at 21:01:24 has a different signature: `capability_unavailable ... broker refused status=401 code=token-revoked hint=capability was revoked backend=colab-i` | **Rejected** |
| H2 | `probe_failed` (transient transport) | `error_code=dispatch_repo_probe_failed`, `class=transient attempts=4`, `context deadline exceeded`, 72.6s budget | None | **Confirmed (primary)** |
| H3 | `backend` | Four distinct backends were used; the window may have hit one slow relay path | Every backend was selected and issued a capability; failure followed the repo probe on all four; no backend-specific error code | **Rejected as primary**; backend is only the vantage point |
| H4 | Deploy lag / PR#49 not active | None after 22:00 | `f71f9ec` merged 21:23Z and deploy state records it; deterministic failover observed post-deploy | **Rejected**; PR#49 scope gap, not deploy lag |
| H5 | Stale/shared `lease-cred-newapi-20261216` | Same lease string appears in 7331 and 7192 | It is a long-lived shared `lane-cred-newapi` lease (bootstrapped 2026-12-16T14:19Z, renewed many times) used by several newapi lanes; b0e6fb14 refreshed and issued capability on it successfully | **Rejected as root**; explains attribution confusion only |
| H6 | Broker/git-relay latency window | Probe is an HTTP GET to the broker relay; four 10s timeouts in a row | Current real probes are fast (below) | **Likely underlying trigger**, transient |

### Classification

`probe_failed`, subclass `transient` (transport deadline), with the broker/git-relay latency window as the underlying trigger. It is not `capability_revoked` (no 401/denial, capability ok) and not a backend failure (all four backends were usable for capability issuance).

## Probe evidence (real calls, current)

Run from this executor, without printing any token value. These use this lane's own capability, not the failed token, so they cannot replay the exact 22:00 request; they test whether the broker path is persistently broken.

```bash
base="${BRIDGE_CRED_URL%/}"
curl -sS -o /dev/null -w 'http=%{http_code} time=%{time_total}s\n' --max-time 15 \
  -H "Authorization: Bearer $BRIDGE_CRED_TOKEN" \
  "$base/v1/git/git/github/stickland1101/bridge.git/info/refs?service=git-upload-pack"
```

Results (3 attempts each):

```text
repo=stickland1101/bridge.git  http=200 time=0.572740s / 0.463654s / 0.460070s
repo=stickland1101/newapi.git http=403 time=0.251475s / 0.244839s / 0.235148s  (cross-repo: expected)
unauthenticated newapi probe  http=401 time=0.253551s / 0.253232s / 0.300842s
```

The git relay is currently responsive: ~0.5s for an allowed repo, ~0.25s for a denial. The 22:00 event was therefore a transient latency window, not a permanent denial or a dead broker.

## Exact next fix

The rootfix brief already recovered on the control plane (`/tmp/dispatch-7331-rootfix.py`) defines the follow-up lane `fix/spawn-probe-transient-20261221` / `SPAWN-PROBE-TRANSIENT-DONE`. This investigation recommends executing that lane with the following design:

1. **Keep deterministic classes fail-closed.** `denied` / `missing` / `invalid` (401, 403 with denial code, revoked capability) must still short-circuit through the breaker and block immediately with repo+backend.
2. **Give transient probe failures their own wall-clock budget**, not the shared `leaseRetries` count. A minute-level budget (e.g. 90-120s) with 2s → 30s backoff, and permit candidate reuse once all candidates have been tried. This prevents a 4-candidate batch from exhausting in ~73s while still bounding the wait.
3. **On budget expiry with a successfully issued capability, degrade to allow rather than terminal-cancel.** Log `CRED-DISPATCH-PROBE-DEGRADED` with class/attempts/duration and let the session proceed, matching the existing `checkout allow_unknown` posture. A transient timeout is not evidence of a wrong repo binding; a deterministic denial still is. If the operator prefers strict blocking, the alternative is to requeue the lane instead of cancelling it, never a silent NOEXT.
4. **Optional short positive cache** keyed by repo+lease (30-60s TTL) to avoid duplicate probes when several lanes dispatch the same repo concurrently.

### Fail-first acceptance design

- **F2P (before fix FAIL):** inject `repoProbeFn` returning `{FailureClass: transient, Detail: "probe transport error: context deadline exceeded"}` (or an `httptest` server that sleeps 11s). Drive the existing dispatch harness and assert the pre-fix shape: 4 attempts, terminal `dispatch_repo_probe_failed`, no external_id.
- **F2P (after fix PASS):** same fixture either succeeds after bounded backoff or degrades to allow after the wall-clock budget, with a `CRED-DISPATCH-PROBE-DEGRADED` log and no terminal cancel.
- **P2P:** deterministic 401/403 fixture still blocks immediately with `dispatch_repo_probe_failed_blocked` and the lane-inbox marker; normal 200 probe still spawns; the 7264 breaker tests stay green.

Do not duplicate the rootfix lane from this report branch; this branch is the investigation record.

## Smoke

**No smoke: this is a pure report branch; no production module was modified.** There is no modified module to smoke. The real-call evidence gathered instead is the broker probe above (`curl` against the git relay, 200/403/401 with timings), which is not a code smoke and is not claimed as one.

## New problems

1. **Codeg lane numbers are not persisted in bridge logs.** `7331` does not appear in `dispatches.jsonl`, `tasks.jsonl`, `sessions.jsonl` or `dispatch-decision.log` as a lane id; correlation required the control-plane dispatch script. Recommend recording the codeg conversation/lane number in the dispatch ledger.
2. **Chronic `checkout allow_unknown`.** Every candidate logged `origin 不可达（缺凭据）: could not read Username for 'https://code.stickland.top'`, yet checkout was allowed. This is orthogonal to the probe but removes an early signal and makes the probe the only repo check.
3. **Shared long-lived credential lease.** `lease-cred-newapi-20261216` is reused across lanes (7331, 7192, others), so the `lease=` field in a terminal error does not identify the lane. Consider surfacing the derived capability/token id or dispatch id alongside it.
4. **No `stage=probe` decision log.** Probe attempts, class and duration exist only in the acp-remote process log. Adding a `dispatch-decision` line would make the 72s exhaustion directly visible without reconstructing it from `tasks.jsonl`.

SPAWN-NOEXT-POSTDEPLOY-DONE
