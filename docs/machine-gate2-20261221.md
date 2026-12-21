# Settlement machine gate 2 (2026-12-21)

This document defines the executable counterpart of five settlement criteria
that were previously prose-only. The single source of truth for rule IDs and
implementations is `scripts/settlement-gate.py` (`RULES`). Registration
metadata (mode/owner/review date/evidence/signal) lives only in
`docs/machine-gate-registry.md`; the gate's `single-source-lint` rule fails if
the registry invents, omits, or duplicates a rule ID.

## Five rules

| Rule | What it proves | Red condition |
|---|---|---|
| `enqueue-head` | the candidate head is not the baseline and carries its own commits | `head == base` or `rev-list --count base..head == 0` |
| `smoke-section` | the settlement report contains a smoke section with module, exact command, and raw rc; a pure-report/documentation lane must say so explicitly inside that section | no changed `reports/*.md`, no smoke heading, or no command+raw-rc evidence |
| `shadow-registration` | every rule has a complete row in `docs/machine-gate-registry.md` with valid `Found`/`Expires` dates and a mode | missing/invalid row, expired registration, or unknown mode |
| `single-source-lint` | rule IDs come from one catalog; no parallel `*gate*registry*.md` fork in `docs/` | duplicate/unknown/missing registry row or parallel registry file |
| `empty-settlement-lt100` | a report/docs-only branch is a real settlement, not a stub | no payload files and fewer than 100 changed lines (or zero changed lines) |

`enqueue-head` does not replace the existing merge-source precheck in
`internal/branchcleanup/precheck.go` / `cmd/bridge/laneq.go`; it is the explicit
head/baseline guard for callers that dispatch a ticket. `smoke-section` accepts
a smoke section that points to an earlier raw-rc table in the same report (the
section itself must still name the tested module or pure-report boundary).

## Shadow mode and review

All five rules are registered `shadow` in `docs/machine-gate-registry.md` with
`Found=2026-12-21`, `Expires=2026-12-28`. In shadow mode red results are printed
and summarized as `SETTLEMENT_GATE=SHADOW`, exit 0, and do not block dispatch or
merge. `--strict` (or a future registry row promoted to `strict`) turns a red
rule into `SETTLEMENT_GATE=RED`, exit 1. An environment/git failure is always
`SETTLEMENT_GATE=UNKNOWN`, exit 2 — never PASS. Usage/config errors exit 3.
Extending a registration requires new evidence and a new exact review date, in
line with `docs/lifecycle-registry.md`.

## Usage

```sh
# Shadow evaluation of a candidate branch against main (default)
python3 scripts/settlement-gate.py --repo . --base origin/main --head HEAD

# Blocking check (strict) with JSON report
python3 scripts/settlement-gate.py --repo . --base origin/main --head HEAD --strict --json

# Built-in fixture matrix (all rules, shadow vs strict CLI exit behavior)
make test-settlement-gate
make settlement-gate BASE=origin/main HEAD=HEAD STRICT=1
```

The gate is read-only: it uses `git rev-parse`, `git merge-base`,
`git rev-list --count`, `git diff --numstat`, and reads only changed report
files/registry. It never fetches, pushes, checks out, rewrites history, or uses
forbidden git flags.

## Relation to existing single sources

- `scripts/merge-gate.sh` remains the whole-tree `go build ./...` + `go vet ./...`
  gate. This script does not duplicate build/vet; a branch can pass this
  settlement gate and still be red in `merge-gate.sh`.
- `scripts/check.sh` (on `fix/check-sh-entry-20261221`) remains the lint/check
  profile entry point and incremental ratchet. This gate does not redefine its
  baseline.
- `docs/lifecycle-registry.md` remains the lifecycle amnesty registry; this
  gate has its own narrow shadow registry for five settlement rules only.

## Known boundary / wiring debt

The script is callable by dispatcher/CI now, and `Makefile` exposes targets for
local/CI use, but enqueue/CNB server-side enforcement is not changed in this
branch. PLAN debt: after the shadow review date, wire `enqueue-head` into the
dispatcher enqueue call and the remaining rules into the merge-lane/CNB
precheck, then promote rows to `strict` only with a passing baseline.
