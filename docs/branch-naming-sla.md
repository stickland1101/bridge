# Branch naming closed set and SLA determination

`bridge branch policy` (batch 1C) classifies a branch name into a finite,
declared set and determines its age against the class's SLA window. It is
read-only: it never deletes, merges, pushes or changes a ref.

Single sources of truth:

- classes and namespace rules: `internal/branchcleanup/naming.go`
  (`nameClassOrder`, `namePrefixRules`, `integrationNames`)
- age windows: `internal/branchcleanup/sla.go` (`DefaultSLAPolicy`)
- protection reuse: `protectedBranch` / `defaultKeepPatterns` in
  `internal/branchcleanup/branchcleanup.go` (naming does not keep a second
  copy of the keep patterns)

## Closed set

Every valid branch name classifies to exactly one member. Invalid git branch
names are errors; valid names outside the namespaces are `unknown`, which is a
naming violation and never a pass.

| Class | Names | Protected | SLA |
|---|---|---|---|
| `integration` | `main`, `master`, `beta` | yes | exempt |
| `protected` | cleanup keep patterns (`backup*`, `*-backup*`, `live*`, ...) | yes | exempt |
| `checkpoint` | `wip/*` (acp-remote session checkpoints) | no | 24h warn / 72h max |
| `fix` | `fix/*` (ordinary lane scope) | no | 7d / 14d |
| `feat` | `feat/*` (ordinary lane scope) | no | 7d / 14d |
| `investigate` | `investigate/*` (audits) | no | 72h / 7d |
| `crawl` | `crawl/*` (scoped crawl namespace) | no | 7d / 14d |
| `unknown` | any other valid name (naming violation) | no | 7d / 14d |

Matching priority is: integration exact name, cleanup keep patterns, then the
namespace prefixes in `namePrefixRules` order (`wip/`, `fix/`, `feat/`,
`investigate/`, `crawl/`). `integration` is checked first because the keep
patterns also match `main`/`master`/`beta`.

## SLA states and boundaries

| State | Meaning | CLI exit |
|---|---|---|
| `exempt` | class has no age SLA | 0 |
| `ok` | age < warn | 0 |
| `warn` | warn <= age < max | 0 |
| `breach` | age >= max | 3 |
| `unknown` | no trustworthy last-commit evidence, or clock skew (future commit) | 3 |

Boundaries are inclusive on the lower edge: exactly `warn` is `warn`, exactly
`max` is `breach`. `unknown` is not a pass and is not folded into `ok`. A
naming violation (`unknown` class) is reported independently of the SLA state
and also exits 3.

The windows are policy estimates, not measurements; they are registered in
`docs/lifecycle-registry.md` under `branch-naming-sla-windows` with an exit
path to replace them with measured branch lifetimes.

## CLI

```
bridge branch policy [-dir DIR] [-remote origin] [-branch B[,B...]]
                     [-inventory TSV] [-now UNIX|RFC3339] [-json]
```

- Without `-branch`, all `ls-remote --heads` branches of the remote are
  determined, sorted by name.
- With `-branch`, only those branches are determined (repeatable,
  comma-separated; `refs/heads/...` is accepted).
- `-inventory` is a TSV: `NAME<TAB>LAST_COMMIT_UNIX`, `#` comments and blank
  lines allowed, or a bare `NAME` for "known branch, timestamp unknown".
  Duplicate names are an error (no silent double write).
- If every requested branch has inventory evidence, git is not invoked at
  all. Otherwise the tip is read with one `ls-remote --heads`, and the commit
  time with `git show -s --format=%ct <tip>`.
- A requested branch that the remote does not advertise is reported in
  `missing` and stays `unknown` with reason `branch not advertised by remote`.
- `-now` accepts unix seconds or RFC3339 and makes runs reproducible. The
  default is the real clock.
- `-json` prints one stable object: `now`, `remote`, `inventory`, `classes`,
  `policy`, `summary`, `branches`, `missing`. Human output prints the same
  determination one line per branch.

Exit codes: `0` no breach, unknown or naming violation; `3` at least one of
those (needs handling); `1` bad flag/input, unreadable inventory, invalid
branch name or git failure. `warn` alone exits 0.

## Registration checklist

- registry: cap row `branch-naming-sla-windows` in
  `docs/lifecycle-registry.md` (windows are hardcoded estimates).
- env: none. The command reads no environment variable and adds none.
- schema: none. No DB table, column or migration.
- dual write: none. The CLI reads the two in-code registries; it writes no
  second copy of the class list or windows.
- shadow: none. There is no shadow implementation to cut over from; the
  command is the only path and the old state was "no classification at all".
- conflicts: `cmd/bridge/branch.go` is also touched by the in-flight
  merge-lane-delete-branch work; the `policy` case is additive and can be
  rebased. No changes to `internal/branchcleanup/branchcleanup.go` or
  `internal/credbroker/capability.go`, so those in-flight edits do not collide.

## Non-goals

- No automatic deletion based on age. Cleanup still requires merge proof.
- No push or ref update of any kind.
- No per-repo configuration of windows yet (see the registry exit path).
