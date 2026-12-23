# S1 shadow-diff acceptance (one slice)

Fail-first acceptance for the S1 shadow-reconciliation slice of task tracking.
It does not re-open the settled schema-shadow contract
(`fix/task-tracking-s1-schema-shadow-20261223@0509916`) or the state-machine
implementation (`feat/task-tracking-state-machine-20261223@f67929a`); it
asserts the one surface those lanes left open: an observation-vs-authority
shadow diff with an explicit exit.

```sh
./run.sh --self-test                     # current shape RED, shadow target GREEN
./run.sh --db /path/to/bridge.db          # real DB, checked on a copy (read-only)
./run.sh --db ... --plan plan.md          # cross-check a real CLI PLAN export
```

`--db` copies the database with the SQLite backup API and never writes the
input. `--plan` parses `bridge tasks plan` / `export-plan` output and requires
every line to map to a real task row with matching `state`/`epoch`; a line for
an unknown task is a failure, not an inferred match. Without `--plan` the check
is reported as `SKIP ... UNKNOWN, not inferred` instead of passing silently.

## Contract asserted

| Check | Criterion |
| --- | --- |
| `s1.shadow.plan_projection` | `task_plan_export` projects every authority row exactly once with `state`/`attempts`/`epoch`; it is the PLAN export source, not a parallel table. |
| `s1.shadow.diff_criteria` | `task_shadow_diff` compares exactly the PLAN lifecycle fields `state`, `attempts`, `epoch`; its authority side reads `task_plan_export` (no recomputation, no narrower subset). |
| `s1.shadow.real_or_unknown` | Every latest observation is either a real `tasks` row or an explicit `UNKNOWN` row with a declared reason (`no_observation`, `orphan_observation`). No inner-join drop, no non-UNKNOWN row without a real task, every `MATCH` row agrees. |
| `s1.shadow.exit_declared` | `task_shadow_exit` exists with `can_exit`/`reason`; it is blocked by `DIFF`, `UNKNOWN` or `STALE`, and opens only when all are zero. |
| `s1.shadow.no_dual_write` | The shadow surface is read-only over the authority: plan/diff/exit are views, and no trigger writes between `tasks` and `task_observations`. |
| `s1.shadow.plan_export_real` | With `--plan`: every exported line is a real row with matching state/epoch and checkbox, and no token/hash leaks. |

## Shadow exit (written down)

Shadow may exit to authority cutover only when, for the whole reconciled set:

1. `task_shadow_diff` has zero `DIFF` rows (state, attempts and epoch agree);
2. zero `UNKNOWN` rows -- every observation maps to a real task and every task
   has an observation; an unmapped observation is listed, never dropped;
3. zero `STALE` rows -- the latest observation is at least as new as the
   authority row it describes;
4. no dual write has occurred (the shadow reader never mutates `tasks`).

If any condition is not met the exit stays closed (`can_exit=0`) and the reason
names the blocking class. Absence of a shadow surface is `UNKNOWN`, not a
zero diff: the acceptance reports it as a failure, never as a pass.

## Registration surface

| Surface | This lane |
| --- | --- |
| registry | none -- no lifecycle row, env or flag is added (script + report only) |
| env | none -- no runtime switch; modes are CLI flags (`--db`, `--plan`, `--self-test`) |
| dual-write | none -- and the script asserts no authority/observation cross-write |
| conflict surface | `tasks` authority vs `task_observations`; PLAN export vs diff criteria; `UNKNOWN` rows vs silent inner-join drops; exit gate vs diff |
| schema | no DDL applied to production; the target shape lives only in the self-test fixture |

Fixture target shape: `fixtures/shadow_target.sql` (authority, observation
ledger, plan projection, full diff, exit gate). Current shape:
`fixtures/current_legacy.sql` (legacy tasks only, red).
