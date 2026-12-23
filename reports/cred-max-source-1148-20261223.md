# cred MAX truth-source consolidation (task 1148)

- Branch: `fix/cred-max-source-1148-20261223`
- Base: `origin/main` @ `02af4fc3`
- Code head: `b855486a3a64dc6b75195025146f0db671004350` (the report is a docs-only commit on top)
- Date: 2026-12-23 (host `hcss-ecs-47d5`)
- Marker: `CRED-MAX-SOURCE-1148-DONE`

## Premise

8250@fb4b1e1 established the broker's own capability metadata as the MAX truth:
MAX = `2026-12-23T09:17:54Z` (`17:17:54 CST`). The keeper ledger value
`12:12:01` has no corroboration and is ~5h05m early. Auto-renewal was observed
(`renew_count` 14→15, EXPIRES sliding, MAX unchanged), which is exactly the
expected lifecycle, not a MAX change. 8231 was merged into beta (`0a6e950`) but
not deployed.

This branch is the minimal wiring slice inside `bridge`: a read-only projection
of MAX / EXPIRES / renew_count from the single truth source, with
stale/inconsistency surfacing and an escape switch. It does not change
production config and does not write to any ledger or database.

## Registration-surface inventory

| Surface | Change |
| --- | --- |
| registry / env registration | New escape `BRIDGE_CRED_WINDOW_TRUTH` registered in `docs/lifecycle-registry.md`. Existing `BRIDGE_CRED_EXPIRES` / `BRIDGE_CRED_MAX_EXPIRES` rows are unchanged. `status` reuses the existing `BRIDGE_CRED_ADMIN_SOCKET` and `BRIDGE_CRED_TOKEN` inputs. |
| dual-write | None. The slice is read-only: one broker GET (`/v1/capability/self`) plus an optional read of a caller-supplied ledger snapshot. No writer, no mirror, no new persisted state. |
| conflict with in-flight branches | `8689105f` also touches `internal/credbroker/leasebootstrap_client.go`, `internal/credtools/lease.go` and `internal/credtools/doctor.go`. Our edits in those two Go files are additive and at distinct sites (`get`/`SelfWindow` after `post`; an early `status` return plus `cmdStatus` after `cmdRenew`), so a textual merge is expected to be small but must be checked. `adadf3fd` is scripts/reports only. Manifest-window branches were not modified. |
| schema / table registration | None. No table or column is added. The existing `cred_events` capability projection already carries `expires_at_ms`, `max_expires_at_ms` and `renew_count`; `status` does not read or write the database. |

## Full-flow resource lifecycle

1. **Issue** — the broker mints a capability with a sliding EXPIRES and an
   immutable hard deadline MAX (bounded by the lease/parent absolute max).
2. **Renew** — `/v1/lease/renew` returns the new EXPIRES, the same MAX and an
   incremented renew_count. The client overwrites the session window.
3. **Truth read** — `cred-lease status` reads `/v1/capability/self`. MAX,
   EXPIRES and renew_count come from the broker record; a missing MAX is
   UNKNOWN (omitted), never the zero time.
4. **Optional ledger compare** — a `KEY=VALUE` or flat JSON snapshot is parsed
   for only those three keys. It is compared against truth and can only mark it
   `stale` or `inconsistent`; it never replaces truth. A token key in the
   snapshot is ignored by construction and never echoed.
5. **Lane environment** — `LaneEnvironment` now omits `BRIDGE_CRED_MAX_EXPIRES`
   when MAX is unknown instead of exporting `0001-01-01T00:00:00Z`. EXPIRES and
   the other five keys are unchanged.
6. **Dispatch** — the self response omits an unknown MAX, and dispatch denies an
   unknown hard deadline with a distinct UNKNOWN hint rather than treating it
   as an elapsed year-1 window.
7. **Escape** — `BRIDGE_CRED_WINDOW_TRUTH=off` makes `status` inert: it prints
   `{"status":"disabled",...}` and performs no broker read.
8. **Termination** — `status` never renews or revokes; lease end is unchanged.

## Truth-source classification

| Value | Source | Projection |
| --- | --- | --- |
| MAX `2026-12-23T09:17:54Z` | broker `/v1/capability/self` | truth |
| ledger `12:12:01` | mutable ledger snapshot | `stale` (`observed.max_expires_at_behind`), ~5h05m early |
| `renew_count` 14→15, MAX unchanged | broker renew response | consistent: EXPIRES slides, MAX does not |

## Fail-first fixtures

Run on the unmodified code before the fix:

- `TestCapabilitySelfUnknownMaxIsOmittedNotZero` failed with
  `"max_expires_at":"0001-01-01T00:00:00Z"`.
- `TestLaneEnvironmentOmitsUnknownMaxExpires` failed with
  `BRIDGE_CRED_MAX_EXPIRES=0001-01-01T00:00:00Z`.

Both pass after the change. The projection tests additionally pin
`renew_count=0` as a known value (present in JSON) while an unknown MAX is
absent, and pin `WindowExitCode(UNKNOWN) = 3` (UNKNOWN is not success).

## Smoke

Modified modules: `internal/credbroker`, `internal/credtools`,
`cmd/cred-lease`, `cmd/bridge`, `internal/credgate`, `internal/credevents`.

Exact command:

```
go test ./internal/credbroker ./internal/credtools ./cmd/cred-lease ./cmd/bridge ./internal/credgate ./internal/credevents -count=1
```

Result (`rc=0`):

```
ok  github.com/stickland1101/bridge/internal/credbroker  87.858s
ok  github.com/stickland1101/bridge/internal/credtools    15.075s
ok  github.com/stickland1101/bridge/cmd/cred-lease         1.224s
ok  github.com/stickland1101/bridge/cmd/bridge            83.408s
ok  github.com/stickland1101/bridge/internal/credgate      0.677s
ok  github.com/stickland1101/bridge/internal/credevents    0.916s
```

`go vet ./internal/credbroker ./internal/credtools ./cmd/cred-lease` → `rc=0`.

## Settlement

- Delivered: read-only MAX/EXPIRES/renew_count projection, UNKNOWN≠0 at the
  self response, lane env and dispatch boundary, optional stale/inconsistent
  ledger compare, escape switch, fail-first and CLI tests.
- No production configuration was changed. No database or ledger was written.
  This host has no bridge credential state, so the live `12:12:01` ledger could
  not be read here; classification is code/test-level against the 8250 premise.
- Self-check (code head, before this report commit): local head and
  `git ls-remote origin refs/heads/fix/cred-max-source-1148-20261223` both
  reported `b855486a3a64dc6b75195025146f0db671004350`. The report is a
  docs-only commit on top; verify the branch tip with `git ls-remote` rather
  than trusting a value written inside the report itself.

### New issues / follow-ups

1. `capabilitySelfResponse.IssuedAt` is still a non-pointer `time.Time` and
   serializes `0001-01-01T00:00:00Z` when zero. It was visible in the fail-first
   output. It is outside this MAX slice; fix it the same way if consumers start
   treating `issued_at` as a deadline.
2. `cred-lease status` needs the admin socket and a capability token. On a host
   without `BRIDGE_CRED_ADMIN_SOCKET` it exits 2 (usage), not UNKNOWN; the
   keeper/lease host is the intended caller.
3. The keeper ledger that still holds `12:12:01` is outside this repo and is not
   rewritten by this branch. Deploying the 8231 fix and switching the keeper to
   the broker truth remains the operational step.
4. `cred-lease status` and `8689105f` both touch `credtools/lease.go` and
   `credbroker/leasebootstrap_client.go`; re-run this smoke after the merge
   batch.

CRED-MAX-SOURCE-1148-DONE
