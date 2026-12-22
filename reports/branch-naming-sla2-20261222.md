# Branch naming closed set + SLA determination (batch 1C)

- Lane / branch: `fix/branch-naming-sla2-20261222`
- Marker: `BRANCH-SLA2-DONE`
- Repo: `bridge`
- Continuation: 7858 `branch-naming-sla` (cancelled repetition, 3.15 MB, no
  settlement). This lane is the small-checkpoint split, not a replay.

## Gate0 (positive checks)

| Check | Evidence |
|---|---|
| hostname is not the control plane | `1312d8818b3c` (this turn; `16cd0cfef580` at CKPT1) != `hcss-ecs-47d5`. A 12-hex hostname alone is not taken as sandbox proof. |
| /work exists and target is a git repo | `/work` present; `git -C /work/bridge rev-parse --show-toplevel` = `/work/bridge` |
| remote goes through the broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `url.*.insteadOf` rewrites `https://github.com/` and `git@github.com:` to the same broker prefix; credential helper is the capability helper (no credential value read or recorded) |
| disk | overlay 108G, 106G available |

## 7858 continuation check

- `git ls-remote origin 'refs/heads/fix/branch-naming-sla*'` -> rc=0, empty.
- No local `*branch-naming*` branch existed.
- Conclusion: the 7858 checkpoint branch does not exist, so there is nothing to
  resume. Batch 1C started fresh from `main@7b63ea2` in small checkpoints.
  Nothing from the 3.15 MB repetition was replayed wholesale.

## Changes (final branch)

| File | Kind |
|---|---|
| `internal/branchcleanup/naming.go` | new: naming closed set, total classifier, remote-head parser |
| `internal/branchcleanup/sla.go` | new: per-class SLA policy, determination, summary |
| `internal/branchcleanup/naming_test.go` | new: closed-set pin, table, totality, keep-pattern agreement |
| `internal/branchcleanup/sla_test.go` | new: policy coverage, boundaries, exempt, unknown-never-pass |
| `cmd/bridge/branch_policy.go` | new: `bridge branch policy` CLI |
| `cmd/bridge/branch_policy_test.go` | new: CLI inventory/git/JSON/exit tests |
| `cmd/bridge/branch.go` | modified: `policy` case and usage text (additive) |
| `docs/branch-naming-sla.md` | new: contract, states, registration checklist |
| `docs/lifecycle-registry.md` | modified: one cap row `branch-naming-sla-windows` |
| `reports/branch-naming-sla2-20261222.md` | this report |

Reuse (no copy-paste): `normalizeSourceBranch`, `protectedBranch` /
`defaultKeepPatterns`, `parseLSRemoteTip`, `GitRunner`, `ExitBlocked`,
`writeJSON`, `csvFlag`.

## Acceptance (fixtures first, then green)

Red first (recorded before implementation):

- `go test ./internal/branchcleanup -count=1` -> rc=1, build failed,
  `undefined: NameClass`, `undefined: NameClasses`, ...
- `go test ./cmd/bridge -run 'TestBranchPolicy' -count=1` -> rc=1, build
  failed, `undefined: branchcleanup.NameClass`, ...

Green (on the lane commits):

- `go test ./internal/branchcleanup -count=1` -> rc=0 (`ok ... 7.5s`)
- `go test ./cmd/bridge -run 'TestBranchPolicy' -count=1` -> rc=0
- `go test ./internal/branchcleanup ./cmd/bridge -count=1` -> rc=0
  (`cmd/bridge` full suite `259.3s`)

Whole-tree gate, run on the exact commit `8eb40ef3` exported with
`git archive` to an isolated directory (the shared checkout was concurrently
modified by another lane, see New problems):

- `go build ./...` -> rc=0
- `go vet ./...` -> rc=0
- `go build -o /tmp/bridge-smoke ./cmd/bridge` -> rc=0

## Smoke (real binary, exact commands and rc)

Binary built from the exact commit; `-dir` points at the real checkout for the
read-only remote case.

```
$ go build -o /tmp/bridge-smoke ./cmd/bridge
rc=0
$ /tmp/bridge-smoke branch
用法: bridge branch <cleanup|precheck|policy> [flags]
$ /tmp/bridge-smoke branch policy -inventory /tmp/sla-inv.tsv \
    -branch fix/fresh,fix/warn,fix/breach,beta,wip/ckpt,release/x,fix/no-time \
    -now 1800000000 -json
rc=3
summary {'total': 7, 'exempt': 1, 'ok': 1, 'warn': 3, 'breach': 1, 'unknown': 1, 'naming_violations': 1}
statuses [('fix/fresh','ok',True), ('fix/warn','warn',True), ('fix/breach','breach',True),
          ('beta','exempt',True), ('wip/ckpt','warn',True), ('release/x','warn',False),
          ('fix/no-time','unknown',True)]
$ /tmp/bridge-smoke branch policy -inventory /tmp/sla-inv.tsv -branch fix/fresh,beta -now 1800000000
rc=0
summary: total=2 exempt=1 ok=1 warn=0 breach=0 unknown=0 naming_violations=0
$ /tmp/bridge-smoke branch policy -dir /work/bridge -remote origin \
    -branch main,beta,fix/branch-naming-sla2-20261222 -now 2026-12-22T09:00:00Z -json
rc=0
summary {'total': 3, 'exempt': 2, 'ok': 1, 'warn': 0, 'breach': 0, 'unknown': 0, 'naming_violations': 0}
$ /tmp/bridge-smoke branch policy -dir /work/bridge -remote origin \
    -branch fix/does-not-exist-sla2 -now 2026-12-22T09:00:00Z -json
rc=3
missing ['fix/does-not-exist-sla2']
branch [('fix/does-not-exist-sla2','unknown','branch not advertised by remote')]
```

The CLI is the interface for this feature; there is no dash HTTP endpoint
change, so the dash interface is not involved. Unit/build alone is not claimed
as acceptance: the four real-binary invocations above cover the key paths
(deterministic inventory, real `ls-remote` + `git show`, missing branch, exit
contract).

## Registration surfaces (item by item)

| Surface | Touched? | Detail |
|---|---|---|
| registry | yes, one row | `docs/lifecycle-registry.md` caps table: `branch-naming-sla-windows`, owner `branchcleanup`, `source=estimate`, expire `2027-01-04`, exit path "measure branch lifetimes for 14 days; adjust or remove". |
| env | no | No environment variable is read or added. No env-registry entry. |
| schema | no | No DB table/column/migration. No schema-version bump. |
| dual write | none | The CLI reads `naming.go` and `sla.go`; it writes no second copy of classes or windows. The registry row is documentation, not runtime data. |
| shadow | none | There is no shadow implementation and no cutover: the previous state was no classification command at all. |
| external scripts | none | Everything is inside `bridge` (library + CLI). No external script implements the feature. |

## Conflict surface with in-flight lanes

Surveyed at CKPT1 by fetching the related branches:

- `fix/merge-lane-delete-branch-20261222` @ `0f8efa0`: edits
  `cmd/bridge/branch.go` (+198), `internal/branchcleanup/branchcleanup.go`
  (+46), adds `cleanup_record.go`, edits `internal/credbroker/capability.go`
  and docs. Overlap: `cmd/bridge/branch.go` only (my `policy` case is additive).
  I did not modify `branchcleanup.go` or `capability.go`, so those do not
  collide. Rebase is a small textual conflict in `branch.go`.
- `fix/merge-delete-branch-checkpoint-20261222` @ `20085f2`: adds a credbroker
  test and a report. No overlap.
- `fix/trunk-flag-registry-20261222`, `fix/trunk-docs-channel-20261222`:
  docs/registry seeds. `docs/lifecycle-registry.md` may conflict textually;
  my row is appended at the end of the caps table, so the rebase is local.
- Branch tips move; re-check before merge. `main`/`beta` are not modified by
  this lane.

## New problems

1. **7858 checkpoint branch absent.** The taskbook assumed the 7858 branch had
   a pushed checkpoint; `ls-remote` shows none. Treated as "nothing to resume",
   started batch 1C fresh in small checkpoints. Do not re-dispatch 7858 as-is.
2. **Shared checkout was re-cloned and then concurrently modified.** At
   `2026-12-22T08:15Z` the `/work/bridge` checkout had been re-cloned (reflog
   `clone ...`), so the local lane branch and all unpushed CKPT2 work were
   gone. Recovery: CKPT1 from `origin`, the test files from `.bridge-preserve`,
   the implementation rewritten from the session record. At `08:47Z` the same
   checkout showed another lane's uncommitted edits (`reconciler_owner.go`,
   `internal/bridgedb/*`, `internal/lanelledger/*`, `internal/laneqsink/*`,
   `cmd/bridge/branch.go` -15 lines). I did not stash, reset, commit or
   overwrite any of them; I verified my exact commit in an isolated
   `git archive`/worktree instead. `go build ./cmd/bridge` currently fails in
   the shared tree on the other lane's half-written `reconciler_owner.go`
   (`undefined: res`), not on this lane's files.
3. **Environment resets between turns.** `/work` returns to a snapshot at turn
   boundaries (the isolated worktree from the previous turn disappeared), so
   only pushed checkpoints are durable. This lane therefore pushes a
   checkpoint immediately after each green chunk.

## Full process

Resources touched, and what happens if one is absent:

- `/work/bridge` shared checkout: used read/write until the concurrent lane
  appeared; then abandoned for writes. If absent: clone via the broker URL
  (`insteadOf` verified) into `/work`; if the broker is unreachable, report
  BLOCKED with zero writes.
- `origin` branch `fix/branch-naming-sla2-20261222`: the only durable output.
  If absent: create from `main` (this is what happened for 7858).
- `/tmp` archive/worktree and `/tmp/bridge-smoke`: ephemeral; if absent,
  re-export with `git archive <commit>`.
- `docs/lifecycle-registry.md`: one row. If absent: record the cap in
  `docs/branch-naming-sla.md` and report the missing registry.
- lane inbox via `lane_notify`: if unavailable, the final message carries
  branch/commit/marker.
- Inventory TSV / git objects: if absent, the CLI reports `unknown` (exit 3)
  and never guesses an age.
- `git` binary: if absent, the CLI exits 1 on the git path; unit fixtures skip
  only where documented.

Debts recorded for PLAN:

- SLA windows are estimates. Exit path is registered (`2027-01-04`): measure
  branch lifetimes, then adjust or remove.
- No per-repo/class policy configuration yet.
- `crawl/full-*` is classified as the `crawl` namespace, not `integration`;
  revisit if crawl integration refs should be exempt.
- The policy is not yet wired into dash/maintenance sweeps; wire after the
  windows have measured data.
- Without an inventory, the CLI runs one `git show` per branch; batch it with
  `for-each-ref` or generate an inventory if the 250+ branch set is swept often.

## Settlement

- Module: `internal/branchcleanup` (naming closed set + SLA) and
  `cmd/bridge` (`bridge branch policy`).
- Commands + rc: see Acceptance and Smoke above; every claimed path has a raw
  rc. Whole-tree `go build ./...` rc=0, `go vet ./...` rc=0 on the exact commit.
- Done condition: branch pushed and marker present. `ls-remote` self-check is
  run after the settlement push: head != baseline `7b63ea2`, and
  `git rev-list --count 7b63ea2..<head>` > 0 (the branch already had 3 unique
  commits at `8eb40ef3`; the settlement commit adds one more). The final head
  value is carried in the lane done event.
- `BRANCH-SLA2-DONE`
