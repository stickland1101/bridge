# branch-delete shadow-apply (20261223)

- Task: `fix/branch-delete-shadow-apply-20261223`
- Marker: `BRANCH-DELETE-SHADOW-APPLY-DONE`
- Repo: `bridge`
- Base: `fix/branch-delete-merged-gate-20261223` @ `7d943c28`
  (stacked on `fix/branch-delete-trueswitch-gate-20261223` @ `b7adf837`,
  which contains the shadow branch @ `8db81ff3`)
- Context checked first: `8148` merged-gate is settled; the `8091`
  true-switch branch (`b7adf837`) was inspected before touching the shared
  six-gate code. This lane does not change any gate semantics.
- Status: settled, **pending merge** (branch pushed; nothing was merged by
  this lane).

## Slice and non-goals

One slice: apply the merged-only shadow gate to a real `GateInput` and emit a
per-candidate plan. The plan includes the three requested faces:

- merged ancestry (`ancestry` gate: candidate head must be an ancestor of the
  live target head, `ahead == 0`),
- the protection list (`protected-list` gate plus the built-in patterns),
- the 403/delete-denied list (`denied-403-list` gate).

Non-goals: no true-switch flip, no deletion, no push/force-update, no remote
branch deletion, no schema/DB migration, no inventory rewrite. `execute` is a
literal `false` in every decision, including when the true switch is on.

## Implementation

- `internal/branchdelete/shadow_apply.go`: `ApplyShadowGate(GateInput)` returns
  `ShadowApplyDecision` with one `would-delete` or `hold` item per candidate,
  the effective protected list, the relevant 403 list, the six gate results,
  and `shadow=true execute=false`. `would-delete` is only possible when the
  merged-only determination is eligible. The true switch is recorded, never
  required, and can never turn `execute` on.
- `internal/branchdelete/store.go`: `RecordShadowApplyMetrics` writes only
  `metrics_samples` rows with source `branch-delete-shadow-apply`. It does not
  change manifest state and does not append branch events. Labels carry a
  16-hex decision digest and `observed_at` is the manifest creation time, so an
  identical decision is idempotent.
- `cmd/bridge/branch_shadow_apply.go`: new CLI
  `bridge branch shadow-apply -input GATE_INPUT.json [-db PATH] [-apply] [-json]`.
  `BRANCH_DELETE_ENABLED` gates the command (default OFF, rc4 before reading
  input and with zero writes). `-apply` persists metrics only.
  Exit codes: `0` eligible plan, `3` blocked, `4` shadow switch off,
  `2` bad input, `1` read/write failure.
- `cmd/bridge/branch.go`: dispatch and usage text.
- Tests: `internal/branchdelete/shadow_apply_test.go`,
  `cmd/bridge/branch_shadow_apply_test.go` (ancestry/protected/403 holds,
  true-switch-on still `execute=false`, switch-off zero writes, metrics-only
  persistence and idempotence).

## Verification

Run in the isolated checkout `/work/bridge-branchdel-20261223-8f3a`:

```
$ go vet ./internal/branchdelete ./cmd/bridge
(no output)

$ go test ./internal/branchdelete ./cmd/bridge -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/branchdelete  0.660s
ok  github.com/stickland1101/bridge/cmd/bridge             69.420s
```

## Smoke (real binary, disposable repo)

- Module: `bridge branch shadow-apply` (binary built from this checkout).
- Fixture: local bare remote with `beta`, `fix/merged` merged into `beta`,
  `fix/unmerged` not merged, `live/prod` protected. The shadow manifest came
  from the real `bridge branch shadow` CLI; the GateInput was built from that
  manifest, real `git ls-remote` heads, real `git rev-list --left-right
  --count` ancestry, real restore plans and real audit rows.
- Key commands (paths abbreviated; no credentials are involved):

```
BRANCH_DELETE_ENABLED=1 $SMOKE/bridge branch shadow \
  -dir $SMOKE/work -db $SMOKE/bridge.db -target beta -json > $SMOKE/manifest.json
python3 $SMOKE/build_gate.py $SMOKE/manifest.json $SMOKE/work $SMOKE/gate-allow.json
python3 $SMOKE/build_gate.py $SMOKE/manifest.json $SMOKE/work $SMOKE/gate-403.json fix/merged
BRANCH_DELETE_ENABLED=1 \
  $SMOKE/bridge branch shadow-apply -input $SMOKE/gate-allow.json \
  -db $SMOKE/bridge.db -apply -json > $SMOKE/apply-allow.json
BRANCH_DELETE_ENABLED=1 BRANCH_DELETE_TRUE_SWITCH=1 \
  $SMOKE/bridge branch shadow-apply -input $SMOKE/gate-403.json \
  -db $SMOKE/bridge.db -apply -json > $SMOKE/apply-403.json
```

- Raw result lines (sanitized):

```
RC_ALLOW=0 RC_403=3 REFS=UNCHANGED EVENTS_BEFORE=4 EVENTS_AFTER=4 APPLY_METRICS=13
REMOTE_REFS_AFTER:
refs/heads/beta f36887a
refs/heads/fix/merged 0408da3
refs/heads/fix/unmerged 57f288a
refs/heads/live/prod d5076c8
ALLOW: eligible=True would_delete=1 held=3 execute=False true_switch=False denied_403=0
       items=['beta:hold:tier', 'fix/merged:would-delete:', 'fix/unmerged:hold:tier', 'live/prod:hold:tier']
DENY : eligible=False would_delete=0 held=4 execute=False true_switch=True denied_403=1
       items=['beta:hold:tier', 'fix/merged:hold:denied-403-list', 'fix/unmerged:hold:tier', 'live/prod:hold:tier']
DENY_403_LIST: [('fix/merged', 403, 'delete-denied')]
```

- Ref safety: `git show-ref` before and after was identical (`REFS=UNCHANGED`);
  every remote branch is still present. The second run had the true switch ON
  and still produced `execute=False`; it was held by the 403 list, not allowed
  to delete. `branch_delete_events` stayed at 4 (the shadow run's propose rows);
  shadow-apply added metrics only.

## Registration surface

- Registry: **none new**. No new env var, switch, kill switch, or lifecycle row.
  The existing `branch-delete-shadow` registry row and its review date still
  cover this surface; a new row would duplicate it.
- Env: **none new**. `BRANCH_DELETE_ENABLED` gates the CLI (default OFF, rc4,
  zero writes). `BRANCH_DELETE_TRUE_SWITCH` is recorded in the decision but is
  never required and never enables execution.
- Dual-write: **metrics only**. New source `branch-delete-shadow-apply` in
  `metrics_samples` (summary counts plus per-403/per-protected labels). No
  manifest, event, audit or ref write. Deterministic labels make repeats
  idempotent.
- Conflict faces: `cmd/bridge/branch.go` (dispatch/usage block, same hot spot
  as the shadow and merged-gate lanes); `internal/branchdelete/store.go`
  (append-only method); stacked base means merge the shadow → true-switch →
  merged-gate batch first if the branch is merged separately.
- Schema: **none**. Reuses `metrics_samples`; no migration, table, index or
  column change.

## New issues

1. **Pre-existing: `LatestEvents` lets `propose` mask an incarnation event.**
   `internal/branchdelete/store.go` (`LatestEvents`) overwrites the per-branch
   state for every event in `event_id` order, while `SaveManifest` writes one
   `propose` event per candidate. A later shadow run therefore sees
   `latest_kind=propose` instead of an earlier `create`/`recreate`/`delete`.
   Evidence: a disposable-DB check printed
   `latest kind after propose = "propose" (create was masked: true)`.
   Impact: shadow classification only (`eventRecreated`/`eventRecentCreate`
   stop protecting the branch), so a recreated branch could later be graded
   merged/deletable. There is no execution path in this lane, so no ref is
   deleted today. Suggestion: make `LatestEvents` consider only incarnation
   kinds (or rank incarnation over propose) and add a regression test.
   Notified with `lane_notify` milestone seq=1
   (`fix-branch-delete-shadow-apply-20261223`). Not fixed here to keep this
   slice single-purpose.
