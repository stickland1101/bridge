# Smoke recheck R2 (20261223) — checkpoint

Lane: fix/smoke-recheck-r2-20261223
Isolated clone: /work/bridge-smoker2 (broker origin, no shared checkout)

## Heads verified
- 8096 disk-retention: fix/disk-retention-enable-gate-20261223 @ 41fe011e
- 8098 spawn-orphan: fix/spawn-orphan-rate-s0-20261223 @ 856358a0
- 8102 cred-canary-successor: fix/cred-canary-successor-verify-20261223 @ e11d84b4
- 8090 dash-cutover-applied: fix/dash-cutover-applied-verify-20261223 @ afc2b058

## Progress
- disk-retention acceptance: real run ACCEPT_RC=0 (all cases PASS) [pre-migration lease]
- spawn-orphan: self-test fail-first rc=1; target rc=0; empty DB UNKNOWN rc=1 [pre-migration lease]
- cred-canary: report-only branch; gate scripts referenced by report are absent in tree
- dash-cutover: pending real run in current lease
- Checkpoint after session migration; final smoke/registration/new-issues sections follow.
