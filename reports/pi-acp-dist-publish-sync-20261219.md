# PI-ACP dist publish+sync verifiability (2026-12-19)

- Branch: `fix/pi-acp-dist-publish-sync-20261219`
- Worktree: `/tmp/lane-pi-acp-dist-publish-sync-20261219/bridge` (isolated worktree)
- Merge target: `beta` (`a63ef3c` at merge-before; branch contains it)
- Code head at verification: `15b50e8` (report commit follows)
- Marker: `PI-ACP-DIST-PUBLISH-SYNC-DONE` for the code part; the actual publish step is **blocked** (see New Problems).

## Gate0

- `hostname` = `8694f5a398ed` (12-hex, not the named `hcss-ecs-47d5`; hostname alone is not sandbox proof).
- Positive checks: `/work/bridge` is a git checkout; `url.*.insteadOf` rewrites `https://github.com/` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`; `credential.helper = !cred-git-helper`; `/work` and `/tmp` have 106G free.
- `remote.origin.fetch` only tracks `main`; `beta` was fetched explicitly into `refs/remotes/origin/beta`.
- No anonymous clone of the private repo; existing checkout remote + broker rewrite used.

## Root cause / evidence

`beta`'s manifest already pins the new source and bundle:

- `dist.sha256 = 63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06`
- `bundle.sha256 = 58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153`
- five consumer pins are present in `deploy/pi-acp-dist-sync.json`.

But the online package and all five pins are still the old package:

- online `pi-acp-pkg.cjs` + `.sha256` = `1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549`
- bridge `internal/artifact/agents.json`, colab artifacts/executor/modelscope, and the artifacts sidecar are also `1477fc...`
- old `1477fc` bundle has no `turnLength`, so the `stopReason=length` -> `max_tokens` mapping degrades to `end_turn`.
- The old dist-sync branch `6c18f47` was **not** re-merged: it is not a beta ancestor, but its patch-id is identical to beta's `a3e8596`.

## Changes

- `deploy/pi-acp-dist-sync.json`: added the publish target (`git_remote` = bridge-artifacts, `branch` = main). The expected published hash remains the single `bundle.sha256` pin.
- `scripts/sync_pi_acp_dist.py`:
  - `check-published`: reads the published bundle+sidecar from an http(s)/file URL or a local artifacts root and fails with `FAIL published ... stale` when either does not equal the manifest pin (also checks dist markers).
  - `publish`: builds/verifies the manifest bundle, atomically stages `pi-acp-pkg.cjs` + `.sha256`, optionally commits only those paths, pushes, then fetches the remote branch back and verifies the blob sha. Re-running is idempotent (`changed=0`, no new commit).
  - `sync --require-published` (or `--published-root/--published-url`): verifies the published package before changing any consumer pin. A stale online bundle can no longer silently receive new pins.
- `scripts/test_pi_acp_dist_sync.py`: 10 scenarios, including stale published detection, fresh pass, refusal to move pins while stale, and a real push to a local bare remote.
- `internal/artifact/pi_acp_dist_sync_test.go`: guards the publish target in the manifest.

## FAIL_TO_PASS

Check: `python3 scripts/test_pi_acp_dist_sync.py` scenario 9
(`sync --require-published` refuses to move pins while the published bundle is stale).

- Before this change (beta `a63ef3c`): `--require-published`/`check-published` do not exist; `sync` exits via argparse (rc=2) without a stale diagnosis, so the scenario's `"bundle stale"` assertion fails. A stale online bundle is undetected.
- After this change: stale run exits rc=1 with `FAIL published bundle stale...` and the pin is unchanged; fresh run exits rc=0 and updates the pin.

```text
PASS test_pi_acp_dist_sync (10 scenarios)
rc=0
```

## Smoke

All commands were really run in this lane; the bundle was really built from the canonical dist.

| Module | Exact command | Result (verbatim, trimmed) |
|---|---|---|
| real online package | `python3 scripts/sync_pi_acp_dist.py check-published` | `FAIL published bundle stale: expected=58ab67b0... actual=1477fc85...`; `FAIL published sidecar stale: ...`; `FAIL published bundle missing markers ['turnLength']`; `rc=1` |
| fresh bundle build | `bash scripts/build-pi-acp-pkg.sh /tmp/lane-piacp-dist-publish-sync-20261219/bundle` | `patched dist sha256: 63afc889...fc1a06`; `bundle sha256: 58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153`; `rc=0` |
| stale publish proof refuses pin sync | `python3 scripts/sync_pi_acp_dist.py sync --bundle <built> --bridge-root $SM/bridge --colab-root $SM/colab --artifacts-root $SM/artifacts --require-published --published-root $SM/published` | `FAIL published bundle stale: expected=58ab67b0... actual=1477fc85...`; `FAIL published sidecar stale: ...`; `rc=1`; bridge pin stayed `1477fc...` |
| fresh published root | `python3 scripts/sync_pi_acp_dist.py check-published --published-root $SM/published` | `PASS published: sha256=58ab67b0... sidecar=58ab67b0...`; `rc=0` |
| fresh sync (five pins) | same `sync ... --require-published --published-root $SM/published` after publishing the fresh bytes | `PASS source: ... five_pins=5`; `PASS published: sha256=58ab67b0...`; `PASS consumers: five_pins=5 bundle_sha256=58ab67b0...`; `rc=0` |
| publish + push round | `python3 scripts/sync_pi_acp_dist.py publish --artifacts-root $SM2/work --bundle <built> --push --remote origin --branch main` (local bare remote) | `PUBLISH-STAGE ... changed=2`; `PASS remote published: branch=main sha256=58ab67b0...`; `rc=0`; remote blob sha256 = `58ab67b0...`; repeat run `changed=0`, `Everything up-to-date`, still `PASS remote published` |
| Go manifest gate | `go test ./internal/artifact/...` | `ok  github.com/stickland1101/bridge/internal/artifact 0.439s` |

`$SM` = `/tmp/lane-piacp-dist-publish-sync-20261219/smoke`; `$SM2` = `/tmp/lane-piacp-dist-publish-sync-20261219/publish-smoke`. No production artifacts or pins were written by this lane.

## Merge-before / post-merge

- `git merge-base --is-ancestor origin/beta HEAD` -> rc=0 (beta `a63ef3c` is contained in branch head `15b50e8`).
- This lane pushes only its branch; it did not merge to `beta` or push `main`.
- Post-merge smoke verdict: **UNKNOWN** (not merged in this lane; the runtime publish step is still blocked).
- Source-branch delete: not applicable (no merge performed by this lane).

## New Problems

- **Publish blocked (403) for bridge-artifacts.** `git clone https://github.com/stickland1101/bridge-artifacts.git` through the broker returns
  `fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge-artifacts.git/': The requested URL returned error: 403` (rc=128).
  The online bundle therefore remains `1477fc...`; this lane did not fake a publish or move the five pins away from the bytes the URL actually serves.
- Main-session commands (run with publish credentials, from a checkout containing this branch):

```bash
# 1) get a writable bridge-artifacts checkout
git clone https://github.com/stickland1101/bridge-artifacts.git /tmp/bridge-artifacts-publish

# 2) publish the manifest bundle (rebuilds and verifies 58ab67b...), push main, verify remote bytes
cd <bridge-checkout-with-this-branch>
python3 scripts/sync_pi_acp_dist.py publish \
  --artifacts-root /tmp/bridge-artifacts-publish \
  --push --remote origin --branch main

# 3) verify the actual online URL is no longer stale
python3 scripts/sync_pi_acp_dist.py check-published

# 4) update the five pins only after step 3 passes
python3 scripts/sync_pi_acp_dist.py sync \
  --bridge-root <bridge-checkout> \
  --colab-root <colab-lab-checkout> \
  --artifacts-root /tmp/bridge-artifacts-publish \
  --require-published

# 5) runtime/executor rollout (outside this repo publish):
#    update /work/pi-acp-pkg.cjs to 58ab67b..., rebuild/deploy the executor image,
#    then re-run check-consumers and sha256sum /work/pi-acp-pkg.cjs.
```

## Self-check

Code head pushed: `15b50e8bebcde00b45e5092004dc78e643ca5d97`.
Remote at verification: `git ls-remote origin refs/heads/fix/pi-acp-dist-publish-sync-20261219` ->
`15b50e8bebcde00b45e5092004dc78e643ca5d97 refs/heads/fix/pi-acp-dist-publish-sync-20261219`.
