# BRANCH-CLEANUP-INVENTORY-20261223 (checkpoint 1)

- Lane: `fix/branch-cleanup-inventory-20261223`
- Repo: `bridge`
- Branch: `fix/branch-cleanup-inventory-20261223`
- Base: `main` @ `493e724629e2f02c3265e2dbcece36e639317e60`
- Snapshot: `2026-12-22T21:24:10Z` (live `git ls-remote --heads origin`)
- State: CHECKPOINT (final marker only after the pushed head self-check)

## Gate0

- Lease host present; 12-hex hostname is not treated as proof by itself.
- `/work/bridge` is a git checkout; `origin` is the broker URL under `code.stickland.top`.
- `git config --get-regexp insteadOf` rewrites GitHub HTTPS/SSH to the broker; no anonymous github.com access.
- `df -h /work`: 108G total, 106G available (>= 20G).
- Isolated checkout: `/work/bridge-branchinv` (unique suffix), session scratch: `/tmp/branchinv-20261223-a067bc0`.

## Method

- Full remote head scan with `git ls-remote --heads origin` -> 356 heads.
- Isolated clone with `--filter=blob:none --no-checkout` (never `--no-filter`, `--unshallow` or `--find-object`).
- Ancestry/containment only from the local commit graph plus the ls-remote snapshot; no lazy fetch for comparison.
- Content-level merge conflicts need blobs, so they are UNKNOWN rather than guessed.

## Preliminary counts

| Class | Count |
|---|---|
| total remote heads | 356 |
| protected (main, beta) | 2 |
| merged-not-deleted (ancestor of main; none beta-only) | 48 |
| superseded (tip contained in another non-protected branch) | 24 |
| in-flight (unmerged unique, tip date >= 2026-12-21) | 161 |
| unmerged valuable (unmerged unique, older) | 121 |
| UNKNOWN ancestry (live tip not local) | 0 |

Content conflict for the unmerged set is UNKNOWN (blobless clone, no lazy fetch).
File-overlap conflict risk against main is reported in the final inventory.

## Safety

- No branch deleted; no merge into `beta`; only this fix branch is pushed.
- Broker delete-shadow first batch will be listed in the final settlement (propose-only, nothing executed).
