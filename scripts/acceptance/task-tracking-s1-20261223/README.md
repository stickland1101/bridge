# S1 unified-schema / shadow acceptance

Fail-first acceptance for task tracking S1. It asserts one authority for
tasks, events, attempts, outbox, claim fencing and dedupe, plus shadow
reconciliation diff = 0.

```sh
./run.sh --self-test                  # current shape RED, target fixture GREEN
./run.sh --db /path/to/bridge.db      # real DB, checked on a copy (read-only)
```

`--db` copies the database with the SQLite backup API; the input is never
written. Shadow and replay scenarios run in savepoints and are rolled back.
The script exits 1 while any check fails (expected before S1 lands).

Registration surface: no registry/env/dual-write row is added by this script.
It is an acceptance gate over the `tasks`/`task_events`/`outbox`/claim/dedupe
surface; the conflict matrix is in
`docs/investigations/20261223/task-tracking-s1-unified-schema.md`.
