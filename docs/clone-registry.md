# Clone-cluster registry (克隆簇登记, 2026-12-21)

This is the single source of truth for duplicate-code cluster rows. It is a
registration + report surface only: nothing here deletes production code,
extracts a module, or rewrites behaviour. The scan/validate entry point is
`scripts/clone-registry.py` (same 9-column row format as the 7474 lifecycle
registry).

## Rules (table semantics)

- **不登记到期默认拆/删**: a cluster that expires without a new evidence row is
  assumed removable/deletable by its owner. This lane does not execute it.
- **延期须新证据 + 新日期**: extending an expiry requires new evidence and a
  new exact date in this table. A date without evidence is not an extension.
- **过期自动入账派 lane，不卡构建**: expired rows are reported by the scan and
  filed by the keeper; builds and merges are never blocked on expiry.
- Dates are counted from **2026-12-21**. Evidenced types (T1/T2/config) get at
  most 14 days; pending-evidence types (T3/T4/cross-language) get at most 7
  days. Exact dates only, never "soon"/"TBD".
- `Owner` is a chain name; `keeper` means nobody owns it yet.
- `Status` is machine checked: `<judgement>; n=<positions>; chg=<commits>;
  inc=<1|2|3>; prio=<n>`, where `prio = chg * inc`.
  - judgement: `same-knowledge` (one policy maintained twice),
    `looks-alike` (token shape only), `unknown` (not judged yet).
  - `chg` = commits touching the listed Evidence code paths in the last 90
    days (a lower bound: only listed paths count).
  - `inc` = incident association proxy from commit subjects touching those
    paths: 1 = no fix-ish commit, 2 = 1-4, 3 = >=5. It is a proxy, not a
    verified incident chain.
  - `prio` = `inc * chg`. Priority is **not** line count.
- `Type` is `clone-t1` (exact), `clone-t2` (renamed), `clone-t3` (structure /
  near-semantic, evidence pending), `clone-t4` (semantic, evidence pending),
  `clone-config` (configuration/policy shape), `clone-xlang` (cross-language).
- `Exit` starts with the disposition: `extract` (抽模块), `single-writer`
  (单写者), `generate` (生成), `keep` (保留+理由), `delete` (删除).
- `Evidence` must carry file:line. Line numbers may drift; the scan checks
  path existence, not line identity.
- `Signal` says how a touch/invocation is observed. `UNKNOWN` is honest, not a
  pass.

## Clone clusters

| Name | Type | Owner | Status | Found | Expires | Exit | Evidence | Signal |
|---|---|---|---|---|---|---|---|---|
| atomic-file-write | clone-t2 | keeper | same-knowledge; n=44; chg=54; inc=3; prio=162 | 2026-12-21 | 2027-01-04 | extract: `internal/fsutil.WriteFileAtomic` with explicit Mode/Sync/SyncDir options; policy stays at callers | internal/relayctl/relayctl.go:327, internal/execstate/reporter.go:289, internal/executor/apply.go:505, cmd/acp-remote/session_git_snapshot.go:657, internal/sched/policy.go:545, internal/sched/lease.go:185, internal/sched/affinity.go:391, internal/placement/placement.go:192, internal/providerstatus/providerstatus.go:220, internal/taskqueue/taskqueue.go:301, cmd/acp-remote/spawn_breaker.go:68, cmd/acp-remote/artifact_breaker.go:63 | 7459 F12; 7479 top#6/#7/#8/#9/#15; rg CreateTemp+Rename |
| writejson-atomic | clone-t1 | keeper | same-knowledge; n=4; chg=15; inc=2; prio=30 | 2026-12-21 | 2027-01-04 | extract: atomic JSON writer with explicit mode/sync; do not unify defaults | internal/relayctl/relayctl.go:327, internal/execstate/reporter.go:289, internal/executor/apply.go:505, cmd/acp-remote/session_git_snapshot.go:657 | 7459 F5; rg 'func writeJSONAtomic' = 4 |
| writejson-header | clone-config | keeper | looks-alike; n=8; chg=138; inc=3; prio=414 | 2026-12-21 | 2027-01-04 | keep: headers/status are contracts (dash no-store+charset, server none, stateowner json only, credbroker status); only the skeleton is parameterizable | internal/dash/dash.go:1630, internal/dash/dash.go:1637, internal/server/server.go:879, internal/stateowner/owner.go:333, internal/credbroker/server.go:549, cmd/bridge/tasks.go:77 | 7459 F5; rg 'func writeJSON' |
| sqlite-dsn-open | clone-config | db | same-knowledge; n=24; chg=57; inc=3; prio=171 | 2026-12-21 | 2027-01-04 | extract: `sqliteutil.DSN/Open(Profile)`; pragma profiles stay explicit data per domain | internal/bridgedb/store.go:292, internal/lanequeue/store.go:325, internal/credevents/schema.go:175, internal/laneqsink/spawn.go:57, internal/lanelledger/queue.go:67, internal/lanelledger/backfill.go:102, internal/dynconc/demand.go:156, internal/supplyread/supplyread.go:122 | 7459 F4; rg sqliteDSN + rg sql.Open + rg SetMaxOpenConns |
| sqlite-migration-runner | clone-t1 | db | same-knowledge; n=4; chg=39; inc=3; prio=117 | 2026-12-21 | 2027-01-04 | extract: `dbschema.Runner` parameterized by table/error type; never auto-downgrade | internal/bridgedb/store.go:309, internal/bridgedb/schema.go:1117, internal/credevents/schema.go:247, internal/credevents/schema.go:404 | 7459 F4; rg schema_migrations + rg BeginTx |
| schema-ddl-shape | clone-config | db | unknown; n=2; chg=32; inc=3; prio=96 | 2026-12-21 | 2027-01-04 | keep: two schema truth sources until column-by-column policy is judged; no merge on token shape | internal/bridgedb/schema.go:110, internal/credevents/schema.go:247 | 7479 family #13; rg 'CREATE TABLE IF NOT EXISTS' |
| rungit-exec | clone-t2 | cred-broker | same-knowledge; n=2; chg=2; inc=2; prio=4 | 2026-12-21 | 2027-01-04 | extract: one git exec primitive with explicit stderr-in-error / stderr-in-output switches and per-op timeout | internal/credbroker/bundle.go:685, internal/credbroker/gitrelay.go:1261 | 7459 F1; rg 'func .*runGit' |
| git-test-helper | clone-t2 | keeper | same-knowledge; n=6; chg=7; inc=2; prio=14 | 2026-12-21 | 2027-01-04 | extract: `testutil.RunGit` with explicit env/-C/trim parameters after the product git exec lands | internal/branchcleanup/branchcleanup_test.go:608, internal/lanelledger/settle_branch_test.go:13, cmd/bridge/branch_precheck_test.go:13, cmd/acp-remote/session_git_snapshot_test.go:60 | 7459 F1; rg 'func .*[Gg]it.*testing.T' |
| breaker-state-file | clone-t1 | acp-remote | same-knowledge; n=2; chg=5; inc=3; prio=15 | 2026-12-21 | 2027-01-04 | extract: `breakerfile.Store[T]` (load/lock/prune/atomic write) only; spawn vs artifact policy stays | cmd/acp-remote/spawn_breaker.go:43, cmd/acp-remote/artifact_breaker.go:38 | 7459 F6; 7479 exact pair |
| full-jitter | clone-t1 | session | same-knowledge; n=2; chg=3; inc=2; prio=6 | 2026-12-21 | 2027-01-04 | extract: pure `backoff.FullJitter`; attempt ownership stays at callers | internal/session/backoff.go:37, internal/executorlink/executorlink.go:334 | 7459 F6 |
| pid-starttime | clone-t1 | sched | same-knowledge; n=2; chg=15; inc=3; prio=45 | 2026-12-21 | 2027-01-04 | extract: `procutil.StartTicks/AliveWithStart`; keep caller thresholds | internal/sched/probe.go:323, internal/taskqueue/taskqueue.go:326 | 7459 F9; rg '/proc/.*/stat' |
| cred-env-onoff | clone-t2 | cred-broker | looks-alike; n=4; chg=34; inc=3; prio=102 | 2026-12-21 | 2027-01-04 | extract: `credenv.ParseOnOff` with caller-supplied empty-string policy and error text; do not fold acp `envOff` word list | internal/credtools/lease.go:62, cmd/acp-remote/cred_dispatch.go:325, internal/credgate/gate.go:394, internal/config/config.go:494 | 7459 F2/F8; rg 'BRIDGE_CRED_CAPABILITY_ONLY' |
| executor-probe-health | clone-t1 | executor | same-knowledge; n=1; chg=46; inc=3; prio=138 | 2026-12-21 | 2027-01-04 | single-writer: reuse `internal/client.Health` with the same 2s timeout; do not add a generic probe | internal/executor/onboard.go:639, internal/client/client.go:385 | 7459 F3; rg 'GET /v1/health' |
| health-fake-server | clone-t2 | keeper | looks-alike; n=8; chg=27; inc=3; prio=81 | 2026-12-21 | 2027-01-04 | extract: only the httptest lifecycle helper to `testutil`; each package keeps its own handler/fields | internal/router/router_test.go:21, internal/dash/dash_test.go:38, cmd/acp-remote/main_test.go:159, cmd/acp-remote/resume_state_test.go:133 | 7459 F10; rg 'httptest.NewServer' + /v1/health |
| dashcollect-options-wiring | clone-t2 | dash | same-knowledge; n=19; chg=60; inc=3; prio=180 | 2026-12-21 | 2027-01-04 | single-writer: one Options constructor; the existing wiring test already fails on unwired fields, so keep it and delete ad-hoc literals | internal/dashcollect/collect.go:28, cmd/bridge/dash.go:67, cmd/bridge/db_dash_collect.go:41, cmd/bridge/dash_collect_wiring_test.go:31 | 7479 top#1/#5/#10; rg 'dashcollect.Options' |
| sql-upsert-columns | clone-t2 | db | looks-alike; n=9; chg=18; inc=3; prio=54 | 2026-12-21 | 2027-01-04 | generate: derive upsert column lists from the schema owner, or prove each list is a different policy; do not hand-copy | internal/bridgedb/dash_sources.go:317, internal/bridgedb/dynconc.go:94, internal/bridgedb/executor_telemetry.go:66, internal/bridgedb/heartbeat.go:57, internal/bridgedb/sched_telemetry.go:262, internal/credevents/secrets.go:129, internal/lanelledger/eval.go:386 | 7479 top#4; rg 'ON CONFLICT.*DO UPDATE' |
| trimspace-normalize | clone-t2 | keeper | looks-alike; n=18; chg=13; inc=2; prio=26 | 2026-12-21 | 2027-01-04 | keep: field semantics differ per domain; only a trivially identical helper may move after a per-field judgement | internal/backtest/relations.go:81, internal/channelhealth/config.go:53, internal/credbroker/audit.go:139 | 7479 top#2/#11; rg 'strings.TrimSpace' |
| manifest-readers | clone-t2 | deploy | looks-alike; n=2; chg=5; inc=2; prio=10 | 2026-12-21 | 2027-01-04 | keep: two manifest contracts until field-by-field parity is proven; no merge on shape | internal/deploymanifest/manifest.go:178, internal/deployorder/manifest.go:98 | 7479 100/10 #8 |
| errclass-standalone-code | clone-t1 | session | same-knowledge; n=2; chg=35; inc=3; prio=105 | 2026-12-21 | 2027-01-04 | extract: pure `errclass.HasStandaloneCode` (pilot cluster, see report); keep classification tables at callers in shard 1 | internal/tasklog/tasklog.go:589, internal/sessionclient/pump.go:329 | rg 'func hasStandaloneCode' = 2; 6 call sites |
| errclass-taxonomy | clone-t3 | session | looks-alike; n=11; chg=101; inc=3; prio=303 | 2026-12-21 | 2026-12-28 | keep: same domain, different taxonomies and consumers; T3/T4 evidence not run, no merge on names | internal/sessionclient/pump.go:243, internal/tasklog/tasklog.go:555, internal/dash/logparse.go:190, internal/lanelledger/eval.go:298, internal/relay/death.go:88, internal/client/client.go:367, internal/sched/checkout_origin.go:122, internal/branchcleanup/branchcleanup.go:450, internal/credtools/lease.go:527, cmd/acp-remote/cred_refresh.go:98, internal/channelhealth/probe.go:351 | rg 'func .*[Cc]lassif' |
| py-truthy-helper | clone-t1 | deploy | same-knowledge; n=3; chg=2; inc=2; prio=4 | 2026-12-21 | 2027-01-04 | extract: one deploy helper module; keep scripts runnable standalone (sys.path fallback) | deploy/image-retention.py:50, deploy/disk-watermark-governor.py:55, deploy/session-archive-retention.py:61 | 7479 50/5 #5; rg 'def _truthy' |
| xlang-env-truthy | clone-xlang | keeper | looks-alike; n=4; chg=6; inc=2; prio=12 | 2026-12-21 | 2026-12-28 | keep: Go on/off parsers and Python `_truthy` may encode the same knowledge, but cross-language T4 evidence is not available; no merge without it | internal/config/config.go:494, deploy/image-retention.py:50, deploy/disk-watermark-governor.py:55, deploy/session-archive-retention.py:61 | 7479 §8 cross-language blind spot; rg truthy + rg 'case.*true.*yes.*on' |
