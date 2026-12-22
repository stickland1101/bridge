# Merge batch 1833 settlement

- Task branch: `fix/merge-bridge-batch-20261222-1833`
- Marker: `MERGE-BRIDGE-BATCH-1833-DONE`
- Repo: `stickland1101/bridge`
- Baseline beta: `0294cdf1ff167f7a3a34d015ccab827ac0efe5cc` (already contains 7868+7871+7878 via 1648)
- Final merged beta head: `224ab12d7dce64407157f4c0127f213502019d91`
- Task branch pre-report head: `224ab12d7dce64407157f4c0127f213502019d91` (this report commit is next on the task branch; beta does not include this report)
- Policy: single writer in isolated clone `/work/bridge-merge1833`; no main merge/push; beta pushed successfully once at the end. 7873/7874 are void and untouched; 7905/7907/7895/7861 belong to the next batch and were untouched.

## Gate0 positive checks

| Check | Result |
| --- | --- |
| hostname is not control-plane `hcss-ecs-47d5` | PASS — observed execution hostname `373bf9415328` (not used as sole sandbox proof) |
| `/work` exists and target is git repo | PASS — `/work` exists; `/work/bridge` is a git work tree on `main@5cdc51b` |
| remote routed via `insteadOf` to broker | PASS — `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; global `insteadOf` rewrites `https://github.com/` and `git@github.com:` to the broker path (plus cnb rewrites) |
| disk sufficient | PASS — `df -h /work`: overlay 108G total, 105G available, 3% used |
| credentials | PASS — broker capability helper only; no credential value written to logs/report/commit |
| partial/shallow restrictions | PASS — clone used `--filter=blob:none --no-checkout`; `is-shallow-repository=false`; no `--no-filter`, `--unshallow`, or `--find-object` |

No BLOCKED condition persisted.

## Per-branch verification and merge result

Merge order: 7860 → 7876 → 7866 → 7886, then integration schema fix `224ab12`. All four merged source tips are ancestors of HEAD (`git merge-base --is-ancestor <source-head> HEAD` rc=0).

| PR / branch | Source head | Merge-base with beta | Unique commits | Source marker found | Merge / integration commit |
| --- | --- | --- | ---: | --- | --- |
| #7866 `fix/lane-queue-true-scheduling-20261222` | `0e2c7294beead6946704d940ba88eebbdb15019d` | `29099487750ef0d69c7efeda069aac0d6dd2f1ac` | 4 | `LANE-QUEUE-SCHEDULING-DONE` | `89dfa6dbbfe900f8194f2d4895ce68448a6ac4b2` |
| #7877 `fix/branch-metrics-dash2-20261222` | `b16f062cbcf0e5d89744e0d941781f2fb96deffd` | `29099487750ef0d69c7efeda069aac0d6dd2f1ac` | 2 | none (no settlement report) | **SKIPPED — not merged**; ancestor check rc=1 |
| #7886 `fix/merge-delete-branch-next-20261222` | `5d3adef598b6cfc4981a9545764bb4b73b95ec63` | `0de6d2bce5f1d8269c5f0a3917db0638d08abcbc` | 3 | `MERGE-DELETE-BRANCH-NEXT-DONE` (report header) | `45e6c68690c00f8e4940f6354a10e410bb211668` |
| #7860 `fix/trunk-docs-channel-20261222` | `7e09f657d65719663fcab20f84b8be018d57afaf` | `7b63ea2e804f7cd33510cf14e390472ca5de5f3f` | 6 | `TRUNK-DOCS-DONE` | `f78ff34b111e996ddcf7ce5bb5ca434265855677` |
| #7876 `fix/branch-delete-propose2-20261222` | `54a7a5734c8e411d58d9029bb3fac655697e39b0` | `29099487750ef0d69c7efeda069aac0d6dd2f1ac` | 6 | `BRANCH-DELETE-PROPOSE2-DONE` | `b60513ac702657ca4cf6731b5e314b0eebc3dab4` |

### Skipped #7877 (no hard semantic resolution)

`git merge-tree --write-tree beta origin/fix/branch-metrics-dash2-20261222` rc=1 with conflicts in:

- `internal/bridgedb/schema.go`
- `internal/bridgedb/schema_v13_test.go`
- `internal/bridgedb/schema_verify.go`
- `internal/bridgedb/store.go`

The branch adds `branchMetricsSchemaVersion = 15` and timestamp migration `20261222073537_branch_metrics.go` (`branch_metrics` table), colliding with beta's schema high-water (now 18), branch SLA/metrics surfaces, and verification/tests. It has only 2 code commits, no `reports/branch-metrics-dash2-20261222.md`, and no `*-DONE` marker. Per instruction it was not hard-resolved, not merged, not deleted; it needs a semantic rebase against schema v18 plus a settlement report in a later batch.

## Conflict resolution semantics

### #7866 merge (`89dfa6d`)

Textual conflict: `cmd/bridge/reconciler_owner.go` (beta had `train_changes` flag/comment and summary counter; branch added schedule flags/counters). `internal/bridgedb/store.go` auto-merged.

Resolution: kept beta's `train_changes` materialize-pipeline flag/comment and `train_changes=%d` summary field, and added 7866's schedule flags and schedule counters to the same summary line. No queue/DDL logic rewritten.

### #7886 merge (`45e6c68`)

Textual conflict: `cmd/bridge/branch.go` (beta already had `classify`/`sla`; branch added `preserve`/`reconcile`).

Resolution: union of switch cases `classify`, `sla`, `preserve`, `reconcile`; usage updated to `<cleanup|precheck|classify|sla|preserve|reconcile>`. No branch cleanup proof semantics changed.

### #7860 merge + integration schema fix (`f78ff34`, `224ab12`)

#7860 merged clean, but its timestamp migration `20261222065500_docs_channel` adds a fifth timestamp migration on top of beta's schema, so fresh DB migration high-water became 18 while `CurrentSchemaVersion` was still 17. Failure-first evidence on merged head before fix:

```text
--- FAIL: TestBranchEventsAndSLAMetricsShadowStore (0.10s)
    branch_events_test.go:19: schema=18 want current 17 (>= branch_events 16)
--- FAIL: TestINFRA2MigrationNumberingAndNewTables (0.00s)
    infra2_acceptance_test.go:54: CurrentSchemaVersion=17, expected legacy+timestamp high-water=18
--- FAIL: TestSchemaV13FreshAndV12Upgrade (0.06s)
    schema_v13_test.go:53: fresh health={Status:ok ... SchemaVersion:18 BinarySchemaVersion:17 ...}
...
FAIL	github.com/stickland1101/bridge/internal/bridgedb
```

Integration fix `224ab12d7dce64407157f4c0127f213502019d91`:
- added `docsChannelSchemaVersion = 18` and set `CurrentSchemaVersion = docsChannelSchemaVersion`;
- registered `docs_numbers`/`docs_index_state` tables and their indexes in `requiredSchemaTables`/`requiredSchemaIndexes` under migration id `20261222065500_docs_channel`;
- updated `schema_v13_test.go` assertions for 18;
- added docs table/migration rollback entries to `schema_v9_test.go`.
- After fix: full `internal/bridgedb` tests rc=0 and final combined key tests rc=0 (verbatim below).

#7860 and #7876 merged clean without textual conflicts (`f78ff34`, `b60513a`).

## Verification commands and exact results

All commands run on final merged tree content (`224ab12`, excluding this report-only commit).

### Whole-tree build/vet

```text
$ cd /work/bridge-merge1833
$ go build ./...
BUILD_RC=0
$ go vet ./...
VET_RC=0
```

### Key package tests (final tree content)

```text
$ go test ./cmd/bridge ./internal/bridgedb ./internal/branchcleanup ./internal/trunkdocs ./internal/lanelledger ./internal/laneqsink ./internal/credbroker -count=1 -timeout 800s
ok  	github.com/stickland1101/bridge/cmd/bridge	83.227s
ok  	github.com/stickland1101/bridge/internal/bridgedb	10.025s
ok  	github.com/stickland1101/bridge/internal/branchcleanup	2.081s
ok  	github.com/stickland1101/bridge/internal/trunkdocs	0.571s
ok  	github.com/stickland1101/bridge/internal/lanelledger	4.258s
ok  	github.com/stickland1101/bridge/internal/laneqsink	1.344s
ok  	github.com/stickland1101/bridge/internal/credbroker	95.677s
KEY_TESTS_RC=0
```

Earlier targeted runs also passed on the merged tree before the schema hotfix (`cmd/bridge` rc=0, `internal/credbroker` rc=0, `branchcleanup`/`trunkdocs`/`lanelledger`/`laneqsink` ok) and `internal/bridgedb` passed rc=0 after the hotfix (`ok ... 7.136s`).

## Module smokes (real binary, rc verbatim)

Binary rebuilt on final tree content:

```text
$ go build -o /tmp/bridge-merge1833-1833/smoke/bridge ./cmd/bridge
BUILD_BIN_RC=0
```

### #7866 lane-queue true scheduling smoke

```text
$ BRIDGE_BIN=/tmp/bridge-merge1833-1833/smoke/bridge bash scripts/lane-queue-true-scheduling-smoke.sh
LANE_QUEUE_FINAL_RC=0
...
rc[shadow]=0
before_shadow=(6, 0, 0, 0, 0)
after_shadow=(6, 0, 0, 0, 0)
shadow_actions={'would_adopt': 6, 'would_claim': 6}
rc[real1]=0
rows_after_claim=(6, 6, 6, 6, 6, 6, 6)
rc[real2]=0
rows_after_dispatch=(6, 6, 6, 6)
rc[real3]=0
rows_after_complete=(6, 6, 6, 6)
RESULT=PASS lane_queue_true_scheduling tickets=6 shadow_writes=0 chain=queued->granted->dispatched->completed
```

### #7886 merge-delete-branch-next smoke

```text
$ BRIDGE_BIN=/tmp/bridge-merge1833-1833/smoke/bridge bash scripts/acceptance-merge-delete-branch-next-20261222.sh
MERGE_DELETE_FINAL_RC=0
...
ASSERT OK: cleanup refuses before ancestry preserve rc=2
ASSERT OK: preserve plan rc=0
ASSERT OK: preserve apply rc=0
ASSERT OK: reconcile sees deletable rc=0
ASSERT OK: cleanup deletes after ancestry preserve rc=0
ASSERT OK: reconcile sees resolved rc=0
ASSERT OK: protected beta is refused rc=2
ASSERT OK: protected beta unchanged <fixture-head>
SMOKE RESULT: PASS
```

### #7860 docs gate/index/number smoke

Isolated real git repo fixture (ADR 0001 baseline on `main`, ADR 0002 on `docs-smoke`):

```text
$ .../bridge docs gate -dir <repo> -base main -head docs-smoke
DOCS_GATE_FINAL_RC=0
DOCS_GATE=DOCS-LIGHT machine=true merge_base=3919fe0e3b44e2a7717bd0a6a8ebf6f95f6b384e
  check frontmatter-schema ok=true
  ... (all 9 checks ok=true)

$ .../bridge docs index -dir <repo> -db <repo>/docs.db -lock <repo>/docs.lock -json
DOCS_INDEX1_FINAL_RC=0
  "docs": 2, "written": true, "debounced": false

$ .../bridge docs index -dir <repo> -db <repo>/docs.db -lock <repo>/docs.lock -json
DOCS_INDEX2_FINAL_RC=0
  "docs": 2, "written": false, "debounced": true

$ .../bridge docs number reserve -db <repo>/docs.db -kind adr -path docs/adr/0001-base.md -json
DOCS_RESERVE_FINAL_RC=0
{"kind":"adr","number":1,"path":"docs/adr/0001-base.md"}

$ .../bridge docs number claim -db <repo>/docs.db -kind adr -number 1 -path docs/adr/0002-smoke.md
DOCS_COLLISION_FINAL_RC=1
bridge docs number claim: trunkdocs: adr/rfc number already taken: adr 1 is owned by "docs/adr/0001-base.md"
```

### #7876 branch-delete propose real `cmd/cred-broker` smoke

Committed source smoke log `reports/branch-delete-propose2-20261222-smoke.log` contains real-broker admin-unix-socket evidence for eligible/not-merged/protected/already-absent/unknown and execute agreement. Additionally rerun on merged tree with real `cmd/cred-broker` + admin unix socket:

```text
$ go build -o /tmp/cb1833/cred-broker ./cmd/cred-broker
BUILD_CRED_BROKER_RC=0
$ curl --unix-socket ... -X POST ... /v1/delete-merged/propose -d '{"mode":"manual","repo":"stickland1101/bridge","branch":"beta","expected_head":"..."}'
PROPOSE_PROTECTED_CURL_RC=0
{"ok":false,"propose":true,"grade":"protected","would_delete":false,...,"code":"delete-denied",...,"hint":"ref deletion is limited to merged fix/feat source branches; protected refs are never deletable"}

$ curl ... /v1/delete-merged/propose -d '{"mode":"manual","repo":"stickland1101/bridge","branch":"fix/no-such-smoke","expected_head":"..."}'
PROPOSE_UNKNOWN_CURL_RC=0
{"ok":false,"propose":true,"grade":"unknown","would_delete":false,...,"code":"upstream-error",...,"hint":"cannot read the upstream refs","retry_after_s":15}

audit rows written: 2
secret leak grep count: 0
```

`internal/credbroker` full package tests also passed on final tree (95.677s).

## Registration surface item-by-item

| Surface | #7866 lane queue scheduling | #7886 merge-delete next | #7860 trunk docs | #7876 delete-merged propose | #7877 skipped |
| --- | --- | --- | --- | --- | --- |
| registry | no external row edited; planned rows `owner-schedule-shadow`, `owner-schedule-real`, `lane-mirror-adopt`; migration/file evidence in `docs/lane-queue-true-scheduling.md` | no env/lifecycle row; command registry `branch` switch adds `preserve`, `reconcile`; `branchUsage` updated | DB tables `docs_numbers`, `docs_index_state`; subject `docs-indexer`; CLI `bridge docs gate|index|number`; migration `20261222065500_docs_channel` registered by timestamp id | one line-reference update in `docs/lifecycle-registry.md` for existing `BRIDGE_CRED_DELETE_MERGED`; no new row | none; no report/marker |
| env / config | `BRIDGE_OWNER_SCHEDULE=off` default plus `KILL`, `PROJECT`, `READY_MIN=6`, `LEASE=2m`, `BACKOFF=5s`, `BACKOFF_MAX=5m`, `BATCH=0`, `SHADOW_LEDGER`, `ADOPT` | none added; no kill switch because preserve defaults plan-only and reconcile is read-only | `BRIDGE_REF_ALLOW_RESTRICTED=off\|shadow\|enforce` default shadow; `BRIDGE_DOCS_INDEX_LOCK`, `BRIDGE_STATE_DIR`, `BRIDGE_DB` | reuses existing `BRIDGE_CRED_DELETE_MERGED` gate; no new env | none |
| schema / DB | zero DDL; reuses `lane_queue` columns/indexes; shadow JSONL is 0600 file | none; JSONL preserve ledger only, no `bridge.db` migration | adds `docs_numbers`/`docs_index_state` + indexes; after merge `docsChannelSchemaVersion=18`, `CurrentSchemaVersion=18`; verify list/tests/rollback updated in `224ab12` | none; propose rows use existing append-only `cred_events`/audit shape event `use.propose-delete` | would add `branch_metrics` via `20261222073537_branch_metrics` and `branchMetricsSchemaVersion=15`; NOT merged |
| CLI / entrypoint | flags/env wiring in `reconciler-owner serve`; default off; modes off/shadow/single/full | `bridge branch preserve`, `bridge branch reconcile`; exits 0/2 and protected refusal rc=2 | `bridge docs gate`, `bridge docs index`, `bridge docs number reserve\|claim`; gate rc 0/3/4, number collision rc=1 | `POST /v1/delete-merged/propose` mounted on admin socket only; data plane unchanged | skipped |
| double-write / shadow | old laneq SQLite remains authority; owner mirrors/adopts one-way `legacy_mirror -> native`, never claims legacy_mirror; shadow writes would-* JSONL only | preserve defaults plan-only (`planned`, `applied:false`); `-apply` explicitly pushes ancestry-only merge parent; reconcile read-only | index writes `INDEX.md` + `docs_index_state`; number truth in `docs_numbers`, frontmatter checked via `Claim` | read-only shadow evaluation shares single `serve()` with execute; never pushes/advances ref; `use.propose-delete` row distinguishes shadow from execute | skipped |
| deployment / switch | no deploy; default off; kill switch documented | no deploy/config change | no deploy; `BRIDGE_REF_ALLOW_RESTRICTED` remains shadow by default; no cron/daemon wiring | no deploy; existing delete-merged switch gates both endpoints | skipped |
| conflict surface | documented 7859 trunk queue / 7856-58 / 7788 / 6240; merge conflict in `reconciler_owner.go` resolved keeping beta `train_changes` | documented 7879 ledger/`branch.go` and 7880 `branch.go` overlap; merge conflict in `branch.go` resolved union with beta `classify`/`sla` | conflict with beta schema high-water resolved in `224ab12`; `INDEX.md` indexer-only; number concurrency via SQLite `BEGIN IMMEDIATE` | documented overlap with in-flight r2 `/v1/branch-delete/propose` endpoint in `server.go`; merged clean | conflicts in `schema.go`, `schema_v13_test.go`, `schema_verify.go`, `store.go`; skipped |

## Conflict cross-check

- Merged batch branches were cross-checked against beta before merge with `git merge-tree --write-tree`; only 7866 (`cmd/bridge/reconciler_owner.go`), 7886 (`cmd/bridge/branch.go`), and skipped 7877 (4 schema files) conflicted.
- 7860/7876 merged clean textually; 7860's schema interaction with beta was caught by `internal/bridgedb` tests and resolved semantically in `224ab12`.
- 7873/7874 void: untouched. 7905/7907/7895/7861 next-batch: untouched.
- Main was not merged/pushed by this lane. Initial control worktree `/work/bridge` remains `main@5cdc51b`; remote main was observed externally at `2b77471` at final ls-remote (not changed by this lane).
- No source-branch deletion was attempted for skipped 7877.

## Shadow exit item-by-item

| Shadow / compatibility surface | Exit condition / owner | Current state |
| --- | --- | --- |
| #7866 scheduler `off`/`shadow`/`single`/`full` + `BRIDGE_OWNER_SCHEDULE_KILL` | explicit ops switch; shadow exit requires `ready>=6`, would-claim order match, zero native/claim/lease growth; single 24h no reclaim storm; full with kill switch | defaults off; smoke proves shadow zero write and real chain queued→granted→dispatched→completed; no production DB touched |
| #7866 `legacy_mirror` → `native` and lanes projection | mirror rows migrated one-way without row deletion; lanes projection planned exit 2026-12-31 or explicit extension | smoke proves 6 rows adopted preserving identity; no production switch flipped |
| #7886 preserve/reconcile | plan-only by default; explicit `-apply` exits to real ancestry commit; reconcile read-only | smoke proves refusal before preserve, plan/apply/reconcile/cleanup chain, protected beta refusal |
| #7860 docs index dual-face (`INDEX.md` + `docs_index_state`) and `BRIDGE_REF_ALLOW_RESTRICTED` | shadow default; enforce switch requires separate rollout/rollback drill; indexer daemon/SLA wiring is debt | gate/index/number smoke passed; ref_allow enforce not enabled |
| #7876 delete-merged propose | always read-only shadow diagnostic sharing execute decision; exit is consolidation with r2 endpoint, not a production data path | smoke + package tests passed; propose never deletes; execute route unchanged |
| Source branch deletion | after verified merge, attempt broker delete; 403 recorded, no force workaround | all 4 merged source branches got HTTP 403; left for human/PR cleanup |

## 全流程 (all-process)

### Resources touched

- Isolated partial clone/worktree `/work/bridge-merge1833` (local `beta` + task branch `fix/merge-bridge-batch-20261222-1833`); `/work/bridge` inspected only, not modified.
- Remote refs: four source refs fetched/read; `refs/heads/beta` updated once successfully from `0294cdf` to `224ab12`; task branch pushed with this report; four source-delete attempts refused 403.
- `/tmp/bridge-merge1833-1833` (logs, real `cmd/bridge` binary, docs smoke fixtures) and `/tmp/cb1833` (real `cmd/cred-broker` binary/config/audit fixture); no production DB touched.
- SQLite smoke DBs under `/tmp` only; `schema_migrations` ledger exercised through version 18; docs tables and propose audit rows covered by smokes/tests.
- `lane_notify` control-plane inbox for milestone/settlement (lane id `merge-bridge-batch-20261222-1833`, trace `f5de2aea`).
- Credentials via broker capability only; no credential value logged or committed.

### If a resource is missing / failure behavior

- `/work` or checkout missing: check `insteadOf` rewrite first, then reconstruct isolated clone from broker remote (not triggered after Gate0).
- Source ref missing/head mismatch: fail merge; fetch explicit ref from broker; do not guess (all five checked via ls-remote, four matched task SHAs and merged).
- DB missing: bridgedb migrates fresh DB; docs index without DB only writes files without SLA proof; missing 7847 sample stays UNKNOWN.
- Broker transport failure: first beta push attempt returned HTTP 502 with zero remote update; verified remote still `0294cdf`, rechecked connectivity, then single successful push `0294cdf..224ab12` (recorded below).
- Source deletion refused: recorded 403 honestly; no force delete or credential workaround.
- 7877 conflict/missing report: skip and report, do not hard-resolve unclear schema semantics.

### PLAN debts / follow-ups

1. Rebase #7877 branch-metrics against schema high-water 18 and existing branch SLA/metrics surfaces, add settlement report/marker, then re-run whole-tree gate.
2. #7860 7847 content sample is UNKNOWN; provide sample and rerun docs gate/index; add docs-indexer scheduled wiring/SLA alerting and `BRIDGE_REF_ALLOW_RESTRICTED=enforce` drill.
3. #7876 consolidate `/v1/delete-merged/propose` with in-flight r2 `/v1/branch-delete/propose`; #7886 unify preserve ledger with 7879 cleanup ledger after rebase.
4. #7866 schedule rollout steps (off → shadow → single → full) and lanes projection exit 2026-12-31 (or explicit extension); optional `lease_expires_at` index at larger scale.
5. Clean up four source branches after review (broker currently returns 403 for delete).

## Source branch deletion attempts (verbatim 403)

Attempted only for the four merged source branches; skipped 7877 was not deleted.

```text
$ git push origin --delete fix/lane-queue-true-scheduling-20261222
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
DELETE_fix_lane-queue-true-scheduling-20261222_RC=1

$ git push origin --delete fix/merge-delete-branch-next-20261222
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
DELETE_fix_merge-delete-branch-next-20261222_RC=1

$ git push origin --delete fix/trunk-docs-channel-20261222
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
DELETE_fix_trunk-docs-channel-20261222_RC=1

$ git push origin --delete fix/branch-delete-propose2-20261222
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
DELETE_fix_branch-delete-propose2-20261222_RC=1
```

Result: broker refused all four deletions with HTTP 403; no force deletion attempted. Source branches remain for human/PR cleanup.

## Final pushes

- First beta push attempt hit transient broker HTTP 502 and did **not** update the remote:
  ```text
  $ git push origin beta:refs/heads/beta
  error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502
  send-pack: unexpected disconnect while reading sideband packet
  fatal: the remote end hung up unexpectedly
  Everything up-to-date
  PUSH_BETA_RC=1
  ```
  Verified `git ls-remote origin refs/heads/beta` still returned `0294cdf1...`.
- After connectivity recovered, single successful beta push:
  ```text
  $ git push origin beta:refs/heads/beta
  To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
     0294cdf..224ab12  beta -> beta
  PUSH_BETA_RETRY_RC=0
  $ git ls-remote origin refs/heads/beta refs/heads/main
  224ab12d7dce64407157f4c0127f213502019d91	refs/heads/beta
  2b77471c6ba931d9d832f229a535de2d88468e11	refs/heads/main
  ```
- Task report branch `fix/merge-bridge-batch-20261222-1833` is pushed after this report commit; its remote head matches local HEAD (self-check in final `lane_notify`).
- Main was never pushed or modified by this lane.

## 新问题

1. **#7877 skipped**: schema high-water/version collision plus missing settlement report/marker; not merged, not deleted. Recorded above as the explicit unresolved branch of this batch.
2. **Schema high-water after #7860 merge**: `docs_channel` raised fresh DB high-water to 18 while `CurrentSchemaVersion` remained 17; `internal/bridgedb` tests failed until integration commit `224ab12` allocated `docsChannelSchemaVersion=18`, added verify requirements, updated v13 assertions, and extended v9 rollback drops. Resolved and verified.
3. **#7860 inherited evidence gap**: 7847 content sample remains UNKNOWN in source report; not claimed as PASS.
4. **Transient broker HTTP 502 during first beta push attempt**: failed with no remote update; connectivity recovered and one successful push updated beta. Recorded honestly, no alternative credential path used.
5. **Remote main moved externally** from initial `5cdc51b` to `2b77471` during the batch; this lane neither caused nor touched main.

MERGE-BRIDGE-BATCH-1833-DONE
