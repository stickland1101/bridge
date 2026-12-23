# InstaBox free canary: bridge-side wiring audit (2026-12-23)

- Lane branch: `fix/instabox-canary-next-0948-20261223`
- Base: beta baseline `9008646`
- Marker: `INSTABOX-CANARY-NEXT-0948-DONE`
- Real-lane status: **UNKNOWN / BLOCKED** (no InstaBox account, network path,
  upstream endpoint, or real canary evidence on this lease)
- Traffic switch: **not claimed and not performed**

This document records what bridge already provides for an InstaBox entry, what
was missing, and the smallest wiring added on this branch. It does not claim a
successful InstaBox canary.

## 1. Facts on this lease

1. `instabox` did not appear anywhere in the bridge tree before this branch.
2. The referenced commits (`8191@1bae3e7`, `8075`, `8077`) are not present in
   this clone: `git cat-file -t 1bae3e7` is `fatal: Not a valid object name` and
   `git log --all --grep` finds no matching 8191/8075/8077 commit. Their smoke
   registration and settlement content cannot be verified locally.
3. The sibling branch `fix/instabox-executor-shadow-20261223` is explicitly a
   checkpoint sub-lane. It records the real lane as BLOCKED/UNKNOWN and does not
   enter routing.
4. No paid resource, card binding, payment, or production traffic change was
   made. The only credential reference is the name `cred://cloud/instabox`;
   no credential value is written to the repository.

## 2. Bridge-side entry map

| Surface | Existing bridge path | InstaBox state on this branch |
| --- | --- | --- |
| Dash write-only entry | `internal/dash/creds.go` (`/api/creds`, admin only), `internal/credbroker/keystore.go` | Works for `cloud/instabox`: value is accepted once, encrypted at rest, never echoed; list returns metadata only. Added a write-only regression test with that exact entry name. |
| Probe | AI relay `GET /v1/ai/<entry>/v1/models` (`internal/credbroker/airelay.go`) | Works through a capability for `cloud/instabox`; filters the model whitelist and does not consume chat quota. Added an integration test against a real mock upstream. |
| Usage metering | `ai.usage` broker event -> `credevents.BrokerAuditSink` -> `cred_events`, admin `/v1/ai/usage` | Works: the settled event carries `entry=cloud/instabox`, `op=chat`, model and token detail. Added a broker test and a DB adapter test. |
| Dynamic routing shadow | `internal/router` builds `sched.DynamicInput`; `DYN-SHADOW` logs old vs new order; enforcement remains shadow-only | `source=instabox` is now recognized as a leased source, so lease scoring (for example near-expiry downweight) applies. No enforce mode was added. |
| Scheduling / settlement | `internal/sched` leased-runtime policy; `internal/executor` onboard/lifecycle | `instabox` uses the existing generic leased provider shape (`kind=leased`, `provider=instabox`), with the colab policy section as the documented fallback. `executor onboard -lease-file` can now plan it. No new pool or schema key. |

## 3. Minimal wiring added

1. `internal/execmodel/model.go`: first-class `SourceInstaBox` source and
   `IsLeasedSource` recognition. `SourceFromRuntime("leased", "instabox")`
   returns `instabox`; a resident backend still wins over the runtime kind.
2. `internal/sched/dynamic.go`: `IsLeasedDynamicSource("instabox")` is true, so
   dynamic scoring treats it as a TTL lease instead of a resident machine.
3. `internal/executor/onboard.go`: `PlanOnboard` emits `kind=leased` when a
   `LeaseFile` is supplied (previously it always emitted `kind=resident`, which
   made the documented leased-onboard path impossible).
4. `cmd/bridge/executor.go`: `executor onboard -lease-file FILE` exposes that
   plan path. Without the flag behavior is unchanged (resident).
5. Tests: exact-entry tests for dash write-only import, broker model probe +
   chat + `ai.usage`, DB usage attribution, source classification, and leased
   onboard planning.

## 4. Registration surfaces

- Registry (`docs/lifecycle-registry.md`): **none**. No new feature gate, kill
  switch, or lifecycle row. The change extends existing leased-runtime/provider
  vocabulary and an existing onboard plan path. Reusing a provider name does not
  create a new runtime surface.
- Env vars: **none**. Existing `BRIDGE_SCHED`, routing and credential env remain
  unchanged.
- Dual-write: **none new**. `ai.usage` already goes to the broker audit sink and
  unified `cred_events`; this branch only adds attribution tests.
- Conflict surface: this branch touches `internal/execmodel/model.go`,
  `internal/sched/dynamic.go`, `internal/executor/onboard.go`,
  `cmd/bridge/executor.go`, their tests, this doc, a report, and an acceptance
  script. The sibling InstaBox branch touches only docs/reports/script, so no
  direct file overlap, but both add InstaBox documents.
- Schema: **none**. No JSON policy key, SQLite DDL, or wire field was added.
  `lease_file` already exists in the executor policy schema.

## 5. What a real canary still requires

1. An approved free InstaBox account and network path on the lane, plus a real
   upstream endpoint reachable from the broker.
2. A credential imported only as `cloud/instabox` through the dash write-only
   form; the key is referenced as `cred://cloud/instabox` and never placed in a
   policy file, argv, log, or report.
3. A capability limited to the required models/ops and a real model probe,
   chat completion, and settled `ai.usage` row.
4. A running InstaBox executor registered under `provider=instabox`, a healthy
   lease file, and a scheduler decision observed in shadow mode.
5. Evidence captured in the acceptance JSON shape consumed by
   `scripts/acceptance-instabox-canary-next-20261223.sh --real --evidence FILE`.
   Until then the script prints `CANARY=UNKNOWN` and exits 2.

## 6. Acceptance and rollback

- Local wiring: `bash scripts/acceptance-instabox-canary-next-20261223.sh`
  (focused tests, bridge build, leased onboard dry-run). It ends with
  `LOCAL_SMOKE=PASS` and explicitly says the real lane remains UNKNOWN.
- Real lane: the `--real --evidence` form above. Missing or incomplete evidence
  is never converted to PASS.
- Rollback: revert this branch; there is no production flag to flip. InstaBox
  remains a generic leased provider and will still fall back to the colab
  policy section, as before the branch.

## 7. Open issues

1. Real InstaBox canary is unrun: no account/network path/upstream endpoint and
   no evidence on this lease.
2. `8191@1bae3e7`, `8075`, `8077` are absent from the clone, so their smoke
   registration and settlement branches cannot be cross-checked.
3. `ProviderDefaultPorts` has no `instabox` entry. On a host that already runs
   other executors, onboarding must pass explicit ports; otherwise allocation is
   first-come-first-served.
4. `bridge cred doctor` probes broker `/healthz`, not an AI entry's `/v1/models`.
   The model probe is a broker capability call, so a doctor-side probe would be
   a separate feature.
5. `RuntimeTierOfKind("leased", "instabox")` returns `other` (lowest tier). This
   is deliberately conservative for a free canary; preferring it would be a
   policy decision with a real-lane measurement, not part of this wiring.
