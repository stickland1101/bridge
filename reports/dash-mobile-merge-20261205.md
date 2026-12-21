# Dash mobile merge report 20261205

- Status: DONE — rebased union landed on main; bilateral green; Actions success (below).
- Remote (explicit): https://github.com/stickland1101/bridge.git
- Base main: d57484f33434244461c4f96ff7173c4659b62698 (list-ux landed)
- Incoming: feat/dash-mobile-20261205 @ cc15f5707c76437f6c5ff29fd8f9fff85533f7b8
- Independent verify: verify/dash-mobile-20261205-r2 @ f7d0faffb1010997ce07ff603c776ff7b10f6a23 (PASS, see reports/dash-mobile-verify-r2-20261205.md)
- Deprecated prep branch merge/dash-mobile-mergeprep-20261205: not used.
- Clone: first attempt `git clone --filter=tree:0`; skeleton checkpoint pushed first:
  merge/dash-mobile-20261205 @ 7bf0bbb (report skeleton), within minutes of Gate0.
- Gate0 credential: PASS. `mkdir -p ~/.config/git; cp /work/credstage/.git-credentials
  ~/.config/git/credentials; chmod 600 ~/.config/git/credentials;
  git config --global credential.helper store;
  git ls-remote https://github.com/stickland1101/bridge.git HEAD` -> rc=0,
  HEAD=d57484f33434244461c4f96ff7173c4659b62698.
- Session migration note: the first attempt's local clone was lost with its
  container mid-test (gateway/session migration). Remote state was intact
  (skeleton 7bf0bbb pushed, main unchanged); work resumed from disk/remote
  state, re-cloned, and the rebase reproduced the identical 20-file diffstat.
- Rebase topology: feat rebased `--onto origin/main` from merge-base
  4da252d37d6d231b983ad59d9df3c27e75c91d3c -> rebase-dash-mobile @
  533777e0b4684eabc5a4ea1efd6aeef1853a9a18 (2 docs commits remain on main),
  merged --no-ff into merge/dash-mobile-20261205 @ c60fac98a6c78df50ffb0c34fc567e7336b2cd3f.
- Key finding: feat's code commits are already in main in superset form.
  Main commit d18049c restored feat 4371cca's mobile CSS (identical blocks)
  and c3ea322/6e41580 (list-ux) added data-label/tbl-stack + 44px list
  controls. Rebasing therefore yields ZERO code diff vs main (verified:
  `git diff --stat origin/main..HEAD -- '*.go'` empty; all 20 changed files
  are under reports/). The merge lands feat's reports/evidence and records
  this reconciliation; no list-ux or mobile semantics are dropped.

## Conflict disposition (union; no side's semantics dropped)

Rebase replayed 8 feat commits onto d57484f. Stops and resolutions:

1. `reports/dash-mobile-20261205.md` add/add at e7751f4, then content
   conflicts at 63e0882 / 3db8de3 / 4f583a9: main already carries the feat
   report's final form (landed via d18049c) while feat commits are earlier
   intermediate drafts. Union = keep main final text, keep feat-unique
   lines (the 63e0882 resume record). Intermediate commits became empty
   and were dropped by git automatically.
2. `internal/dash/page.go` at 4371cca, hunk 1: feat context re-adds
   `:root[data-device=mobile] .kill{width:36px;height:36px}`, which main
   deliberately deleted (44px rule in the <=640px block replaces it).
   Kept main: the 36px override is NOT resurrected.
3. `internal/dash/page.go` at 4371cca, hunk 2 (trailing <=640px block):
   feat subset vs main superset — main adds `label:has(> input[type=radio])`,
   `.kill{44px}`, `.menu button{44px}`, list-ux controls
   (`.card-toggle`, `.grid-more`, `.pager-btns .btn`) and the following
   `@media (max-width:760px)` tbl-stack/data-label block. Kept main
   superset verbatim; every feat rule already exists inside it.
4. Shared <=640px block + trailing admin-override block auto-merged:
   byte-identical between feat@4371cca and main@d18049c (evidence PNG/JSON
   files also byte-identical; verified by per-file blob comparison).
5. 9983e22 (remove kill-36/menu-40 mobile overrides; add radio-label,
   kill/menu 44px) and 5e0ca4b: git dropped both as "patch contents already
   upstream" — d18049c contains the same removals/additions.
6. cc15f57 report conflict: union = feat final appendix (V5/V6 correction,
   root-cause note, `-fixed` evidence) appended after main text, plus the
   rebase resume record. `reports/dash-mobile-fix-20261205.md`: main's
   skeleton superseded by feat final sections 1-7 (same 30-target data,
   expanded); its section-6 "main did not touch internal/dash" claim is
   historical (pre-list-ux) and is superseded by this report.
7. Preserved-semantics spot checks on merged tree (page.go): tbl-stack x18,
   data-label x20, `.btn/.filter-chip/.input/.kill/.menu button` 44px rules,
   `.tbl-wrap{overflow-x:auto}`, radio-label rule present; kill-36 and
   menu-40 mobile overrides absent. List-ux pagination/on-demand rendering,
   three-pool gate/sentinel/floor code: untouched (zero code diff).

## Bilateral go test reconciliation (both sides, detached + polled)

- Toolchain: Go 1.27.1 linux/amd64 at /work/go/bin/go (preinstalled 1.27.x
  on this lease; `GOTOOLCHAIN=local`). No local packaging/build artifacts.
- Method: separate detached worktrees (/tmp/wt-main @ d57484f,
  /tmp/wt-merge @ 533777e; full checkouts incl. deploy/ — avoiding the
  sparse-tree artifact documented in dash-mobile-fix-20261205.md sec.5),
  separate GOCACHE/GOPATH per side, `go test ./... -count=1`, run detached
  with nohup/setsid and polled by log/rc files (no foreground long runs).
- Cache note: under heavy host load the merge side's cold compile was
  seeded by copying the completed main-side GOCACHE (content-addressed;
  `-count=1` still executes every test). Discarded initial merge attempt
  rc=143 (killed by operator for reseeding) is not counted as a result.
- Original counts (parsed from full logs; FAIL lines incl. setup failures):
  - main side @ d57484f: rc=0, ok=47, FAIL=0, setup-failed=0, [no test files]=4
  - merge side @ 533777e: rc=0, ok=47, FAIL=0, setup-failed=0, [no test files]=4
  - normalized failure-set symmetric difference: 0 (empty == empty)
  - ok-set / notest-set symmetric difference: 0 (identical package sets)
  - Baseline required by task (47 ok / 0 FAIL): matched exactly on both sides.
- Code-tree identity: `diff -rq wt-main/internal wt-merge/internal` empty and
  `git diff origin/main..533777e` touches only reports/ — the two test runs
  differ only in tree provenance, which is exactly the reconciliation asked.
- Sample tail (merge side): `ok github.com/stickland1101/bridge/test/a2a 39.066s`;
  main side: `ok .../test/a2a 36.798s`; no `^FAIL` lines in either log.

## GitHub Actions + landing

- Merged `merge/dash-mobile-20261205` into main with `--no-ff` and pushed:
  main d57484f..fe0935a2962a93736d7fe211df2602426c92451c ("merge(dash-mobile):
  land dash mobile adaptation (rebased, union) 20261205").
- Actions (queried via api.github.com with the credential-store token;
  token value not recorded here): workflow "Docker images", run
  47537855480, head_branch=main, head_sha=fe0935a2962a93736d7fe211df2602426c92451c,
  status=completed, conclusion=success.
  https://github.com/stickland1101/bridge/actions/runs/47537855480
- No local packaging and no control-plane build were used to produce the
  landing; the image build is GitHub Actions'. This knife does not deploy
  (deployment belongs to the harvest round).
- This report-final chunk is committed directly on main after the Actions
  conclusion above; its own push triggers a follow-up Actions run on the
  docs-only commit, whose conclusion is reported in the closing marker.
- Marker: DASH-MOBILE-MERGE-DONE
