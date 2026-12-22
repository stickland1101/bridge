# Independent audit 7764 — pipeline/queue semantic union

Marker: `AUDIT-PIPELINE-QUEUE-UNION-7764-DONE` (checkpoint; marker appended at settlement)
Audit target: `fix/pipeline-queue-union-20261222` @ `954daa10`
Audit baseline for diff: `febb697f` (7727 head; branch base)
Auditor: independent audit session (not the union author)

## Gate0 (positive check)

```sh
hostname                 # caa2e4a24fb3  (not control-plane hcss-ecs-47d5)
test -d /work            # exists
git -C /work/bridge rev-parse --show-toplevel   # /work/bridge
git -C /work/bridge remote -v                   # code.stickland.top broker URL
git config --get-regexp 'url\..*\.insteadof'    # GitHub/CNB -> broker rewrites present
df -h /work                                    # 107G available
```

Verdict: PASS. No anonymous direct github.com access; no credential value logged.

## Checkpoint evidence

- Isolated worktree `/work/bridge-wt-audit-7764` created from target head `954daa10`.
- Whole tree at target head: `go build ./...` rc=0; `go vet ./...` rc=0 (go1.27.5).
- Owner wiring inspected: `-materialize-queue-bindings` and `-materialize-pipeline` both default from env (default true); entrypoint maps `BRIDGE_OWNER_MATERIALIZE`/`BRIDGE_OWNER_PIPELINE` fail-closed to both flags; healthcheck enforces each table group independently; compose and systemd both default the two switches to 1.
- Materialization is not gated behind a shadow-only condition: `ReconcileLanes` calls queue/binding and pipeline materializers directly when the switches are on (reconciler-owner itself is observation-only mode=shadow by design).

Deep checks and smoke reruns in progress. This checkpoint is not a verdict.
