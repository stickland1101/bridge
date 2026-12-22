# Disk emergency 41G — retention production wiring + low-risk reclaim inventory

- Task: `fix/disk-emergency-41g-20261223`
- Marker: `DISK-EMERGENCY-41G-DONE`
- Baseline: `main@493e724` (isolated clone `/work/bridge-diskemerg`, re-cloned after gateway session migration; shared `/work/bridge` untouched)
- Code + tests commit on branch: `0eaa8d6` (plus this report commit)
- Scope: only production retention wiring gap + low-risk regenerable cleanup inventory + fail-first evidence for merged branches / old images / codeg stale version. No production config changed, no branch/image/DB/log deleted.

## Verdict (explicit)

- **PASS (code, tests, disposable smoke)**: `deploy/deploy-bridge.py` now wires `retention-converge.sh -> disk-retention cron/systemd install -> post-deploy check -> image-retention prune`, with ack precedence matching `run-control-compose.sh`, fail-closed convergence/install/check, and 11 script tests passing. Disposable smoke executed the real converge/installer/check/image-retention CLIs on a temporary state root with injected fake `docker`/`systemctl`/`crontab` (rc=0).
- **FAIL (pre-fix production gap, proven fail-first)**: before this branch, the formal `deploy-bridge.py` plan/execute path had no retention fields and never invoked disk-retention converge/install/check or image-retention (new tests failed pre-change; see below). Fix is **not merged/deployed yet**, so it does not by itself prove production is fixed.
- **UNKNOWN (production control-plane actual state)**: production `df`, `/etc/cron.d`, systemd units, `~/.local/state/bridge/disk-retention-heartbeat.json`, `deploy-agent`, docker image inventory, `control.env`, and `~/.local/share/codeg` are not visible from this lease. MCP probes for `/home/collin/.local/share`, `~/.local/state/bridge/disk-retention-heartbeat.json`, and `~/.local/state/bridge/deploy-agent` all returned `FileNotFoundError`. Therefore production free space, whether retention actually runs, whether its schedule is apply or dry-run, and actual counts/sizes of production cleanup candidates remain **UNKNOWN**. `items=0` from any local/control-plane listing must not be read as zero production candidates.

## Gate0 revalidation after session migration (2026-12-22T23:17Z)

- Executor host `84c27942c464`, cwd `/tmp`; this hex hostname alone was not used as proof. Verified `/work/bridge` exists and is a git repo (`main...origin/main`), `origin` remote points at the `https://code.stickland.top/...` capability broker URL (credential redacted), and `git config --get-regexp insteadOf` contains the `https://github.com/` -> broker rewrite plus credential URL entry.
- `df -h /work /`: 108G total, 2.4G used, 106G avail, 3% on the new executor container; production control-plane disk not observable (UNKNOWN).
- Lease env: `BRIDGE_TASK_ID=BRIDGE_TRACE_ID=BRIDGE_CRED_LANE=e24893dc`, `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`, `BRIDGE_CRED_ID=6e8c50b6db23`, `BRIDGE_CRED_EXPIRES=2026-12-23T00:16:16Z`.
- Clone recipe used only the broker URL (`git -c http.version=HTTP/1.1 clone --depth 1 --branch main ... /work/bridge-diskemerg`), session temp dir `/tmp/diskemerg-e24893dc`; no `--unshallow`/`--no-filter`/`--find-object` full comparison used.

## Change (one slice: production retention wiring)

Files:
- `deploy/deploy-bridge.py`
- `deploy/test_deploy_bridge_script.py`
- this report (`reports/disk-emergency-41g-20261223.md`)

Behavior added to `deploy-bridge.py`:
1. **Plan truth**: plan JSON now has a `retention` object with policy/converge/install/image-retention script paths and presence, `mode` (`apply`/`dry-run`), `ack_source`, `log`, `cron_dir`, `systemd_dir`, `heartbeat`, and image prune mode. Dry-run reports whether the wiring inputs exist; it does not mutate host state.
2. **Ack gate matches run-control**: `BRIDGE_DISK_RETENTION_APPLY_ACK` from shell env wins (explicit empty = dry-run schedule only), else last literal key from `--env-file`, else `policy.apply_gate.ack` (`keeper-reviewed-dryrun`). A non-empty mismatching ack is a precondition failure (rc=2) before any host mutation.
3. **Pre-switch fail-closed**: after writing the rollback point and before docker build/switch, runs `bash <converge>` with `RETENTION_CRON_DIR` mirroring the configured cron target, then `bash <install> --enable [--apply --apply-ack ACK] (--cron-dir DIR | --systemd-dir DIR) --log LOG`. Non-zero rc returns 1 and does not call docker; missing script returns 1.
4. **Post-switch fail-closed check**: after services are started, runs `install --check` with the same mode/ack/target/log (adds `--require-fresh` when the heartbeat file exists). Non-zero rc returns 1 and skips image prune.
5. **Image retention**: invokes real `deploy/image-retention.py --apply` (or `--disabled` when `BRIDGE_IMAGE_RETENTION_DISABLED` is truthy). Failure is logged as a non-fatal WARN so old-image pruning cannot undo an already successful service cutover, matching run-control semantics.
6. New test/override CLI flags: `--retention-log`, `--retention-cron-dir`, `--retention-systemd-dir`, `--retention-policy`, `--retention-converge-script`, `--retention-install-script`, `--image-retention-script`.

No production config was edited; no branch, image, DB, audit log, or cache was deleted.

## Fail-first evidence (pre-change gap proven before implementing)

1. **Deploy-bridge had zero retention wiring.** New tests added first and run against unmodified `deploy-bridge.py` failed:
   - `KeyError: 'retention'` for dry-run plan tests;
   - `unrecognized arguments: --retention-cron-dir ... --retention-log ...` / rc=2 for execute-path tests;
   - no converge/install/check/image hook existed in `execute_deploy` (`deploy-bridge.py` only built/called compose up).
   After implementation, `python3 deploy/test_deploy_bridge_script.py` passes 11/11 (includes fail-closed converge failure, fail-closed post-check failure, explicit empty ack dry-run, env-file ack, default apply mode, order assertions).
2. **Merged-but-undeleted remote branches are not a disk fix.** At 22:40Z snapshot there were 373 remote heads (49 merged into main including main itself => 48 merged-main branches, 10 beta-only merged, 314 unmerged on both, 59 merged into beta); at 23:26Z `git ls-remote --heads origin` already had **381** heads, showing continued branch growth. Merged branch tips are ancestors of `main`, so their commits/objects are still reachable from `main`; deleting refs reclaims only tiny ref metadata (in the earlier full isolated clone `.git` was 23M and `.git/packed-refs` 36,787 bytes). No branch was deleted here (constraint); no 403 was encountered because no delete was attempted. Propose-only metadata hygiene command: `git push origin --delete <merged-branch>` in a merge lane only; if broker returns 403, record branch name/403 in the inventory and stop, do not retry destructively.
3. **Old images.** `deploy/image-retention.py` exists and is wired by `deploy_agent.py` (PASS cleanup) and both run-control scripts, but was not invoked by formal deploy-bridge before this fix. Production docker is not visible => production old-image count/size/reclaim is UNKNOWN. Disposable inventory smoke proves policy behavior: live + newest 2 rollbacks kept, 1 older candidate selected (`rc=0`, dry-run); `--inventory --apply` is intentionally refused `rc=2` (audit-only).
4. **codeg latest/stale version.** Production `~/.local/share` is `FileNotFoundError` via MCP (cannot read `~/.local/share/codeg/acp-binaries`), so whether a stale latest/current version exists and its size is UNKNOWN. `deploy/codeg-acp-binaries-gc.sh` exists (default dry-run, `KEEP=2`, mtime-ordered `<agent>/<version>` directories) but is not scheduled/referenced by deploy/install/cron/systemd paths (only its own script/tests reference it). Synthetic disposable smoke: with versions 1.0/2.0/3.0 mtime-ordered old->new, dry-run `rc=0` printed `would-remove claude/1.0`, apply `rc=0` removed only 1.0 and kept 2.0/3.0. Caveat: selection is by directory mtime, not semantic-version/current `latest` pointer; operators must verify which version is actually current before applying.

## Low-risk regenerable cleanup inventory (propose-only, not executed)

Production filesystem visibility is partial; sizes/counts below are **control-plane observed snapshot at 22:47Z**, not proof of executor disk or post-incident state. No cleanup command was run against production.

| Candidate | Classification | Evidence / command (run dry-run first) | Risk note |
|---|---|---|---|
| codeg old ACP binaries `<agent>/<version>` under `~/.local/share/codeg/acp-binaries` | Low-risk, regenerable by codeg download | `CODEG_ACP_BINARIES=/home/collin/.local/share/codeg/acp-binaries bash deploy/codeg-acp-binaries-gc.sh --keep 2`; after reviewing output, append `--apply` | Production path invisible (UNKNOWN). Keeps newest by mtime, verify current version; never delete active version. |
| Old `bridge-control:*` docker images | Low-risk, rebuildable from repo/source | `python3 deploy/image-retention.py` (dry-run) then `--apply` in live docker mode | Production docker inventory UNKNOWN; policy keeps live/running image + newest 2 rollbacks; skips unmanaged repos. |
| Merged remote branches (`origin/fix/*`, `origin/chore/*`) | Metadata hygiene, **~0 disk reclaim** | Review `git branch -r --merged origin/main`; deletion only via `git push origin --delete <name>` in authorized merge lane | Not a disk fix; no deletion performed. 403 must be recorded. |
| Rotatable history logs (e.g. `turn-retry.log` 10.6MB, `tasks.jsonl.1` 8.4MB, `reaper.log.1` 5.2MB, `mcp-relay.log.1` 5.2MB, `sessions.jsonl` 5.0MB) | Medium-risk, only if log-owner retention policy exists | Inspect open handles/rotation owner before truncating/rotating; no generic delete command proposed | Not automatically regenerable evidence; do not rm blind. Smaller than DB/backup. |
| `bridge.db.bak-pre493e724-20261223` 656,105,472B | **Not low-risk regenerable** (pre-deploy backup snapshot) | Verify current `bridge.db` integrity and keeper sign-off before archiving/removing | Largest observed single file after DB; must not be blind-deleted. |
| `bridge.db` 699,265,024B + `bridge.db-wal` 58,784,192B | Active state; **do not delete** | Use SQLite maintenance/checkpoint only with owner + backup; never unlink WAL/DB | Removing WAL/DB corrupts/loses production state. |
| `cred-broker/audit.jsonl` 229,916,257B | Security audit evidence; **do not rm** | Rotate/archive via cred-broker owner procedure only | Sensitive tamper/audit evidence, not regenerable. |

Conclusion: the true low-risk regenerable levers are old codeg binaries and old docker images; merged branches free negligible bytes. The 656MB DB backup and 230MB audit log are much larger but require owner/integrity decisions, not blind cleanup.

## Registry / env / double-write / conflict / schema section

- **Registry/env**: `deploy/disk-retention-policy.json` schema `bridge-disk-retention-policy/v1`; apply gate `apply_gate.enabled=true`, `ack=keeper-reviewed-dryrun`, env `BRIDGE_DISK_RETENTION_APPLY_ACK`; escape envs `BRIDGE_DISK_RETENTION_DISABLED`, `BRIDGE_IMAGE_RETENTION_DISABLED`; heartbeat schema `bridge-disk-retention-heartbeat/v1`; log default `/home/collin/.local/state/bridge/disk-retention.log`; cron target `/etc/cron.d/bridge-disk-retention` or systemd owner units `bridge-disk-retention.service/.timer`. Production `deploy/docker/control.env` contents are not in repo and not readable from lease => production env value UNKNOWN.
- **Double-write surface**: disk retention is now intended to have a single destructive writer (`deploy/disk-retention.py`) after `deploy/retention-converge.sh` retires legacy archive/backups/watermark/transcript cron/systemd writers. Image retention is separate (`deploy/image-retention.py`) and may be invoked by deploy-bridge, run-control scripts, and deploy_agent PASS cleanup; repeated invocations are idempotent (keep live + rollbacks, re-probe before rm). deploy-bridge does not call `deploy_cleanup.py`/DB snapshot cleanup, so no DB-backup double-write is introduced.
- **Conflict surface**: cron vs systemd ownership is mutually exclusive in installer semantics (deploy-bridge passes `--systemd-dir` when configured, else `--cron-dir`); converge runs first to retire old writers; managed target is atomically overwritten idempotently. Pre-switch failure stops before docker; post-switch check failure returns rc=1 without automatic rollback (rollback point already written). Explicit empty ack runs dry-run schedule only; mismatch ack fails rc=2 with zero host mutation. Production existing legacy schedules/units are not visible => conflict status UNKNOWN.
- **Schema/migrations**: no database migration, no Go schema change, no production config change. Only new plan JSON field `retention` in deploy-bridge dry-run output; policy/heartbeat schemas unchanged.

## Smoke section (disposable, real key path; not only unit/build)

Modified module: `deploy/deploy-bridge.py`.

1) **Deploy-bridge full wired path on temp root** — real `retention-converge.sh`, real `disk-retention-cron/install.sh --enable/--check` (including its real `disk-retention.py` dry-run smoke), real `image-retention.py --apply`; injected disposable fake `docker`/`systemctl`/`crontab` only (no host cron/systemd/docker mutations), temp spec/compose/env/cron/log/rollback.
Exact command (env + args, no credentials):
```
cd /work/bridge-diskemerg
PATH=/tmp/diskemerg-e24893dc/smoke2/bin:$PATH HOME=/tmp/diskemerg-e24893dc/smoke2/home \
TMPDIR=/tmp/diskemerg-e24893dc SUDO= SMOKE_CALLS=/tmp/diskemerg-e24893dc/smoke2/calls.log \
python3 deploy/deploy-bridge.py \
  --target-sha abcdef1234567890abcdef1234567890abcdef12 \
  --repo-root /tmp/diskemerg-e24893dc/smoke2/root \
  --spec /tmp/diskemerg-e24893dc/smoke2/spec.json \
  --compose /tmp/diskemerg-e24893dc/smoke2/compose.yml \
  --env-file /tmp/diskemerg-e24893dc/smoke2/control.env \
  --rollback-point /tmp/diskemerg-e24893dc/smoke2/rollback.json \
  --allowed-spec-counts 1 --existing-containers "" \
  --retention-cron-dir /tmp/diskemerg-e24893dc/smoke2/cron.d \
  --retention-log /tmp/diskemerg-e24893dc/smoke2/state/disk-retention.log
```
Result (rc=0), sanitized original lines:
```
SMOKE_RC=0
+ bash /work/bridge-diskemerg/deploy/retention-converge.sh
+ bash /work/bridge-diskemerg/deploy/disk-retention-cron/install.sh --enable --apply --apply-ack keeper-reviewed-dryrun --cron-dir /tmp/diskemerg-e24893dc/smoke2/cron.d --log /tmp/diskemerg-e24893dc/smoke2/state/disk-retention.log
+ docker compose -f /tmp/diskemerg-e24893dc/smoke2/compose.yml --env-file /tmp/diskemerg-e24893dc/smoke2/control.env up -d --no-deps reconciler-owner
+ bash /work/bridge-diskemerg/deploy/disk-retention-cron/install.sh --check --apply --apply-ack keeper-reviewed-dryrun --cron-dir /tmp/diskemerg-e24893dc/smoke2/cron.d --log /tmp/diskemerg-e24893dc/smoke2/state/disk-retention.log
+ /usr/bin/python3 /work/bridge-diskemerg/deploy/image-retention.py --apply
deploy complete: bridge-control:sha-abcdef1 (1 services)
dry-run smoke: ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)
apply-summary candidates=0 deleted=0 failed=no
summary mode=apply disabled=false managed_groups=0 kept_live=0 kept_rollbacks=0 kept_tied=0 candidates=0 deleted=0 skipped_groups=0 unmanaged=0 keep_rollbacks=2 inventory=docker
```
(Generated cron target contains active `--apply --apply-ack keeper-reviewed-dryrun` line verified in temp cron file; no production file touched.)

2) **Image retention inventory smoke** — disposable JSON, real CLI:
```
cd /work/bridge-diskemerg
python3 deploy/image-retention.py --inventory /tmp/diskemerg-e24893dc/image-smoke/inventory.json   # rc=0
python3 deploy/image-retention.py --inventory /tmp/diskemerg-e24893dc/image-smoke/inventory.json --apply   # rc=2 by design
```
Sanitized result: `keep-live image=sha256:live`, `keep-rollback image=sha256:r1`, `keep-rollback image=sha256:r2`, `would-delete image=sha256:r3`, `summary mode=dry-run ... candidates=1 deleted=0`; apply-with-inventory returned `error: --apply is refused with --inventory; inventory mode is audit-only ...` rc=2.

3) **codeg GC smoke** — disposable synthetic versions under `/tmp/diskemerg-e24893dc/codeg-smoke/acp-binaries`:
```
cd /work/bridge-diskemerg
bash deploy/codeg-acp-binaries-gc.sh --root /tmp/diskemerg-e24893dc/codeg-smoke/acp-binaries --keep 2          # rc=0
bash deploy/codeg-acp-binaries-gc.sh --root /tmp/diskemerg-e24893dc/codeg-smoke/acp-binaries --keep 2 --apply  # rc=0
```
Sanitized result: dry-run `would-remove claude/1.0 (11B)` / `dry-run: would_remove=1 bytes=11 kept=2`; apply `removed claude/1.0 (11B)` / `removed=1 bytes=11 kept=2`, remaining versions `2.0 3.0`.

## Tests run

- `python3 deploy/test_deploy_bridge_script.py` -> `Ran 11 tests`, `OK`
- `python3 deploy/test_disk_retention.py` -> `Ran 19 tests`, `OK`
- `python3 deploy/test_disk_retention_cron_install.py` -> `Ran 12 tests`, `OK`
- `python3 deploy/test_disk_retention_wiring.py` -> `Ran 4 tests`, `OK`
- `python3 deploy/test_disk_retention_apply_gate.py` -> `Ran 5 tests`, `OK`
- `python3 deploy/test_image_retention.py` -> `Ran 5 tests`, `OK`
- `python3 -m unittest deploy.test_deploy_agent.DeploymentCleanupTest` -> `Ran 3 tests`, `OK`

## New issues section

- 新问题：无（除任务已定义的接线缺口与既有生产不可见 UNKNOWN 外，未发现需要额外阻塞结算的新故障；未修改生产配置，未执行删除）。

DISK-EMERGENCY-41G-DONE
