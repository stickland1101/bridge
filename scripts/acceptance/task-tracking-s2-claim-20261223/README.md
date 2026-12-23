# S2 admission / claim acceptance

This is the fail-first acceptance for the S2 slice only: ready-set
`filter -> score -> compose` (cred > infrastructure > project, infrastructure
at least half), claim CAS with fencing token, shadow decision log without a
real dispatch, and a shadow-vs-manual keeper diff.

It deliberately does **not** re-open the S1 schema-shadow, state-machine, or
S1 shadow-diff work.

## Run

```sh
go build -o /tmp/bridge-s2 ./cmd/bridge
./scripts/acceptance/task-tracking-s2-claim-20261223/run.sh \
  --bin /tmp/bridge-s2 --kill-rounds 8
```

`--bin` is required. Without `--db` the script creates a disposable SQLite
database under a temporary directory and removes it afterwards. `--db` is
opened read/write, so never pass a production database. Exit codes: `0` all
checks pass, `1` a check failed, `2` the DB could not be migrated.

## What is checked

- schema: `task_admission_rounds`/`task_admission_head`, append-only triggers,
  unique round key, singleton head row;
- filter: blocked, not-yet-ready, missing dependency, demoted executor are
  excluded; a satisfied dependency is eligible;
- composition: four slots, infrastructure `>= ceil(n/2)`, category order
  cred before infrastructure before project;
- shadow: no task state/claim/epoch mutation, idempotent round key;
- claim: CAS claims the composed rows, epoch/fencing token/owner/expiry are
  written, events are emitted once, replaying the same key does not re-claim;
- competition: eight concurrent claim processes for one task produce exactly
  one winner, one owner, one claimed event, and zero double dispatch;
- SIGKILL injection: repeated `kill -9` during shadow and claim rounds, then a
  final retry; exactly one round per key, claims and decisions match, no
  duplicate claim events;
- replay: hash chain and recomputed composition verify; a copied DB with a
  tampered decision row is rejected;
- diff: a shadow prediction later claimed by the keeper is `agree`; a manual
  claim no admission round picked is `manual_only`.

## Fail-first evidence

At base `02af4fc` (S1 state machine, no admission table/CLI) the script is RED:
`SUMMARY pass=5 fail=44 overall=FAIL` (missing table, missing `admit`,
`admit-replay`, `admit-diff`, and admission metadata flags). After this slice it
is GREEN: `SUMMARY pass=47 fail=0 overall=PASS`.

The diff fixture was corrected before the green run: the first draft compared a
manual claim with a *machine* claim of the same task, which the state machine
makes impossible, so agreement could never be non-zero. The final fixture runs
a shadow round, lets the keeper claim the predicted task, and also claims an
unpredicted task; it asserts both `agree` membership and `manual_only`. It is a
semantic correction, not a relaxed threshold.
