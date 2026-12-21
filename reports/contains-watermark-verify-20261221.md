# CONTAINS-WM-VERIFY: 5800/6162 contains recheck + lease watermark wiring (2026-12-21)

- Branch: `fix/contains-watermark-verify-20261221`
- Marker: `CONTAINS-WM-VERIFY-DONE`
- Repo: `bridge` (`stickland1101/bridge.git`)
- Pinned target: `beta@3a39c92ff77407d4c42eb606331e7adfca6064c1`
- Nature: verification + one small wiring fix. `main`/`beta` were not pushed; only this branch.

## 0. Gate0 / isolation

| Item | Evidence | Result |
|---|---|---|
| hostname | `fcb60708248d` (12-hex, not `hcss-ecs-47d5`; 12-hex alone is not sandbox proof) | continue with /work check |
| `/work` | exists; provisioned repo `/work/bridge` present | PASS |
| disk | `overlay 108G 3.9G 104G 4% /` (`df -h /work`) | PASS (>20G) |
| isolated copy | `/work/bridge-contains-wm-verify-20261221-1797808715-37801` (unique suffix, local clone of provisioned `/work/bridge`, origin reset to broker URL) | PASS |
| session tmp | `/tmp/lane-contains-wm-verify-20261221-1797808715-37801` | PASS |
| broker rewrite / credential | `insteadOf` github -> `code.stickland.top`; `credential.helper=!cred-git-helper`; no anonymous private clone, no token printed | PASS |

## 1. Contains 5800 / 6162 vs `beta@3a39c92`

### 1.1 bridge

```text
$ git ls-remote origin > bridge-lsremote-now.txt; echo rc=$?
rc=0                                  # 188 refs
$ grep -E '5800|6162' bridge-lsremote-now.txt; echo rc=$?
rc=1                                  # no ref hit
$ git for-each-ref refs/remotes/origin --format='%(refname)' | grep -E '5800|6162'; echo rc=$?
rc=1
$ git rev-parse --disambiguate=5800
# no output
$ git rev-parse --disambiguate=6162
6162bb27b54791689acb51dcae1cb4640433a359
$ git cat-file -t 6162bb27b54791689acb51dcae1cb4640433a359
tree
```

Commit-message search over all fetched heads only hits the previous contains investigation
reports (`e28c225`, `e01181e`, `3c552cf`, `11e7dd6`, `3b0ed23`), not a 5800/6162 target branch.

### 1.2 colab-lab (access now available in this environment)

The provisioned `/work/colab-lab` and its fresh lease env were used through the broker
(`git ls-remote` rc=0). No anonymous access was attempted.

```text
$ ( set -a; . /tmp/.colab-lab/cred-broker/lane-colab-lab.env; set +a; \
    git ls-remote https://github.com/stickland1101/colab-lab.git ) > colab-lsremote.txt
$ echo rc=$?
rc=0                                  # 43 refs: HEAD + 27 heads + 15 pull refs
$ grep -E '5800|6162' colab-lsremote.txt; echo rc=$?
rc=1
$ git rev-parse refs/remotes/origin/main refs/remotes/origin/beta
d1fe1e090bff83540d22a0e8b74f3a7de00e20c5
bbf718915bde25ce2277a671b785761b18acaea1
```

All 27 colab-lab heads were fetched full into an isolated clone (not shallow; 28 remote-tracking refs including origin/HEAD):
`git for-each-ref | grep -E '5800|6162'` rc=1; `git log --all --grep='5800\|6162'` empty;
`git rev-parse --disambiguate=5800` and `=6162` both empty.

**Contains conclusion:** 5800 and 6162 remain **UNKNOWN by identity** (no slug/head was ever supplied),
but the search is now exhaustive on both repos: no ref, commit message, or SHA prefix matches in
bridge (188 refs) or colab-lab (43 refs). There is no merge candidate. The previous blockers
(colab 403 / expired token) no longer apply in this environment.

## 2. Settlement ancestry / code-equivalent table recheck (pinned `3a39c92`)

The settlement table for `contains-unknown4` claimed: source head was not a beta ancestor at merge
time, it was merged, and the merge was code-equivalent (reports only; `bb464ff7..4e8dfaa1` =
3 report files, +415).

| Claim | Recheck command | Result |
|---|---|---|
| contains-unknown4 head now ancestry | `git merge-base --is-ancestor e28c225 3a39c92; echo rc=$?` | `rc=0` (YES) |
| contains-unknown3 head now ancestry | `git merge-base --is-ancestor e01181e 3a39c92; echo rc=$?` | `rc=0` (YES) |
| ES settlement merge in beta | `git merge-base --is-ancestor 4e8dfaa 3a39c92; echo rc=$?` | `rc=0` (YES) |
| code-equivalent (no code delta) | `git diff --stat 4e8dfaa^1 4e8dfaa -- . ':(exclude)reports'` | empty output, `rc=0` |
| report-only delta | `git diff --stat bb464ff7 4e8dfaa` | 3 files, +415 (contains-unknown4 154, merge-ER 128, spawn-rootfix 133) |

The settlement's ancestry/code-equivalent claims hold at `3a39c92`. The 5800/6162 rows cannot enter
that table: there is still no object to run `merge-base` or `git cherry` against.

## 3. Lease watermark (dispatch 7332) merged into beta

Dispatch numbers do not appear in git metadata (same note as the ES settlement). By the task's
semantics, `7332` is the lease supply/watermark wiring line. Every relevant commit is an ancestor of
the pinned beta:

```text
$ for c in 9074cb0 b75415c 6e6c478 e0a5d61 c4e8ec1 971f062 f1f8876 e27651b cdd0471 0b56507; do
    git merge-base --is-ancestor "$c" 3a39c92; echo "$c rc=$?"; done
9074cb0 rc=0   # sample relay supply watermark + low alerts
b75415c rc=0   # wire into periodic collect + keeper snapshot
6e6c478 rc=0   # dash per-pool reconcile + keeper snapshot
e0a5d61 rc=0   # per-pool reconcile, no synthetic 0
c4e8ec1 rc=0   # 7073 report
971f062 rc=0   # relay freshness from imported group updated_at
f1f8876 rc=0   # ingest relay-status before sampling watermarks
e27651b rc=0   # merge beta into lease-watermark-alert
cdd0471 rc=0   # merge lease-supply-watermark-verify into EQ
0b56507 rc=0   # settle relay-status alert wiring
```

**Merged: YES.**

## 4. Wiring gap found and fixed

`cmd/bridge/dash.go` builds a second `dashcollect.Options` for the in-process periodic collect
(`-collect-interval`, deployment passes `60s`). It passed backends/leases/sessions but **not**
`RelayStatusPath`, so only the one-shot `bridge db collect-dash` CLI ingested relay-status. In a
long-running dash the supply sampler therefore saw `relay_observed=0` forever and could never open a
thinning-pool alert.

Fix (one line):

```diff
--- a/cmd/bridge/dash.go
+++ b/cmd/bridge/dash.go
@@ -306,6 +306,7 @@ func cmdDash(args []string) {
 			ModelScopeLeasePath: *modelScopeCNLease,
 			SessionsPath:        *eventsFile,
+			RelayStatusPath:     *relayStatus,
 		}
```

## 5. Smoke (real process / real interface)

### 5.1 In-process dash collect (the modified wiring)

Command (session script; builds and starts the real `bridge dash`, real relay-status file, real unified DB,
then reads it back with `bridge db supply`):

```bash
/tmp/lane-contains-wm-verify-20261221-1797808715-37801/smoke-dash-inprocess-relay.sh \
  /work/bridge-contains-wm-verify-20261221-1797808715-37801/wt-beta \
  /tmp/lane-contains-wm-verify-20261221-1797808715-37801/post-fix
```

| Tree | Result | rc |
|---|---|---|
| beta pre-fix | `supply ... colab=0 kaggle=0 resident=0 open=0`; rows `[('colab',0,0),('kaggle',0,0),('resident',0,0)]` | **1** (assertion failed) |
| fixed branch | `supply ... colab=3 kaggle=1 resident=2 open=1 [pool_agents_low:kaggle]`; rows `[('colab',3,1),('kaggle',1,1),('resident',2,1)]`; `PASS: in-process collect sampled real relay agents colab=3 kaggle=1 resident=2` | **0** |

### 5.2 Official dash acceptance (three pools + missing != 0)

```bash
TMPDIR=/tmp/lane-contains-wm-verify-20261221-1797808715-37801 \
  bash scripts/acceptance-dash-bypool-verify2-20261221.sh
```

- On pinned beta `3a39c92` (pre-fix): `SMOKE_RC=0`, `ALL PASS`.
- On the fixed branch: `ACCEPTANCE_RC=0`, `ALL PASS`.

Key result lines (fixed branch):

```text
pool_watermark={"colab": [3, 1], "kaggle": [1, 1], "modelscope": [0, 1], "resident": [2, 1]}
overview_three_pool_relay={"colab": 3, "kaggle": 1, "local": 2}
missing_relay_source={"by_pool": null, "count": null, "detail": "relay 状态文件尚未上报", "status": "no_data"}
missing_registry_source={"by_pool": null, "count": null, "detail": "sessions.jsonl 未配置或不存在", "status": "no_data"}
ALL PASS (three-pool relay/transcript parity + missing!=0)
```

Missing relay is `no_data` and every unobserved pool omits `relay_agents`; it is never reported as 0.

### 5.3 Tests / build

| Command | Result | rc |
|---|---|---|
| `go test ./internal/dashcollect ./internal/bridgedb ./internal/supplyread ./internal/keepersnap -count=1` | all 4 packages ok | 0 |
| `go test ./cmd/bridge -count=1` | `ok ... 61.198s` | 0 |
| `go build ./cmd/... ./internal/...` | no output | 0 |

## 6. New issues

1. Dispatch numbers (`7332`, `5800`, `6162`) are not in git metadata; mapping is by task semantics only.
2. 5800/6162 stay UNKNOWN by identity even after both bridge and colab-lab refs/commits were searched;
   resolving them still needs the original lane/ledger slug or head SHA.
3. The same `collectOpts` block also omits `ModelScopeAILeasePath` (and `LockTimeout`). This is a
   separate, pre-existing observation, not fixed here to keep the change to the relay wiring.
4. No unit test covers the dash in-process option wiring; this fix is guarded by the real-process smoke above.

## 7. Settlement

- Contains 5800/6162: **UNKNOWN** (exhaustive ref/commit search on bridge and colab-lab found no match).
- Settlement ancestry/code-equivalent table: **verified correct** against `beta@3a39c92`.
- Lease watermark 7332: **merged in beta**; in-process relay wiring gap found, fixed, and smoked
  (colab=3, kaggle=1, resident=2; missing != 0).
- Push: this branch only (`fix/contains-watermark-verify-20261221`); never `main`/`beta`.

`CONTAINS-WM-VERIFY-DONE`
