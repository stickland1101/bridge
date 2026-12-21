# Deploy canary gate A

2026-12-17 · `feat/deploy-canary-gate-20261217` · marker `DEPLOY-CANARY-GATE-DONE`

## Scope

A only: after a control-plane deploy, run four independently judged probes.
Any failure attempts one automatic rollback (control image tag + whole
acp-remote cache binary set) and one alarm, then records the result in the
unified DB. G (scheduled probe) and C (deployment manifest generator) are not
implemented here; their interfaces are noted below.

This branch has **not** deployed anything or merged to main/beta. A v2 follow-up
(`fix/deploy-canary-gate-v2-20261218`) adds one-shot auto-injection of the broker
`insteadOf` entries when the probe finds them missing/wrong; an already-correct
config is still only read.

## Mechanism (single path)

Entry: [`deploy/deploy_canary_gate.py`](../deploy/deploy_canary_gate.py)

1. `spawn`: run an external spawn command (`--spawn-cmd` /
   `DEPLOY_CANARY_SPAWN_CMD`) with a hard timeout. Success requires exit 0 and
   real growth of a `$HOME/.local/share/codeg/acp-transcripts/**/*.jsonl` file
   containing semantic session/turn records. A placeholder-only, non-JSON, or
   missing-transcript spawn fails.
2. `capability_exact_repo`: run the exact-repo capability command (default:
   `cred-git-helper` against the broker URL for
   `stickland1101/bridge.git`), require a ref hash, then run the same
   capability against another repo (`stickland1101/colab-lab.git`) and require
   a denial class (e.g. 403/forbidden/not allowed). Exit 0 on the other repo is
   a scope violation; a timeout/unclassified failure is **not** treated as 403.
3. `four_repo_read`: four explicit per-repo/per-folder commands (`--repo-cmd
   NAME=CMD` or `DEPLOY_CANARY_FOUR_REPO_CMD_*`) for `bridge`, `colab-lab`,
   `one-agent`, `newapi`. Each must exit 0 and return a ref/commit hash. Do not
   reuse a bridge-wide capability for other repos: that produces a legitimate
   403 and would misjudge the check.
4. `insteadof`: read real git config
   (`git config --show-origin --get-regexp '^url\..*\.insteadof$'`) and verify
   the effective rewrite (`git ls-remote --get-url
   https://github.com/stickland1101/bridge.git`) equals the broker rewrite. If
   missing or wrong it auto-injects the broker `insteadOf` entries once
   (`git config --global --add` for `https://github.com/` and
   `git@github.com:`, or `--insteadof-inject-cmd`), then re-reads and re-verifies
   fail-closed. An already-correct config is read-only; `--no-insteadof-auto-inject`
   disables injection for read-only audits.

Every subprocess/network operation has an explicit timeout, kills its process
group on timeout, and is attempted once. Failures are never retried to mask a
verdict. Output is redacted (known token patterns + token env values) and
truncated before recording; transcript content is not stored.

On failure, the gate writes `rollback-request.json`, invokes the rollback once
(default: `deploy/sync-acp-remote-from-image.py --rollback <manifest>`, or a
caller-provided `--rollback-cmd`), sends one alarm (`--alarm-cmd`,
`WEBHOOK_URL`, or local alarm file fallback), and writes the verdict.

Output contract (stored in `deploy_canary_results`, schema v5):
run id, observed time, tag, sha256, image before/after, exactly four checks
(`spawn`, `capability_exact_repo`, `four_repo_read`, `insteadof`), overall
`pass|fail`, rollback attempt/result, alarm delivery. The store rejects a pass
with a failed check, a fail without an attempted rollback, missing checks, or
malformed sha256. `run_id` is idempotent; differing content is a conflict.

Unified DB path: `bridge db deploy-canary-record -socket PATH -file JSON`
(single-writer owner route `POST /v1/deploy-canary`, `GET /v1/deploy-canary?limit=N`;
read via `bridge db deploy-canary-list`). Direct fallback uses the fslock writer
and is refused while the owner is active.

## Deploy-chain entry steps

1. Deploy the new bridge binary and migrate the unified DB (schema v5) with an
   explicit `bridge db migrate -db PATH` after backup; do not run migrations
   from an older binary.
2. Ensure the single writer is running (`bridge db serve -db PATH -socket ...`)
   and export `BRIDGE_DB_SOCKET` for the gate (otherwise the gate falls back to
   the fenced direct writer).
3. Make `deploy/sync-acp-remote-from-image.py` available on the control plane
   (merge `origin/fix/deploy-acpbin-sync-20261217@2547eb6`) and pass its
   pre-deploy manifest via `--rollback-manifest`; that manifest must cover the
   old/new image ID and the complete acp-remote binary cache target set.
   Until merged, supply an equivalent `--rollback-cmd` or the gate records a
   truthful rollback failure (dependency missing).
4. Configure `DEPLOY_CANARY_SPAWN_CMD`, per-repo read commands, rollback
   manifest, and an alarm channel (`DEPLOY_CANARY_ALARM_CMD` or `WEBHOOK_URL`).
   The default capability commands use `cred-git-helper` and the broker URL.
5. After the image/acp-remote switch, run `deploy/deploy_canary_gate.py --tag
   ... --sha256 ... --image-before ... --image-after ...` and check exit 0;
   verify the row with `bridge db deploy-canary-list -json`.
6. The existing manual control-plane script `deploy-bridge-with-acpbin` is not
   in this repo; keep it as the operator wrapper around steps 1-5 until an
   in-repo entry replaces it. The unmerged `deploy/deploy_chain/` branch
   (`origin/feat/deploy-chain-gpt62sol-20261216@1858e23`) provides switch
   orchestration and can invoke this gate after promote/switch, using the same
   image+sync manifest for rollback.

## G/C interface notes (design only, not implemented)

- **G scheduled probe**: periodic scheduler should invoke the same four probe
  functions (importable or via CLI) with a fresh `run_id`, tag/sha256 and
  artifact dir, and write through the same state-owner route. It still needs a
  cadence/cooldown policy and must not repeatedly auto-rollback on every tick;
  that policy and a scheduler unit belong to G, not this branch.
- **C manifest**: manifest generator should emit the sync manifest schema
  consumed by `sync-acp-remote-from-image.py` and this gate's rollback:
  previous/new image IDs plus the complete acp-remote binary target list with
  sha256 and backup paths. C should be the single producer of that manifest;
  this branch only consumes it.

## New issues / follow-ups

1. `deploy/sync-acp-remote-from-image.py` and its tests are absent on main
   (only `fix/deploy-acpbin-sync-20261217@2547eb6`); default automatic rollback
   cannot restore the image+binary whole set until that branch merges or an
   equivalent `--rollback-cmd` is configured.
2. `deploy-bridge-with-acpbin` lives only on the control plane; repo lacks an
   equivalent deployment/rollback wrapper.
3. `deploy/deploy_chain/` orchestration is unmerged; wiring the gate as the
   post-switch acceptance step and rollback source is follow-up.
4. Real external spawn and exact-repo/four-repo commands depend on production
   credentials/helpers; this branch verifies them with hermetic fakes and a
   real local gitconfig check, not by deploying or reading tokens.
5. G (scheduled probe/cooldown) and C (manifest generator) remain design-only.

## Deploy-sync checklist

- [ ] Control-plane bridge binary includes schema v5 + canary DB routes.
- [ ] Backup DB, run `bridge db migrate`, start single writer.
- [ ] Merge/availability of sync manifest rollback script (`2547eb6`) confirmed.
- [ ] `DEPLOY_CANARY_ROLLBACK_MANIFEST` points to a pre-deploy manifest with
      old/new image ID and full acp-remote binary set sha256/backups.
- [ ] Spawn, capability, four per-repo command envs and alarm channel set.
- [ ] Global `insteadOf` present/correct or auto-injection allowed; probe
      verifies the effective broker rewrite (read-only when already correct).
- [ ] Post-deploy gate exit 0 and row visible in `deploy-canary-list`.
- [ ] Failure drill/alarm path verified in target environment before relying on it.
