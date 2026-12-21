# MERGE-BRIDGE-BATCH-BJ-DONE

- lane: `fix/merge-bridge-batch-bj-20261219`
- marker: `MERGE-BRIDGE-BATCH-BJ-DONE`
- repo: `bridge` (`stickland1101/bridge`)
- isolated dir: `/work/bridge-merge-bj1103` (independent partial clone, `--filter=blob:none`, `--single-branch --branch beta`)
- session tmp: `/tmp/lane-merge-bridge-batch-bj-20261219`
- date: 2026-12-19
- nature: merge settled report branches into `beta`; no product code changed (0 Go files).

## Gate0

- bash hostname `60be56a0ce40` (12-hex only recorded; **not** used alone as sandbox proof).
- `/work/bridge` is a git checkout: yes (`git rev-parse --is-inside-work-tree` -> true).
- remote goes through insteadOf to the broker:
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`.
- insteadOf rewrites present: `https://github.com/`, `git@github.com:`, `https://cnb.cool/`, `git@cnb.cool:`.
- `df -h /work`: overlay 108G, available 106G (>= 20G).
- no `/work` missing case; not on control-plane host `hcss-ecs-47d5`.

## Beta head and race

- beta at lane start (previous round): `eada12180309dcffb31ccab2d55549208551a33c`.
- during this lane the BI lane advanced beta to
  `be16c1d2f7cc2d7681a24d00024dac6116f22d2c`
  (`merge(beta): batch BI ...`, merging deploy-manifest-unknown5-resolve, laneq-cutover-unknown-resolve, branch-cleanup-batch2).
- re-fetched beta, based this lane on `be16c1d`; ls-remote rechecked immediately before push.
- before push beta advanced again to `ce6959ad8c9197d0223d270515d69c22ee3a2c44`
  (`merge(beta): batch BK fix/dash-envelope-beta-verify-20261219`); synced by merging the new beta head into the integration branch, then rechecked again.

## Merge set (15 branches)

Each branch was checked with `git ls-remote --heads origin` (live tip == local tip), then
`git merge-base origin/beta <tip>` (all merge-bases are in beta history) and
`git rev-list --count origin/beta..<tip>` (1–2 unique commits).

| # | branch | tip | method |
|---:|---|---|---|
| 1 | `fix/branch-cleanup-batch1-20261219` | `6092325` | guarded report import |
| 2 | `fix/branch-cleanup-batch3-20261219` | `e898c98` | guarded report import |
| 3 | `fix/branch-audit-bridge-20261219` | `7f277b9` | merge |
| 4 | `fix/broker-ancestry-unknown-audit-20261219` | `b2505b2` | merge |
| 5 | `fix/lane-queue-verify-20261219` | `d314e62` | merge |
| 6 | `fix/p0-integrate-quarantine-refresh-20261219` | `4e5356c` | merge |
| 7 | `fix/retention-delete-to-main-20261219-rebased` | `0f8371e` | merge |
| 8 | `fix/merge-bridge-batch-am-20261219` | `e291b3b` | merge |
| 9 | `fix/merge-bridge-batch-an-20261219` | `063f5b7` | merge |
| 10 | `fix/merge-bridge-batch-ao-20261219` | `0ae2dec` | merge |
| 11 | `fix/merge-bridge-batch-aq-20261219` | `4b757eb` | merge |
| 12 | `fix/merge-bridge-batch-ax-20261219` | `a07f9d8` | merge |
| 13 | `fix/merge-bridge-batch-bc-20261219` | `9ea13d3` | merge |
| 14 | `fix/merge-bridge-batch-bd-20261219` | `6b385fc` | merge |
| 15 | `fix/merge-bridge-batch-bh-20261219` | `f5f94a1` | merge |

- conflicts skipped: none (all merges clean).
- delta vs `be16c1d`: 15 files changed, 2856 insertions(+), 0 deletions.

### Tree-incomplete guard (batch1 / batch3)

Both report tips have a tree containing **only** the report file (`git ls-tree -r --name-only` = 1).
A raw merge would have deleted 1844 (batch1) / 1855 (batch3) unchanged files. They were therefore
merged with `git merge --no-commit -s ours <branch>`, then the report file was imported with
`git checkout <branch> -- reports/<report>.md` and committed. Ancestry is still recorded (second
parent), and no content was lost. Reports:
`reports/branch-cleanup-batch1-20261219.md`, `reports/branch-cleanup-batch3-20261219.md`.

## Build

- exact command: `make build`
  (`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=1.0.0" -o bridge ./cmd/bridge`)
- result: rc=0, 2m23s, binary `bridge` 19,722,400 bytes, `bridge 1.0.0`.

## Dash real-startup smoke

- module: `cmd/bridge dash` (real process + HTTP).
- exact command:
  `HOME=/tmp/lane-merge-bridge-batch-bj-20261219/home ./bridge dash -listen 127.0.0.1:18765 -state '' -config /tmp/lane-merge-bridge-batch-bj-20261219/backends.json`
  with `backends.json` = `{"backends":[]}`.
- raw result:
  - stdout: `bridge dash 已启动: http://127.0.0.1:18765/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）`
  - `curl -sS http://127.0.0.1:18765/healthz` -> HTTP 200, body `{"ok":true}`
  - `curl -sS http://127.0.0.1:18765/` -> HTTP 200, 247445 bytes
  - process alive until SIGTERM; rc=0.
- first attempt without `-config` exited on missing `backends.json`; rerun with the minimal config above.

## Source branch deletion

- attempted with `git push origin --delete <branch>` before the beta push:
  **15/15 HTTP 403** (`error: RPC failed; HTTP 403 ... Everything up-to-date`).
  The broker gates deletion on the branch being merged in the remote beta, which is not updated yet.
- retried after the beta push; results are in the `lane_notify` done event (403 list repeated if still denied).

## New issues

- Race: BI advanced beta from `eada121` to `be16c1d` while this lane was preparing; rebased the plan on the new head (no merge of stale beta).
- Report branches batch1/batch3 carry single-file trees (sparse/empty-index commit artifact); raw merges were rejected by the guard above.
- Pre-push source deletion is denied 403 by the broker until beta contains the merges; deletion must be retried post-push.
