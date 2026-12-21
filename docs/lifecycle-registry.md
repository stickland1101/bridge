# Lifecycle registry (存量生命周期大赦登记, 2026-12-21)

This is the single source of truth for lifecycle amnesty rows. It is a
registration + report surface only: nothing here deletes production, changes a
cap value, or rewrites behaviour. The validation script is
`scripts/validate-lifecycle-registry.py`.

## Rules (table semantics)

- **不登记到期默认删/拆**: an item that expires without a new row is assumed
  deletable/removable by its owner.
- **延期须新证据 + 新日期**: extending an expiry requires new evidence and a
  new exact date in this table. A date without evidence is not an extension.
- **过期 keeper 自动入账派 lane，不卡构建**: expired rows are picked up by the
  keeper, which files a lane. Builds and merges are never blocked on expiry.
- Dates are counted from **2026-12-21**: shadow/workaround rows get a 7-day
  review date, other rows at most 14 days, kill switches are permanent and
  record the next monthly-drill checkpoint (`每月演练`). Exact dates are
  written, never "soon"/"TBD".
- `Owner` is a chain name; `keeper` means nobody owns it yet.
- Every `cap` row carries `source=measured|external|user|estimate|none|taskbook`
  in Evidence. `source=none` is a valid marker but an unsourced finite value:
  it is a bug, listed in the report, not a pass.
- `Signal` says where a touch/limit is observable. `UNKNOWN` is honest, not a
  pass.

## Shadow / dual-run (review 2026-12-28)

| Name | Type | Owner | Status | Found | Expires | Exit / cleanup path | Evidence | Touch / invocation signal |
|---|---|---|---|---|---|---|---|---|
| dash-db-read-shadow | shadow | dash | shadow-only; legacy JSON+probe remains authoritative; applied=false | 2026-12-21 | 2026-12-28 | keep observing 7 days; cut over only via separate approved switch or delete shadow path on 2026-12-28; retire legacy overview read path by 2027-01-04 | internal/dash/db_read_shadow.go:26, internal/dash/db_read_shadow.go:281, internal/dash/dash.go:285, docs/dash-db-read-shadow-20261221.md:1 | `dash: db-read-shadow applied=false status=...` log and `db_read_shadow` snapshot field |
| dynconc-controller-shadow | shadow | dynconc | shadow-only; enforce not implemented | 2026-12-21 | 2026-12-28 | implement enforce, then cut over; otherwise delete | internal/dynconc/policy.go:86, internal/dynconc/policy.go:227, internal/dynconc/controller.go:182 | `bridge dynconc tick` decision line with applied=false |
| reconciler-owner-shadow-tick | shadow | reconciler | resident default shadow; single writer for lanes/lane_events/dynconc_*; observation only, no dispatch | 2026-12-21 | 2026-12-28 | keep as observation loop while dynconc enforce is reviewed; otherwise stop/remove compose service + systemd unit | cmd/bridge/reconciler_owner.go:33, deploy/docker/entrypoint-reconciler-owner.sh:61, deploy/docker/compose.control.yml:533, deploy/systemd/bridge-reconciler-owner.service:12 | `bridge reconciler-owner status` fresh=true and five-table row counts |
| dynconc-queue-truth-auto | shadow | dynconc | shadow; queue is not authoritative | 2026-12-21 | 2026-12-28 | set queue_truth=on once queue is authoritative; delete empty-stale fallback | internal/dynconc/policy.go:86, internal/dynconc/demand.go:18, internal/dynconc/demand.go:167 | tick input_summary queue rows/truth |
| routing-dynamic-order-shadow-compare | shadow | router | dynamic order live; old order only compared in log | 2026-12-21 | 2026-12-28 | after parity window delete DYN-SHADOW log and oldShadowOrder | internal/router/router.go:736, internal/router/router.go:781-793, docs/routing-settings.md:164 | log `DYN-SHADOW ... changed=` |
| laneq-sink-shadow | shadow | lanequeue | default shadow; never calls codeg | 2026-12-19 | 2026-12-28 | flip to real only after acceptance with BRIDGE_LANE_ALLOW_REAL=1 and CODEG_TOKEN | internal/laneqsink/sink.go:76, cmd/bridge/laneq.go:122, deploy/docker/compose.control.yml:400, deploy/systemd/bridge-laneq-sink.service:15 | `bridge laneq status` sink_ledger non_shadow/shadow_ok |
| laneq-shadow-seed-cron | shadow | lanequeue | shadow seed cron resident | 2026-12-19 | 2026-12-28 | delete cron after cutover | deploy/cron/bridge-laneq-shadow-seed.cron:1 | cron log and shadow queue rows |
| execmodel-routing-phase1-shadow | shadow | execmodel | phase 1: record only, routing read side not switched | 2026-12-21 | 2026-12-28 | switch routing read side or delete | internal/execmodel/state.go:7, internal/execmodel/state.go:157 | state rows only; no dispatch action |
| execbeat-consumer-phase1-shadow | shadow | execbeat | phase 1: record only, no routing switch | 2026-12-21 | 2026-12-28 | switch routing read side or delete | internal/execbeat/consumer.go:3, cmd/bridge/db.go:64 | executor_heartbeat_state row count |
| sched-costdispatch-provider-weight-shadow | shadow | sched | shadow-only since 2026-12-03 | 2026-12-03 | 2026-12-28 | enable the switch or delete providerWeightShadow | internal/sched/costdispatch.go:1, internal/sched/costdispatch.go:128-131, cmd/bridge/sched.go:445-451 | `sched why` prefix shadow/shadow-off |
| laneq-shadow-evidence-runner | shadow | lanequeue | read-only evidence tooling | 2026-12-19 | 2026-12-28 | keep as acceptance tool or delete after cutover | internal/laneqshadow/runner.go:1, scripts/laneq-shadow-evidence-run.sh:13 | script rc and acceptance output |
| colab-pool-last-selected-rotation | shadow | sched | 池选路最近选中轮转惩罚（300s 窗口×0.9）仅在本分支实现，尚未 canary/部署 | 2026-12-21 | 2026-12-28 | 部署/canary 观察 7 天：选路分布确认分散后保留为公平契约并清理旧手工分散约定；否则删除 LastSelected/recordPoolPick/惩罚 | internal/sched/colab_pool.go:74-78, internal/sched/colab_pool.go:147-213, internal/sched/colab_pool.go:756-802 | `colab-inflight.json` `last_selected` 字段与池选路决策日志 |
| disk-retention-dryrun-owner | shadow | retention | dry-run default; apply behind ack gate; cron and systemd owners wired | 2026-12-21 | 2026-12-28 | keeper reviews dry-run inventory + alert; stop old watermark/backup/transcript timers; then enable exactly one owner with --apply-ack, or delete the cron/units | deploy/disk-retention.py:1, deploy/disk-retention-policy.json:1, deploy/cron/bridge-disk-retention.cron:1, deploy/systemd/bridge-disk-retention.service:1, deploy/disk-retention-cron/install.sh:1 | summary.mode=dry-run and alert_written; install.sh --check |

## Temporary workarounds / bypasses (review 2026-12-28)

| Name | Type | Owner | Status | Found | Expires | Exit / cleanup path | Evidence | Touch / invocation signal |
|---|---|---|---|---|---|---|---|---|
| mcp-relay-lane-notify-override-bind | workaround | relay | one read-only file bind over the aggregator | 2026-12-16 | 2026-12-28 | bake the override into the image/upstream aggregator, then remove the bind | deploy/docker/compose.control.yml:282-285, deploy/check_mcp_relay_override.py:27-37 | `python3 deploy/check_mcp_relay_override.py --live` |
| collect-dash-per-minute-cron | workaround | dash | hand-installed per-minute cron drives collection | 2026-12-18 | 2026-12-28 | move into a dash/DB owner loop or systemd timer, uninstall cron | deploy/cron/bridge-collect-dash.cron:35, deploy/collect-dash-cron/install.sh:1 | collect-dash.cron.log and cron install status |
| control-plane-tmp-deploy-scripts | workaround | deploy | deploy scripts live under /tmp on the control plane, not in repo | 2026-12-21 | 2026-12-28 | bring the real scripts into the repo or declare unsupported | 任务书 (control plane /tmp, not visible in repo) | UNKNOWN: manual control-plane execution |
| manual-insteadof-rewrite | workaround | git-cred | manual git config repair when the rewrite is missing | 2026-12-14 | 2026-12-28 | rely on idempotent InstallBrokerRemoteRewrite; delete manual step | docs/executor-guides/live-shape-gate-template.md:58-60, docs/cred-broker-internal-20261214.md:426 | `git config --get-regexp 'url\..*\.insteadof'` |
| acp-remote-cache-manual-sync | workaround | deploy | hand-sync image acp-remote into codeg cache | 2026-12-19 | 2026-12-28 | make codeg cache follow the image or pin the artifact | deploy/sync-acp-remote-from-image.py:1-20, deploy/pi-acp-dist-sync.json:1 | sync manifest old/new sha256 |
| exec-path-mirror-keepalive | workaround | serve | per-minute nsenter bind of /work to /home/collin | 2026-12-16 | 2026-12-28 | remove once serve creates the mount itself | deploy/exec-path-mirror.sh:1-15, deploy/offload-keepalive.sh:1 | keepalive log and namespace inode equality |
| pi-acp-dist-manual-pin-sync | workaround | artifacts | hand-sync patched dist to bundle and consumer pins | 2026-12-18 | 2026-12-28 | automate publish/verify, then delete the manual step | deploy/pi-acp-dist-sync.json:1, deploy/sync_pi_acp_dist.py:1 | sha256 mismatch |
| windows-unicom-load-manual-tuning | workaround | serve | Windows concurrency tuned by hand with unicom-load.ps1 | 2026-12-16 | 2026-12-28 | drive from measured RSS/CPU instead of manual values | deploy/windows/unicom-load.ps1:119, docs/windows-serve.md:141-157 | LOAD-RECOMMEND output |

## Caps / limits / hardcoded numbers

| Name | Type | Owner | Status | Found | Expires | Exit / cleanup path | Evidence | Touch / invocation signal |
|---|---|---|---|---|---|---|---|---|
| lanequeue-slot-policy-13-18-8 | cap | lanequeue | active hard frame; 7454 in flight, register only | 2026-12-16 | 2027-01-04 | remove the 18 cap to 0/adaptive plus breaker after 7454; re-check target/min | internal/lanequeue/control.go:16-18, internal/lanequeue/control.go:56-83, internal/lanequeue/store.go:460 source=estimate | slot_policy_changed event, 429 queue full |
| lanequeue-refill-rate-30s | cap | lanequeue | active coalescing | 2026-12-16 | 2027-01-04 | measure-driven; 0 if no evidence | internal/lanequeue/control.go:21, internal/lanequeue/control.go:279 source=estimate | refill_deferred event |
| lanequeue-ticket-ttl-45m | cap | lanequeue | active ticket TTL | 2026-12-16 | 2027-01-04 | task-measured or explicit config | internal/lanequeue/store.go:53, internal/lanequeue/store.go:152-153 source=estimate | expired tickets |
| lanequeue-depth-hard-512-backtest-64 | cap | lanequeue | structural hard max | 2026-12-16 | 2027-01-04 | keep only as explicit contract; confirm external need | internal/lanequeue/store.go:48, internal/lanequeue/store.go:52, internal/lanequeue/store.go:142-143, internal/lanequeue/store.go:279-284 source=external | 429 queue full depth |
| dynconc-frame-8-18-baseline-13 | cap | dynconc | active user frame | 2026-12-21 | 2027-01-04 | only a user order may change it; re-check after 7454 | internal/dynconc/policy.go:76, internal/dynconc/policy.go:181-184 source=user | decision.clamped vs desired |
| dynconc-backtest-2-canary-1 | cap | dynconc | active shares/reserve | 2026-12-21 | 2027-01-04 | measure and remove if unneeded | internal/dynconc/policy.go:84 source=estimate | decision backtest_slots/canary_reserved |
| dynconc-memory-load-estimates-768-100-1.0 | cap | dynconc | estimate-driven | 2026-12-21 | 2027-01-04 | replace with measured RSS/load or 0 | internal/dynconc/policy.go:79 source=estimate | tick input_summary memory/load |
| dynconc-staleness-45s-600s | cap | dynconc | estimate-driven freshness | 2026-12-21 | 2027-01-04 | measure source lag and adjust or remove | internal/dynconc/policy.go:80 source=estimate | tick reason codes stale/queue |
| sched-leased-breaker-2-300s | cap | sched | active failure breaker | 2026-12-16 | 2027-01-04 | measured failure data or 0 | internal/sched/policy.go:471-472, internal/sched/policy.go:771-775 source=estimate | failure cooldown state |
| sched-leased-lease-windows-600-900-3600 | cap | sched | active drain/min-remaining/rotation | 2026-12-16 | 2027-01-04 | lease data driven or explicit operator value | internal/sched/policy.go:466-467, internal/sched/policy.go:757-760, internal/sched/policy.go:777-778 source=estimate | lease remaining/drain logs |
| sched-reaper-windows | cap | sched | active reap ages/grace/timeout | 2026-12-16 | 2027-01-04 | measured zombie/probe data or keep explicit safety | internal/sched/policy.go:429-440, internal/sched/policy.go:649-687 source=estimate | reaper log decisions |
| sched-remote-queue-wait-30s | cap | sched | active queue wait | 2026-12-16 | 2027-01-04 | measure dispatch latency or 0 | internal/sched/policy.go:416 source=estimate | queued wait reason |
| serve-max-jobs-sessions-legacy-2-4 | cap | serve | legacy values; code default now 0, production may still 2/4 | 2026-11-22 | 2027-01-04 | confirm production is 0/dynamic and delete old values | cmd/bridge/serve.go:46-47, 任务书 source=none | /v1/health max_jobs/max_sessions |
| serve-session-ceiling-legacy-256 | cap | serve | legacy ceiling; code default now 0, production may still 256 | 2026-11-22 | 2027-01-04 | confirm production env and remove 256 | cmd/bridge/serve.go:58, docs/audit-2026-11-22.md:70, docs/audit-2026-11-22.md:209 source=none | /v1/health max_sessions_ceiling |
| serve-mem-reserve-safety-legacy-512-1.3 | cap | serve | legacy reserve/safety; code defaults now 0/1.0 | 2026-11-22 | 2027-01-04 | confirm production env and remove old values | internal/config/config.go:87-88, reports/no-self-imposed-limits-20261219.md:16 source=estimate | /v1/health session_mem_reserve_mb and capacity reason |
| onboard-max-concurrent-legacy-2 | cap | executor | legacy onboard value; code clamps negative to 0 | 2026-12-06 | 2027-01-04 | confirm enrol/onboard uses 0 or measured capacity | internal/executor/onboard.go:155-157, internal/executor/onboard.go:299, cmd/bridge/executor_onboard.go:144 source=none | enrol code max_concurrent and health |
| acp-coldstart-budgets-20s-45s | cap | acp-remote | active cold-start budgets | 2026-12-20 | 2027-01-04 | measure handshake latency; keep only as real deadline | cmd/acp-remote/coldstart.go:51-52, cmd/acp-remote/coldstart.go:91-92 source=estimate | DISPATCH-COLDSTART-ARM/ON logs |
| acp-45s-push-snapshot-family | cap | acp-remote | active 45s family | 2026-12-20 | 2027-01-04 | measure real IO latency; share one deadline source | cmd/acp-remote/session_load.go:74, cmd/acp-remote/session_git_snapshot.go:58 source=estimate | push/snapshot timeout logs |
| acp-spawn-step-timeouts-30s-12s-15s | cap | acp-remote | active step timeouts | 2026-12-20 | 2027-01-04 | measure each step; remove unused steps | cmd/acp-remote/main.go:3167-3169 source=estimate | spawn step timeout decisions |
| acp-deferred-and-cred-probe-bounds | cap | acp-remote | active 60s load and 10s/3m probe | 2026-12-16 | 2027-01-04 | measured latency or explicit operator value | cmd/acp-remote/deferred.go:56, cmd/acp-remote/cred_repo_probe.go:39, cmd/acp-remote/cred_repo_probe.go:62 source=estimate | deferred/probe retry logs |
| acp-no-alt-suspend-ttl-2h | cap | acp-remote | active suspend TTL: default 2h, 0=unlimited, legacy MIGRATE_BUDGET/DISPATCH_WAIT no longer mapped; short positive TTL adds after attempt budget | 2026-12-16 | 2027-01-04 | lease data driven; keep 0=unlimited contract; explicit disable stays on kill switch | cmd/acp-remote/noalt_suspend.go:29, cmd/acp-remote/noalt_suspend.go:57, cmd/acp-remote/migrate.go:190 source=estimate | MIGRATE-EXHAUSTED-SUSPEND / suspend heartbeat logs |
| colab-pool-recent-pick-300s-0.9 | cap | sched | active recent-pick rotation penalty window/score | 2026-12-21 | 2027-01-04 | measure pick distribution; remove penalty if hash spread already suffices | internal/sched/colab_pool.go:200-213, internal/sched/colab_pool.go:759-802 source=estimate | pool pick distribution and `last_selected` timestamps |
| acp-dispatch-wait-10m | cap | acp-remote | active queue wait default | 2026-12-16 | 2027-01-04 | measure dispatch latency or 0 (unlimited) | cmd/acp-remote/main.go:1890-1904 source=estimate | queue start budget log |
| acp-migration-bounds-5m-512 | cap | acp-remote | active isolation grace and untracked file max | 2026-12-18 | 2027-01-04 | measure migration size; externalize to config | cmd/acp-remote/migrate_preserve_source.go:67, cmd/acp-remote/migrate_preserve.go:45 source=estimate | migration preserve logs |
| serve-session-idle-45m | cap | serve | active idle recycle | 2026-11-22 | 2027-01-04 | measure or explicit operator value | cmd/bridge/executor_enroll.go:321, deploy/windows/install-bridge.ps1:394 source=estimate | session idle destroy logs |
| serve-detach-grace-90s-suspend-2h | cap | serve | active detach/suspend windows | 2026-11-22 | 2027-01-04 | measured or explicit operator value | deploy/apply-runner.sh:69-70, internal/server/server.go:63-66 source=estimate | health session_grace_s/session_suspend_ttl_s |
| relay-pids-limit-256 | cap | relay | explicit relay spec value | 2026-12-11 | 2027-01-04 | confirm host contract; keep only if external | deploy/relay-spec-guard.py:130, deploy/watchdog/canonical/relay-rebuild-spec.json:22 source=estimate | relay spec guard check |
| relay-max-conn-hard-cap-1024 | cap | relay | structural relay hard cap | 2026-12-16 | 2027-01-04 | keep only if real socket contract; else raise/remove | deploy/codeg-mcp-relay.py:49, deploy/codeg-mcp-relay.py:62 source=estimate | relay connection count / 429 |
| retention-transcript-7d-30d | cap | retention | active retention | 2026-12-19 | 2027-01-04 | operator policy or measured need | deploy/transcript-retention.py:88-89 source=estimate | retention cron summary |
| retention-provider-status-14d | cap | retention | active retention | 2026-12-18 | 2027-01-04 | operator policy or measured need | deploy/provider-status-retention.py:22 source=estimate | retention cron summary |
| retention-session-archive-14d | cap | retention | active archive age | 2026-12-18 | 2027-01-04 | operator policy or measured need | deploy/session-archive-retention.py:43 source=estimate | archive retention summary |
| retention-session-backups-6-24h-1gib | cap | retention | active count/age/bytes | 2026-12-18 | 2027-01-04 | operator policy or measured need | deploy/session-backups-retention.py:60-62 source=estimate | backups retention summary |
| retention-image-keep-2-rollbacks | cap | retention | active rollback keep count | 2026-12-18 | 2027-01-04 | operator policy or measured need | deploy/image-retention.py:41 source=estimate | image retention summary |
| retention-tmp-artifacts-keep-2-24h | cap | retention | active tmp artifact keep | 2026-12-18 | 2027-01-04 | operator policy or measured need | deploy/tmp-build-artifact-retention.py:30-31 source=estimate | tmp retention summary |
| disk-watermark-9.5-8.5gib | cap | retention | active disk watermark | 2026-12-18 | 2027-01-04 | host-capacity driven, not a fixed guess | deploy/disk-watermark-governor.py:38-39 source=estimate | governor run/alert log |
| disk-retention-round-cap-2gib | cap | retention | active per-round reclaim cap | 2026-12-21 | 2027-01-04 | measured reclaim rate or policy change | deploy/disk-retention-policy.json:1 source=estimate | summary.limit_hits.round_cap |
| disk-alert-cooldown-3600s | cap | retention | active watermark alert cooldown | 2026-12-21 | 2027-01-04 | measured alert frequency | deploy/disk-retention-policy.json:1 source=estimate | summary.alert_skipped=cooldown |
| disk-mem-critical-256-warn-512 | cap | retention | active memory audit thresholds | 2026-12-18 | 2027-01-04 | measured OOM data or host contract | deploy/disk-memory-governance.py:6, deploy/disk_memory_audit.py:43 source=estimate | disk-memory audit output |
| db-prune-events-30-90d-1m-rows | cap | db | active prune defaults | 2026-12-16 | 2027-01-04 | measured table growth or operator policy | cmd/bridge/db.go:59-61, cmd/bridge/db.go:244-245 source=estimate | prune-events dry-run counts |
| db-prune-cred-events-90d-1m-rows | cap | db | active prune defaults | 2026-12-16 | 2027-01-04 | measured table growth or operator policy | cmd/bridge/db.go:59-61, cmd/bridge/db.go:172-173 source=estimate | prune-cred-events dry-run counts |
| dash-cred-query-limit-200-clamp-2000 | cap | dash | active query limit | 2026-12-16 | 2027-01-04 | pagination instead of clamp | cmd/bridge/db.go:58 source=estimate | cred-events truncated/limit log |

## Dual-write / dual source of truth

| Name | Type | Owner | Status | Found | Expires | Exit / cleanup path | Evidence | Touch / invocation signal |
|---|---|---|---|---|---|---|---|---|
| unified-db-dual-write | dual-write | db | phase 1 opt-in, legacy stays authoritative | 2026-12-16 | 2027-01-04 | cut read side per domain, then retire legacy switches | internal/bridgedb/config.go:5, internal/bridgedb/config.go:20-37, cmd/bridge/db.go:252-253, docs/bridge-unified-db-design.md:102-122 | BRIDGE_DB_WRITE/READ role and db health |
| lane-queue-legacy-vs-unified | dual-write | lanequeue | legacy SQLite authoritative | 2026-12-16 | 2027-01-04 | import, verify, then flip read side or drop unified copy | cmd/bridge/laneq.go:69, internal/lanequeue/unified_test.go:17, internal/lanequeue/unified_test.go:239 | import-laneq counts and unified rows |
| lane-queue-db-empty-deprecated | dual-write | lanequeue | empty library DB; deprecated by decision | 2026-12-21 | 2027-01-04 | stop reading empty file, delete after consumers move | 任务书, internal/lanequeue/store.go:124-135 | stat size 0 and no_data read side |
| colab-pool-expires-v1-v2 | dual-write | sched | active compatibility dual write | 2026-12-16 | 2027-01-04 | remove Expires after all old binaries gone | internal/sched/colab_pool.go:59-64, internal/sched/colab_pool.go:253, internal/sched/colab_pool.go:578 | reservations count vs expires count |
| cred-keystore-keysjson-db | dual-write | cred-broker | transition mirror | 2026-12-16 | 2027-01-04 | flip dash read side, then stop keys.json mirror | cmd/cred-broker/main.go:34, cmd/cred-broker/main.go:84, cmd/cred-broker/main.go:145 | keystore dualwrite setting and row counts |
| cred-audit-jsonl-db | dual-write | cred-broker | transition audit mirror | 2026-12-16 | 2027-01-04 | set BRIDGE_CRED_AUDIT_JSONL=off after DB read side | internal/credbroker/audit.go:110, internal/dash/dash.go:475 | audit.jsonl rows vs cred_events |
| executor-onboard-metadata-dualwrite | dual-write | executor | compatibility field mirror | 2026-12-06 | 2027-01-04 | keep one representation after old policies gone | internal/executor/policy.go:552 | policy hash unchanged |
| lane-notify-inbox-vs-mailbox-events | dual-write | keeper | migration-period dual write allowed | 2026-12-16 | 2027-01-04 | keeper reads one authority after mailbox cutover | docs/cross-executor-interaction.md:334, docs/cross-executor-interaction.md:565 | lane inbox file and bridge.events row |
| runtime-policy-derived-json-vs-db | dual-write | executor | policy file authoritative, JSON derived | 2026-12-14 | 2027-01-04 | keep one authority; drift check only | docs/runtime-policy.md:55, internal/dash/server_identity.go:15 | `bridge executor check` drift |
| provider-status-json-vs-db | dual-write | dash | JSON/JSONL plus unified DB import | 2026-12-16 | 2027-01-04 | single DB read source after import verified | internal/providerstatus/providerstatus.go:701, cmd/bridge/db_dash_import.go:79-90 | import-dash counts and watermarks |

## Dead-code candidates (do not delete here)

| Name | Type | Owner | Status | Found | Expires | Exit / cleanup path | Evidence | Touch / invocation signal |
|---|---|---|---|---|---|---|---|---|
| legacy-exec-session-path | dead-code | serve | candidate: legacy non-resumable clients | 2026-12-21 | 2027-01-04 | confirm no legacy clients, then delete serveLegacy | internal/server/session.go:1005, internal/server/session.go:1018 | rg serveLegacy = 2 refs (definition + call) |
| db-legacy-switches-enable-dual-write-read | dead-code | db | candidate after unified cutover | 2026-12-16 | 2027-01-04 | remove BRIDGE_DB_ENABLE/DUAL_WRITE/READ after all domains read DB | internal/bridgedb/config.go:20-37, cmd/bridge/db.go:252-253 | rg BRIDGE_DB_ENABLE = 5 refs in 3 files |
| colab-pool-v1-expires-field | dead-code | sched | candidate after old binaries are gone | 2026-12-16 | 2027-01-04 | delete Expires and expiresOf once v2 only | internal/sched/colab_pool.go:64, internal/sched/colab_pool.go:253 | v1 expires array length |
| cred-audit-jsonl-legacy | dead-code | cred-broker | candidate after BRIDGE_CRED_AUDIT_JSONL=off | 2026-12-16 | 2027-01-04 | delete file writer after DB read side | internal/credbroker/audit.go:110, internal/dash/dash.go:475 | SetFileEnabled refs = 7 |
| legacy-lanequeue-sqlite | dead-code | lanequeue | deprecated; still read by dash/import | 2026-12-21 | 2027-01-04 | delete after unified DB read side and empty-library DB retirement | internal/lanequeue/store.go:124-135, 任务书 | lane-queue.db file stat |
| dash-legacy-jsonl-import | dead-code | dash | candidate after import is proven complete | 2026-12-16 | 2027-01-04 | remove import-dash legacy readers | cmd/bridge/db_dash_import.go:79-90, cmd/bridge/db.go:42 | import-dash skipped/imported counts |
| events-table-unreferenced-kinds | dead-code | db | UNKNOWN: no per-kind reader census yet | 2026-12-21 | 2027-01-04 | count readers per kind with rg, delete kinds with zero readers | cmd/bridge/db.go:167-173, cmd/bridge/db.go:244-245 | rg of event kind writers vs readers |

## Kill switches / escape hatches (permanent, monthly drill)

| Name | Type | Owner | Status | Found | Expires | Exit / cleanup path | Evidence | Touch / invocation signal |
|---|---|---|---|---|---|---|---|---|
| image-retention-disabled | kill-switch | retention | active escape; drill UNKNOWN | 2026-12-18 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly zero-action drill | deploy/image-retention.py:24, deploy/systemd/bridge-image-retention.service:16 | BRIDGE_IMAGE_RETENTION_DISABLED=1 zero actions |
| disk-governor-disabled | kill-switch | retention | active escape; drill UNKNOWN | 2026-12-18 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly zero-write drill | deploy/disk-watermark-governor.py:17, deploy/systemd/bridge-disk-watermark-governor.service:13 | BRIDGE_DISK_GOVERNOR_DISABLED=1 zero writes |
| disk-retention-disabled | kill-switch | retention | active escape; drill UNKNOWN | 2026-12-21 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly zero-write drill | deploy/disk-retention.py:1, deploy/cron/bridge-disk-retention.cron:1 | BRIDGE_DISK_RETENTION_DISABLED=1 zero writes |
| session-archive-disabled | kill-switch | retention | active escape; drill UNKNOWN | 2026-12-18 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | deploy/session-archive-retention.py:25, deploy/systemd/bridge-session-archive-retention.service:11 | BRIDGE_SESSION_ARCHIVE_DISABLED=1 zero actions |
| dynconc-escape-13 | kill-switch | dynconc | active escape; drill UNKNOWN | 2026-12-21 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | internal/dynconc/policy.go:212, docs/dynconc-shadow-20261221.md:16 | policy escape=true and reason escape_switch |
| deploy-order-escape-hatch | kill-switch | deploy | active audited bypass; drill UNKNOWN | 2026-12-18 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; require reason and monthly drill | cmd/deploy-order/main.go:37-38 | --escape-hatch with --escape-reason |
| deploy-canary-gate-off | kill-switch | deploy | wrapper escape outside repo; drill UNKNOWN | 2026-12-17 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | docs/integrate-canary-gate-20261217.md:107-128 | DEPLOY_CANARY_GATE=off |
| routing-dynamic-zero | kill-switch | router | active escape to old order; drill UNKNOWN | 2026-12-21 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | docs/routing-settings.md:164 | BRIDGE_ROUTING_DYNAMIC=0 |
| coldstart-off | kill-switch | acp-remote | active escape; drill UNKNOWN | 2026-12-20 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | cmd/acp-remote/coldstart.go:32 | BRIDGE_COLDSTART=0/off or budget 0 |
| mcp-tunnel-off | kill-switch | acp-remote | active escape; drill UNKNOWN | 2026-12-16 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | docs/mcp-tunnel.md:135, cmd/acp-remote/mcp_ready.go:35 | MCP tunnel off/0/false/disable |
| relay-spec-manual-bypass | kill-switch | relay | active audited bypass; drill UNKNOWN | 2026-12-11 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; reason required and monthly drill | deploy/relay-spec-guard.py:520 | --manual-bypass reason |
| laneq-sink-paused | kill-switch | lanequeue | active 429 pause; drill UNKNOWN | 2026-12-19 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | cmd/bridge/laneq.go:123 | -sink-paused or BRIDGE_LANE_SINK_PAUSED |
| noalt-suspend-off | kill-switch | acp-remote | active escape; disables suspend and restores terminal exhaustion; drill UNKNOWN | 2026-12-21 | 2026-12-28（每月演练；下次 2027-01-21） | keep permanently; monthly drill | cmd/acp-remote/noalt_suspend.go:44, cmd/acp-remote/noalt_suspend.go:57, cmd/acp-remote/migrate.go:1027 | BRIDGE_SESSION_NOALT_SUSPEND=0/off yields MIGRATE-EXHAUSTED without MIGRATE-EXHAUSTED-SUSPEND |
